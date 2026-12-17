package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func TestPATLifecycleWhoAmIAndRevocationIsolation(t *testing.T) {
	h := newTestHarness(t, nil)

	// 1. Unauthenticated /v1/whoami and /v1/tokens return 401.
	resp := h.doJSON(http.MethodGet, "/v1/whoami", "", nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /v1/whoami = %d, want 401", resp.StatusCode)
	}

	resp = h.doJSON(http.MethodPost, "/v1/tokens", "", contract.CreateTokenRequest{Label: "anon"})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST /v1/tokens = %d, want 401", resp.StatusCode)
	}

	// 2. Alice creates two independent PATs (e.g. MacBook + XiaoBa).
	createResp1 := h.doJSON(http.MethodPost, "/v1/tokens", "alice-token", contract.CreateTokenRequest{
		Label: "MacBook Pro",
	})
	if createResp1.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/tokens #1 = %d, want 201", createResp1.StatusCode)
	}
	pat1 := decodeJSON[contract.CreateTokenResponse](t, createResp1)
	if !strings.HasPrefix(pat1.Token, contract.PATPrefix) || len(pat1.Token) < 40 {
		t.Fatalf("unexpected PAT format: %q", pat1.Token)
	}
	if pat1.ID == "" || pat1.UserID != "user-alice" || pat1.Label != "MacBook Pro" || pat1.TokenPrefix == "" {
		t.Fatalf("unexpected PAT metadata: %+v", pat1)
	}

	createResp2 := h.doJSON(http.MethodPost, "/v1/tokens", "alice-token", contract.CreateTokenRequest{
		Label: "XiaoBa Cloud",
	})
	if createResp2.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/tokens #2 = %d, want 201", createResp2.StatusCode)
	}
	pat2 := decodeJSON[contract.CreateTokenResponse](t, createResp2)
	if pat2.Token == pat1.Token || pat2.ID == pat1.ID {
		t.Fatalf("expected distinct PATs, got identical values")
	}

	// 3. GET /v1/whoami works with PAT and identifies auth_method=pat + token metadata.
	whoResp := h.doJSON(http.MethodGet, "/v1/whoami", pat1.Token, nil)
	if whoResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/whoami with PAT = %d, want 200", whoResp.StatusCode)
	}
	who := decodeJSON[contract.WhoAmIResponse](t, whoResp)
	if !who.Authenticated || who.UserID != "user-alice" || who.DisplayName != "Alice" || who.AuthMethod != contract.AuthMethodPAT || who.TokenID != pat1.ID || who.TokenLabel != "MacBook Pro" {
		t.Fatalf("unexpected whoami response: %+v", who)
	}

	// 4. GET /v1/tokens returns both active tokens without raw secrets, with last_used_at set on pat1.
	listResp := h.doJSON(http.MethodGet, "/v1/tokens", pat1.Token, nil)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/tokens = %d, want 200", listResp.StatusCode)
	}
	listBody := decodeJSON[contract.ListTokensResponse](t, listResp)
	if len(listBody.Tokens) != 2 {
		t.Fatalf("expected 2 active tokens for alice, got %d", len(listBody.Tokens))
	}
	var foundPat1LastUsed bool
	for _, tok := range listBody.Tokens {
		if tok.ID == pat1.ID && tok.LastUsedAt != nil {
			foundPat1LastUsed = true
		}
	}
	if !foundPat1LastUsed {
		t.Fatalf("expected last_used_at populated for pat1 after use, got %+v", listBody.Tokens)
	}

	// 5. Bob cannot see or revoke Alice's PATs.
	bobList := decodeJSON[contract.ListTokensResponse](t, h.doJSON(http.MethodGet, "/v1/tokens", "bob-token", nil))
	if len(bobList.Tokens) != 0 {
		t.Fatalf("expected 0 tokens for bob, got %d", len(bobList.Tokens))
	}
	bobDel := h.doJSON(http.MethodDelete, "/v1/tokens/"+pat1.ID, "bob-token", nil)
	_ = bobDel.Body.Close()
	if bobDel.StatusCode != http.StatusForbidden {
		t.Fatalf("bob DELETE alice token = %d, want 403", bobDel.StatusCode)
	}

	// 6. Alice revokes pat1 -> pat1 immediately stops working (even if a valid cookie is also present!),
	// while pat2 continues working uninterrupted.
	delResp := h.doJSON(http.MethodDelete, "/v1/tokens/"+pat1.ID, "alice-token", nil)
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /v1/tokens/%s = %d, want 204", pat1.ID, delResp.StatusCode)
	}

	revokedReq, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/v1/whoami", nil)
	revokedReq.Header.Set("Authorization", "Bearer "+pat1.Token)
	revokedReq.Header.Set("Cookie", "catsco_session=alice-token")
	revokedResp, err := h.client.Do(revokedReq)
	if err != nil {
		t.Fatalf("whoami with revoked PAT + cookie: %v", err)
	}
	_ = revokedResp.Body.Close()
	if revokedResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected revoked PAT to return 401 (no cookie fallback), got %d", revokedResp.StatusCode)
	}

	// pat2 still works!
	who2Resp := h.doJSON(http.MethodGet, "/v1/whoami", pat2.Token, nil)
	if who2Resp.StatusCode != http.StatusOK {
		t.Fatalf("expected pat2 still valid after pat1 revoked, got %d", who2Resp.StatusCode)
	}
	_ = who2Resp.Body.Close()

	// GET /v1/tokens now lists only pat2.
	afterList := decodeJSON[contract.ListTokensResponse](t, h.doJSON(http.MethodGet, "/v1/tokens", pat2.Token, nil))
	if len(afterList.Tokens) != 1 || afterList.Tokens[0].ID != pat2.ID {
		t.Fatalf("expected only pat2 remaining, got %+v", afterList.Tokens)
	}
}

