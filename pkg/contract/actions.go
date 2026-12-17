package contract

import (
	"errors"
	"net/url"
	"path"
	"strings"
)

// ActorType identifies who initiated an inbound request to an Artifact.
type ActorType string

const (
	ActorTypeAgent    ActorType = "agent"
	ActorTypeHuman    ActorType = "human"
	ActorTypeSchedule ActorType = "schedule"
)

// ActionAuth declares authentication requirements for a manifest Action.
type ActionAuth string

const (
	ActionAuthOptional ActionAuth = "optional"
	ActionAuthRequired ActionAuth = "required"
	ActionAuthOwner    ActionAuth = "owner"
)

// ActionAccess declares read/write/owner semantics for a manifest Action.
type ActionAccess string

const (
	ActionAccessRead  ActionAccess = "read"
	ActionAccessWrite ActionAccess = "write"
	ActionAccessOwner ActionAccess = "owner"
)

// Additional trusted headers stamped by the Action proxy and Cron scheduler.
const (
	HeaderActorType = "X-Catsco-Actor-Type"
	HeaderIsOwner   = "X-Catsco-Is-Owner"
)

// ArtifactManifestResponse is the payload for GET /v1/apps/{id}/manifest.
type ArtifactManifestResponse struct {
	AppID            string                `json:"app_id"`
	Slug             string                `json:"slug"`
	Title            string                `json:"title"`
	Description      string                `json:"description,omitempty"`
	URL              string                `json:"url,omitempty"`
	Visibility       Visibility            `json:"visibility"`
	Mode             HostingMode           `json:"mode"`
	ReleaseID        string                `json:"release_id"`
	Version          int                   `json:"version"`
	GuidePath        string                `json:"guide_path,omitempty"`
	Guide            string                `json:"guide,omitempty"`
	Actions          []ActionSpec          `json:"actions"`
	SessionInjection *SessionInjectionHint `json:"session_injection,omitempty"`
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
	switch ActionAccess(strings.ToLower(strings.TrimSpace(string(a.Access)))) {
	case ActionAccessWrite, ActionAccessOwner:
		return false
	case ActionAccessRead, "read_only", "readonly":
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
	return strings.EqualFold(strings.TrimSpace(string(a.Auth)), string(ActionAuthOwner)) ||
		strings.EqualFold(strings.TrimSpace(string(a.Access)), string(ActionAccessOwner))
}

// RequiresAuth reports whether invoking the Action requires an authenticated Visitor.
func (a ActionSpec) RequiresAuth() bool {
	if a.IsWrite() || a.RequiresOwner() {
		return true
	}
	switch ActionAuth(strings.ToLower(strings.TrimSpace(string(a.Auth)))) {
	case ActionAuthRequired, "authenticated", "user":
		return true
	default:
		return false
	}
}

// ParseRelativePath validates and cleans a relative HTTP path (optionally with
// a query string) declared for an Action or Schedule, rejecting absolute URLs,
// double-slash scheme-relative paths, backslashes, NUL bytes, and ".." traversal.
func ParseRelativePath(rawPath, label string) (cleanPath string, rawQuery string, err error) {
	if label == "" {
		label = "target"
	}
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" || !strings.HasPrefix(rawPath, "/") || strings.HasPrefix(rawPath, "//") {
		return "", "", errors.New(label + " path must start with a single '/'")
	}
	if strings.ContainsRune(rawPath, '\\') || strings.ContainsRune(rawPath, '\x00') {
		return "", "", errors.New(label + " path contains invalid characters")
	}
	parsed, err := url.Parse(rawPath)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" {
		return "", "", errors.New(label + " path must be relative")
	}
	for _, seg := range strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/") {
		if seg == ".." {
			return "", "", errors.New(label + " path must not contain '..'")
		}
	}
	cleaned := path.Clean(parsed.Path)
	if !strings.HasPrefix(cleaned, "/") {
		return "", "", errors.New(label + " path must stay rooted at '/'")
	}
	return cleaned, parsed.RawQuery, nil
}
