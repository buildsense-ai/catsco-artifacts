package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	defaultHealthcheckTimeout  = 30 * time.Second
	defaultHealthcheckInterval = 150 * time.Millisecond
	defaultMonitorInterval     = 1 * time.Second
	defaultIdleTimeout         = 15 * time.Minute
	defaultRestartBackoffBase  = 1 * time.Second
	defaultMaxRestartAttempts  = 3
	defaultStabilityWindow     = 60 * time.Second
	defaultColdWakeTimeout     = 30 * time.Second
	maxRetainedLogBytes        = 256 << 10 // 256 KiB per managed Release
)

// SupervisorConfig tunes healthcheck gating, crash restart backoff, and idle
// auto-sleep behavior.
type SupervisorConfig struct {
	HealthcheckTimeout  time.Duration
	HealthcheckInterval time.Duration
	MonitorInterval     time.Duration
	IdleTimeout         time.Duration
	RestartBackoffBase  time.Duration
	MaxRestartAttempts  int
	StabilityWindow     time.Duration
	ColdWakeTimeout     time.Duration
	HTTPClient          *http.Client
}

type instanceKey struct {
	artifactID string
	releaseID  string
}

type managedInstance struct {
	spec            StartSpec
	build           BuildResult
	handle          Handle
	state           InstanceState
	alwaysOn        bool
	restartAttempts int
	lastError       string
	lastActivity    time.Time
	lastHealthyAt   time.Time
	retainedLogs    string

	// wakeDone is non-nil and open while a cold-wake or crash-restart is in
	// progress so concurrent ResolveEndpoint calls share one operation.
	wakeDone chan struct{}
	wakeErr  error

	// stopCh is closed when this Release is explicitly stopped or removed.
	stopCh chan struct{}
}

// Supervisor implements Driver, LogReader, and LifecycleController on top of
// any pluggable Backend (Docker in V1, Incus in V2, fake in tests).
type Supervisor struct {
	backend Backend
	cfg     SupervisorConfig
	client  *http.Client

	mu        sync.Mutex
	instances map[instanceKey]*managedInstance
	closed    bool

	stopMonitor chan struct{}
	monitorDone chan struct{}
	closeOnce   sync.Once
}

var (
	_ Driver              = (*Supervisor)(nil)
	_ LogReader           = (*Supervisor)(nil)
	_ LifecycleController = (*Supervisor)(nil)
	_ SleepingRegistrar   = (*Supervisor)(nil)
)

// NewSupervisor constructs a Supervisor wrapping backend and starts its
// background lifecycle monitor (crash watcher + idle auto-sleeper).
func NewSupervisor(backend Backend, cfg SupervisorConfig) *Supervisor {
	if cfg.HealthcheckTimeout <= 0 {
		cfg.HealthcheckTimeout = defaultHealthcheckTimeout
	}
	if cfg.HealthcheckInterval <= 0 {
		cfg.HealthcheckInterval = defaultHealthcheckInterval
	}
	if cfg.MonitorInterval <= 0 {
		cfg.MonitorInterval = defaultMonitorInterval
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = defaultIdleTimeout
	}
	if cfg.RestartBackoffBase <= 0 {
		cfg.RestartBackoffBase = defaultRestartBackoffBase
	}
	if cfg.MaxRestartAttempts <= 0 {
		cfg.MaxRestartAttempts = defaultMaxRestartAttempts
	}
	if cfg.StabilityWindow <= 0 {
		cfg.StabilityWindow = defaultStabilityWindow
	}
	if cfg.ColdWakeTimeout <= 0 {
		cfg.ColdWakeTimeout = defaultColdWakeTimeout
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 3 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	s := &Supervisor{
		backend:     backend,
		cfg:         cfg,
		client:      client,
		instances:   make(map[instanceKey]*managedInstance),
		stopMonitor: make(chan struct{}),
		monitorDone: make(chan struct{}),
	}
	go s.monitorLoop()
	return s
}

// Start builds, launches, and healthcheck-gates a dynamic Release.
// If the build fails, the container exits during boot, or the healthcheck
// never succeeds, the failed container is cleaned up and combined build+boot
// logs are returned without disturbing any existing live Release.
func (s *Supervisor) Start(ctx context.Context, spec StartSpec) (Instance, error) {
	buildRes, err := s.backend.Build(ctx, spec)
	combinedLog := strings.TrimSpace(buildRes.BuildLog)
	if err != nil {
		return Instance{
			ReleaseID: spec.ReleaseID,
			BuildLog:  combinedLog,
		}, fmt.Errorf("build dynamic release %s: %w", spec.ReleaseID, err)
	}

	handle, bootLog, err := s.launchAndVerify(ctx, spec, buildRes)
	combinedLog = joinLogs(combinedLog, bootLog)
	if err != nil {
		return Instance{
			ReleaseID: spec.ReleaseID,
			BuildLog:  combinedLog,
		}, err
	}

	now := time.Now().UTC()
	key := instanceKey{artifactID: spec.ArtifactID, releaseID: spec.ReleaseID}

	var replaced *managedInstance
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = s.backend.Stop(context.Background(), handle)
		_ = s.backend.Remove(context.Background(), handle)
		return Instance{}, errors.New("runtime supervisor is closed")
	}
	if existing, ok := s.instances[key]; ok {
		replaced = existing
		closeOnceChan(existing.stopCh)
	}
	s.instances[key] = &managedInstance{
		spec:          spec,
		build:         buildRes,
		handle:        handle,
		state:         StateRunning,
		alwaysOn:      spec.AlwaysOn,
		lastActivity:  now,
		lastHealthyAt: now,
		stopCh:        make(chan struct{}),
	}
	s.mu.Unlock()

	if replaced != nil && replaced.handle.ID != "" {
		_ = s.backend.Stop(context.Background(), replaced.handle)
		_ = s.backend.Remove(context.Background(), replaced.handle)
	}

	return Instance{
		ReleaseID: spec.ReleaseID,
		Endpoint:  handle.Endpoint,
		BuildLog:  combinedLog,
	}, nil
}

