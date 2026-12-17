package main_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

var (
	cliAuthURLPattern = regexp.MustCompile(`https?://[^\s]+/cli-auth\?code=([A-Z0-9-]+)`)
	userCodePattern   = regexp.MustCompile(`\b([A-Z0-9]{4}-[A-Z0-9]{4})\b`)
)

func (e *cliTestEnv) approveDeviceCode(bearerToken, userCode, label string) contract.DeviceApproveResponse {
	e.t.Helper()
	payload, err := json.Marshal(contract.DeviceApproveRequest{
		UserCode: userCode,
		Label:    label,
	})
	if err != nil {
		e.t.Fatalf("marshal approve request: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/v1/auth/device/approve", bytes.NewReader(payload))
	if err != nil {
		e.t.Fatalf("new approve request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+bearerToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("do approve request: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read approve response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("approve device code failed: status=%d body=%s", resp.StatusCode, string(body))
	}
	var out contract.DeviceApproveResponse
	if err := json.Unmarshal(body, &out); err != nil {
		e.t.Fatalf("decode approve response: %v body=%s", err, string(body))
	}
	return out
}

func (e *cliTestEnv) runInteractiveLogin(envVars map[string]string, approveToken string, args ...string) (cliResult, string, string) {
	e.t.Helper()
	cmd := exec.Command(cliBinaryPath, args...)
	cmd.Env = e.buildCLIEnv(envVars)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		e.t.Fatalf("stdout pipe: %v", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		e.t.Fatalf("stderr pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		e.t.Fatalf("start login cmd: %v", err)
	}

	type foundCode struct {
		verifyURL string
		userCode  string
	}
	foundCh := make(chan foundCode, 1)
	var stdoutBuf, stderrBuf bytes.Buffer

	scanStream := func(r io.Reader, buf *bytes.Buffer, done chan<- struct{}) {
		defer close(done)
		scanner := bufio.NewScanner(r)
		for scanner.Scan() {
			line := scanner.Text()
			buf.WriteString(line)
			buf.WriteByte('\n')

			if m := cliAuthURLPattern.FindStringSubmatch(line); len(m) >= 2 {
				uCode := m[1]
				if decoded, err := url.QueryUnescape(uCode); err == nil {
					uCode = decoded
				}
				select {
				case foundCh <- foundCode{verifyURL: m[0], userCode: uCode}:
				default:
				}
			} else if strings.Contains(line, `"verification_url"`) {
				var evt struct {
					VerificationURL string `json:"verification_url"`
					UserCode        string `json:"user_code"`
				}
				if err := json.Unmarshal([]byte(line), &evt); err == nil && evt.VerificationURL != "" && evt.UserCode != "" {
					select {
					case foundCh <- foundCode{verifyURL: evt.VerificationURL, userCode: evt.UserCode}:
					default:
					}
				}
			}
		}
	}

	stdoutDone := make(chan struct{})
	stderrDone := make(chan struct{})
	go scanStream(stdoutPipe, &stdoutBuf, stdoutDone)
	go scanStream(stderrPipe, &stderrBuf, stderrDone)

	streamsClosed := make(chan struct{})
	go func() {
		<-stdoutDone
		<-stderrDone
		close(streamsClosed)
	}()

	var found foundCode
	select {
	case found = <-foundCh:
	case <-streamsClosed:
		_ = cmd.Wait()
		e.t.Fatalf("artifact-cli login exited before printing verification_url; stdout=%q stderr=%q", stdoutBuf.String(), stderrBuf.String())
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-streamsClosed
		_ = cmd.Wait()
		e.t.Fatalf("timed out waiting for login to print verification_url immediately; stdout=%q stderr=%q", stdoutBuf.String(), stderrBuf.String())
	}

	if approveToken != "" {
		e.approveDeviceCode(approveToken, found.userCode, "")
	}

	waitDone := make(chan error, 1)
	go func() {
		<-streamsClosed
		waitDone <- cmd.Wait()
	}()

	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		<-waitDone
		e.t.Fatalf("timed out waiting for artifact-cli login to exit after approval; stdout=%q stderr=%q", stdoutBuf.String(), stderrBuf.String())
	}

	exitCode := 0
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			e.t.Fatalf("wait login cmd: %v", waitErr)
		}
	}

	return cliResult{
		ExitCode: exitCode,
		Stdout:   stdoutBuf.String(),
		Stderr:   stderrBuf.String(),
	}, found.verifyURL, found.userCode
}

