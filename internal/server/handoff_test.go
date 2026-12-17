package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

type handoffTestHarness struct {
	t        *testing.T
	srv      *httptest.Server
	auth     *auth.DevVerifier
	store    store.Store
	client   *http.Client
	now      time.Time
	appDom   string
	secret   string
}

func newHandoffHarness(t *testing.T, driver runtime.Driver, appDomain, handoffSecret, handoffURL string) *handoffTestHarness {
	t.Helper()

	dataDir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dataDir, "handoff.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	verifier := auth.NewDevVerifier()
	verifier.AddUser("alice-token", "user-alice", "Alice")
	verifier.AddUser("bob-token", "user-bob", "Bob")
	verifier.AddUser("carol-token", "user-carol", "Carol")
	verifier.AddFriend("user-alice", "user-bob")

	pipeline := release.NewPipeline(release.Config{
		Store:   st,
		DataDir: dataDir,
		Driver:  driver,
	})

	h := &handoffTestHarness{
		t:      t,
		auth:   verifier,
		store:  st,
		now:    time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC),
		appDom: appDomain,
		secret: handoffSecret,
	}

	handler := server.New(server.Config{
		Store:         st,
		Auth:          verifier,
		Pipeline:      pipeline,
		Driver:        driver,
		Domain:        "catsco.cc",
		AppDomain:     appDomain,
		Scheme:        "https",
		HandoffSecret: handoffSecret,
		HandoffURL:    handoffURL,
		Now:           func() time.Time { return h.now },
	})

	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	h.srv = ts
	h.client = &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return h
}

func (h *handoffTestHarness) doHost(method, host, path, token string, headers map[string]string, body io.Reader) *http.Response {
	h.t.Helper()
	req, err := http.NewRequest(method, h.srv.URL+path, body)
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	if host != "" {
		req.Host = host
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s (Host=%s): %v", method, path, host, err)
	}
	return resp
}