// Stop tears down a specific Release (or all Releases for artifactID when
// releaseID is empty).
func (s *Supervisor) Stop(ctx context.Context, artifactID, releaseID string) error {
	var toStop []*managedInstance
	s.mu.Lock()
	for k, inst := range s.instances {
		if k.artifactID != artifactID {
			continue
		}
		if releaseID != "" && k.releaseID != releaseID {
			continue
		}
		inst.state = StateStopped
		closeOnceChan(inst.stopCh)
		if inst.wakeDone != nil {
			inst.wakeErr = ErrNotFound
			closeOnceChan(inst.wakeDone)
			inst.wakeDone = nil
		}
		toStop = append(toStop, inst)
		delete(s.instances, k)
	}
	s.mu.Unlock()

	var firstErr error
	for _, inst := range toStop {
		if inst.handle.ID == "" {
			continue
		}
		if err := s.backend.Stop(ctx, inst.handle); err != nil && firstErr == nil {
			firstErr = err
		}
		if err := s.backend.Remove(ctx, inst.handle); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// RegisterSleeping registers an existing dynamic Release in StateSleeping if
// it is not already tracked, allowing ResolveEndpoint to transparently
// cold-wake it after a process restart.
func (s *Supervisor) RegisterSleeping(spec StartSpec) {
	if strings.TrimSpace(spec.ArtifactID) == "" || strings.TrimSpace(spec.ReleaseID) == "" {
		return
	}
	key := instanceKey{artifactID: spec.ArtifactID, releaseID: spec.ReleaseID}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if _, exists := s.instances[key]; exists {
		return
	}
	s.instances[key] = &managedInstance{
		spec:     spec,
		state:    StateSleeping,
		alwaysOn: spec.AlwaysOn,
		stopCh:   make(chan struct{}),
	}
}

// ResolveEndpoint returns the live HTTP endpoint for (artifactID, releaseID).
// It records activity for idle-sleep tracking and transparently holds requests
// during cold-wake (singleflight) or in-progress crash recovery.
func (s *Supervisor) ResolveEndpoint(ctx context.Context, artifactID, releaseID string) (string, error) {
	key := instanceKey{artifactID: artifactID, releaseID: releaseID}

	for {
		s.mu.Lock()
		inst, ok := s.instances[key]
		if !ok || inst.state == StateStopped {
			s.mu.Unlock()
			return "", fmt.Errorf("%w: artifact=%s release=%s", ErrNotFound, artifactID, releaseID)
		}

		switch inst.state {
		case StateRunning:
			inst.lastActivity = time.Now().UTC()
			ep := inst.handle.Endpoint
			s.mu.Unlock()
			return ep, nil

		case StateUnhealthy:
			lastErr := inst.lastError
			s.mu.Unlock()
			if lastErr != "" {
				return "", fmt.Errorf("%w: %s", ErrUnhealthy, lastErr)
			}
			return "", ErrUnhealthy

		case StateSleeping:
			// Transition Sleeping -> Waking and start a single wake goroutine.
			inst.state = StateWaking
			inst.wakeErr = nil
			waitCh := make(chan struct{})
			inst.wakeDone = waitCh
			spec := inst.spec
			build := inst.build
			stopCh := inst.stopCh
			s.mu.Unlock()

			go s.performColdWake(inst, spec, build, waitCh, stopCh)

			if err := waitWithContext(ctx, waitCh); err != nil {
				return "", err
			}
			s.mu.Lock()
			if inst.wakeErr != nil && inst.state != StateRunning {
				err := inst.wakeErr
				s.mu.Unlock()
				return "", err
			}
			s.mu.Unlock()

		case StateWaking, StateRestarting:
			waitCh := inst.wakeDone
			s.mu.Unlock()
			if waitCh == nil {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			if err := waitWithContext(ctx, waitCh); err != nil {
				return "", err
			}
			// Loop around to check whether wake/restart succeeded or failed.
			s.mu.Lock()
			if inst.wakeErr != nil && inst.state != StateRunning {
				err := inst.wakeErr
				s.mu.Unlock()
				return "", err
			}
			s.mu.Unlock()

		default:
			s.mu.Unlock()
			return "", fmt.Errorf("release %s in unexpected state %s", releaseID, inst.state)
		}
	}
}

// Logs returns retained crash/sleep logs combined with current live container
// stdout/stderr for (artifactID, releaseID).
func (s *Supervisor) Logs(ctx context.Context, artifactID, releaseID string) (string, error) {
	key := instanceKey{artifactID: artifactID, releaseID: releaseID}
	s.mu.Lock()
	inst, ok := s.instances[key]
	if !ok {
		s.mu.Unlock()
		return "", ErrNotFound
	}
	retained := inst.retainedLogs
	handle := inst.handle
	state := inst.state
	s.mu.Unlock()

	var live string
	if handle.ID != "" && (state == StateRunning || state == StateStarting || state == StateWaking) {
		if l, err := s.backend.Logs(ctx, handle); err == nil {
			live = l
		}
	}
	return joinLogs(retained, live), nil
}

// SetAlwaysOn toggles the always-on idle-sleep opt-out for all tracked Releases
// of artifactID. If enabling always-on while sleeping, triggers an async wake.
func (s *Supervisor) SetAlwaysOn(artifactID string, alwaysOn bool) {
	type wakeTarget struct {
		inst   *managedInstance
		spec   StartSpec
		build  BuildResult
		waitCh chan struct{}
		stopCh chan struct{}
	}
	var wakes []wakeTarget

	s.mu.Lock()
	for k, inst := range s.instances {
		if k.artifactID != artifactID {
			continue
		}
		inst.alwaysOn = alwaysOn
		inst.spec.AlwaysOn = alwaysOn
		if !alwaysOn {
			inst.lastActivity = time.Now().UTC()
		} else if inst.state == StateSleeping {
			inst.state = StateWaking
			inst.wakeErr = nil
			waitCh := make(chan struct{})
			inst.wakeDone = waitCh
			wakes = append(wakes, wakeTarget{
				inst:   inst,
				spec:   inst.spec,
				build:  inst.build,
				waitCh: waitCh,
				stopCh: inst.stopCh,
			})
		}
	}
	s.mu.Unlock()

	for _, wt := range wakes {
		go s.performColdWake(wt.inst, wt.spec, wt.build, wt.waitCh, wt.stopCh)
	}
}

// Status returns a snapshot of the runtime lifecycle state for (artifactID, releaseID).
func (s *Supervisor) Status(artifactID, releaseID string) (InstanceStatus, bool) {
	key := instanceKey{artifactID: artifactID, releaseID: releaseID}
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.instances[key]
	if !ok {
		return InstanceStatus{}, false
	}
	return InstanceStatus{
		ArtifactID:      artifactID,
		ReleaseID:       releaseID,
		State:           inst.state,
		AlwaysOn:        inst.alwaysOn,
		RestartAttempts: inst.restartAttempts,
		LastError:       inst.lastError,
		LastActivity:    inst.lastActivity,
	}, true
}

// Close stops the background monitor, stops all running containers, and closes
// the underlying Backend.
func (s *Supervisor) Close() error {
	var firstErr error
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		all := make([]*managedInstance, 0, len(s.instances))
		for k, inst := range s.instances {
			inst.state = StateStopped
			closeOnceChan(inst.stopCh)
			if inst.wakeDone != nil {
				inst.wakeErr = errors.New("supervisor closed")
				closeOnceChan(inst.wakeDone)
				inst.wakeDone = nil
			}
			all = append(all, inst)
			delete(s.instances, k)
		}
		s.mu.Unlock()

		close(s.stopMonitor)
		<-s.monitorDone

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, inst := range all {
			if inst.handle.ID != "" {
				_ = s.backend.Stop(ctx, inst.handle)
				_ = s.backend.Remove(ctx, inst.handle)
			}
		}
		if err := s.backend.Close(); err != nil {
			firstErr = err
		}
	})
	return firstErr
}

func (s *Supervisor) monitorLoop() {
	defer close(s.monitorDone)
	ticker := time.NewTicker(s.cfg.MonitorInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopMonitor:
			return
		case <-ticker.C:
			s.monitorTick()
		}
	}
}

