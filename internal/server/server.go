package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/chathub"
	"github.com/buildsense-ai/catsco-artifacts/internal/gitrepo"
	"github.com/buildsense-ai/catsco-artifacts/internal/grants"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
	"github.com/buildsense-ai/catsco-artifacts/templates"
	"github.com/google/uuid"
)

// Config configures the Artifact control-plane and edge-gateway HTTP server.
type Config struct {
	Store         store.Store
	Auth          auth.Verifier
	Pipeline      *release.Pipeline
	Driver        runtime.Driver
	Git           *gitrepo.Manager
	Grants        *grants.Service
	DevInbox      *chathub.DevInboxClient
	Domain        string           // e.g. "localhost" or "catsco.ai" -> <slug>.artifact.<domain>
	AppDomain     string           // optional independent Artifact domain suffix, e.g. "app.catsco.fun" -> <slug>.app.catsco.fun
	Scheme        string           // "http" or "https"
	PublicPort    string           // optional public port (e.g. "18080"); derived from PublicBaseURL when omitted
	PublicBaseURL string           // optional base URL for control-plane / Git Smart HTTP URLs
	HandoffSecret          string           // shared HMAC secret for cross-domain handoff_code and catsco_app_session cookies
	HandoffURL             string           // optional upstream handoff URL for unauthenticated browser visits to private/friends Artifacts
	CLIDownloadsDir        string           // optional directory served read-only under GET /dl/{filename}
	UIBridgeEnabled        bool             // enable edge-gateway /__artifact/ui-bridge.js hosting and HTML injection (requires non-empty UIBridgeAllowedOrigins)
	UIBridgeAllowedOrigins []string         // exact allowed host parent origins (http(s)://host[:port]) for UI Bridge postMessage handshake
	Now                    func() time.Time // optional clock override for deterministic testing
}

// Server serves both the control-plane API and hosted Artifact subdomain traffic.
type Server struct {
	cfg             Config
	grants          *grants.Service
	handoff         *auth.HandoffCodec
	subdomainSuffix string
	publicPort      string
	uiBridgeScript  []byte
	api             *http.ServeMux
}

// New builds an http.Handler for the Artifact platform.
func New(cfg Config) *Server {
	if strings.TrimSpace(cfg.Domain) == "" {
		cfg.Domain = "localhost"
	}
	cfg.Domain = strings.ToLower(strings.Trim(strings.TrimSpace(cfg.Domain), "."))
	cfg.AppDomain = strings.ToLower(strings.Trim(strings.TrimSpace(cfg.AppDomain), "."))
	cfg.HandoffSecret = strings.TrimSpace(cfg.HandoffSecret)
	cfg.HandoffURL = strings.TrimSpace(cfg.HandoffURL)
	cfg.CLIDownloadsDir = strings.TrimSpace(cfg.CLIDownloadsDir)
	cfg.UIBridgeAllowedOrigins = sanitizeUIBridgeAllowedOrigins(cfg.UIBridgeAllowedOrigins)
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if strings.TrimSpace(cfg.Scheme) == "" {
		cfg.Scheme = "https"
	}

	subdomainSuffix := ".artifact." + cfg.Domain
	if cfg.AppDomain != "" {
		subdomainSuffix = "." + cfg.AppDomain
	}

	publicPort := derivePublicPort(cfg.Scheme, cfg.PublicPort, cfg.PublicBaseURL)

	grantSvc := cfg.Grants
	if grantSvc == nil && cfg.Store != nil {
		var (
			hub          chathub.Client
			grantBaseURL string
		)
		if cfg.DevInbox != nil {
			hub = cfg.DevInbox
			listenAddr := ""
			if publicPort != "" {
				listenAddr = ":" + publicPort
			}
			grantBaseURL = grants.ResolveGrantBaseURL("", "dev", cfg.PublicBaseURL, listenAddr, cfg.Scheme)
		}
		grantSvc = grants.NewService(grants.Config{
			Store:        cfg.Store,
			ChatHub:      hub,
			GrantBaseURL: grantBaseURL,
		})
	}

	var uiBridgeScript []byte
	if cfg.UIBridgeEnabled && len(cfg.UIBridgeAllowedOrigins) > 0 {
		uiBridgeScript = buildUIBridgeScript(cfg.UIBridgeAllowedOrigins)
	}

	s := &Server{
		cfg:             cfg,
		grants:          grantSvc,
		handoff:         auth.NewHandoffCodec(cfg.HandoffSecret, cfg.Now),
		subdomainSuffix: subdomainSuffix,
		publicPort:      publicPort,
		uiBridgeScript:  uiBridgeScript,
		api:             http.NewServeMux(),
	}
	if cfg.Pipeline != nil && cfg.Driver != nil {
		_ = cfg.Pipeline.RehydrateDynamicReleases(context.Background())
	}
	s.registerRoutes()
	return s
}

