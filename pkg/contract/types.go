package contract

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Trusted identity header names injected by the Artifact edge gateway after
// stripping all client-supplied headers sharing HeaderPrefix.
const (
	HeaderPrefix       = "X-Catsco-"
	HeaderUserID       = "X-Catsco-User-Id"
	HeaderUserName     = "X-Catsco-User-Name"
	HeaderArtifactID   = "X-Catsco-Artifact-Id"
	HeaderArtifactSlug = "X-Catsco-Artifact-Slug"
	HeaderScheduleName = "X-Catsco-Schedule-Name"
)

// Visibility defines who may open or discover an Artifact.
type Visibility string

const (
	VisibilityPrivate Visibility = "private"
	VisibilityFriends Visibility = "friends"
	VisibilityPublic  Visibility = "public"
)

// Validate checks whether Visibility is one of the canonical values.
func (v Visibility) Validate() error {
	switch v {
	case VisibilityPrivate, VisibilityFriends, VisibilityPublic:
		return nil
	default:
		return fmt.Errorf("invalid visibility %q: must be one of private, friends, public", v)
	}
}

// HostingMode describes whether a Release is served directly as static files
// or backed by a managed runtime container.
type HostingMode string

const (
	HostingModeStatic  HostingMode = "static"
	HostingModeDynamic HostingMode = "dynamic"
)

// ReleaseStatus tracks the lifecycle state of an immutable Release.
type ReleaseStatus string

const (
	ReleaseStatusPending    ReleaseStatus = "pending"
	ReleaseStatusBuilding   ReleaseStatus = "building"
	ReleaseStatusLive       ReleaseStatus = "live"
	ReleaseStatusFailed     ReleaseStatus = "failed"
	ReleaseStatusSuperseded ReleaseStatus = "superseded"
)

var slugPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

var reservedSlugs = map[string]struct{}{
	"api":   {},
	"www":   {},
	"admin": {},
	"auth":  {},
	"git":   {},
}

// ValidateSlug checks that slug is a valid single DNS label suitable for
// <slug>.artifact.<domain> subdomain routing.
func ValidateSlug(slug string) error {
	if !slugPattern.MatchString(slug) {
		return fmt.Errorf("invalid slug %q: must be 1-63 lowercase alphanumeric characters or hyphens, starting and ending with an alphanumeric character", slug)
	}
	if _, reserved := reservedSlugs[slug]; reserved {
		return fmt.Errorf("slug %q is reserved", slug)
	}
	return nil
}

// ActionSpec declares an Action exposed by an Artifact in artifact.json.
type ActionSpec struct {
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Method       string          `json:"method,omitempty"`
	Path         string          `json:"path"`
	Auth         ActionAuth      `json:"auth,omitempty"`
	Access       ActionAccess    `json:"access,omitempty"`
	ReadOnly     *bool           `json:"read_only,omitempty"`
	InputSchema  json.RawMessage `json:"input_schema,omitempty"`
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
}

// ScheduleSpec declares a periodic HTTP wakeup in artifact.json.
type ScheduleSpec struct {
	Name   string `json:"name"`
	Cron   string `json:"cron"`
	Method string `json:"method,omitempty"`
	Path   string `json:"path"`
}

// SessionInjectionHint declares an Artifact's optional intent to inject
// messages into a Visitor's chat session so host platforms can surface opt-in
// Session Grant controls without coupling catsco-artifacts to chat UI.
type SessionInjectionHint struct {
	Enabled     bool      `json:"enabled"`
	DefaultMode GrantMode `json:"default_mode,omitempty"`
	Reason      string    `json:"reason,omitempty"`
}

// NormalizeAndValidate trims fields, defaults an omitted DefaultMode to
// pinned_session, and rejects invalid DefaultMode values.
func (h *SessionInjectionHint) NormalizeAndValidate() error {
	if h == nil {
		return nil
	}
	h.Reason = strings.TrimSpace(h.Reason)
	mode, err := NormalizeGrantMode(h.DefaultMode)
	if err != nil {
		return fmt.Errorf("invalid session_injection.default_mode: %w", err)
	}
	h.DefaultMode = mode
	return nil
}