func TestMultiDevicePATPortabilityAcrossRESTGitAndActions(t *testing.T) {
	var lastHeaders http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"path":"` + r.URL.Path + `"}`))
	}))
	t.Cleanup(upstream.Close)

	driver := newFakeRuntimeDriver(upstream.URL)
	gh := newGitTestHarness(t, driver)

	// Issue two distinct PATs for Alice (representing two independent Harnesses/devices).
	pat1 := decodeJSON[contract.CreateTokenResponse](t, gh.doJSON(http.MethodPost, "/v1/tokens", "alice-token", contract.CreateTokenRequest{
		Label: "Claude Code Laptop",
	}))
	pat2 := decodeJSON[contract.CreateTokenResponse](t, gh.doJSON(http.MethodPost, "/v1/tokens", "alice-token", contract.CreateTokenRequest{
		Label: "XiaoBa Cloud",
	}))

	// Device 1 (pat1) creates a private dynamic Artifact and deploys v1.
	createResp := gh.doJSON(http.MethodPost, "/v1/apps", pat1.Token, contract.CreateArtifactRequest{
		Slug:       "multi-device-app",
		Title:      "Multi Device App",
		Visibility: contract.VisibilityPrivate,
	})
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create artifact with pat1 = %d, want 201", createResp.StatusCode)
	}
	art := decodeJSON[contract.Artifact](t, createResp)

	manifestV1 := `{
		"title": "Multi Device App",
		"start": "node server.js",
		"actions": [
			{"name": "admin_ping", "method": "POST", "path": "/api/admin-ping", "auth": "owner"}
		]
	}`
	dep1Resp := gh.deployRaw(art.ID, pat1.Token, "application/gzip", makeTarGz(t, map[string]string{
		"artifact.json": manifestV1,
		"server.js":     "// v1",
	}))
	if dep1Resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy v1 with pat1 = %d, want 201", dep1Resp.StatusCode)
	}
	v1 := decodeJSON[contract.DeployResponse](t, dep1Resp)

	// Device 2 (pat2) lists Alice's Artifacts and sees it.
	listed := decodeJSON[contract.ListArtifactsResponse](t, gh.doJSON(http.MethodGet, "/v1/apps?mine=true", pat2.Token, nil))
	if len(listed.Artifacts) != 1 || listed.Artifacts[0].ID != art.ID {
		t.Fatalf("pat2 expected to list alice's artifact %s, got %+v", art.ID, listed.Artifacts)
	}

	// Device 2 (pat2) git clones and git pushes a new Release (v2).
	cloneDir := filepath.Join(t.TempDir(), "clone-pat2")
	cloneURL := withBasicAuthURL(t, art.GitURL, "x-access-token", pat2.Token)
	mustRunGit(t, "", "clone", cloneURL, cloneDir)
	if err := os.WriteFile(filepath.Join(cloneDir, "server.js"), []byte("// v2 from pat2\n"), 0o644); err != nil {
		t.Fatalf("write server.js: %v", err)
	}
	mustRunGit(t, cloneDir, "add", "server.js")
	mustRunGit(t, cloneDir, "commit", "-m", "update from device 2")
	mustRunGit(t, cloneDir, "push", "origin", "HEAD")

	// Device 2 (pat2) deploys v3 via upload and rolls back to v1.
	dep3Resp := gh.deployRaw(art.ID, pat2.Token, "application/gzip", makeTarGz(t, map[string]string{
		"artifact.json": manifestV1,
		"server.js":     "// v3 from pat2",
	}))
	if dep3Resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy v3 with pat2 = %d, want 201", dep3Resp.StatusCode)
	}
	v3 := decodeJSON[contract.DeployResponse](t, dep3Resp)
	if v3.Release.Version != 3 {
		t.Fatalf("expected v3, got version %d", v3.Release.Version)
	}

	rbResp := gh.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/rollback", pat2.Token, contract.RollbackRequest{
		ReleaseID: v1.Release.ID,
	})
	if rbResp.StatusCode != http.StatusOK {
		t.Fatalf("rollback with pat2 = %d, want 200", rbResp.StatusCode)
	}
	rb := decodeJSON[contract.RollbackResponse](t, rbResp)
	if rb.Artifact.LiveReleaseID != v1.Release.ID {
		t.Fatalf("expected live_release_id=%s after rollback, got %s", v1.Release.ID, rb.Artifact.LiveReleaseID)
	}

	// Device 2 (pat2) invokes the owner-only Action and receives trusted owner headers (no raw PAT forwarded).
	actResp := gh.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/admin_ping", pat2.Token, map[string]string{"msg": "hi"})
	if actResp.StatusCode != http.StatusOK {
		t.Fatalf("invoke owner action with pat2 = %d, want 200: %s", actResp.StatusCode, readBody(t, actResp))
	}
	_ = actResp.Body.Close()
	if lastHeaders.Get(contract.HeaderUserID) != "user-alice" || lastHeaders.Get(contract.HeaderIsOwner) != "true" || lastHeaders.Get(contract.HeaderActorType) != string(contract.ActorTypeAgent) {
		t.Fatalf("unexpected stamped action headers: %+v", lastHeaders)
	}
	if lastHeaders.Get("Authorization") != "" {
		t.Fatalf("PAT Authorization header leaked to Artifact container: %q", lastHeaders.Get("Authorization"))
	}

	// Revoke pat1 -> pat1 immediately fails on REST, Action, and Git Smart HTTP, while pat2 keeps working.
	delResp := gh.doJSON(http.MethodDelete, "/v1/tokens/"+pat1.ID, pat2.Token, nil)
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke pat1 = %d, want 204", delResp.StatusCode)
	}

	for _, check := range []struct {
		name   string
		method string
		path   string
	}{
		{"REST get artifact", http.MethodGet, "/v1/apps/" + art.ID},
		{"Action invoke", http.MethodPost, "/v1/apps/" + art.ID + "/actions/admin_ping"},
	} {
		r := gh.doJSON(check.method, check.path, pat1.Token, nil)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s with revoked pat1 = %d, want 401", check.name, r.StatusCode)
		}
	}

	revokedCloneURL := withBasicAuthURL(t, art.GitURL, "x-access-token", pat1.Token)
	if out, err := runGit(t, "", "clone", revokedCloneURL, filepath.Join(t.TempDir(), "revoked-clone")); err == nil {
		t.Fatalf("expected git clone with revoked pat1 to fail, succeeded: %s", out)
	}

	// pat2 still clones and invokes Actions cleanly.
	stillValidCloneURL := withBasicAuthURL(t, art.GitURL, "x-access-token", pat2.Token)
	mustRunGit(t, "", "clone", stillValidCloneURL, filepath.Join(t.TempDir(), "pat2-still-valid"))
	act2Resp := gh.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/admin_ping", pat2.Token, map[string]string{"msg": "still works"})
	if act2Resp.StatusCode != http.StatusOK {
		t.Fatalf("pat2 action after pat1 revoke = %d, want 200", act2Resp.StatusCode)
	}
	_ = act2Resp.Body.Close()
}

func TestPATFriendVisibilityAcrossDevAndHTTPVerifier(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"visitor":"` + r.Header.Get(contract.HeaderUserID) + `"}`))
	}))
	t.Cleanup(upstream.Close)

	driver := newFakeRuntimeDriver(upstream.URL)
	gh := newGitTestHarness(t, driver)

	// Alice creates a friends-only Artifact; Bob is Alice's friend, Carol is not.
	art := gh.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-friends-pat",
		Title:      "Alice Friends App",
		Visibility: contract.VisibilityFriends,
	})
	manifest := `{
		"title": "Alice Friends App",
		"start": "node server.js",
		"actions": [
			{"name": "greet", "method": "POST", "path": "/api/greet"}
		]
	}`
	depResp := gh.deployRaw(art.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
		"artifact.json": manifest,
		"server.js":     "// friends app",
	}))
	if depResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy friends app = %d, want 201", depResp.StatusCode)
	}
	_ = depResp.Body.Close()

	bobPAT := decodeJSON[contract.CreateTokenResponse](t, gh.doJSON(http.MethodPost, "/v1/tokens", "bob-token", contract.CreateTokenRequest{Label: "Bob CLI"})).Token
	carolPAT := decodeJSON[contract.CreateTokenResponse](t, gh.doJSON(http.MethodPost, "/v1/tokens", "carol-token", contract.CreateTokenRequest{Label: "Carol CLI"})).Token

	// Bob (friend) sees it in GET /v1/apps, GET /v1/apps/{id}, access check, Action, git clone, and subdomain.
	bobApps := decodeJSON[contract.ListArtifactsResponse](t, gh.doJSON(http.MethodGet, "/v1/apps", bobPAT, nil))
	if len(bobApps.Artifacts) != 1 || bobApps.Artifacts[0].ID != art.ID {
		t.Fatalf("expected bob PAT to see friends artifact in list, got %+v", bobApps.Artifacts)
	}
	if r := gh.doJSON(http.MethodGet, "/v1/apps/"+art.ID, bobPAT, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("bob PAT GET artifact = %d, want 200", r.StatusCode)
	} else {
		_ = r.Body.Close()
	}
	if r := gh.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/greet", bobPAT, map[string]string{}); r.StatusCode != http.StatusOK {
		t.Fatalf("bob PAT invoke action = %d, want 200", r.StatusCode)
	} else {
		_ = r.Body.Close()
	}
	mustRunGit(t, "", "clone", withBasicAuthURL(t, art.GitURL, "x-access-token", bobPAT), filepath.Join(t.TempDir(), "bob-clone"))

	subReq, _ := http.NewRequest(http.MethodGet, gh.srv.URL+"/", nil)
	subReq.Host = art.Slug + ".artifact.localhost"
	subReq.Header.Set("Authorization", "Bearer "+bobPAT)
	subResp, err := gh.client.Do(subReq)
	if err != nil {
		t.Fatalf("bob PAT subdomain GET: %v", err)
	}
	subBody, _ := io.ReadAll(subResp.Body)
	_ = subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK || !strings.Contains(string(subBody), `"user-bob"`) {
		t.Fatalf("bob PAT subdomain GET = %d %s, want 200 with user-bob", subResp.StatusCode, string(subBody))
	}

	// Bob still cannot write/delete Alice's Artifact.
	if r := gh.doJSON(http.MethodDelete, "/v1/apps/"+art.ID, bobPAT, nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("bob PAT DELETE alice artifact = %d, want 403", r.StatusCode)
	} else {
		_ = r.Body.Close()
	}

	// Carol (non-friend) is blocked everywhere.
	carolApps := decodeJSON[contract.ListArtifactsResponse](t, gh.doJSON(http.MethodGet, "/v1/apps", carolPAT, nil))
	if len(carolApps.Artifacts) != 0 {
		t.Fatalf("expected carol PAT to see 0 artifacts, got %+v", carolApps.Artifacts)
	}
	for _, path := range []string{"/v1/apps/" + art.ID, "/v1/apps/" + art.ID + "/access"} {
		r := gh.doJSON(http.MethodGet, path, carolPAT, nil)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("carol PAT GET %s = %d, want 403", path, r.StatusCode)
		}
	}
	if r := gh.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/actions/greet", carolPAT, map[string]string{}); r.StatusCode != http.StatusForbidden {
		t.Fatalf("carol PAT invoke action = %d, want 403", r.StatusCode)
	} else {
		_ = r.Body.Close()
	}
	if _, err := runGit(t, "", "clone", withBasicAuthURL(t, art.GitURL, "x-access-token", carolPAT), filepath.Join(t.TempDir(), "carol-clone")); err == nil {
		t.Fatal("expected carol PAT git clone on friends artifact to fail")
	}

	// Verify HTTPVerifier seam forwards user_id + friend_of_owner for PAT callers too.
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer upstream-alice" {
			_ = json.NewEncoder(w).Encode(auth.Identity{Authenticated: true, UserID: "u-alice", DisplayName: "Alice"})
			return
		}
		if r.Header.Get("Authorization") == "Bearer upstream-bob" {
			_ = json.NewEncoder(w).Encode(auth.Identity{Authenticated: true, UserID: "u-bob", DisplayName: "Bob"})
			return
		}
		if r.Header.Get("Authorization") == "Bearer upstream-carol" {
			_ = json.NewEncoder(w).Encode(auth.Identity{Authenticated: true, UserID: "u-carol", DisplayName: "Carol"})
			return
		}
		if uid := r.URL.Query().Get("user_id"); uid != "" && r.URL.Query().Get("friend_of_owner") != "" {
			_ = json.NewEncoder(w).Encode(auth.Identity{
				Authenticated: true,
				UserID:        uid,
				IsFriend:      uid == "u-bob" && r.URL.Query().Get("friend_of_owner") == "u-alice",
			})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(authSrv.Close)

	httpDataDir := t.TempDir()
	httpStore, err := store.OpenSQLite(filepath.Join(httpDataDir, "http-auth.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = httpStore.Close() })

	httpSrv := httptest.NewServer(server.New(server.Config{
		Store:    httpStore,
		Auth:     auth.NewHTTPVerifier(authSrv.URL, authSrv.Client()),
		Pipeline: release.NewPipeline(release.Config{Store: httpStore, DataDir: httpDataDir}),
		Domain:   "localhost",
		Scheme:   "http",
	}))
	t.Cleanup(httpSrv.Close)

	doHTTP := func(method, path, token string, body any) *http.Response {
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = strings.NewReader(string(b))
		}
		req, _ := http.NewRequest(method, httpSrv.URL+path, r)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := httpSrv.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	httpArt := decodeJSON[contract.Artifact](t, doHTTP(http.MethodPost, "/v1/apps", "upstream-alice", contract.CreateArtifactRequest{
		Slug:       "http-friends-app",
		Title:      "HTTP Friends App",
		Visibility: contract.VisibilityFriends,
	}))
	httpBobPAT := decodeJSON[contract.CreateTokenResponse](t, doHTTP(http.MethodPost, "/v1/tokens", "upstream-bob", contract.CreateTokenRequest{Label: "Bob HTTP PAT"})).Token
	httpCarolPAT := decodeJSON[contract.CreateTokenResponse](t, doHTTP(http.MethodPost, "/v1/tokens", "upstream-carol", contract.CreateTokenRequest{Label: "Carol HTTP PAT"})).Token

	if r := doHTTP(http.MethodGet, "/v1/apps/"+httpArt.ID, httpBobPAT, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("HTTPVerifier bob PAT GET friends app = %d, want 200", r.StatusCode)
	} else {
		_ = r.Body.Close()
	}
	if r := doHTTP(http.MethodGet, "/v1/apps/"+httpArt.ID, httpCarolPAT, nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("HTTPVerifier carol PAT GET friends app = %d, want 403", r.StatusCode)
	} else {
		_ = r.Body.Close()
	}
}

func TestDeviceFlowEndToEndAndReplayRejection(t *testing.T) {
	h := newTestHarness(t, nil)

	// 1. Start Device Flow (unauthenticated CLI).
	startResp := h.doJSON(http.MethodPost, "/v1/auth/device/start", "", contract.DeviceStartRequest{
		Label: "My Dev Laptop",
	})
	if startResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/auth/device/start = %d, want 200", startResp.StatusCode)
	}
	started := decodeJSON[contract.DeviceStartResponse](t, startResp)
	if started.DeviceCode == "" || len(started.UserCode) < 8 || started.ExpiresIn <= 0 || started.Interval <= 0 {
		t.Fatalf("unexpected start response: %+v", started)
	}
	wantVerifySuffix := "/cli-auth?code=" + started.UserCode
	if !strings.HasSuffix(started.VerificationURL, wantVerifySuffix) {
		t.Fatalf("verification_url = %q, want suffix %q", started.VerificationURL, wantVerifySuffix)
	}

	// 2. Poll before approval -> pending, no token.
	poll1Resp := h.doJSON(http.MethodPost, "/v1/auth/device/poll", "", contract.DevicePollRequest{
		DeviceCode: started.DeviceCode,
	})
	if poll1Resp.StatusCode != http.StatusOK {
		t.Fatalf("pending poll status = %d, want 200", poll1Resp.StatusCode)
	}
	poll1 := decodeJSON[contract.DevicePollResponse](t, poll1Resp)
	if poll1.Status != contract.DeviceCodeStatusPending || poll1.Token != "" {
		t.Fatalf("expected pending with empty token, got %+v", poll1)
	}

	// 3. Unauthenticated approve -> 401.
	unauthApprove := h.doJSON(http.MethodPost, "/v1/auth/device/approve", "", contract.DeviceApproveRequest{
		UserCode: started.UserCode,
	})
	_ = unauthApprove.Body.Close()
	if unauthApprove.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated approve = %d, want 401", unauthApprove.StatusCode)
	}

	// 4. Signed-in browser (cookie auth, lowercase user_code without hyphen) approves!
	rawCodeNoHyphen := strings.ToLower(strings.ReplaceAll(started.UserCode, "-", ""))
	approveBody, _ := json.Marshal(contract.DeviceApproveRequest{
		UserCode: rawCodeNoHyphen,
		Label:    "Alice MacBook CLI",
	})
	approveReq, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/auth/device/approve", strings.NewReader(string(approveBody)))
	approveReq.Header.Set("Content-Type", "application/json")
	approveReq.Header.Set("Cookie", "catsco_session=alice-token")
	approveResp, err := h.client.Do(approveReq)
	if err != nil {
		t.Fatalf("POST /v1/auth/device/approve: %v", err)
	}
	if approveResp.StatusCode != http.StatusOK {
		t.Fatalf("signed-in approve = %d, want 200: %s", approveResp.StatusCode, readBody(t, approveResp))
	}
	approved := decodeJSON[contract.DeviceApproveResponse](t, approveResp)
	if approved.Status != contract.DeviceCodeStatusApproved || approved.UserID != "user-alice" || approved.TokenID == "" || approved.Label != "Alice MacBook CLI" {
		t.Fatalf("unexpected approve response: %+v", approved)
	}

	// 5. Duplicate approve is rejected with 409 Conflict.
	dupApprove := h.doJSON(http.MethodPost, "/v1/auth/device/approve", "alice-token", contract.DeviceApproveRequest{
		UserCode: started.UserCode,
	})
	_ = dupApprove.Body.Close()
	if dupApprove.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate approve = %d, want 409", dupApprove.StatusCode)
	}

	// 6. First poll after approval receives the PAT once.
	poll2Resp := h.doJSON(http.MethodPost, "/v1/auth/device/poll", "", contract.DevicePollRequest{
		DeviceCode: started.DeviceCode,
	})
	if poll2Resp.StatusCode != http.StatusOK {
		t.Fatalf("approved poll status = %d, want 200", poll2Resp.StatusCode)
	}
	poll2 := decodeJSON[contract.DevicePollResponse](t, poll2Resp)
	if poll2.Status != contract.DeviceCodeStatusApproved || !strings.HasPrefix(poll2.Token, contract.PATPrefix) || poll2.TokenID != approved.TokenID || poll2.UserID != "user-alice" || poll2.Label != "Alice MacBook CLI" {
		t.Fatalf("unexpected approved poll response: %+v", poll2)
	}

	// 7. Minted PAT immediately authenticates GET /v1/whoami and is listed in GET /v1/tokens.
	whoResp := h.doJSON(http.MethodGet, "/v1/whoami", poll2.Token, nil)
	if whoResp.StatusCode != http.StatusOK {
		t.Fatalf("whoami with device-flow PAT = %d, want 200", whoResp.StatusCode)
	}
	who := decodeJSON[contract.WhoAmIResponse](t, whoResp)
	if !who.Authenticated || who.UserID != "user-alice" || who.TokenID != poll2.TokenID {
		t.Fatalf("unexpected whoami for device PAT: %+v", who)
	}

	// 8. Replay poll MUST be rejected (410 Gone) and never return a token.
	replayResp := h.doJSON(http.MethodPost, "/v1/auth/device/poll", "", contract.DevicePollRequest{
		DeviceCode: started.DeviceCode,
	})
	replayBody := readBody(t, replayResp)
	if replayResp.StatusCode != http.StatusGone {
		t.Fatalf("replay poll status = %d, want 410: %s", replayResp.StatusCode, replayBody)
	}
	if strings.Contains(replayBody, contract.PATPrefix) {
		t.Fatalf("replay poll leaked PAT in body: %s", replayBody)
	}

	// 9. Expired device code: approve returns 410, poll returns status=expired with no token.
	if _, err := h.store.CreateDeviceCode(t.Context(), store.DeviceCodeRecord{
		DeviceCode: "expired_dev_code_1",
		UserCode:   "EXPD-1234",
		Label:      "Expired CLI",
		ExpiresAt:  time.Now().UTC().Add(-1 * time.Minute),
	}); err != nil {
		t.Fatalf("seed expired device code: %v", err)
	}
	expApprove := h.doJSON(http.MethodPost, "/v1/auth/device/approve", "alice-token", contract.DeviceApproveRequest{
		UserCode: "EXPD-1234",
	})
	_ = expApprove.Body.Close()
	if expApprove.StatusCode != http.StatusGone {
		t.Fatalf("expired approve status = %d, want 410", expApprove.StatusCode)
	}

	expPollResp := h.doJSON(http.MethodPost, "/v1/auth/device/poll", "", contract.DevicePollRequest{
		DeviceCode: "expired_dev_code_1",
	})
	if expPollResp.StatusCode != http.StatusOK {
		t.Fatalf("expired poll status = %d, want 200", expPollResp.StatusCode)
	}
	expPoll := decodeJSON[contract.DevicePollResponse](t, expPollResp)
	if expPoll.Status != contract.DeviceCodeStatusExpired || expPoll.Token != "" {
		t.Fatalf("expected status=expired and empty token, got %+v", expPoll)
	}
}

