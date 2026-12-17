package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/gitrepo"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

var cliBinaryPath string

func TestMain(m *testing.M) {
	tmpDir, err := os.MkdirTemp("", "artifact-cli-e2e-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create temp dir for cli binary: %v\n", err)
		os.Exit(1)
	}

	binName := "artifact-cli"
	if goruntime.GOOS == "windows" {
		binName += ".exe"
	}
	cliBinaryPath = filepath.Join(tmpDir, binName)

	buildCmd := exec.Command("go", "build", "-o", cliBinaryPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build artifact-cli failed: %v\n%s\n", err, string(out))
		_ = os.RemoveAll(tmpDir)
		os.Exit(1)
	}

	code := m.Run()
	_ = os.RemoveAll(tmpDir)
	os.Exit(code)
}

type stubRuntimeDriver struct {
	mu          sync.Mutex
	endpoints   map[string]string // releaseID -> endpoint URL
	runtimeLogs map[string]string // releaseID -> live container runtime logs
	onStart     func(spec runtime.StartSpec) (runtime.Instance, error)
}

func newStubRuntimeDriver(onStart func(spec runtime.StartSpec) (runtime.Instance, error)) *stubRuntimeDriver {
	return &stubRuntimeDriver{
		endpoints:   make(map[string]string),
		runtimeLogs: make(map[string]string),
		onStart:     onStart,
	}
}

func (d *stubRuntimeDriver) Start(_ context.Context, spec runtime.StartSpec) (runtime.Instance, error) {
	d.mu.Lock()
	fn := d.onStart
	d.mu.Unlock()
	if fn == nil {
		return runtime.Instance{}, errors.New("no runtime start handler configured")
	}
	inst, err := fn(spec)
	if err != nil {
		return inst, err
	}
	d.mu.Lock()
	d.endpoints[spec.ReleaseID] = inst.Endpoint
	d.mu.Unlock()
	return inst, nil
}

func (d *stubRuntimeDriver) Stop(_ context.Context, _, releaseID string) error {
	d.mu.Lock()
	delete(d.endpoints, releaseID)
	delete(d.runtimeLogs, releaseID)
	d.mu.Unlock()
	return nil
}

func (d *stubRuntimeDriver) ResolveEndpoint(_ context.Context, _, releaseID string) (string, error) {
	d.mu.Lock()
	ep, ok := d.endpoints[releaseID]
	d.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("no running instance for release %s", releaseID)
	}
	return ep, nil
}

func (d *stubRuntimeDriver) SetRuntimeLogs(releaseID, logs string) {
	d.mu.Lock()
	d.runtimeLogs[releaseID] = logs
	d.mu.Unlock()
}

func (d *stubRuntimeDriver) Logs(_ context.Context, _, releaseID string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.runtimeLogs[releaseID], nil
}

func (d *stubRuntimeDriver) SetAlwaysOn(_ string, _ bool) {}

func (d *stubRuntimeDriver) Status(artifactID, releaseID string) (runtime.InstanceStatus, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.endpoints[releaseID]; !ok {
		return runtime.InstanceStatus{}, false
	}
	return runtime.InstanceStatus{
		ArtifactID: artifactID,
		ReleaseID:  releaseID,
		State:      runtime.StateRunning,
	}, true
}

func (d *stubRuntimeDriver) Close() error { return nil }

type cliTestEnv struct {
	t             *testing.T
	srv           *httptest.Server
	driver        runtime.Driver
	homeDir       string
	xdgConfigHome string
}

func newCLITestEnv(t *testing.T, driver runtime.Driver) *cliTestEnv {
	t.Helper()
	dataDir := t.TempDir()
	homeDir := t.TempDir()
	xdgConfigHome := filepath.Join(homeDir, "xdg")
	st, err := store.OpenSQLite(filepath.Join(dataDir, "test.db"))
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	verifier := auth.NewDevVerifier()
	verifier.AddUser("alice-token", "user_alice", "Alice")
	verifier.AddUser("bob-token", "user_bob", "Bob")
	verifier.AddUser("carol-token", "user_carol", "Carol")
	verifier.AddFriend("user_alice", "user_bob")

	gitMgr := gitrepo.NewManager(dataDir)
	pipeline := release.NewPipeline(release.Config{
		Store:     st,
		DataDir:   dataDir,
		Driver:    driver,
		Committer: gitMgr,
	})

	handler := server.New(server.Config{
		Store:    st,
		Auth:     verifier,
		Pipeline: pipeline,
		Driver:   driver,
		Git:      gitMgr,
		Domain:   "example.test",
		Scheme:   "http",
	})

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return &cliTestEnv{
		t:             t,
		srv:           srv,
		driver:        driver,
		homeDir:       homeDir,
		xdgConfigHome: xdgConfigHome,
	}
}

type cliResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

func (e *cliTestEnv) buildCLIEnv(envVars map[string]string) []string {
	stripped := map[string]bool{
		"ARTIFACT_SERVER":     true,
		"ARTIFACT_SERVER_URL": true,
		"ARTIFACT_TOKEN":      true,
		"ARTIFACT_CONFIG":     true,
		"XDG_CONFIG_HOME":     true,
		"HOME":                true,
		"USERPROFILE":         true,
	}
	overrides := map[string]string{
		"HOME":            e.homeDir,
		"USERPROFILE":     e.homeDir,
		"XDG_CONFIG_HOME": e.xdgConfigHome,
	}
	for k, v := range envVars {
		stripped[strings.ToUpper(k)] = true
		overrides[k] = v
	}

	var env []string
	for _, entry := range os.Environ() {
		k, _, ok := strings.Cut(entry, "=")
		if ok && stripped[strings.ToUpper(k)] {
			continue
		}
		env = append(env, entry)
	}
	for k, v := range overrides {
		if v == "" && (strings.EqualFold(k, "XDG_CONFIG_HOME") || strings.EqualFold(k, "ARTIFACT_TOKEN") || strings.EqualFold(k, "ARTIFACT_SERVER") || strings.EqualFold(k, "ARTIFACT_SERVER_URL") || strings.EqualFold(k, "ARTIFACT_CONFIG")) {
			// Explicitly unset when caller passes empty string.
			continue
		}
		env = append(env, k+"="+v)
	}
	return env
}

func (e *cliTestEnv) runCLI(envVars map[string]string, args ...string) cliResult {
	e.t.Helper()
	cmd := exec.Command(cliBinaryPath, args...)
	cmd.Env = e.buildCLIEnv(envVars)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			e.t.Fatalf("execute artifact-cli %v: %v", args, err)
		}
	}
	return cliResult{
		ExitCode: exitCode,
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
	}
}

func (e *cliTestEnv) fetchSubdomain(slug, reqPath, token string) (int, string) {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodGet, e.srv.URL+reqPath, nil)
	if err != nil {
		e.t.Fatalf("new subdomain request: %v", err)
	}
	req.Host = slug + ".artifact.example.test"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("do subdomain request: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read subdomain body: %v", err)
	}
	return resp.StatusCode, string(body)
}