func (s *Supervisor) monitorTick() {
	type inspectItem struct {
		key    instanceKey
		inst   *managedInstance
		handle Handle
	}
	type sleepItem struct {
		inst   *managedInstance
		handle Handle
	}

	now := time.Now().UTC()
	var toInspect []inspectItem
	var toSleep []sleepItem

	s.mu.Lock()
	for k, inst := range s.instances {
		if inst.state != StateRunning {
			continue
		}
		// Reset restart attempt counter once the container has been continuously
		// healthy for the configured stability window.
		if inst.restartAttempts > 0 && now.Sub(inst.lastHealthyAt) >= s.cfg.StabilityWindow {
			inst.restartAttempts = 0
		}
		if !inst.alwaysOn && s.cfg.IdleTimeout > 0 && now.Sub(inst.lastActivity) >= s.cfg.IdleTimeout {
			inst.state = StateSleeping
			h := inst.handle
			inst.handle = Handle{}
			toSleep = append(toSleep, sleepItem{inst: inst, handle: h})
			continue
		}
		toInspect = append(toInspect, inspectItem{key: k, inst: inst, handle: inst.handle})
	}
	s.mu.Unlock()

	for _, item := range toSleep {
		s.sleepInstance(item.inst, item.handle)
	}

	inspectCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, item := range toInspect {
		st, err := s.backend.Inspect(inspectCtx, item.handle)
		if err != nil {
			continue
		}
		if st.Running {
			continue
		}

		// Container exited unexpectedly; trigger crash backoff recovery if still
		// marked StateRunning with the same handle.
		s.mu.Lock()
		if item.inst.state != StateRunning || item.inst.handle.ID != item.handle.ID {
			s.mu.Unlock()
			continue
		}
		item.inst.state = StateRestarting
		item.inst.handle = Handle{}
		item.inst.wakeErr = nil
		waitCh := make(chan struct{})
		item.inst.wakeDone = waitCh
		spec := item.inst.spec
		build := item.inst.build
		stopCh := item.inst.stopCh
		s.mu.Unlock()

		go s.recoverCrashedInstance(item.inst, item.handle, st, spec, build, waitCh, stopCh)
	}
}

