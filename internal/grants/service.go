package grants

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/chathub"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

const (
	defaultBurstWindow    = time.Minute
	defaultGrantBaseURL   = "https://catsco.ai/artifacts/grant"
	defaultPlatformSecret = "catsco-artifacts-dev-platform-hmac-secret-v1"

	opCreateSession = "create_session"
	opInjectMessage = "inject_message"
)

// PlatformError represents a structured HTTP error returned on PLATFORM_API_URL
// endpoints (such as grant_required, grant_paused, or rate-limit guardrails).
type PlatformError struct {
	Status            int
	Code              string
	Message           string
	GrantURL          string
	RetryAfterSeconds int
}

func (e *PlatformError) Error() string {
	return e.Message
}

// Config configures the deep Session Grant & Platform Callback service.
type Config struct {
	Store          store.Store
	ChatHub        chathub.Client
	GrantBaseURL   string
	PlatformSecret string
	BurstWindow    time.Duration
	Now            func() time.Time
}

// Service owns per-Artifact platform token signing/verification, Session Grant
// authorization, idempotency deduplication, ADR 0005 safety guardrails (burst
// circuit-breaker + hourly/daily budgets), and ChatHub dispatch.
type Service struct {
	store          store.Store
	hub            chathub.Client
	grantBaseURL   string
	platformSecret []byte
	burstWindow    time.Duration
	now            func() time.Time

	locksMu sync.Mutex
	locks   map[string]*sync.Mutex
}

// NewService constructs a Session Grant & Platform Callback Service.
func NewService(cfg Config) *Service {
	grantBase := strings.TrimSpace(cfg.GrantBaseURL)
	if grantBase == "" {
		grantBase = defaultGrantBaseURL
	}
	secret := strings.TrimSpace(cfg.PlatformSecret)
	if secret == "" {
		secret = defaultPlatformSecret
	}
	burstWindow := cfg.BurstWindow
	if burstWindow <= 0 {
		burstWindow = defaultBurstWindow
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		store:          cfg.Store,
		hub:            cfg.ChatHub,
		grantBaseURL:   grantBase,
		platformSecret: []byte(secret),
		burstWindow:    burstWindow,
		now:            nowFn,
		locks:          make(map[string]*sync.Mutex),
	}
}

// PlatformSignature derives a deterministic HMAC-SHA256 hex signature bound to artifactID.
func (s *Service) PlatformSignature(artifactID string) string {
	mac := hmac.New(sha256.New, s.platformSecret)
	_, _ = mac.Write([]byte("catsco-platform-api:v1:" + artifactID))
	return hex.EncodeToString(mac.Sum(nil))
}

// PlatformToken returns a self-identifying "<artifactID>.<sig>" bearer token for
// in-container PLATFORM_API_TOKEN usage.
func (s *Service) PlatformToken(artifactID string) string {
	return artifactID + "." + s.PlatformSignature(artifactID)
}

// PlatformURLForArtifact builds the per-Artifact signed PLATFORM_API_URL base
// path so containers can call "${PLATFORM_API_URL}/sessions/inject" directly
// without being able to spoof another Artifact's identity.
func (s *Service) PlatformURLForArtifact(baseURL, artifactID string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" || strings.TrimSpace(artifactID) == "" {
		return ""
	}
	return fmt.Sprintf("%s/v1/platform/%s/%s", base, url.PathEscape(artifactID), s.PlatformSignature(artifactID))
}

// VerifyPlatformPath verifies a path-authenticated (artifactID, sig) pair in constant time.
func (s *Service) VerifyPlatformPath(artifactID, sig string) bool {
	if strings.TrimSpace(artifactID) == "" || strings.TrimSpace(sig) == "" {
		return false
	}
	expected := s.PlatformSignature(artifactID)
	return hmac.Equal([]byte(expected), []byte(sig))
}

