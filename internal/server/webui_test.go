package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/chathub"
	"github.com/buildsense-ai/catsco-artifacts/internal/grants"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

type prodOnlyVerifier struct{}

func (prodOnlyVerifier) Verify(_ context.Context, _ auth.VerifyRequest) (auth.Identity, error) {
	return auth.Identity{Authenticated: false}, nil
}

func TestManagementUIServingAndSubdomainIsolation(t *testing.T) {
	h := newTestHarness(t, nil)

	// Control-plane root serves the embedded standalone management UI.
	resp, err := h.client.Get(h.srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET / Content-Type = %q, want text/html", ct)
	}
	html := string(bodyBytes)
	if !strings.Contains(html, "catsco-artifacts") || !strings.Contains(html, "/ui/app.js") {
		t.Fatalf("GET / HTML missing expected UI shell markers")
	}

	// Embedded JS and CSS assets are served under /ui/.
	for _, asset := range []struct {
		path       string
		wantSubstr string
	}{
		{"/ui/styles.css", ":root"},
		{"/ui/app.js", "/v1/apps"},
		{"/ui/index.html", "catsco-artifacts"},
	} {
		r, err := h.client.Get(h.srv.URL + asset.path)
		if err != nil {
			t.Fatalf("GET %s: %v", asset.path, err)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", asset.path, r.StatusCode)
		}
		if !strings.Contains(string(raw), asset.wantSubstr) {
			t.Fatalf("GET %s body missing %q", asset.path, asset.wantSubstr)
		}
	}

	// Unknown control-plane paths still return 404 (UI never acts as a catch-all).
	notFoundResp, err := h.client.Get(h.srv.URL + "/nonexistent-route")
	if err != nil {
		t.Fatalf("GET /nonexistent-route: %v", err)
	}
	_ = notFoundResp.Body.Close()
	if notFoundResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /nonexistent-route status = %d, want 404", notFoundResp.StatusCode)
	}

	// Deploy a public static Artifact and confirm <slug>.artifact.localhost serves
	// the Artifact itself, never the management UI.
	createResp := h.doJSON(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
		Slug:       "ui-isolation-demo",
		Title:      "Isolation Demo",
		Visibility: contract.VisibilityPublic,
	})
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create artifact status = %d, want 201", createResp.StatusCode)
	}
	var art contract.Artifact
	if err := json.NewDecoder(createResp.Body).Decode(&art); err != nil {
		t.Fatalf("decode artifact: %v", err)
	}
	_ = createResp.Body.Close()

	archive := makeTarGz(t, map[string]string{
		"index.html": "<html><body>artifact-subdomain-body</body></html>",
	})
	depReq, err := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/apps/"+art.ID+"/deploy", strings.NewReader(string(archive)))
	if err != nil {
		t.Fatalf("new deploy request: %v", err)
	}
	depReq.Header.Set("Authorization", "Bearer alice-token")
	depReq.Header.Set("Content-Type", "application/gzip")
	depResp, err := h.client.Do(depReq)
	if err != nil {
		t.Fatalf("deploy static artifact: %v", err)
	}
	_ = depResp.Body.Close()
	if depResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy static artifact status = %d, want 201", depResp.StatusCode)
	}

	subReq, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/", nil)
	subReq.Host = "ui-isolation-demo.artifact.localhost"
	subResp, err := h.client.Do(subReq)
	if err != nil {
		t.Fatalf("subdomain GET /: %v", err)
	}
	subBody, _ := io.ReadAll(subResp.Body)
	_ = subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK {
		t.Fatalf("subdomain GET / status = %d, want 200", subResp.StatusCode)
	}
	if !strings.Contains(string(subBody), "artifact-subdomain-body") {
		t.Fatalf("subdomain GET / returned %q, want artifact content", string(subBody))
	}
	if strings.Contains(string(subBody), "/ui/app.js") {
		t.Fatalf("subdomain request was intercepted by management UI")
	}
}

