package templates_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/chathub"
	"github.com/buildsense-ai/catsco-artifacts/internal/gitrepo"
	"github.com/buildsense-ai/catsco-artifacts/internal/grants"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

// localProcessDriver is a test-only runtime.Driver adapter that executes real
// local node / python processes against the exact container environment contract
// (PORT, DATA_DIR, APP_ID, PLATFORM_API_URL, PLATFORM_API_TOKEN) and gates
// readiness on the manifest's declared healthcheck path.
type localProcessDriver struct {
	mu         sync.Mutex
	startCount int
	procs      map[string]*managedProc // key: artifactID + "/" + releaseID
}

type managedProc struct {
	cmd      *exec.Cmd
	endpoint string
	logs     *bytes.Buffer
}

func newLocalProcessDriver(t *testing.T) *localProcessDriver {
	t.Helper()
	d := &localProcessDriver{
		procs: make(map[string]*managedProc),
	}
	t.Cleanup(func() {
		d.stopAll()
	})
	return d
}

func (d *localProcessDriver) StartCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.startCount
}

func (d *localProcessDriver) Start(ctx context.Context, spec runtime.StartSpec) (runtime.Instance, error) {
	d.mu.Lock()
	d.startCount++
	d.mu.Unlock()

	fields := strings.Fields(strings.TrimSpace(spec.Manifest.Start))
	if len(fields) == 0 {
		return runtime.Instance{}, errors.New("empty start command")
	}

	bin, err := resolveLocalBinary(fields[0])
	if err != nil {
		return runtime.Instance{}, err
	}

	port, err := pickFreePort()
	if err != nil {
		return runtime.Instance{}, err
	}

	absDataDir, err := filepath.Abs(spec.DataDir)
	if err != nil {
		return runtime.Instance{}, err
	}
	if err := os.MkdirAll(absDataDir, 0o755); err != nil {
		return runtime.Instance{}, err
	}

	var logBuf bytes.Buffer
	cmd := exec.Command(bin, fields[1:]...)
	cmd.Dir = spec.SourceDir
	cmd.Stdout = &logBuf
	cmd.Stderr = &logBuf
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("PORT=%d", port),
		"DATA_DIR="+absDataDir,
		"APP_ID="+spec.ArtifactID,
		"PLATFORM_API_URL="+spec.PlatformAPIURL,
		"PLATFORM_API_TOKEN="+spec.PlatformAPIToken,
	)

	if err := cmd.Start(); err != nil {
		return runtime.Instance{BuildLog: logBuf.String()}, fmt.Errorf("start %s: %w", bin, err)
	}

	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	healthPath := strings.TrimSpace(spec.Manifest.Healthcheck)
	if healthPath == "" {
		healthPath = "/healthz"
	}
	if !strings.HasPrefix(healthPath, "/") {
		healthPath = "/" + healthPath
	}

	if err := waitForHealth(ctx, endpoint+healthPath, 10*time.Second); err != nil {
		_ = killProcess(cmd)
		return runtime.Instance{BuildLog: logBuf.String()}, fmt.Errorf("healthcheck %s failed: %w (logs: %s)", healthPath, err, logBuf.String())
	}

	key := spec.ArtifactID + "/" + spec.ReleaseID
	d.mu.Lock()
	d.procs[key] = &managedProc{
		cmd:      cmd,
		endpoint: endpoint,
		logs:     &logBuf,
	}
	d.mu.Unlock()

	return runtime.Instance{
		ReleaseID: spec.ReleaseID,
		Endpoint:  endpoint,
		BuildLog:  fmt.Sprintf("started %s on %s", filepath.Base(bin), endpoint),
	}, nil
}

func (d *localProcessDriver) Stop(_ context.Context, artifactID, releaseID string) error {
	d.mu.Lock()
	var targets []*managedProc
	for k, p := range d.procs {
		if releaseID == "" {
			if strings.HasPrefix(k, artifactID+"/") {
				targets = append(targets, p)
				delete(d.procs, k)
			}
		} else if k == artifactID+"/"+releaseID {
			targets = append(targets, p)
			delete(d.procs, k)
		}
	}
	d.mu.Unlock()

	for _, p := range targets {
		_ = killProcess(p.cmd)
	}
	return nil
}

