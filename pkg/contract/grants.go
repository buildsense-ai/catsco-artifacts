package contract

import (
	"fmt"
	"strings"
	"time"
)

// GrantStatus tracks whether a Visitor's Session Grant is currently active or paused.
type GrantStatus string

const (
	GrantStatusActive GrantStatus = "active"
	GrantStatusPaused GrantStatus = "paused"
)

// Validate checks whether GrantStatus is a canonical status value.
func (s GrantStatus) Validate() error {
	switch s {
	case GrantStatusActive, GrantStatusPaused:
		return nil
	default:
		return fmt.Errorf("invalid session grant status %q: must be active or paused", s)
	}
}

// GrantMode is a passive host-platform hint indicating whether a Session Grant
// follows the Visitor's currently active session or stays pinned to one session.
// catsco-artifacts persists and returns GrantMode without inspecting it at injection runtime.
type GrantMode string

const (
	GrantModeFollowActive  GrantMode = "follow_active"
	GrantModePinnedSession GrantMode = "pinned_session"
)

// Validate checks whether GrantMode is a canonical mode value.
func (m GrantMode) Validate() error {
	switch m {
	case GrantModeFollowActive, GrantModePinnedSession:
		return nil
	default:
		return fmt.Errorf("invalid session grant mode %q: must be follow_active or pinned_session", m)
	}
}

// NormalizeGrantMode trims whitespace, defaults an empty mode to
// GrantModePinnedSession, and validates the resulting GrantMode.
func NormalizeGrantMode(raw GrantMode) (GrantMode, error) {
	mode := GrantMode(strings.TrimSpace(string(raw)))
	if mode == "" {
		return GrantModePinnedSession, nil
	}
	if err := mode.Validate(); err != nil {
		return "", err
	}
	return mode, nil
}

// Default safety guardrail limits for a newly created Session Grant (ADR 0005).
const (
	DefaultGrantBurstLimit  = 5
	DefaultGrantHourlyLimit = 60
	DefaultGrantDailyLimit  = 300
)

// SessionGrant is the public metadata view of a Visitor's Session Grant for an
// Artifact. Raw grant tokens are encrypted at rest and never serialized here.
type SessionGrant struct {
	ID                 string      `json:"id"`
	ArtifactID         string      `json:"artifact_id"`
	UserID             string      `json:"user_id"`
	Status             GrantStatus `json:"status"`
	Mode               GrantMode   `json:"mode"`
	TargetSessionID    string      `json:"target_session_id,omitempty"`
	HarnessLabel       string      `json:"harness_label,omitempty"`
	AllowCreateSession bool        `json:"allow_create_session"`
	BurstLimit         int         `json:"burst_limit"`
	HourlyLimit        int         `json:"hourly_limit"`
	DailyLimit         int         `json:"daily_limit"`
	CreatedAt          time.Time   `json:"created_at"`
	UpdatedAt          time.Time   `json:"updated_at"`
}

// CreateSessionGrantRequest is the payload for POST /v1/apps/{id}/grants.
type CreateSessionGrantRequest struct {
	GrantToken         string      `json:"grant_token"`
	UserID             string      `json:"user_id,omitempty"`
	TargetSessionID    string      `json:"target_session_id,omitempty"`
	HarnessLabel       string      `json:"harness_label,omitempty"`
	AllowCreateSession *bool       `json:"allow_create_session,omitempty"`
	BurstLimit         *int        `json:"burst_limit,omitempty"`
	HourlyLimit        *int        `json:"hourly_limit,omitempty"`
	DailyLimit         *int        `json:"daily_limit,omitempty"`
	Status             GrantStatus `json:"status,omitempty"`
	Mode               GrantMode   `json:"mode,omitempty"`
}

