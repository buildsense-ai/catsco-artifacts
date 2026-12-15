package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

const (
	defaultGuidePath = "/SKILL.md"
	maxGuideBytes    = 256 << 10 // 256 KiB cap for SKILL.md / guide_path
)

var actionProxyClient = &http.Client{
	Timeout: 60 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

var allowedActionMethods = map[string]struct{}{
	http.MethodGet:     {},
	http.MethodHead:    {},
	http.MethodOptions: {},
	http.MethodPost:    {},
	http.MethodPut:     {},
	http.MethodPatch:   {},
	http.MethodDelete:  {},
}

var forwardedActionRequestHeaders = []string{
	"Content-Type",
	"Accept",
	"Accept-Language",
	"Idempotency-Key",
}

var hopByHopHeaders = map[string]struct{}{
	"connection":          {},
	"keep-alive":          {},
	"proxy-authenticate":  {},
	"proxy-authorization": {},
	"te":                  {},
	"trailer":             {},
	"transfer-encoding":   {},
	"upgrade":             {},
}

func (s *Server) registerActionRoutes() {
	s.api.HandleFunc("GET /v1/apps/{id}/manifest", s.handleGetManifest)
	s.api.HandleFunc("POST /v1/apps/{id}/actions/{action}", s.handleInvokeAction)
}

func (s *Server) handleGetManifest(w http.ResponseWriter, r *http.Request) {
	stripCatscoHeaders(r.Header)

	art, rel, manifest, _, ok := s.loadAuthorizedLiveManifest(w, r)
	if !ok {
		return
	}

	actions := make([]contract.ActionSpec, 0, len(manifest.Actions))
	for _, a := range manifest.Actions {
		a.Method = a.NormalizedMethod()
		actions = append(actions, a)
	}

	guidePath, guideContent := resolveReleaseGuide(rel.StoragePath, manifest.GuidePath)

	desc := art.Description
	if desc == "" {
		desc = manifest.Description
	}

	writeJSON(w, http.StatusOK, contract.ArtifactManifestResponse{
		AppID:       art.ID,
		Slug:        art.Slug,
		Title:       art.Title,
		Description: desc,
		URL:         s.artifactURL(art.Slug),
		Visibility:  art.Visibility,
		Mode:        rel.Mode,
		ReleaseID:   rel.ID,
		Version:     rel.Version,
		GuidePath:   guidePath,
		Guide:       guideContent,
		Actions:     actions,
	})
}

func (s *Server) handleInvokeAction(w http.ResponseWriter, r *http.Request) {
	// Strip any client-supplied X-Catsco-* headers immediately on ingress.
	stripCatscoHeaders(r.Header)

	art, rel, manifest, ident, ok := s.loadAuthorizedLiveManifest(w, r)
	if !ok {
		return
	}

	actionName := strings.TrimSpace(r.PathValue("action"))
	action, found := findDeclaredAction(manifest.Actions, actionName)
	if !found {
		writeError(w, http.StatusNotFound, "action_not_found", fmt.Sprintf("action %q is not declared", actionName))
		return
	}

	targetMethod := action.NormalizedMethod()
	if _, valid := allowedActionMethods[targetMethod]; !valid {
		writeError(w, http.StatusUnprocessableEntity, "invalid_action_spec", "declared action HTTP method is not supported")
		return
	}

	targetPath, targetQuery, err := parseActionTarget(action.Path)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "invalid_action_spec", "declared action target path is invalid")
		return
	}

	if err := authorizeActionVisitor(art, action, ident); err != nil {
		writeError(w, err.status, err.code, err.message)
		return
	}

	if rel.Mode != contract.HostingModeDynamic {
		writeError(w, http.StatusBadRequest, "unsupported_mode", "actions can only be invoked on dynamic artifacts")
		return
	}

	if s.cfg.Driver == nil {
		writeError(w, http.StatusBadGateway, "runtime_unavailable", "artifact runtime is unavailable")
		return
	}

	endpoint, err := s.cfg.Driver.ResolveEndpoint(r.Context(), art.ID, rel.ID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "runtime_unavailable", "artifact runtime is unavailable")
		return
	}

	upstreamBase, err := url.Parse(endpoint)
	if err != nil || (upstreamBase.Scheme != "http" && upstreamBase.Scheme != "https") || upstreamBase.Host == "" {
		writeError(w, http.StatusBadGateway, "runtime_unavailable", "artifact runtime is unavailable")
		return
	}

	targetURL := buildActionUpstreamURL(upstreamBase, targetPath, targetQuery, r.URL.RawQuery)

	var body io.Reader
	var contentLength int64
	if r.Body != nil && r.ContentLength != 0 {
		switch targetMethod {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			rawBody, readErr := io.ReadAll(r.Body)
			if readErr != nil {
				writeError(w, http.StatusBadRequest, "invalid_body", "failed to read request body")
				return
			}
			if len(rawBody) > 0 {
				body = bytes.NewReader(rawBody)
				contentLength = int64(len(rawBody))
			}
		default:
			body = r.Body
			contentLength = r.ContentLength
		}
	}

	upReq, err := http.NewRequestWithContext(r.Context(), targetMethod, targetURL.String(), body)
	if err != nil {
		writeError(w, http.StatusBadGateway, "action_upstream_error", "failed to prepare artifact action request")
		return
	}
	if body != nil && contentLength > 0 {
		upReq.ContentLength = contentLength
	}

	// Copy only safe payload/content headers; never forward platform
	// Authorization, Cookie, or client-supplied X-Catsco-* headers.
	for _, hName := range forwardedActionRequestHeaders {
		for _, v := range r.Header.Values(hName) {
			upReq.Header.Add(hName, v)
		}
	}
	stampActionCatscoHeaders(upReq.Header, art, ident)

	upResp, err := actionProxyClient.Do(upReq)
	if err != nil {
		writeError(w, http.StatusBadGateway, "action_upstream_error", "artifact backend request failed")
		return
	}
	defer upResp.Body.Close()

	copyActionResponseHeaders(w.Header(), upResp.Header)
	w.WriteHeader(upResp.StatusCode)
	_, _ = io.Copy(w, upResp.Body)
}