func TestDevContextEndpointOnlyExposedInDevMode(t *testing.T) {
	// 1. In dev mode (DevVerifier + DevInbox), /v1/dev/context exposes registered dev accounts and inbox flag.
	dataDir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dataDir, "dev.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	devAuth := auth.NewDevVerifier()
	devAuth.AddUser("alice-token", "alice", "Alice")
	devAuth.AddUser("bob-token", "bob", "Bob")
	devAuth.AddFriend("alice", "bob")
	devInbox := chathub.NewDevInboxClient()
	grantSvc := grants.NewService(grants.Config{
		Store:          st,
		ChatHub:        devInbox,
		PlatformSecret: "dev-secret",
	})

	devSrv := httptest.NewServer(server.New(server.Config{
		Store:    st,
		Auth:     devAuth,
		Pipeline: release.NewPipeline(release.Config{Store: st, DataDir: dataDir}),
		Grants:   grantSvc,
		DevInbox: devInbox,
		Domain:   "localhost",
		Scheme:   "http",
	}))
	t.Cleanup(devSrv.Close)

	resp, err := http.Get(devSrv.URL + "/v1/dev/context")
	if err != nil {
		t.Fatalf("GET /v1/dev/context: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/dev/context status = %d, want 200", resp.StatusCode)
	}
	var devCtx contract.DevContextResponse
	if err := json.NewDecoder(resp.Body).Decode(&devCtx); err != nil {
		t.Fatalf("decode DevContextResponse: %v", err)
	}
	if !devCtx.DevMode || !devCtx.AuthDevMode || !devCtx.InboxEnabled {
		t.Fatalf("unexpected dev flags: %+v", devCtx)
	}
	if len(devCtx.Accounts) != 2 {
		t.Fatalf("expected 2 dev accounts, got %d (%+v)", len(devCtx.Accounts), devCtx.Accounts)
	}
	if devCtx.Accounts[0].UserID != "alice" || devCtx.Accounts[0].Token != "alice-token" {
		t.Fatalf("unexpected first dev account: %+v", devCtx.Accounts[0])
	}
	if len(devCtx.Accounts[0].Friends) != 1 || devCtx.Accounts[0].Friends[0] != "bob" {
		t.Fatalf("expected alice friends=[bob], got %+v", devCtx.Accounts[0].Friends)
	}

	// 2. In production mode (non-DevVerifier and nil DevInbox), /v1/dev/context MUST NOT be exposed.
	prodDataDir := t.TempDir()
	prodStore, err := store.OpenSQLite(filepath.Join(prodDataDir, "prod.db"))
	if err != nil {
		t.Fatalf("OpenSQLite prod: %v", err)
	}
	t.Cleanup(func() { _ = prodStore.Close() })

	prodSrv := httptest.NewServer(server.New(server.Config{
		Store:    prodStore,
		Auth:     prodOnlyVerifier{},
		Pipeline: release.NewPipeline(release.Config{Store: prodStore, DataDir: prodDataDir}),
		Domain:   "example.com",
		Scheme:   "https",
	}))
	t.Cleanup(prodSrv.Close)

	prodResp, err := http.Get(prodSrv.URL + "/v1/dev/context")
	if err != nil {
		t.Fatalf("prod GET /v1/dev/context: %v", err)
	}
	_ = prodResp.Body.Close()
	if prodResp.StatusCode != http.StatusNotFound {
		t.Fatalf("prod GET /v1/dev/context status = %d, want 404", prodResp.StatusCode)
	}
}