func (s *Server) registerRoutes() {
	s.api.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.api.HandleFunc("POST /v1/apps", s.handleCreateArtifact)
	s.api.HandleFunc("GET /v1/apps", s.handleListArtifacts)
	s.api.HandleFunc("GET /v1/apps/{id}", s.handleGetArtifact)
	s.api.HandleFunc("PATCH /v1/apps/{id}", s.handleUpdateArtifact)
	s.api.HandleFunc("DELETE /v1/apps/{id}", s.handleDeleteArtifact)
	s.api.HandleFunc("GET /v1/apps/{id}/access", s.handleAccessCheck)
	s.api.HandleFunc("POST /v1/apps/{id}/deploy", s.handleDeployArtifact)
	s.api.HandleFunc("GET /v1/apps/{id}/releases", s.handleListReleases)
	s.api.HandleFunc("GET /v1/apps/{id}/logs", s.handleGetLogs)
	s.registerGitAndReleaseRoutes()
	s.registerActionRoutes()
	s.registerGrantAndPlatformRoutes()
	s.registerTokenAndDeviceRoutes()
	s.registerHandoffRoutes()
	s.registerCLIDownloadRoutes()
	s.registerWebUIAndDevRoutes()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if slug, ok := s.extractArtifactSlug(r.Host); ok {
		s.serveArtifactSubdomain(w, r, slug)
		return
	}
	s.api.ServeHTTP(w, r)
}

func (s *Server) extractArtifactSlug(rawHost string) (string, bool) {
	host := strings.ToLower(strings.TrimSpace(rawHost))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(host, ".")
	if !strings.HasSuffix(host, s.subdomainSuffix) {
		return "", false
	}
	slug := strings.TrimSuffix(host, s.subdomainSuffix)
	if slug == "" || strings.Contains(slug, ".") {
		return "", false
	}
	if err := contract.ValidateSlug(slug); err != nil {
		return "", false
	}
	return slug, true
}

func derivePublicPort(scheme, explicitPort, publicBaseURL string) string {
	rawPort := strings.TrimPrefix(strings.TrimSpace(explicitPort), ":")
	if rawPort == "" && strings.TrimSpace(publicBaseURL) != "" {
		if u, err := url.Parse(strings.TrimSpace(publicBaseURL)); err == nil {
			rawPort = u.Port()
		}
	}
	if rawPort == "" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "http":
		if rawPort == "80" {
			return ""
		}
	case "https":
		if rawPort == "443" {
			return ""
		}
	}
	return rawPort
}

func (s *Server) artifactURL(slug string) string {
	host := slug + s.subdomainSuffix
	if s.publicPort != "" {
		return fmt.Sprintf("%s://%s:%s", s.cfg.Scheme, host, s.publicPort)
	}
	return fmt.Sprintf("%s://%s", s.cfg.Scheme, host)
}

func (s *Server) decorateArtifact(r *http.Request, art contract.Artifact) contract.Artifact {
	art.URL = s.artifactURL(art.Slug)
	art.GitURL = s.gitURL(r, art)
	return art
}