func TestCLILoginDeviceFlowWhoAmIAndAutoConfig(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/ping":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"user_id": r.Header.Get("X-Catsco-User-Id"),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	driver := newStubRuntimeDriver(func(spec runtime.StartSpec) (runtime.Instance, error) {
		return runtime.Instance{
			ReleaseID: spec.ReleaseID,
			Endpoint:  upstream.URL,
			BuildLog:  "ok",
		}, nil
	})
	env := newCLITestEnv(t, driver)

	// 1. Run interactive Device Flow login; verification URL + user code must appear immediately before approval.
	loginRes, verifyURL, userCode := env.runInteractiveLogin(nil, "alice-token",
		"login", "--server", env.srv.URL, "--label", "my-laptop",
	)
	if loginRes.ExitCode != 0 {
		t.Fatalf("login failed (exit=%d): stdout=%s stderr=%s", loginRes.ExitCode, loginRes.Stdout, loginRes.Stderr)
	}
	if !strings.HasPrefix(verifyURL, env.srv.URL+"/cli-auth?code=") {
		t.Fatalf("unexpected verification URL: %q", verifyURL)
	}
	if !userCodePattern.MatchString(userCode) {
		t.Fatalf("unexpected user_code: %q", userCode)
	}

	// 2. Verify persisted config file contents (and restrictive mode on Unix).
	cfgPath := filepath.Join(env.xdgConfigHome, "catsco-artifacts", "config.json")
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("expected config file at %s: %v", cfgPath, err)
	}
	if goruntime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("expected config file permissions 0600, got %o", info.Mode().Perm())
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	var savedCfg struct {
		Server      string `json:"server"`
		Token       string `json:"token"`
		UserID      string `json:"user_id"`
		DisplayName string `json:"display_name"`
		TokenID     string `json:"token_id"`
		Label       string `json:"label"`
	}
	if err := json.Unmarshal(rawCfg, &savedCfg); err != nil {
		t.Fatalf("decode saved config.json: %v raw=%s", err, string(rawCfg))
	}
	if savedCfg.Server != env.srv.URL {
		t.Fatalf("saved server = %q, want %q", savedCfg.Server, env.srv.URL)
	}
	if !strings.HasPrefix(savedCfg.Token, contract.PATPrefix) {
		t.Fatalf("saved token = %q, want prefix %q", savedCfg.Token, contract.PATPrefix)
	}
	if savedCfg.UserID != "user_alice" || savedCfg.DisplayName != "Alice" || savedCfg.Label != "my-laptop" || savedCfg.TokenID == "" {
		t.Fatalf("unexpected saved config metadata: %+v", savedCfg)
	}

	// 3. Subsequent whoami (text and --json) succeeds without passing --server or --token.
	whoamiJSON := env.runCLI(nil, "whoami", "--json")
	if whoamiJSON.ExitCode != 0 {
		t.Fatalf("whoami --json failed (exit=%d): stderr=%s", whoamiJSON.ExitCode, whoamiJSON.Stderr)
	}
	var whoamiOut struct {
		Authenticated bool   `json:"authenticated"`
		Server        string `json:"server"`
		UserID        string `json:"user_id"`
		DisplayName   string `json:"display_name"`
		AuthMethod    string `json:"auth_method"`
		TokenID       string `json:"token_id"`
		TokenLabel    string `json:"token_label"`
	}
	if err := json.Unmarshal([]byte(whoamiJSON.Stdout), &whoamiOut); err != nil {
		t.Fatalf("decode whoami --json: %v stdout=%s", err, whoamiJSON.Stdout)
	}
	if !whoamiOut.Authenticated || whoamiOut.UserID != "user_alice" || whoamiOut.DisplayName != "Alice" ||
		whoamiOut.AuthMethod != "pat" || whoamiOut.TokenLabel != "my-laptop" || whoamiOut.Server != env.srv.URL {
		t.Fatalf("unexpected whoami --json output: %+v", whoamiOut)
	}

	whoamiText := env.runCLI(nil, "whoami")
	if whoamiText.ExitCode != 0 {
		t.Fatalf("whoami text failed (exit=%d): stderr=%s", whoamiText.ExitCode, whoamiText.Stderr)
	}
	for _, want := range []string{"user_alice", "Alice", "my-laptop", env.srv.URL} {
		if !strings.Contains(whoamiText.Stdout, want) {
			t.Fatalf("expected whoami text output to contain %q, got:\n%s", want, whoamiText.Stdout)
		}
	}

	// 4. Subsequent create, deploy, inspect, and call succeed without --server or --token.
	createRes := env.runCLI(nil, "create", "pat-demo", "--title", "PAT Demo", "--visibility", "private", "--json")
	if createRes.ExitCode != 0 {
		t.Fatalf("create without --token failed (exit=%d): stderr=%s", createRes.ExitCode, createRes.Stderr)
	}

	appDir := t.TempDir()
	writeFiles(t, appDir, map[string]string{
		"artifact.json": `{
			"title": "PAT Demo",
			"start": "node server.js",
			"actions": [
				{"name": "ping", "method": "GET", "path": "/api/ping", "access": "read", "auth": "required"}
			]
		}`,
		"server.js": "// stub",
		"SKILL.md":  "# PAT Demo Guide\nUse ping.",
	})

	deployRes := env.runCLI(nil, "deploy", "pat-demo", appDir, "--json")
	if deployRes.ExitCode != 0 {
		t.Fatalf("deploy without --token failed (exit=%d): stderr=%s", deployRes.ExitCode, deployRes.Stderr)
	}

	inspectRes := env.runCLI(nil, "inspect", "pat-demo", "--json")
	if inspectRes.ExitCode != 0 {
		t.Fatalf("inspect without --token failed (exit=%d): stderr=%s", inspectRes.ExitCode, inspectRes.Stderr)
	}
	if !strings.Contains(inspectRes.Stdout, `"ping"`) {
		t.Fatalf("expected inspect output to contain ping action, got:\n%s", inspectRes.Stdout)
	}

	callRes := env.runCLI(nil, "call", "pat-demo", "ping", "--json")
	if callRes.ExitCode != 0 {
		t.Fatalf("call without --token failed (exit=%d): stderr=%s", callRes.ExitCode, callRes.Stderr)
	}
	if !strings.Contains(callRes.Stdout, `"user_alice"`) {
		t.Fatalf("expected call output to carry user_alice identity, got:\n%s", callRes.Stdout)
	}
}

