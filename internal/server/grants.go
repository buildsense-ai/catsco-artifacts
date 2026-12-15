package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/grants"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
	"github.com/google/uuid"
)

func (s *Server) registerGrantAndPlatformRoutes() {
	// Canonical Session Grant management API (shared by standalone UI and CatsCompany).
	s.api.HandleFunc("POST /v1/apps/{id}/grants", s.handleCreateOrUpdateGrant)
	s.api.HandleFunc("GET /v1/apps/{id}/grants", s.handleListAppGrants)
	s.api.HandleFunc("GET /v1/grants", s.handleListUserGrants)
	s.api.HandleFunc("PATCH /v1/grants/{grantID}", s.handleUpdateGrant)
	s.api.HandleFunc("PATCH /v1/apps/{id}/grants/{grantID}", s.handleUpdateGrant)
	s.api.HandleFunc("DELETE /v1/grants/{grantID}", s.handleDeleteGrant)
	s.api.HandleFunc("DELETE /v1/apps/{id}/grants/{grantID}", s.handleDeleteGrant)

	// In-container PLATFORM_API_URL endpoints:
	// 1. Path-authenticated per-Artifact routes (zero extra headers required by Artifact code)
	s.api.HandleFunc("POST /v1/platform/{artifactID}/{token}/sessions/create", s.handlePlatformCreateSession)
	s.api.HandleFunc("POST /v1/platform/{artifactID}/{token}/sessions/inject", s.handlePlatformInjectMessage)
	// 2. Bearer PLATFORM_API_TOKEN authenticated routes
	s.api.HandleFunc("POST /v1/platform/sessions/create", s.handlePlatformCreateSession)
	s.api.HandleFunc("POST /v1/platform/sessions/inject", s.handlePlatformInjectMessage)
	s.api.HandleFunc("POST /sessions/create", s.handlePlatformCreateSession)
	s.api.HandleFunc("POST /sessions/inject", s.handlePlatformInjectMessage)

	// Local dev simulated ChatHub inbox read/clear endpoints (only exposed when DevInbox is configured).
	if s.cfg.DevInbox != nil {
		s.api.HandleFunc("GET /v1/dev/inbox", s.handleGetDevInbox)
		s.api.HandleFunc("DELETE /v1/dev/inbox", s.handleClearDevInbox)
	}
}

func (s *Server) handleCreateOrUpdateGrant(w http.ResponseWriter, r *http.Request) {
	art, err := s.cfg.Store.GetArtifactByID(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "artifact not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load artifact")
		return
	}

	ident, err := s.cfg.Auth.Verify(r.Context(), auth.ExtractVerifyRequest(r, art.OwnerID))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}
	if !ident.Authenticated || ident.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	if allowed, status, reason := evaluateAccess(art, ident); !allowed {
		writeError(w, status, "access_denied", reason)
		return
	}

	var req contract.CreateSessionGrantRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}

	if reqUser := strings.TrimSpace(req.UserID); reqUser != "" && reqUser != ident.UserID {
		writeError(w, http.StatusForbidden, "forbidden", "cannot create a session grant for another visitor")
		return
	}

	grantToken := strings.TrimSpace(req.GrantToken)
	if grantToken == "" {
		writeError(w, http.StatusBadRequest, "invalid_grant_token", "grant_token is required")
		return
	}

	status := req.Status
	if status == "" {
		status = contract.GrantStatusActive
	}
	if err := status.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_status", err.Error())
		return
	}

	allowCreate := true
	if req.AllowCreateSession != nil {
		allowCreate = *req.AllowCreateSession
	}

	burstLimit := contract.DefaultGrantBurstLimit
	if req.BurstLimit != nil {
		if *req.BurstLimit < 1 {
			writeError(w, http.StatusBadRequest, "invalid_limit", "burst_limit must be at least 1")
			return
		}
		burstLimit = *req.BurstLimit
	}

	hourlyLimit := contract.DefaultGrantHourlyLimit
	if req.HourlyLimit != nil {
		if *req.HourlyLimit < 1 {
			writeError(w, http.StatusBadRequest, "invalid_limit", "hourly_limit must be at least 1")
			return
		}
		hourlyLimit = *req.HourlyLimit
	}

	dailyLimit := contract.DefaultGrantDailyLimit
	if req.DailyLimit != nil {
		if *req.DailyLimit < 1 {
			writeError(w, http.StatusBadRequest, "invalid_limit", "daily_limit must be at least 1")
			return
		}
		dailyLimit = *req.DailyLimit
	}

	rec, created, err := s.cfg.Store.UpsertSessionGrant(r.Context(), store.SessionGrantRecord{
		Grant: contract.SessionGrant{
			ID:                 "grt_" + uuid.NewString(),
			ArtifactID:         art.ID,
			UserID:             ident.UserID,
			Status:             status,
			TargetSessionID:    strings.TrimSpace(req.TargetSessionID),
			HarnessLabel:       strings.TrimSpace(req.HarnessLabel),
			AllowCreateSession: allowCreate,
			BurstLimit:         burstLimit,
			HourlyLimit:        hourlyLimit,
			DailyLimit:         dailyLimit,
		},
		GrantToken: grantToken,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to store session grant")
		return
	}

	httpStatus := http.StatusOK
	if created {
		httpStatus = http.StatusCreated
	}
	writeJSON(w, httpStatus, rec.Grant)
}

