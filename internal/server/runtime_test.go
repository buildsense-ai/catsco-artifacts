package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

type httpTestProc struct {
	mu       sync.Mutex
	id       string
	spec     runtime.StartSpec
	srv      *httptest.Server
	running  bool
	exitCode int
	logs     []string
}

func (p *httpTestProc) crash(code int, msg string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running = false
	p.exitCode = code
	p.logs = append(p.logs, msg)
	if p.srv != nil {
		p.srv.Close()
		p.srv = nil
	}
}

type httpTestBackend struct {
	mu          sync.Mutex
	nextID      int
	procs       map[string]*httpTestProc
	activeByRel map[string]*httpTestProc
	launches    map[string]int
	stops       map[string]int
	launchHook  func(spec runtime.StartSpec, attempt int) (*httpTestProc, error)
}

func newHTTPTestBackend() *httpTestBackend {
	return &httpTestBackend{
		procs:       make(map[string]*httpTestProc),
		activeByRel: make(map[string]*httpTestProc),
		launches:    make(map[string]int),
		stops:       make(map[string]int),
	}
}

func (b *httpTestBackend) Build(_ context.Context, spec runtime.StartSpec) (runtime.BuildResult, error) {
	return runtime.BuildResult{
		ImageID:  "img-" + spec.ReleaseID,
		BuildLog: "built release " + spec.ReleaseID,
	}, nil
}

func (b *httpTestBackend) Launch(_ context.Context, spec runtime.StartSpec, _ runtime.BuildResult) (runtime.Handle, error) {
	b.mu.Lock()
	b.nextID++
	id := fmt.Sprintf("hproc-%d", b.nextID)
	b.launches[spec.ReleaseID]++
	attempt := b.launches[spec.ReleaseID]
	hook := b.launchHook
	b.mu.Unlock()

	var p *httpTestProc
	var err error
	if hook != nil {
		p, err = hook(spec, attempt)
		if err != nil {
			return runtime.Handle{}, err
		}
	} else {
		p = newEchoDynamicProc(spec, attempt)
	}
	p.id = id
	p.spec = spec

	b.mu.Lock()
	b.procs[id] = p
	b.activeByRel[spec.ReleaseID] = p
	b.mu.Unlock()

	ep := ""
	if p.srv != nil {
		ep = p.srv.URL
	}
	return runtime.Handle{ID: id, Endpoint: ep}, nil
}

func newEchoDynamicProc(spec runtime.StartSpec, attempt int) *httpTestProc {
	p := &httpTestProc{
		running: true,
		logs:    []string{fmt.Sprintf("started %s attempt=%d", spec.ReleaseID, attempt)},
	}
	versionTag := "v1"
	if data, err := os.ReadFile(filepath.Join(spec.SourceDir, "version.txt")); err == nil {
		versionTag = strings.TrimSpace(string(data))
	}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version":       versionTag,
			"release_id":    spec.ReleaseID,
			"attempt":       attempt,
			"user_id":       r.Header.Get(contract.HeaderUserID),
			"artifact_id":   r.Header.Get(contract.HeaderArtifactID),
			"artifact_slug": r.Header.Get(contract.HeaderArtifactSlug),
			"forged":        r.Header.Get("X-Catsco-Evil"),
			"authorization": r.Header.Get("Authorization"),
			"cookie":        r.Header.Get("Cookie"),
		})
	}))
	return p
}

func (b *httpTestBackend) Stop(_ context.Context, h runtime.Handle) error {
	b.mu.Lock()
	p := b.procs[h.ID]
	if p != nil {
		b.stops[p.spec.ReleaseID]++
	}
	b.mu.Unlock()
	if p == nil {
		return nil
	}
	p.mu.Lock()
	p.running = false
	if p.srv != nil {
		p.srv.Close()
		p.srv = nil
	}
	p.mu.Unlock()
	return nil
}

func (b *httpTestBackend) Remove(_ context.Context, h runtime.Handle) error {
	b.mu.Lock()
	p := b.procs[h.ID]
	delete(b.procs, h.ID)
	b.mu.Unlock()
	if p != nil {
		p.mu.Lock()
		if p.srv != nil {
			p.srv.Close()
			p.srv = nil
		}
		p.mu.Unlock()
	}
	return nil
}