func TestCLILoginWithTokenJSONAndConfigPrecedence(t *testing.T) {
	env := newCLITestEnv(t, nil)

	// 1. Device Flow in --json mode streams device_code JSON on stderr and emits single valid JSON object on stdout.
	jsonLogin, verifyURL, _ := env.runInteractiveLogin(nil, "alice-token",
		"login", "--server", env.srv.URL, "--label", "json-harness", "--json",
	)
	if jsonLogin.ExitCode != 0 {
		t.Fatalf("login --json failed (exit=%d): stdout=%s stderr=%s", jsonLogin.ExitCode, jsonLogin.Stdout, jsonLogin.Stderr)
	}
	if !strings.HasPrefix(verifyURL, env.srv.URL+"/cli-auth?code=") {
		t.Fatalf("unexpected verification URL from --json stderr stream: %q", verifyURL)
	}
	var loginOut struct {
		Authenticated bool   `json:"authenticated"`
		Server        string `json:"server"`
		UserID        string `json:"user_id"`
		Label         string `json:"label"`
		TokenID       string `json:"token_id"`
		ConfigPath    string `json:"config_path"`
	}
	if err := json.Unmarshal([]byte(jsonLogin.Stdout), &loginOut); err != nil {
		t.Fatalf("decode login --json stdout: %v\nstdout=%s", err, jsonLogin.Stdout)
	}
	if !loginOut.Authenticated || loginOut.UserID != "user_alice" || loginOut.Label != "json-harness" || loginOut.Server != env.srv.URL {
		t.Fatalf("unexpected login --json output: %+v", loginOut)
	}

	// 2. Invalid --token on login must fail and must NOT clobber existing Alice config.
	badLogin := env.runCLI(nil, "login", "--server", env.srv.URL, "--token", "catsco_pat_invalid_secret", "--json")
	if badLogin.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for login with invalid --token")
	}
	stillAlice := env.runCLI(nil, "whoami", "--json")
	if stillAlice.ExitCode != 0 || !strings.Contains(stillAlice.Stdout, `"user_alice"`) {
		t.Fatalf("expected existing Alice config preserved after failed login, got exit=%d stdout=%s stderr=%s",
			stillAlice.ExitCode, stillAlice.Stdout, stillAlice.Stderr)
	}

	// 3. Precedence: CLI flag (--token) > env (ARTIFACT_TOKEN) > saved config (Alice).
	envOverride := env.runCLI(map[string]string{
		"ARTIFACT_TOKEN": "bob-token",
	}, "whoami", "--json")
	if envOverride.ExitCode != 0 || !strings.Contains(envOverride.Stdout, `"user_bob"`) {
		t.Fatalf("expected ARTIFACT_TOKEN to override saved config, got exit=%d stdout=%s stderr=%s",
			envOverride.ExitCode, envOverride.Stdout, envOverride.Stderr)
	}

	flagOverride := env.runCLI(map[string]string{
		"ARTIFACT_TOKEN": "bob-token",
	}, "whoami", "--token", "carol-token", "--json")
	if flagOverride.ExitCode != 0 || !strings.Contains(flagOverride.Stdout, `"user_carol"`) {
		t.Fatalf("expected --token flag to override ARTIFACT_TOKEN, got exit=%d stdout=%s stderr=%s",
			flagOverride.ExitCode, flagOverride.Stdout, flagOverride.Stderr)
	}

	// 4. Server precedence: --server > ARTIFACT_SERVER_URL > ARTIFACT_SERVER > config.json.
	// Point ARTIFACT_SERVER to a closed/unreachable port while config.json has valid server;
	// --server must override ARTIFACT_SERVER and succeed.
	serverFlagWins := env.runCLI(map[string]string{
		"ARTIFACT_SERVER": "http://127.0.0.1:1",
	}, "whoami", "--server", env.srv.URL, "--json")
	if serverFlagWins.ExitCode != 0 || !strings.Contains(serverFlagWins.Stdout, `"user_alice"`) {
		t.Fatalf("expected --server to override ARTIFACT_SERVER, got exit=%d stdout=%s stderr=%s",
			serverFlagWins.ExitCode, serverFlagWins.Stdout, serverFlagWins.Stderr)
	}

	// ARTIFACT_SERVER alone (without ARTIFACT_SERVER_URL or --server) works against a fresh env.
	serverEnvOnly := env.runCLI(map[string]string{
		"ARTIFACT_SERVER": env.srv.URL,
		"ARTIFACT_TOKEN":  "bob-token",
		"XDG_CONFIG_HOME": t.TempDir(),
	}, "whoami", "--json")
	if serverEnvOnly.ExitCode != 0 || !strings.Contains(serverEnvOnly.Stdout, `"user_bob"`) {
		t.Fatalf("expected ARTIFACT_SERVER env var to work, got exit=%d stdout=%s stderr=%s",
			serverEnvOnly.ExitCode, serverEnvOnly.Stdout, serverEnvOnly.Stderr)
	}

	// 5. Direct login --token saves to HOME/.config/catsco-artifacts/config.json when XDG_CONFIG_HOME is unset.
	homeOnly := t.TempDir()
	homeEnv := map[string]string{
		"HOME":            homeOnly,
		"USERPROFILE":     homeOnly,
		"XDG_CONFIG_HOME": "",
	}
	tokLogin := env.runCLI(homeEnv, "login", "--server", env.srv.URL, "--token", "bob-token", "--label", "direct-bob", "--json")
	if tokLogin.ExitCode != 0 {
		t.Fatalf("login --token failed (exit=%d): stderr=%s", tokLogin.ExitCode, tokLogin.Stderr)
	}
	wantHomeCfg := filepath.Join(homeOnly, ".config", "catsco-artifacts", "config.json")
	if _, err := os.Stat(wantHomeCfg); err != nil {
		t.Fatalf("expected config at %s when XDG_CONFIG_HOME unset: %v", wantHomeCfg, err)
	}
	bobWhoAmI := env.runCLI(homeEnv, "whoami", "--json")
	if bobWhoAmI.ExitCode != 0 || !strings.Contains(bobWhoAmI.Stdout, `"user_bob"`) {
		t.Fatalf("expected whoami to load HOME/.config config, got exit=%d stdout=%s stderr=%s",
			bobWhoAmI.ExitCode, bobWhoAmI.Stdout, bobWhoAmI.Stderr)
	}

	// 6. Explicit --config flag overrides default path.
	customCfg := filepath.Join(t.TempDir(), "custom.json")
	customLogin := env.runCLI(nil, "login", "--config", customCfg, "--server", env.srv.URL, "--token", "carol-token")
	if customLogin.ExitCode != 0 {
		t.Fatalf("login --config failed: stderr=%s", customLogin.Stderr)
	}
	customWho := env.runCLI(nil, "whoami", "--config", customCfg, "--json")
	if customWho.ExitCode != 0 || !strings.Contains(customWho.Stdout, `"user_carol"`) {
		t.Fatalf("expected whoami --config to load carol, got exit=%d stdout=%s stderr=%s",
			customWho.ExitCode, customWho.Stdout, customWho.Stderr)
	}
}

