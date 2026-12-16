package runtime_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

// fakeContainerBackend is an in-process runtime.Backend adapter for fast,
// deterministic lifecycle tests at the RuntimeDriver seam.
type fakeContainerBackend struct {
	mu           sync.Mutex
	nextID       int
	instances    map[string]*fakeProc
	launchCount  map[string]int // artifactID/releaseID -> number of launches
	stopCount    map[string]int // artifactID/releaseID -> number of stops
	buildCount   map[string]int // artifactID/releaseID -> number of builds
	launchHook   func(spec runtime.StartSpec, attempt int) (*fakeProc, error)
	buildErr     error
	recordedLogs map[string][]string
}

type fakeProc struct {
	mu       sync.Mutex
	id       string
	srv      *httptest.Server
	running  bool
	exitCode int
	logs     []string
}

func (p *fakeProc) crash(exitCode int, logLine string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running = false
	p.exitCode = exitCode
	if logLine != "" {
		p.logs = append(p.logs, logLine)
	}
	if p.srv != nil {
		p.srv.Close()
		p.srv = nil
	}
}

func newFakeContainerBackend() *fakeContainerBackend {
	return &fakeContainerBackend{
		instances:    make(map[string]*fakeProc),
		launchCount:  make(map[string]int),
		stopCount:    make(map[string]int),
		buildCount:   make(map[string]int),
		recordedLogs: make(map[string][]string),
	}
}

func (b *fakeContainerBackend) Build(_ context.Context, spec runtime.StartSpec) (runtime.BuildResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buildCount[spec.ArtifactID+"/"+spec.ReleaseID]++
	if b.buildErr != nil {
		return runtime.BuildResult{BuildLog: "build step failed"}, b.buildErr
	}
	return runtime.BuildResult{
		ImageID:  "img-" + spec.ReleaseID,
		BuildLog: "built image img-" + spec.ReleaseID,
	}, nil
}

func (b *fakeContainerBackend) Launch(_ context.Context, spec runtime.StartSpec, _ runtime.BuildResult) (runtime.Handle, error) {
	b.mu.Lock()
	b.nextID++
	id := fmt.Sprintf("proc-%d", b.nextID)
	key := spec.ArtifactID + "/" + spec.ReleaseID
	b.launchCount[key]++
	attempt := b.launchCount[key]
	hook := b.launchHook
	b.mu.Unlock()

	var proc *fakeProc
	var err error
	if hook != nil {
		proc, err = hook(spec, attempt)
		if err != nil {
			return runtime.Handle{}, err
		}
	} else {
		proc = newHealthyProc(spec, attempt)
	}
	proc.id = id

	b.mu.Lock()
	b.instances[id] = proc
	b.mu.Unlock()

	endpoint := ""
	if proc.srv != nil {
		endpoint = proc.srv.URL
	}
	return runtime.Handle{ID: id, Endpoint: endpoint}, nil
}