func (b *httpTestBackend) Logs(_ context.Context, h runtime.Handle) (string, error) {
	b.mu.Lock()
	p := b.procs[h.ID]
	b.mu.Unlock()
	if p == nil {
		return "", nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.logs, "\n"), nil
}

func (b *httpTestBackend) Inspect(_ context.Context, h runtime.Handle) (runtime.ProcessState, error) {
	b.mu.Lock()
	p := b.procs[h.ID]
	b.mu.Unlock()
	if p == nil {
		return runtime.ProcessState{Running: false, ExitCode: 1}, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return runtime.ProcessState{Running: p.running, ExitCode: p.exitCode}, nil
}

func (b *httpTestBackend) Close() error {
	b.mu.Lock()
	all := make([]*httpTestProc, 0, len(b.procs))
	for _, p := range b.procs {
		all = append(all, p)
	}
	b.procs = make(map[string]*httpTestProc)
	b.mu.Unlock()
	for _, p := range all {
		p.mu.Lock()
		if p.srv != nil {
			p.srv.Close()
			p.srv = nil
		}
		p.mu.Unlock()
	}
	return nil
}

func (b *httpTestBackend) stopCount(releaseID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stops[releaseID]
}

func (b *httpTestBackend) latestProc(releaseID string) *httpTestProc {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.activeByRel[releaseID]
}

func TestDynamicRuntimeLifecycleThroughHTTPSeam(t *testing.T) {
	backend := newHTTPTestBackend()
	sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
		HealthcheckTimeout:  500 * time.Millisecond,
		HealthcheckInterval: 15 * time.Millisecond,
		MonitorInterval:     20 * time.Millisecond,
		RestartBackoffBase:  25 * time.Millisecond,
		MaxRestartAttempts:  3,
		IdleTimeout:         150 * time.Millisecond,
	})
	t.Cleanup(func() { _ = sup.Close() })

	h := newTestHarness(t, sup)

	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "dyn-app",
		Title:      "Dynamic App",
		Visibility: contract.VisibilityPublic,
	})

	// 1. Deploy healthy Release v1.
	v1Archive := makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Dynamic App","start":"node server.js","healthcheck":"/health"}`,
		"version.txt":   "v1",
	})
	resp := h.deployRaw(art.ID, "alice-token", "application/gzip", v1Archive)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy v1: status %d: %s", resp.StatusCode, readBody(t, resp))
	}
	v1 := decodeJSON[contract.DeployResponse](t, resp)

	// 2. Verify live subdomain serving + X-Catsco-* stripping/stamping.
	subResp := h.doSubdomain(http.MethodGet, "dyn-app", "/api", "bob-token", map[string]string{
		"X-Catsco-User-Id": "forged-user",
		"X-Catsco-Evil":    "must-strip",
	})
	if subResp.StatusCode != http.StatusOK {
		t.Fatalf("subdomain v1: status %d: %s", subResp.StatusCode, readBody(t, subResp))
	}
	payload := decodeJSON[map[string]any](t, subResp)
	if payload["version"] != "v1" || payload["user_id"] != "user-bob" || payload["forged"] != "" {
		t.Fatalf("unexpected v1 subdomain payload: %+v", payload)
	}

	// 3. Deploy failing Release v2 (boot crash) -> rejected cleanly, v1 stays live, boot log persisted & retrievable.
	backend.launchHook = func(spec runtime.StartSpec, _ int) (*httpTestProc, error) {
		return &httpTestProc{
			running:  false,
			exitCode: 1,
			logs:     []string{"ReferenceError: badVar is not defined"},
		}, nil
	}
	badArchive := makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Dynamic App","start":"node broken.js","healthcheck":"/health"}`,
		"version.txt":   "bad",
	})
	badResp := h.deployRaw(art.ID, "alice-token", "application/gzip", badArchive)
	backend.launchHook = nil
	if badResp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 for boot-crashing release, got %d: %s", badResp.StatusCode, readBody(t, badResp))
	}
	badErr := decodeJSON[contract.ErrorResponse](t, badResp)
	if !strings.Contains(badErr.BuildLog, "ReferenceError: badVar is not defined") {
		t.Fatalf("expected boot crash log in deploy error, got %q", badErr.BuildLog)
	}

	// Inspect failed release logs via GET /v1/apps/{id}/logs?release_id=<failed>.
	failLogResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/logs?release_id="+badErr.ReleaseID, "alice-token", nil)
	if failLogResp.StatusCode != http.StatusOK {
		t.Fatalf("GET failed release logs: %d: %s", failLogResp.StatusCode, readBody(t, failLogResp))
	}
	failLogs := decodeJSON[contract.LogsResponse](t, failLogResp)
	if !strings.Contains(failLogs.BuildLog, "ReferenceError: badVar is not defined") {
		t.Fatalf("expected persisted boot logs from /logs endpoint, got %+v", failLogs)
	}

	// Non-owner must be forbidden from /logs.
	unauthLogResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/logs", "bob-token", nil)
	unauthLogResp.Body.Close()
	if unauthLogResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner logs request, got %d", unauthLogResp.StatusCode)
	}

	// 4. Deploy healthy Release v2 -> promotes atomically and stops v1 container.
	v2Archive := makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Dynamic App","start":"node server.js","healthcheck":"/health"}`,
		"version.txt":   "v2",
	})
	v2Resp := h.deployRaw(art.ID, "alice-token", "application/gzip", v2Archive)
	if v2Resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy v2: status %d: %s", v2Resp.StatusCode, readBody(t, v2Resp))
	}
	v2 := decodeJSON[contract.DeployResponse](t, v2Resp)
	if backend.stopCount(v1.Release.ID) == 0 {
		t.Fatalf("expected superseded release v1 (%s) to be stopped after v2 promotion", v1.Release.ID)
	}

	// 5. Wait for v2 to auto-sleep after idle window, then send subdomain request -> transparent cold-wake 200 OK!
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st, ok := sup.Status(art.ID, v2.Release.ID); ok && st.State == runtime.StateSleeping {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st, ok := sup.Status(art.ID, v2.Release.ID); !ok || st.State != runtime.StateSleeping {
		t.Fatalf("expected v2 to auto-sleep, got %+v", st)
	}

	wakeResp := h.doSubdomain(http.MethodGet, "dyn-app", "/after-sleep", "carol-token", map[string]string{
		"X-Catsco-Evil": "nope",
	})
	if wakeResp.StatusCode != http.StatusOK {
		t.Fatalf("cold-wake subdomain request failed: %d: %s", wakeResp.StatusCode, readBody(t, wakeResp))
	}
	wakeBody := decodeJSON[map[string]any](t, wakeResp)
	if wakeBody["version"] != "v2" || wakeBody["user_id"] != "user-carol" || wakeBody["forged"] != "" {
		t.Fatalf("unexpected cold-wake response: %+v", wakeBody)
	}

	// 6. Enable always_on via PATCH /v1/apps/{id} -> stays awake past 2x idle timeout.
	alwaysOn := true
	patchResp := h.doJSON(http.MethodPatch, "/v1/apps/"+art.ID, "alice-token", contract.UpdateArtifactRequest{
		AlwaysOn: &alwaysOn,
	})
	if patchResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH always_on: %d: %s", patchResp.StatusCode, readBody(t, patchResp))
	}
	patchResp.Body.Close()

	time.Sleep(350 * time.Millisecond)
	if st, ok := sup.Status(art.ID, v2.Release.ID); !ok || st.State != runtime.StateRunning {
		t.Fatalf("expected always_on Artifact to stay running, got %+v", st)
	}

	// 7. Trigger persistent crash loop -> after 3 restart attempts, /logs exposes unhealthy + runtime logs.
	var crashAttempt atomic.Int32
	backend.launchHook = func(spec runtime.StartSpec, _ int) (*httpTestProc, error) {
		n := crashAttempt.Add(1)
		return &httpTestProc{
			running:  false,
			exitCode: 137,
			logs:     []string{fmt.Sprintf("runtime crash retry #%d", n)},
		}, nil
	}
	backend.latestProc(v2.Release.ID).crash(1, "fatal unhandled rejection")

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st, ok := sup.Status(art.ID, v2.Release.ID); ok && st.State == runtime.StateUnhealthy {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	backend.launchHook = nil

	liveLogResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/logs", "alice-token", nil)
	if liveLogResp.StatusCode != http.StatusOK {
		t.Fatalf("GET live logs: %d: %s", liveLogResp.StatusCode, readBody(t, liveLogResp))
	}
	liveLogs := decodeJSON[contract.LogsResponse](t, liveLogResp)
	if liveLogs.RuntimeStatus != string(runtime.StateUnhealthy) {
		t.Fatalf("expected runtime_status unhealthy, got %q", liveLogs.RuntimeStatus)
	}
	if !strings.Contains(liveLogs.RuntimeLog, "fatal unhandled rejection") ||
		!strings.Contains(liveLogs.RuntimeLog, "runtime crash retry #3") {
		t.Fatalf("expected retained crash logs, got %q", liveLogs.RuntimeLog)
	}

	// 8. Delete Artifact stops runtime resources cleanly.
	delResp := h.doJSON(http.MethodDelete, "/v1/apps/"+art.ID, "alice-token", nil)
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE artifact: expected 204, got %d", delResp.StatusCode)
	}
	if _, ok := sup.Status(art.ID, v2.Release.ID); ok {
		t.Fatalf("expected runtime instance to be removed on Artifact deletion")
	}
}