// VerifyPlatformBearer verifies a "<artifactID>.<sig>" bearer token and returns
// the cryptographically authenticated artifactID.
func (s *Service) VerifyPlatformBearer(bearer string) (string, bool) {
	bearer = strings.TrimSpace(bearer)
	dot := strings.LastIndexByte(bearer, '.')
	if dot <= 0 || dot >= len(bearer)-1 {
		return "", false
	}
	artifactID := bearer[:dot]
	sig := bearer[dot+1:]
	if !s.VerifyPlatformPath(artifactID, sig) {
		return "", false
	}
	return artifactID, true
}

// GrantURL builds the CatsCompany Session Grant authorization URL for a Visitor.
func (s *Service) GrantURL(artifactID, slug, userID string) string {
	u, err := url.Parse(s.grantBaseURL)
	if err != nil {
		return s.grantBaseURL
	}
	q := u.Query()
	if artifactID != "" {
		q.Set("artifact_id", artifactID)
	}
	if slug != "" {
		q.Set("slug", slug)
	}
	if userID != "" {
		q.Set("user_id", userID)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// CreateSession executes an authorized in-container /sessions/create request for
// (artifactID, req.UserID) with idempotency deduplication and ADR 0005 guardrails.
func (s *Service) CreateSession(
	ctx context.Context,
	artifactID, slug string,
	req contract.PlatformCreateSessionRequest,
) (contract.PlatformCreateSessionResponse, *PlatformError) {
	req.UserID = strings.TrimSpace(req.UserID)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if req.UserID == "" {
		return contract.PlatformCreateSessionResponse{}, &PlatformError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_request",
			Message: "user_id is required",
		}
	}

	rec, pErr := s.loadActiveGrant(ctx, artifactID, slug, req.UserID)
	if pErr != nil {
		return contract.PlatformCreateSessionResponse{}, pErr
	}
	if !rec.Grant.AllowCreateSession {
		return contract.PlatformCreateSessionResponse{}, &PlatformError{
			Status:   http.StatusForbidden,
			Code:     "session_create_not_allowed",
			Message:  "visitor session grant does not permit creating new sessions",
			GrantURL: s.GrantURL(artifactID, slug, req.UserID),
		}
	}

	mu := s.lockForGrant(rec.Grant.ID)
	mu.Lock()
	defer mu.Unlock()

	if req.IdempotencyKey != "" {
		if existing, err := s.store.GetGrantInjectionByIdempotencyKey(ctx, rec.Grant.ID, opCreateSession, req.IdempotencyKey); err == nil {
			var cached contract.PlatformCreateSessionResponse
			if json.Unmarshal([]byte(existing.ResponseJSON), &cached) == nil {
				cached.Deduplicated = true
				return cached, nil
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return contract.PlatformCreateSessionResponse{}, &PlatformError{
				Status:  http.StatusInternalServerError,
				Code:    "store_error",
				Message: "failed to check idempotency key",
			}
		}
	}

	now := s.now().UTC()
	if pErr := s.checkGuardrails(ctx, rec.Grant, now); pErr != nil {
		return contract.PlatformCreateSessionResponse{}, pErr
	}

	if s.hub == nil {
		return contract.PlatformCreateSessionResponse{}, &PlatformError{
			Status:  http.StatusBadGateway,
			Code:    "chathub_unavailable",
			Message: "chat hub integration is not configured",
		}
	}

	res, err := s.hub.CreateSession(ctx, chathub.CreateSessionRequest{
		GrantToken: rec.GrantToken,
		ArtifactID: artifactID,
		UserID:     req.UserID,
		Title:      strings.TrimSpace(req.Title),
		Prompt:     strings.TrimSpace(req.Prompt),
		Metadata:   req.Metadata,
	})
	if err != nil {
		return contract.PlatformCreateSessionResponse{}, &PlatformError{
			Status:  http.StatusBadGateway,
			Code:    "chathub_error",
			Message: "failed to create session on chat hub",
		}
	}

	out := contract.PlatformCreateSessionResponse{
		SessionID: res.SessionID,
	}
	respBytes, _ := json.Marshal(out)
	if err := s.store.RecordGrantInjection(ctx, store.GrantInjection{
		GrantID:        rec.Grant.ID,
		ArtifactID:     artifactID,
		UserID:         req.UserID,
		Operation:      opCreateSession,
		IdempotencyKey: req.IdempotencyKey,
		ResponseJSON:   string(respBytes),
		CreatedAt:      now,
	}); err != nil && !errors.Is(err, store.ErrConflict) {
		return contract.PlatformCreateSessionResponse{}, &PlatformError{
			Status:  http.StatusInternalServerError,
			Code:    "store_error",
			Message: "failed to record session creation",
		}
	}
	return out, nil
}

// InjectMessage executes an authorized in-container /sessions/inject request for
// (artifactID, req.UserID) with idempotency deduplication and ADR 0005 guardrails.
func (s *Service) InjectMessage(
	ctx context.Context,
	artifactID, slug string,
	req contract.PlatformInjectMessageRequest,
) (contract.PlatformInjectMessageResponse, *PlatformError) {
	req.UserID = strings.TrimSpace(req.UserID)
	req.Message = strings.TrimSpace(req.Message)
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)

	if req.UserID == "" {
		return contract.PlatformInjectMessageResponse{}, &PlatformError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_request",
			Message: "user_id is required",
		}
	}
	if req.Message == "" {
		return contract.PlatformInjectMessageResponse{}, &PlatformError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_request",
			Message: "message is required",
		}
	}

	rec, pErr := s.loadActiveGrant(ctx, artifactID, slug, req.UserID)
	if pErr != nil {
		return contract.PlatformInjectMessageResponse{}, pErr
	}

	mu := s.lockForGrant(rec.Grant.ID)
	mu.Lock()
	defer mu.Unlock()

	if req.IdempotencyKey != "" {
		if existing, err := s.store.GetGrantInjectionByIdempotencyKey(ctx, rec.Grant.ID, opInjectMessage, req.IdempotencyKey); err == nil {
			var cached contract.PlatformInjectMessageResponse
			if json.Unmarshal([]byte(existing.ResponseJSON), &cached) == nil {
				cached.Deduplicated = true
				return cached, nil
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return contract.PlatformInjectMessageResponse{}, &PlatformError{
				Status:  http.StatusInternalServerError,
				Code:    "store_error",
				Message: "failed to check idempotency key",
			}
		}
	}

	now := s.now().UTC()
	if pErr := s.checkGuardrails(ctx, rec.Grant, now); pErr != nil {
		return contract.PlatformInjectMessageResponse{}, pErr
	}

	if s.hub == nil {
		return contract.PlatformInjectMessageResponse{}, &PlatformError{
			Status:  http.StatusBadGateway,
			Code:    "chathub_unavailable",
			Message: "chat hub integration is not configured",
		}
	}

	targetSession := req.SessionID
	if targetSession == "" {
		targetSession = rec.Grant.TargetSessionID
	}

	res, err := s.hub.InjectMessage(ctx, chathub.InjectMessageRequest{
		GrantToken: rec.GrantToken,
		ArtifactID: artifactID,
		UserID:     req.UserID,
		SessionID:  targetSession,
		Message:    req.Message,
		Metadata:   req.Metadata,
	})
	if err != nil {
		return contract.PlatformInjectMessageResponse{}, &PlatformError{
			Status:  http.StatusBadGateway,
			Code:    "chathub_error",
			Message: "failed to inject message into chat hub",
		}
	}

	outSession := res.SessionID
	if outSession == "" {
		outSession = targetSession
	}
	out := contract.PlatformInjectMessageResponse{
		MessageID: res.MessageID,
		SessionID: outSession,
	}
	respBytes, _ := json.Marshal(out)
	if err := s.store.RecordGrantInjection(ctx, store.GrantInjection{
		GrantID:        rec.Grant.ID,
		ArtifactID:     artifactID,
		UserID:         req.UserID,
		Operation:      opInjectMessage,
		IdempotencyKey: req.IdempotencyKey,
		ResponseJSON:   string(respBytes),
		CreatedAt:      now,
	}); err != nil && !errors.Is(err, store.ErrConflict) {
		return contract.PlatformInjectMessageResponse{}, &PlatformError{
			Status:  http.StatusInternalServerError,
			Code:    "store_error",
			Message: "failed to record message injection",
		}
	}
	return out, nil
}