func TestCLILogoutRevokeAndUnauthenticatedGuidance(t *testing.T) {
	env := newCLITestEnv(t, nil)

	// 1. Unauthenticated whoami (text and --json) guides user/Agent to run 'artifact-cli login'.
	whoText := env.runCLI(nil, "whoami", "--server", env.srv.URL)
	if whoText.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for unauthenticated whoami")
	}
	if !strings.Contains(whoText.Stderr, "artifact-cli login") {
		t.Fatalf("expected unauthenticated whoami stderr to suggest 'artifact-cli login', got:\n%s", whoText.Stderr)
	}

	whoJSON := env.runCLI(nil, "whoami", "--server", env.srv.URL, "--json")
	if whoJSON.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for unauthenticated whoami --json")
	}
	var whoErr struct {
		StatusCode int    `json:"status_code"`
		Code       string `json:"code"`
		Error      string `json:"error"`
		Hint       string `json:"hint"`
	}
	if err := json.Unmarshal([]byte(whoJSON.Stderr), &whoErr); err != nil {
		t.Fatalf("decode unauthenticated whoami --json stderr: %v\nstderr=%s", err, whoJSON.Stderr)
	}
	if whoErr.StatusCode != http.StatusUnauthorized || !strings.Contains(whoErr.Hint, "artifact-cli login") {
		t.Fatalf("expected 401 + login hint in whoami --json error, got %+v", whoErr)
	}

	// 2. Unauthenticated create (401 from server) includes actionable login guidance in both text and --json modes.
	createText := env.runCLI(nil, "create", "unauth-app", "--server", env.srv.URL)
	if createText.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for unauthenticated create")
	}
	if !strings.Contains(createText.Stderr, "artifact-cli login") {
		t.Fatalf("expected unauthenticated create stderr to suggest 'artifact-cli login', got:\n%s", createText.Stderr)
	}

	createJSON := env.runCLI(nil, "create", "unauth-app", "--server", env.srv.URL, "--json")
	if createJSON.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for unauthenticated create --json")
	}
	var createErr struct {
		StatusCode int    `json:"status_code"`
		Hint       string `json:"hint"`
	}
	if err := json.Unmarshal([]byte(createJSON.Stderr), &createErr); err != nil {
		t.Fatalf("decode unauthenticated create --json stderr: %v\nstderr=%s", err, createJSON.Stderr)
	}
	if createErr.StatusCode != http.StatusUnauthorized || !strings.Contains(createErr.Hint, "artifact-cli login") {
		t.Fatalf("expected 401 + login hint in create --json error, got %+v", createErr)
	}

	// 3. Log in, then logout locally -> removes config file, subsequent commands fail with login guidance.
	login1, _, _ := env.runInteractiveLogin(nil, "alice-token", "login", "--server", env.srv.URL, "--label", "temp-session")
	if login1.ExitCode != 0 {
		t.Fatalf("login failed: stdout=%s stderr=%s", login1.Stdout, login1.Stderr)
	}
	cfgPath := filepath.Join(env.xdgConfigHome, "catsco-artifacts", "config.json")
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("expected config file after login: %v", err)
	}

	logoutRes := env.runCLI(nil, "logout")
	if logoutRes.ExitCode != 0 {
		t.Fatalf("logout failed (exit=%d): stderr=%s", logoutRes.ExitCode, logoutRes.Stderr)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected config file removed after logout, stat err=%v", err)
	}

	// Idempotent second logout still succeeds.
	logoutAgain := env.runCLI(nil, "logout", "--json")
	if logoutAgain.ExitCode != 0 {
		t.Fatalf("second logout should be idempotent, got exit=%d stderr=%s", logoutAgain.ExitCode, logoutAgain.Stderr)
	}

	// After logout, whoami and create fail with login guidance.
	afterLogoutWho := env.runCLI(nil, "whoami")
	if afterLogoutWho.ExitCode == 0 || !strings.Contains(afterLogoutWho.Stderr, "artifact-cli login") {
		t.Fatalf("expected whoami after logout to fail with login hint, got exit=%d stderr=%s", afterLogoutWho.ExitCode, afterLogoutWho.Stderr)
	}
	afterLogoutCreate := env.runCLI(nil, "create", "post-logout", "--server", env.srv.URL)
	if afterLogoutCreate.ExitCode == 0 || !strings.Contains(afterLogoutCreate.Stderr, "artifact-cli login") {
		t.Fatalf("expected create after logout to fail with login hint, got exit=%d stderr=%s", afterLogoutCreate.ExitCode, afterLogoutCreate.Stderr)
	}

	// 4. Log in again, capture raw PAT, run `logout --revoke --json`, and confirm the PAT is revoked on server.
	login2, _, _ := env.runInteractiveLogin(nil, "alice-token", "login", "--server", env.srv.URL, "--label", "revoke-me")
	if login2.ExitCode != 0 {
		t.Fatalf("second login failed: stdout=%s stderr=%s", login2.Stdout, login2.Stderr)
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.json before revoke: %v", err)
	}
	var saved struct {
		Token   string `json:"token"`
		TokenID string `json:"token_id"`
	}
	if err := json.Unmarshal(rawCfg, &saved); err != nil {
		t.Fatalf("decode config.json: %v", err)
	}

	revokeRes := env.runCLI(nil, "logout", "--revoke", "--json")
	if revokeRes.ExitCode != 0 {
		t.Fatalf("logout --revoke --json failed (exit=%d): stderr=%s", revokeRes.ExitCode, revokeRes.Stderr)
	}
	var revokeOut struct {
		LoggedOut bool   `json:"logged_out"`
		Removed   bool   `json:"removed"`
		Revoked   bool   `json:"revoked"`
		TokenID   string `json:"token_id"`
	}
	if err := json.Unmarshal([]byte(revokeRes.Stdout), &revokeOut); err != nil {
		t.Fatalf("decode logout --revoke --json: %v\nstdout=%s", err, revokeRes.Stdout)
	}
	if !revokeOut.LoggedOut || !revokeOut.Removed || !revokeOut.Revoked || revokeOut.TokenID != saved.TokenID {
		t.Fatalf("unexpected logout --revoke output: %+v (want token_id=%s)", revokeOut, saved.TokenID)
	}

	// Reusing the revoked PAT must fail with 401 and actionable login hint.
	revokedUse := env.runCLI(nil, "whoami", "--server", env.srv.URL, "--token", saved.Token)
	if revokedUse.ExitCode == 0 || !strings.Contains(revokedUse.Stderr, "artifact-cli login") {
		t.Fatalf("expected revoked PAT to fail with 401 + login hint, got exit=%d stderr=%s", revokedUse.ExitCode, revokedUse.Stderr)
	}

	// 5. Root --help documents login, whoami, and logout.
	helpRes := env.runCLI(nil, "--help")
	if helpRes.ExitCode != 0 {
		t.Fatalf("--help failed: stderr=%s", helpRes.Stderr)
	}
	for _, cmd := range []string{"login", "whoami", "logout"} {
		if !strings.Contains(helpRes.Stdout, cmd) {
			t.Fatalf("expected --help output to mention %q, got:\n%s", cmd, helpRes.Stdout)
		}
	}
}