func TestCLICreateAndList(t *testing.T) {
	env := newCLITestEnv(t, nil)

	// 1. Create a public Artifact using --json and global flags before subcommand.
	res := env.runCLI(nil,
		"--server", env.srv.URL,
		"--token", "alice-token",
		"--json",
		"create", "notes-public",
		"--title", "Public Notes",
		"--description", "Shared notes app",
		"--visibility", "public",
	)
	if res.ExitCode != 0 {
		t.Fatalf("create --json failed (exit=%d): stderr=%s stdout=%s", res.ExitCode, res.Stderr, res.Stdout)
	}
	var pubArt contract.Artifact
	if err := json.Unmarshal([]byte(res.Stdout), &pubArt); err != nil {
		t.Fatalf("decode create --json stdout %q: %v", res.Stdout, err)
	}
	if pubArt.ID == "" || pubArt.Slug != "notes-public" || pubArt.Title != "Public Notes" || pubArt.Visibility != contract.VisibilityPublic {
		t.Fatalf("unexpected created artifact: %+v", pubArt)
	}

	// 2. Create a private Artifact using env vars + human/agent text mode.
	res = env.runCLI(map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}, "create", "--slug", "secret-pad", "--title", "Secret Pad", "--visibility", "private")
	if res.ExitCode != 0 {
		t.Fatalf("create text mode failed (exit=%d): stderr=%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "secret-pad") || !strings.Contains(res.Stdout, "Secret Pad") || !strings.Contains(res.Stdout, "art_") {
		t.Fatalf("expected artifact details in text output, got:\n%s", res.Stdout)
	}

	// 3. List all visible Artifacts as Alice in --json mode (flags after subcommand).
	res = env.runCLI(nil, "list", "--server", env.srv.URL, "--token", "alice-token", "--mine", "--json")
	if res.ExitCode != 0 {
		t.Fatalf("list --json failed (exit=%d): stderr=%s", res.ExitCode, res.Stderr)
	}
	var listResp contract.ListArtifactsResponse
	if err := json.Unmarshal([]byte(res.Stdout), &listResp); err != nil {
		t.Fatalf("decode list --json stdout %q: %v", res.Stdout, err)
	}
	if len(listResp.Artifacts) != 2 {
		t.Fatalf("expected 2 artifacts for alice, got %d: %+v", len(listResp.Artifacts), listResp.Artifacts)
	}

	// 4. List public Artifacts anonymously in text mode.
	res = env.runCLI(map[string]string{"ARTIFACT_SERVER_URL": env.srv.URL}, "list", "--visibility", "public")
	if res.ExitCode != 0 {
		t.Fatalf("list text mode failed (exit=%d): stderr=%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "notes-public") || strings.Contains(res.Stdout, "secret-pad") {
		t.Fatalf("expected only notes-public in anonymous public list, got:\n%s", res.Stdout)
	}

	// 5. Creating without auth exits non-zero.
	res = env.runCLI(map[string]string{"ARTIFACT_SERVER_URL": env.srv.URL}, "create", "unauth-app")
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code for unauthenticated create, got 0 (stdout=%s)", res.Stdout)
	}

	// 6. Create from starter template (`--template static`) immediately scaffolds and serves live HTML.
	tplRes := env.runCLI(map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}, "create", "starter-html", "--title", "Starter HTML", "--visibility", "public", "--template", "static", "--json")
	if tplRes.ExitCode != 0 {
		t.Fatalf("create --template static failed (exit=%d): stderr=%s stdout=%s", tplRes.ExitCode, tplRes.Stderr, tplRes.Stdout)
	}
	var tplArt contract.Artifact
	if err := json.Unmarshal([]byte(tplRes.Stdout), &tplArt); err != nil {
		t.Fatalf("decode create --template json: %v\nstdout=%s", err, tplRes.Stdout)
	}
	if tplArt.Mode != contract.HostingModeStatic || tplArt.LiveReleaseID == "" {
		t.Fatalf("expected live static Artifact from --template static, got %+v", tplArt)
	}
	status, body := env.fetchSubdomain(tplArt.Slug, "/", "")
	if status != http.StatusOK || !strings.Contains(strings.ToLower(body), "<!doctype html>") {
		t.Fatalf("expected live static template HTML on subdomain, got %d %q", status, body)
	}
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
}

func TestCLIDeployStaticAndBrokenPreservesLiveRelease(t *testing.T) {
	env := newCLITestEnv(t, nil)
	baseEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}

	// Create static Artifact.
	res := env.runCLI(baseEnv, "create", "static-site", "--title", "Static Site", "--visibility", "public", "--json")
	if res.ExitCode != 0 {
		t.Fatalf("create failed: %s", res.Stderr)
	}
	var art contract.Artifact
	if err := json.Unmarshal([]byte(res.Stdout), &art); err != nil {
		t.Fatalf("decode create response: %v", err)
	}

	// Deploy valid v1 static directory containing a .git directory that MUST be skipped.
	v1Dir := t.TempDir()
	writeFiles(t, v1Dir, map[string]string{
		"index.html":    "<h1>Static V1 Live</h1>",
		"artifact.json": `{"title":"Static Site"}`,
		".git/config":   "[core]\n\trepositoryformatversion = 0\n",
		".git/HEAD":     "ref: refs/heads/main\n",
	})

	res = env.runCLI(baseEnv, "deploy", art.ID, v1Dir, "--json")
	if res.ExitCode != 0 {
		t.Fatalf("deploy v1 failed (exit=%d): stderr=%s stdout=%s", res.ExitCode, res.Stderr, res.Stdout)
	}
	var v1Deploy contract.DeployResponse
	if err := json.Unmarshal([]byte(res.Stdout), &v1Deploy); err != nil {
		t.Fatalf("decode v1 deploy json: %v\nstdout=%s", err, res.Stdout)
	}
	if v1Deploy.Release.Version != 1 || v1Deploy.Release.Mode != contract.HostingModeStatic || v1Deploy.Release.Status != contract.ReleaseStatusLive {
		t.Fatalf("unexpected v1 release: %+v", v1Deploy.Release)
	}

	// Live subdomain serves v1 HTML and does NOT expose .git/config.
	status, body := env.fetchSubdomain(art.Slug, "/", "")
	if status != http.StatusOK || !strings.Contains(body, "Static V1 Live") {
		t.Fatalf("expected v1 static HTML, got %d %q", status, body)
	}
	gitStatus, _ := env.fetchSubdomain(art.Slug, "/.git/config", "")
	if gitStatus != http.StatusNotFound {
		t.Fatalf("expected /.git/config to be skipped (404), got %d", gitStatus)
	}

	// Deploy deliberately broken static Artifact (missing index.html).
	brokenDir := t.TempDir()
	writeFiles(t, brokenDir, map[string]string{
		"artifact.json": `{"title":"Broken Static"}`,
		"readme.txt":    "no index.html here",
	})
	res = env.runCLI(baseEnv, "deploy", art.ID, brokenDir)
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code for broken static deploy, got 0 (stdout=%s)", res.Stdout)
	}
	if !strings.Contains(res.Stderr, "index.html") {
		t.Fatalf("expected stderr to mention missing index.html, got:\n%s", res.Stderr)
	}

	// Live Release must remain untouched at v1.
	status, body = env.fetchSubdomain(art.Slug, "/", "")
	if status != http.StatusOK || !strings.Contains(body, "Static V1 Live") {
		t.Fatalf("live release was not preserved after broken deploy: got %d %q", status, body)
	}

	// `artifact-cli logs` (text and --json) returns exact failure output.
	logsJSONRes := env.runCLI(baseEnv, "logs", art.ID, "--json")
	if logsJSONRes.ExitCode != 0 {
		t.Fatalf("logs --json failed (exit=%d): stderr=%s", logsJSONRes.ExitCode, logsJSONRes.Stderr)
	}
	var logsResp contract.ReleaseLogsResponse
	if err := json.Unmarshal([]byte(logsJSONRes.Stdout), &logsResp); err != nil {
		t.Fatalf("decode logs --json: %v\nstdout=%s", err, logsJSONRes.Stdout)
	}
	if logsResp.Status != contract.ReleaseStatusFailed || !strings.Contains(logsResp.BuildLog, "index.html") {
		t.Fatalf("expected failed release log mentioning index.html, got: %+v", logsResp)
	}

	logsTextRes := env.runCLI(baseEnv, "logs", art.ID)
	if logsTextRes.ExitCode != 0 {
		t.Fatalf("logs text failed (exit=%d): stderr=%s", logsTextRes.ExitCode, logsTextRes.Stderr)
	}
	if !strings.Contains(logsTextRes.Stdout, logsResp.ReleaseID) || !strings.Contains(logsTextRes.Stdout, "index.html") {
		t.Fatalf("expected text logs to contain release ID and failure log, got:\n%s", logsTextRes.Stdout)
	}
}

