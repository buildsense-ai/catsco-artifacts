package scheduler_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/scheduler"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func TestParseCronExpressions(t *testing.T) {
	cases := []struct {
		expr    string
		matches []time.Time
		misses  []time.Time
	}{
		{
			expr: "*/15 * * * *",
			matches: []time.Time{
				time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
				time.Date(2026, 6, 1, 8, 15, 0, 0, time.UTC),
				time.Date(2026, 6, 1, 8, 45, 0, 0, time.UTC),
			},
			misses: []time.Time{
				time.Date(2026, 6, 1, 8, 14, 0, 0, time.UTC),
				time.Date(2026, 6, 1, 8, 16, 0, 0, time.UTC),
			},
		},
		{
			expr: "30 9 * * 1-5",
			matches: []time.Time{
				time.Date(2026, 6, 1, 9, 30, 0, 0, time.UTC), // Monday
				time.Date(2026, 6, 5, 9, 30, 0, 0, time.UTC), // Friday
			},
			misses: []time.Time{
				time.Date(2026, 6, 6, 9, 30, 0, 0, time.UTC), // Saturday
				time.Date(2026, 6, 7, 9, 30, 0, 0, time.UTC), // Sunday
				time.Date(2026, 6, 1, 10, 30, 0, 0, time.UTC),
			},
		},
		{
			expr: "0 0 * * 7", // 7 == Sunday
			matches: []time.Time{
				time.Date(2026, 6, 7, 0, 0, 0, 0, time.UTC), // Sunday
			},
			misses: []time.Time{
				time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC), // Monday
			},
		},
		{
			expr: "5,35 8-10/2 1,15 6 *",
			matches: []time.Time{
				time.Date(2026, 6, 1, 8, 5, 0, 0, time.UTC),
				time.Date(2026, 6, 15, 10, 35, 0, 0, time.UTC),
			},
			misses: []time.Time{
				time.Date(2026, 6, 1, 9, 5, 0, 0, time.UTC),
				time.Date(2026, 7, 1, 8, 5, 0, 0, time.UTC),
			},
		},
		{
			expr: "@daily",
			matches: []time.Time{
				time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
			},
			misses: []time.Time{
				time.Date(2026, 6, 1, 0, 1, 0, 0, time.UTC),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			parsed, err := scheduler.ParseCron(tc.expr)
			if err != nil {
				t.Fatalf("ParseCron(%q): %v", tc.expr, err)
			}
			for _, ts := range tc.matches {
				if !parsed.Matches(ts) {
					t.Fatalf("expected %q to match %v", tc.expr, ts)
				}
			}
			for _, ts := range tc.misses {
				if parsed.Matches(ts) {
					t.Fatalf("expected %q NOT to match %v", tc.expr, ts)
				}
			}
		})
	}

	for _, invalid := range []string{"", "* * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "*/0 * * * *", "5-2 * * * *", "foo * * * *"} {
		if _, err := scheduler.ParseCron(invalid); err == nil {
			t.Fatalf("expected ParseCron(%q) to fail", invalid)
		}
	}
}

type cronHit struct {
	Method       string
	Path         string
	ArtifactID   string
	ScheduleName string
}

type fakeCronBackend struct {
	mu       sync.Mutex
	nextID   int
	procs    map[string]*httptest.Server
	running  map[string]bool
	launches int
	hits     []cronHit
}

func newFakeCronBackend() *fakeCronBackend {
	return &fakeCronBackend{
		procs:   make(map[string]*httptest.Server),
		running: make(map[string]bool),
	}
}

func (b *fakeCronBackend) Build(_ context.Context, spec runtime.StartSpec) (runtime.BuildResult, error) {
	return runtime.BuildResult{ImageID: "img-" + spec.ReleaseID}, nil
}

func (b *fakeCronBackend) Launch(_ context.Context, _ runtime.StartSpec, _ runtime.BuildResult) (runtime.Handle, error) {
	b.mu.Lock()
	b.nextID++
	b.launches++
	id := fmt.Sprintf("cron-proc-%d", b.nextID)
	b.mu.Unlock()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		b.mu.Lock()
		b.hits = append(b.hits, cronHit{
			Method:       r.Method,
			Path:         r.URL.Path,
			ArtifactID:   r.Header.Get(contract.HeaderArtifactID),
			ScheduleName: r.Header.Get(contract.HeaderScheduleName),
		})
		b.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))

	b.mu.Lock()
	b.procs[id] = srv
	b.running[id] = true
	b.mu.Unlock()

	return runtime.Handle{ID: id, Endpoint: srv.URL}, nil
}

