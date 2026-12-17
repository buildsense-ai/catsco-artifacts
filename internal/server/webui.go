package server

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/webui"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func (s *Server) registerWebUIAndDevRoutes() {
	// Standalone minimal management UI on the control-plane host only.
	// Subdomain traffic (<slug>.artifact.<domain>) is intercepted in ServeHTTP
	// before reaching s.api, and exact root "/{$}" prevents catch-all masking of 404s.
	s.api.Handle("GET /{$}", webui.IndexHandler())
	s.api.HandleFunc("GET /ui", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/ui/", http.StatusTemporaryRedirect)
	})
	s.api.Handle("GET /ui/", http.StripPrefix("/ui/", webui.Handler()))
	s.api.HandleFunc("GET /v1/ui/config", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, contract.UIConfigResponse{
			SignInOrigin: s.signInOrigin(),
		})
	})

	// Expose local dev metadata only when local dev auth or dev inbox is active.
	devAuth, hasDevAuth := s.cfg.Auth.(*auth.DevVerifier)
	hasDevInbox := s.cfg.DevInbox != nil
	if hasDevAuth || hasDevInbox {
		s.api.HandleFunc("GET /v1/dev/context", func(w http.ResponseWriter, _ *http.Request) {
			resp := contract.DevContextResponse{
				DevMode:      true,
				AuthDevMode:  hasDevAuth,
				InboxEnabled: hasDevInbox,
				Domain:       s.cfg.Domain,
				Scheme:       s.cfg.Scheme,
			}
			if hasDevAuth {
				resp.Accounts = devAuth.Accounts()
			}
			writeJSON(w, http.StatusOK, resp)
		})
	}
}

func (s *Server) signInOrigin() string {
	raw := strings.TrimSpace(s.cfg.HandoffURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if (scheme != "http" && scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return ""
	}
	return scheme + "://" + u.Host
}
