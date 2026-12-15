package scheduler

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

const (
	defaultTickInterval   = 15 * time.Second
	defaultRequestTimeout = 30 * time.Second
	actorTypeSchedule     = "schedule"
)

// RunResult summarizes one scheduled HTTP wakeup execution.
type RunResult struct {
	ArtifactID   string
	ReleaseID    string
	ScheduleName string
	Method       string
	Path         string
	ScheduledAt  time.Time
	StatusCode   int
	Err          error
}

// Config configures the lightweight Cron scheduler.
type Config struct {
	Store        store.Store
	Driver       runtime.Driver
	HTTPClient   *http.Client
	Now          func() time.Time
	TickInterval time.Duration
	Logger       *log.Logger
	OnRun        func(RunResult)
}

// Scheduler evaluates live dynamic Release artifact.json schedules[], wakes
// sleeping containers via RuntimeDriver.ResolveEndpoint, and invokes each
// matching schedule's configured HTTP path once per matching minute.
type Scheduler struct {
	store        store.Store
	driver       runtime.Driver
	client       *http.Client
	now          func() time.Time
	tickInterval time.Duration
	logger       *log.Logger
	onRun        func(RunResult)

	mu      sync.Mutex
	lastRun map[string]time.Time // "<artifactID>|<releaseID>|<scheduleKey>" -> minute bucket
}

// New constructs a Scheduler.
func New(cfg Config) *Scheduler {
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultRequestTimeout}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	interval := cfg.TickInterval
	if interval <= 0 {
		interval = defaultTickInterval
	}
	return &Scheduler{
		store:        cfg.Store,
		driver:       cfg.Driver,
		client:       client,
		now:          nowFn,
		tickInterval: interval,
		logger:       cfg.Logger,
		onRun:        cfg.OnRun,
		lastRun:      make(map[string]time.Time),
	}
}

// Run executes Tick periodically until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(s.tickInterval)
	defer ticker.Stop()

	// Evaluate immediately on start so schedules matching the current minute fire promptly.
	s.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Tick(ctx)
		}
	}
}

type dueJob struct {
	art      contract.Artifact
	rel      contract.Release
	name     string
	method   string
	path     string
	rawQuery string
	bucket   time.Time
}

// Tick evaluates all live dynamic Artifacts at the current clock minute, wakes
// any sleeping dynamic containers with matching schedules, and invokes their
// declared HTTP paths. Calling Tick multiple times within the same minute
// deduplicates automatically.
func (s *Scheduler) Tick(ctx context.Context) []RunResult {
	if s.store == nil || s.driver == nil {
		return nil
	}

	bucket := s.now().UTC().Truncate(time.Minute)
	artifacts, err := s.store.ListArtifacts(ctx, store.ListFilter{})
	if err != nil {
		if s.logger != nil {
			s.logger.Printf("scheduler: list artifacts failed: %v", err)
		}
		return nil
	}

	var due []dueJob
	activeKeys := make(map[string]struct{})
	for _, art := range artifacts {
		if art.LiveReleaseID == "" || art.Mode != contract.HostingModeDynamic {
			continue
		}
		rel, err := s.store.GetRelease(ctx, art.ID, art.LiveReleaseID)
		if err != nil || rel.Mode != contract.HostingModeDynamic || rel.Status != contract.ReleaseStatusLive {
			continue
		}
		manifest, err := contract.ParseManifest([]byte(rel.ManifestJSON))
		if err != nil || len(manifest.Schedules) == 0 {
			continue
		}

		for idx, spec := range manifest.Schedules {
			cronSched, method, cleanPath, rawQuery, err := ValidateScheduleSpec(spec)
			if err != nil {
				continue
			}
			name := strings.TrimSpace(spec.Name)
			if name == "" {
				name = fmt.Sprintf("schedule-%d", idx)
			}
			runKey := fmt.Sprintf("%s|%s|%s|%s", art.ID, rel.ID, name, cleanPath)
			activeKeys[runKey] = struct{}{}

			if !cronSched.Matches(bucket) {
				continue
			}
			if !s.claimMinute(ctx, runKey, art.ID, name, bucket) {
				continue
			}
			due = append(due, dueJob{
				art:      art,
				rel:      rel,
				name:     name,
				method:   method,
				path:     cleanPath,
				rawQuery: rawQuery,
				bucket:   bucket,
			})
		}
	}

	s.pruneStaleKeys(activeKeys)

	if len(due) == 0 {
		return nil
	}

	results := make([]RunResult, len(due))
	var wg sync.WaitGroup
	for i, job := range due {
		wg.Add(1)
		go func(idx int, j dueJob) {
			defer wg.Done()
			res := s.executeJob(ctx, j)
			errMsg := ""
			if res.Err != nil {
				errMsg = res.Err.Error()
			}
			_ = s.store.RecordScheduleRun(ctx, store.ScheduleRun{
				ArtifactID:   j.art.ID,
				ScheduleName: j.name,
				LastRunAt:    j.bucket,
				LastStatus:   res.StatusCode,
				LastError:    errMsg,
			})
			results[idx] = res
			if s.onRun != nil {
				s.onRun(res)
			}
			if res.Err != nil && s.logger != nil {
				s.logger.Printf("scheduler: artifact=%s schedule=%s %s %s failed: %v", j.art.ID, j.name, j.method, j.path, res.Err)
			}
		}(i, job)
	}
	wg.Wait()
	return results
}