func TestCLIDeployDynamicAndCrashingPreservesLiveRelease(t *testing.T) {
	v1Backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("dynamic-v1-ok"))
	}))
	t.Cleanup(v1Backend.Close)

	const crashLog = "npm start\nFATAL: missing required env DATABASE_URL\nError: process exited with code 1"
	const liveRuntimeLog = "v1 server ready: listening on :3000\nGET /healthz 200"
	var driver *stubRuntimeDriver
	driver = newStubRuntimeDriver(func(spec runtime.StartSpec) (runtime.Instance, error) {
		if strings.Contains(spec.Manifest.Start, "crash") {
			return runtime.Instance{
				ReleaseID: spec.ReleaseID,
				BuildLog:  crashLog,
			}, errors.New("container exited before passing healthcheck")
		}
		driver.SetRuntimeLogs(spec.ReleaseID, liveRuntimeLog)
		return runtime.Instance{
			ReleaseID: spec.ReleaseID,
			Endpoint:  v1Backend.URL,
			BuildLog:  "built and started dynamic v1",
		}, nil
	})

	env := newCLITestEnv(t, driver)
	baseEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}

	res := env.runCLI(baseEnv, "create", "dyn-service", "--title", "Dynamic Service", "--visibility", "public", "--json")
	if res.ExitCode != 0 {
		t.Fatalf("create failed: %s", res.Stderr)
	}
	var art contract.Artifact
	if err := json.Unmarshal([]byte(res.Stdout), &art); err != nil {
		t.Fatalf("decode create: %v", err)
	}

	// Deploy healthy dynamic v1 in text mode.
	v1Dir := t.TempDir()
	writeFiles(t, v1Dir, map[string]string{
		"artifact.json": `{"title":"Dynamic Service","start":"node server.js","port":3000}`,
		"server.js":     "console.log('ok')",
	})
	res = env.runCLI(baseEnv, "deploy", art.ID, v1Dir)
	if res.ExitCode != 0 {
		t.Fatalf("deploy dynamic v1 text failed (exit=%d): stderr=%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "dynamic") || !strings.Contains(res.Stdout, "live") {
		t.Fatalf("expected deploy text output to include mode and status, got:\n%s", res.Stdout)
	}

	status, body := env.fetchSubdomain(art.Slug, "/", "")
	if status != http.StatusOK || body != "dynamic-v1-ok" {
		t.Fatalf("expected dynamic-v1-ok, got %d %q", status, body)
	}

	// Deploy deliberately crashing dynamic v2 with --json error output.
	crashDir := t.TempDir()
	writeFiles(t, crashDir, map[string]string{
		"artifact.json": `{"title":"Dynamic Service","start":"node crash.js","port":3000}`,
		"crash.js":      "process.exit(1)",
	})
	res = env.runCLI(baseEnv, "deploy", art.ID, crashDir, "--json")
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code for crashing dynamic deploy, got 0 (stdout=%s)", res.Stdout)
	}
	var errEnv struct {
		Error     string `json:"error"`
		Code      string `json:"code"`
		ReleaseID string `json:"release_id"`
		BuildLog  string `json:"build_log"`
	}
	if err := json.Unmarshal([]byte(res.Stderr), &errEnv); err != nil {
		t.Fatalf("expected structured JSON error on stderr, got %q: %v", res.Stderr, err)
	}
	if errEnv.ReleaseID == "" || !strings.Contains(errEnv.BuildLog, "FATAL: missing required env DATABASE_URL") {
		t.Fatalf("expected failed release_id and exact crash log in deploy error, got: %+v", errEnv)
	}

	// Live Release must still serve dynamic v1 untouched.
	status, body = env.fetchSubdomain(art.Slug, "/", "")
	if status != http.StatusOK || body != "dynamic-v1-ok" {
		t.Fatalf("live dynamic release was not preserved after crash: got %d %q", status, body)
	}

	// `artifact-cli logs <id>` (without --release) must surface BOTH the latest failed Release's
	// build/startup failure log AND the live container's runtime logs + runtime_status.
	combinedJSONRes := env.runCLI(baseEnv, "logs", art.ID, "--json")
	if combinedJSONRes.ExitCode != 0 {
		t.Fatalf("logs --json failed (exit=%d): stderr=%s", combinedJSONRes.ExitCode, combinedJSONRes.Stderr)
	}
	var combinedLogs contract.LogsResponse
	if err := json.Unmarshal([]byte(combinedJSONRes.Stdout), &combinedLogs); err != nil {
		t.Fatalf("decode combined logs --json: %v\nstdout=%s", err, combinedJSONRes.Stdout)
	}
	if combinedLogs.ReleaseID != errEnv.ReleaseID || combinedLogs.ReleaseStatus != contract.ReleaseStatusFailed {
		t.Fatalf("expected latest failed release %s in combined logs, got %+v", errEnv.ReleaseID, combinedLogs)
	}
	if !strings.Contains(combinedLogs.BuildLog, "FATAL: missing required env DATABASE_URL") {
		t.Fatalf("expected failed build/startup log in combined logs, got %+v", combinedLogs)
	}
	if combinedLogs.RuntimeStatus != string(runtime.StateRunning) || !strings.Contains(combinedLogs.RuntimeLog, "v1 server ready: listening on :3000") {
		t.Fatalf("expected live container runtime_status=running and runtime_log in combined logs, got %+v", combinedLogs)
	}

	combinedTextRes := env.runCLI(baseEnv, "logs", art.ID)
	if combinedTextRes.ExitCode != 0 {
		t.Fatalf("logs text failed (exit=%d): stderr=%s", combinedTextRes.ExitCode, combinedTextRes.Stderr)
	}
	for _, want := range []string{errEnv.ReleaseID, "FATAL: missing required env DATABASE_URL", "v1 server ready: listening on :3000", "running"} {
		if !strings.Contains(combinedTextRes.Stdout, want) {
			t.Fatalf("expected text logs to contain %q, got:\n%s", want, combinedTextRes.Stdout)
		}
	}

	// Fetch exact failure log via `artifact-cli logs <id> --release <failedReleaseID>`.
	logsRes := env.runCLI(baseEnv, "logs", art.ID, "--release", errEnv.ReleaseID)
	if logsRes.ExitCode != 0 {
		t.Fatalf("logs --release failed (exit=%d): stderr=%s", logsRes.ExitCode, logsRes.Stderr)
	}
	if !strings.Contains(logsRes.Stdout, "FATAL: missing required env DATABASE_URL") || !strings.Contains(logsRes.Stdout, "container exited before passing healthcheck") {
		t.Fatalf("expected exact startup failure log from logs --release, got:\n%s", logsRes.Stdout)
	}
}