func newHealthyProc(spec runtime.StartSpec, attempt int) *fakeProc {
	p := &fakeProc{
		running: true,
		logs:    []string{fmt.Sprintf("booted release %s attempt %d", spec.ReleaseID, attempt)},
	}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health" || r.URL.Path == "/":
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "ok:%s:attempt=%d", spec.ReleaseID, attempt)
		case r.URL.Path == "/data" && r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			if err := os.WriteFile(filepath.Join(spec.DataDir, "state.txt"), body, 0o644); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("saved"))
		case r.URL.Path == "/data" && r.Method == http.MethodGet:
			data, err := os.ReadFile(filepath.Join(spec.DataDir, "state.txt"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	return p
}

func (b *fakeContainerBackend) Stop(_ context.Context, handle runtime.Handle) error {
	b.mu.Lock()
	proc := b.instances[handle.ID]
	b.mu.Unlock()
	if proc == nil {
		return nil
	}
	proc.mu.Lock()
	proc.running = false
	if proc.srv != nil {
		proc.srv.Close()
		proc.srv = nil
	}
	proc.mu.Unlock()
	return nil
}

func (b *fakeContainerBackend) Remove(_ context.Context, handle runtime.Handle) error {
	b.mu.Lock()
	proc := b.instances[handle.ID]
	delete(b.instances, handle.ID)
	b.mu.Unlock()
	if proc != nil {
		proc.mu.Lock()
		if proc.srv != nil {
			proc.srv.Close()
			proc.srv = nil
		}
		proc.mu.Unlock()
	}
	return nil
}

func (b *fakeContainerBackend) Logs(_ context.Context, handle runtime.Handle) (string, error) {
	b.mu.Lock()
	proc := b.instances[handle.ID]
	b.mu.Unlock()
	if proc == nil {
		return "", nil
	}
	proc.mu.Lock()
	defer proc.mu.Unlock()
	return strings.Join(proc.logs, "\n"), nil
}

func (b *fakeContainerBackend) Inspect(_ context.Context, handle runtime.Handle) (runtime.ProcessState, error) {
	b.mu.Lock()
	proc := b.instances[handle.ID]
	b.mu.Unlock()
	if proc == nil {
		return runtime.ProcessState{Running: false, ExitCode: 1}, nil
	}
	proc.mu.Lock()
	defer proc.mu.Unlock()
	return runtime.ProcessState{Running: proc.running, ExitCode: proc.exitCode}, nil
}

func (b *fakeContainerBackend) Close() error {
	b.mu.Lock()
	procs := make([]*fakeProc, 0, len(b.instances))
	for _, p := range b.instances {
		procs = append(procs, p)
	}
	b.instances = make(map[string]*fakeProc)
	b.mu.Unlock()
	for _, p := range procs {
		p.mu.Lock()
		if p.srv != nil {
			p.srv.Close()
			p.srv = nil
		}
		p.mu.Unlock()
	}
	return nil
}

func (b *fakeContainerBackend) launches(artifactID, releaseID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.launchCount[artifactID+"/"+releaseID]
}

func (b *fakeContainerBackend) builds(artifactID, releaseID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buildCount[artifactID+"/"+releaseID]
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for condition: %s", desc)
}

func TestSupervisorHealthcheckGateAndBootLogCapture(t *testing.T) {
	backend := newFakeContainerBackend()
	sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
		HealthcheckTimeout:  300 * time.Millisecond,
		HealthcheckInterval: 20 * time.Millisecond,
		MonitorInterval:     20 * time.Millisecond,
		IdleTimeout:         10 * time.Second,
	})
	t.Cleanup(func() { _ = sup.Close() })

	dataDir := t.TempDir()
	ctx := context.Background()

	// Start healthy Release v1.
	v1, err := sup.Start(ctx, runtime.StartSpec{
		ArtifactID: "art-1",
		Slug:       "demo",
		ReleaseID:  "rel-v1",
		DataDir:    dataDir,
		Manifest:   contract.Manifest{Start: "node server.js", Healthcheck: "/health"},
	})
	if err != nil {
		t.Fatalf("start v1: %v", err)
	}
	if v1.Endpoint == "" {
		t.Fatal("expected v1 endpoint")
	}

	t.Run("rejects Release that crashes on boot and preserves live v1", func(t *testing.T) {
		backend.launchHook = func(spec runtime.StartSpec, _ int) (*fakeProc, error) {
			return &fakeProc{
				running:  false,
				exitCode: 1,
				logs:     []string{"SyntaxError: Unexpected token in server.js"},
			}, nil
		}
		t.Cleanup(func() { backend.launchHook = nil })

		inst, err := sup.Start(ctx, runtime.StartSpec{
			ArtifactID: "art-1",
			Slug:       "demo",
			ReleaseID:  "rel-crash-boot",
			DataDir:    dataDir,
			Manifest:   contract.Manifest{Start: "node server.js", Healthcheck: "/health"},
		})
		if err == nil {
			t.Fatal("expected error for crashing boot")
		}
		if !strings.Contains(inst.BuildLog, "SyntaxError: Unexpected token") {
			t.Fatalf("expected boot logs captured in BuildLog, got %q", inst.BuildLog)
		}

		// Live v1 must remain reachable.
		ep, err := sup.ResolveEndpoint(ctx, "art-1", "rel-v1")
		if err != nil {
			t.Fatalf("v1 should remain healthy: %v", err)
		}
		resp, err := http.Get(ep + "/health")
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("v1 health failed: err=%v resp=%v", err, resp)
		}
		resp.Body.Close()
	})

	t.Run("rejects Release that fails healthcheck endpoint and captures logs", func(t *testing.T) {
		backend.launchHook = func(spec runtime.StartSpec, _ int) (*fakeProc, error) {
			p := &fakeProc{
				running: true,
				logs:    []string{"DB connection refused on startup"},
			}
			p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "not ready", http.StatusServiceUnavailable)
			}))
			return p, nil
		}
		t.Cleanup(func() { backend.launchHook = nil })

		inst, err := sup.Start(ctx, runtime.StartSpec{
			ArtifactID: "art-1",
			Slug:       "demo",
			ReleaseID:  "rel-bad-health",
			DataDir:    dataDir,
			Manifest:   contract.Manifest{Start: "node server.js", Healthcheck: "/health"},
		})
		if err == nil {
			t.Fatal("expected healthcheck timeout error")
		}
		if !strings.Contains(inst.BuildLog, "DB connection refused on startup") {
			t.Fatalf("expected boot logs captured on healthcheck failure, got %q", inst.BuildLog)
		}

		// Live v1 still reachable.
		if _, err := sup.ResolveEndpoint(ctx, "art-1", "rel-v1"); err != nil {
			t.Fatalf("v1 should still be live: %v", err)
		}
	})
}