func TestIndependentAppDomainAndDualControlPlaneHosts(t *testing.T) {
	h := newHandoffHarness(t, nil, "app.catsco.fun", "test-shared-secret", "")

	// 1. Create Artifact via artifacts.catsco.cc Control Plane host.
	createBody := strings.NewReader(`{"slug":"dual-cp","title":"Dual CP App","visibility":"public"}`)
	createResp := h.doHost(http.MethodPost, "artifacts.catsco.cc", "/v1/apps", "alice-token", map[string]string{
		"Content-Type": "application/json",
	}, createBody)
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create on artifacts.catsco.cc: status=%d body=%s", createResp.StatusCode, readBody(t, createResp))
	}
	art := decodeJSON[contract.Artifact](t, createResp)
	if art.URL != "https://dual-cp.app.catsco.fun" {
		t.Fatalf("Artifact.URL = %q, want %q", art.URL, "https://dual-cp.app.catsco.fun")
	}

	// Deploy static Release via artifacts.catsco.cn (the second Control Plane host).
	archive := makeTarGz(t, map[string]string{
		"index.html": "<html><body>hosted-on-app-domain</body></html>",
	})
	depResp := h.doHost(http.MethodPost, "artifacts.catsco.cn", "/v1/apps/"+art.ID+"/deploy", "alice-token", map[string]string{
		"Content-Type": "application/gzip",
	}, strings.NewReader(string(archive)))
	if depResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy on artifacts.catsco.cn: status=%d body=%s", depResp.StatusCode, readBody(t, depResp))
	}
	dep := decodeJSON[contract.DeployResponse](t, depResp)
	if dep.Artifact.URL != "https://dual-cp.app.catsco.fun" {
		t.Fatalf("deployed Artifact.URL = %q, want %q", dep.Artifact.URL, "https://dual-cp.app.catsco.fun")
	}

	// 2. Both artifacts.catsco.cc and artifacts.catsco.cn serve identical Control Plane API and UI.
	for _, cpHost := range []string{"artifacts.catsco.cc", "artifacts.catsco.cn"} {
		listResp := h.doHost(http.MethodGet, cpHost, "/v1/apps", "alice-token", nil, nil)
		if listResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /v1/apps on %s: status=%d", cpHost, listResp.StatusCode)
		}
		list := decodeJSON[contract.ListArtifactsResponse](t, listResp)
		if len(list.Artifacts) != 1 || list.Artifacts[0].ID != art.ID || list.Artifacts[0].URL != "https://dual-cp.app.catsco.fun" {
			t.Fatalf("GET /v1/apps on %s returned unexpected artifacts: %+v", cpHost, list.Artifacts)
		}

		uiResp := h.doHost(http.MethodGet, cpHost, "/", "", nil, nil)
		uiBody := readBody(t, uiResp)
		if uiResp.StatusCode != http.StatusOK || !strings.Contains(uiBody, "/ui/app.js") {
			t.Fatalf("GET / UI on %s: status=%d, missing UI shell", cpHost, uiResp.StatusCode)
		}
	}

	// 3. <slug>.app.catsco.fun routes exclusively to the hosted Artifact (never Control Plane).
	appResp := h.doHost(http.MethodGet, "dual-cp.app.catsco.fun", "/", "", nil, nil)
	appBody := readBody(t, appResp)
	if appResp.StatusCode != http.StatusOK || !strings.Contains(appBody, "hosted-on-app-domain") {
		t.Fatalf("GET / on dual-cp.app.catsco.fun: status=%d body=%q", appResp.StatusCode, appBody)
	}

	// Control Plane API route must NOT leak onto the hosted Artifact subdomain.
	apiOnAppResp := h.doHost(http.MethodGet, "dual-cp.app.catsco.fun", "/v1/apps", "alice-token", nil, nil)
	_ = apiOnAppResp.Body.Close()
	if apiOnAppResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /v1/apps on artifact subdomain: status=%d, want 404 (must not expose Control Plane)", apiOnAppResp.StatusCode)
	}
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestCrossDomainHandoffSSOAndSessionCookie(t *testing.T) {
	var (
		mu             sync.Mutex
		lastCookieSeen string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastCookieSeen = r.Header.Get("Cookie")
		mu.Unlock()
		seen := map[string]string{
			"user_id":   r.Header.Get(contract.HeaderUserID),
			"user_name": r.Header.Get(contract.HeaderUserName),
			"slug":      r.Header.Get(contract.HeaderArtifactSlug),
			"path":      r.URL.RequestURI(),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(seen)
	}))
	t.Cleanup(upstream.Close)

	driver := newFakeRuntimeDriver(upstream.URL)
	h := newHandoffHarness(t, driver, "app.catsco.fun", "super-secret-handoff-key", "")

	dynArchive := makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Private App","start":"node server.js"}`,
		"server.js":     "// fake",
	})

	createAndDeploy := func(slug string, vis contract.Visibility) contract.Artifact {
		t.Helper()
		resp := h.doHost(http.MethodPost, "artifacts.catsco.cc", "/v1/apps", "alice-token", map[string]string{
			"Content-Type": "application/json",
		}, strings.NewReader(`{"slug":"`+slug+`","title":"`+slug+`","visibility":"`+string(vis)+`"}`))
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", slug, resp.StatusCode, readBody(t, resp))
		}
		art := decodeJSON[contract.Artifact](t, resp)

		depResp := h.doHost(http.MethodPost, "artifacts.catsco.cc", "/v1/apps/"+art.ID+"/deploy", "alice-token", map[string]string{
			"Content-Type": "application/gzip",
		}, strings.NewReader(string(dynArchive)))
		if depResp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy %s: status=%d body=%s", slug, depResp.StatusCode, readBody(t, depResp))
		}
		_ = depResp.Body.Close()
		return art
	}

	privA := createAndDeploy("priv-alpha", contract.VisibilityPrivate)
	_ = createAndDeploy("priv-beta", contract.VisibilityPrivate)
	pubApp := createAndDeploy("pub-open", contract.VisibilityPublic)

	mintFromOpen := func(t *testing.T, artID, host, token, rawQuery string) (code string, redirectURL *url.URL) {
		t.Helper()
		p := "/v1/apps/" + artID + "/open"
		if rawQuery != "" {
			p += "?" + rawQuery
		}
		resp := h.doHost(http.MethodGet, host, p, token, nil, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("GET %s: status=%d, want 302", p, resp.StatusCode)
		}
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("GET %s: Cache-Control=%q, want no-store", p, cc)
		}
		loc := resp.Header.Get("Location")
		u, err := url.Parse(loc)
		if err != nil {
			t.Fatalf("parse Location %q: %v", loc, err)
		}
		return u.Query().Get("code"), u
	}

	t.Run("full Control Plane open -> /__catsco_auth -> per-subdomain rolling cookie -> private access", func(t *testing.T) {
		code, u := mintFromOpen(t, privA.ID, "artifacts.catsco.cn", "alice-token", "next=/notes?tab=2")
		if u.Scheme != "https" || u.Host != "priv-alpha.app.catsco.fun" || u.Path != "/__catsco_auth" {
			t.Fatalf("unexpected open redirect URL: %s", u.String())
		}
		if code == "" {
			t.Fatal("expected non-empty handoff_code")
		}
		if gotNext := u.Query().Get("next"); gotNext != "/notes?tab=2" {
			t.Fatalf("expected preserved next=/notes?tab=2, got %q", gotNext)
		}

		// Exchange code on the Artifact subdomain.
		authResp := h.doHost(http.MethodGet, "priv-alpha.app.catsco.fun", u.RequestURI(), "", nil, nil)
		_ = authResp.Body.Close()
		if authResp.StatusCode != http.StatusFound {
			t.Fatalf("GET /__catsco_auth status=%d, want 302", authResp.StatusCode)
		}
		if loc := authResp.Header.Get("Location"); loc != "/notes?tab=2" {
			t.Fatalf("GET /__catsco_auth Location=%q, want /notes?tab=2", loc)
		}
		if cc := authResp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("GET /__catsco_auth Cache-Control=%q, want no-store", cc)
		}

		sessCookie := findCookie(authResp.Cookies(), "catsco_app_session")
		if sessCookie == nil {
			t.Fatalf("expected catsco_app_session cookie, got %v", authResp.Cookies())
		}
		if sessCookie.Domain != "" {
			t.Fatalf("catsco_app_session must be host-only (per-subdomain), got Domain=%q", sessCookie.Domain)
		}
		if !sessCookie.HttpOnly || !sessCookie.Secure || sessCookie.SameSite != http.SameSiteNoneMode || !sessCookie.Partitioned || sessCookie.Path != "/" {
			t.Fatalf("unexpected cookie attributes: %+v", sessCookie)
		}
		if sessCookie.MaxAge != 7*24*3600 {
			t.Fatalf("expected 7-day MaxAge (%d), got %d", 7*24*3600, sessCookie.MaxAge)
		}

		// Replaying the same code immediately must be rejected with 401 and no cookie.
		replayResp := h.doHost(http.MethodGet, "priv-alpha.app.catsco.fun", u.RequestURI(), "", nil, nil)
		_ = replayResp.Body.Close()
		if replayResp.StatusCode != http.StatusUnauthorized || len(replayResp.Cookies()) != 0 {
			t.Fatalf("replayed handoff_code: status=%d cookies=%v, want 401 with no cookies", replayResp.StatusCode, replayResp.Cookies())
		}

		// Subsequent request with ONLY catsco_app_session cookie grants authenticated access and rolls expiry forward.
		h.now = h.now.Add(24 * time.Hour)
		appResp := h.doHost(http.MethodGet, "priv-alpha.app.catsco.fun", "/notes?tab=2", "", map[string]string{
			"Cookie": "catsco_app_session=" + sessCookie.Value,
		}, nil)
		if appResp.StatusCode != http.StatusOK {
			t.Fatalf("authenticated subdomain GET: status=%d body=%s", appResp.StatusCode, readBody(t, appResp))
		}
		renewed := findCookie(appResp.Cookies(), "catsco_app_session")
		if renewed == nil || !renewed.Expires.After(sessCookie.Expires) {
			t.Fatalf("expected rolling renewal of catsco_app_session cookie (old=%v, new=%+v)", sessCookie.Expires, renewed)
		}
		seen := decodeJSON[map[string]string](t, appResp)
		if seen["user_id"] != "user-alice" || seen["user_name"] != "Alice" || seen["slug"] != "priv-alpha" {
			t.Fatalf("unexpected stamped headers at upstream: %+v", seen)
		}
		mu.Lock()
		cookieLeaked := lastCookieSeen
		mu.Unlock()
		if cookieLeaked != "" {
			t.Fatalf("catsco_app_session cookie must never be forwarded to Artifact container, got %q", cookieLeaked)
		}

		// Cross-subdomain cookie isolation: priv-alpha's cookie must NOT work on priv-beta.
		crossResp := h.doHost(http.MethodGet, "priv-beta.app.catsco.fun", "/", "", map[string]string{
			"Cookie": "catsco_app_session=" + sessCookie.Value,
		}, nil)
		_ = crossResp.Body.Close()
		if crossResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("cross-subdomain cookie must be rejected with 401, got %d", crossResp.StatusCode)
		}
	})

	t.Run("rejects tampered, expired, and wrong-slug handoff codes and sanitizes open redirects", func(t *testing.T) {
		// Tampered code
		code, _ := mintFromOpen(t, privA.ID, "artifacts.catsco.cc", "alice-token", "")
		tampered := code + "x"
		resp := h.doHost(http.MethodGet, "priv-alpha.app.catsco.fun", "/__catsco_auth?code="+url.QueryEscape(tampered), "", nil, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || len(resp.Cookies()) != 0 {
			t.Fatalf("tampered code: status=%d cookies=%v, want 401 with no cookies", resp.StatusCode, resp.Cookies())
		}

		// Wrong-slug code (minted for priv-alpha, presented to priv-beta)
		wrongSlugResp := h.doHost(http.MethodGet, "priv-beta.app.catsco.fun", "/__catsco_auth?code="+url.QueryEscape(code), "", nil, nil)
		_ = wrongSlugResp.Body.Close()
		if wrongSlugResp.StatusCode != http.StatusUnauthorized || len(wrongSlugResp.Cookies()) != 0 {
			t.Fatalf("wrong-slug code: status=%d cookies=%v, want 401 with no cookies", wrongSlugResp.StatusCode, wrongSlugResp.Cookies())
		}

		// Expired code (> 30s TTL)
		expCode, _ := mintFromOpen(t, privA.ID, "artifacts.catsco.cc", "alice-token", "")
		h.now = h.now.Add(31 * time.Second)
		expResp := h.doHost(http.MethodGet, "priv-alpha.app.catsco.fun", "/__catsco_auth?code="+url.QueryEscape(expCode), "", nil, nil)
		_ = expResp.Body.Close()
		if expResp.StatusCode != http.StatusUnauthorized || len(expResp.Cookies()) != 0 {
			t.Fatalf("expired code: status=%d cookies=%v, want 401 with no cookies", expResp.StatusCode, expResp.Cookies())
		}

		// Open-redirect sanitization on /__catsco_auth
		for _, badNext := range []string{
			"https://evil.example/phish",
			"//evil.example/phish",
			"/\\evil.example/phish",
			"/__catsco_auth?code=loop",
		} {
			freshCode, _ := mintFromOpen(t, privA.ID, "artifacts.catsco.cc", "alice-token", "")
			redirResp := h.doHost(http.MethodGet, "priv-alpha.app.catsco.fun", "/__catsco_auth?code="+url.QueryEscape(freshCode)+"&next="+url.QueryEscape(badNext), "", nil, nil)
			_ = redirResp.Body.Close()
			if redirResp.StatusCode != http.StatusFound {
				t.Fatalf("open-redirect test %q: status=%d, want 302", badNext, redirResp.StatusCode)
			}
			if loc := redirResp.Header.Get("Location"); loc != "/" {
				t.Fatalf("open-redirect test %q: Location=%q, want /", badNext, loc)
			}
		}
	})

	t.Run("GET /v1/apps/{id}/open enforces visibility and allows anonymous public redirect", func(t *testing.T) {
		// Unauthenticated on private -> 401
		unauthResp := h.doHost(http.MethodGet, "artifacts.catsco.cc", "/v1/apps/"+privA.ID+"/open", "", nil, nil)
		_ = unauthResp.Body.Close()
		if unauthResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated open on private: status=%d, want 401", unauthResp.StatusCode)
		}

		// Non-owner on private -> 403
		forbidResp := h.doHost(http.MethodGet, "artifacts.catsco.cc", "/v1/apps/"+privA.ID+"/open", "bob-token", nil, nil)
		_ = forbidResp.Body.Close()
		if forbidResp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-owner open on private: status=%d, want 403", forbidResp.StatusCode)
		}

		// Anonymous on public -> 302 directly to public Artifact URL (no handoff_code)
		pubResp := h.doHost(http.MethodGet, "artifacts.catsco.cc", "/v1/apps/"+pubApp.ID+"/open", "", nil, nil)
		_ = pubResp.Body.Close()
		if pubResp.StatusCode != http.StatusFound {
			t.Fatalf("anonymous open on public: status=%d, want 302", pubResp.StatusCode)
		}
		if loc := pubResp.Header.Get("Location"); loc != "https://pub-open.app.catsco.fun/" {
			t.Fatalf("anonymous open on public Location=%q, want https://pub-open.app.catsco.fun/", loc)
		}
	})
}