func (s *Server) handleListAppGrants(w http.ResponseWriter, r *http.Request) {
	ident, err := s.cfg.Auth.Verify(r.Context(), auth.ExtractVerifyRequest(r, ""))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}
	if !ident.Authenticated || ident.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	art, err := s.cfg.Store.GetArtifactByID(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "artifact not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load artifact")
		return
	}

	recs, err := s.cfg.Store.ListSessionGrants(r.Context(), store.GrantFilter{
		ArtifactID: art.ID,
		UserID:     ident.UserID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to list session grants")
		return
	}

	out := make([]contract.SessionGrant, 0, len(recs))
	for _, rec := range recs {
		out = append(out, rec.Grant)
	}
	writeJSON(w, http.StatusOK, contract.ListSessionGrantsResponse{Grants: out})
}

func (s *Server) handleListUserGrants(w http.ResponseWriter, r *http.Request) {
	ident, err := s.cfg.Auth.Verify(r.Context(), auth.ExtractVerifyRequest(r, ""))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}
	if !ident.Authenticated || ident.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	recs, err := s.cfg.Store.ListSessionGrants(r.Context(), store.GrantFilter{
		ArtifactID: strings.TrimSpace(r.URL.Query().Get("artifact_id")),
		UserID:     ident.UserID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to list session grants")
		return
	}

	out := make([]contract.SessionGrant, 0, len(recs))
	for _, rec := range recs {
		out = append(out, rec.Grant)
	}
	writeJSON(w, http.StatusOK, contract.ListSessionGrantsResponse{Grants: out})
}

func (s *Server) handleUpdateGrant(w http.ResponseWriter, r *http.Request) {
	ident, err := s.cfg.Auth.Verify(r.Context(), auth.ExtractVerifyRequest(r, ""))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}
	if !ident.Authenticated || ident.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	rec, err := s.cfg.Store.GetSessionGrantByID(r.Context(), r.PathValue("grantID"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "session grant not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load session grant")
		return
	}

	if appID := strings.TrimSpace(r.PathValue("id")); appID != "" && rec.Grant.ArtifactID != appID {
		writeError(w, http.StatusNotFound, "not_found", "session grant not found for this artifact")
		return
	}
	if rec.Grant.UserID != ident.UserID {
		writeError(w, http.StatusForbidden, "forbidden", "only the granting visitor can modify this session grant")
		return
	}

	var req contract.UpdateSessionGrantRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}

	if req.Status != nil {
		if err := req.Status.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_status", err.Error())
			return
		}
		rec.Grant.Status = *req.Status
	}
	if req.TargetSessionID != nil {
		rec.Grant.TargetSessionID = strings.TrimSpace(*req.TargetSessionID)
	}
	if req.HarnessLabel != nil {
		rec.Grant.HarnessLabel = strings.TrimSpace(*req.HarnessLabel)
	}
	if req.AllowCreateSession != nil {
		rec.Grant.AllowCreateSession = *req.AllowCreateSession
	}
	if req.BurstLimit != nil {
		if *req.BurstLimit < 1 {
			writeError(w, http.StatusBadRequest, "invalid_limit", "burst_limit must be at least 1")
			return
		}
		rec.Grant.BurstLimit = *req.BurstLimit
	}
	if req.HourlyLimit != nil {
		if *req.HourlyLimit < 1 {
			writeError(w, http.StatusBadRequest, "invalid_limit", "hourly_limit must be at least 1")
			return
		}
		rec.Grant.HourlyLimit = *req.HourlyLimit
	}
	if req.DailyLimit != nil {
		if *req.DailyLimit < 1 {
			writeError(w, http.StatusBadRequest, "invalid_limit", "daily_limit must be at least 1")
			return
		}
		rec.Grant.DailyLimit = *req.DailyLimit
	}

	// Preserve existing encrypted grant token in SQLite untouched.
	rec.GrantToken = ""
	updated, err := s.cfg.Store.UpdateSessionGrant(r.Context(), rec)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to update session grant")
		return
	}
	writeJSON(w, http.StatusOK, updated.Grant)
}

