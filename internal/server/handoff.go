package server

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func (s *Server) registerHandoffRoutes() {
	s.api.HandleFunc("GET /v1/apps/{id}/open", s.handleOpenArtifact)
}

func (s *Server) handleOpenArtifact(w http.ResponseWriter, r *http.Request) {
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

	next := sanitizeRedirectPath(r.URL.Query().Get("next"))
	w.Header().Set("Cache-Control", "no-store")

	// Anonymous Visitors opening a public Artifact jump straight to the Artifact
	// without minting a handoff_code.
	if !ident.Authenticated || ident.UserID == "" {
		http.Redirect(w, r, s.artifactURL(art.Slug)+next, http.StatusFound)
		return
	}

	code, err := s.handoff.MintHandoffCode(ident.UserID, ident.DisplayName, art.Slug)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "handoff_error", "failed to mint handoff code")
		return
	}

	q := url.Values{}
	q.Set("code", code)
	if next != "/" {
		q.Set("next", next)
	}
	target := s.artifactURL(art.Slug) + "/__catsco_auth?" + q.Encode()
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *Server) handleSubdomainHandoffAuth(w http.ResponseWriter, r *http.Request, art contract.Artifact) {
	w.Header().Set("Cache-Control", "no-store")

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	next := sanitizeRedirectPath(r.URL.Query().Get("next"))

	claims, err := s.handoff.VerifyAndConsumeHandoffCode(code, art.Slug)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid_handoff_code", err.Error())
		return
	}

	if err := s.setAppSessionCookie(w, r, claims.UserID, claims.DisplayName, art.Slug); err != nil {
		writeError(w, http.StatusInternalServerError, "session_error", "failed to issue app session cookie")
		return
	}
	http.Redirect(w, r, next, http.StatusFound)
}

func (s *Server) setAppSessionCookie(w http.ResponseWriter, r *http.Request, userID, displayName, slug string) error {
	val, exp, err := s.handoff.MintAppSession(userID, displayName, slug)
	if err != nil {
		return err
	}
	secure := isRequestHTTPS(r, s.cfg.Scheme)
	sameSite := http.SameSiteLaxMode
	partitioned := false
	if secure {
		// Embedded sidebars load *.app.catsco.fun inside a cross-site iframe
		// from app.catsco.cc/.cn. SameSite=None + Secure + Partitioned (CHIPS)
		// allows the per-subdomain session cookie inside the iframe without
		// redirect loops even when third-party cookies are restricted.
		sameSite = http.SameSiteNoneMode
		partitioned = true
	}
	http.SetCookie(w, &http.Cookie{
		Name:        auth.AppSessionCookieName,
		Value:       val,
		Path:        "/",
		Expires:     exp,
		MaxAge:      int(auth.AppSessionTTL.Seconds()),
		HttpOnly:    true,
		Secure:      secure,
		SameSite:    sameSite,
		Partitioned: partitioned,
	})
	return nil
}

func (s *Server) resolveSubdomainIdentity(r *http.Request, art contract.Artifact) (auth.Identity, bool, error) {
	authReq := auth.ExtractVerifyRequest(r, friendCheckOwner(art))
	if authReq.BearerToken == "" {
		if c, err := r.Cookie(auth.AppSessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
			if claims, verifyErr := s.handoff.VerifyAppSession(c.Value, art.Slug); verifyErr == nil {
				ident := auth.Identity{
					Authenticated: true,
					UserID:        claims.UserID,
					DisplayName:   claims.DisplayName,
				}
				if art.Visibility == contract.VisibilityFriends {
					isFriend, friendErr := s.verifyFriendAccess(r.Context(), ident.UserID, art.OwnerID)
					if friendErr != nil {
						return auth.Identity{}, false, friendErr
					}
					ident.IsFriend = isFriend
				}
				return ident, true, nil
			}
		}
		authReq.CookieHeader = stripCookieByName(authReq.CookieHeader, auth.AppSessionCookieName)
	}
	ident, err := s.verifyIdentity(r.Context(), authReq)
	return ident, false, err
}

func (s *Server) shouldRedirectToHandoff(r *http.Request, status int) bool {
	if status != http.StatusUnauthorized || s.cfg.HandoffURL == "" {
		return false
	}
	return isInteractiveBrowserGET(r)
}

func isInteractiveBrowserGET(r *http.Request) bool {
	if r == nil || r.Method != http.MethodGet {
		return false
	}
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Requested-With")), "XMLHttpRequest") {
		return false
	}
	if mode := strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")); mode != "" && !strings.EqualFold(mode, "navigate") {
		return false
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

func (s *Server) redirectToHandoff(w http.ResponseWriter, r *http.Request, art contract.Artifact) {
	base, err := url.Parse(s.cfg.HandoffURL)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "access_denied", "authentication required")
		return
	}

	nextPath := sanitizeRedirectPath(r.URL.RequestURI())
	callback := s.artifactURL(art.Slug) + "/__catsco_auth"
	if nextPath != "/" {
		callback += "?next=" + url.QueryEscape(nextPath)
	}

	q := base.Query()
	q.Set("redirect", callback)
	base.RawQuery = q.Encode()

	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, base.String(), http.StatusFound)
}

func sanitizeRedirectPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") || strings.ContainsAny(trimmed, "\r\n\\") {
		return "/"
	}
	if strings.HasPrefix(trimmed, "/__catsco_auth") {
		return "/"
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return trimmed
}

func isRequestHTTPS(r *http.Request, cfgScheme string) bool {
	if strings.EqualFold(strings.TrimSpace(cfgScheme), "https") {
		return true
	}
	if r != nil {
		if r.TLS != nil {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
			return true
		}
	}
	return false
}

func requestScheme(r *http.Request, cfgScheme string) string {
	if isRequestHTTPS(r, cfgScheme) {
		return "https"
	}
	if scheme := strings.ToLower(strings.TrimSpace(cfgScheme)); scheme != "" {
		return scheme
	}
	return "http"
}

func (s *Server) requestHostBaseURL(r *http.Request) string {
	if r == nil {
		return ""
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return ""
	}
	return requestScheme(r, s.cfg.Scheme) + "://" + host
}

func stripCookieByName(cookieHeader, dropName string) string {
	if strings.TrimSpace(cookieHeader) == "" {
		return ""
	}
	var kept []string
	for _, part := range strings.Split(cookieHeader, ";") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		kv := strings.SplitN(trimmed, "=", 2)
		if len(kv) > 0 && strings.TrimSpace(kv[0]) == dropName {
			continue
		}
		kept = append(kept, trimmed)
	}
	return strings.Join(kept, "; ")
}