type actionAuthError struct {
	status  int
	code    string
	message string
}

func authorizeActionVisitor(art contract.Artifact, action contract.ActionSpec, ident auth.Identity) *actionAuthError {
	authenticated := ident.Authenticated && ident.UserID != ""
	if action.RequiresOwner() {
		if !authenticated {
			return &actionAuthError{
				status:  http.StatusUnauthorized,
				code:    "authentication_required",
				message: "authentication required to invoke this action",
			}
		}
		if ident.UserID != art.OwnerID {
			return &actionAuthError{
				status:  http.StatusForbidden,
				code:    "forbidden",
				message: "only the artifact owner can invoke this action",
			}
		}
		return nil
	}
	if action.RequiresAuth() && !authenticated {
		msg := "authentication required to invoke this action"
		if action.IsWrite() {
			msg = "authentication required to invoke write actions"
		}
		return &actionAuthError{
			status:  http.StatusUnauthorized,
			code:    "authentication_required",
			message: msg,
		}
	}
	return nil
}

func findDeclaredAction(actions []contract.ActionSpec, name string) (contract.ActionSpec, bool) {
	if name == "" {
		return contract.ActionSpec{}, false
	}
	for _, a := range actions {
		if a.Name == name {
			return a, true
		}
	}
	return contract.ActionSpec{}, false
}

func parseActionTarget(rawPath string) (cleanPath string, rawQuery string, err error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" || !strings.HasPrefix(rawPath, "/") || strings.HasPrefix(rawPath, "//") {
		return "", "", errors.New("action path must start with a single '/'")
	}
	if strings.ContainsRune(rawPath, '\\') || strings.ContainsRune(rawPath, '\x00') {
		return "", "", errors.New("action path contains invalid characters")
	}
	parsed, err := url.Parse(rawPath)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" {
		return "", "", errors.New("action path must be relative")
	}
	for _, seg := range strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/") {
		if seg == ".." {
			return "", "", errors.New("action path must not contain '..'")
		}
	}
	cleaned := path.Clean(parsed.Path)
	if !strings.HasPrefix(cleaned, "/") {
		return "", "", errors.New("action path must stay rooted at '/'")
	}
	return cleaned, parsed.RawQuery, nil
}

func buildActionUpstreamURL(base *url.URL, actionPath, actionQuery, callerQuery string) *url.URL {
	out := *base
	basePath := strings.TrimSuffix(base.Path, "/")
	out.Path = basePath + actionPath
	out.RawPath = ""

	switch {
	case actionQuery == "" && callerQuery == "":
		out.RawQuery = ""
	case actionQuery == "":
		out.RawQuery = callerQuery
	case callerQuery == "":
		out.RawQuery = actionQuery
	default:
		out.RawQuery = actionQuery + "&" + callerQuery
	}
	return &out
}