func (b *fakeCronBackend) Stop(_ context.Context, h runtime.Handle) error {
	b.mu.Lock()
	srv := b.procs[h.ID]
	b.running[h.ID] = false
	delete(b.procs, h.ID)
	b.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
	return nil
}

func (b *fakeCronBackend) Remove(ctx context.Context, h runtime.Handle) error {
	return b.Stop(ctx, h)
}

func (b *fakeCronBackend) Logs(_ context.Context, _ runtime.Handle) (string, error) {
	return "", nil
}

func (b *fakeCronBackend) Inspect(_ context.Context, h runtime.Handle) (runtime.ProcessState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return runtime.ProcessState{Running: b.running[h.ID]}, nil
}

func (b *fakeCronBackend) Close() error {
	b.mu.Lock()
	srvs := make([]*httptest.Server, 0, len(b.procs))
	for _, s := range b.procs {
		srvs = append(srvs, s)
	}
	b.procs = make(map[string]*httptest.Server)
	b.mu.Unlock()
	for _, s := range srvs {
		s.Close()
	}
	return nil
}

func (b *fakeCronBackend) getHits() []cronHit {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]cronHit, len(b.hits))
	copy(out, b.hits)
	return out
}

func (b *fakeCronBackend) getLaunches() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.launches
}