func TestCLIMultiDevicePATPortability(t *testing.T) {
	env := newCLITestEnv(t, nil)

	devAEnv := map[string]string{"XDG_CONFIG_HOME": t.TempDir()}
	devBEnv := map[string]string{"XDG_CONFIG_HOME": t.TempDir()}

	// Device A logs in as Alice, creates and deploys a private static Artifact.
	loginA, _, _ := env.runInteractiveLogin(devAEnv, "alice-token", "login", "--server", env.srv.URL, "--label", "claude-code-laptop")
	if loginA.ExitCode != 0 {
		t.Fatalf("device A login failed: stderr=%s", loginA.Stderr)
	}
	if res := env.runCLI(devAEnv, "create", "portable-app", "--title", "Portable App", "--visibility", "private"); res.ExitCode != 0 {
		t.Fatalf("device A create failed: stderr=%s", res.Stderr)
	}
	v1Dir := t.TempDir()
	writeFiles(t, v1Dir, map[string]string{
		"artifact.json": `{"title":"Portable App"}`,
		"index.html":    "<h1>v1 from device A</h1>",
		"SKILL.md":      "# Portable Guide v1",
	})
	if res := env.runCLI(devAEnv, "deploy", "portable-app", v1Dir); res.ExitCode != 0 {
		t.Fatalf("device A deploy failed: stderr=%s", res.Stderr)
	}

	// Device B logs in as Alice with its own independent PAT, lists, inspects, and deploys v2.
	loginB, _, _ := env.runInteractiveLogin(devBEnv, "alice-token", "login", "--server", env.srv.URL, "--label", "xiaoba-cloud")
	if loginB.ExitCode != 0 {
		t.Fatalf("device B login failed: stderr=%s", loginB.Stderr)
	}
	listB := env.runCLI(devBEnv, "list", "--mine", "--json")
	if listB.ExitCode != 0 || !strings.Contains(listB.Stdout, `"portable-app"`) {
		t.Fatalf("device B should see Alice's private Artifact, got exit=%d stdout=%s stderr=%s", listB.ExitCode, listB.Stdout, listB.Stderr)
	}
	v2Dir := t.TempDir()
	writeFiles(t, v2Dir, map[string]string{
		"artifact.json": `{"title":"Portable App"}`,
		"index.html":    "<h1>v2 from device B</h1>",
		"SKILL.md":      "# Portable Guide v2",
	})
	if res := env.runCLI(devBEnv, "deploy", "portable-app", v2Dir); res.ExitCode != 0 {
		t.Fatalf("device B deploy failed: stderr=%s", res.Stderr)
	}

	// Revoking Device A's PAT must NOT disrupt Device B.
	if res := env.runCLI(devAEnv, "logout", "--revoke"); res.ExitCode != 0 {
		t.Fatalf("device A logout --revoke failed: stderr=%s", res.Stderr)
	}
	inspectB := env.runCLI(devBEnv, "inspect", "portable-app", "--json")
	if inspectB.ExitCode != 0 || !strings.Contains(inspectB.Stdout, "Portable Guide v2") {
		t.Fatalf("device B should remain authenticated after device A revoke, got exit=%d stdout=%s stderr=%s",
			inspectB.ExitCode, inspectB.Stdout, inspectB.Stderr)
	}
}

func TestCLINeverLeaksSavedPATToDifferentServer(t *testing.T) {
	env := newCLITestEnv(t, nil)

	// 1. Log in to server A as Alice.
	loginRes, _, _ := env.runInteractiveLogin(nil, "alice-token", "login", "--server", env.srv.URL, "--label", "server-a-device")
	if loginRes.ExitCode != 0 {
		t.Fatalf("login to server A failed: stdout=%s stderr=%s", loginRes.Stdout, loginRes.Stderr)
	}

	// 2. Stand up an unrelated server B that records any Authorization header received.
	var receivedAuthHeaders []string
	var serverBHits int
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverBHits++
		if authHdr := r.Header.Get("Authorization"); authHdr != "" {
			receivedAuthHeaders = append(receivedAuthHeaders, r.Method+" "+r.URL.Path+": "+authHdr)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/apps":
			_, _ = w.Write([]byte(`{"artifacts":[]}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized","code":"unauthorized"}`))
		}
	}))
	t.Cleanup(serverB.Close)

	// 3. Targeting server B with whoami must fail locally without sending server A's PAT.
	whoB := env.runCLI(nil, "--server", serverB.URL, "whoami", "--json")
	if whoB.ExitCode == 0 {
		t.Fatalf("expected whoami against server B to fail without credentials, got stdout=%s", whoB.Stdout)
	}
	if len(receivedAuthHeaders) > 0 {
		t.Fatalf("saved PAT for server A leaked to server B on whoami: %v", receivedAuthHeaders)
	}

	// 4. Targeting server B with list hits server B anonymously with NO Authorization header.
	listB := env.runCLI(nil, "--server", serverB.URL, "list", "--json")
	if listB.ExitCode != 0 {
		t.Fatalf("expected anonymous list against server B to succeed, got exit=%d stderr=%s", listB.ExitCode, listB.Stderr)
	}
	if serverBHits == 0 {
		t.Fatal("expected list command to contact server B")
	}
	if len(receivedAuthHeaders) > 0 {
		t.Fatalf("saved PAT for server A leaked to server B on list: %v", receivedAuthHeaders)
	}

	// 5. Targeting server A with equivalent normalized URL (uppercase scheme + trailing slash) still loads saved PAT.
	normalizedA := strings.ToUpper(env.srv.URL) + "/"
	whoA := env.runCLI(nil, "--server", normalizedA, "whoami", "--json")
	if whoA.ExitCode != 0 || !strings.Contains(whoA.Stdout, `"user_alice"`) {
		t.Fatalf("expected normalized server A URL %q to still load saved PAT, got exit=%d stdout=%s stderr=%s",
			normalizedA, whoA.ExitCode, whoA.Stdout, whoA.Stderr)
	}

	// 6. logout --revoke against server B must NOT leak server A's PAT to server B either.
	logoutB := env.runCLI(nil, "--server", serverB.URL, "logout", "--revoke", "--json")
	if logoutB.ExitCode != 0 {
		t.Fatalf("logout --revoke against server B failed: stderr=%s", logoutB.Stderr)
	}
	if len(receivedAuthHeaders) > 0 {
		t.Fatalf("saved PAT for server A leaked to server B on logout --revoke: %v", receivedAuthHeaders)
	}
}

func TestCLILoginStartFinishFlagConflicts(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	env := newCLITestEnv(t, nil)
	cases := []struct {
		name     string
		args     []string
		wantText []string
	}{
		{
			name:     "start with finish",
			args:     []string{"login", "--server", srv.URL, "--start", "--finish", "dev_code_123"},
			wantText: []string{"--start", "--finish"},
		},
		{
			name:     "start with token",
			args:     []string{"login", "--server", srv.URL, "--start", "--token", "alice-token"},
			wantText: []string{"--start", "--token"},
		},
		{
			name:     "finish with token",
			args:     []string{"login", "--server", srv.URL, "--finish", "dev_code_123", "--token", "alice-token"},
			wantText: []string{"--finish", "--token"},
		},
		{
			name:     "empty finish value",
			args:     []string{"login", "--server", srv.URL, "--finish", "   "},
			wantText: []string{"--finish", "empty"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := env.runCLI(nil, tc.args...)
			if res.ExitCode != 2 {
				t.Fatalf("expected usage exit code 2 for %v, got exit=%d stdout=%q stderr=%q", tc.args, res.ExitCode, res.Stdout, res.Stderr)
			}
			for _, want := range tc.wantText {
				if !strings.Contains(res.Stderr, want) {
					t.Fatalf("expected stderr for %v to contain %q, got:\n%s", tc.args, want, res.Stderr)
				}
			}
		})
	}

	if hits != 0 {
		t.Fatalf("expected conflicting login flags to fail fast without contacting server, got %d requests", hits)
	}
}

