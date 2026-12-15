package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

// Sentinel errors surfaced across the RuntimeDriver seam.
var (
	ErrNotFound  = errors.New("runtime instance not found")
	ErrUnhealthy = errors.New("runtime instance is unhealthy")
)

// InstanceState tracks the lifecycle state of a managed dynamic Release.
type InstanceState string

const (
	StateStarting   InstanceState = "starting"
	StateRunning    InstanceState = "running"
	StateSleeping   InstanceState = "sleeping"
	StateWaking     InstanceState = "waking"
	StateRestarting InstanceState = "restarting"
	StateUnhealthy  InstanceState = "unhealthy"
	StateStopped    InstanceState = "stopped"
)

// InstanceStatus summarizes runtime health and restart state for diagnostics.
type InstanceStatus struct {
	ArtifactID      string        `json:"artifact_id"`
	ReleaseID       string        `json:"release_id"`
	State           InstanceState `json:"state"`
	AlwaysOn        bool          `json:"always_on"`
	RestartAttempts int           `json:"restart_attempts"`
	LastError       string        `json:"last_error,omitempty"`
	LastActivity    time.Time     `json:"last_activity,omitempty"`
}

// StartSpec describes everything a RuntimeDriver needs to build, start, and
// healthcheck a dynamic Release.
type StartSpec struct {
	ArtifactID       string
	Slug             string
	ReleaseID        string
	SourceDir        string
	DataDir          string
	Manifest         contract.Manifest
	AlwaysOn         bool
	PlatformAPIURL   string
	PlatformAPIToken string
}

// Instance represents a started dynamic Release reachable at Endpoint.
type Instance struct {
	ReleaseID string
	Endpoint  string
	BuildLog  string
}

// Driver is the pluggable RuntimeDriver seam (ADR 0004) implemented by Docker
// in V1 and in-process fakes during HTTP seam tests.
type Driver interface {
	Start(ctx context.Context, spec StartSpec) (Instance, error)
	Stop(ctx context.Context, artifactID, releaseID string) error
	ResolveEndpoint(ctx context.Context, artifactID, releaseID string) (string, error)
}

// LogReader is an optional capability interface satisfied by RuntimeDrivers
// that expose live and retained container runtime logs.
type LogReader interface {
	Logs(ctx context.Context, artifactID, releaseID string) (string, error)
}

// LifecycleController is an optional capability interface satisfied by
// RuntimeDrivers supporting always-on opt-out, status inspection, and shutdown.
type LifecycleController interface {
	SetAlwaysOn(artifactID string, alwaysOn bool)
	Status(artifactID, releaseID string) (InstanceStatus, bool)
	Close() error
}

// SleepingRegistrar is an optional capability interface satisfied by
// RuntimeDrivers that can register an already-promoted dynamic Release in a
// sleeping state (such as after a server restart) so the next request or
// schedule triggers transparent cold-wake.
type SleepingRegistrar interface {
	RegisterSleeping(spec StartSpec)
}

// BuildResult is produced by a Backend when building a Release image.
type BuildResult struct {
	ImageID  string
	BuildLog string
}

// Handle identifies a running or exited container instance managed by a Backend.
type Handle struct {
	ID       string
	Endpoint string
}

// ProcessState reports the observed execution status of a container Handle.
type ProcessState struct {
	Running  bool
	ExitCode int
	Error    string
}

// Backend is the low-level container execution seam wrapped by Supervisor
// (implemented by DockerBackend in V1, and in-process fakes in unit tests).
type Backend interface {
	Build(ctx context.Context, spec StartSpec) (BuildResult, error)
	Launch(ctx context.Context, spec StartSpec, build BuildResult) (Handle, error)
	Stop(ctx context.Context, handle Handle) error
	Remove(ctx context.Context, handle Handle) error
	Logs(ctx context.Context, handle Handle) (string, error)
	Inspect(ctx context.Context, handle Handle) (ProcessState, error)
	Close() error
}