func (s *Server) handleCreateArtifact(w http.ResponseWriter, r *http.Request) {
	ident, err := s.verifyIdentity(r.Context(), auth.ExtractVerifyRequest(r, ""))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}
	if !ident.Authenticated || ident.UserID == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	var req contract.CreateArtifactRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}

	req.Slug = strings.TrimSpace(req.Slug)
	req.Title = strings.TrimSpace(req.Title)
	req.Description = strings.TrimSpace(req.Description)
	if err := contract.ValidateSlug(req.Slug); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_slug", err.Error())
		return
	}
	if req.Title == "" {
		req.Title = req.Slug
	}
	if req.Visibility == "" {
		req.Visibility = contract.VisibilityPrivate
	}
	if err := req.Visibility.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_visibility", err.Error())
		return
	}

	tpl := templates.Normalize(req.Template)
	if tpl != "" && !templates.IsValid(tpl) {
		writeError(w, http.StatusBadRequest, "invalid_template", fmt.Sprintf("invalid template %q: must be one of %s", req.Template, strings.Join(templates.Names(), ", ")))
		return
	}

	art, err := s.cfg.Store.CreateArtifact(r.Context(), contract.Artifact{
		ID:          "art_" + uuid.NewString(),
		Slug:        req.Slug,
		Title:       req.Title,
		Description: req.Description,
		OwnerID:     ident.UserID,
		Visibility:  req.Visibility,
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, http.StatusConflict, "slug_taken", fmt.Sprintf("slug %q is already in use", req.Slug))
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to create artifact")
		return
	}

	if s.cfg.Git != nil {
		if err := s.cfg.Git.InitRepo(r.Context(), art.ID); err != nil {
			_ = s.cfg.Store.DeleteArtifact(r.Context(), art.ID)
			writeError(w, http.StatusInternalServerError, "git_error", "failed to initialize artifact repository")
			return
		}
	}

	if tpl != "" {
		art, err = s.scaffoldInitialTemplate(r.Context(), art, tpl)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "template_scaffold_failed", err.Error())
			return
		}
	}

	writeJSON(w, http.StatusCreated, s.decorateArtifact(r, art))
}

func (s *Server) scaffoldInitialTemplate(ctx context.Context, art contract.Artifact, tpl string) (contract.Artifact, error) {
	if s.cfg.Pipeline != nil && (!templates.IsDynamic(tpl) || s.cfg.Driver != nil) {
		deployedArt, _, err := s.cfg.Pipeline.DeploySource(ctx, art.ID, func(destDir string) error {
			return templates.Materialize(tpl, destDir)
		})
		if err == nil {
			return deployedArt, nil
		}
		// If a dynamic template fails runtime boot, still leave the scaffolded
		// source committed in bare Git when possible so the owner can inspect
		// logs and iterate immediately.
		if s.cfg.Git != nil {
			_ = s.commitTemplateToGit(ctx, art.ID, tpl)
		}
		return art, err
	}

	if s.cfg.Git != nil {
		if err := s.commitTemplateToGit(ctx, art.ID, tpl); err != nil {
			return art, err
		}
	}
	return art, nil
}

func (s *Server) commitTemplateToGit(ctx context.Context, artifactID, tpl string) error {
	tmpDir, err := os.MkdirTemp("", "catsco-tpl-*")
	if err != nil {
		return fmt.Errorf("create temp template dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	if err := templates.Materialize(tpl, tmpDir); err != nil {
		return err
	}
	_, err = s.cfg.Git.CommitReleaseDir(ctx, artifactID, tmpDir, fmt.Sprintf("scaffold %s template", tpl))
	return err
}

func (s *Server) handleListArtifacts(w http.ResponseWriter, r *http.Request) {
	baseReq := auth.ExtractVerifyRequest(r, "")
	ident, err := s.verifyIdentity(r.Context(), baseReq)
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}

	var filter store.ListFilter
	if strings.EqualFold(r.URL.Query().Get("mine"), "true") {
		if !ident.Authenticated || ident.UserID == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required for mine=true")
			return
		}
		filter.OwnerID = ident.UserID
	}
	if vis := strings.TrimSpace(r.URL.Query().Get("visibility")); vis != "" {
		v := contract.Visibility(vis)
		if err := v.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_visibility", err.Error())
			return
		}
		filter.Visibility = v
	}

	all, err := s.cfg.Store.ListArtifacts(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to list artifacts")
		return
	}

	friendCache := make(map[string]bool)
	visible := make([]contract.Artifact, 0, len(all))
	for _, art := range all {
		viewer := ident
		if art.Visibility == contract.VisibilityFriends && ident.Authenticated && ident.UserID != art.OwnerID {
			isFriend, cached := friendCache[art.OwnerID]
			if !cached {
				fReq := baseReq
				fReq.FriendOfOwner = art.OwnerID
				fIdent, err := s.verifyIdentity(r.Context(), fReq)
				if err != nil {
					writeError(w, http.StatusBadGateway, "auth_error", "failed to verify friend access")
					return
				}
				isFriend = fIdent.Authenticated && fIdent.IsFriend
				friendCache[art.OwnerID] = isFriend
			}
			viewer.IsFriend = isFriend
		}
		if allowed, _, _ := evaluateAccess(art, viewer); allowed {
			visible = append(visible, s.decorateArtifact(r, art))
		}
	}

	writeJSON(w, http.StatusOK, contract.ListArtifactsResponse{Artifacts: visible})
}