func TestManagementUIDevWorkflowEndToEnd(t *testing.T) {
	dataDir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dataDir, "ui-e2e.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	devAuth := auth.NewDevVerifier()
	devAuth.AddUser("alice-token", "alice", "Alice")
	devAuth.AddUser("bob-token", "bob", "Bob")
	devAuth.AddFriend("alice", "bob")
	devInbox := chathub.NewDevInboxClient()
	grantSvc := grants.NewService(grants.Config{
		Store:          st,
		ChatHub:        devInbox,
		PlatformSecret: "ui-e2e-secret",
	})

	ts := httptest.NewServer(server.New(server.Config{
		Store:    st,
		Auth:     devAuth,
		Pipeline: release.NewPipeline(release.Config{Store: st, DataDir: dataDir}),
		Grants:   grantSvc,
		DevInbox: devInbox,
		Domain:   "localhost",
		Scheme:   "http",
	}))
	t.Cleanup(ts.Close)

	doReq := func(method, path, token string, body any) *http.Response {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			r = strings.NewReader(string(b))
		}
		req, err := http.NewRequest(method, ts.URL+path, r)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	// 1. Alice creates an Artifact, switches visibility to public, and toggles always_on.
	createResp := doReq(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
		Slug:       "ui-flow-app",
		Title:      "UI Flow App",
		Visibility: contract.VisibilityPrivate,
	})
	art := decodeJSON[contract.Artifact](t, createResp)

	visPub := contract.VisibilityPublic
	alwaysOn := true
	patchResp := doReq(http.MethodPatch, "/v1/apps/"+art.ID, "alice-token", contract.UpdateArtifactRequest{
		Visibility: &visPub,
		AlwaysOn:   &alwaysOn,
	})
	updated := decodeJSON[contract.Artifact](t, patchResp)
	if updated.Visibility != contract.VisibilityPublic || !updated.AlwaysOn {
		t.Fatalf("expected public + always_on=true, got %+v", updated)
	}

	// 2. Deploy v1 and v2, inspect logs, then roll back to v1.
	deployStatic := func(html string) contract.DeployResponse {
		archive := makeTarGz(t, map[string]string{"index.html": html})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/apps/"+art.ID+"/deploy", strings.NewReader(string(archive)))
		req.Header.Set("Authorization", "Bearer alice-token")
		req.Header.Set("Content-Type", "application/gzip")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("deploy: %v", err)
		}
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy status = %d, want 201", resp.StatusCode)
		}
		return decodeJSON[contract.DeployResponse](t, resp)
	}

	v1 := deployStatic("<html>v1</html>")
	_ = deployStatic("<html>v2</html>")

	logsResp := doReq(http.MethodGet, "/v1/apps/"+art.ID+"/logs", "alice-token", nil)
	logs := decodeJSON[contract.LogsResponse](t, logsResp)
	if logs.ReleaseID == "" || !strings.Contains(logs.BuildLog, "static Artifact") {
		t.Fatalf("unexpected logs payload: %+v", logs)
	}

	rbResp := doReq(http.MethodPost, "/v1/apps/"+art.ID+"/rollback", "alice-token", contract.RollbackRequest{
		ReleaseID: v1.Release.ID,
	})
	rb := decodeJSON[contract.RollbackResponse](t, rbResp)
	if rb.Artifact.LiveReleaseID != v1.Release.ID {
		t.Fatalf("expected rollback to %s, got %s", v1.Release.ID, rb.Artifact.LiveReleaseID)
	}

	// 3. Switch to Bob account: create Session Grant, pause/resume/update quotas, inject into DevInbox, inspect & clear inbox, delete grant.
	gResp := doReq(http.MethodPost, "/v1/apps/"+art.ID+"/grants", "bob-token", contract.CreateSessionGrantRequest{
		GrantToken:      "bob-dev-grant",
		HarnessLabel:    "Bob Local Agent",
		TargetSessionID: "sess-bob-1",
	})
	grant := decodeJSON[contract.SessionGrant](t, gResp)

	paused := contract.GrantStatusPaused
	newBurst := 8
	pResp := doReq(http.MethodPatch, "/v1/grants/"+grant.ID, "bob-token", contract.UpdateSessionGrantRequest{
		Status:     &paused,
		BurstLimit: &newBurst,
	})
	pausedGrant := decodeJSON[contract.SessionGrant](t, pResp)
	if pausedGrant.Status != contract.GrantStatusPaused || pausedGrant.BurstLimit != 8 {
		t.Fatalf("unexpected updated grant: %+v", pausedGrant)
	}

	active := contract.GrantStatusActive
	rResp := doReq(http.MethodPatch, "/v1/grants/"+grant.ID, "bob-token", contract.UpdateSessionGrantRequest{
		Status: &active,
	})
	resumedGrant := decodeJSON[contract.SessionGrant](t, rResp)
	if resumedGrant.Status != contract.GrantStatusActive {
		t.Fatalf("expected active grant after resume, got %q", resumedGrant.Status)
	}

	// Trigger platform injection and verify local dev inbox exposes and clears it.
	platformURL := grantSvc.PlatformURLForArtifact(ts.URL, art.ID)
	injReq, _ := http.NewRequest(http.MethodPost, platformURL+"/sessions/inject", strings.NewReader(`{"user_id":"bob","message":"hello from UI test","idempotency_key":"ui-1"}`))
	injReq.Header.Set("Content-Type", "application/json")
	injResp, err := ts.Client().Do(injReq)
	if err != nil {
		t.Fatalf("platform inject: %v", err)
	}
	_ = injResp.Body.Close()
	if injResp.StatusCode != http.StatusOK {
		t.Fatalf("platform inject status = %d, want 200", injResp.StatusCode)
	}

	inboxResp := doReq(http.MethodGet, "/v1/dev/inbox?user_id=bob", "", nil)
	inbox := decodeJSON[contract.DevInboxResponse](t, inboxResp)
	if len(inbox.Messages) != 1 || inbox.Messages[0].Message != "hello from UI test" {
		t.Fatalf("unexpected dev inbox: %+v", inbox)
	}

	clearResp := doReq(http.MethodDelete, "/v1/dev/inbox", "", nil)
	_ = clearResp.Body.Close()
	if clearResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /v1/dev/inbox status = %d, want 204", clearResp.StatusCode)
	}

	emptyInboxResp := doReq(http.MethodGet, "/v1/dev/inbox", "", nil)
	emptyInbox := decodeJSON[contract.DevInboxResponse](t, emptyInboxResp)
	if len(emptyInbox.Messages) != 0 || len(emptyInbox.Sessions) != 0 {
		t.Fatalf("expected cleared dev inbox, got %+v", emptyInbox)
	}

	delGrantResp := doReq(http.MethodDelete, "/v1/grants/"+grant.ID, "bob-token", nil)
	_ = delGrantResp.Body.Close()
	if delGrantResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /v1/grants/%s status = %d, want 204", grant.ID, delGrantResp.StatusCode)
	}
}