func TestSchedulerWakesSleepingDynamicArtifactOnSchedule(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "sched.db")
	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	backend := newFakeCronBackend()
	sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
		HealthcheckTimeout:  500 * time.Millisecond,
		HealthcheckInterval: 15 * time.Millisecond,
		MonitorInterval:     20 * time.Millisecond,
		IdleTimeout:         100 * time.Millisecond,
	})
	t.Cleanup(func() { _ = sup.Close() })

	// Create a dynamic Artifact with two declared schedules and promote it live.
	art, err := st.CreateArtifact(ctx, contract.Artifact{
		ID:         "art_cron_1",
		Slug:       "cron-demo",
		Title:      "Cron Demo",
		OwnerID:    "user-alice",
		Visibility: contract.VisibilityPrivate,
	})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}

	manifestJSON := `{
		"title": "Cron Demo",
		"start": "node app.js",
		"healthcheck": "/health",
		"schedules": [
			{"name": "morning-sync", "cron": "30 8 * * *", "method": "POST", "path": "/cron/sync"},
			{"name": "quarter-ping", "cron": "*/15 * * * *", "method": "GET", "path": "/cron/ping"}
		]
	}`
	rel, err := st.CreateRelease(ctx, contract.Release{
		ID:           "rel_cron_1",
		ArtifactID:   art.ID,
		Mode:         contract.HostingModeDynamic,
		Status:       contract.ReleaseStatusBuilding,
		ManifestJSON: manifestJSON,
	})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}

	manifest, err := contract.ParseManifest([]byte(manifestJSON))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if _, err := sup.Start(ctx, runtime.StartSpec{
		ArtifactID: art.ID,
		Slug:       art.Slug,
		ReleaseID:  rel.ID,
		SourceDir:  t.TempDir(),
		DataDir:    t.TempDir(),
		Manifest:   manifest,
	}); err != nil {
		t.Fatalf("Supervisor.Start: %v", err)
	}
	if _, _, err := st.PromoteRelease(ctx, art.ID, rel.ID, contract.HostingModeDynamic); err != nil {
		t.Fatalf("PromoteRelease: %v", err)
	}

	// Also create a static Artifact (must be ignored safely by scheduler).
	staticArt, _ := st.CreateArtifact(ctx, contract.Artifact{
		ID:         "art_static_1",
		Slug:       "static-demo",
		Title:      "Static",
		OwnerID:    "user-alice",
		Visibility: contract.VisibilityPublic,
	})
	staticRel, _ := st.CreateRelease(ctx, contract.Release{
		ID:           "rel_static_1",
		ArtifactID:   staticArt.ID,
		Mode:         contract.HostingModeStatic,
		Status:       contract.ReleaseStatusLive,
		ManifestJSON: `{"schedules":[{"name":"ignored","cron":"* * * * *","path":"/noop"}]}`,
	})
	_, _, _ = st.PromoteRelease(ctx, staticArt.ID, staticRel.ID, contract.HostingModeStatic)

	// Wait for dynamic Artifact to auto-sleep.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if status, ok := sup.Status(art.ID, rel.ID); ok && status.State == runtime.StateSleeping {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if status, ok := sup.Status(art.ID, rel.ID); !ok || status.State != runtime.StateSleeping {
		t.Fatalf("expected dynamic Artifact to auto-sleep before schedule tick, got %+v", status)
	}
	if backend.getLaunches() != 1 {
		t.Fatalf("expected 1 initial launch, got %d", backend.getLaunches())
	}

	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 6, 1, 8, 14, 0, 0, time.UTC)
	)
	sched := scheduler.New(scheduler.Config{
		Store:  st,
		Driver: sup,
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	})

	// 08:14 -> no schedule matches, container stays asleep.
	res0 := sched.Tick(ctx)
	if len(res0) != 0 {
		t.Fatalf("expected 0 runs at 08:14, got %+v", res0)
	}
	if status, _ := sup.Status(art.ID, rel.ID); status.State != runtime.StateSleeping {
		t.Fatalf("expected container to stay sleeping at 08:14, got %+v", status)
	}

	// 08:30 -> both morning-sync and quarter-ping fire, waking the sleeping container!
	clockMu.Lock()
	now = time.Date(2026, 6, 1, 8, 30, 5, 0, time.UTC)
	clockMu.Unlock()

	res1 := sched.Tick(ctx)
	if len(res1) != 2 {
		t.Fatalf("expected 2 scheduled runs at 08:30, got %+v", res1)
	}
	for _, r := range res1 {
		if r.Err != nil || r.StatusCode != http.StatusOK {
			t.Fatalf("scheduled run failed: %+v", r)
		}
	}
	if backend.getLaunches() != 2 {
		t.Fatalf("expected sleeping container to be cold-woken (launch #2), got %d launches", backend.getLaunches())
	}

	hits := backend.getHits()
	if len(hits) != 2 {
		t.Fatalf("expected 2 HTTP hits on woken container, got %+v", hits)
	}
	seen := make(map[string]cronHit)
	for _, h := range hits {
		seen[h.ScheduleName] = h
	}
	if syncHit, ok := seen["morning-sync"]; !ok || syncHit.Method != http.MethodPost || syncHit.Path != "/cron/sync" || syncHit.ArtifactID != art.ID {
		t.Fatalf("unexpected morning-sync hit: %+v", syncHit)
	}
	if pingHit, ok := seen["quarter-ping"]; !ok || pingHit.Method != http.MethodGet || pingHit.Path != "/cron/ping" || pingHit.ArtifactID != art.ID {
		t.Fatalf("unexpected quarter-ping hit: %+v", pingHit)
	}

	// Re-ticking within the same minute (08:30:45) must deduplicate and NOT double-fire.
	clockMu.Lock()
	now = time.Date(2026, 6, 1, 8, 30, 45, 0, time.UTC)
	clockMu.Unlock()
	resDup := sched.Tick(ctx)
	if len(resDup) != 0 {
		t.Fatalf("expected 0 duplicate runs in same minute, got %+v", resDup)
	}

	// 08:45 -> only quarter-ping fires.
	clockMu.Lock()
	now = time.Date(2026, 6, 1, 8, 45, 0, 0, time.UTC)
	clockMu.Unlock()
	res2 := sched.Tick(ctx)
	if len(res2) != 1 || res2[0].ScheduleName != "quarter-ping" || res2[0].Err != nil {
		t.Fatalf("expected only quarter-ping at 08:45, got %+v", res2)
	}
}