func (d *localProcessDriver) ResolveEndpoint(_ context.Context, artifactID, releaseID string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p, ok := d.procs[artifactID+"/"+releaseID]
	if !ok {
		return "", runtime.ErrNotFound
	}
	return p.endpoint, nil
}

func (d *localProcessDriver) stopAll() {
	d.mu.Lock()
	procs := make([]*managedProc, 0, len(d.procs))
	for k, p := range d.procs {
		procs = append(procs, p)
		delete(d.procs, k)
	}
	d.mu.Unlock()
	for _, p := range procs {
		_ = killProcess(p.cmd)
	}
}

func resolveLocalBinary(name string) (string, error) {
	candidates := []string{name}
	if strings.EqualFold(name, "python3") {
		candidates = append(candidates, "python")
	}
	for _, cand := range candidates {
		p, err := exec.LookPath(cand)
		if err != nil {
			continue
		}
		if err := exec.Command(p, "--version").Run(); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("required local binary %q not found or not executable on PATH", name)
}

func pickFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func waitForHealth(ctx context.Context, targetURL string, timeout time.Duration) error {
	client := &http.Client{Timeout: 1 * time.Second}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		resp, err := client.Get(targetURL)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		time.Sleep(100 * time.Millisecond)
	}
	if lastErr == nil {
		lastErr = errors.New("timed out")
	}
	return lastErr
}

func killProcess(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	return nil
}

type templateHarness struct {
	t        *testing.T
	srv      *httptest.Server
	client   *http.Client
	driver   *localProcessDriver
	devInbox *chathub.DevInboxClient
}

func newTemplateHarness(t *testing.T) *templateHarness {
	t.Helper()
	dataDir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dataDir, "templates.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	verifier := auth.NewDevVerifier()
	verifier.AddUser("alice-token", "alice", "Alice")
	verifier.AddUser("bob-token", "bob", "Bob")
	verifier.AddUser("traversal-token", "../alice", "Sneaky Visitor")

	devInbox := chathub.NewDevInboxClient()
	grantSvc := grants.NewService(grants.Config{
		Store:          st,
		ChatHub:        devInbox,
		GrantBaseURL:   "https://catsco.local/grants/authorize",
		PlatformSecret: "template-test-secret",
	})

	driver := newLocalProcessDriver(t)
	gitMgr := gitrepo.NewManager(dataDir)

	var srvURL string
	pipeline := release.NewPipeline(release.Config{
		Store:     st,
		DataDir:   dataDir,
		Driver:    driver,
		Committer: gitMgr,
		PlatformURLBuilder: func(artifactID string) (string, string) {
			return grantSvc.PlatformURLForArtifact(srvURL, artifactID), grantSvc.PlatformToken(artifactID)
		},
	})

	handler := server.New(server.Config{
		Store:    st,
		Auth:     verifier,
		Pipeline: pipeline,
		Driver:   driver,
		Git:      gitMgr,
		Grants:   grantSvc,
		DevInbox: devInbox,
		Domain:   "localhost",
		Scheme:   "http",
	})

	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	srvURL = ts.URL

	return &templateHarness{
		t:        t,
		srv:      ts,
		client:   ts.Client(),
		driver:   driver,
		devInbox: devInbox,
	}
}

func (h *templateHarness) doJSON(method, path, token string, body any) *http.Response {
	h.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			h.t.Fatalf("encode json: %v", err)
		}
	}
	req, err := http.NewRequest(method, h.srv.URL+path, &buf)
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("do %s %s: %v", method, path, err)
	}
	return resp
}

