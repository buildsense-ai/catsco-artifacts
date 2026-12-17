package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/internal/webui"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
	"github.com/google/uuid"
)

const (
	patRandomBytes        = 32
	patPrefixLen          = len(contract.PATPrefix) + 8
	maxTokenLabel         = 128
	deviceCodeTTL         = 10 * time.Minute
	devicePollIntervalSec = 2
	deviceCodeRandomBytes = 32
	userCodeAlphabet      = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

type resolvedAuth struct {
	Identity   auth.Identity
	AuthMethod contract.AuthMethod
	TokenID    string
	TokenLabel string
}

func (s *Server) registerTokenAndDeviceRoutes() {
	s.api.HandleFunc("GET /v1/whoami", s.handleWhoAmI)
	s.api.HandleFunc("POST /v1/tokens", s.handleCreateToken)
	s.api.HandleFunc("GET /v1/tokens", s.handleListTokens)
	s.api.HandleFunc("DELETE /v1/tokens/{id}", s.handleDeleteToken)

	s.api.HandleFunc("POST /v1/auth/device/start", s.handleDeviceStart)
	s.api.HandleFunc("POST /v1/auth/device/poll", s.handleDevicePoll)
	s.api.HandleFunc("POST /v1/auth/device/approve", s.handleDeviceApprove)
	s.api.Handle("GET /cli-auth", webui.CLIAuthHandler())
}

func friendCheckOwner(art contract.Artifact) string {
	if art.Visibility == contract.VisibilityFriends {
		return art.OwnerID
	}
	return ""
}

// verifyIdentity resolves either a locally stored Personal API Key (catsco_pat_...)
// or delegates to the configured external AuthVerifier.
func (s *Server) verifyIdentity(ctx context.Context, req auth.VerifyRequest) (auth.Identity, error) {
	res, err := s.verifyIdentityWithMeta(ctx, req)
	if err != nil {
		return auth.Identity{}, err
	}
	return res.Identity, nil
}

func (s *Server) verifyIdentityWithMeta(ctx context.Context, req auth.VerifyRequest) (resolvedAuth, error) {
	bearer := strings.TrimSpace(req.BearerToken)
	if strings.HasPrefix(bearer, contract.PATPrefix) {
		return s.verifyPAT(ctx, bearer, strings.TrimSpace(req.FriendOfOwner))
	}

	if s.cfg.Auth == nil {
		return resolvedAuth{Identity: auth.Identity{Authenticated: false}}, nil
	}
	ident, err := s.cfg.Auth.Verify(ctx, req)
	if err != nil {
		return resolvedAuth{}, err
	}
	var method contract.AuthMethod
	if ident.Authenticated {
		if bearer != "" {
			method = contract.AuthMethodBearer
		} else if strings.TrimSpace(req.CookieHeader) != "" {
			method = contract.AuthMethodSession
		}
	}
	return resolvedAuth{
		Identity:   ident,
		AuthMethod: method,
	}, nil
}

func (s *Server) verifyFriendAccess(ctx context.Context, userID, ownerID string) (bool, error) {
	if ownerID == "" || userID == "" {
		return false, nil
	}
	if userID == ownerID {
		return true, nil
	}
	if s.cfg.Auth == nil {
		return false, nil
	}
	friendIdent, err := s.cfg.Auth.Verify(ctx, auth.VerifyRequest{
		UserID:        userID,
		FriendOfOwner: ownerID,
	})
	if err != nil {
		return false, err
	}
	return friendIdent.Authenticated && friendIdent.IsFriend, nil
}

func (s *Server) verifyPAT(ctx context.Context, rawToken, friendOfOwner string) (resolvedAuth, error) {
	if s.cfg.Store == nil {
		return resolvedAuth{Identity: auth.Identity{Authenticated: false}}, nil
	}
	tokenHash := hashPAT(rawToken)
	rec, err := s.cfg.Store.GetAPITokenByHash(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return resolvedAuth{Identity: auth.Identity{Authenticated: false}}, nil
		}
		return resolvedAuth{}, fmt.Errorf("lookup api token: %w", err)
	}
	if rec.Token.RevokedAt != nil {
		return resolvedAuth{Identity: auth.Identity{Authenticated: false}}, nil
	}

	_ = s.cfg.Store.TouchAPITokenLastUsed(ctx, rec.Token.ID, time.Now().UTC())

	ident := auth.Identity{
		Authenticated: true,
		UserID:        rec.Token.UserID,
		DisplayName:   rec.Token.DisplayName,
	}
	if friendOfOwner != "" {
		isFriend, err := s.verifyFriendAccess(ctx, ident.UserID, friendOfOwner)
		if err != nil {
			return resolvedAuth{}, err
		}
		ident.IsFriend = isFriend
	}

	return resolvedAuth{
		Identity:   ident,
		AuthMethod: contract.AuthMethodPAT,
		TokenID:    rec.Token.ID,
		TokenLabel: rec.Token.Label,
	}, nil
}

