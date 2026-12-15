package runtime

import (
	"context"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

// StartSpec describes everything a RuntimeDriver needs to build, start, and
// healthcheck a dynamic Release.
type StartSpec struct {
	ArtifactID string
	Slug       string
	ReleaseID  string
	SourceDir  string
	DataDir    string
	Manifest   contract.Manifest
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