func (s *Server) handleDeleteGrant(w http.ResponseWriter, r *http.Request) {
	ident, err := s.cfg.Auth.Verify(r.Context(), auth.ExtractVerifyRequest(r, ""))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}
	if !ident.Authenticated || ident.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	rec, err := s.cfg.Store.GetSessionGrantByID(r.Context(), r.PathValue("grantID"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "session grant not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load session grant")
		return
	}

	if appID := strings.TrimSpace(r.PathValue("id")); appID != "" && rec.Grant.ArtifactID != appID {
		writeError(w, http.StatusNotFound, "not_found", "session grant not found for this artifact")
		return
	}
	if rec.Grant.UserID != ident.UserID {
		writeError(w, http.StatusForbidden, "forbidden", "only the granting visitor can delete this session grant")
		return
	}

	if err := s.cfg.Store.DeleteSessionGrant(r.Context(), rec.Grant.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to delete session grant")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) authenticatePlatformArtifact(r *http.Request) (string, bool) {
	if s.grants == nil {
		return "", false
	}
	if pathArtifactID := strings.TrimSpace(r.PathValue("artifactID")); pathArtifactID != "" {
		sig := strings.TrimSpace(r.PathValue("token"))
		if s.grants.VerifyPlatformPath(pathArtifactID, sig) {
			return pathArtifactID, true
		}
		return "", false
	}

	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHeader) > 7 && strings.EqualFold(authHeader[:7], "Bearer ") {
		return s.grants.VerifyPlatformBearer(authHeader[7:])
	}
	return "", false
}

func (s *Server) handlePlatformCreateSession(w http.ResponseWriter, r *http.Request) {
	artifactID, ok := s.authenticatePlatformArtifact(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "invalid_platform_token", "valid per-artifact platform authentication is required")
		return
	}

	var req contract.PlatformCreateSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}
	if bodyArtID := strings.TrimSpace(req.ArtifactID); bodyArtID != "" && bodyArtID != artifactID {
		writeError(w, http.StatusForbidden, "artifact_mismatch", "request artifact_id does not match authenticated artifact")
		return
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}

	art, err := s.cfg.Store.GetArtifactByID(r.Context(), artifactID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "artifact not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load artifact")
		return
	}

	resp, pErr := s.grants.CreateSession(r.Context(), art.ID, art.Slug, req)
	if pErr != nil {
		writePlatformError(w, pErr)
		return
	}

	status := http.StatusCreated
	if resp.Deduplicated {
		status = http.StatusOK
	}
	writeJSON(w, status, resp)
}

func (s *Server) handlePlatformInjectMessage(w http.ResponseWriter, r *http.Request) {
	artifactID, ok := s.authenticatePlatformArtifact(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "invalid_platform_token", "valid per-artifact platform authentication is required")
		return
	}

	var req contract.PlatformInjectMessageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}
	if bodyArtID := strings.TrimSpace(req.ArtifactID); bodyArtID != "" && bodyArtID != artifactID {
		writeError(w, http.StatusForbidden, "artifact_mismatch", "request artifact_id does not match authenticated artifact")
		return
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}

	art, err := s.cfg.Store.GetArtifactByID(r.Context(), artifactID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "artifact not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load artifact")
		return
	}

	resp, pErr := s.grants.InjectMessage(r.Context(), art.ID, art.Slug, req)
	if pErr != nil {
		writePlatformError(w, pErr)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetDevInbox(w http.ResponseWriter, r *http.Request) {
	artifactID := strings.TrimSpace(r.URL.Query().Get("artifact_id"))
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	writeJSON(w, http.StatusOK, s.cfg.DevInbox.Snapshot(artifactID, userID))
}

func (s *Server) handleClearDevInbox(w http.ResponseWriter, _ *http.Request) {
	s.cfg.DevInbox.Clear()
	w.WriteHeader(http.StatusNoContent)
}

func writePlatformError(w http.ResponseWriter, pErr *grants.PlatformError) {
	if pErr.RetryAfterSeconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(pErr.RetryAfterSeconds))
	}
	writeJSON(w, pErr.Status, contract.ErrorResponse{
		Error:             pErr.Message,
		Code:              pErr.Code,
		GrantURL:          pErr.GrantURL,
		RetryAfterSeconds: pErr.RetryAfterSeconds,
	})
}
