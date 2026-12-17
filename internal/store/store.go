package store

import (
	"context"
	"errors"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

// Sentinel errors returned across Store implementations.
var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
	ErrExpired  = errors.New("expired")
)

// Options configures optional Store behavior such as AES-256-GCM encryption
// key material for Session Grant tokens stored at rest.
type Options struct {
	EncryptionKey string
}

// ListFilter filters Artifact queries.
type ListFilter struct {
	OwnerID    string
	Visibility contract.Visibility
}

// GrantFilter filters Session Grant queries.
type GrantFilter struct {
	ArtifactID string
	UserID     string
}

// SessionGrantRecord pairs public SessionGrant metadata with the decrypted
// opaque GrantToken for internal control-plane use only.
type SessionGrantRecord struct {
	Grant      contract.SessionGrant
	GrantToken string
}

// GrantInjection records an authorized Session Grant invocation for
// idempotency deduplication and sliding-window budget enforcement.
type GrantInjection struct {
	GrantID        string
	ArtifactID     string
	UserID         string
	Operation      string
	IdempotencyKey string
	ResponseJSON   string
	CreatedAt      time.Time
}

// ScheduleRun persists the last execution state of an Artifact's declared cron schedule.
type ScheduleRun struct {
	ArtifactID   string
	ScheduleName string
	LastRunAt    time.Time
	LastStatus   int
	LastError    string
}

// APITokenRecord pairs public APIToken metadata with its SHA-256 hash stored at rest.
type APITokenRecord struct {
	Token     contract.APIToken
	TokenHash string
}

// DeviceCodeRecord tracks a pending, approved, consumed, or expired CLI Device Flow session.
type DeviceCodeRecord struct {
	DeviceCode  string
	UserCode    string
	Label       string
	Status      contract.DeviceCodeStatus
	UserID      string
	DisplayName string
	TokenID     string
	TokenPrefix string
	ExpiresAt   time.Time
	CreatedAt   time.Time
	ApprovedAt  *time.Time
	ConsumedAt  *time.Time
}

// DeviceApproval holds the minted PAT and signed-in identity applied when a
// browser user approves a Device Flow user_code.
type DeviceApproval struct {
	UserID      string
	DisplayName string
	Label       string
	TokenID     string
	TokenPrefix string
	TokenHash   string
	RawToken    string
	ApprovedAt  time.Time
}

// Store is the control-plane persistence seam for Artifacts, Releases, and Session Grants.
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

	UpsertSessionGrant(ctx context.Context, rec SessionGrantRecord) (SessionGrantRecord, bool, error)
	GetSessionGrantByID(ctx context.Context, grantID string) (SessionGrantRecord, error)
	GetSessionGrantByArtifactAndUser(ctx context.Context, artifactID, userID string) (SessionGrantRecord, error)
	ListSessionGrants(ctx context.Context, filter GrantFilter) ([]SessionGrantRecord, error)
	UpdateSessionGrant(ctx context.Context, rec SessionGrantRecord) (SessionGrantRecord, error)
	DeleteSessionGrant(ctx context.Context, grantID string) error

	GetGrantInjectionByIdempotencyKey(ctx context.Context, grantID, operation, idempotencyKey string) (GrantInjection, error)
	RecordGrantInjection(ctx context.Context, inj GrantInjection) error
	CountGrantInjectionsSince(ctx context.Context, grantID string, since time.Time) (count int, oldest time.Time, err error)

	RecordScheduleRun(ctx context.Context, run ScheduleRun) error
	GetScheduleRun(ctx context.Context, artifactID, scheduleName string) (ScheduleRun, error)

	CreateAPIToken(ctx context.Context, rec APITokenRecord) (APITokenRecord, error)
	GetAPITokenByID(ctx context.Context, id string) (APITokenRecord, error)
	GetAPITokenByHash(ctx context.Context, tokenHash string) (APITokenRecord, error)
	ListAPITokens(ctx context.Context, userID string, includeRevoked bool) ([]contract.APIToken, error)
	TouchAPITokenLastUsed(ctx context.Context, id string, usedAt time.Time) error
	RevokeAPIToken(ctx context.Context, id string, revokedAt time.Time) error

	CreateDeviceCode(ctx context.Context, rec DeviceCodeRecord) (DeviceCodeRecord, error)
	GetDeviceCode(ctx context.Context, deviceCode string) (DeviceCodeRecord, error)
	ApproveDeviceCode(ctx context.Context, userCode string, approval DeviceApproval) (DeviceCodeRecord, error)
	ConsumeDeviceCode(ctx context.Context, deviceCode string, now time.Time) (DeviceCodeRecord, string, error)

	Close() error
}
