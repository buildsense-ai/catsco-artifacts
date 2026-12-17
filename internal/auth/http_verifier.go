package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HTTPVerifier delegates token and cookie verification to an upstream platform
// auth endpoint over HTTP (POST /internal/auth/verify).
type HTTPVerifier struct {
	endpoint       string
	client         *http.Client
	InternalSecret string
}

// NewHTTPVerifier creates an HTTPVerifier targeting endpoint. If client is nil,
// a default client with a 5-second timeout is used.
func NewHTTPVerifier(endpoint string, client *http.Client) *HTTPVerifier {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	return &HTTPVerifier{
		endpoint: strings.TrimSpace(endpoint),
		client:   client,
	}
}

// Verify forwards BearerToken and/or CookieHeader to the upstream auth service
// and decodes the resolved Visitor Identity. When neither is provided but both
// UserID and FriendOfOwner are populated (PAT friend lookup), it queries the
// upstream auth service for friendship status.
func (h *HTTPVerifier) Verify(ctx context.Context, req VerifyRequest) (Identity, error) {
	if strings.TrimSpace(req.BearerToken) == "" && strings.TrimSpace(req.CookieHeader) == "" && strings.TrimSpace(req.UserID) == "" {
		return Identity{Authenticated: false}, nil
	}

	u, err := url.Parse(h.endpoint)
	if err != nil {
		return Identity{}, fmt.Errorf("invalid auth endpoint %q: %w", h.endpoint, err)
	}
	q := u.Query()
	if uid := strings.TrimSpace(req.UserID); uid != "" {
		q.Set("user_id", uid)
	}
	if req.FriendOfOwner != "" {
		q.Set("friend_of_owner", req.FriendOfOwner)
	}
	u.RawQuery = q.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), nil)
	if err != nil {
		return Identity{}, fmt.Errorf("create auth request: %w", err)
	}
	if secret := strings.TrimSpace(h.InternalSecret); secret != "" {
		httpReq.Header.Set("X-Internal-Secret", secret)
	}
	if req.BearerToken != "" {
		httpReq.Header.Set("Authorization", "Bearer "+req.BearerToken)
	}
	if req.CookieHeader != "" {
		httpReq.Header.Set("Cookie", req.CookieHeader)
	}

	resp, err := h.client.Do(httpReq)
	if err != nil {
		return Identity{}, fmt.Errorf("call auth endpoint: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return Identity{Authenticated: false}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return Identity{}, fmt.Errorf("auth endpoint returned status %d", resp.StatusCode)
	}

	var ident Identity
	if err := json.NewDecoder(resp.Body).Decode(&ident); err != nil {
		return Identity{}, fmt.Errorf("decode auth response: %w", err)
	}
	return ident, nil
}