func (s *Supervisor) sleepInstance(inst *managedInstance, handle Handle) {
	if handle.ID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if logs, err := s.backend.Logs(ctx, handle); err == nil && strings.TrimSpace(logs) != "" {
		s.mu.Lock()
		inst.retainedLogs = trimRetainedLogs(joinLogs(inst.retainedLogs, logs))
		s.mu.Unlock()
	}
	_ = s.backend.Stop(ctx, handle)
	_ = s.backend.Remove(ctx, handle)
}

func (s *Supervisor) performColdWake(inst *managedInstance, spec StartSpec, build BuildResult, waitCh, stopCh chan struct{}) {
	defer closeOnceChan(waitCh)

	wakeCtx, cancel := context.WithTimeout(context.Background(), s.cfg.ColdWakeTimeout)
	defer cancel()

	// Cancel wake if the instance or supervisor is stopped mid-wake.
	doneCancel := make(chan struct{})
	defer close(doneCancel)
	go func() {
		select {
		case <-stopCh:
			cancel()
		case <-s.stopMonitor:
			cancel()
		case <-doneCancel:
		}
	}()

	var buildLog string
	if build.ImageID == "" {
		built, buildErr := s.backend.Build(wakeCtx, spec)
		buildLog = strings.TrimSpace(built.BuildLog)
		if buildErr != nil {
			s.mu.Lock()
			defer s.mu.Unlock()
			if buildLog != "" {
				inst.retainedLogs = trimRetainedLogs(joinLogs(inst.retainedLogs, buildLog))
			}
			if inst.state == StateStopped || s.closed {
				inst.wakeErr = ErrNotFound
				inst.wakeDone = nil
				return
			}
			inst.lastError = buildErr.Error()
			inst.wakeErr = fmt.Errorf("build dynamic release %s on cold-wake: %w", spec.ReleaseID, buildErr)
			inst.state = StateSleeping
			inst.wakeDone = nil
			return
		}
		build = built
	}

	handle, bootLog, err := s.launchAndVerify(wakeCtx, spec, build)
	combinedWakeLog := joinLogs(buildLog, bootLog)

	s.mu.Lock()
	defer s.mu.Unlock()

	if inst.state == StateStopped || s.closed {
		if handle.ID != "" {
			go func(h Handle) {
				_ = s.backend.Stop(context.Background(), h)
				_ = s.backend.Remove(context.Background(), h)
			}(handle)
		}
		inst.wakeErr = ErrNotFound
		inst.wakeDone = nil
		return
	}

	if combinedWakeLog != "" {
		inst.retainedLogs = trimRetainedLogs(joinLogs(inst.retainedLogs, combinedWakeLog))
	}
	if err != nil {
		inst.build = build
		inst.lastError = err.Error()
		inst.wakeErr = err
		inst.state = StateSleeping
		inst.wakeDone = nil
		return
	}

	now := time.Now().UTC()
	inst.build = build
	inst.handle = handle
	inst.state = StateRunning
	inst.lastActivity = now
	inst.lastHealthyAt = now
	inst.restartAttempts = 0
	inst.lastError = ""
	inst.wakeErr = nil
	inst.wakeDone = nil
}