func generatePAT() (rawToken, prefix, hashHex string, err error) {
	buf := make([]byte, patRandomBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate random PAT: %w", err)
	}
	rawToken = contract.PATPrefix + hex.EncodeToString(buf)
	prefix = rawToken[:patPrefixLen]
	hashHex = hashPAT(rawToken)
	return rawToken, prefix, hashHex, nil
}

func hashPAT(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

func normalizeTokenLabel(raw, fallback string) (string, error) {
	label := strings.TrimSpace(raw)
	if label == "" {
		label = fallback
	}
	if len(label) > maxTokenLabel {
		return "", fmt.Errorf("label must be at most %d characters", maxTokenLabel)
	}
	return label, nil
}

func (s *Server) handleWhoAmI(w http.ResponseWriter, r *http.Request) {
	resolved, err := s.verifyIdentityWithMeta(r.Context(), auth.ExtractVerifyRequest(r, ""))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}
	if !resolved.Identity.Authenticated || resolved.Identity.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	writeJSON(w, http.StatusOK, contract.WhoAmIResponse{
		Authenticated: true,
		UserID:        resolved.Identity.UserID,
		DisplayName:   resolved.Identity.DisplayName,
		AuthMethod:    resolved.AuthMethod,
		TokenID:       resolved.TokenID,
		TokenLabel:    resolved.TokenLabel,
	})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	ident, ok := s.requireAuthenticatedVisitor(w, r)
	if !ok {
		return
	}

	var req contract.CreateTokenRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}
	label, err := normalizeTokenLabel(req.Label, "Personal API Key")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_label", err.Error())
		return
	}

	rawToken, prefix, hashHex, err := generatePAT()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "token_generation_failed", "failed to generate api key")
		return
	}

	rec, err := s.cfg.Store.CreateAPIToken(r.Context(), store.APITokenRecord{
		Token: contract.APIToken{
			ID:          "tok_" + uuid.NewString(),
			UserID:      ident.UserID,
			DisplayName: ident.DisplayName,
			Label:       label,
			TokenPrefix: prefix,
			CreatedAt:   time.Now().UTC(),
		},
		TokenHash: hashHex,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to create api key")
		return
	}

	writeJSON(w, http.StatusCreated, contract.CreateTokenResponse{
		APIToken: rec.Token,
		Token:    rawToken,
	})
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	ident, ok := s.requireAuthenticatedVisitor(w, r)
	if !ok {
		return
	}
	includeRevoked := strings.EqualFold(r.URL.Query().Get("include_revoked"), "true")
	tokens, err := s.cfg.Store.ListAPITokens(r.Context(), ident.UserID, includeRevoked)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to list api keys")
		return
	}
	if tokens == nil {
		tokens = []contract.APIToken{}
	}
	writeJSON(w, http.StatusOK, contract.ListTokensResponse{Tokens: tokens})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	ident, ok := s.requireAuthenticatedVisitor(w, r)
	if !ok {
		return
	}
	tokenID := strings.TrimSpace(r.PathValue("id"))
	rec, err := s.cfg.Store.GetAPITokenByID(r.Context(), tokenID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "api key not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load api key")
		return
	}
	if rec.Token.UserID != ident.UserID {
		writeError(w, http.StatusForbidden, "forbidden", "only the key owner can revoke this api key")
		return
	}
	if err := s.cfg.Store.RevokeAPIToken(r.Context(), rec.Token.ID, time.Now().UTC()); err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to revoke api key")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) controlPlaneBaseURL(r *http.Request) string {
	if base := s.requestHostBaseURL(r); base != "" {
		return base
	}
	if base := strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/"); base != "" {
		return base
	}
	if s.publicPort != "" {
		return fmt.Sprintf("%s://localhost:%s", s.cfg.Scheme, s.publicPort)
	}
	return fmt.Sprintf("%s://localhost", s.cfg.Scheme)
}

func generateDeviceCodes() (deviceCode, userCode string, err error) {
	devBuf := make([]byte, deviceCodeRandomBytes)
	if _, err := rand.Read(devBuf); err != nil {
		return "", "", fmt.Errorf("generate device code: %w", err)
	}
	userBuf := make([]byte, 8)
	if _, err := rand.Read(userBuf); err != nil {
		return "", "", fmt.Errorf("generate user code: %w", err)
	}
	chars := make([]byte, 8)
	for i, b := range userBuf {
		chars[i] = userCodeAlphabet[int(b)%len(userCodeAlphabet)]
	}
	return hex.EncodeToString(devBuf), string(chars[:4]) + "-" + string(chars[4:]), nil
}

func normalizeUserCode(raw string) string {
	cleaned := strings.ToUpper(strings.TrimSpace(raw))
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	if len(cleaned) == 8 {
		return cleaned[:4] + "-" + cleaned[4:]
	}
	return strings.ToUpper(strings.TrimSpace(raw))
}