func stampActionCatscoHeaders(h http.Header, art contract.Artifact, ident auth.Identity) {
	stripCatscoHeaders(h)
	stampCatscoHeaders(h, art, ident)
	h.Set(contract.HeaderActorType, contract.ActorTypeAgent)
	if ident.Authenticated && ident.UserID != "" && ident.UserID == art.OwnerID {
		h.Set(contract.HeaderIsOwner, "true")
	} else {
		h.Set(contract.HeaderIsOwner, "false")
	}
}

func copyActionResponseHeaders(dst, src http.Header) {
	for k, vals := range src {
		lower := strings.ToLower(k)
		if _, hop := hopByHopHeaders[lower]; hop {
			continue
		}
		if strings.HasPrefix(lower, strings.ToLower(contract.HeaderPrefix)) {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func (s *Server) loadAuthorizedLiveManifest(w http.ResponseWriter, r *http.Request) (contract.Artifact, contract.Release, contract.Manifest, auth.Identity, bool) {
	art, err := s.cfg.Store.GetArtifactByID(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "artifact not found")
			return contract.Artifact{}, contract.Release{}, contract.Manifest{}, auth.Identity{}, false
		}
		writeError(w, http.StatusInternalServerError, "store_error", "failed to load artifact")
		return contract.Artifact{}, contract.Release{}, contract.Manifest{}, auth.Identity{}, false
	}

	ident, err := s.cfg.Auth.Verify(r.Context(), auth.ExtractVerifyRequest(r, art.OwnerID))
	if err != nil {
		writeError(w, http.StatusBadGateway, "auth_error", "failed to verify identity")
		return contract.Artifact{}, contract.Release{}, contract.Manifest{}, auth.Identity{}, false
	}

	if allowed, status, reason := evaluateAccess(art, ident); !allowed {
		writeError(w, status, "access_denied", reason)
		return contract.Artifact{}, contract.Release{}, contract.Manifest{}, auth.Identity{}, false
	}

	if art.LiveReleaseID == "" {
		writeError(w, http.StatusNotFound, "no_live_release", "artifact has no live release")
		return contract.Artifact{}, contract.Release{}, contract.Manifest{}, auth.Identity{}, false
	}

	rel, err := s.cfg.Store.GetRelease(r.Context(), art.ID, art.LiveReleaseID)
	if err != nil {
		writeError(w, http.StatusNotFound, "release_not_found", "live release not found")
		return contract.Artifact{}, contract.Release{}, contract.Manifest{}, auth.Identity{}, false
	}

	manifest, err := contract.ParseManifest([]byte(rel.ManifestJSON))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "invalid_manifest", "live release manifest is invalid")
		return contract.Artifact{}, contract.Release{}, contract.Manifest{}, auth.Identity{}, false
	}

	return art, rel, manifest, ident, true
}

func resolveReleaseGuide(releaseRoot, configuredGuidePath string) (string, string) {
	if strings.TrimSpace(releaseRoot) == "" {
		return "", ""
	}
	candidate := strings.TrimSpace(configuredGuidePath)
	if candidate == "" {
		candidate = defaultGuidePath
	}
	canonicalPath, relFilePath, ok := sanitizeGuidePath(candidate)
	if !ok {
		return "", ""
	}

	absRoot, err := filepath.Abs(releaseRoot)
	if err != nil {
		return "", ""
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", ""
	}

	target := filepath.Join(evalRoot, filepath.FromSlash(relFilePath))
	evalTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", ""
	}
	relCheck, err := filepath.Rel(evalRoot, evalTarget)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", ""
	}

	info, err := os.Stat(evalTarget)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return "", ""
	}

	f, err := os.Open(evalTarget)
	if err != nil {
		return "", ""
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxGuideBytes))
	if err != nil {
		return "", ""
	}
	return canonicalPath, string(data)
}

func sanitizeGuidePath(raw string) (canonicalSlash string, relSlash string, ok bool) {
	if raw == "" || strings.ContainsRune(raw, '\x00') || strings.ContainsRune(raw, '\\') {
		return "", "", false
	}
	if filepath.VolumeName(raw) != "" {
		return "", "", false
	}
	trimmed := strings.TrimPrefix(raw, "/")
	if trimmed == "" || strings.HasPrefix(trimmed, "/") {
		return "", "", false
	}
	// Reject any raw ".." path segment before cleaning so traversal attempts
	// like "/foo/../../etc/passwd" or "../secret" are never accepted.
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", "", false
		}
	}
	cleaned := path.Clean("/" + trimmed)
	if cleaned == "/" || strings.HasPrefix(cleaned, "/..") {
		return "", "", false
	}
	rel := strings.TrimPrefix(cleaned, "/")
	if rel == "" || rel == "." {
		return "", "", false
	}
	return cleaned, rel, true
}