func (s *Supervisor) recoverCrashedInstance(inst *managedInstance, deadHandle Handle, deadState ProcessState, spec StartSpec, build BuildResult, waitCh, stopCh chan struct{}) {
	defer closeOnceChan(waitCh)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if deadHandle.ID != "" {
		if crashLogs, err := s.backend.Logs(ctx, deadHandle); err == nil && strings.TrimSpace(crashLogs) != "" {
			s.mu.Lock()
			inst.retainedLogs = trimRetainedLogs(joinLogs(inst.retainedLogs, crashLogs))
			s.mu.Unlock()
		}
		_ = s.backend.Remove(ctx, deadHandle)
	}
	cancel()

	lastErrMsg := fmt.Sprintf("container exited unexpectedly (exit code %d)", deadState.ExitCode)
	if deadState.Error != "" {
		lastErrMsg = fmt.Sprintf("%s: %s", lastErrMsg, deadState.Error)
	}

	for {
		s.mu.Lock()
		if inst.state == StateStopped || s.closed {
			inst.wakeErr = ErrNotFound
			inst.wakeDone = nil
			s.mu.Unlock()
			return
		}
		if inst.restartAttempts >= s.cfg.MaxRestartAttempts {
			inst.state = StateUnhealthy
			inst.lastError = fmt.Sprintf("exceeded %d crash restart attempts: %s", s.cfg.MaxRestartAttempts, lastErrMsg)
			inst.wakeErr = fmt.Errorf("%w: %s", ErrUnhealthy, inst.lastError)
			inst.wakeDone = nil
			s.mu.Unlock()
			return
		}
		inst.restartAttempts++
		attempt := inst.restartAttempts
		s.mu.Unlock()

		// Exponential backoff: base * 2^(attempt-1).
		backoff := s.cfg.RestartBackoffBase << (attempt - 1)
		timer := time.NewTimer(backoff)
		select {
		case <-stopCh:
			timer.Stop()
			s.mu.Lock()
			inst.wakeErr = ErrNotFound
			inst.wakeDone = nil
			s.mu.Unlock()
			return
		case <-s.stopMonitor:
			timer.Stop()
			s.mu.Lock()
			inst.wakeErr = errors.New("supervisor closed")
			inst.wakeDone = nil
			s.mu.Unlock()
			return
		case <-timer.C:
		}

		launchCtx, launchCancel := context.WithTimeout(context.Background(), s.cfg.HealthcheckTimeout+15*time.Second)
		handle, bootLog, err := s.launchAndVerify(launchCtx, spec, build)
		launchCancel()

		s.mu.Lock()
		if inst.state == StateStopped || s.closed {
			inst.wakeErr = ErrNotFound
			inst.wakeDone = nil
			s.mu.Unlock()
			if handle.ID != "" {
				_ = s.backend.Stop(context.Background(), handle)
				_ = s.backend.Remove(context.Background(), handle)
			}
			return
		}
		if bootLog != "" {
			inst.retainedLogs = trimRetainedLogs(joinLogs(inst.retainedLogs, bootLog))
		}
		if err == nil {
			now := time.Now().UTC()
			inst.handle = handle
			inst.state = StateRunning
			inst.lastHealthyAt = now
			inst.lastError = ""
			inst.wakeErr = nil
			inst.wakeDone = nil
			s.mu.Unlock()
			return
		}
		lastErrMsg = err.Error()
		inst.lastError = lastErrMsg
		s.mu.Unlock()
	}
}