func TestSilentHandoffRedirectAndFriendsVisibility(t *testing.T) {
	const handoffURL = "https://app.catsco.cc/auth/artifact-handoff"
	const sharedSecret = "shared-cross-repo-secret"

	h := newHandoffHarness(t, nil, "app.catsco.fun", sharedSecret, handoffURL)

	deployStatic := func(slug string, vis contract.Visibility, html string) contract.Artifact {
		t.Helper()
		resp := h.doHost(http.MethodPost, "artifacts.catsco.cc", "/v1/apps", "alice-token", map[string]string{
			"Content-Type": "application/json",
		}, strings.NewReader(`{"slug":"`+slug+`","title":"`+slug+`","visibility":"`+string(vis)+`"}`))
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", slug, resp.StatusCode, readBody(t, resp))
		}
		art := decodeJSON[contract.Artifact](t, resp)

		archive := makeTarGz(t, map[string]string{"index.html": html})
		depResp := h.doHost(http.MethodPost, "artifacts.catsco.cc", "/v1/apps/"+art.ID+"/deploy", "alice-token", map[string]string{
			"Content-Type": "application/gzip",
		}, strings.NewReader(string(archive)))
		if depResp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy %s: status=%d body=%s", slug, depResp.StatusCode, readBody(t, depResp))
		}
		_ = depResp.Body.Close()
		return art
	}

	_ = deployStatic("silent-priv", contract.VisibilityPrivate, "<html>private-body</html>")
	friendsArt := deployStatic("silent-friends", contract.VisibilityFriends, "<html>friends-body</html>")
	_ = deployStatic("silent-pub", contract.VisibilityPublic, "<html>public-body</html>")

	t.Run("unauthenticated browser GET to private Artifact redirects 302 to --handoff-url with callback", func(t *testing.T) {
		resp := h.doHost(http.MethodGet, "silent-priv.app.catsco.fun", "/notes?view=1", "", map[string]string{
			"Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		}, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("expected 302 redirect, got %d", resp.StatusCode)
		}
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("expected Cache-Control no-store, got %q", cc)
		}
		u, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatalf("parse Location: %v", err)
		}
		if u.Scheme != "https" || u.Host != "app.catsco.cc" || u.Path != "/auth/artifact-handoff" {
			t.Fatalf("unexpected handoff target: %s", u.String())
		}
		cb, err := url.Parse(u.Query().Get("redirect"))
		if err != nil {
			t.Fatalf("parse callback redirect: %v", err)
		}
		if cb.Scheme != "https" || cb.Host != "silent-priv.app.catsco.fun" || cb.Path != "/__catsco_auth" || cb.Query().Get("next") != "/notes?view=1" {
			t.Fatalf("unexpected callback URL: %s", cb.String())
		}
	})

	t.Run("unauthenticated browser GET to friends Artifact redirects 302 to --handoff-url", func(t *testing.T) {
		resp := h.doHost(http.MethodGet, "silent-friends.app.catsco.fun", "/", "", map[string]string{
			"Accept": "text/html",
		}, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("expected 302 redirect on friends artifact, got %d", resp.StatusCode)
		}
		u, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatalf("parse Location: %v", err)
		}
		if got := u.Query().Get("redirect"); got != "https://silent-friends.app.catsco.fun/__catsco_auth" {
			t.Fatalf("unexpected callback redirect=%q", got)
		}
	})

	t.Run("non-browser and API requests receive 401 instead of 302 redirect", func(t *testing.T) {
		cases := []struct {
			name    string
			method  string
			headers map[string]string
		}{
			{"json accept", http.MethodGet, map[string]string{"Accept": "application/json"}},
			{"wildcard accept", http.MethodGet, map[string]string{"Accept": "*/*"}},
			{"empty accept", http.MethodGet, nil},
			{"fetch cors", http.MethodGet, map[string]string{"Accept": "text/html", "Sec-Fetch-Mode": "cors"}},
			{"xhr header", http.MethodGet, map[string]string{"Accept": "text/html", "X-Requested-With": "XMLHttpRequest"}},
			{"post request", http.MethodPost, map[string]string{"Accept": "text/html"}},
		}
		for _, tc := range cases {
			resp := h.doHost(tc.method, "silent-priv.app.catsco.fun", "/", "", tc.headers, nil)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("case %q: status=%d, want 401", tc.name, resp.StatusCode)
			}
		}
	})

	t.Run("unauthenticated browser GET to public Artifact renders immediately with zero redirect", func(t *testing.T) {
		resp := h.doHost(http.MethodGet, "silent-pub.app.catsco.fun", "/", "", map[string]string{
			"Accept": "text/html,application/xhtml+xml",
		}, nil)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "public-body") {
			t.Fatalf("expected immediate 200 on public artifact, got %d %q", resp.StatusCode, body)
		}
	})

	t.Run("friends Artifact grants friend via catsco_app_session and returns 403 for authenticated stranger", func(t *testing.T) {
		// Friend Bob opens via Control Plane handoff -> /__catsco_auth -> catsco_app_session
		openResp := h.doHost(http.MethodGet, "artifacts.catsco.cc", "/v1/apps/"+friendsArt.ID+"/open", "bob-token", nil, nil)
		_ = openResp.Body.Close()
		if openResp.StatusCode != http.StatusFound {
			t.Fatalf("bob open friends artifact: status=%d, want 302", openResp.StatusCode)
		}
		u, err := url.Parse(openResp.Header.Get("Location"))
		if err != nil {
			t.Fatalf("parse bob open location: %v", err)
		}
		authResp := h.doHost(http.MethodGet, "silent-friends.app.catsco.fun", u.RequestURI(), "", nil, nil)
		_ = authResp.Body.Close()
		if authResp.StatusCode != http.StatusFound {
			t.Fatalf("bob /__catsco_auth: status=%d, want 302", authResp.StatusCode)
		}
		bobCookie := findCookie(authResp.Cookies(), "catsco_app_session")
		if bobCookie == nil {
			t.Fatal("expected bob catsco_app_session cookie")
		}

		// Bob accesses friends Artifact with ONLY catsco_app_session cookie.
		bobPage := h.doHost(http.MethodGet, "silent-friends.app.catsco.fun", "/", "", map[string]string{
			"Accept": "text/html",
			"Cookie": "catsco_app_session=" + bobCookie.Value,
		}, nil)
		bobBody := readBody(t, bobPage)
		if bobPage.StatusCode != http.StatusOK || !strings.Contains(bobBody, "friends-body") {
			t.Fatalf("friend bob via catsco_app_session: status=%d body=%q, want 200", bobPage.StatusCode, bobBody)
		}

		// Stranger Carol arrives via external handoff_code (simulating CatsCompany /auth/artifact-handoff).
		extCodec := auth.NewHandoffCodec(sharedSecret, func() time.Time { return h.now })
		carolCode, err := extCodec.MintHandoffCode("user-carol", "Carol", "silent-friends")
		if err != nil {
			t.Fatalf("mint carol handoff code: %v", err)
		}
		carolAuth := h.doHost(http.MethodGet, "silent-friends.app.catsco.fun", "/__catsco_auth?code="+url.QueryEscape(carolCode), "", nil, nil)
		_ = carolAuth.Body.Close()
		if carolAuth.StatusCode != http.StatusFound {
			t.Fatalf("carol /__catsco_auth: status=%d, want 302", carolAuth.StatusCode)
		}
		carolCookie := findCookie(carolAuth.Cookies(), "catsco_app_session")
		if carolCookie == nil {
			t.Fatal("expected carol catsco_app_session cookie")
		}

		// Carol is authenticated but NOT a friend -> must receive 403 (never 302 redirect loop!).
		carolPage := h.doHost(http.MethodGet, "silent-friends.app.catsco.fun", "/", "", map[string]string{
			"Accept": "text/html",
			"Cookie": "catsco_app_session=" + carolCookie.Value,
		}, nil)
		_ = carolPage.Body.Close()
		if carolPage.StatusCode != http.StatusForbidden {
			t.Fatalf("stranger carol via catsco_app_session: status=%d, want 403", carolPage.StatusCode)
		}
	})
}