func TestDeviceStartPrefersRequestHostOverPublicBaseURL(t *testing.T) {
	dataDir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dataDir, "dual-host-device.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	srvHandler := server.New(server.Config{
		Store:         st,
		Auth:          auth.NewDevVerifier(),
		Domain:        "catsco.cc",
		AppDomain:     "app.catsco.fun",
		Scheme:        "https",
		PublicBaseURL: "https://artifacts.catsco.cc",
		HandoffSecret: "test-secret",
	})

	startOnHost := func(host string) contract.DeviceStartResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/auth/device/start", strings.NewReader(`{"label":"Dual Host CLI"}`))
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srvHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/auth/device/start (Host=%q) = %d: %s", host, rec.Code, rec.Body.String())
		}
		var out contract.DeviceStartResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode start response: %v", err)
		}
		return out
	}

	cnResp := startOnHost("artifacts.catsco.cn")
	wantCNPrefix := "https://artifacts.catsco.cn/cli-auth?code="
	if !strings.HasPrefix(cnResp.VerificationURL, wantCNPrefix) {
		t.Fatalf(".cn verification_url = %q, want prefix %q", cnResp.VerificationURL, wantCNPrefix)
	}

	ccResp := startOnHost("artifacts.catsco.cc")
	wantCCPrefix := "https://artifacts.catsco.cc/cli-auth?code="
	if !strings.HasPrefix(ccResp.VerificationURL, wantCCPrefix) {
		t.Fatalf(".cc verification_url = %q, want prefix %q", ccResp.VerificationURL, wantCCPrefix)
	}

	fallbackResp := startOnHost("")
	if !strings.HasPrefix(fallbackResp.VerificationURL, wantCCPrefix) {
		t.Fatalf("empty Host fallback verification_url = %q, want prefix %q", fallbackResp.VerificationURL, wantCCPrefix)
	}
}