func (s *Server) resolveArtifact(ctx context.Context, idOrSlug string) (contract.Artifact, error) {
	ref := strings.TrimSpace(idOrSlug)
	if ref == "" {
		return contract.Artifact{}, store.ErrNotFound
	}
	art, err := s.cfg.Store.GetArtifactByID(ctx, ref)
	if err == nil {
		return art, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return contract.Artifact{}, err
	}
	return s.cfg.Store.GetArtifactBySlug(ctx, ref)
}

func (s *Server) handleGetArtifact(w http.ResponseWriter, r *http.Request) {
	art, err := s.resolveArtifact(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "artifact not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load artifact")
		return
	}

	ident, err := s.verifyIdentity(r.Context(), auth.ExtractVerifyRequest(r, friendCheckOwner(art)))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}
	if allowed, status, reason := evaluateAccess(art, ident); !allowed {
		writeError(w, status, "access_denied", reason)
		return
	}
	writeJSON(w, http.StatusOK, s.decorateArtifact(r, art))
}

func (s *Server) handleUpdateArtifact(w http.ResponseWriter, r *http.Request) {
	art, _, ok := s.requireOwnerArtifact(w, r, "only the artifact owner can modify settings")
	if !ok {
		return
	}

	var req contract.UpdateArtifactRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body")
		return
	}
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if title == "" {
			writeError(w, http.StatusBadRequest, "invalid_title", "title cannot be empty")
			return
		}
		art.Title = title
	}
	if req.Description != nil {
		art.Description = strings.TrimSpace(*req.Description)
	}
	if req.Visibility != nil {
		if err := req.Visibility.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_visibility", err.Error())
			return
		}
		art.Visibility = *req.Visibility
	}
	if req.AlwaysOn != nil {
		art.AlwaysOn = *req.AlwaysOn
	}

	updated, err := s.cfg.Store.UpdateArtifact(r.Context(), art)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to update artifact")
		return
	}
	if req.AlwaysOn != nil {
		if lc, ok := s.cfg.Driver.(runtime.LifecycleController); ok {
			lc.SetAlwaysOn(updated.ID, updated.AlwaysOn)
		}
	}
	writeJSON(w, http.StatusOK, s.decorateArtifact(r, updated))
}