func TestCLIRollbackAndFork(t *testing.T) {
	env := newCLITestEnv(t, nil)
	aliceEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}
	bobEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "bob-token",
	}

	// Create and deploy public Artifact v1 and v2.
	res := env.runCLI(aliceEnv, "create", "calc-app", "--title", "Calculator", "--visibility", "public", "--json")
	if res.ExitCode != 0 {
		t.Fatalf("create failed: %s", res.Stderr)
	}
	var art contract.Artifact
	if err := json.Unmarshal([]byte(res.Stdout), &art); err != nil {
		t.Fatalf("decode create: %v", err)
	}

	v1Dir := t.TempDir()
	writeFiles(t, v1Dir, map[string]string{"index.html": "<h1>Calc V1</h1>"})
	res = env.runCLI(aliceEnv, "deploy", art.ID, v1Dir, "--json")
	if res.ExitCode != 0 {
		t.Fatalf("deploy v1 failed: %s", res.Stderr)
	}
	var v1 contract.DeployResponse
	if err := json.Unmarshal([]byte(res.Stdout), &v1); err != nil {
		t.Fatalf("decode v1 deploy: %v", err)
	}

	v2Dir := t.TempDir()
	writeFiles(t, v2Dir, map[string]string{"index.html": "<h1>Calc V2</h1>"})
	res = env.runCLI(aliceEnv, "deploy", art.ID, v2Dir, "--json")
	if res.ExitCode != 0 {
		t.Fatalf("deploy v2 failed: %s", res.Stderr)
	}
	var v2 contract.DeployResponse
	if err := json.Unmarshal([]byte(res.Stdout), &v2); err != nil {
		t.Fatalf("decode v2 deploy: %v", err)
	}

	if status, body := env.fetchSubdomain(art.Slug, "/", ""); status != http.StatusOK || !strings.Contains(body, "Calc V2") {
		t.Fatalf("expected Calc V2 live, got %d %q", status, body)
	}

	// Default rollback (no --release) in text mode should restore v1.
	res = env.runCLI(aliceEnv, "rollback", art.ID)
	if res.ExitCode != 0 {
		t.Fatalf("rollback text failed (exit=%d): stderr=%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, v1.Release.ID) {
		t.Fatalf("expected rollback text output to reference v1 release %s, got:\n%s", v1.Release.ID, res.Stdout)
	}
	if status, body := env.fetchSubdomain(art.Slug, "/", ""); status != http.StatusOK || !strings.Contains(body, "Calc V1") {
		t.Fatalf("expected Calc V1 live after default rollback, got %d %q", status, body)
	}

	// Explicit rollback back to v2 using --release and --json.
	res = env.runCLI(aliceEnv, "rollback", art.ID, "--release", v2.Release.ID, "--json")
	if res.ExitCode != 0 {
		t.Fatalf("rollback --release --json failed (exit=%d): stderr=%s", res.ExitCode, res.Stderr)
	}
	var rbResp contract.RollbackResponse
	if err := json.Unmarshal([]byte(res.Stdout), &rbResp); err != nil {
		t.Fatalf("decode rollback --json: %v\nstdout=%s", err, res.Stdout)
	}
	if rbResp.Release.ID != v2.Release.ID || rbResp.Artifact.LiveReleaseID != v2.Release.ID {
		t.Fatalf("expected live release %s, got %+v", v2.Release.ID, rbResp)
	}
	if status, body := env.fetchSubdomain(art.Slug, "/", ""); status != http.StatusOK || !strings.Contains(body, "Calc V2") {
		t.Fatalf("expected Calc V2 live after explicit rollback, got %d %q", status, body)
	}

	// Bob forks Alice's public Artifact in --json mode.
	res = env.runCLI(bobEnv, "fork", art.ID, "--slug", "bob-calc", "--title", "Bob Calculator", "--visibility", "public", "--json")
	if res.ExitCode != 0 {
		t.Fatalf("fork --json failed (exit=%d): stderr=%s", res.ExitCode, res.Stderr)
	}
	var forked contract.Artifact
	if err := json.Unmarshal([]byte(res.Stdout), &forked); err != nil {
		t.Fatalf("decode fork --json: %v\nstdout=%s", err, res.Stdout)
	}
	if forked.ID == "" || forked.ID == art.ID || forked.Slug != "bob-calc" || forked.ForkedFromID != art.ID || forked.OwnerID != "user_bob" {
		t.Fatalf("unexpected forked artifact: %+v", forked)
	}
	if status, body := env.fetchSubdomain(forked.Slug, "/", ""); status != http.StatusOK || !strings.Contains(body, "Calc V2") {
		t.Fatalf("expected forked subdomain to serve Calc V2, got %d %q", status, body)
	}

	// Bob forks again in text mode (auto-generated slug).
	res = env.runCLI(bobEnv, "fork", art.ID)
	if res.ExitCode != 0 {
		t.Fatalf("fork text failed (exit=%d): stderr=%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "ForkedFrom:") || !strings.Contains(res.Stdout, art.ID) {
		t.Fatalf("expected fork text output to show ForkedFrom %s, got:\n%s", art.ID, res.Stdout)
	}

	// Private Artifact cannot be forked (exits non-zero).
	privRes := env.runCLI(aliceEnv, "create", "private-only", "--visibility", "private", "--json")
	if privRes.ExitCode != 0 {
		t.Fatalf("create private failed: %s", privRes.Stderr)
	}
	var privArt contract.Artifact
	if err := json.Unmarshal([]byte(privRes.Stdout), &privArt); err != nil {
		t.Fatalf("decode private artifact: %v", err)
	}
	forkDenied := env.runCLI(bobEnv, "fork", privArt.ID)
	if forkDenied.ExitCode == 0 {
		t.Fatalf("expected non-zero exit when forking private artifact, got 0")
	}
}

func TestCLIInspectAndCallActions(t *testing.T) {
	type itemRecord struct {
		Name   string `json:"name"`
		Tag    string `json:"tag"`
		UserID string `json:"user_id"`
		Actor  string `json:"actor"`
	}
	var (
		mu    sync.Mutex
		items []itemRecord
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/items":
			var req struct {
				Name string `json:"name"`
				Tag  string `json:"tag"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			rec := itemRecord{
				Name:   req.Name,
				Tag:    req.Tag,
				UserID: r.Header.Get(contract.HeaderUserID),
				Actor:  r.Header.Get(contract.HeaderActorType),
			}
			mu.Lock()
			items = append(items, rec)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"created": rec,
				"idem":    r.Header.Get("Idempotency-Key"),
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/items":
			tagFilter := r.URL.Query().Get("tag")
			limit := r.URL.Query().Get("limit")
			mu.Lock()
			matched := make([]itemRecord, 0, len(items))
			for _, it := range items {
				if tagFilter == "" || it.Tag == tagFilter {
					matched = append(matched, it)
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": matched,
				"limit": limit,
				"tag":   tagFilter,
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
			BuildLog:  "started action demo",
		}, nil
	})

	env := newCLITestEnv(t, driver)
	aliceEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}
	anonEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
	}

	res := env.runCLI(aliceEnv, "create", "grocery-board", "--title", "Grocery Board", "--visibility", "public", "--json")
	if res.ExitCode != 0 {
		t.Fatalf("create failed: %s", res.Stderr)
	}
	var art contract.Artifact
	if err := json.Unmarshal([]byte(res.Stdout), &art); err != nil {
		t.Fatalf("decode create: %v", err)
	}

	appDir := t.TempDir()
	const skillGuide = "# Grocery Board Guide\nCall `add_item` with `{name, tag}` and `list_items` with `?tag=...`.\n"
	writeFiles(t, appDir, map[string]string{
		"artifact.json": `{
			"title": "Grocery Board",
			"description": "Shared grocery list",
			"start": "node server.js",
			"actions": [
				{
					"name": "list_items",
					"description": "List grocery items",
					"method": "GET",
					"path": "/api/items",
					"access": "read"
				},
				{
					"name": "add_item",
					"description": "Add an item to the board",
					"method": "POST",
					"path": "/api/items",
					"access": "write",
					"input_schema": {"type":"object","required":["name"],"properties":{"name":{"type":"string"},"tag":{"type":"string"}}}
				}
			]
		}`,
		"SKILL.md":  skillGuide,
		"server.js": "// dynamic app",
	})

	res = env.runCLI(aliceEnv, "deploy", art.ID, appDir, "--json")
	if res.ExitCode != 0 {
		t.Fatalf("deploy failed (exit=%d): stderr=%s", res.ExitCode, res.Stderr)
	}

	// 1. `inspect --json` surfaces declared Actions and /SKILL.md guide.
	inspJSON := env.runCLI(anonEnv, "inspect", art.ID, "--json")
	if inspJSON.ExitCode != 0 {
		t.Fatalf("inspect --json failed (exit=%d): stderr=%s", inspJSON.ExitCode, inspJSON.Stderr)
	}
	var manifestResp contract.ArtifactManifestResponse
	if err := json.Unmarshal([]byte(inspJSON.Stdout), &manifestResp); err != nil {
		t.Fatalf("decode inspect --json: %v\nstdout=%s", err, inspJSON.Stdout)
	}
	if manifestResp.GuidePath != "/SKILL.md" || manifestResp.Guide != skillGuide {
		t.Fatalf("expected /SKILL.md guide, got path=%q guide=%q", manifestResp.GuidePath, manifestResp.Guide)
	}
	if len(manifestResp.Actions) != 2 || manifestResp.Actions[0].Name != "list_items" || manifestResp.Actions[1].Name != "add_item" {
		t.Fatalf("unexpected actions in inspect response: %+v", manifestResp.Actions)
	}

	// 2. `inspect` text mode surfaces declared Actions and /SKILL.md guide.
	inspText := env.runCLI(anonEnv, "inspect", art.ID)
	if inspText.ExitCode != 0 {
		t.Fatalf("inspect text failed (exit=%d): stderr=%s", inspText.ExitCode, inspText.Stderr)
	}
	for _, want := range []string{"Grocery Board", "list_items", "add_item", "/api/items", "/SKILL.md", "# Grocery Board Guide"} {
		if !strings.Contains(inspText.Stdout, want) {
			t.Fatalf("expected inspect text output to contain %q, got:\n%s", want, inspText.Stdout)
		}
	}

	// 3. `call` write Action using `--data` and `--json`.
	callAdd := env.runCLI(aliceEnv, "call", art.ID, "add_item",
		"--data", `{"name":"oat-milk","tag":"dairy"}`,
		"--idempotency-key", "idem-1",
		"--json",
	)
	if callAdd.ExitCode != 0 {
		t.Fatalf("call add_item --json failed (exit=%d): stderr=%s", callAdd.ExitCode, callAdd.Stderr)
	}
	var addOut struct {
		Status int `json:"status"`
		Data   struct {
			Created itemRecord `json:"created"`
			Idem    string     `json:"idem"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(callAdd.Stdout), &addOut); err != nil {
		t.Fatalf("decode call add_item --json: %v\nstdout=%s", err, callAdd.Stdout)
	}
	if addOut.Status != http.StatusCreated || addOut.Data.Created.Name != "oat-milk" || addOut.Data.Created.UserID != "user_alice" || addOut.Data.Created.Actor != string(contract.ActorTypeAgent) || addOut.Data.Idem != "idem-1" {
		t.Fatalf("unexpected call add_item output: %+v", addOut)
	}

	// 4. `call` write Action using `--input @file` in text mode.
	payloadFile := filepath.Join(t.TempDir(), "payload.json")
	if err := os.WriteFile(payloadFile, []byte(`{"name":"apples","tag":"produce"}`), 0o644); err != nil {
		t.Fatalf("write payload file: %v", err)
	}
	callFile := env.runCLI(aliceEnv, "call", art.ID, "add_item", "--input", "@"+payloadFile)
	if callFile.ExitCode != 0 {
		t.Fatalf("call add_item @file failed (exit=%d): stderr=%s", callFile.ExitCode, callFile.Stderr)
	}
	if !strings.Contains(callFile.Stdout, "apples") || !strings.Contains(callFile.Stdout, "user_alice") {
		t.Fatalf("expected apples response in text mode, got:\n%s", callFile.Stdout)
	}

	// 5. `call` read Action with repeatable `--query` parameters anonymously.
	callList := env.runCLI(anonEnv, "call", art.ID, "list_items", "--query", "tag=dairy", "--query", "limit=5", "--json")
	if callList.ExitCode != 0 {
		t.Fatalf("call list_items --json failed (exit=%d): stderr=%s", callList.ExitCode, callList.Stderr)
	}
	var listOut struct {
		Status int `json:"status"`
		Data   struct {
			Items []itemRecord `json:"items"`
			Limit string       `json:"limit"`
			Tag   string       `json:"tag"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(callList.Stdout), &listOut); err != nil {
		t.Fatalf("decode call list_items --json: %v\nstdout=%s", err, callList.Stdout)
	}
	if listOut.Status != http.StatusOK || listOut.Data.Limit != "5" || listOut.Data.Tag != "dairy" || len(listOut.Data.Items) != 1 || listOut.Data.Items[0].Name != "oat-milk" {
		t.Fatalf("unexpected list_items response: %+v", listOut)
	}

	// 6. Anonymous write Action call must exit non-zero.
	unauthWrite := env.runCLI(anonEnv, "call", art.ID, "add_item", "--data", `{"name":"blocked"}`)
	if unauthWrite.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code for anonymous write action, got 0 (stdout=%s)", unauthWrite.Stdout)
	}

	// 7. Unknown Action call must exit non-zero.
	unknownCall := env.runCLI(aliceEnv, "call", art.ID, "does_not_exist")
	if unknownCall.ExitCode == 0 {
		t.Fatalf("expected non-zero exit code for unknown action, got 0 (stdout=%s)", unknownCall.Stdout)
	}
}

func TestCLIHelpAndUsageErrors(t *testing.T) {
	env := newCLITestEnv(t, nil)

	rootHelp := env.runCLI(nil, "--help")
	if rootHelp.ExitCode != 0 {
		t.Fatalf("--help failed (exit=%d): stderr=%s", rootHelp.ExitCode, rootHelp.Stderr)
	}
	for _, cmd := range []string{"create", "deploy", "logs", "rollback", "fork", "list", "inspect", "call"} {
		if !strings.Contains(rootHelp.Stdout, cmd) {
			t.Fatalf("expected root help to list command %q, got:\n%s", cmd, rootHelp.Stdout)
		}
	}

	subHelp := env.runCLI(nil, "deploy", "--help")
	if subHelp.ExitCode != 0 {
		t.Fatalf("deploy --help failed (exit=%d): stderr=%s", subHelp.ExitCode, subHelp.Stderr)
	}
	if !strings.Contains(subHelp.Stdout, "-dir") || !strings.Contains(subHelp.Stdout, "-server") {
		t.Fatalf("expected deploy --help to list flags, got:\n%s", subHelp.Stdout)
	}

	badFlagJSON := env.runCLI(nil, "list", "--bogus-flag", "--json")
	if badFlagJSON.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for unknown flag")
	}
	var errOut map[string]any
	if err := json.Unmarshal([]byte(badFlagJSON.Stderr), &errOut); err != nil {
		t.Fatalf("expected clean JSON error on stderr for --json unknown flag, got %q: %v", badFlagJSON.Stderr, err)
	}
}

func TestCLISlugLookupAcrossInspectCallAndLogs(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/items" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []string{"book-1"},
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)

	var driver *stubRuntimeDriver
	driver = newStubRuntimeDriver(func(spec runtime.StartSpec) (runtime.Instance, error) {
		driver.SetRuntimeLogs(spec.ReleaseID, "reading-vault listening on :8080")
		return runtime.Instance{
			ReleaseID: spec.ReleaseID,
			Endpoint:  upstream.URL,
			BuildLog:  "built reading-vault",
		}, nil
	})

	env := newCLITestEnv(t, driver)
	aliceEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}

	res := env.runCLI(aliceEnv, "create", "reading-vault", "--title", "Reading Vault", "--visibility", "public", "--json")
	if res.ExitCode != 0 {
		t.Fatalf("create failed: %s", res.Stderr)
	}
	var art contract.Artifact
	if err := json.Unmarshal([]byte(res.Stdout), &art); err != nil {
		t.Fatalf("decode create: %v", err)
	}

	appDir := t.TempDir()
	writeFiles(t, appDir, map[string]string{
		"artifact.json": `{
			"title": "Reading Vault",
			"start": "node server.js",
			"actions": [
				{"name": "list_items", "method": "GET", "path": "/api/items", "access": "read"}
			]
		}`,
		"SKILL.md":  "# Reading Vault\n",
		"server.js": "// app",
	})

	// Deploy using slug instead of ID.
	depRes := env.runCLI(aliceEnv, "deploy", "reading-vault", appDir, "--json")
	if depRes.ExitCode != 0 {
		t.Fatalf("deploy by slug failed (exit=%d): stderr=%s", depRes.ExitCode, depRes.Stderr)
	}

	// Inspect by slug.
	inspRes := env.runCLI(aliceEnv, "inspect", "reading-vault", "--json")
	if inspRes.ExitCode != 0 {
		t.Fatalf("inspect by slug failed (exit=%d): stderr=%s", inspRes.ExitCode, inspRes.Stderr)
	}
	var manifest contract.ArtifactManifestResponse
	if err := json.Unmarshal([]byte(inspRes.Stdout), &manifest); err != nil {
		t.Fatalf("decode inspect: %v", err)
	}
	if manifest.AppID != art.ID || manifest.Slug != "reading-vault" {
		t.Fatalf("unexpected inspect manifest by slug: %+v", manifest)
	}

	// Call Action by slug.
	callRes := env.runCLI(aliceEnv, "call", "reading-vault", "list_items", "--json")
	if callRes.ExitCode != 0 {
		t.Fatalf("call by slug failed (exit=%d): stderr=%s", callRes.ExitCode, callRes.Stderr)
	}
	if !strings.Contains(callRes.Stdout, "book-1") {
		t.Fatalf("expected book-1 from call by slug, got:\n%s", callRes.Stdout)
	}

	// Logs by slug.
	logsRes := env.runCLI(aliceEnv, "logs", "reading-vault", "--json")
	if logsRes.ExitCode != 0 {
		t.Fatalf("logs by slug failed (exit=%d): stderr=%s", logsRes.ExitCode, logsRes.Stderr)
	}
	var logsOut contract.LogsResponse
	if err := json.Unmarshal([]byte(logsRes.Stdout), &logsOut); err != nil {
		t.Fatalf("decode logs: %v", err)
	}
	if logsOut.ArtifactID != art.ID || !strings.Contains(logsOut.RuntimeLog, "reading-vault listening") {
		t.Fatalf("unexpected logs by slug: %+v", logsOut)
	}

	// Unknown slug still returns 404 not_found.
	unknownRes := env.runCLI(aliceEnv, "inspect", "does-not-exist-slug", "--json")
	if unknownRes.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for unknown slug, got 0")
	}
	var errPayload struct {
		StatusCode int    `json:"status_code"`
		Code       string `json:"code"`
	}
	if err := json.Unmarshal([]byte(unknownRes.Stderr), &errPayload); err != nil {
		t.Fatalf("decode unknown slug error JSON: %v\nstderr=%s", err, unknownRes.Stderr)
	}
	if errPayload.StatusCode != http.StatusNotFound || errPayload.Code != "not_found" {
		t.Fatalf("expected 404 not_found for unknown slug, got %+v", errPayload)
	}
}

func TestCLILogsDisambiguatesLatestAndLiveRelease(t *testing.T) {
	v1Backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(v1Backend.Close)

	var driver *stubRuntimeDriver
	driver = newStubRuntimeDriver(func(spec runtime.StartSpec) (runtime.Instance, error) {
		if strings.Contains(spec.Manifest.Start, "broken") {
			return runtime.Instance{
				ReleaseID: spec.ReleaseID,
				BuildLog:  "SyntaxError: unexpected token",
			}, errors.New("container exited with code 1")
		}
		driver.SetRuntimeLogs(spec.ReleaseID, "v1 healthy runtime log")
		return runtime.Instance{
			ReleaseID: spec.ReleaseID,
			Endpoint:  v1Backend.URL,
			BuildLog:  "v1 built ok",
		}, nil
	})

	env := newCLITestEnv(t, driver)
	aliceEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}

	createRes := env.runCLI(aliceEnv, "create", "release-diff", "--title", "Release Diff", "--visibility", "public", "--json")
	if createRes.ExitCode != 0 {
		t.Fatalf("create failed: %s", createRes.Stderr)
	}
	var art contract.Artifact
	if err := json.Unmarshal([]byte(createRes.Stdout), &art); err != nil {
		t.Fatalf("decode create: %v", err)
	}

	// Deploy healthy v1.
	v1Dir := t.TempDir()
	writeFiles(t, v1Dir, map[string]string{
		"artifact.json": `{"title":"Release Diff","start":"node server.js"}`,
		"server.js":     "// v1",
	})
	v1Res := env.runCLI(aliceEnv, "deploy", art.ID, v1Dir, "--json")
	if v1Res.ExitCode != 0 {
		t.Fatalf("deploy v1 failed: %s", v1Res.Stderr)
	}
	var v1Deploy contract.DeployResponse
	if err := json.Unmarshal([]byte(v1Res.Stdout), &v1Deploy); err != nil {
		t.Fatalf("decode v1 deploy: %v", err)
	}

	// Deploy failing v2.
	v2Dir := t.TempDir()
	writeFiles(t, v2Dir, map[string]string{
		"artifact.json": `{"title":"Release Diff","start":"node broken.js"}`,
		"broken.js":     "// crash",
	})
	v2Res := env.runCLI(aliceEnv, "deploy", art.ID, v2Dir, "--json")
	if v2Res.ExitCode == 0 {
		t.Fatalf("expected v2 deploy to fail")
	}
	var v2Err struct {
		ReleaseID string `json:"release_id"`
	}
	if err := json.Unmarshal([]byte(v2Res.Stderr), &v2Err); err != nil {
		t.Fatalf("decode v2 error: %v\nstderr=%s", err, v2Res.Stderr)
	}

	// Verify logs --json surfaces both latest failed release and live release.
	logsJSON := env.runCLI(aliceEnv, "logs", art.ID, "--json")
	if logsJSON.ExitCode != 0 {
		t.Fatalf("logs --json failed (exit=%d): stderr=%s", logsJSON.ExitCode, logsJSON.Stderr)
	}
	var logsResp contract.LogsResponse
	if err := json.Unmarshal([]byte(logsJSON.Stdout), &logsResp); err != nil {
		t.Fatalf("decode logs --json: %v\nstdout=%s", err, logsJSON.Stdout)
	}
	if logsResp.ReleaseID != v2Err.ReleaseID || logsResp.Version != 2 || logsResp.Status != contract.ReleaseStatusFailed {
		t.Fatalf("unexpected latest release in logs JSON: %+v", logsResp)
	}
	if logsResp.LiveReleaseID != v1Deploy.Release.ID || logsResp.LiveVersion != 1 {
		t.Fatalf("expected live_release_id=%s live_version=1, got live_release_id=%q live_version=%d",
			v1Deploy.Release.ID, logsResp.LiveReleaseID, logsResp.LiveVersion)
	}

	// Verify logs text clearly disambiguates Latest Release vs Live Release.
	logsText := env.runCLI(aliceEnv, "logs", art.ID)
	if logsText.ExitCode != 0 {
		t.Fatalf("logs text failed (exit=%d): stderr=%s", logsText.ExitCode, logsText.Stderr)
	}
	wantLatest := fmt.Sprintf("Latest Release: %s (v2, failed)", v2Err.ReleaseID)
	wantLive := fmt.Sprintf("Live Release: %s (v1, live)", v1Deploy.Release.ID)
	if !strings.Contains(logsText.Stdout, wantLatest) || !strings.Contains(logsText.Stdout, wantLive) {
		t.Fatalf("expected text logs to contain %q and %q, got:\n%s", wantLatest, wantLive, logsText.Stdout)
	}
}

func TestCLIInspectSurfacesActionAuthPolicy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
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
	aliceEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}

	createRes := env.runCLI(aliceEnv, "create", "auth-policy-demo", "--title", "Auth Policy Demo", "--visibility", "public", "--json")
	if createRes.ExitCode != 0 {
		t.Fatalf("create failed: %s", createRes.Stderr)
	}

	appDir := t.TempDir()
	writeFiles(t, appDir, map[string]string{
		"artifact.json": `{
			"title": "Auth Policy Demo",
			"start": "node server.js",
			"actions": [
				{"name": "public_feed", "method": "GET", "path": "/api/public", "access": "read"},
				{"name": "list_items", "method": "GET", "path": "/api/items", "access": "read", "auth": "required"},
				{"name": "admin_reset", "method": "POST", "path": "/api/admin/reset", "access": "write", "auth": "owner"}
			]
		}`,
		"server.js": "// app",
	})
	depRes := env.runCLI(aliceEnv, "deploy", "auth-policy-demo", appDir)
	if depRes.ExitCode != 0 {
		t.Fatalf("deploy failed: %s", depRes.Stderr)
	}

	inspText := env.runCLI(aliceEnv, "inspect", "auth-policy-demo")
	if inspText.ExitCode != 0 {
		t.Fatalf("inspect text failed (exit=%d): stderr=%s", inspText.ExitCode, inspText.Stderr)
	}
	for _, want := range []string{
		"[GET /api/public] (read)",
		"[GET /api/items] (read, auth: required)",
		"[POST /api/admin/reset] (write, auth: owner)",
	} {
		if !strings.Contains(inspText.Stdout, want) {
			t.Fatalf("expected inspect text output to contain %q, got:\n%s", want, inspText.Stdout)
		}
	}
}

func TestCLICallPreservesStructuredErrorFields(t *testing.T) {
	const wantGrantURL = "http://127.0.0.1:18080/?artifact_id=art_demo&user_id=user_alice"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/trigger":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":      "grant_required",
				"error":     "visitor has not granted session access",
				"grant_url": wantGrantURL,
				"hint":      "authorize in management ui",
			})
		case "/api/burst":
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"retry_after_seconds": 30,
				"limit":               "burst",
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
	aliceEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}

	if res := env.runCLI(aliceEnv, "create", "error-fields-demo", "--title", "Error Fields Demo", "--visibility", "public"); res.ExitCode != 0 {
		t.Fatalf("create failed: %s", res.Stderr)
	}

	appDir := t.TempDir()
	writeFiles(t, appDir, map[string]string{
		"artifact.json": `{
			"title": "Error Fields Demo",
			"start": "node server.js",
			"actions": [
				{"name": "trigger_digest", "method": "POST", "path": "/api/trigger", "access": "write"},
				{"name": "burst_action", "method": "POST", "path": "/api/burst", "access": "write"}
			]
		}`,
		"server.js": "// app",
	})
	if res := env.runCLI(aliceEnv, "deploy", "error-fields-demo", appDir); res.ExitCode != 0 {
		t.Fatalf("deploy failed: %s", res.Stderr)
	}

	// 1. 403 grant_required in --json mode preserves grant_url and full upstream details.
	grantJSON := env.runCLI(aliceEnv, "call", "error-fields-demo", "trigger_digest", "--json")
	if grantJSON.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for 403 grant_required")
	}
	var grantErr struct {
		StatusCode int            `json:"status_code"`
		Code       string         `json:"code"`
		Error      string         `json:"error"`
		GrantURL   string         `json:"grant_url"`
		Details    map[string]any `json:"details"`
	}
	if err := json.Unmarshal([]byte(grantJSON.Stderr), &grantErr); err != nil {
		t.Fatalf("decode grant error JSON: %v\nstderr=%s", err, grantJSON.Stderr)
	}
	if grantErr.StatusCode != http.StatusForbidden || grantErr.Code != "grant_required" || grantErr.GrantURL != wantGrantURL {
		t.Fatalf("unexpected grant error JSON: %+v\nraw=%s", grantErr, grantJSON.Stderr)
	}
	if grantErr.Details["hint"] != "authorize in management ui" || grantErr.Details["grant_url"] != wantGrantURL {
		t.Fatalf("expected upstream details preserved in JSON error, got %+v", grantErr.Details)
	}

	// 2. 403 grant_required in text mode prints Grant URL line.
	grantText := env.runCLI(aliceEnv, "call", "error-fields-demo", "trigger_digest")
	if grantText.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for 403 grant_required text mode")
	}
	wantGrantLine := "Grant URL: " + wantGrantURL
	if !strings.Contains(grantText.Stderr, wantGrantLine) {
		t.Fatalf("expected text stderr to contain %q, got:\n%s", wantGrantLine, grantText.Stderr)
	}

	// 3. 429 retry_after_seconds in --json mode preserves retry_after_seconds and upstream details.
	rateJSON := env.runCLI(aliceEnv, "call", "error-fields-demo", "burst_action", "--json")
	if rateJSON.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for 429")
	}
	var rateErr struct {
		StatusCode        int            `json:"status_code"`
		RetryAfterSeconds int            `json:"retry_after_seconds"`
		Details           map[string]any `json:"details"`
	}
	if err := json.Unmarshal([]byte(rateJSON.Stderr), &rateErr); err != nil {
		t.Fatalf("decode rate limit error JSON: %v\nstderr=%s", err, rateJSON.Stderr)
	}
	if rateErr.StatusCode != http.StatusTooManyRequests || rateErr.RetryAfterSeconds != 30 {
		t.Fatalf("unexpected rate limit error JSON: %+v\nraw=%s", rateErr, rateJSON.Stderr)
	}
	if rateErr.Details["limit"] != "burst" {
		t.Fatalf("expected upstream details with limit=burst, got %+v", rateErr.Details)
	}

	// 4. 429 retry_after_seconds in text mode prints Retry after line.
	rateText := env.runCLI(aliceEnv, "call", "error-fields-demo", "burst_action")
	if rateText.ExitCode == 0 {
		t.Fatalf("expected non-zero exit for 429 text mode")
	}
	if !strings.Contains(rateText.Stderr, "Retry after: 30s") {
		t.Fatalf("expected text stderr to contain %q, got:\n%s", "Retry after: 30s", rateText.Stderr)
	}
}

func TestCLIInspectSurfacesSessionInjection(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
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
	aliceEnv := map[string]string{
		"ARTIFACT_SERVER_URL": env.srv.URL,
		"ARTIFACT_TOKEN":      "alice-token",
	}

	// 1. Artifact WITH session_injection declared (enabled, default_mode, reason).
	if res := env.runCLI(aliceEnv, "create", "remind-bot", "--title", "Remind Bot", "--visibility", "public"); res.ExitCode != 0 {
		t.Fatalf("create remind-bot failed: %s", res.Stderr)
	}
	withDir := t.TempDir()
	writeFiles(t, withDir, map[string]string{
		"artifact.json": `{
			"title": "Remind Bot",
			"start": "node server.js",
			"session_injection": {
				"enabled": true,
				"default_mode": "follow_active",
				"reason": "Send scheduled reminders into your active chat"
			}
		}`,
		"server.js": "// app",
	})
	if res := env.runCLI(aliceEnv, "deploy", "remind-bot", withDir); res.ExitCode != 0 {
		t.Fatalf("deploy remind-bot failed: %s", res.Stderr)
	}

	inspText := env.runCLI(aliceEnv, "inspect", "remind-bot")
	if inspText.ExitCode != 0 {
		t.Fatalf("inspect remind-bot failed (exit=%d): stderr=%s", inspText.ExitCode, inspText.Stderr)
	}
	for _, want := range []string{
		"session_injection",
		"enabled:",
		"true",
		"default_mode:",
		"follow_active",
		"reason:",
		"Send scheduled reminders into your active chat",
	} {
		if !strings.Contains(inspText.Stdout, want) {
			t.Fatalf("expected plain inspect output to contain %q, got:\n%s", want, inspText.Stdout)
		}
	}

	// 2. Artifact WITHOUT session_injection omits the block cleanly.
	if res := env.runCLI(aliceEnv, "create", "plain-static", "--title", "Plain Static", "--visibility", "public"); res.ExitCode != 0 {
		t.Fatalf("create plain-static failed: %s", res.Stderr)
	}
	withoutDir := t.TempDir()
	writeFiles(t, withoutDir, map[string]string{
		"index.html": "<h1>Hello</h1>",
	})
	if res := env.runCLI(aliceEnv, "deploy", "plain-static", withoutDir); res.ExitCode != 0 {
		t.Fatalf("deploy plain-static failed: %s", res.Stderr)
	}
	plainInsp := env.runCLI(aliceEnv, "inspect", "plain-static")
	if plainInsp.ExitCode != 0 {
		t.Fatalf("inspect plain-static failed (exit=%d): stderr=%s", plainInsp.ExitCode, plainInsp.Stderr)
	}
	if strings.Contains(plainInsp.Stdout, "session_injection") {
		t.Fatalf("expected plain inspect output to omit session_injection when undeclared, got:\n%s", plainInsp.Stdout)
	}
}