type prodCookieVerifier struct{}

func (prodCookieVerifier) Verify(_ context.Context, req auth.VerifyRequest) (auth.Identity, error) {
	if strings.Contains(req.CookieHeader, "catsco_artifact_id=alice-prod") {
		return auth.Identity{
			Authenticated: true,
			UserID:        "alice",
			DisplayName:   "Alice Prod",
		}, nil
	}
	return auth.Identity{Authenticated: false}, nil
}

func TestControlPlaneUIProductionOpenFlowAndDevLoginGuard(t *testing.T) {
	dataDir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dataDir, "prod-handoff.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	pipe := release.NewPipeline(release.Config{
		Store:   st,
		DataDir: dataDir,
	})
	prodSrv := httptest.NewServer(server.New(server.Config{
		Store:         st,
		Auth:          prodCookieVerifier{},
		Pipeline:      pipe,
		Domain:        "catsco.cc",
		AppDomain:     "app.catsco.fun",
		Scheme:        "https",
		HandoffSecret: "prod-secret",
	}))
	t.Cleanup(prodSrv.Close)

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Embedded Control Plane UI JS must route production opens through /v1/apps/.../open.
	jsReq, _ := http.NewRequest(http.MethodGet, prodSrv.URL+"/ui/app.js", nil)
	jsReq.Host = "artifacts.catsco.cc"
	jsResp, err := noRedirect.Do(jsReq)
	if err != nil {
		t.Fatalf("GET /ui/app.js: %v", err)
	}
	jsBody := readBody(t, jsResp)
	if jsResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /ui/app.js status=%d, want 200", jsResp.StatusCode)
	}
	if !strings.Contains(jsBody, "/open") || !strings.Contains(jsBody, "/v1/apps/${encodeURIComponent(art.id)}/open") {
		t.Fatalf("expected embedded app.js to open Artifacts via /v1/apps/{id}/open in production mode")
	}

	// 2. Seed and deploy a private Artifact via Control Plane cookie on artifacts.catsco.cc.
	createReq, _ := http.NewRequest(http.MethodPost, prodSrv.URL+"/v1/apps", strings.NewReader(`{"slug":"prod-app","title":"Prod App","visibility":"private"}`))
	createReq.Host = "artifacts.catsco.cc"
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("Cookie", "catsco_artifact_id=alice-prod")
	createResp, err := noRedirect.Do(createReq)
	if err != nil {
		t.Fatalf("create prod artifact: %v", err)
	}
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create prod artifact status=%d body=%s", createResp.StatusCode, readBody(t, createResp))
	}
	art := decodeJSON[contract.Artifact](t, createResp)

	archive := makeTarGz(t, map[string]string{"index.html": "<html>prod-private-ok</html>"})
	depReq, _ := http.NewRequest(http.MethodPost, prodSrv.URL+"/v1/apps/"+art.ID+"/deploy", strings.NewReader(string(archive)))
	depReq.Host = "artifacts.catsco.cc"
	depReq.Header.Set("Content-Type", "application/gzip")
	depReq.Header.Set("Cookie", "catsco_artifact_id=alice-prod")
	depResp, err := noRedirect.Do(depReq)
	if err != nil {
		t.Fatalf("deploy prod artifact: %v", err)
	}
	_ = depResp.Body.Close()
	if depResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy prod artifact status=%d", depResp.StatusCode)
	}

	// 3. /__catsco_dev_login remains strictly disabled in production mode.
	devReq, _ := http.NewRequest(http.MethodGet, prodSrv.URL+"/__catsco_dev_login?token=alice-token", nil)
	devReq.Host = "prod-app.app.catsco.fun"
	devResp, err := noRedirect.Do(devReq)
	if err != nil {
		t.Fatalf("prod /__catsco_dev_login: %v", err)
	}
	_ = devResp.Body.Close()
	if devResp.StatusCode != http.StatusUnauthorized || len(devResp.Cookies()) != 0 {
		t.Fatalf("prod /__catsco_dev_login: status=%d cookies=%v, want 401 with no cookies", devResp.StatusCode, devResp.Cookies())
	}

	// 4. Production Control Plane cookie on artifacts.catsco.cn -> GET /v1/apps/{id}/open -> /__catsco_auth -> access granted.
	openReq, _ := http.NewRequest(http.MethodGet, prodSrv.URL+"/v1/apps/"+art.ID+"/open", nil)
	openReq.Host = "artifacts.catsco.cn"
	openReq.Header.Set("Cookie", "catsco_artifact_id=alice-prod")
	openResp, err := noRedirect.Do(openReq)
	if err != nil {
		t.Fatalf("prod GET /v1/apps/{id}/open: %v", err)
	}
	_ = openResp.Body.Close()
	if openResp.StatusCode != http.StatusFound {
		t.Fatalf("prod open status=%d, want 302", openResp.StatusCode)
	}
	u, err := url.Parse(openResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse open Location: %v", err)
	}
	authReq, _ := http.NewRequest(http.MethodGet, prodSrv.URL+u.RequestURI(), nil)
	authReq.Host = u.Host
	authResp, err := noRedirect.Do(authReq)
	if err != nil {
		t.Fatalf("prod /__catsco_auth: %v", err)
	}
	_ = authResp.Body.Close()
	if authResp.StatusCode != http.StatusFound {
		t.Fatalf("prod /__catsco_auth status=%d, want 302", authResp.StatusCode)
	}
	sessCookie := findCookie(authResp.Cookies(), "catsco_app_session")
	if sessCookie == nil {
		t.Fatal("expected catsco_app_session cookie in prod")
	}

	pageReq, _ := http.NewRequest(http.MethodGet, prodSrv.URL+"/", nil)
	pageReq.Host = "prod-app.app.catsco.fun"
	pageReq.AddCookie(sessCookie)
	pageResp, err := noRedirect.Do(pageReq)
	if err != nil {
		t.Fatalf("prod GET /: %v", err)
	}
	pageBody := readBody(t, pageResp)
	if pageResp.StatusCode != http.StatusOK || !strings.Contains(pageBody, "prod-private-ok") {
		t.Fatalf("prod GET / with catsco_app_session: status=%d body=%q", pageResp.StatusCode, pageBody)
	}
}