func TestCLILoginStartNonBlocking(t *testing.T) {
	var startCalls, pollCalls int
	var gotLabels []string
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/auth/device/start":
			startCalls++
			var req contract.DeviceStartRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			gotLabels = append(gotLabels, req.Label)
			_ = json.NewEncoder(w).Encode(contract.DeviceStartResponse{
				DeviceCode:      "dev_code_nonblocking_abc123",
				UserCode:        "WXYZ-2345",
				VerificationURL: "http://example.test/cli-auth?code=WXYZ-2345",
				ExpiresIn:       600,
				Interval:        2,
			})
		case "/v1/auth/device/poll":
			pollCalls++
			http.Error(w, "poll must not be called by --start", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mockSrv.Close)

	env := newCLITestEnv(t, nil)
	cfgPath := filepath.Join(env.xdgConfigHome, "catsco-artifacts", "config.json")

	// 1. JSON mode: emits a single JSON object with all 5 fields and exits 0 immediately without polling.
	jsonRes := env.runCLI(nil, "login", "--start", "--server", mockSrv.URL, "--label", "agent-xiaoba", "--json")
	if jsonRes.ExitCode != 0 {
		t.Fatalf("login --start --json failed (exit=%d): stdout=%q stderr=%q", jsonRes.ExitCode, jsonRes.Stdout, jsonRes.Stderr)
	}
	if strings.TrimSpace(jsonRes.Stderr) != "" {
		t.Fatalf("expected empty stderr for login --start --json, got %q", jsonRes.Stderr)
	}
	var startOut contract.DeviceStartResponse
	if err := json.Unmarshal([]byte(jsonRes.Stdout), &startOut); err != nil {
		t.Fatalf("expected single valid JSON object on stdout, err=%v stdout=%q", err, jsonRes.Stdout)
	}
	if startOut.VerificationURL != "http://example.test/cli-auth?code=WXYZ-2345" ||
		startOut.UserCode != "WXYZ-2345" ||
		startOut.DeviceCode != "dev_code_nonblocking_abc123" ||
		startOut.ExpiresIn != 600 ||
		startOut.Interval != 2 {
		t.Fatalf("unexpected login --start --json output: %+v", startOut)
	}

	// 2. Text mode: prints human-readable verification_url, user_code, device_code, expires_in, interval and exits 0.
	textRes := env.runCLI(nil, "login", "--start", "--server", mockSrv.URL, "--label", "agent-codex")
	if textRes.ExitCode != 0 {
		t.Fatalf("login --start text failed (exit=%d): stdout=%q stderr=%q", textRes.ExitCode, textRes.Stdout, textRes.Stderr)
	}
	for _, want := range []string{
		"http://example.test/cli-auth?code=WXYZ-2345",
		"WXYZ-2345",
		"dev_code_nonblocking_abc123",
		"600",
		"2",
	} {
		if !strings.Contains(textRes.Stdout, want) {
			t.Fatalf("expected login --start text output to contain %q, got:\n%s", want, textRes.Stdout)
		}
	}

	if startCalls != 2 || pollCalls != 0 {
		t.Fatalf("expected 2 start calls and 0 poll calls, got start=%d poll=%d", startCalls, pollCalls)
	}
	if len(gotLabels) != 2 || gotLabels[0] != "agent-xiaoba" || gotLabels[1] != "agent-codex" {
		t.Fatalf("expected labels forwarded to device/start, got %v", gotLabels)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected login --start not to create config.json, stat err=%v", err)
	}
}