// UpdateSessionGrantRequest is the payload for PATCH /v1/grants/{grantID}
// and PATCH /v1/apps/{id}/grants/{grantID}.
type UpdateSessionGrantRequest struct {
	Status             *GrantStatus `json:"status,omitempty"`
	Mode               *GrantMode   `json:"mode,omitempty"`
	TargetSessionID    *string      `json:"target_session_id,omitempty"`
	HarnessLabel       *string      `json:"harness_label,omitempty"`
	AllowCreateSession *bool        `json:"allow_create_session,omitempty"`
	BurstLimit         *int         `json:"burst_limit,omitempty"`
	HourlyLimit        *int         `json:"hourly_limit,omitempty"`
	DailyLimit         *int         `json:"daily_limit,omitempty"`
}

// ListSessionGrantsResponse is the payload for GET /v1/grants and GET /v1/apps/{id}/grants.
type ListSessionGrantsResponse struct {
	Grants []SessionGrant `json:"grants"`
}

// PlatformCreateSessionRequest is the in-container PLATFORM_API_URL payload for
// POST <PLATFORM_API_URL>/sessions/create.
type PlatformCreateSessionRequest struct {
	ArtifactID     string         `json:"artifact_id,omitempty"`
	UserID         string         `json:"user_id"`
	Title          string         `json:"title,omitempty"`
	Prompt         string         `json:"prompt,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	IdempotencyKey string         `json:"idempotency_key,omitempty"`
}

// PlatformCreateSessionResponse is returned by POST <PLATFORM_API_URL>/sessions/create.
type PlatformCreateSessionResponse struct {
	SessionID    string `json:"session_id"`
	Deduplicated bool   `json:"deduplicated,omitempty"`
}

// PlatformInjectMessageRequest is the in-container PLATFORM_API_URL payload for
// POST <PLATFORM_API_URL>/sessions/inject.
type PlatformInjectMessageRequest struct {
	ArtifactID     string         `json:"artifact_id,omitempty"`
	UserID         string         `json:"user_id"`
	SessionID      string         `json:"session_id,omitempty"`
	Message        string         `json:"message"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	IdempotencyKey string         `json:"idempotency_key,omitempty"`
}

// PlatformInjectMessageResponse is returned by POST <PLATFORM_API_URL>/sessions/inject.
type PlatformInjectMessageResponse struct {
	MessageID    string `json:"message_id"`
	SessionID    string `json:"session_id,omitempty"`
	Deduplicated bool   `json:"deduplicated,omitempty"`
}

// DevSession records a simulated ChatHub session created in local dev mode.
type DevSession struct {
	SessionID  string         `json:"session_id"`
	ArtifactID string         `json:"artifact_id"`
	UserID     string         `json:"user_id"`
	Title      string         `json:"title,omitempty"`
	Prompt     string         `json:"prompt,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
}

// DevMessage records a simulated ChatHub message injected in local dev mode.
type DevMessage struct {
	MessageID  string         `json:"message_id"`
	SessionID  string         `json:"session_id,omitempty"`
	ArtifactID string         `json:"artifact_id"`
	UserID     string         `json:"user_id"`
	Message    string         `json:"message"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	CreatedAt  time.Time      `json:"created_at"`
}

// DevInboxResponse is the payload for GET /v1/dev/inbox when local dev inbox is enabled.
type DevInboxResponse struct {
	Sessions []DevSession `json:"sessions"`
	Messages []DevMessage `json:"messages"`
}

// DevAccount describes a simulated Visitor account registered in local dev mode.
type DevAccount struct {
	UserID      string   `json:"user_id"`
	DisplayName string   `json:"display_name"`
	Token       string   `json:"token"`
	Friends     []string `json:"friends,omitempty"`
}

// DevContextResponse is the payload for GET /v1/dev/context (exposed only when
// local dev auth or the local dev ChatHub inbox is active).
type DevContextResponse struct {
	DevMode      bool         `json:"dev_mode"`
	AuthDevMode  bool         `json:"auth_dev_mode"`
	InboxEnabled bool         `json:"inbox_enabled"`
	Domain       string       `json:"domain"`
	Scheme       string       `json:"scheme"`
	Accounts     []DevAccount `json:"accounts,omitempty"`
}