func TestSchedulerPersistsRunStateAndDeduplicatesAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "sched-restart.db")
	st1, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite #1: %v", err)
	}
	t.Cleanup(func() { _ = st1.Close() })

	backend := newFakeCronBackend()
	sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
		HealthcheckTimeout:  500 * time.Millisecond,
		HealthcheckInterval: 15 * time.Millisecond,
		MonitorInterval:     50 * time.Millisecond,
		IdleTimeout:         10 * time.Second,
	})
	t.Cleanup(func() { _ = sup.Close() })

	art, err := st1.CreateArtifact(ctx, contract.Artifact{
		ID:         "art_sched_persist",
		Slug:       "sched-persist",
		Title:      "Persist Cron",
		OwnerID:    "user-alice",
		Visibility: contract.VisibilityPrivate,
	})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}
	manifestJSON := `{
		"title": "Persist Cron",
		"start": "node app.js",
		"healthcheck": "/health",
		"schedules": [
			{"name": "quarter-ping", "cron": "*/15 * * * *", "method": "POST", "path": "/cron/ping"}
		]
	}`
	rel, err := st1.CreateRelease(ctx, contract.Release{
		ID:           "rel_sched_persist_1",
		ArtifactID:   art.ID,
		Mode:         contract.HostingModeDynamic,
		Status:       contract.ReleaseStatusBuilding,
		ManifestJSON: manifestJSON,
	})
	if err != nil {
		t.Fatalf("CreateRelease: %v", err)
	}
	manifest, _ := contract.ParseManifest([]byte(manifestJSON))
	if _, err := sup.Start(ctx, runtime.StartSpec{
		ArtifactID: art.ID,
		Slug:       art.Slug,
		ReleaseID:  rel.ID,
		SourceDir:  t.TempDir(),
		DataDir:    t.TempDir(),
		Manifest:   manifest,
	}); err != nil {
		t.Fatalf("Supervisor.Start: %v", err)
	}
	if _, _, err := st1.PromoteRelease(ctx, art.ID, rel.ID, contract.HostingModeDynamic); err != nil {
		t.Fatalf("PromoteRelease: %v", err)
	}

	// Scheduler #1 fires at 08:30:05 UTC.
	sched1 := scheduler.New(scheduler.Config{
		Store:  st1,
		Driver: sup,
		Now:    func() time.Time { return time.Date(2026, 6, 1, 8, 30, 5, 0, time.UTC) },
	})
	res1 := sched1.Tick(ctx)
	if len(res1) != 1 || res1[0].Err != nil || res1[0].StatusCode != http.StatusOK {
		t.Fatalf("expected 1 successful run on scheduler #1, got %+v", res1)
	}

	// Verify run state is persisted in SQLite.
	persisted, err := st1.GetScheduleRun(ctx, art.ID, "quarter-ping")
	if err != nil {
		t.Fatalf("GetScheduleRun after scheduler #1: %v", err)
	}
	wantBucket := time.Date(2026, 6, 1, 8, 30, 0, 0, time.UTC)
	if !persisted.LastRunAt.Equal(wantBucket) || persisted.LastStatus != http.StatusOK || persisted.LastError != "" {
		t.Fatalf("unexpected persisted schedule run: %+v", persisted)
	}
	_ = st1.Close()

	// Re-open the same SQLite DB with a fresh Scheduler #2 within the SAME minute (08:30:40 UTC).
	st2, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite #2: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })

	sched2 := scheduler.New(scheduler.Config{
		Store:  st2,
		Driver: sup,
		Now:    func() time.Time { return time.Date(2026, 6, 1, 8, 30, 40, 0, time.UTC) },
	})
	resDup := sched2.Tick(ctx)
	if len(resDup) != 0 {
		t.Fatalf("expected 0 duplicate runs after restart within same minute, got %+v", resDup)
	}
	if got := len(backend.getHits()); got != 1 {
		t.Fatalf("expected exactly 1 total HTTP hit across restart in same minute, got %d", got)
	}

	// Next matching minute (08:45:00 UTC) fires normally on Scheduler #2 and updates SQLite.
	sched3 := scheduler.New(scheduler.Config{
		Store:  st2,
		Driver: sup,
		Now:    func() time.Time { return time.Date(2026, 6, 1, 8, 45, 0, 0, time.UTC) },
	})
	resNext := sched3.Tick(ctx)
	if len(resNext) != 1 || resNext[0].Err != nil {
		t.Fatalf("expected 1 run at next matching minute 08:45, got %+v", resNext)
	}
	updated, err := st2.GetScheduleRun(ctx, art.ID, "quarter-ping")
	if err != nil {
		t.Fatalf("GetScheduleRun after 08:45: %v", err)
	}
	wantNext := time.Date(2026, 6, 1, 8, 45, 0, 0, time.UTC)
	if !updated.LastRunAt.Equal(wantNext) || updated.LastStatus != http.StatusOK {
		t.Fatalf("expected updated persisted LastRunAt=%v, got %+v", wantNext, updated)
	}
}
