package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/gitrepo"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
	"github.com/google/uuid"
)

func (s *Server) registerGitAndReleaseRoutes() {
	s.api.HandleFunc("GET /git/{repo}/info/refs", s.handleGitInfoRefs)
	s.api.HandleFunc("POST /git/{repo}/git-upload-pack", s.handleGitUploadPack)
	s.api.HandleFunc("POST /git/{repo}/git-receive-pack", s.handleGitReceivePack)
	s.api.HandleFunc("GET /v1/apps/{id}/deployments/latest/logs", s.handleLatestDeploymentLogs)
	s.api.HandleFunc("GET /v1/apps/{id}/releases/{releaseID}/logs", s.handleReleaseLogs)
	s.api.HandleFunc("POST /v1/apps/{id}/rollback", s.handleRollbackArtifact)
	s.api.HandleFunc("POST /v1/apps/{id}/fork", s.handleForkArtifact)
}

func (s *Server) gitURL(r *http.Request, art contract.Artifact) string {
	if s.cfg.Git == nil {
		return ""
	}
	if base := strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/"); base != "" {
		return fmt.Sprintf("%s/git/%s.git", base, art.ID)
	}
	if r != nil && strings.TrimSpace(r.Host) != "" {
		scheme := s.cfg.Scheme
		if r.TLS != nil {
			scheme = "https"
		}
		return fmt.Sprintf("%s://%s/git/%s.git", scheme, r.Host, art.ID)
	}
	return fmt.Sprintf("%s://artifact.%s/git/%s.git", s.cfg.Scheme, s.cfg.Domain, art.ID)
}

func (s *Server) resolveGitArtifact(r *http.Request) (contract.Artifact, error) {
	ref := strings.TrimSpace(r.PathValue("repo"))
	ref = strings.TrimSuffix(ref, ".git")
	if ref == "" {
		return contract.Artifact{}, store.ErrNotFound
	}
	art, err := s.cfg.Store.GetArtifactByID(r.Context(), ref)
	if err == nil {
		return art, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return contract.Artifact{}, err
	}
	return s.cfg.Store.GetArtifactBySlug(r.Context(), ref)
}

// extractGitVerifyRequest extracts credentials from HTTP Basic Auth
// (x-access-token:<token>, <user>:<token>, or <token> with empty password),
// falling back to Authorization: Bearer and Cookie headers.
func extractGitVerifyRequest(r *http.Request, friendOfOwner string) auth.VerifyRequest {
	req := auth.ExtractVerifyRequest(r, friendOfOwner)
	if req.BearerToken != "" {
		return req
	}
	if user, pass, ok := r.BasicAuth(); ok {
		if strings.TrimSpace(pass) != "" {
			req.BearerToken = strings.TrimSpace(pass)
		} else if strings.TrimSpace(user) != "" {
			req.BearerToken = strings.TrimSpace(user)
		}
	}
	return req
}

func writeGitUnauthorized(w http.ResponseWriter, msg string) {
	w.Header().Set("WWW-Authenticate", `Basic realm="catsco-artifacts"`)
	http.Error(w, msg, http.StatusUnauthorized)
}

func (s *Server) authorizeGitRequest(w http.ResponseWriter, r *http.Request, art contract.Artifact, writeOp bool) bool {
	ident, err := s.cfg.Auth.Verify(r.Context(), extractGitVerifyRequest(r, art.OwnerID))
	if err != nil {
		http.Error(w, "failed to verify identity", http.StatusBadGateway)
		return false
	}
	if writeOp {
		if !ident.Authenticated || ident.UserID == "" {
			writeGitUnauthorized(w, "authentication required")
			return false
		}
		if ident.UserID != art.OwnerID {
			http.Error(w, "only the artifact owner can push to this repository", http.StatusForbidden)
			return false
		}
		return true
	}

	allowed, status, reason := evaluateAccess(art, ident)
	if !allowed {
		if status == http.StatusUnauthorized {
			writeGitUnauthorized(w, reason)
			return false
		}
		http.Error(w, reason, status)
		return false
	}
	return true
}

func (s *Server) handleGitInfoRefs(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Git == nil {
		http.Error(w, "git hosting is not enabled", http.StatusNotFound)
		return
	}
	service := strings.TrimSpace(r.URL.Query().Get("service"))
	if service != "git-upload-pack" && service != "git-receive-pack" {
		http.Error(w, "smart git HTTP service query parameter required", http.StatusForbidden)
		return
	}

	art, err := s.resolveGitArtifact(r)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "repository not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to resolve repository", http.StatusInternalServerError)
		return
	}

	if !s.authorizeGitRequest(w, r, art, service == "git-receive-pack") {
		return
	}
	s.cfg.Git.ServeInfoRefs(w, r, art.ID, service)
}