func TestDeviceApproveRejectsPAT(t *testing.T) {
	h := newTestHarness(t, nil)

	pat := decodeJSON[contract.CreateTokenResponse](t, h.doJSON(http.MethodPost, "/v1/tokens", "alice-token", contract.CreateTokenRequest{
		Label: "Existing CLI PAT",
	}))
	started := decodeJSON[contract.DeviceStartResponse](t, h.doJSON(http.MethodPost, "/v1/auth/device/start", "", contract.DeviceStartRequest{
		Label: "Second CLI",
	}))

	// Attempting to approve a Device Flow code with a PAT MUST be rejected with 403 pat_cannot_approve_device.
	patApproveResp := h.doJSON(http.MethodPost, "/v1/auth/device/approve", pat.Token, contract.DeviceApproveRequest{
		UserCode: started.UserCode,
	})
	if patApproveResp.StatusCode != http.StatusForbidden {
		t.Fatalf("PAT approve status = %d, want 403: %s", patApproveResp.StatusCode, readBody(t, patApproveResp))
	}
	errPayload := decodeJSON[contract.ErrorResponse](t, patApproveResp)
	if errPayload.Code != "pat_cannot_approve_device" {
		t.Fatalf("PAT approve error code = %q, want %q", errPayload.Code, "pat_cannot_approve_device")
	}

	// Device code remains pending after rejected PAT attempt, and interactive browser session still approves it.
	pollPending := decodeJSON[contract.DevicePollResponse](t, h.doJSON(http.MethodPost, "/v1/auth/device/poll", "", contract.DevicePollRequest{
		DeviceCode: started.DeviceCode,
	}))
	if pollPending.Status != contract.DeviceCodeStatusPending {
		t.Fatalf("expected pending status after rejected PAT approve, got %+v", pollPending)
	}

	approveBody, _ := json.Marshal(contract.DeviceApproveRequest{UserCode: started.UserCode})
	cookieReq, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/auth/device/approve", strings.NewReader(string(approveBody)))
	cookieReq.Header.Set("Content-Type", "application/json")
	cookieReq.Header.Set("Cookie", "catsco_session=alice-token")
	cookieResp, err := h.client.Do(cookieReq)
	if err != nil {
		t.Fatalf("cookie approve: %v", err)
	}
	defer cookieResp.Body.Close()
	if cookieResp.StatusCode != http.StatusOK {
		t.Fatalf("cookie session approve after rejected PAT = %d, want 200", cookieResp.StatusCode)
	}
}