func TestSubdomainFriendsSessionWithNilAuthVerifierDoesNotPanic(t *testing.T) {
	dataDir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dataDir, "nil-auth.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	art, err := st.CreateArtifact(context.Background(), contract.Artifact{
		ID:         "art_nil_auth_friends",
		Slug:       "nil-auth-friends",
		Title:      "Nil Auth Friends",
		OwnerID:    "user-alice",
		Visibility: contract.VisibilityFriends,
	})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}

	pipe := release.NewPipeline(release.Config{Store: st, DataDir: dataDir})
	if _, _, err := pipe.DeployArchive(context.Background(), art.ID, strings.NewReader(string(makeTarGz(t, map[string]string{
		"index.html": "<html>friends-ok</html>",
	})))); err != nil {
		t.Fatalf("DeployArchive: %v", err)
	}

	const secret = "nil-auth-secret"
	srvHandler := server.New(server.Config{
		Store:         st,
		Auth:          nil,
		Pipeline:      pipe,
		Domain:        "catsco.cc",
		AppDomain:     "app.catsco.fun",
		Scheme:        "https",
		HandoffSecret: secret,
	})

	codec := auth.NewHandoffCodec(secret, time.Now)

	// Non-owner with valid catsco_app_session must receive 403 Forbidden (not panic on nil Auth).
	bobCookieVal, _, err := codec.MintAppSession("user-bob", "Bob", art.Slug)
	if err != nil {
		t.Fatalf("MintAppSession bob: %v", err)
	}
	bobReq := httptest.NewRequest(http.MethodGet, "/", nil)
	bobReq.Host = art.Slug + ".app.catsco.fun"
	bobReq.AddCookie(&http.Cookie{Name: auth.AppSessionCookieName, Value: bobCookieVal})
	bobRec := httptest.NewRecorder()
	srvHandler.ServeHTTP(bobRec, bobReq)
	if bobRec.Code != http.StatusForbidden {
		t.Fatalf("non-owner GET friends artifact with nil Auth: status=%d body=%s, want 403", bobRec.Code, bobRec.Body.String())
	}

	// Owner with valid catsco_app_session still accesses their own friends Artifact cleanly.
	aliceCookieVal, _, err := codec.MintAppSession("user-alice", "Alice", art.Slug)
	if err != nil {
		t.Fatalf("MintAppSession alice: %v", err)
	}
	aliceReq := httptest.NewRequest(http.MethodGet, "/", nil)
	aliceReq.Host = art.Slug + ".app.catsco.fun"
	aliceReq.AddCookie(&http.Cookie{Name: auth.AppSessionCookieName, Value: aliceCookieVal})
	aliceRec := httptest.NewRecorder()
	srvHandler.ServeHTTP(aliceRec, aliceReq)
	if aliceRec.Code != http.StatusOK || !strings.Contains(aliceRec.Body.String(), "friends-ok") {
		t.Fatalf("owner GET friends artifact with nil Auth: status=%d body=%s, want 200", aliceRec.Code, aliceRec.Body.String())
	}
}