func TestSupervisorCrashBackoffRestart(t *testing.T) {
	t.Run("restarts crashing container with backoff and recovers within 3 attempts", func(t *testing.T) {
		backend := newFakeContainerBackend()
		var activeProc atomic.Pointer[fakeProc]
		var launchTimes []time.Time
		var timeMu sync.Mutex

		backend.launchHook = func(spec runtime.StartSpec, attempt int) (*fakeProc, error) {
			timeMu.Lock()
			launchTimes = append(launchTimes, time.Now())
			timeMu.Unlock()
			p := newHealthyProc(spec, attempt)
			activeProc.Store(p)
			return p, nil
		}

		sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
			HealthcheckTimeout:  500 * time.Millisecond,
			HealthcheckInterval: 15 * time.Millisecond,
			MonitorInterval:     15 * time.Millisecond,
			RestartBackoffBase:  40 * time.Millisecond,
			MaxRestartAttempts:  3,
			IdleTimeout:         10 * time.Second,
		})
		t.Cleanup(func() { _ = sup.Close() })

		ctx := context.Background()
		_, err := sup.Start(ctx, runtime.StartSpec{
			ArtifactID: "art-recover",
			Slug:       "recover",
			ReleaseID:  "rel-1",
			DataDir:    t.TempDir(),
			Manifest:   contract.Manifest{Start: "node app.js", Healthcheck: "/health"},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}

		// Crash the live process once.
		activeProc.Load().crash(137, "FATAL: transient OOM crash")

		// Wait for supervisor to auto-restart it (launch #2).
		waitForCondition(t, 2*time.Second, "container recovered on attempt 2", func() bool {
			st, ok := sup.Status("art-recover", "rel-1")
			return ok && st.State == runtime.StateRunning && backend.launches("art-recover", "rel-1") == 2
		})

		ep, err := sup.ResolveEndpoint(ctx, "art-recover", "rel-1")
		if err != nil {
			t.Fatalf("ResolveEndpoint after recovery: %v", err)
		}
		resp, err := http.Get(ep + "/health")
		if err != nil {
			t.Fatalf("GET after recovery: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !strings.Contains(string(body), "attempt=2") {
			t.Fatalf("expected restarted attempt=2, got %q", string(body))
		}

		logs, err := sup.Logs(ctx, "art-recover", "rel-1")
		if err != nil {
			t.Fatalf("Logs: %v", err)
		}
		if !strings.Contains(logs, "FATAL: transient OOM crash") {
			t.Fatalf("expected retained crash logs, got %q", logs)
		}
	})

	t.Run("marks unhealthy after 3 failed restart attempts and exposes runtime logs", func(t *testing.T) {
		backend := newFakeContainerBackend()
		var initialProc atomic.Pointer[fakeProc]

		backend.launchHook = func(spec runtime.StartSpec, attempt int) (*fakeProc, error) {
			if attempt == 1 {
				p := newHealthyProc(spec, attempt)
				initialProc.Store(p)
				return p, nil
			}
			// Every subsequent restart attempt crashes immediately on boot.
			return &fakeProc{
				running:  false,
				exitCode: 1,
				logs:     []string{fmt.Sprintf("crash-loop attempt %d: segfault", attempt-1)},
			}, nil
		}

		sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
			HealthcheckTimeout:  300 * time.Millisecond,
			HealthcheckInterval: 15 * time.Millisecond,
			MonitorInterval:     15 * time.Millisecond,
			RestartBackoffBase:  25 * time.Millisecond,
			MaxRestartAttempts:  3,
			IdleTimeout:         10 * time.Second,
		})
		t.Cleanup(func() { _ = sup.Close() })

		ctx := context.Background()
		_, err := sup.Start(ctx, runtime.StartSpec{
			ArtifactID: "art-crashloop",
			Slug:       "crashloop",
			ReleaseID:  "rel-1",
			DataDir:    t.TempDir(),
			Manifest:   contract.Manifest{Start: "python app.py", Healthcheck: "/health"},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}

		initialProc.Load().crash(1, "initial panic: unhandled exception")

		waitForCondition(t, 3*time.Second, "instance marked unhealthy after 3 retries", func() bool {
			st, ok := sup.Status("art-crashloop", "rel-1")
			return ok && st.State == runtime.StateUnhealthy
		})

		st, _ := sup.Status("art-crashloop", "rel-1")
		if st.RestartAttempts != 3 {
			t.Fatalf("expected 3 restart attempts, got %d", st.RestartAttempts)
		}
		// 1 initial launch + 3 restart attempts = 4 total launches.
		if got := backend.launches("art-crashloop", "rel-1"); got != 4 {
			t.Fatalf("expected 4 total launches (1 initial + 3 retries), got %d", got)
		}

		if _, err := sup.ResolveEndpoint(ctx, "art-crashloop", "rel-1"); !errors.Is(err, runtime.ErrUnhealthy) {
			t.Fatalf("expected ErrUnhealthy, got %v", err)
		}

		logs, err := sup.Logs(ctx, "art-crashloop", "rel-1")
		if err != nil {
			t.Fatalf("Logs: %v", err)
		}
		for _, want := range []string{"initial panic", "crash-loop attempt 1", "crash-loop attempt 3"} {
			if !strings.Contains(logs, want) {
				t.Fatalf("expected logs to include %q, got:\n%s", want, logs)
			}
		}
	})
}