func TestAPIKeysUIAndCLIAuthPageServing(t *testing.T) {
	h := newTestHarness(t, nil)

	// 1. Control Plane Management UI includes bilingual API Keys tab & client integration.
	indexResp, err := h.client.Get(h.srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	indexHTML := readBody(t, indexResp)
	if indexResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", indexResp.StatusCode)
	}
	for _, want := range []string{`data-tab="tokens"`, `id="view-tokens"`, `id="create-token-form"`, `id="tokens-list"`, `/ui/common.js`} {
		if !strings.Contains(indexHTML, want) {
			t.Fatalf("GET / missing API Keys UI marker %q", want)
		}
	}

	commonJSResp, err := h.client.Get(h.srv.URL + "/ui/common.js")
	if err != nil {
		t.Fatalf("GET /ui/common.js: %v", err)
	}
	commonJS := readBody(t, commonJSResp)
	if commonJSResp.StatusCode != http.StatusOK || !strings.Contains(commonJS, "CatscoUI") {
		t.Fatalf("GET /ui/common.js = %d, missing CatscoUI namespace", commonJSResp.StatusCode)
	}

	appJSResp, err := h.client.Get(h.srv.URL + "/ui/app.js")
	if err != nil {
		t.Fatalf("GET /ui/app.js: %v", err)
	}
	appJS := readBody(t, appJSResp)
	for _, want := range []string{"/v1/tokens", "/v1/whoami", "API 密钥", "API Keys"} {
		if !strings.Contains(appJS, want) {
			t.Fatalf("GET /ui/app.js missing expected API Keys marker %q", want)
		}
	}

	// 2. /cli-auth serves the bilingual browser Device Flow approval page on Control Plane.
	cliAuthResp, err := h.client.Get(h.srv.URL + "/cli-auth?code=ABCD-EFGH")
	if err != nil {
		t.Fatalf("GET /cli-auth: %v", err)
	}
	cliAuthHTML := readBody(t, cliAuthResp)
	if cliAuthResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /cli-auth status = %d, want 200", cliAuthResp.StatusCode)
	}
	if ct := cliAuthResp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET /cli-auth Content-Type = %q, want text/html", ct)
	}
	for _, want := range []string{"/ui/common.js", "/ui/cli-auth.js", "/ui/styles.css", `id="device-approve-form"`, `id="device-code-input"`} {
		if !strings.Contains(cliAuthHTML, want) {
			t.Fatalf("GET /cli-auth HTML missing %q", want)
		}
	}

	cliAuthJSResp, err := h.client.Get(h.srv.URL + "/ui/cli-auth.js")
	if err != nil {
		t.Fatalf("GET /ui/cli-auth.js: %v", err)
	}
	cliAuthJS := readBody(t, cliAuthJSResp)
	if cliAuthJSResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /ui/cli-auth.js status = %d, want 200", cliAuthJSResp.StatusCode)
	}
	for _, want := range []string{"/v1/auth/device/approve", "/v1/whoami", "批准", "Approve"} {
		if !strings.Contains(cliAuthJS, want) {
			t.Fatalf("GET /ui/cli-auth.js missing %q", want)
		}
	}

	// 3. Artifact subdomains must NEVER serve /cli-auth Control Plane UI.
	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "cli-auth-isolation",
		Title:      "CLI Auth Isolation",
		Visibility: contract.VisibilityPublic,
	})
	depResp := h.deployRaw(art.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
		"index.html": "<html><body>static-app</body></html>",
	}))
	if depResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy static artifact = %d, want 201", depResp.StatusCode)
	}
	_ = depResp.Body.Close()

	subReq, _ := http.NewRequest(http.MethodGet, h.srv.URL+"/cli-auth", nil)
	subReq.Host = art.Slug + ".artifact.localhost"
	subResp, err := h.client.Do(subReq)
	if err != nil {
		t.Fatalf("subdomain GET /cli-auth: %v", err)
	}
	subBody := readBody(t, subResp)
	if strings.Contains(subBody, "/ui/cli-auth.js") {
		t.Fatalf("subdomain /cli-auth leaked Control Plane approval UI")
	}
}
