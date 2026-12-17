package contract

import "time"

// PATPrefix is the canonical prefix for user-owned Personal API Keys (PATs).
const PATPrefix = "catsco_pat_"

// AuthMethod identifies how a Visitor authenticated to the Control Plane.
type AuthMethod string

const (
	AuthMethodBearer  AuthMethod = "bearer"
	AuthMethodSession AuthMethod = "session"
	AuthMethodPAT     AuthMethod = "pat"
)

// APIToken is the public metadata view of a user-owned Personal API Key.
// Raw secrets and SHA-256 hashes are never serialized here.
type APIToken struct {
	ID          string     `json:"id"`
	UserID      string     `json:"user_id"`
	DisplayName string     `json:"display_name,omitempty"`
	Label       string     `json:"label"`
	TokenPrefix string     `json:"token_prefix"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
}

// CreateTokenRequest is the payload for POST /v1/tokens.
type CreateTokenRequest struct {
	Label string `json:"label"`
}

// CreateTokenResponse is returned once by POST /v1/tokens with the plaintext PAT.
type CreateTokenResponse struct {
	APIToken
	Token string `json:"token"`
}

// ListTokensResponse is the payload for GET /v1/tokens.
type ListTokensResponse struct {
	Tokens []APIToken `json:"tokens"`
}

// WhoAmIResponse is the payload for GET /v1/whoami.
type WhoAmIResponse struct {
	Authenticated bool       `json:"authenticated"`
	UserID        string     `json:"user_id,omitempty"`
	DisplayName   string     `json:"display_name,omitempty"`
	AuthMethod    AuthMethod `json:"auth_method,omitempty"`
	TokenID       string     `json:"token_id,omitempty"`
	TokenLabel    string     `json:"token_label,omitempty"`
}

// DeviceCodeStatus tracks the lifecycle state of a CLI OAuth Device Flow code.
type DeviceCodeStatus string

const (
	DeviceCodeStatusPending  DeviceCodeStatus = "pending"
	DeviceCodeStatusApproved DeviceCodeStatus = "approved"
	DeviceCodeStatusConsumed DeviceCodeStatus = "consumed"
	DeviceCodeStatusExpired  DeviceCodeStatus = "expired"
)

// DeviceStartRequest is the optional payload for POST /v1/auth/device/start.
type DeviceStartRequest struct {
	Label string `json:"label,omitempty"`
}

// DeviceStartResponse is the payload for POST /v1/auth/device/start.
type DeviceStartResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_url"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// DevicePollRequest is the payload for POST /v1/auth/device/poll.
type DevicePollRequest struct {
	DeviceCode string `json:"device_code"`
}

// DevicePollResponse is the payload for POST /v1/auth/device/poll.
type DevicePollResponse struct {
	Status      DeviceCodeStatus `json:"status"`
	Interval    int              `json:"interval,omitempty"`
	Token       string           `json:"token,omitempty"`
	TokenID     string           `json:"token_id,omitempty"`
	TokenPrefix string           `json:"token_prefix,omitempty"`
	Label       string           `json:"label,omitempty"`
	UserID      string           `json:"user_id,omitempty"`
	DisplayName string           `json:"display_name,omitempty"`
}

// DeviceApproveRequest is the payload for POST /v1/auth/device/approve.
type DeviceApproveRequest struct {
	UserCode string `json:"user_code"`
	Label    string `json:"label,omitempty"`
}

// DeviceApproveResponse is the payload for POST /v1/auth/device/approve.
type DeviceApproveResponse struct {
	Status      DeviceCodeStatus `json:"status"`
	UserCode    string           `json:"user_code"`
	TokenID     string           `json:"token_id"`
	TokenPrefix string           `json:"token_prefix"`
	Label       string           `json:"label"`
	UserID      string           `json:"user_id"`
	DisplayName string           `json:"display_name,omitempty"`
}