func TestSupervisorIdleAutoSleepColdWakeAndAlwaysOn(t *testing.T) {
	backend := newFakeContainerBackend()
	// Add a slight launch delay on cold-wake to verify concurrent request holding.
	backend.launchHook = func(spec runtime.StartSpec, attempt int) (*fakeProc, error) {
		if attempt > 1 {
			time.Sleep(80 * time.Millisecond)
		}
		return newHealthyProc(spec, attempt), nil
	}

	sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
		HealthcheckTimeout:  1 * time.Second,
		HealthcheckInterval: 15 * time.Millisecond,
		MonitorInterval:     20 * time.Millisecond,
		IdleTimeout:         120 * time.Millisecond,
	})
	t.Cleanup(func() { _ = sup.Close() })

	ctx := context.Background()
	dataDir := t.TempDir()

	// Start normal (sleep-eligible) Artifact.
	_, err := sup.Start(ctx, runtime.StartSpec{
		ArtifactID: "art-sleepy",
		Slug:       "sleepy",
		ReleaseID:  "rel-1",
		DataDir:    dataDir,
		Manifest:   contract.Manifest{Start: "node server.js", Healthcheck: "/health"},
	})
	if err != nil {
		t.Fatalf("Start sleepy: %v", err)
	}

	// Start always-on Artifact.
	_, err = sup.Start(ctx, runtime.StartSpec{
		ArtifactID: "art-always",
		Slug:       "always",
		ReleaseID:  "rel-1",
		DataDir:    t.TempDir(),
		AlwaysOn:   true,
		Manifest:   contract.Manifest{Start: "node server.js", Healthcheck: "/health"},
	})
	if err != nil {
		t.Fatalf("Start always-on: %v", err)
	}

	// Wait for sleepy Artifact to transition to StateSleeping.
	waitForCondition(t, 2*time.Second, "sleepy artifact auto-sleeps", func() bool {
		st, ok := sup.Status("art-sleepy", "rel-1")
		return ok && st.State == runtime.StateSleeping
	})

	// Always-on Artifact must still be running with only 1 launch.
	alwaysSt, ok := sup.Status("art-always", "rel-1")
	if !ok || alwaysSt.State != runtime.StateRunning {
		t.Fatalf("always-on artifact should remain running, got %+v", alwaysSt)
	}

	// Fire 5 concurrent cold-wake requests against the sleeping Artifact.
	// All 5 must hold, share a single wake launch, and succeed without error.
	const concurrent = 5
	var wg sync.WaitGroup
	errs := make(chan error, concurrent)
	for i := 0; i < concurrent; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ep, err := sup.ResolveEndpoint(ctx, "art-sleepy", "rel-1")
			if err != nil {
				errs <- err
				return
			}
			resp, err := http.Get(ep + "/health")
			if err != nil {
				errs <- err
				return
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "attempt=2") {
				errs <- fmt.Errorf("unexpected response: %d %q", resp.StatusCode, string(body))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent cold-wake error: %v", err)
	}

	// Cold-wake must reuse the already-built image (builds == 1) and deduplicate launch (launches == 2).
	if got := backend.builds("art-sleepy", "rel-1"); got != 1 {
		t.Fatalf("expected 1 build (reused across cold-wake), got %d", got)
	}
	if got := backend.launches("art-sleepy", "rel-1"); got != 2 {
		t.Fatalf("expected 2 launches (1 initial + 1 deduplicated cold-wake), got %d", got)
	}
	st, _ := sup.Status("art-sleepy", "rel-1")
	if st.State != runtime.StateRunning {
		t.Fatalf("expected running after cold-wake, got %s", st.State)
	}

	// Toggle SetAlwaysOn(true) on art-sleepy and verify it stays awake past 2x idle window.
	sup.SetAlwaysOn("art-sleepy", true)
	time.Sleep(300 * time.Millisecond)
	st, _ = sup.Status("art-sleepy", "rel-1")
	if st.State != runtime.StateRunning {
		t.Fatalf("expected art-sleepy to stay running after SetAlwaysOn(true), got %s", st.State)
	}
}