func TestSubdomainDevLoginHandoffAndProdIsolation(t *testing.T) {
	h := newTestHarness(t, nil)

	// Create and deploy a private static Artifact owned by alice.
	createResp := h.doJSON(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
		Slug:       "private-dev-handoff",
		Title:      "Private Dev Handoff",
		Visibility: contract.VisibilityPrivate,
	})
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create private artifact status = %d, want 201", createResp.StatusCode)
	}
	art := decodeJSON[contract.Artifact](t, createResp)

	archive := makeTarGz(t, map[string]string{
		"index.html": "<html><body>private-alice-only</body></html>",
	})
	depReq, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/apps/"+art.ID+"/deploy", strings.NewReader(string(archive)))
	depReq.Header.Set("Authorization", "Bearer alice-token")
	depReq.Header.Set("Content-Type", "application/gzip")
	depResp, err := h.client.Do(depReq)
	if err != nil {
		t.Fatalf("deploy private artifact: %v", err)
	}
	_ = depResp.Body.Close()
	if depResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy status = %d, want 201", depResp.StatusCode)
	}

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Valid dev token sets HttpOnly catsco_session cookie and redirects to /.
	loginReq, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/__catsco_dev_login?token=alice-token&next=https://evil.example/", nil)
	loginReq.Host = "private-dev-handoff.artifact.localhost"
	loginResp, err := noRedirect.Do(loginReq)
	if err != nil {
		t.Fatalf("GET /__catsco_dev_login: %v", err)
	}
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusFound {
		t.Fatalf("dev login status = %d, want 302", loginResp.StatusCode)
	}
	if loc := loginResp.Header.Get("Location"); loc != "/" {
		t.Fatalf("expected open-redirect sanitized to /, got %q", loc)
	}
	var sessionCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == "catsco_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || sessionCookie.Value != "alice-token" || !sessionCookie.HttpOnly {
		t.Fatalf("expected HttpOnly catsco_session=alice-token cookie, got %+v", sessionCookie)
	}

	// Following with that subdomain cookie grants access to the private Artifact.
	subReq, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/", nil)
	subReq.Host = "private-dev-handoff.artifact.localhost"
	subReq.AddCookie(sessionCookie)
	subResp, err := noRedirect.Do(subReq)
	if err != nil {
		t.Fatalf("GET / with dev cookie: %v", err)
	}
	body, _ := io.ReadAll(subResp.Body)
	_ = subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK || !strings.Contains(string(body), "private-alice-only") {
		t.Fatalf("expected private artifact content with dev cookie, got %d %q", subResp.StatusCode, string(body))
	}

	// 2. Empty token clears the subdomain cookie (Anonymous mode) and redirects to /.
	clearReq, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/__catsco_dev_login?token=", nil)
	clearReq.Host = "private-dev-handoff.artifact.localhost"
	clearResp, err := noRedirect.Do(clearReq)
	if err != nil {
		t.Fatalf("GET /__catsco_dev_login?token=: %v", err)
	}
	_ = clearResp.Body.Close()
	if clearResp.StatusCode != http.StatusFound {
		t.Fatalf("dev logout status = %d, want 302", clearResp.StatusCode)
	}
	var cleared *http.Cookie
	for _, c := range clearResp.Cookies() {
		if c.Name == "catsco_session" {
			cleared = c
		}
	}
	if cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("expected expired catsco_session cookie, got %+v", cleared)
	}

	// 3. Invalid dev token is rejected with 401 and sets no cookie.
	badReq, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/__catsco_dev_login?token=bogus", nil)
	badReq.Host = "private-dev-handoff.artifact.localhost"
	badResp, err := noRedirect.Do(badReq)
	if err != nil {
		t.Fatalf("GET /__catsco_dev_login?token=bogus: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized || len(badResp.Cookies()) != 0 {
		t.Fatalf("expected 401 with no cookies for bogus dev token, got %d cookies=%v", badResp.StatusCode, badResp.Cookies())
	}

	// 4. Production verifier never honors /__catsco_dev_login.
	prodDataDir := t.TempDir()
	prodStore, err := store.OpenSQLite(filepath.Join(prodDataDir, "prod.db"))
	if err != nil {
		t.Fatalf("open prod sqlite: %v", err)
	}
	t.Cleanup(func() { _ = prodStore.Close() })
	if _, err := prodStore.CreateArtifact(context.Background(), contract.Artifact{
		ID:         "art_prod_1",
		Slug:       "prod-private",
		OwnerID:    "alice",
		Title:      "Prod Private",
		Visibility: contract.VisibilityPrivate,
	}); err != nil {
		t.Fatalf("seed prod artifact: %v", err)
	}
	prodPipe := release.NewPipeline(release.Config{
		Store:   prodStore,
		DataDir: prodDataDir,
	})
	prodSrv := server.New(server.Config{
		Domain:   "localhost",
		Scheme:   "http",
		Store:    prodStore,
		Auth:     prodOnlyVerifier{},
		Pipeline: prodPipe,
	})
	prodTS := httptest.NewServer(prodSrv)
	t.Cleanup(prodTS.Close)

	prodReq, _ := http.NewRequest(http.MethodGet, prodTS.URL+"/__catsco_dev_login?token=alice-token", nil)
	prodReq.Host = "prod-private.artifact.localhost"
	prodResp, err := noRedirect.Do(prodReq)
	if err != nil {
		t.Fatalf("prod /__catsco_dev_login: %v", err)
	}
	_ = prodResp.Body.Close()
	if prodResp.StatusCode != http.StatusUnauthorized || len(prodResp.Cookies()) != 0 {
		t.Fatalf("expected production server to reject /__catsco_dev_login with 401 and no cookies, got %d cookies=%v", prodResp.StatusCode, prodResp.Cookies())
	}
}

