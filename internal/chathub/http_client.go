package chathub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// HTTPClient is the real CatsCompany ChatHub adapter forwarding authorized
// session creation and message injection requests over HTTP.
type HTTPClient struct {
	baseURL string
	client  *http.Client
}

var _ Client = (*HTTPClient)(nil)

// NewHTTPClient creates an HTTPClient targeting baseURL. If client is nil, a
// default HTTP client with a 15-second timeout is used.
func NewHTTPClient(baseURL string, client *http.Client) *HTTPClient {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &HTTPClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		client:  client,
	}
}

func (c *HTTPClient) CreateSession(ctx context.Context, req CreateSessionRequest) (CreateSessionResult, error) {
	payload := map[string]any{
		"artifact_id": req.ArtifactID,
		"user_id":     req.UserID,
	}
	if req.Title != "" {
		payload["title"] = req.Title
	}
	if req.Prompt != "" {
		payload["prompt"] = req.Prompt
	}
	if len(req.Metadata) > 0 {
		payload["metadata"] = req.Metadata
	}

	var out CreateSessionResult
	if err := c.postJSON(ctx, "/sessions/create", req.GrantToken, payload, &out); err != nil {
		return CreateSessionResult{}, err
	}
	return out, nil
}

func (c *HTTPClient) InjectMessage(ctx context.Context, req InjectMessageRequest) (InjectMessageResult, error) {
	payload := map[string]any{
		"artifact_id": req.ArtifactID,
		"user_id":     req.UserID,
		"message":     req.Message,
	}
	if req.SessionID != "" {
		payload["session_id"] = req.SessionID
	}
	if len(req.Metadata) > 0 {
		payload["metadata"] = req.Metadata
	}

	var out InjectMessageResult
	if err := c.postJSON(ctx, "/sessions/inject", req.GrantToken, payload, &out); err != nil {
		return InjectMessageResult{}, err
	}
	if out.SessionID == "" {
		out.SessionID = req.SessionID
	}
	return out, nil
}

func (c *HTTPClient) postJSON(ctx context.Context, path, grantToken string, payload any, dst any) error {
	if c.baseURL == "" {
		return errors.New("chathub base URL is not configured")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode chathub request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create chathub request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(grantToken) != "" {
		httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(grantToken))
	}

	resp, err := c.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("chathub request failed: %w", err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read chathub response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(rawResp))
		var parsed struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(rawResp, &parsed) == nil && strings.TrimSpace(parsed.Error) != "" {
			msg = strings.TrimSpace(parsed.Error)
		}
		return &HubError{
			StatusCode: resp.StatusCode,
			Message:    msg,
		}
	}

	if len(bytes.TrimSpace(rawResp)) == 0 {
		return nil
	}
	if err := json.Unmarshal(rawResp, dst); err != nil {
		return fmt.Errorf("decode chathub response: %w", err)
	}
	return nil
}