func TestSupervisorFailedColdWakeReturnsErrorImmediately(t *testing.T) {
	backend := newFakeContainerBackend()
	sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
		HealthcheckTimeout:  200 * time.Millisecond,
		HealthcheckInterval: 15 * time.Millisecond,
		MonitorInterval:     20 * time.Millisecond,
		IdleTimeout:         100 * time.Millisecond,
	})
	t.Cleanup(func() { _ = sup.Close() })

	ctx := context.Background()
	if _, err := sup.Start(ctx, runtime.StartSpec{
		ArtifactID: "art-failwake",
		Slug:       "failwake",
		ReleaseID:  "rel-1",
		DataDir:    t.TempDir(),
		Manifest:   contract.Manifest{Start: "node app.js", Healthcheck: "/health"},
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	waitForCondition(t, 2*time.Second, "artifact sleeps", func() bool {
		st, ok := sup.Status("art-failwake", "rel-1")
		return ok && st.State == runtime.StateSleeping
	})

	backend.launchHook = func(_ runtime.StartSpec, _ int) (*fakeProc, error) {
		return nil, errors.New("simulated docker launch error")
	}

	wakeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := sup.ResolveEndpoint(wakeCtx, "art-failwake", "rel-1"); err == nil || !strings.Contains(err.Error(), "simulated docker launch error") {
		t.Fatalf("expected wake launch error without infinite retry, got %v", err)
	}
}

func TestSupervisorDataPersistenceAcrossReleasesAndRollback(t *testing.T) {
	backend := newFakeContainerBackend()
	sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
		HealthcheckTimeout:  500 * time.Millisecond,
		HealthcheckInterval: 15 * time.Millisecond,
		MonitorInterval:     20 * time.Millisecond,
		IdleTimeout:         10 * time.Second,
	})
	t.Cleanup(func() { _ = sup.Close() })

	ctx := context.Background()
	sharedDataDir := t.TempDir()

	// Release v1 writes to /data.
	v1, err := sup.Start(ctx, runtime.StartSpec{
		ArtifactID: "art-data",
		Slug:       "notes",
		ReleaseID:  "rel-v1",
		DataDir:    sharedDataDir,
		Manifest:   contract.Manifest{Start: "node v1.js", Healthcheck: "/health"},
	})
	if err != nil {
		t.Fatalf("start v1: %v", err)
	}
	resp, err := http.Post(v1.Endpoint+"/data", "text/plain", strings.NewReader("note-from-v1"))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("write v1 data: err=%v resp=%v", err, resp)
	}
	resp.Body.Close()

	// Release v2 starts with same sharedDataDir, reads v1 data, appends new data; v1 stopped.
	v2, err := sup.Start(ctx, runtime.StartSpec{
		ArtifactID: "art-data",
		Slug:       "notes",
		ReleaseID:  "rel-v2",
		DataDir:    sharedDataDir,
		Manifest:   contract.Manifest{Start: "node v2.js", Healthcheck: "/health"},
	})
	if err != nil {
		t.Fatalf("start v2: %v", err)
	}
	_ = sup.Stop(ctx, "art-data", "rel-v1")

	resp, err = http.Get(v2.Endpoint + "/data")
	if err != nil {
		t.Fatalf("read data in v2: %v", err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != "note-from-v1" {
		t.Fatalf("expected v1 data in v2, got %q", string(got))
	}

	resp, err = http.Post(v2.Endpoint+"/data", "text/plain", strings.NewReader("note-from-v1+v2"))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("write v2 data: err=%v resp=%v", err, resp)
	}
	resp.Body.Close()

	// Rollback to v1 with same sharedDataDir; v2 stopped. Data from v1+v2 must remain intact.
	v1Rollback, err := sup.Start(ctx, runtime.StartSpec{
		ArtifactID: "art-data",
		Slug:       "notes",
		ReleaseID:  "rel-v1",
		DataDir:    sharedDataDir,
		Manifest:   contract.Manifest{Start: "node v1.js", Healthcheck: "/health"},
	})
	if err != nil {
		t.Fatalf("rollback start v1: %v", err)
	}
	_ = sup.Stop(ctx, "art-data", "rel-v2")

	resp, err = http.Get(v1Rollback.Endpoint + "/data")
	if err != nil {
		t.Fatalf("read data after rollback: %v", err)
	}
	got, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != "note-from-v1+v2" {
		t.Fatalf("expected persisted data after rollback, got %q", string(got))
	}
}