func (s *Scheduler) executeJob(ctx context.Context, j dueJob) RunResult {
	res := RunResult{
		ArtifactID:   j.art.ID,
		ReleaseID:    j.rel.ID,
		ScheduleName: j.name,
		Method:       j.method,
		Path:         j.path,
		ScheduledAt:  j.bucket,
	}

	endpoint, err := s.driver.ResolveEndpoint(ctx, j.art.ID, j.rel.ID)
	if err != nil {
		res.Err = fmt.Errorf("resolve/wake dynamic artifact endpoint: %w", err)
		return res
	}

	baseURL, err := url.Parse(endpoint)
	if err != nil || baseURL.Host == "" {
		res.Err = fmt.Errorf("invalid runtime endpoint %q", endpoint)
		return res
	}
	target := *baseURL
	target.Path = strings.TrimSuffix(baseURL.Path, "/") + j.path
	target.RawPath = ""
	target.RawQuery = j.rawQuery

	req, err := http.NewRequestWithContext(ctx, j.method, target.String(), nil)
	if err != nil {
		res.Err = fmt.Errorf("build scheduled request: %w", err)
		return res
	}
	req.Header.Set(contract.HeaderArtifactID, j.art.ID)
	req.Header.Set(contract.HeaderArtifactSlug, j.art.Slug)
	req.Header.Set(contract.HeaderActorType, actorTypeSchedule)
	req.Header.Set(contract.HeaderScheduleName, j.name)

	resp, err := s.client.Do(req)
	if err != nil {
		res.Err = fmt.Errorf("invoke scheduled endpoint: %w", err)
		return res
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))

	res.StatusCode = resp.StatusCode
	if resp.StatusCode >= 400 {
		res.Err = fmt.Errorf("scheduled endpoint returned HTTP %d", resp.StatusCode)
	}
	return res
}

func (s *Scheduler) claimMinute(ctx context.Context, key, artifactID, scheduleName string, bucket time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.lastRun[key]; ok && prev.Equal(bucket) {
		return false
	}
	if persisted, err := s.store.GetScheduleRun(ctx, artifactID, scheduleName); err == nil {
		if persisted.LastRunAt.UTC().Truncate(time.Minute).Equal(bucket) {
			s.lastRun[key] = bucket
			return false
		}
	}
	s.lastRun[key] = bucket
	_ = s.store.RecordScheduleRun(ctx, store.ScheduleRun{
		ArtifactID:   artifactID,
		ScheduleName: scheduleName,
		LastRunAt:    bucket,
	})
	return true
}

func (s *Scheduler) pruneStaleKeys(active map[string]struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.lastRun {
		if _, ok := active[k]; !ok {
			delete(s.lastRun, k)
		}
	}
}