func TestDynamicSubdomainStripsAuthorizationAndCookieHeaders(t *testing.T) {
	backend := newHTTPTestBackend()
	sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
		HealthcheckTimeout:  500 * time.Millisecond,
		HealthcheckInterval: 15 * time.Millisecond,
		MonitorInterval:     50 * time.Millisecond,
	})
	t.Cleanup(func() { _ = sup.Close() })

	h := newTestHarness(t, sup)
	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "cred-strip-app",
		Title:      "Credential Strip App",
		Visibility: contract.VisibilityPublic,
	})

	archive := makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Credential Strip App","start":"node server.js","healthcheck":"/health"}`,
		"version.txt":   "v1",
	})
	depResp := h.deployRaw(art.ID, "alice-token", "application/gzip", archive)
	if depResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy: status %d: %s", depResp.StatusCode, readBody(t, depResp))
	}
	depResp.Body.Close()

	// Send both Authorization and Cookie credentials alongside forged X-Catsco-* headers.
	subResp := h.doSubdomain(http.MethodGet, "cred-strip-app", "/whoami", "bob-token", map[string]string{
		"Cookie":           "catsco_session=bob-token; other_secret=abc",
		"X-Catsco-User-Id": "forged-admin",
		"X-Catsco-Evil":    "spoofed",
	})
	if subResp.StatusCode != http.StatusOK {
		t.Fatalf("subdomain GET: status %d: %s", subResp.StatusCode, readBody(t, subResp))
	}
	payload := decodeJSON[map[string]any](t, subResp)
	if payload["user_id"] != "user-bob" || payload["artifact_id"] != art.ID || payload["artifact_slug"] != art.Slug {
		t.Fatalf("expected trusted X-Catsco-* headers, got %+v", payload)
	}
	if payload["forged"] != "" {
		t.Fatalf("expected forged X-Catsco-* header stripped, got %q", payload["forged"])
	}
	if payload["authorization"] != "" {
		t.Fatalf("untrusted dynamic container received raw Authorization header: %q", payload["authorization"])
	}
	if payload["cookie"] != "" {
		t.Fatalf("untrusted dynamic container received raw Cookie header: %q", payload["cookie"])
	}
}