func (h *templateHarness) deployDir(artifactID, token, dir string) contract.DeployResponse {
	h.t.Helper()
	archive := tarGzDir(h.t, dir)
	req, err := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/apps/"+artifactID+"/deploy", bytes.NewReader(archive))
	if err != nil {
		h.t.Fatalf("new deploy request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/gzip")
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("deploy %s: %v", dir, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(resp.Body)
		h.t.Fatalf("deploy %s status = %d, want 201 (body: %s)", dir, resp.StatusCode, string(raw))
	}
	var out contract.DeployResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		h.t.Fatalf("decode deploy response: %v", err)
	}
	return out
}

func tarGzDir(t *testing.T, root string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		hdr := &tar.Header{
			Name: filepath.ToSlash(rel),
			Mode: 0o644,
			Size: int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		t.Fatalf("tarGzDir %s: %v", root, err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func TestStaticStarterTemplate(t *testing.T) {
	h := newTemplateHarness(t)

	createResp := h.doJSON(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
		Slug:       "starter-static",
		Title:      "Starter Static",
		Visibility: contract.VisibilityPublic,
	})
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create artifact status = %d, want 201", createResp.StatusCode)
	}
	var art contract.Artifact
	if err := json.NewDecoder(createResp.Body).Decode(&art); err != nil {
		t.Fatalf("decode artifact: %v", err)
	}
	_ = createResp.Body.Close()

	dep := h.deployDir(art.ID, "alice-token", "static")
	if dep.Release.Mode != contract.HostingModeStatic {
		t.Fatalf("static template mode = %q, want static", dep.Release.Mode)
	}
	if h.driver.StartCount() != 0 {
		t.Fatalf("static template must not start a container, StartCount = %d", h.driver.StartCount())
	}

	// Serves cleanly on subdomain anonymously.
	subReq, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/", nil)
	subReq.Host = "starter-static.artifact.localhost"
	subResp, err := h.client.Do(subReq)
	if err != nil {
		t.Fatalf("subdomain GET /: %v", err)
	}
	htmlBytes, _ := io.ReadAll(subResp.Body)
	_ = subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK {
		t.Fatalf("subdomain GET / status = %d, want 200", subResp.StatusCode)
	}
	if !strings.Contains(strings.ToLower(string(htmlBytes)), "<!doctype html>") {
		t.Fatalf("expected HTML document from static template")
	}

	// Exposes /SKILL.md guide via manifest discovery.
	manResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/manifest", "", nil)
	defer manResp.Body.Close()
	if manResp.StatusCode != http.StatusOK {
		t.Fatalf("GET manifest status = %d, want 200", manResp.StatusCode)
	}
	var man contract.ArtifactManifestResponse
	if err := json.NewDecoder(manResp.Body).Decode(&man); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if man.GuidePath != "/SKILL.md" || strings.TrimSpace(man.Guide) == "" {
		t.Fatalf("expected /SKILL.md guide in static template manifest, got path=%q len=%d", man.GuidePath, len(man.Guide))
	}
}

func TestDynamicStarterTemplates(t *testing.T) {
	templates := []struct {
		name      string
		dir       string
		checkBin  string
		wantImage string
	}{
		{name: "node", dir: "node", checkBin: "node", wantImage: "node:22-alpine"},
		{name: "python", dir: "python", checkBin: "python3", wantImage: "python:3.12-alpine"},
	}

	for _, tc := range templates {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := resolveLocalBinary(tc.checkBin); err != nil {
				t.Skipf("skipping %s template test: %v", tc.name, err)
			}

			// Verify auto-generated Dockerfile works cleanly for container builds.
			rawManifest, err := os.ReadFile(filepath.Join(tc.dir, "artifact.json"))
			if err != nil {
				t.Fatalf("read %s/artifact.json: %v", tc.dir, err)
			}
			parsedManifest, err := contract.ParseManifest(rawManifest)
			if err != nil {
				t.Fatalf("ParseManifest: %v", err)
			}
			dockerfile, err := runtime.GenerateDockerfile(tc.dir, parsedManifest)
			if err != nil {
				t.Fatalf("GenerateDockerfile(%s): %v", tc.dir, err)
			}
			if !strings.Contains(dockerfile, tc.wantImage) {
				t.Fatalf("generated Dockerfile missing %q:\n%s", tc.wantImage, dockerfile)
			}

			h := newTemplateHarness(t)

			createResp := h.doJSON(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
				Slug:       "starter-" + tc.name,
				Title:      "Starter " + tc.name,
				Visibility: contract.VisibilityPublic,
			})
			if createResp.StatusCode != http.StatusCreated {
				t.Fatalf("create artifact status = %d, want 201", createResp.StatusCode)
			}
			var art contract.Artifact
			if err := json.NewDecoder(createResp.Body).Decode(&art); err != nil {
				t.Fatalf("decode artifact: %v", err)
			}
			_ = createResp.Body.Close()

			// 1. Deploy and pass healthcheck.
			dep1 := h.deployDir(art.ID, "alice-token", tc.dir)
			if dep1.Release.Mode != contract.HostingModeDynamic {
				t.Fatalf("%s template mode = %q, want dynamic", tc.name, dep1.Release.Mode)
			}

			// 2. Serve web UI on subdomain.
			subReq, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/", nil)
			subReq.Host = "starter-" + tc.name + ".artifact.localhost"
			subResp, err := h.client.Do(subReq)
			if err != nil {
				t.Fatalf("subdomain GET /: %v", err)
			}
			subBody, _ := io.ReadAll(subResp.Body)
			_ = subResp.Body.Close()
			if subResp.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(string(subBody)), "<!doctype html>") {
				t.Fatalf("subdomain GET / status=%d body=%q", subResp.StatusCode, string(subBody))
			}

			// 3. Manifest discovery exposes Actions and /SKILL.md.
			manResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/manifest", "alice-token", nil)
			var man contract.ArtifactManifestResponse
			if err := json.NewDecoder(manResp.Body).Decode(&man); err != nil {
				t.Fatalf("decode manifest: %v", err)
			}
			_ = manResp.Body.Close()
			if man.GuidePath != "/SKILL.md" || strings.TrimSpace(man.Guide) == "" {
				t.Fatalf("expected non-empty /SKILL.md guide")
			}
			actionNames := make(map[string]bool)
			for _, a := range man.Actions {
				actionNames[a.Name] = true
			}
			for _, want := range []string{"list_notes", "add_note", "trigger_agent"} {
				if !actionNames[want] {
					t.Fatalf("manifest missing declared Action %q (got %+v)", want, man.Actions)
				}
			}

			// 4. Anonymous write Action is blocked with 401.
			anonResp := h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/add_note", "", map[string]string{
				"text": "should fail",
			})
			_ = anonResp.Body.Close()
			if anonResp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("anonymous add_note status = %d, want 401", anonResp.StatusCode)
			}

			// 5. Visitor A (Alice), Visitor B (Bob), and path-traversal Visitor ("../alice")
			// write notes and verify strict per-Visitor /data isolation.
			for _, write := range []struct {
				token string
				text  string
			}{
				{"alice-token", "Alice private secret"},
				{"bob-token", "Bob private note"},
				{"traversal-token", "Traversal attempt note"},
			} {
				r := h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/add_note", write.token, map[string]string{
					"text": write.text,
				})
				raw, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				if r.StatusCode != http.StatusCreated {
					t.Fatalf("add_note (%s) status = %d, want 201 (body: %s)", write.token, r.StatusCode, string(raw))
				}
			}

			assertOnlyNotes := func(token string, wantText string, forbidSubstrs ...string) {
				t.Helper()
				r := h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/list_notes", token, nil)
				raw, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				if r.StatusCode != http.StatusOK {
					t.Fatalf("list_notes (%s) status = %d, want 200 (body: %s)", token, r.StatusCode, string(raw))
				}
				body := string(raw)
				if !strings.Contains(body, wantText) {
					t.Fatalf("list_notes (%s) missing %q in %s", token, wantText, body)
				}
				for _, bad := range forbidSubstrs {
					if strings.Contains(body, bad) {
						t.Fatalf("list_notes (%s) leaked %q in %s", token, bad, body)
					}
				}
			}

			assertOnlyNotes("alice-token", "Alice private secret", "Bob private note", "Traversal attempt note")
			assertOnlyNotes("bob-token", "Bob private note", "Alice private secret", "Traversal attempt note")
			assertOnlyNotes("traversal-token", "Traversal attempt note", "Alice private secret", "Bob private note")

			// 6. Redeploy creates a fresh process; persistent /data survives intact.
			dep2 := h.deployDir(art.ID, "alice-token", tc.dir)
			if dep2.Release.ID == dep1.Release.ID {
				t.Fatalf("expected new Release ID on redeploy")
			}
			assertOnlyNotes("alice-token", "Alice private secret", "Bob private note")
			assertOnlyNotes("bob-token", "Bob private note", "Alice private secret")

			// 7. PLATFORM_API_URL trigger handles grant_required, active injection, and grant_paused.
			noGrantResp := h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/trigger_agent", "alice-token", map[string]string{
				"message":         "Summarize my notes",
				"idempotency_key": "idem-no-grant",
			})
			noGrantRaw, _ := io.ReadAll(noGrantResp.Body)
			_ = noGrantResp.Body.Close()
			if noGrantResp.StatusCode != http.StatusForbidden || !strings.Contains(string(noGrantRaw), "grant_required") {
				t.Fatalf("trigger without grant: status=%d body=%s, want 403 grant_required", noGrantResp.StatusCode, string(noGrantRaw))
			}

			grantCreateResp := h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/grants", "alice-token", contract.CreateSessionGrantRequest{
				GrantToken:      "dev-grant-alice",
				TargetSessionID: "sess-alice-1",
				HarnessLabel:    "Local Dev Agent",
			})
			var grant contract.SessionGrant
			if err := json.NewDecoder(grantCreateResp.Body).Decode(&grant); err != nil {
				t.Fatalf("decode grant: %v", err)
			}
			_ = grantCreateResp.Body.Close()
			if grantCreateResp.StatusCode != http.StatusCreated {
				t.Fatalf("create grant status = %d, want 201", grantCreateResp.StatusCode)
			}

			okTrigResp := h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/trigger_agent", "alice-token", map[string]string{
				"message":         "Summarize my notes",
				"idempotency_key": "idem-active-1",
			})
			okTrigRaw, _ := io.ReadAll(okTrigResp.Body)
			_ = okTrigResp.Body.Close()
			if okTrigResp.StatusCode != http.StatusOK {
				t.Fatalf("trigger with active grant: status=%d body=%s, want 200", okTrigResp.StatusCode, string(okTrigRaw))
			}

			inbox := h.devInbox.Snapshot(art.ID, "alice")
			if len(inbox.Messages) != 1 || inbox.Messages[0].Message != "Summarize my notes" {
				t.Fatalf("unexpected dev inbox messages: %+v", inbox.Messages)
			}

			paused := contract.GrantStatusPaused
			pauseResp := h.doJSON(http.MethodPatch, "/v1/grants/"+grant.ID, "alice-token", contract.UpdateSessionGrantRequest{
				Status: &paused,
			})
			_ = pauseResp.Body.Close()
			if pauseResp.StatusCode != http.StatusOK {
				t.Fatalf("pause grant status = %d, want 200", pauseResp.StatusCode)
			}

			pausedTrigResp := h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/trigger_agent", "alice-token", map[string]string{
				"message":         "Should be blocked while paused",
				"idempotency_key": "idem-paused-1",
			})
			pausedTrigRaw, _ := io.ReadAll(pausedTrigResp.Body)
			_ = pausedTrigResp.Body.Close()
			if pausedTrigResp.StatusCode != http.StatusForbidden || !strings.Contains(string(pausedTrigRaw), "grant_paused") {
				t.Fatalf("trigger while paused: status=%d body=%s, want 403 grant_paused", pausedTrigResp.StatusCode, string(pausedTrigRaw))
			}
		})
	}
}