func TestSupervisorDefaultHealthcheckPathAndStatus(t *testing.T) {
	t.Run("defaults to /healthz and accepts 2xx", func(t *testing.T) {
		backend := newFakeContainerBackend()
		var probedPaths []string
		var mu sync.Mutex
		backend.launchHook = func(spec runtime.StartSpec, _ int) (*fakeProc, error) {
			p := &fakeProc{running: true}
			p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				probedPaths = append(probedPaths, r.URL.Path)
				mu.Unlock()
				if r.URL.Path == "/healthz" {
					w.WriteHeader(http.StatusOK)
					return
				}
				http.NotFound(w, r)
			}))
			return p, nil
		}

		sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
			HealthcheckTimeout:  300 * time.Millisecond,
			HealthcheckInterval: 15 * time.Millisecond,
			MonitorInterval:     50 * time.Millisecond,
		})
		t.Cleanup(func() { _ = sup.Close() })

		if _, err := sup.Start(context.Background(), runtime.StartSpec{
			ArtifactID: "art-default-hc",
			Slug:       "default-hc",
			ReleaseID:  "rel-1",
			DataDir:    t.TempDir(),
			Manifest:   contract.Manifest{Start: "node server.js"},
		}); err != nil {
			t.Fatalf("expected default /healthz 200 to pass, got %v", err)
		}
		mu.Lock()
		gotPaths := append([]string(nil), probedPaths...)
		mu.Unlock()
		if len(gotPaths) == 0 || gotPaths[0] != "/healthz" {
			t.Fatalf("expected default healthcheck path /healthz, got %v", gotPaths)
		}
	})

	t.Run("rejects 3xx redirect on healthcheck", func(t *testing.T) {
		backend := newFakeContainerBackend()
		backend.launchHook = func(spec runtime.StartSpec, _ int) (*fakeProc, error) {
			p := &fakeProc{running: true}
			p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" {
					http.Redirect(w, r, "/login", http.StatusFound)
					return
				}
				http.NotFound(w, r)
			}))
			return p, nil
		}

		sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
			HealthcheckTimeout:  200 * time.Millisecond,
			HealthcheckInterval: 15 * time.Millisecond,
			MonitorInterval:     50 * time.Millisecond,
		})
		t.Cleanup(func() { _ = sup.Close() })

		if _, err := sup.Start(context.Background(), runtime.StartSpec{
			ArtifactID: "art-redirect-hc",
			Slug:       "redirect-hc",
			ReleaseID:  "rel-1",
			DataDir:    t.TempDir(),
			Manifest:   contract.Manifest{Start: "node server.js"},
		}); err == nil {
			t.Fatal("expected 302 redirect on healthcheck to be rejected (2xx required)")
		}
	})
}