func TestControlPlaneUIConfigSignInOrigin(t *testing.T) {
	t.Run("exposes sanitized scheme+host origin from HandoffURL without leaking path, query, or secrets", func(t *testing.T) {
		dataDir := t.TempDir()
		st, err := store.OpenSQLite(filepath.Join(dataDir, "ui-cfg.db"))
		if err != nil {
			t.Fatalf("OpenSQLite: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })

		const secretVal = "super-secret-handoff-key-never-leak"
		ts := httptest.NewServer(server.New(server.Config{
			Store:         st,
			Auth:          prodOnlyVerifier{},
			Pipeline:      release.NewPipeline(release.Config{Store: st, DataDir: dataDir}),
			Domain:        "catsco.cc",
			Scheme:        "https",
			HandoffSecret: secretVal,
			HandoffURL:    "https://login.custom.example:8443/auth/artifact-handoff?token=secret-query",
		}))
		t.Cleanup(ts.Close)

		resp, err := http.Get(ts.URL + "/v1/ui/config")
		if err != nil {
			t.Fatalf("GET /v1/ui/config: %v", err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /v1/ui/config status = %d, want 200", resp.StatusCode)
		}
		body := string(raw)
		for _, forbidden := range []string{secretVal, "artifact-handoff", "secret-query"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("GET /v1/ui/config leaked sensitive/path data %q in %s", forbidden, body)
			}
		}
		var cfg contract.UIConfigResponse
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatalf("decode UIConfigResponse: %v", err)
		}
		if cfg.SignInOrigin != "https://login.custom.example:8443" {
			t.Fatalf("sign_in_origin = %q, want %q", cfg.SignInOrigin, "https://login.custom.example:8443")
		}
	})

	t.Run("returns empty sign_in_origin when HandoffURL is unset", func(t *testing.T) {
		h := newTestHarness(t, nil)
		resp, err := h.client.Get(h.srv.URL + "/v1/ui/config")
		if err != nil {
			t.Fatalf("GET /v1/ui/config: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /v1/ui/config status = %d, want 200", resp.StatusCode)
		}
		var cfg contract.UIConfigResponse
		if err := json.NewDecoder(resp.Body).Decode(&cfg); err != nil {
			t.Fatalf("decode UIConfigResponse: %v", err)
		}
		if cfg.SignInOrigin != "" {
			t.Fatalf("sign_in_origin = %q, want empty", cfg.SignInOrigin)
		}
	})
}

func TestControlPlaneAnonymousSignInCTAAndJSValidity(t *testing.T) {
	h := newTestHarness(t, nil)

	fetchText := func(path string) string {
		t.Helper()
		resp, err := h.client.Get(h.srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, resp.StatusCode)
		}
		return string(raw)
	}

	indexHTML := fetchText("/")
	for _, marker := range []string{`id="catscompany-signin-link"`, `id="signin-notice"`} {
		if !strings.Contains(indexHTML, marker) {
			t.Fatalf("GET / HTML missing anonymous sign-in marker %q", marker)
		}
	}

	cliAuthHTML := fetchText("/cli-auth")
	for _, marker := range []string{`id="catscompany-signin-link"`, `id="signin-notice"`, `data-i18n="signin_domain_note"`} {
		if !strings.Contains(cliAuthHTML, marker) {
			t.Fatalf("GET /cli-auth HTML missing anonymous sign-in marker %q", marker)
		}
	}

	commonJS := fetchText("/ui/common.js")
	appJS := fetchText("/ui/app.js")
	cliAuthJS := fetchText("/ui/cli-auth.js")

	for _, marker := range []string{
		"resolveSignInOrigin",
		"shouldShowSignInCTA",
		"applySignInCTA",
		"https://app.catsco.cc",
		"https://app.catsco.cn",
		"/v1/ui/config",
	} {
		if !strings.Contains(commonJS, marker) {
			t.Fatalf("/ui/common.js missing expected marker %q", marker)
		}
	}

	for _, marker := range []string{
		"登录 CatsCompany",
		"Sign in via CatsCompany",
		"app.catsco.cc",
		"app.catsco.cn",
		"catscompany-signin-link",
		"signin-notice",
		"applySignInCTA",
	} {
		if !strings.Contains(appJS, marker) {
			t.Fatalf("/ui/app.js missing expected sign-in CTA/note marker %q", marker)
		}
		if !strings.Contains(cliAuthJS, marker) {
			t.Fatalf("/ui/cli-auth.js missing expected sign-in CTA/note marker %q", marker)
		}
	}

	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipping JS syntax and behavioral evaluation")
	}

	tmpDir := t.TempDir()
	for name, content := range map[string]string{
		"common.js":   commonJS,
		"app.js":      appJS,
		"cli-auth.js": cliAuthJS,
	} {
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		cmd := exec.Command(nodeBin, "--check", p)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("node --check %s failed: %v\n%s", name, err, string(out))
		}
	}

	// Behavioral verification of common.js, app.js, and cli-auth.js sign-in CTA logic.
	verifyScript := `
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const commonCode = fs.readFileSync(process.argv[1], "utf8");
const appCode = fs.readFileSync(process.argv[2], "utf8");
const cliAuthCode = fs.readFileSync(process.argv[3], "utf8");

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add: (...cls) => cls.forEach((c) => set.add(c)),
    remove: (...cls) => cls.forEach((c) => set.delete(c)),
    contains: (c) => set.has(c),
    toggle: (c, force) => {
      if (force === undefined) {
        if (set.has(c)) set.delete(c);
        else set.add(c);
      } else if (force) {
        set.add(c);
      } else {
        set.delete(c);
      }
      return set.has(c);
    },
  };
}

function makeEl(id, initialClasses = []) {
  return {
    id,
    href: "",
    value: "",
    textContent: "",
    innerHTML: "",
    checked: false,
    disabled: false,
    className: "",
    dataset: {},
    options: [],
    classList: makeClassList(initialClasses),
    addEventListener: () => {},
    setAttribute: () => {},
    appendChild: () => {},
    querySelectorAll: () => [],
    reset: () => {},
  };
}

// 1. Unit checks for common.js helpers.
{
  const sandbox = {
    URL,
    window: { location: { hostname: "artifacts.catsco.cc" } },
    localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
    document: { documentElement: {}, cookie: "", querySelectorAll: () => [] },
  };
  vm.runInNewContext(commonCode, sandbox);
  const UI = sandbox.window.CatscoUI;

  assert.strictEqual(UI.resolveSignInOrigin("artifacts.catsco.cc", ""), "https://app.catsco.cc");
  assert.strictEqual(UI.resolveSignInOrigin("artifacts.catsco.cn", ""), "https://app.catsco.cn");
  assert.strictEqual(UI.resolveSignInOrigin("artifacts.catsco.cn", "https://app.catsco.cc"), "https://app.catsco.cn");
  assert.strictEqual(UI.resolveSignInOrigin("catsco.cn", "https://custom.example"), "https://app.catsco.cn");
  assert.strictEqual(UI.resolveSignInOrigin("artifacts.custom.example", "https://login.custom.example/ignored"), "https://login.custom.example");
  assert.strictEqual(UI.resolveSignInOrigin("artifacts.custom.example", "javascript:alert(1)"), "https://app.catsco.cc");
  assert.strictEqual(UI.resolveSignInOrigin("artifacts.custom.example", ""), "https://app.catsco.cc");

  assert.strictEqual(UI.shouldShowSignInCTA({ authenticated: false, devMode: false }), true);
  assert.strictEqual(UI.shouldShowSignInCTA({ authenticated: false, devMode: false, whoamiLoaded: false }), false);
  assert.strictEqual(UI.shouldShowSignInCTA({ authenticated: false, devMode: false, whoamiLoaded: true }), true);
  assert.strictEqual(UI.shouldShowSignInCTA({ authenticated: true, devMode: false, whoamiLoaded: true }), false);
  assert.strictEqual(UI.shouldShowSignInCTA({ authenticated: false, devMode: true, whoamiLoaded: true }), false);

  const linkEl = makeEl("catscompany-signin-link", ["hidden"]);
  const noticeEl = makeEl("signin-notice", ["hidden"]);
  UI.applySignInCTA({
    linkEl,
    noticeEl,
    authenticated: false,
    devMode: false,
    whoamiLoaded: false,
    hostname: "artifacts.catsco.cn",
    configuredOrigin: "",
  });
  assert.strictEqual(linkEl.classList.contains("hidden"), true);
  assert.strictEqual(noticeEl.classList.contains("hidden"), true);

  UI.applySignInCTA({
    linkEl,
    noticeEl,
    authenticated: false,
    devMode: false,
    whoamiLoaded: true,
    hostname: "artifacts.catsco.cn",
    configuredOrigin: "",
  });
  assert.strictEqual(linkEl.href, "https://app.catsco.cn");
  assert.strictEqual(linkEl.classList.contains("hidden"), false);
  assert.strictEqual(noticeEl.classList.contains("hidden"), false);
}

function makeJSONResponse(status, data) {
  const text = JSON.stringify(data);
  return {
    ok: status >= 200 && status < 300,
    status,
    json: async () => data,
    text: async () => text,
  };
}

async function flushMicrotasks() {
  for (let i = 0; i < 15; i++) {
    await new Promise((resolve) => setImmediate(resolve));
  }
}

function runPage(scriptCode, opts) {
  const elements = new Map();
  const getEl = (id) => {
    if (!elements.has(id)) {
      const hiddenByDefault = id === "catscompany-signin-link" || id === "signin-notice" || id === "dev-badge" || id === "dev-account-control";
      elements.set(id, makeEl(id, hiddenByDefault ? ["hidden"] : []));
    }
    return elements.get(id);
  };
  const storage = new Map();
  if (opts.storedToken) storage.set("catsco_ui_token", opts.storedToken);

  const sandbox = {
    URL,
    URLSearchParams,
    setTimeout,
    clearTimeout,
    window: {
      location: { hostname: opts.hostname || "artifacts.catsco.cc", search: opts.search || "" },
    },
    localStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v)),
      removeItem: (k) => storage.delete(k),
    },
    document: {
      documentElement: {},
      title: "",
      cookie: "",
      getElementById: (id) => getEl(id),
      querySelectorAll: () => [],
      createElement: () => makeEl("dynamic"),
    },
    fetch: opts.fetch,
  };
  vm.runInNewContext(commonCode, sandbox);
  vm.runInNewContext(scriptCode, sandbox);
  return { getEl };
}

(async () => {
  // 2. app.js: cookie-authenticated user must NEVER see pre-whoami flash of CTA or notice.
  {
    let resolveWhoAmI;
    const whoamiPromise = new Promise((r) => { resolveWhoAmI = r; });
    const { getEl } = runPage(appCode, {
      hostname: "artifacts.catsco.cc",
      storedToken: "",
      fetch: async (url) => {
        if (url === "/v1/dev/context") return makeJSONResponse(404, { error: "not found" });
        if (url === "/v1/ui/config") return makeJSONResponse(200, { sign_in_origin: "" });
        if (url === "/v1/whoami") return whoamiPromise;
        if (url.startsWith("/v1/apps")) return makeJSONResponse(200, { artifacts: [] });
        return makeJSONResponse(200, {});
      },
    });
    await flushMicrotasks();
    // Before /v1/whoami resolves, both CTA and notice must remain hidden (no flash).
    assert.strictEqual(getEl("catscompany-signin-link").classList.contains("hidden"), true, "CTA flashed before whoami resolved");
    assert.strictEqual(getEl("signin-notice").classList.contains("hidden"), true, "signin-notice flashed before whoami resolved");

    resolveWhoAmI(makeJSONResponse(200, { authenticated: true, user_id: "u1", display_name: "Alice" }));
    await flushMicrotasks();
    assert.strictEqual(getEl("catscompany-signin-link").classList.contains("hidden"), true, "CTA shown for cookie-authenticated user");
    assert.strictEqual(getEl("signin-notice").classList.contains("hidden"), true, "signin-notice shown for cookie-authenticated user");
  }

  // 3. app.js: expired/revoked localStorage token must still show CTA and #signin-notice once whoami fails/returns unauthenticated.
  {
    const { getEl } = runPage(appCode, {
      hostname: "artifacts.catsco.cn",
      storedToken: "revoked-localstorage-token",
      fetch: async (url) => {
        if (url === "/v1/dev/context") return makeJSONResponse(404, { error: "not found" });
        if (url === "/v1/ui/config") return makeJSONResponse(200, { sign_in_origin: "" });
        if (url === "/v1/whoami") return makeJSONResponse(401, { error: "unauthorized" });
        if (url.startsWith("/v1/apps")) return makeJSONResponse(200, { artifacts: [] });
        return makeJSONResponse(200, {});
      },
    });
    await flushMicrotasks();
    assert.strictEqual(getEl("catscompany-signin-link").classList.contains("hidden"), false, "CTA hidden despite revoked localStorage token");
    assert.strictEqual(getEl("signin-notice").classList.contains("hidden"), false, "signin-notice hidden despite revoked localStorage token");
    assert.strictEqual(getEl("catscompany-signin-link").href, "https://app.catsco.cn");
  }

  // 4. cli-auth.js: toggles both CTA and #signin-notice without pre-whoami flash.
  {
    let resolveWhoAmI;
    const whoamiPromise = new Promise((r) => { resolveWhoAmI = r; });
    const { getEl } = runPage(cliAuthCode, {
      hostname: "artifacts.catsco.cn",
      storedToken: "revoked-token",
      fetch: async (url) => {
        if (url === "/v1/dev/context") return makeJSONResponse(404, { error: "not found" });
        if (url === "/v1/ui/config") return makeJSONResponse(200, { sign_in_origin: "" });
        if (url === "/v1/whoami") return whoamiPromise;
        return makeJSONResponse(200, {});
      },
    });
    await flushMicrotasks();
    assert.strictEqual(getEl("catscompany-signin-link").classList.contains("hidden"), true, "cli-auth CTA flashed before whoami");
    assert.strictEqual(getEl("signin-notice").classList.contains("hidden"), true, "cli-auth notice flashed before whoami");

    resolveWhoAmI(makeJSONResponse(401, { error: "unauthorized" }));
    await flushMicrotasks();
    assert.strictEqual(getEl("catscompany-signin-link").classList.contains("hidden"), false, "cli-auth CTA should be visible when unauthenticated");
    assert.strictEqual(getEl("signin-notice").classList.contains("hidden"), false, "cli-auth signin-notice should be visible when unauthenticated");
    assert.strictEqual(getEl("catscompany-signin-link").href, "https://app.catsco.cn");
  }
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
`
	cmd := exec.Command(nodeBin, "-e", verifyScript,
		filepath.Join(tmpDir, "common.js"),
		filepath.Join(tmpDir, "app.js"),
		filepath.Join(tmpDir, "cli-auth.js"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("webui sign-in behavior check failed: %v\n%s", err, string(out))
	}
}
