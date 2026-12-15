package contract

import "strings"

// Additional trusted headers stamped by the Action proxy.
const (
	HeaderActorType = "X-Catsco-Actor-Type"
	HeaderIsOwner   = "X-Catsco-Is-Owner"

	ActorTypeAgent = "agent"
	ActorTypeHuman = "human"
)

// ArtifactManifestResponse is the payload for GET /v1/apps/{id}/manifest.
type ArtifactManifestResponse struct {
	AppID       string       `json:"app_id"`
	Slug        string       `json:"slug"`
	Title       string       `json:"title"`
	Description string       `json:"description,omitempty"`
	URL         string       `json:"url,omitempty"`
	Visibility  Visibility   `json:"visibility"`
	Mode        HostingMode  `json:"mode"`
	ReleaseID   string       `json:"release_id"`
	Version     int          `json:"version"`
	GuidePath   string       `json:"guide_path,omitempty"`
	Guide       string       `json:"guide,omitempty"`
	Actions     []ActionSpec `json:"actions"`
}

// NormalizedMethod returns the uppercase HTTP method for the Action,
// defaulting to POST when omitted.
func (a ActionSpec) NormalizedMethod() string {
	m := strings.ToUpper(strings.TrimSpace(a.Method))
	if m == "" {
		return "POST"
	}
	return m
}

// IsReadOnly reports whether the Action is read-only based on explicit
// read_only/access annotations or safe HTTP method semantics (GET/HEAD/OPTIONS).
func (a ActionSpec) IsReadOnly() bool {
	if a.ReadOnly != nil && !*a.ReadOnly {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(a.Access)) {
	case "write", "owner":
		return false
	case "read", "read_only", "readonly":
		return true
	}
	if a.ReadOnly != nil && *a.ReadOnly {
		return true
	}
	switch a.NormalizedMethod() {
	case "GET", "HEAD", "OPTIONS":
		return true
	default:
		return false
	}
}

// IsWrite reports whether the Action mutates state or performs a write operation.
func (a ActionSpec) IsWrite() bool {
	return !a.IsReadOnly()
}

// RequiresOwner reports whether the Action is restricted to the Artifact owner.
func (a ActionSpec) RequiresOwner() bool {
	return strings.EqualFold(strings.TrimSpace(a.Auth), "owner") ||
		strings.EqualFold(strings.TrimSpace(a.Access), "owner")
}

// RequiresAuth reports whether invoking the Action requires an authenticated Visitor.
func (a ActionSpec) RequiresAuth() bool {
	if a.IsWrite() || a.RequiresOwner() {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(a.Auth)) {
	case "required", "authenticated", "user":
		return true
	default:
		return false
	}
}