func (s *Server) handleGitUploadPack(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Git == nil {
		http.Error(w, "git hosting is not enabled", http.StatusNotFound)
		return
	}
	art, err := s.resolveGitArtifact(r)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "repository not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to resolve repository", http.StatusInternalServerError)
		return
	}
	if !s.authorizeGitRequest(w, r, art, false) {
		return
	}
	s.cfg.Git.ServeUploadPack(w, r, art.ID)
}

func (s *Server) handleGitReceivePack(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Git == nil {
		http.Error(w, "git hosting is not enabled", http.StatusNotFound)
		return
	}
	art, err := s.resolveGitArtifact(r)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "repository not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to resolve repository", http.StatusInternalServerError)
		return
	}
	if !s.authorizeGitRequest(w, r, art, true) {
		return
	}

	s.cfg.Git.ServeReceivePack(w, r, art.ID, func(ctx context.Context, ev gitrepo.PushEvent) error {
		if s.cfg.Pipeline == nil {
			return nil
		}
		_, _, deployErr := s.cfg.Pipeline.DeployCommit(ctx, art.ID, ev.CommitSHA, func(destDir string) error {
			return s.cfg.Git.ExtractCommit(ctx, art.ID, ev.CommitSHA, destDir)
		})
		return deployErr
	})
}

func (s *Server) requireOwnerArtifact(w http.ResponseWriter, r *http.Request, forbiddenMsg string) (contract.Artifact, auth.Identity, bool) {
	ident, err := s.cfg.Auth.Verify(r.Context(), auth.ExtractVerifyRequest(r, ""))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return contract.Artifact{}, auth.Identity{}, false
	}
	if !ident.Authenticated || ident.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return contract.Artifact{}, auth.Identity{}, false
	}

	art, err := s.cfg.Store.GetArtifactByID(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "artifact not found")
			return contract.Artifact{}, auth.Identity{}, false
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load artifact")
		return contract.Artifact{}, auth.Identity{}, false
	}
	if art.OwnerID != ident.UserID {
		writeError(w, http.StatusForbidden, "forbidden", forbiddenMsg)
		return contract.Artifact{}, auth.Identity{}, false
	}
	return art, ident, true
}

func toReleaseLogsResponse(rel contract.Release) contract.ReleaseLogsResponse {
	return contract.ReleaseLogsResponse{
		ArtifactID:   rel.ArtifactID,
		ReleaseID:    rel.ID,
		Version:      rel.Version,
		CommitSHA:    rel.CommitSHA,
		Mode:         rel.Mode,
		Status:       rel.Status,
		BuildLog:     rel.BuildLog,
		ErrorMessage: rel.ErrorMessage,
		CreatedAt:    rel.CreatedAt,
	}
}

func (s *Server) handleLatestDeploymentLogs(w http.ResponseWriter, r *http.Request) {
	art, _, ok := s.requireOwnerArtifact(w, r, "only the artifact owner can inspect deployment logs")
	if !ok {
		return
	}
	rels, err := s.cfg.Store.ListReleases(r.Context(), art.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load releases")
		return
	}
	if len(rels) == 0 {
		writeError(w, http.StatusNotFound, "no_releases", "artifact has no releases yet")
		return
	}
	writeJSON(w, http.StatusOK, toReleaseLogsResponse(rels[0]))
}

func (s *Server) handleReleaseLogs(w http.ResponseWriter, r *http.Request) {
	art, _, ok := s.requireOwnerArtifact(w, r, "only the artifact owner can inspect release logs")
	if !ok {
		return
	}
	rel, err := s.cfg.Store.GetRelease(r.Context(), art.ID, r.PathValue("releaseID"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "release_not_found", "release not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load release")
		return
	}
	writeJSON(w, http.StatusOK, toReleaseLogsResponse(rel))
}