func TestDynamicColdWakeAcrossServerRestart(t *testing.T) {
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "restart.db")

	newServerStack := func(t *testing.T) (*httptest.Server, *runtime.Supervisor, *httpTestBackend, func()) {
		t.Helper()
		st, err := store.OpenSQLite(dbPath)
		if err != nil {
			t.Fatalf("OpenSQLite: %v", err)
		}
		verifier := auth.NewDevVerifier()
		verifier.AddUser("alice-token", "user-alice", "Alice")
		verifier.AddUser("bob-token", "user-bob", "Bob")

		backend := newHTTPTestBackend()
		sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
			HealthcheckTimeout:  500 * time.Millisecond,
			HealthcheckInterval: 15 * time.Millisecond,
			MonitorInterval:     50 * time.Millisecond,
			IdleTimeout:         10 * time.Second,
		})

		pipeline := release.NewPipeline(release.Config{
			Store:   st,
			DataDir: dataDir,
			Driver:  sup,
		})
		handler := server.New(server.Config{
			Store:    st,
			Auth:     verifier,
			Pipeline: pipeline,
			Driver:   sup,
			Domain:   "localhost",
			Scheme:   "http",
		})
		ts := httptest.NewServer(handler)
		cleanup := func() {
			ts.Close()
			_ = sup.Close()
			_ = st.Close()
		}
		return ts, sup, backend, cleanup
	}

	// Instance 1: create and deploy a dynamic Artifact with an Action.
	srv1, _, _, close1 := newServerStack(t)
	h1 := &testHarness{t: t, srv: srv1, domain: "localhost", client: srv1.Client()}
	art := h1.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "restart-wake-app",
		Title:      "Restart Wake App",
		Visibility: contract.VisibilityPublic,
	})
	archive := makeTarGz(t, map[string]string{
		"artifact.json": `{
			"title": "Restart Wake App",
			"start": "node server.js",
			"healthcheck": "/health",
			"actions": [
				{"name": "ping", "method": "GET", "path": "/api/ping", "access": "read"}
			]
		}`,
		"version.txt": "v1-persisted",
	})
	depResp := h1.deployRaw(art.ID, "alice-token", "application/gzip", archive)
	if depResp.StatusCode != http.StatusCreated {
		close1()
		t.Fatalf("deploy v1: status %d: %s", depResp.StatusCode, readBody(t, depResp))
	}
	dep := decodeJSON[contract.DeployResponse](t, depResp)

	// Confirm serving on Instance 1, then simulate a full process restart.
	sub1 := h1.doSubdomain(http.MethodGet, "restart-wake-app", "/", "bob-token", nil)
	if sub1.StatusCode != http.StatusOK {
		close1()
		t.Fatalf("instance 1 subdomain: status %d: %s", sub1.StatusCode, readBody(t, sub1))
	}
	sub1.Body.Close()
	close1()

	// Instance 2: fresh Server + fresh Supervisor opening the SAME SQLite DB and dataDir.
	srv2, sup2, backend2, close2 := newServerStack(t)
	defer close2()
	h2 := &testHarness{t: t, srv: srv2, domain: "localhost", client: srv2.Client()}

	// Before traffic arrives, the rehydrated dynamic Release should be sleeping (not eagerly started).
	if st, ok := sup2.Status(art.ID, dep.Release.ID); !ok || st.State != runtime.StateSleeping {
		t.Fatalf("expected rehydrated dynamic release to start in sleeping state, got ok=%v status=%+v", ok, st)
	}

	// First subdomain HTTP request must transparently cold-wake and succeed with 200 OK.
	sub2 := h2.doSubdomain(http.MethodGet, "restart-wake-app", "/after-restart", "bob-token", nil)
	if sub2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after server restart cold-wake, got %d: %s", sub2.StatusCode, readBody(t, sub2))
	}
	payload := decodeJSON[map[string]any](t, sub2)
	if payload["version"] != "v1-persisted" || payload["user_id"] != "user-bob" {
		t.Fatalf("unexpected cold-wake payload after restart: %+v", payload)
	}

	// Action proxy must also succeed against the woken Release without re-launching.
	actResp := h2.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/ping", "bob-token", nil)
	if actResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on action after restart, got %d: %s", actResp.StatusCode, readBody(t, actResp))
	}
	actResp.Body.Close()
	if got := backend2.launches[dep.Release.ID]; got != 1 {
		t.Fatalf("expected exactly 1 launch on instance 2 after cold-wake, got %d", got)
	}
}