func (s *Server) handleDeleteArtifact(w http.ResponseWriter, r *http.Request) {
	art, _, ok := s.requireOwnerArtifact(w, r, "only the artifact owner can delete this artifact")
	if !ok {
		return
	}

	if err := s.cfg.Store.DeleteArtifact(r.Context(), art.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to delete artifact")
		return
	}
	if s.cfg.Driver != nil {
		_ = s.cfg.Driver.Stop(r.Context(), art.ID, "")
	}
	if s.cfg.Git != nil {
		_ = s.cfg.Git.DeleteRepo(r.Context(), art.ID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAccessCheck(w http.ResponseWriter, r *http.Request) {
	art, err := s.resolveArtifact(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "artifact not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load artifact")
		return
	}

	ident, err := s.verifyIdentity(r.Context(), auth.ExtractVerifyRequest(r, friendCheckOwner(art)))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return
	}

	allowed, status, reason := evaluateAccess(art, ident)
	if !allowed {
		writeJSON(w, status, contract.AccessCheckResponse{
			Allowed:       false,
			Authenticated: ident.Authenticated,
			VisitorUserID: ident.UserID,
			Reason:        reason,
		})
		return
	}

	var sessionInjection *contract.SessionInjectionHint
	if art.LiveReleaseID != "" {
		if rel, err := s.cfg.Store.GetRelease(r.Context(), art.ID, art.LiveReleaseID); err == nil && rel.ManifestJSON != "" {
			if manifest, err := contract.ParseManifest([]byte(rel.ManifestJSON)); err == nil {
				sessionInjection = manifest.SessionInjection
			}
		}
	}

	writeJSON(w, http.StatusOK, contract.AccessCheckResponse{
		Allowed:          true,
		AppID:            art.ID,
		Slug:             art.Slug,
		Title:            art.Title,
		URL:              s.artifactURL(art.Slug),
		Visibility:       art.Visibility,
		Mode:             art.Mode,
		IsOwner:          ident.Authenticated && ident.UserID == art.OwnerID,
		Authenticated:    ident.Authenticated,
		VisitorUserID:    ident.UserID,
		SessionInjection: sessionInjection,
	})
}

func (s *Server) handleDeployArtifact(w http.ResponseWriter, r *http.Request) {
	art, _, ok := s.requireOwnerArtifact(w, r, "only the artifact owner can deploy new releases")
	if !ok {
		return
	}

	archiveReader, cleanup, err := openDeployArchive(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_upload", err.Error())
		return
	}
	defer cleanup()

	updatedArt, rel, err := s.cfg.Pipeline.DeployArchive(r.Context(), art.ID, archiveReader)
	if err != nil {
		var valErr *release.ValidationError
		if errors.As(err, &valErr) {
			writeJSON(w, http.StatusUnprocessableEntity, contract.ErrorResponse{
				Error:     valErr.Message,
				Code:      "validation_failed",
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
		writeError(w, http.StatusInternalServerError, "deploy_failed", err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, contract.DeployResponse{
		Artifact: s.decorateArtifact(r, updatedArt),
		Release:  rel,
	})
}

func (s *Server) handleListReleases(w http.ResponseWriter, r *http.Request) {
	art, _, ok := s.requireOwnerArtifact(w, r, "only the artifact owner can inspect releases")
	if !ok {
		return
	}

	rels, err := s.cfg.Store.ListReleases(r.Context(), art.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to list releases")
		return
	}
	if rels == nil {
		rels = []contract.Release{}
	}
	writeJSON(w, http.StatusOK, contract.ListReleasesResponse{Releases: rels})
}

func (s *Server) handleGetLogs(w http.ResponseWriter, r *http.Request) {
	art, _, ok := s.requireOwnerArtifact(w, r, "only the artifact owner can inspect logs")
	if !ok {
		return
	}

	releaseID := strings.TrimSpace(r.URL.Query().Get("release_id"))
	var (
		rel     contract.Release
		haveRel bool
	)
	if releaseID != "" {
		loaded, err := s.cfg.Store.GetRelease(r.Context(), art.ID, releaseID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeError(w, http.StatusNotFound, "release_not_found", "release not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "store_error", "failed to load release")
			return
		}
		rel = loaded
		haveRel = true
	} else {
		// Always prefer the most recent Release so failed build/startup logs
		// are immediately visible even while an older Release remains live.
		if rels, err := s.cfg.Store.ListReleases(r.Context(), art.ID); err == nil && len(rels) > 0 {
			rel = rels[0]
			haveRel = true
		} else if art.LiveReleaseID != "" {
			if loaded, err := s.cfg.Store.GetRelease(r.Context(), art.ID, art.LiveReleaseID); err == nil {
				rel = loaded
				haveRel = true
			}
		}
	}

	resp := contract.LogsResponse{
		ArtifactID:    art.ID,
		LiveReleaseID: art.LiveReleaseID,
	}
	if haveRel {
		resp.ReleaseID = rel.ID
		resp.Version = rel.Version
		resp.CommitSHA = rel.CommitSHA
		resp.Mode = rel.Mode
		resp.Status = rel.Status
		resp.ReleaseStatus = rel.Status
		resp.BuildLog = rel.BuildLog
		resp.ErrorMessage = rel.ErrorMessage
		if art.LiveReleaseID != "" {
			if art.LiveReleaseID == rel.ID {
				resp.LiveVersion = rel.Version
			} else if liveRel, err := s.cfg.Store.GetRelease(r.Context(), art.ID, art.LiveReleaseID); err == nil {
				resp.LiveVersion = liveRel.Version
			}
		}

		// When inspecting latest logs and the latest Release failed while an
		// earlier Release is still live, also surface the live container's
		// runtime logs and status alongside the failed Release's build logs.
		runtimeRelID := rel.ID
		if releaseID == "" && rel.Status != contract.ReleaseStatusLive && art.LiveReleaseID != "" {
			runtimeRelID = art.LiveReleaseID
		}

		if lr, ok := s.cfg.Driver.(runtime.LogReader); ok {
			if rtLogs, err := lr.Logs(r.Context(), art.ID, runtimeRelID); err == nil {
				resp.RuntimeLog = rtLogs
			}
		}
		if lc, ok := s.cfg.Driver.(runtime.LifecycleController); ok {
			if st, found := lc.Status(art.ID, runtimeRelID); found {
				resp.RuntimeStatus = string(st.State)
				if resp.ErrorMessage == "" && st.LastError != "" {
					resp.ErrorMessage = st.LastError
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func openDeployArchive(r *http.Request) (io.Reader, func(), error) {
	ct := r.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(ct)
	if strings.EqualFold(mediaType, "multipart/form-data") {
		mr, err := r.MultipartReader()
		if err != nil {
			return nil, func() {}, fmt.Errorf("invalid multipart upload: %w", err)
		}
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, func() {}, fmt.Errorf("read multipart upload: %w", err)
			}
			if part.FileName() != "" || part.FormName() == "archive" || part.FormName() == "file" {
				return part, func() { _ = part.Close() }, nil
			}
			_ = part.Close()
		}
		return nil, func() {}, errors.New("multipart upload missing archive file part")
	}
	return r.Body, func() {}, nil
}

func (s *Server) serveArtifactSubdomain(w http.ResponseWriter, r *http.Request, slug string) {
	// Strip all client-supplied X-Catsco-* headers immediately on ingress.
	stripCatscoHeaders(r.Header)

	art, err := s.cfg.Store.GetArtifactBySlug(r.Context(), slug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "artifact not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to resolve artifact")
		return
	}

	// Dev-only subdomain identity handoff: browsers do not share localhost cookies
	// with *.artifact.localhost, so in --auth-mode=dev the management UI can open
	// a subdomain via /__catsco_dev_login?token=... to seed the subdomain cookie
	// and redirect immediately to /. Disabled completely outside DevVerifier.
	if r.Method == http.MethodGet && r.URL.Path == "/__catsco_dev_login" {
		if dev, ok := s.cfg.Auth.(*auth.DevVerifier); ok {
			s.handleSubdomainDevLogin(w, r, dev)
			return
		}
	}

	if r.Method == http.MethodGet && r.URL.Path == "/__catsco_auth" {
		s.handleSubdomainHandoffAuth(w, r, art)
		return
	}

	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path == uiBridgeScriptPath {
		s.handleSubdomainUIBridgeScript(w, r)
		return
	}

	ident, usedAppSession, err := s.resolveSubdomainIdentity(r, art)
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify visitor identity")
		return
	}

	allowed, status, reason := evaluateAccess(art, ident)
	if !allowed {
		if s.shouldRedirectToHandoff(r, status) {
			s.redirectToHandoff(w, r, art)
			return
		}
		writeError(w, status, "access_denied", reason)
		return
	}

	if usedAppSession {
		_ = s.setAppSessionCookie(w, r, ident.UserID, ident.DisplayName, art.Slug)
	}

	if art.LiveReleaseID == "" {
		writeError(w, http.StatusNotFound, "no_live_release", "artifact has no live release")
		return
	}

	rel, err := s.cfg.Store.GetRelease(r.Context(), art.ID, art.LiveReleaseID)
	if err != nil {
		writeError(w, http.StatusNotFound, "release_not_found", "live release not found")
		return
	}

	// Stamp trusted platform identity headers onto the request before reaching
	// either the static handler or the dynamic Artifact upstream.
	stampCatscoHeaders(r.Header, art, ident)

	injectUIBridge := s.shouldInjectUIBridgeForRelease(rel)

	switch rel.Mode {
	case contract.HostingModeStatic:
		serveStaticWithUIBridge(w, r, rel.StoragePath, injectUIBridge)
	case contract.HostingModeDynamic:
		s.proxyDynamicRelease(w, r, art, rel, ident, injectUIBridge)
	default:
		writeError(w, http.StatusInternalServerError, "invalid_mode", "unsupported artifact hosting mode")
	}
}

func (s *Server) handleSubdomainDevLogin(w http.ResponseWriter, r *http.Request, dev *auth.DevVerifier) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	next := sanitizeRedirectPath(r.URL.Query().Get("next"))
	if token == "" {
		http.SetCookie(w, &http.Cookie{
			Name:     auth.DevSessionCookieName,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
		http.Redirect(w, r, next, http.StatusFound)
		return
	}

	ident, err := dev.Verify(r.Context(), auth.VerifyRequest{BearerToken: token})
	if err != nil || !ident.Authenticated {
		writeError(w, http.StatusUnauthorized, "invalid_dev_token", "unknown local dev account token")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     auth.DevSessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, next, http.StatusFound)
}

func (s *Server) resolveDynamicEndpoint(ctx context.Context, art contract.Artifact, rel contract.Release) (string, error) {
	if s.cfg.Driver == nil {
		return "", errors.New("dynamic runtime driver is not configured")
	}
	endpoint, err := s.cfg.Driver.ResolveEndpoint(ctx, art.ID, rel.ID)
	if err != nil && errors.Is(err, runtime.ErrNotFound) && s.cfg.Pipeline != nil {
		if rehydrateErr := s.cfg.Pipeline.RehydrateRelease(art, rel); rehydrateErr == nil {
			endpoint, err = s.cfg.Driver.ResolveEndpoint(ctx, art.ID, rel.ID)
		}
	}
	return endpoint, err
}

func (s *Server) proxyDynamicRelease(w http.ResponseWriter, r *http.Request, art contract.Artifact, rel contract.Release, ident auth.Identity, injectUIBridge bool) {
	if s.cfg.Driver == nil {
		writeError(w, http.StatusBadGateway, "runtime_unavailable", "dynamic runtime driver is not configured")
		return
	}
	endpoint, err := s.resolveDynamicEndpoint(r.Context(), art, rel)
	if err != nil {
		writeError(w, http.StatusBadGateway, "runtime_unavailable", "artifact runtime is unavailable")
		return
	}
	target, err := url.Parse(endpoint)
	if err != nil {
		writeError(w, http.StatusBadGateway, "runtime_invalid_endpoint", "invalid runtime endpoint")
		return
	}

	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
			stripCatscoHeaders(pr.Out.Header)
			// Never forward raw Visitor credentials to untrusted Artifact containers.
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("Cookie")
			if injectUIBridge && isHTMLCandidateRequest(pr.In) {
				pr.Out.Header.Del("Accept-Encoding")
			}
			stampCatscoHeaders(pr.Out.Header, art, ident)
		},
		ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, _ error) {
			writeError(rw, http.StatusBadGateway, "runtime_proxy_error", "failed to reach artifact runtime")
		},
	}
	if injectUIBridge {
		proxy.ModifyResponse = modifyDynamicUIBridgeResponse
	}
	proxy.ServeHTTP(w, r)
}

func stripCatscoHeaders(h http.Header) {
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), strings.ToLower(contract.HeaderPrefix)) {
			delete(h, k)
		}
	}
}

func stampCatscoHeaders(h http.Header, art contract.Artifact, ident auth.Identity) {
	h.Set(contract.HeaderArtifactID, art.ID)
	h.Set(contract.HeaderArtifactSlug, art.Slug)
	if ident.Authenticated && ident.UserID != "" {
		h.Set(contract.HeaderUserID, ident.UserID)
		if ident.DisplayName != "" {
			h.Set(contract.HeaderUserName, ident.DisplayName)
		}
	}
}

func evaluateAccess(art contract.Artifact, ident auth.Identity) (allowed bool, status int, reason string) {
	switch art.Visibility {
	case contract.VisibilityPublic:
		return true, http.StatusOK, ""
	case contract.VisibilityFriends:
		if !ident.Authenticated || ident.UserID == "" {
			return false, http.StatusUnauthorized, "authentication required"
		}
		if ident.UserID == art.OwnerID || ident.IsFriend {
			return true, http.StatusOK, ""
		}
		return false, http.StatusForbidden, "friends-only artifact"
	case contract.VisibilityPrivate:
		if !ident.Authenticated || ident.UserID == "" {
			return false, http.StatusUnauthorized, "authentication required"
		}
		if ident.UserID == art.OwnerID {
			return true, http.StatusOK, ""
		}
		return false, http.StatusForbidden, "private artifact"
	default:
		return false, http.StatusForbidden, "access denied"
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, contract.ErrorResponse{
		Error: msg,
		Code:  code,
	})
}