func TestCLILoginTwoStepStartApproveFinishAndWhoAmI(t *testing.T) {
	env := newCLITestEnv(t, nil)

	// 1. JSON two-step flow: --start -> browser approval -> --finish -> config.json (0600) -> whoami.
	startRes := env.runCLI(nil, "login", "--start", "--server", env.srv.URL, "--label", "agent-turn-1", "--json")
	if startRes.ExitCode != 0 {
		t.Fatalf("login --start --json failed (exit=%d): stdout=%s stderr=%s", startRes.ExitCode, startRes.Stdout, startRes.Stderr)
	}
	var startOut contract.DeviceStartResponse
	if err := json.Unmarshal([]byte(startRes.Stdout), &startOut); err != nil {
		t.Fatalf("decode login --start --json: %v\nstdout=%s", err, startRes.Stdout)
	}
	if !strings.HasPrefix(startOut.VerificationURL, env.srv.URL+"/cli-auth?code=") {
		t.Fatalf("unexpected verification_url: %q", startOut.VerificationURL)
	}
	if !userCodePattern.MatchString(startOut.UserCode) || strings.TrimSpace(startOut.DeviceCode) == "" {
		t.Fatalf("unexpected start codes: %+v", startOut)
	}
	if startOut.ExpiresIn <= 0 || startOut.Interval <= 0 {
		t.Fatalf("expected positive expires_in and interval, got %+v", startOut)
	}

	// Simulate Visitor browser approval between turns.
	env.approveDeviceCode("alice-token", startOut.UserCode, "")

	// Turn 2: Agent completes login with --finish <device_code>.
	finishRes := env.runCLI(nil, "login", "--finish", startOut.DeviceCode, "--server", env.srv.URL, "--json")
	if finishRes.ExitCode != 0 {
		t.Fatalf("login --finish --json failed (exit=%d): stdout=%s stderr=%s", finishRes.ExitCode, finishRes.Stdout, finishRes.Stderr)
	}
	var finishOut struct {
		Authenticated bool   `json:"authenticated"`
		Server        string `json:"server"`
		UserID        string `json:"user_id"`
		DisplayName   string `json:"display_name"`
		AuthMethod    string `json:"auth_method"`
		TokenID       string `json:"token_id"`
		Label         string `json:"label"`
		ConfigPath    string `json:"config_path"`
	}
	if err := json.Unmarshal([]byte(finishRes.Stdout), &finishOut); err != nil {
		t.Fatalf("decode login --finish --json: %v\nstdout=%s", err, finishRes.Stdout)
	}
	if !finishOut.Authenticated || finishOut.Server != env.srv.URL ||
		finishOut.UserID != "user_alice" || finishOut.DisplayName != "Alice" ||
		finishOut.AuthMethod != "pat" || finishOut.TokenID == "" || finishOut.Label != "agent-turn-1" {
		t.Fatalf("unexpected login --finish --json output: %+v", finishOut)
	}

	// Verify persisted config file with 0600 permissions and all required credential fields.
	cfgPath := filepath.Join(env.xdgConfigHome, "catsco-artifacts", "config.json")
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("expected config file at %s: %v", cfgPath, err)
	}
	if goruntime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("expected config file permissions 0600, got %o", info.Mode().Perm())
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	var savedCfg struct {
		Server      string `json:"server"`
		Token       string `json:"token"`
		UserID      string `json:"user_id"`
		DisplayName string `json:"display_name"`
		TokenID     string `json:"token_id"`
		Label       string `json:"label"`
	}
	if err := json.Unmarshal(rawCfg, &savedCfg); err != nil {
		t.Fatalf("decode config.json: %v\nraw=%s", err, string(rawCfg))
	}
	if savedCfg.Server != env.srv.URL || !strings.HasPrefix(savedCfg.Token, contract.PATPrefix) ||
		savedCfg.UserID != "user_alice" || savedCfg.DisplayName != "Alice" ||
		savedCfg.TokenID != finishOut.TokenID || savedCfg.Label != "agent-turn-1" {
		t.Fatalf("unexpected persisted config.json: %+v", savedCfg)
	}

	// Subsequent whoami succeeds using persisted config without --server or --token.
	whoRes := env.runCLI(nil, "whoami", "--json")
	if whoRes.ExitCode != 0 {
		t.Fatalf("whoami after --finish failed (exit=%d): stderr=%s", whoRes.ExitCode, whoRes.Stderr)
	}
	if !strings.Contains(whoRes.Stdout, `"user_alice"`) || !strings.Contains(whoRes.Stdout, `"agent-turn-1"`) {
		t.Fatalf("unexpected whoami output after --finish: %s", whoRes.Stdout)
	}

	// 2. Human-readable text flow on an isolated XDG_CONFIG_HOME.
	textEnv := map[string]string{"XDG_CONFIG_HOME": t.TempDir()}
	startText := env.runCLI(textEnv, "login", "--start", "--server", env.srv.URL, "--label", "agent-text")
	if startText.ExitCode != 0 {
		t.Fatalf("login --start text failed (exit=%d): stderr=%s", startText.ExitCode, startText.Stderr)
	}
	uMatch := userCodePattern.FindStringSubmatch(startText.Stdout)
	if len(uMatch) < 2 {
		t.Fatalf("could not find user_code in login --start text output:\n%s", startText.Stdout)
	}
	devCodePattern := regexp.MustCompile(`(?m)^Device code:\s+(\S+)\s*$`)
	dMatch := devCodePattern.FindStringSubmatch(startText.Stdout)
	if len(dMatch) < 2 {
		t.Fatalf("could not find device_code in login --start text output:\n%s", startText.Stdout)
	}

	env.approveDeviceCode("bob-token", uMatch[1], "")

	finishText := env.runCLI(textEnv, "login", "--finish", dMatch[1], "--server", env.srv.URL)
	if finishText.ExitCode != 0 {
		t.Fatalf("login --finish text failed (exit=%d): stdout=%s stderr=%s", finishText.ExitCode, finishText.Stdout, finishText.Stderr)
	}
	for _, want := range []string{"Logged in as Bob (user_bob)", env.srv.URL, "agent-text"} {
		if !strings.Contains(finishText.Stdout, want) {
			t.Fatalf("expected login --finish text output to contain %q, got:\n%s", want, finishText.Stdout)
		}
	}
	bobWho := env.runCLI(textEnv, "whoami")
	if bobWho.ExitCode != 0 || !strings.Contains(bobWho.Stdout, "user_bob") {
		t.Fatalf("expected whoami after text --finish to identify Bob, got exit=%d stdout=%s stderr=%s", bobWho.ExitCode, bobWho.Stdout, bobWho.Stderr)
	}
}

func TestCLILoginFinishPollingIntervalAndTimeout(t *testing.T) {
	// 1. Poll transitions from pending (interval=1) to approved -> succeeds and persists credentials.
	var pollTimes []time.Time
	approveOnSecond := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/auth/device/poll" {
			http.NotFound(w, r)
			return
		}
		pollTimes = append(pollTimes, time.Now())
		if len(pollTimes) == 1 {
			_ = json.NewEncoder(w).Encode(contract.DevicePollResponse{
				Status:   contract.DeviceCodeStatusPending,
				Interval: 1,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(contract.DevicePollResponse{
			Status:      contract.DeviceCodeStatusApproved,
			Token:       "catsco_pat_polled_secret_value",
			TokenID:     "tok_polled_1",
			TokenPrefix: "catsco_pat_polled",
			Label:       "polled-device",
			UserID:      "user_alice",
			DisplayName: "Alice",
		})
	}))
	t.Cleanup(approveOnSecond.Close)

	env := newCLITestEnv(t, nil)
	pollEnv := map[string]string{"XDG_CONFIG_HOME": t.TempDir()}
	res := env.runCLI(pollEnv, "login", "--finish", "dev_pending_then_ok", "--server", approveOnSecond.URL, "--timeout", "5s", "--json")
	if res.ExitCode != 0 {
		t.Fatalf("expected --finish to poll until approved, got exit=%d stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if len(pollTimes) != 2 {
		t.Fatalf("expected exactly 2 poll attempts, got %d", len(pollTimes))
	}
	if gap := pollTimes[1].Sub(pollTimes[0]); gap < 800*time.Millisecond {
		t.Fatalf("expected --finish to honor server poll interval (~1s), got gap=%v", gap)
	}

	// 2. Always pending -> honors --timeout and fails cleanly without writing config.
	var timeoutPolls int
	alwaysPending := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/auth/device/poll" {
			http.NotFound(w, r)
			return
		}
		timeoutPolls++
		_ = json.NewEncoder(w).Encode(contract.DevicePollResponse{
			Status:   contract.DeviceCodeStatusPending,
			Interval: 1,
		})
	}))
	t.Cleanup(alwaysPending.Close)

	timeoutXDG := t.TempDir()
	start := time.Now()
	timeoutRes := env.runCLI(map[string]string{"XDG_CONFIG_HOME": timeoutXDG},
		"login", "--finish", "dev_always_pending", "--server", alwaysPending.URL, "--timeout", "300ms",
	)
	elapsed := time.Since(start)
	if timeoutRes.ExitCode == 0 {
		t.Fatalf("expected non-zero exit when --finish times out, got stdout=%s", timeoutRes.Stdout)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("expected --finish --timeout 300ms to fail promptly, took %v", elapsed)
	}
	if timeoutPolls < 1 {
		t.Fatalf("expected at least 1 poll attempt before timeout, got %d", timeoutPolls)
	}
	if !strings.Contains(strings.ToLower(timeoutRes.Stderr), "timed out") {
		t.Fatalf("expected timeout error message on stderr, got:\n%s", timeoutRes.Stderr)
	}
	if _, err := os.Stat(filepath.Join(timeoutXDG, "catsco-artifacts", "config.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no config.json written on timeout, stat err=%v", err)
	}
}