func (s *Service) loadActiveGrant(ctx context.Context, artifactID, slug, userID string) (store.SessionGrantRecord, *PlatformError) {
	rec, err := s.store.GetSessionGrantByArtifactAndUser(ctx, artifactID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.SessionGrantRecord{}, &PlatformError{
				Status:   http.StatusForbidden,
				Code:     "grant_required",
				Message:  "visitor has not granted session access to this artifact",
				GrantURL: s.GrantURL(artifactID, slug, userID),
			}
		}
		return store.SessionGrantRecord{}, &PlatformError{
			Status:  http.StatusInternalServerError,
			Code:    "store_error",
			Message: "failed to load session grant",
		}
	}
	if rec.Grant.Status == contract.GrantStatusPaused {
		return store.SessionGrantRecord{}, &PlatformError{
			Status:   http.StatusForbidden,
			Code:     "grant_paused",
			Message:  "session grant is paused by the visitor",
			GrantURL: s.GrantURL(artifactID, slug, userID),
		}
	}
	return rec, nil
}

func (s *Service) checkGuardrails(ctx context.Context, grant contract.SessionGrant, now time.Time) *PlatformError {
	if grant.BurstLimit > 0 {
		cnt, oldest, err := s.store.CountGrantInjectionsSince(ctx, grant.ID, now.Add(-s.burstWindow))
		if err != nil {
			return &PlatformError{Status: http.StatusInternalServerError, Code: "store_error", Message: "failed to evaluate burst limit"}
		}
		if cnt >= grant.BurstLimit {
			return &PlatformError{
				Status:            http.StatusTooManyRequests,
				Code:              "burst_limit_exceeded",
				Message:           fmt.Sprintf("burst circuit-breaker tripped: limit of %d injections per %s exceeded", grant.BurstLimit, s.burstWindow),
				RetryAfterSeconds: retryAfterSeconds(oldest, s.burstWindow, now),
			}
		}
	}

	if grant.HourlyLimit > 0 {
		const hourWindow = time.Hour
		cnt, oldest, err := s.store.CountGrantInjectionsSince(ctx, grant.ID, now.Add(-hourWindow))
		if err != nil {
			return &PlatformError{Status: http.StatusInternalServerError, Code: "store_error", Message: "failed to evaluate hourly budget"}
		}
		if cnt >= grant.HourlyLimit {
			return &PlatformError{
				Status:            http.StatusTooManyRequests,
				Code:              "hourly_limit_exceeded",
				Message:           fmt.Sprintf("hourly session grant budget of %d injections exceeded", grant.HourlyLimit),
				RetryAfterSeconds: retryAfterSeconds(oldest, hourWindow, now),
			}
		}
	}

	if grant.DailyLimit > 0 {
		const dayWindow = 24 * time.Hour
		cnt, oldest, err := s.store.CountGrantInjectionsSince(ctx, grant.ID, now.Add(-dayWindow))
		if err != nil {
			return &PlatformError{Status: http.StatusInternalServerError, Code: "store_error", Message: "failed to evaluate daily budget"}
		}
		if cnt >= grant.DailyLimit {
			return &PlatformError{
				Status:            http.StatusTooManyRequests,
				Code:              "daily_limit_exceeded",
				Message:           fmt.Sprintf("daily session grant budget of %d injections exceeded", grant.DailyLimit),
				RetryAfterSeconds: retryAfterSeconds(oldest, dayWindow, now),
			}
		}
	}

	return nil
}

func retryAfterSeconds(oldest time.Time, window time.Duration, now time.Time) int {
	if oldest.IsZero() {
		secs := int(math.Ceil(window.Seconds()))
		if secs < 1 {
			return 1
		}
		return secs
	}
	remaining := oldest.Add(window).Sub(now)
	secs := int(math.Ceil(remaining.Seconds()))
	if secs < 1 {
		return 1
	}
	return secs
}

func (s *Service) lockForGrant(grantID string) *sync.Mutex {
	s.locksMu.Lock()
	defer s.locksMu.Unlock()
	mu, ok := s.locks[grantID]
	if !ok {
		mu = &sync.Mutex{}
		s.locks[grantID] = mu
	}
	return mu
}