func (s *Server) handleDeviceStart(w http.ResponseWriter, r *http.Request) {
	var req contract.DeviceStartRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}
	label, err := normalizeTokenLabel(req.Label, "")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_label", err.Error())
		return
	}

	now := time.Now().UTC()
	var created store.DeviceCodeRecord
	for attempt := 0; attempt < 3; attempt++ {
		devCode, userCode, genErr := generateDeviceCodes()
		if genErr != nil {
			writeError(w, http.StatusInternalServerError, "device_code_failed", "failed to generate device code")
			return
		}
		rec, storeErr := s.cfg.Store.CreateDeviceCode(r.Context(), store.DeviceCodeRecord{
			DeviceCode: devCode,
			UserCode:   userCode,
			Label:      label,
			Status:     contract.DeviceCodeStatusPending,
			ExpiresAt:  now.Add(deviceCodeTTL),
			CreatedAt:  now,
		})
		if storeErr == nil {
			created = rec
			err = nil
			break
		}
		err = storeErr
		if !errors.Is(storeErr, store.ErrConflict) {
			break
		}
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to create device authorization session")
		return
	}

	verifyURL := fmt.Sprintf("%s/cli-auth?code=%s", s.controlPlaneBaseURL(r), url.QueryEscape(created.UserCode))
	writeJSON(w, http.StatusOK, contract.DeviceStartResponse{
		DeviceCode:      created.DeviceCode,
		UserCode:        created.UserCode,
		VerificationURL: verifyURL,
		ExpiresIn:       int(deviceCodeTTL / time.Second),
		Interval:        devicePollIntervalSec,
	})
}

func (s *Server) handleDeviceApprove(w http.ResponseWriter, r *http.Request) {
	resolved, err := s.verifyIdentityWithMeta(r.Context(), auth.ExtractVerifyRequest(r, ""))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}
	if !resolved.Identity.Authenticated || resolved.Identity.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	if resolved.AuthMethod == contract.AuthMethodPAT {
		writeError(w, http.StatusForbidden, "pat_cannot_approve_device", "personal API keys cannot approve CLI device authorization; sign in via the Control Plane session")
		return
	}
	ident := resolved.Identity

	var req contract.DeviceApproveRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}
	userCode := normalizeUserCode(req.UserCode)
	if userCode == "" {
		writeError(w, http.StatusBadRequest, "invalid_user_code", "user_code is required")
		return
	}
	label, err := normalizeTokenLabel(req.Label, "")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_label", err.Error())
		return
	}

	rawToken, prefix, hashHex, err := generatePAT()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "token_generation_failed", "failed to generate api key")
		return
	}

	approved, err := s.cfg.Store.ApproveDeviceCode(r.Context(), userCode, store.DeviceApproval{
		UserID:      ident.UserID,
		DisplayName: ident.DisplayName,
		Label:       label,
		TokenID:     "tok_" + uuid.NewString(),
		TokenPrefix: prefix,
		TokenHash:   hashHex,
		RawToken:    rawToken,
		ApprovedAt:  time.Now().UTC(),
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", "verification code not found")
		case errors.Is(err, store.ErrExpired):
			writeError(w, http.StatusGone, "device_code_expired", "verification code has expired")
		case errors.Is(err, store.ErrConflict):
			writeError(w, http.StatusConflict, "already_used", "verification code has already been approved or consumed")
		default:
			writeError(w, http.StatusInternalServerError, "store_error", "failed to approve device authorization")
		}
		return
	}

	writeJSON(w, http.StatusOK, contract.DeviceApproveResponse{
		Status:      approved.Status,
		UserCode:    approved.UserCode,
		TokenID:     approved.TokenID,
		TokenPrefix: approved.TokenPrefix,
		Label:       approved.Label,
		UserID:      approved.UserID,
		DisplayName: approved.DisplayName,
	})
}

func (s *Server) handleDevicePoll(w http.ResponseWriter, r *http.Request) {
	var req contract.DevicePollRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}
	deviceCode := strings.TrimSpace(req.DeviceCode)
	if deviceCode == "" {
		writeError(w, http.StatusBadRequest, "invalid_device_code", "device_code is required")
		return
	}

	rec, plainToken, err := s.cfg.Store.ConsumeDeviceCode(r.Context(), deviceCode, time.Now().UTC())
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", "device code not found")
		case errors.Is(err, store.ErrExpired):
			writeJSON(w, http.StatusOK, contract.DevicePollResponse{
				Status: contract.DeviceCodeStatusExpired,
			})
		case errors.Is(err, store.ErrConflict):
			writeError(w, http.StatusGone, "device_code_consumed", "device code has already been consumed")
		default:
			writeError(w, http.StatusInternalServerError, "store_error", "failed to poll device authorization")
		}
		return
	}

	if rec.Status == contract.DeviceCodeStatusPending {
		writeJSON(w, http.StatusOK, contract.DevicePollResponse{
			Status:   contract.DeviceCodeStatusPending,
			Interval: devicePollIntervalSec,
		})
		return
	}

	writeJSON(w, http.StatusOK, contract.DevicePollResponse{
		Status:      contract.DeviceCodeStatusApproved,
		Token:       plainToken,
		TokenID:     rec.TokenID,
		TokenPrefix: rec.TokenPrefix,
		Label:       rec.Label,
		UserID:      rec.UserID,
		DisplayName: rec.DisplayName,
	})
}