func (s *Supervisor) launchAndVerify(ctx context.Context, spec StartSpec, build BuildResult) (Handle, string, error) {
	handle, err := s.backend.Launch(ctx, spec, build)
	if err != nil {
		return Handle{}, "", fmt.Errorf("launch container: %w", err)
	}

	healthPath := normalizeHealthcheckPath(spec.Manifest.Healthcheck)
	healthURL := strings.TrimRight(handle.Endpoint, "/") + healthPath

	deadline := time.Now().Add(s.cfg.HealthcheckTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}

	var lastProbeErr error
	for {
		// Fail fast if container already crashed on boot.
		st, inspectErr := s.backend.Inspect(ctx, handle)
		if inspectErr == nil && !st.Running {
			bootLogs, _ := s.backend.Logs(context.Background(), handle)
			_ = s.backend.Stop(context.Background(), handle)
			_ = s.backend.Remove(context.Background(), handle)
			return Handle{}, bootLogs, fmt.Errorf("container crashed during boot (exit code %d)", st.ExitCode)
		}

		if handle.Endpoint != "" {
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			req, reqErr := http.NewRequestWithContext(probeCtx, http.MethodGet, healthURL, nil)
			if reqErr == nil {
				resp, doErr := s.client.Do(req)
				if doErr == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						cancel()
						return handle, "", nil
					}
					lastProbeErr = fmt.Errorf("healthcheck %s returned HTTP %d", healthPath, resp.StatusCode)
				} else {
					lastProbeErr = doErr
				}
			} else {
				lastProbeErr = reqErr
			}
			cancel()
		} else {
			lastProbeErr = errors.New("container exposed no endpoint")
		}

		if time.Now().After(deadline) {
			bootLogs, _ := s.backend.Logs(context.Background(), handle)
			_ = s.backend.Stop(context.Background(), handle)
			_ = s.backend.Remove(context.Background(), handle)
			if lastProbeErr != nil {
				return Handle{}, bootLogs, fmt.Errorf("healthcheck failed on %s: %w", healthPath, lastProbeErr)
			}
			return Handle{}, bootLogs, fmt.Errorf("healthcheck timed out on %s", healthPath)
		}

		select {
		case <-ctx.Done():
			bootLogs, _ := s.backend.Logs(context.Background(), handle)
			_ = s.backend.Stop(context.Background(), handle)
			_ = s.backend.Remove(context.Background(), handle)
			return Handle{}, bootLogs, fmt.Errorf("healthcheck cancelled on %s: %w", healthPath, ctx.Err())
		case <-time.After(s.cfg.HealthcheckInterval):
		}
	}
}

func normalizeHealthcheckPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "/healthz"
	}
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

func waitWithContext(ctx context.Context, ch <-chan struct{}) error {
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func closeOnceChan(ch chan struct{}) {
	if ch == nil {
		return
	}
	select {
	case <-ch:
	default:
		close(ch)
	}
}

func joinLogs(a, b string) string {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "\n" + b
	}
}

func trimRetainedLogs(s string) string {
	if len(s) <= maxRetainedLogBytes {
		return s
	}
	return s[len(s)-maxRetainedLogBytes:]
}
