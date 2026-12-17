package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

// APIError captures a non-2xx HTTP response returned by the Artifact server.
type APIError struct {
	StatusCode        int
	Code              string
	Message           string
	Hint              string
	ReleaseID         string
	BuildLog          string
	GrantURL          string
	RetryAfterSeconds int
	Details           json.RawMessage
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("http %d (%s): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("http %d: %s", e.StatusCode, e.Message)
}

type apiClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newAPIClient(opts globalOptions) *apiClient {
	return &apiClient{
		baseURL: strings.TrimRight(strings.TrimSpace(opts.serverURL), "/"),
		token:   strings.TrimSpace(opts.token),
		http: &http.Client{
			Timeout: 60 * time.Second,
		},
	}
}

func (c *apiClient) newRequest(ctx context.Context, method, reqPath string, query url.Values, body io.Reader) (*http.Request, error) {
	fullURL := c.baseURL + reqPath
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

func (c *apiClient) doJSON(ctx context.Context, method, reqPath string, query url.Values, reqBody any, out any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("encode request JSON: %w", err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := c.newRequest(ctx, method, reqPath, query, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("request %s %s: %w", method, reqPath, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response %s %s: %w", method, reqPath, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeAPIError(resp.StatusCode, respBytes, resp.Header.Get("Retry-After"))
	}

	if out != nil && len(bytes.TrimSpace(respBytes)) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return fmt.Errorf("decode response JSON: %w", err)
		}
	}
	return nil
}

func decodeAPIError(statusCode int, body []byte, retryAfterHeader string) *APIError {
	headerRetryAfter := 0
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfterHeader)); err == nil && secs > 0 {
		headerRetryAfter = secs
	}

	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && json.Valid(trimmed) {
		var errPayload struct {
			contract.ErrorResponse
			Message string `json:"message,omitempty"`
		}
		_ = json.Unmarshal(trimmed, &errPayload)

		retryAfter := errPayload.RetryAfterSeconds
		if retryAfter <= 0 {
			retryAfter = headerRetryAfter
		}

		hasKnownFields := errPayload.Error != "" ||
			errPayload.Message != "" ||
			errPayload.Code != "" ||
			errPayload.BuildLog != "" ||
			errPayload.ReleaseID != "" ||
			errPayload.GrantURL != "" ||
			retryAfter > 0

		msg := strings.TrimSpace(errPayload.Error)
		if msg == "" {
			msg = strings.TrimSpace(errPayload.Message)
		}
		if msg == "" {
			if hasKnownFields {
				msg = http.StatusText(statusCode)
			} else {
				msg = compactJSON(trimmed)
			}
		}
		return &APIError{
			StatusCode:        statusCode,
			Code:              errPayload.Code,
			Message:           msg,
			ReleaseID:         errPayload.ReleaseID,
			BuildLog:          errPayload.BuildLog,
			GrantURL:          errPayload.GrantURL,
			RetryAfterSeconds: retryAfter,
			Details:           append(json.RawMessage(nil), trimmed...),
		}
	}

	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = http.StatusText(statusCode)
	}
	return &APIError{
		StatusCode:        statusCode,
		Message:           msg,
		RetryAfterSeconds: headerRetryAfter,
	}
}

func (c *apiClient) WhoAmI(ctx context.Context) (contract.WhoAmIResponse, error) {
	var resp contract.WhoAmIResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/whoami", nil, nil, &resp); err != nil {
		return contract.WhoAmIResponse{}, err
	}
	return resp, nil
}

func (c *apiClient) StartDeviceAuth(ctx context.Context, req contract.DeviceStartRequest) (contract.DeviceStartResponse, error) {
	var resp contract.DeviceStartResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/auth/device/start", nil, req, &resp); err != nil {
		return contract.DeviceStartResponse{}, err
	}
	return resp, nil
}

func (c *apiClient) PollDeviceAuth(ctx context.Context, deviceCode string) (contract.DevicePollResponse, error) {
	var resp contract.DevicePollResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/auth/device/poll", nil, contract.DevicePollRequest{
		DeviceCode: deviceCode,
	}, &resp); err != nil {
		return contract.DevicePollResponse{}, err
	}
	return resp, nil
}

func (c *apiClient) RevokeToken(ctx context.Context, tokenID string) error {
	reqPath := fmt.Sprintf("/v1/tokens/%s", url.PathEscape(strings.TrimSpace(tokenID)))
	return c.doJSON(ctx, http.MethodDelete, reqPath, nil, nil, nil)
}

func (c *apiClient) CreateArtifact(ctx context.Context, req contract.CreateArtifactRequest) (contract.Artifact, error) {
	var art contract.Artifact
	if err := c.doJSON(ctx, http.MethodPost, "/v1/apps", nil, req, &art); err != nil {
		return contract.Artifact{}, err
	}
	return art, nil
}

func (c *apiClient) ListArtifacts(ctx context.Context, mine bool, visibility string) (contract.ListArtifactsResponse, error) {
	q := url.Values{}
	if mine {
		q.Set("mine", "true")
	}
	if strings.TrimSpace(visibility) != "" {
		q.Set("visibility", strings.TrimSpace(visibility))
	}
	var resp contract.ListArtifactsResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/apps", q, nil, &resp); err != nil {
		return contract.ListArtifactsResponse{}, err
	}
	if resp.Artifacts == nil {
		resp.Artifacts = []contract.Artifact{}
	}
	return resp, nil
}