// UIBridgeConfig declares an Artifact's optional opt-out from edge-gateway
// UI Bridge script injection.
type UIBridgeConfig struct {
	Enabled *bool `json:"enabled,omitempty"`
}

// IsEnabled reports whether edge-gateway UI Bridge script injection is allowed
// for this Artifact. Defaults to true when omitted.
func (c *UIBridgeConfig) IsEnabled() bool {
	if c == nil || c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

// Manifest represents the parsed artifact.json contract shared by the server and CLI.
type Manifest struct {
	Name             string                `json:"name,omitempty"`
	Title            string                `json:"title,omitempty"`
	Description      string                `json:"description,omitempty"`
	Runtime          string                `json:"runtime,omitempty"`
	Build            string                `json:"build,omitempty"`
	Start            string                `json:"start,omitempty"`
	Port             int                   `json:"port,omitempty"`
	Healthcheck      string                `json:"healthcheck,omitempty"`
	GuidePath        string                `json:"guide_path,omitempty"`
	Actions          []ActionSpec          `json:"actions,omitempty"`
	Schedules        []ScheduleSpec        `json:"schedules,omitempty"`
	SessionInjection *SessionInjectionHint `json:"session_injection,omitempty"`
	UIBridge         *UIBridgeConfig       `json:"ui_bridge,omitempty"`
}

// Mode infers HostingMode from the manifest: presence of start implies dynamic,
// absence implies static (which requires index.html at the archive root).
func (m Manifest) Mode() HostingMode {
	if strings.TrimSpace(m.Start) != "" {
		return HostingModeDynamic
	}
	return HostingModeStatic
}

// ParseManifest decodes artifact.json bytes into a Manifest and validates
// optional passive declarations such as session_injection.
func ParseManifest(data []byte) (Manifest, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return Manifest{}, nil
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("invalid artifact.json: %w", err)
	}
	if err := m.SessionInjection.NormalizeAndValidate(); err != nil {
		return Manifest{}, fmt.Errorf("invalid artifact.json: %w", err)
	}
	return m, nil
}

// Artifact is a hosted application entity managed by the platform.
type Artifact struct {
	ID            string      `json:"id"`
	Slug          string      `json:"slug"`
	Title         string      `json:"title"`
	Description   string      `json:"description,omitempty"`
	OwnerID       string      `json:"owner_id"`
	Visibility    Visibility  `json:"visibility"`
	Mode          HostingMode `json:"mode,omitempty"`
	LiveReleaseID string      `json:"live_release_id,omitempty"`
	AlwaysOn      bool        `json:"always_on"`
	ForkedFromID  string      `json:"forked_from_id,omitempty"`
	URL           string      `json:"url,omitempty"`
	GitURL        string      `json:"git_url,omitempty"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at"`
}

// Release is an immutable, verified snapshot of an Artifact.
type Release struct {
	ID           string        `json:"id"`
	ArtifactID   string        `json:"artifact_id"`
	Version      int           `json:"version"`
	CommitSHA    string        `json:"commit_sha,omitempty"`
	Mode         HostingMode   `json:"mode"`
	Status       ReleaseStatus `json:"status"`
	ManifestJSON string        `json:"manifest_json,omitempty"`
	StoragePath  string        `json:"-"`
	BuildLog     string        `json:"build_log,omitempty"`
	ErrorMessage string        `json:"error_message,omitempty"`
	CreatedAt    time.Time     `json:"created_at"`
}

