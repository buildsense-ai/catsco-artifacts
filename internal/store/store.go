package store

import (
	"context"
	"errors"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

// Sentinel errors returned across Store implementations.
var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
)

// ListFilter filters Artifact queries.
type ListFilter struct {
	OwnerID    string
	Visibility contract.Visibility
}

// Store is the control-plane persistence seam for Artifacts and Releases.
type Store interface {
	CreateArtifact(ctx context.Context, art contract.Artifact) (contract.Artifact, error)
	GetArtifactByID(ctx context.Context, id string) (contract.Artifact, error)
	GetArtifactBySlug(ctx context.Context, slug string) (contract.Artifact, error)
	UpdateArtifact(ctx context.Context, art contract.Artifact) (contract.Artifact, error)
	DeleteArtifact(ctx context.Context, id string) error
	ListArtifacts(ctx context.Context, filter ListFilter) ([]contract.Artifact, error)

	CreateRelease(ctx context.Context, rel contract.Release) (contract.Release, error)
	UpdateRelease(ctx context.Context, rel contract.Release) error
	GetRelease(ctx context.Context, artifactID, releaseID string) (contract.Release, error)
	ListReleases(ctx context.Context, artifactID string) ([]contract.Release, error)
	PromoteRelease(ctx context.Context, artifactID, releaseID string, mode contract.HostingMode) (contract.Artifact, contract.Release, error)

	Close() error
}