func (c *apiClient) DeployArchive(ctx context.Context, artifactID string, archive []byte, contentType string) (contract.DeployResponse, error) {
	reqPath := fmt.Sprintf("/v1/apps/%s/deploy", url.PathEscape(artifactID))
	req, err := c.newRequest(ctx, http.MethodPost, reqPath, nil, bytes.NewReader(archive))
	if err != nil {
		return contract.DeployResponse{}, err
	}
	if contentType == "" {
		contentType = "application/gzip"
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return contract.DeployResponse{}, fmt.Errorf("request POST %s: %w", reqPath, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return contract.DeployResponse{}, fmt.Errorf("read response POST %s: %w", reqPath, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return contract.DeployResponse{}, decodeAPIError(resp.StatusCode, respBytes, resp.Header.Get("Retry-After"))
	}

	var out contract.DeployResponse
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return contract.DeployResponse{}, fmt.Errorf("decode deploy response: %w", err)
	}
	return out, nil
}

func (c *apiClient) GetLogs(ctx context.Context, artifactID string) (contract.LogsResponse, error) {
	reqPath := fmt.Sprintf("/v1/apps/%s/logs", url.PathEscape(artifactID))
	var out contract.LogsResponse
	if err := c.doJSON(ctx, http.MethodGet, reqPath, nil, nil, &out); err != nil {
		return contract.LogsResponse{}, err
	}
	return out, nil
}

func (c *apiClient) GetReleaseLogs(ctx context.Context, artifactID, releaseID string) (contract.ReleaseLogsResponse, error) {
	reqPath := fmt.Sprintf("/v1/apps/%s/releases/%s/logs", url.PathEscape(artifactID), url.PathEscape(strings.TrimSpace(releaseID)))
	var out contract.ReleaseLogsResponse
	if err := c.doJSON(ctx, http.MethodGet, reqPath, nil, nil, &out); err != nil {
		return contract.ReleaseLogsResponse{}, err
	}
	return out, nil
}

func (c *apiClient) Rollback(ctx context.Context, artifactID, releaseID string) (contract.RollbackResponse, error) {
	reqPath := fmt.Sprintf("/v1/apps/%s/rollback", url.PathEscape(artifactID))
	var reqBody any
	if strings.TrimSpace(releaseID) != "" {
		reqBody = contract.RollbackRequest{ReleaseID: strings.TrimSpace(releaseID)}
	}
	var out contract.RollbackResponse
	if err := c.doJSON(ctx, http.MethodPost, reqPath, nil, reqBody, &out); err != nil {
		return contract.RollbackResponse{}, err
	}
	return out, nil
}

func (c *apiClient) Fork(ctx context.Context, artifactID string, req contract.ForkArtifactRequest) (contract.Artifact, error) {
	reqPath := fmt.Sprintf("/v1/apps/%s/fork", url.PathEscape(artifactID))
	var out contract.Artifact
	if err := c.doJSON(ctx, http.MethodPost, reqPath, nil, req, &out); err != nil {
		return contract.Artifact{}, err
	}
	return out, nil
}

func (c *apiClient) Inspect(ctx context.Context, artifactID string) (contract.ArtifactManifestResponse, error) {
	reqPath := fmt.Sprintf("/v1/apps/%s/manifest", url.PathEscape(artifactID))
	var out contract.ArtifactManifestResponse
	if err := c.doJSON(ctx, http.MethodGet, reqPath, nil, nil, &out); err != nil {
		return contract.ArtifactManifestResponse{}, err
	}
	if out.Actions == nil {
		out.Actions = []contract.ActionSpec{}
	}
	return out, nil
}

type actionCallRequest struct {
	Query          url.Values
	Body           []byte
	ContentType    string
	IdempotencyKey string
}

type actionCallResponse struct {
	Status      int
	ContentType string
	Body        []byte
}

func (c *apiClient) CallAction(ctx context.Context, artifactID, actionName string, callReq actionCallRequest) (actionCallResponse, error) {
	reqPath := fmt.Sprintf("/v1/apps/%s/actions/%s", url.PathEscape(artifactID), url.PathEscape(actionName))
	var bodyReader io.Reader
	if len(callReq.Body) > 0 {
		bodyReader = bytes.NewReader(callReq.Body)
	}
	req, err := c.newRequest(ctx, http.MethodPost, reqPath, callReq.Query, bodyReader)
	if err != nil {
		return actionCallResponse{}, err
	}
	if len(callReq.Body) > 0 {
		ct := strings.TrimSpace(callReq.ContentType)
		if ct == "" {
			ct = "application/json"
		}
		req.Header.Set("Content-Type", ct)
	}
	if strings.TrimSpace(callReq.IdempotencyKey) != "" {
		req.Header.Set("Idempotency-Key", strings.TrimSpace(callReq.IdempotencyKey))
	}
	req.Header.Set("Accept", "application/json, text/plain;q=0.9, */*;q=0.8")

	resp, err := c.http.Do(req)
	if err != nil {
		return actionCallResponse{}, fmt.Errorf("request POST %s: %w", reqPath, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return actionCallResponse{}, fmt.Errorf("read response POST %s: %w", reqPath, err)
	}
	if resp.StatusCode >= 400 {
		return actionCallResponse{}, decodeAPIError(resp.StatusCode, respBytes, resp.Header.Get("Retry-After"))
	}
	return actionCallResponse{
		Status:      resp.StatusCode,
		ContentType: resp.Header.Get("Content-Type"),
		Body:        respBytes,
	}, nil
}