// CreateArtifactRequest is the payload for POST /v1/apps.
type CreateArtifactRequest struct {
	Slug        string     `json:"slug"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Visibility  Visibility `json:"visibility,omitempty"`
	Template    string     `json:"template,omitempty"`
}

// UpdateArtifactRequest is the payload for PATCH /v1/apps/{id}.
type UpdateArtifactRequest struct {
	Title       *string     `json:"title,omitempty"`
	Description *string     `json:"description,omitempty"`
	Visibility  *Visibility `json:"visibility,omitempty"`
	AlwaysOn    *bool       `json:"always_on,omitempty"`
}

// ForkArtifactRequest is the optional payload for POST /v1/apps/{id}/fork.
type ForkArtifactRequest struct {
	Slug        string     `json:"slug,omitempty"`
	Title       string     `json:"title,omitempty"`
	Description string     `json:"description,omitempty"`
	Visibility  Visibility `json:"visibility,omitempty"`
}

// ListArtifactsResponse is the payload for GET /v1/apps.
type ListArtifactsResponse struct {
	Artifacts []Artifact `json:"artifacts"`
}

// AccessCheckResponse is the payload for GET /v1/apps/{id}/access.
type AccessCheckResponse struct {
	Allowed          bool                  `json:"allowed"`
	AppID            string                `json:"app_id,omitempty"`
	Slug             string                `json:"slug,omitempty"`
	Title            string                `json:"title,omitempty"`
	URL              string                `json:"url,omitempty"`
	Visibility       Visibility            `json:"visibility,omitempty"`
	Mode             HostingMode           `json:"mode,omitempty"`
	IsOwner          bool                  `json:"is_owner,omitempty"`
	Authenticated    bool                  `json:"authenticated"`
	VisitorUserID    string                `json:"visitor_user_id,omitempty"`
	Reason           string                `json:"reason,omitempty"`
	SessionInjection *SessionInjectionHint `json:"session_injection,omitempty"`
}

// DeployResponse is the payload for POST /v1/apps/{id}/deploy.
type DeployResponse struct {
	Artifact Artifact `json:"artifact"`
	Release  Release  `json:"release"`
}

// RollbackRequest is the optional payload for POST /v1/apps/{id}/rollback.
// When ReleaseID is omitted, the platform rolls back to the most recent
// previous healthy Release.
type RollbackRequest struct {
	ReleaseID string `json:"release_id,omitempty"`
}

// RollbackResponse is the payload for POST /v1/apps/{id}/rollback.
type RollbackResponse struct {
	Artifact Artifact `json:"artifact"`
	Release  Release  `json:"release"`
}

// ListReleasesResponse is the payload for GET /v1/apps/{id}/releases.
type ListReleasesResponse struct {
	Releases []Release `json:"releases"`
}

// LogsResponse is the payload for GET /v1/apps/{id}/logs.
type LogsResponse struct {
	ArtifactID    string        `json:"artifact_id"`
	ReleaseID     string        `json:"release_id,omitempty"`
	Version       int           `json:"version,omitempty"`
	LiveReleaseID string        `json:"live_release_id,omitempty"`
	LiveVersion   int           `json:"live_version,omitempty"`
	CommitSHA     string        `json:"commit_sha,omitempty"`
	Mode          HostingMode   `json:"mode,omitempty"`
	Status        ReleaseStatus `json:"status,omitempty"`
	ReleaseStatus ReleaseStatus `json:"release_status,omitempty"`
	RuntimeStatus string        `json:"runtime_status,omitempty"`
	BuildLog      string        `json:"build_log,omitempty"`
	RuntimeLog    string        `json:"runtime_log,omitempty"`
	ErrorMessage  string        `json:"error_message,omitempty"`
}

// ReleaseLogsResponse is the payload for GET /v1/apps/{id}/deployments/latest/logs
// and GET /v1/apps/{id}/releases/{releaseID}/logs.
type ReleaseLogsResponse struct {
	ArtifactID   string        `json:"artifact_id"`
	ReleaseID    string        `json:"release_id"`
	Version      int           `json:"version"`
	CommitSHA    string        `json:"commit_sha,omitempty"`
	Mode         HostingMode   `json:"mode"`
	Status       ReleaseStatus `json:"status"`
	BuildLog     string        `json:"build_log"`
	ErrorMessage string        `json:"error_message,omitempty"`
	CreatedAt    time.Time     `json:"created_at"`
}

// ErrorResponse is the canonical error payload returned by the HTTP API.
type ErrorResponse struct {
	Error             string `json:"error"`
	Code              string `json:"code,omitempty"`
	ReleaseID         string `json:"release_id,omitempty"`
	BuildLog          string `json:"build_log,omitempty"`
	GrantURL          string `json:"grant_url,omitempty"`
	RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
}

// UIConfigResponse is the public, non-sensitive Control Plane UI configuration
// served by GET /v1/ui/config.
type UIConfigResponse struct {
	SignInOrigin string `json:"sign_in_origin,omitempty"`
}