func (s *Server) handleRollbackArtifact(w http.ResponseWriter, r *http.Request) {
	art, _, ok := s.requireOwnerArtifact(w, r, "only the artifact owner can roll back releases")
	if !ok {
		return
	}

	var req contract.RollbackRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}

	updatedArt, rel, err := s.cfg.Pipeline.Rollback(r.Context(), art.ID, req.ReleaseID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "release_not_found", "release not found")
			return
		}
		var valErr *release.ValidationError
		if errors.As(err, &valErr) {
			writeJSON(w, http.StatusUnprocessableEntity, contract.ErrorResponse{
				Error:     valErr.Message,
				Code:      "invalid_rollback_target",
				ReleaseID: valErr.ReleaseID,
				BuildLog:  valErr.BuildLog,
			})
			return
		}
		var rtErr *release.RuntimeError
		if errors.As(err, &rtErr) {
			writeJSON(w, http.StatusBadGateway, contract.ErrorResponse{
				Error:     rtErr.Message,
				Code:      "runtime_failed",
				ReleaseID: rtErr.ReleaseID,
				BuildLog:  rtErr.BuildLog,
			})
			return
		}
		writeError(w, http.StatusInternalServerError, "rollback_failed", err.Error())
		return
	}

	writeJSON(w, http.StatusOK, contract.RollbackResponse{
		Artifact: s.decorateArtifact(r, updatedArt),
		Release:  rel,
	})
}

func decodeOptionalJSON(r io.Reader, dst any) error {
	if r == nil {
		return nil
	}
	err := json.NewDecoder(r).Decode(dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (s *Server) handleForkArtifact(w http.ResponseWriter, r *http.Request) {
	ident, err := s.cfg.Auth.Verify(r.Context(), auth.ExtractVerifyRequest(r, ""))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}
	if !ident.Authenticated || ident.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	src, err := s.cfg.Store.GetArtifactByID(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "artifact not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load artifact")
		return
	}
	if src.Visibility != contract.VisibilityPublic {
		writeError(w, http.StatusForbidden, "fork_not_allowed", "only public artifacts can be forked")
		return
	}

	var req contract.ForkArtifactRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}

	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		slug = generateForkSlug(src.Slug)
	}
	if err := contract.ValidateSlug(slug); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_slug", err.Error())
		return
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = src.Title
	}
	description := strings.TrimSpace(req.Description)
	if description == "" {
		description = src.Description
	}
	visibility := req.Visibility
	if visibility == "" {
		visibility = contract.VisibilityPrivate
	}
	if err := visibility.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_visibility", err.Error())
		return
	}

	forked, err := s.cfg.Store.CreateArtifact(r.Context(), contract.Artifact{
		ID:           "art_" + uuid.NewString(),
		Slug:         slug,
		Title:        title,
		Description:  description,
		OwnerID:      ident.UserID,
		Visibility:   visibility,
		ForkedFromID: src.ID,
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, http.StatusConflict, "slug_taken", fmt.Sprintf("slug %q is already in use", slug))
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to create forked artifact")
		return
	}

	if s.cfg.Git != nil {
		if err := s.cfg.Git.ForkRepo(r.Context(), src.ID, forked.ID); err != nil {
			_ = s.cfg.Store.DeleteArtifact(r.Context(), forked.ID)
			writeError(w, http.StatusInternalServerError, "git_error", "failed to clone source repository")
			return
		}

		// If the source Artifact has a published live Release, build an initial
		// isolated Release for the fork without copying /data or Session Grants.
		if src.LiveReleaseID != "" && s.cfg.Pipeline != nil {
			var commitSHA string
			if srcRel, relErr := s.cfg.Store.GetRelease(r.Context(), src.ID, src.LiveReleaseID); relErr == nil && srcRel.CommitSHA != "" {
				commitSHA = srcRel.CommitSHA
			} else {
				commitSHA, _ = s.cfg.Git.HeadCommit(r.Context(), forked.ID)
			}
			if commitSHA != "" {
				if deployedArt, _, deployErr := s.cfg.Pipeline.DeployCommit(r.Context(), forked.ID, commitSHA, func(destDir string) error {
					return s.cfg.Git.ExtractCommit(r.Context(), forked.ID, commitSHA, destDir)
				}); deployErr == nil {
					forked = deployedArt
				}
			}
		}
	}

	writeJSON(w, http.StatusCreated, s.decorateArtifact(r, forked))
}

func generateForkSlug(srcSlug string) string {
	suffix := "-fork-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:6]
	maxBase := 63 - len(suffix)
	base := srcSlug
	if len(base) > maxBase {
		base = strings.TrimRight(base[:maxBase], "-")
	}
	if base == "" {
		base = "app"
	}
	return base + suffix
}