func TestCLILoginFinishExpiredReplayedAndUnknownErrors(t *testing.T) {
	env := newCLITestEnv(t, nil)

	// 1. Complete a valid two-step login first so we can verify replay & errors never clobber saved config.
	startRes := env.runCLI(nil, "login", "--start", "--server", env.srv.URL, "--label", "replay-check", "--json")
	if startRes.ExitCode != 0 {
		t.Fatalf("login --start failed: stderr=%s", startRes.Stderr)
	}
	var startOut contract.DeviceStartResponse
	if err := json.Unmarshal([]byte(startRes.Stdout), &startOut); err != nil {
		t.Fatalf("decode start output: %v", err)
	}
	env.approveDeviceCode("alice-token", startOut.UserCode, "")

	firstFinish := env.runCLI(nil, "login", "--finish", startOut.DeviceCode, "--server", env.srv.URL, "--json")
	if firstFinish.ExitCode != 0 {
		t.Fatalf("first login --finish failed: stderr=%s", firstFinish.Stderr)
	}

	// 2. Replaying the already-consumed device_code fails with a clear actionable error (text and --json).
	replayText := env.runCLI(nil, "login", "--finish", startOut.DeviceCode, "--server", env.srv.URL)
	if replayText.ExitCode == 0 {
		t.Fatalf("expected non-zero exit on replayed device_code (text), got stdout=%s", replayText.Stdout)
	}
	if !strings.Contains(strings.ToLower(replayText.Stderr), "consumed") || !strings.Contains(replayText.Stderr, "artifact-cli login --start") {
		t.Fatalf("expected actionable consumed-code error on stderr, got:\n%s", replayText.Stderr)
	}

	replayJSON := env.runCLI(nil, "login", "--finish", startOut.DeviceCode, "--server", env.srv.URL, "--json")
	if replayJSON.ExitCode == 0 {
		t.Fatalf("expected non-zero exit on replayed device_code (--json), got stdout=%s", replayJSON.Stdout)
	}
	var replayErr struct {
		StatusCode int    `json:"status_code"`
		Code       string `json:"code"`
		Error      string `json:"error"`
		Hint       string `json:"hint"`
	}
	if err := json.Unmarshal([]byte(replayJSON.Stderr), &replayErr); err != nil {
		t.Fatalf("decode replay --json stderr: %v\nstderr=%s", err, replayJSON.Stderr)
	}
	if replayErr.StatusCode != http.StatusGone || replayErr.Code != "device_code_consumed" || !strings.Contains(replayErr.Hint, "artifact-cli login --start") {
		t.Fatalf("expected 410 device_code_consumed + actionable hint, got %+v", replayErr)
	}

	// 3. Unknown device_code fails with 404 and actionable hint.
	unknownJSON := env.runCLI(nil, "login", "--finish", "does_not_exist_code", "--server", env.srv.URL, "--json")
	if unknownJSON.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for unknown device_code, got stdout=%s", unknownJSON.Stdout)
	}
	var unknownErr struct {
		StatusCode int    `json:"status_code"`
		Code       string `json:"code"`
		Hint       string `json:"hint"`
	}
	if err := json.Unmarshal([]byte(unknownJSON.Stderr), &unknownErr); err != nil {
		t.Fatalf("decode unknown --json stderr: %v\nstderr=%s", err, unknownJSON.Stderr)
	}
	if unknownErr.StatusCode != http.StatusNotFound || !strings.Contains(unknownErr.Hint, "artifact-cli login --start") {
		t.Fatalf("expected 404 + actionable hint for unknown device_code, got %+v", unknownErr)
	}

	// 4. Expired device_code (HTTP 200 status=expired) fails immediately with actionable error (text and --json).
	expiredSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/auth/device/poll" {
			_ = json.NewEncoder(w).Encode(contract.DevicePollResponse{
				Status: contract.DeviceCodeStatusExpired,
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(expiredSrv.Close)

	expiredText := env.runCLI(nil, "login", "--finish", "expired_dev_code", "--server", expiredSrv.URL)
	if expiredText.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for expired device_code (text), got stdout=%s", expiredText.Stdout)
	}
	if !strings.Contains(strings.ToLower(expiredText.Stderr), "expired") || !strings.Contains(expiredText.Stderr, "artifact-cli login --start") {
		t.Fatalf("expected actionable expired error on stderr, got:\n%s", expiredText.Stderr)
	}

	expiredJSON := env.runCLI(nil, "login", "--finish", "expired_dev_code", "--server", expiredSrv.URL, "--json")
	if expiredJSON.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for expired device_code (--json), got stdout=%s", expiredJSON.Stdout)
	}
	var expiredErr struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(expiredJSON.Stderr), &expiredErr); err != nil {
		t.Fatalf("decode expired --json stderr: %v\nstderr=%s", err, expiredJSON.Stderr)
	}
	if !strings.Contains(strings.ToLower(expiredErr.Error), "expired") || !strings.Contains(expiredErr.Error, "artifact-cli login --start") {
		t.Fatalf("expected actionable expired JSON error, got %+v", expiredErr)
	}

	// 5. Existing valid Alice config must remain intact after all failed --finish attempts.
	stillAlice := env.runCLI(nil, "whoami", "--json")
	if stillAlice.ExitCode != 0 || !strings.Contains(stillAlice.Stdout, `"user_alice"`) {
		t.Fatalf("expected existing Alice config preserved after failed --finish calls, got exit=%d stdout=%s stderr=%s",
			stillAlice.ExitCode, stillAlice.Stdout, stillAlice.Stderr)
	}
}
