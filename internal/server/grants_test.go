package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/chathub"
	"github.com/buildsense-ai/catsco-artifacts/internal/grants"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start.UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type grantTestHarness struct {
	*testHarness
	clock    *fakeClock
	devInbox *chathub.DevInboxClient
	grants   *grants.Service
}

func newGrantTestHarness(t *testing.T, driver runtime.Driver) *grantTestHarness {
	t.Helper()

	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "artifacts.db")
	st, err := store.OpenSQLiteWithOptions(dbPath, store.Options{
		EncryptionKey: "http-seam-test-encryption-key",
	})
	if err != nil {
		t.Fatalf("OpenSQLiteWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	verifier := auth.NewDevVerifier()
	verifier.AddUser("alice-token", "user-alice", "Alice")
	verifier.AddUser("bob-token", "user-bob", "Bob")
	verifier.AddUser("carol-token", "user-carol", "Carol")
	verifier.AddFriend("user-alice", "user-bob")

	clk := newFakeClock(time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC))
	inbox := chathub.NewDevInboxClient()
	grantSvc := grants.NewService(grants.Config{
		Store:          st,
		ChatHub:        inbox,
		GrantBaseURL:   "https://chat.catsco.ai/grants/authorize",
		PlatformSecret: "test-platform-hmac-secret",
		BurstWindow:    time.Minute,
		Now:            clk.Now,
	})

	var ts *httptest.Server
	pipeline := release.NewPipeline(release.Config{
		Store:   st,
		DataDir: dataDir,
		Driver:  driver,
		PlatformURLBuilder: func(artifactID string) (string, string) {
			if ts == nil {
				return "", ""
			}
			return grantSvc.PlatformURLForArtifact(ts.URL, artifactID), grantSvc.PlatformToken(artifactID)
		},
	})

	handler := server.New(server.Config{
		Store:    st,
		Auth:     verifier,
		Pipeline: pipeline,
		Driver:   driver,
		Grants:   grantSvc,
		DevInbox: inbox,
		Domain:   "localhost",
		Scheme:   "http",
	})

	ts = httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	return &grantTestHarness{
		testHarness: &testHarness{
			t:        t,
			srv:      ts,
			auth:     verifier,
			store:    st,
			dataDir:  dataDir,
			domain:   "localhost",
			client:   ts.Client(),
			pipeline: pipeline,
		},
		clock:    clk,
		devInbox: inbox,
		grants:   grantSvc,
	}
}

func (h *grantTestHarness) doPlatformJSON(fullURL, bearer string, headers map[string]string, body any) *http.Response {
	h.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			h.t.Fatalf("encode platform body: %v", err)
		}
	}
	req, err := http.NewRequest(http.MethodPost, fullURL, &buf)
	if err != nil {
		h.t.Fatalf("new platform request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("do platform request %s: %v", fullURL, err)
	}
	return resp
}

func TestSessionGrantIsolationAndPlatformSpoofingProtection(t *testing.T) {
	h := newGrantTestHarness(t, nil)

	appA := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "app-alpha",
		Title:      "App Alpha",
		Visibility: contract.VisibilityPublic,
	})
	appB := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "app-beta",
		Title:      "App Beta",
		Visibility: contract.VisibilityPublic,
	})

	// Alice grants App Alpha; Bob grants App Alpha with a different target session.
	rawAliceToken := "secret-alice-grant-token-aaa"
	aliceGrantResp := h.doJSON(http.MethodPost, "/v1/apps/"+appA.ID+"/grants", "alice-token", contract.CreateSessionGrantRequest{
		GrantToken:      rawAliceToken,
		TargetSessionID: "sess_alice_alpha",
		HarnessLabel:    "Claude Code",
	})
	if aliceGrantResp.StatusCode != http.StatusCreated {
		t.Fatalf("create alice grant: status %d: %s", aliceGrantResp.StatusCode, readBody(t, aliceGrantResp))
	}
	aliceGrantRaw := readBody(t, aliceGrantResp)
	if strings.Contains(aliceGrantRaw, rawAliceToken) {
		t.Fatalf("POST grant response leaked raw grant_token: %s", aliceGrantRaw)
	}
	var aliceGrant contract.SessionGrant
	if err := json.Unmarshal([]byte(aliceGrantRaw), &aliceGrant); err != nil {
		t.Fatalf("unmarshal alice grant: %v", err)
	}

	rawBobToken := "secret-bob-grant-token-bbb"
	bobGrantResp := h.doJSON(http.MethodPost, "/v1/apps/"+appA.ID+"/grants", "bob-token", contract.CreateSessionGrantRequest{
		GrantToken:      rawBobToken,
		TargetSessionID: "sess_bob_alpha",
		HarnessLabel:    "XiaoBa",
	})
	if bobGrantResp.StatusCode != http.StatusCreated {
		t.Fatalf("create bob grant: status %d: %s", bobGrantResp.StatusCode, readBody(t, bobGrantResp))
	}
	bobGrant := decodeJSON[contract.SessionGrant](t, bobGrantResp)

	// Listing grants is strictly scoped to the authenticated Visitor (Bob cannot see Alice's grant).
	listBobResp := h.doJSON(http.MethodGet, "/v1/apps/"+appA.ID+"/grants", "bob-token", nil)
	if listBobResp.StatusCode != http.StatusOK {
		t.Fatalf("GET bob grants: %d", listBobResp.StatusCode)
	}
	listBobBody := readBody(t, listBobResp)
	if strings.Contains(listBobBody, rawBobToken) || strings.Contains(listBobBody, rawAliceToken) {
		t.Fatalf("GET grants leaked raw token: %s", listBobBody)
	}
	var listBob contract.ListSessionGrantsResponse
	_ = json.Unmarshal([]byte(listBobBody), &listBob)
	if len(listBob.Grants) != 1 || listBob.Grants[0].ID != bobGrant.ID {
		t.Fatalf("expected only bob's grant, got %+v", listBob.Grants)
	}

	// Bob cannot pause or delete Alice's grant; Alice (even as Artifact owner!) cannot pause/delete Bob's grant.
	paused := contract.GrantStatusPaused
	bobPatchAlice := h.doJSON(http.MethodPatch, "/v1/grants/"+aliceGrant.ID, "bob-token", contract.UpdateSessionGrantRequest{Status: &paused})
	bobPatchAlice.Body.Close()
	if bobPatchAlice.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when Bob patches Alice's grant, got %d", bobPatchAlice.StatusCode)
	}
	aliceDelBob := h.doJSON(http.MethodDelete, "/v1/grants/"+bobGrant.ID, "alice-token", nil)
	aliceDelBob.Body.Close()
	if aliceDelBob.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when Artifact owner Alice tries to delete Visitor Bob's grant, got %d", aliceDelBob.StatusCode)
	}

	// App Alpha injects for Alice -> delivers ONLY to Alice's target session.
	appAPlatformURL := h.grants.PlatformURLForArtifact(h.srv.URL, appA.ID)
	injAlice := h.doPlatformJSON(appAPlatformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-alice",
		Message: "Hello Alice from Alpha",
	})
	if injAlice.StatusCode != http.StatusOK {
		t.Fatalf("inject alice: status %d: %s", injAlice.StatusCode, readBody(t, injAlice))
	}
	injAliceRes := decodeJSON[contract.PlatformInjectMessageResponse](t, injAlice)
	if injAliceRes.SessionID != "sess_alice_alpha" {
		t.Fatalf("expected sess_alice_alpha, got %+v", injAliceRes)
	}

	// App Alpha injecting for Carol (ungranted) -> 403 grant_required with CatsCompany grant URL.
	injCarol := h.doPlatformJSON(appAPlatformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-carol",
		Message: "Hello Carol",
	})
	if injCarol.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for ungranted Carol, got %d: %s", injCarol.StatusCode, readBody(t, injCarol))
	}
	carolErr := decodeJSON[contract.ErrorResponse](t, injCarol)
	if carolErr.Code != "grant_required" {
		t.Fatalf("expected code grant_required, got %+v", carolErr)
	}
	if !strings.HasPrefix(carolErr.GrantURL, "https://chat.catsco.ai/grants/authorize") || !strings.Contains(carolErr.GrantURL, appA.ID) {
		t.Fatalf("expected CatsCompany grant_url referencing %s, got %q", appA.ID, carolErr.GrantURL)
	}

	// App Beta cannot use Alice's grant from App Alpha (strict per-(artifact_id, user_id) isolation).
	appBPlatformURL := h.grants.PlatformURLForArtifact(h.srv.URL, appB.ID)
	injCrossApp := h.doPlatformJSON(appBPlatformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-alice",
		Message: "Cross-artifact attempt",
	})
	if injCrossApp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 when App Beta tries to use App Alpha's grant, got %d", injCrossApp.StatusCode)
	}
	crossErr := decodeJSON[contract.ErrorResponse](t, injCrossApp)
	if crossErr.Code != "grant_required" {
		t.Fatalf("expected grant_required for cross-app inject, got %+v", crossErr)
	}

	// App Beta cannot spoof App Alpha by reusing Beta's signature on Alpha's path or putting Alpha in body.
	betaSig := h.grants.PlatformSignature(appB.ID)
	spoofPath := h.doPlatformJSON(
		fmt.Sprintf("%s/v1/platform/%s/%s/sessions/inject", h.srv.URL, appA.ID, betaSig),
		"", nil,
		contract.PlatformInjectMessageRequest{UserID: "user-alice", Message: "spoofed path"},
	)
	spoofPath.Body.Close()
	if spoofPath.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for mismatched path signature, got %d", spoofPath.StatusCode)
	}

	spoofBody := h.doPlatformJSON(
		appBPlatformURL+"/sessions/inject",
		"", nil,
		contract.PlatformInjectMessageRequest{ArtifactID: appA.ID, UserID: "user-alice", Message: "spoofed body"},
	)
	spoofBody.Body.Close()
	if spoofBody.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched body artifact_id, got %d", spoofBody.StatusCode)
	}

	// Dev inbox endpoint exposes delivered messages cleanly without any grant token.
	inboxResp := h.doJSON(http.MethodGet, "/v1/dev/inbox?artifact_id="+appA.ID, "alice-token", nil)
	if inboxResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/dev/inbox: %d: %s", inboxResp.StatusCode, readBody(t, inboxResp))
	}
	inboxRaw := readBody(t, inboxResp)
	if strings.Contains(inboxRaw, rawAliceToken) || strings.Contains(inboxRaw, rawBobToken) {
		t.Fatalf("dev inbox leaked raw grant token: %s", inboxRaw)
	}
	var inboxData contract.DevInboxResponse
	_ = json.Unmarshal([]byte(inboxRaw), &inboxData)
	if len(inboxData.Messages) != 1 || inboxData.Messages[0].UserID != "user-alice" || inboxData.Messages[0].Message != "Hello Alice from Alpha" {
		t.Fatalf("unexpected dev inbox messages: %+v", inboxData.Messages)
	}
}

func TestSessionGrantPauseResumeDeleteLifecycle(t *testing.T) {
	h := newGrantTestHarness(t, nil)

	app := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "toggle-app",
		Title:      "Toggle App",
		Visibility: contract.VisibilityPublic,
	})

	createResp := h.doJSON(http.MethodPost, "/v1/apps/"+app.ID+"/grants", "alice-token", contract.CreateSessionGrantRequest{
		GrantToken:      "alice-persistent-grant-token",
		TargetSessionID: "sess_bound_1",
		HarnessLabel:    "XiaoBa",
	})
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create grant: %d: %s", createResp.StatusCode, readBody(t, createResp))
	}
	grant := decodeJSON[contract.SessionGrant](t, createResp)
	platformURL := h.grants.PlatformURLForArtifact(h.srv.URL, app.ID)

	// 1. Active grant delivers cleanly.
	r1 := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-alice",
		Message: "before pause",
	})
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("inject before pause: %d: %s", r1.StatusCode, readBody(t, r1))
	}
	r1.Body.Close()

	// 2. One-click pause immediately blocks injections without losing binding.
	paused := contract.GrantStatusPaused
	pResp := h.doJSON(http.MethodPatch, "/v1/apps/"+app.ID+"/grants/"+grant.ID, "alice-token", contract.UpdateSessionGrantRequest{
		Status: &paused,
	})
	if pResp.StatusCode != http.StatusOK {
		t.Fatalf("pause grant: %d: %s", pResp.StatusCode, readBody(t, pResp))
	}
	pGrant := decodeJSON[contract.SessionGrant](t, pResp)
	if pGrant.Status != contract.GrantStatusPaused || pGrant.TargetSessionID != "sess_bound_1" {
		t.Fatalf("pause lost binding or status: %+v", pGrant)
	}

	rPaused := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-alice",
		Message: "while paused",
	})
	if rPaused.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 while paused, got %d", rPaused.StatusCode)
	}
	pausedErr := decodeJSON[contract.ErrorResponse](t, rPaused)
	if pausedErr.Code != "grant_paused" {
		t.Fatalf("expected grant_paused, got %+v", pausedErr)
	}

	// 3. One-click resume immediately restores delivery to the same binding.
	active := contract.GrantStatusActive
	resResp := h.doJSON(http.MethodPatch, "/v1/grants/"+grant.ID, "alice-token", contract.UpdateSessionGrantRequest{
		Status: &active,
	})
	if resResp.StatusCode != http.StatusOK {
		t.Fatalf("resume grant: %d: %s", resResp.StatusCode, readBody(t, resResp))
	}
	resResp.Body.Close()

	rResumed := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-alice",
		Message: "after resume",
	})
	if rResumed.StatusCode != http.StatusOK {
		t.Fatalf("inject after resume: %d: %s", rResumed.StatusCode, readBody(t, rResumed))
	}
	resumedOut := decodeJSON[contract.PlatformInjectMessageResponse](t, rResumed)
	if resumedOut.SessionID != "sess_bound_1" {
		t.Fatalf("expected resumed injection to preserve sess_bound_1, got %+v", resumedOut)
	}

	// Verify only 2 messages were delivered (paused message never reached ChatHub).
	snap := h.devInbox.Snapshot(app.ID, "user-alice")
	if len(snap.Messages) != 2 || snap.Messages[0].Message != "before pause" || snap.Messages[1].Message != "after resume" {
		t.Fatalf("unexpected delivered messages: %+v", snap.Messages)
	}

	// 4. Permanent delete removes grant completely.
	delResp := h.doJSON(http.MethodDelete, "/v1/apps/"+app.ID+"/grants/"+grant.ID, "alice-token", nil)
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete grant: expected 204, got %d", delResp.StatusCode)
	}

	rDeleted := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-alice",
		Message: "after delete",
	})
	if rDeleted.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 after delete, got %d", rDeleted.StatusCode)
	}
	delErr := decodeJSON[contract.ErrorResponse](t, rDeleted)
	if delErr.Code != "grant_required" {
		t.Fatalf("expected grant_required after delete, got %+v", delErr)
	}
}

func TestSessionGrantIdempotencyBurstBreakerAndUserAdjustableBudgets(t *testing.T) {
	h := newGrantTestHarness(t, nil)

	app := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "guardrail-app",
		Title:      "Guardrail App",
		Visibility: contract.VisibilityPublic,
	})

	burst := 3
	hourly := 10
	daily := 12
	createResp := h.doJSON(http.MethodPost, "/v1/apps/"+app.ID+"/grants", "alice-token", contract.CreateSessionGrantRequest{
		GrantToken:      "alice-guardrail-token",
		TargetSessionID: "sess_loop",
		BurstLimit:      &burst,
		HourlyLimit:     &hourly,
		DailyLimit:      &daily,
	})
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create grant: %d: %s", createResp.StatusCode, readBody(t, createResp))
	}
	grant := decodeJSON[contract.SessionGrant](t, createResp)
	platformURL := h.grants.PlatformURLForArtifact(h.srv.URL, app.ID)

	// 1. Idempotency key deduplicates both /sessions/create and /sessions/inject without double-charging budget.
	c1 := h.doPlatformJSON(platformURL+"/sessions/create", "", nil, contract.PlatformCreateSessionRequest{
		UserID:         "user-alice",
		Title:          "Loop Session",
		Prompt:         "Run step 1",
		IdempotencyKey: "create-key-1",
	})
	if c1.StatusCode != http.StatusCreated {
		t.Fatalf("create session 1: %d: %s", c1.StatusCode, readBody(t, c1))
	}
	cs1 := decodeJSON[contract.PlatformCreateSessionResponse](t, c1)
	if cs1.SessionID == "" || cs1.Deduplicated {
		t.Fatalf("unexpected create session 1 response: %+v", cs1)
	}

	c2 := h.doPlatformJSON(platformURL+"/sessions/create", "", nil, contract.PlatformCreateSessionRequest{
		UserID:         "user-alice",
		Title:          "Loop Session",
		Prompt:         "Run step 1",
		IdempotencyKey: "create-key-1",
	})
	if c2.StatusCode != http.StatusOK {
		t.Fatalf("create session replay: expected 200, got %d: %s", c2.StatusCode, readBody(t, c2))
	}
	cs2 := decodeJSON[contract.PlatformCreateSessionResponse](t, c2)
	if cs2.SessionID != cs1.SessionID || !cs2.Deduplicated {
		t.Fatalf("expected deduplicated replay with %q, got %+v", cs1.SessionID, cs2)
	}

	// Send 2 distinct injections (plus the 1 session create = 3 total in burst window -> at burst limit 3).
	i1 := h.doPlatformJSON(platformURL+"/sessions/inject", "", map[string]string{"Idempotency-Key": "inj-1"}, contract.PlatformInjectMessageRequest{
		UserID:    "user-alice",
		SessionID: cs1.SessionID,
		Message:   "step 2",
	})
	if i1.StatusCode != http.StatusOK {
		t.Fatalf("inject 1: %d: %s", i1.StatusCode, readBody(t, i1))
	}
	ir1 := decodeJSON[contract.PlatformInjectMessageResponse](t, i1)

	// Replaying inj-1 must deduplicate and NOT trip burst breaker!
	i1Dup := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:         "user-alice",
		SessionID:      cs1.SessionID,
		Message:        "step 2",
		IdempotencyKey: "inj-1",
	})
	if i1Dup.StatusCode != http.StatusOK {
		t.Fatalf("inject 1 replay: %d: %s", i1Dup.StatusCode, readBody(t, i1Dup))
	}
	ir1Dup := decodeJSON[contract.PlatformInjectMessageResponse](t, i1Dup)
	if ir1Dup.MessageID != ir1.MessageID || !ir1Dup.Deduplicated {
		t.Fatalf("expected deduplicated message %q, got %+v", ir1.MessageID, ir1Dup)
	}

	i2 := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:         "user-alice",
		SessionID:      cs1.SessionID,
		Message:        "step 3",
		IdempotencyKey: "inj-2",
	})
	if i2.StatusCode != http.StatusOK {
		t.Fatalf("inject 2: %d: %s", i2.StatusCode, readBody(t, i2))
	}
	i2.Body.Close()

	// 2. Rapid-fire 4th call within same minute trips the short-window burst circuit-breaker.
	burstResp := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-alice",
		Message: "runaway while(true) msg",
	})
	if burstResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on rapid-fire burst, got %d: %s", burstResp.StatusCode, readBody(t, burstResp))
	}
	burstErr := decodeJSON[contract.ErrorResponse](t, burstResp)
	if burstErr.Code != "burst_limit_exceeded" || burstErr.RetryAfterSeconds <= 0 {
		t.Fatalf("expected burst_limit_exceeded with retry_after_seconds > 0, got %+v", burstErr)
	}

	// 3. Advancing past the 1-minute burst window recovers cleanly so normal multi-round iteration proceeds!
	// Complete up to hourly limit (10 total: we have 3 so far, send 7 more spaced 25s apart -> max 3 per 60s).
	h.clock.Advance(65 * time.Second)
	for round := 4; round <= 10; round++ {
		if round > 4 {
			h.clock.Advance(25 * time.Second)
		}
		r := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
			UserID:  "user-alice",
			Message: fmt.Sprintf("normal round %d", round),
		})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("normal round %d failed unexpectedly: %d: %s", round, r.StatusCode, readBody(t, r))
		}
		r.Body.Close()
	}

	// 11th call within the hour hits hourly budget (10).
	h.clock.Advance(65 * time.Second)
	hourlyResp := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-alice",
		Message: "round 11",
	})
	if hourlyResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on hourly budget, got %d: %s", hourlyResp.StatusCode, readBody(t, hourlyResp))
	}
	hourlyErr := decodeJSON[contract.ErrorResponse](t, hourlyResp)
	if hourlyErr.Code != "hourly_limit_exceeded" {
		t.Fatalf("expected hourly_limit_exceeded, got %+v", hourlyErr)
	}

	// 4. User adjusts hourly/daily budgets upward -> long-running multi-round iteration (e.g. 30 rounds total) runs unimpeded!
	newHourly := 50
	newDaily := 100
	patchResp := h.doJSON(http.MethodPatch, "/v1/grants/"+grant.ID, "alice-token", contract.UpdateSessionGrantRequest{
		HourlyLimit: &newHourly,
		DailyLimit:  &newDaily,
	})
	if patchResp.StatusCode != http.StatusOK {
		t.Fatalf("raise budgets: %d: %s", patchResp.StatusCode, readBody(t, patchResp))
	}
	patchResp.Body.Close()

	// Run 20 more rounds (total 30 rounds > any legacy 20-round cap) spaced 25s apart -> all succeed!
	for round := 11; round <= 30; round++ {
		h.clock.Advance(25 * time.Second)
		r := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
			UserID:  "user-alice",
			Message: fmt.Sprintf("extended round %d", round),
		})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("extended round %d failed: %d: %s", round, r.StatusCode, readBody(t, r))
		}
		r.Body.Close()
	}

	// 5. Lower daily limit to current total (30) -> next injection hits daily_limit_exceeded!
	tightDaily := 30
	patchDaily := h.doJSON(http.MethodPatch, "/v1/grants/"+grant.ID, "alice-token", contract.UpdateSessionGrantRequest{
		DailyLimit: &tightDaily,
	})
	patchDaily.Body.Close()
	h.clock.Advance(2 * time.Minute)

	dailyResp := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-alice",
		Message: "over daily cap",
	})
	if dailyResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on daily budget, got %d: %s", dailyResp.StatusCode, readBody(t, dailyResp))
	}
	dailyErr := decodeJSON[contract.ErrorResponse](t, dailyResp)
	if dailyErr.Code != "daily_limit_exceeded" {
		t.Fatalf("expected daily_limit_exceeded, got %+v", dailyErr)
	}

	// Bearer PLATFORM_API_TOKEN route works identically too.
	higherDaily := 40
	h.doJSON(http.MethodPatch, "/v1/grants/"+grant.ID, "alice-token", contract.UpdateSessionGrantRequest{DailyLimit: &higherDaily}).Body.Close()
	bearerResp := h.doPlatformJSON(h.srv.URL+"/v1/platform/sessions/inject", h.grants.PlatformToken(app.ID), nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-alice",
		Message: "via bearer platform token",
	})
	if bearerResp.StatusCode != http.StatusOK {
		t.Fatalf("bearer /v1/platform/sessions/inject failed: %d: %s", bearerResp.StatusCode, readBody(t, bearerResp))
	}
	bearerResp.Body.Close()
}

func TestDynamicArtifactCallsInjectedPlatformAPIURL(t *testing.T) {
	backend := newHTTPTestBackend()
	sup := runtime.NewSupervisor(backend, runtime.SupervisorConfig{
		HealthcheckTimeout:  500 * time.Millisecond,
		HealthcheckInterval: 15 * time.Millisecond,
		MonitorInterval:     50 * time.Millisecond,
	})
	t.Cleanup(func() { _ = sup.Close() })

	h := newGrantTestHarness(t, sup)

	// Simulated dynamic container backend that calls its injected spec.PlatformAPIURL/sessions/inject.
	backend.launchHook = func(spec runtime.StartSpec, _ int) (*httpTestProc, error) {
		p := &httpTestProc{running: true}
		p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.WriteHeader(http.StatusOK)
				return
			}
			if r.URL.Path == "/trigger" {
				userID := r.Header.Get(contract.HeaderUserID)
				payload, _ := json.Marshal(contract.PlatformInjectMessageRequest{
					UserID:  userID,
					Message: "triggered inside container",
				})
				resp, err := http.Post(spec.PlatformAPIURL+"/sessions/inject", "application/json", bytes.NewReader(payload))
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadGateway)
					return
				}
				defer resp.Body.Close()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(resp.StatusCode)
				_, _ = io.Copy(w, resp.Body)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		return p, nil
	}

	app := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "container-trigger",
		Title:      "Container Trigger",
		Visibility: contract.VisibilityPublic,
	})

	archive := makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Container Trigger","start":"node app.js","healthcheck":"/health"}`,
	})
	deployResp := h.deployRaw(app.ID, "alice-token", "application/gzip", archive)
	if deployResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy dynamic app: %d: %s", deployResp.StatusCode, readBody(t, deployResp))
	}
	deployResp.Body.Close()

	// Ungranted visitor Alice triggers -> container receives 403 grant_required from PLATFORM_API_URL.
	r1 := h.doSubdomain(http.MethodPost, "container-trigger", "/trigger", "alice-token", nil)
	if r1.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 grant_required through container, got %d: %s", r1.StatusCode, readBody(t, r1))
	}
	err1 := decodeJSON[contract.ErrorResponse](t, r1)
	if err1.Code != "grant_required" || !strings.Contains(err1.GrantURL, app.ID) {
		t.Fatalf("unexpected container grant_required response: %+v", err1)
	}

	// Alice grants access -> container trigger succeeds and delivers into DevInbox!
	gResp := h.doJSON(http.MethodPost, "/v1/apps/"+app.ID+"/grants", "alice-token", contract.CreateSessionGrantRequest{
		GrantToken:      "container-alice-grant",
		TargetSessionID: "sess_container_alice",
	})
	gResp.Body.Close()

	r2 := h.doSubdomain(http.MethodPost, "container-trigger", "/trigger", "alice-token", nil)
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after granting, got %d: %s", r2.StatusCode, readBody(t, r2))
	}
	r2.Body.Close()

	snap := h.devInbox.Snapshot(app.ID, "user-alice")
	if len(snap.Messages) != 1 || snap.Messages[0].Message != "triggered inside container" || snap.Messages[0].SessionID != "sess_container_alice" {
		t.Fatalf("unexpected inbox after container trigger: %+v", snap.Messages)
	}
}

func TestDeployRejectsInvalidScheduleCronExpression(t *testing.T) {
	h := newGrantTestHarness(t, nil)

	app := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "bad-cron-app",
		Title:      "Bad Cron App",
		Visibility: contract.VisibilityPrivate,
	})

	badArchive := makeTarGz(t, map[string]string{
		"index.html":    "<h1>ok</h1>",
		"artifact.json": `{"title":"Bad Cron","schedules":[{"name":"broken","cron":"99 * * * *","path":"/cron/run"}]}`,
	})
	resp := h.deployRaw(app.ID, "alice-token", "application/gzip", badArchive)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for invalid schedule cron, got %d: %s", resp.StatusCode, readBody(t, resp))
	}
	errResp := decodeJSON[contract.ErrorResponse](t, resp)
	if errResp.Code != "validation_failed" || !strings.Contains(errResp.Error, "invalid schedule") {
		t.Fatalf("unexpected validation error for bad schedule: %+v", errResp)
	}
}

func TestDevModeGrantURLDefaultsToLocalServer(t *testing.T) {
	t.Run("ResolveGrantBaseURL matrix", func(t *testing.T) {
		cases := []struct {
			name          string
			explicit      string
			chathubMode   string
			publicBaseURL string
			listenAddr    string
			scheme        string
			want          string
		}{
			{
				name:          "dev mode uses publicBaseURL",
				chathubMode:   "dev",
				publicBaseURL: "http://127.0.0.1:18080",
				listenAddr:    ":8080",
				scheme:        "http",
				want:          "http://127.0.0.1:18080/",
			},
			{
				name:        "dev mode derives from listenAddr",
				chathubMode: "dev",
				listenAddr:  ":18080",
				scheme:      "http",
				want:        "http://localhost:18080/",
			},
			{
				name:        "dev mode explicit grant URL wins",
				explicit:    "https://custom.example/grant",
				chathubMode: "dev",
				listenAddr:  ":18080",
				scheme:      "http",
				want:        "https://custom.example/grant",
			},
			{
				name:          "non-dev mode keeps empty for production default",
				chathubMode:   "http",
				publicBaseURL: "http://127.0.0.1:18080",
				listenAddr:    ":18080",
				scheme:        "http",
				want:          "",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := grants.ResolveGrantBaseURL(tc.explicit, tc.chathubMode, tc.publicBaseURL, tc.listenAddr, tc.scheme)
				if got != tc.want {
					t.Fatalf("ResolveGrantBaseURL: got %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("HTTP seam returns local Management UI grant_url in dev mode", func(t *testing.T) {
		dataDir := t.TempDir()
		st, err := store.OpenSQLite(filepath.Join(dataDir, "artifacts.db"))
		if err != nil {
			t.Fatalf("OpenSQLite: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })

		verifier := auth.NewDevVerifier()
		verifier.AddUser("alice-token", "user-alice", "Alice")
		inbox := chathub.NewDevInboxClient()

		grantSvc := grants.NewService(grants.Config{
			Store:          st,
			ChatHub:        inbox,
			GrantBaseURL:   grants.ResolveGrantBaseURL("", "dev", "http://127.0.0.1:18080", ":18080", "http"),
			PlatformSecret: "dev-test-secret",
		})
		handler := server.New(server.Config{
			Store:         st,
			Auth:          verifier,
			Grants:        grantSvc,
			DevInbox:      inbox,
			Domain:        "localhost",
			Scheme:        "http",
			PublicBaseURL: "http://127.0.0.1:18080",
		})
		ts := httptest.NewServer(handler)
		t.Cleanup(ts.Close)

		createBody, _ := json.Marshal(contract.CreateArtifactRequest{
			Slug:       "reading-vault",
			Title:      "Reading Vault",
			Visibility: contract.VisibilityPrivate,
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/apps", bytes.NewReader(createBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer alice-token")
		createResp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("create artifact: %v", err)
		}
		app := decodeJSON[contract.Artifact](t, createResp)

		injectURL := grantSvc.PlatformURLForArtifact(ts.URL, app.ID) + "/sessions/inject"
		injectBody, _ := json.Marshal(contract.PlatformInjectMessageRequest{
			UserID:  "user-alice",
			Message: "summarize reading list",
		})
		resp, err := ts.Client().Post(injectURL, "application/json", bytes.NewReader(injectBody))
		if err != nil {
			t.Fatalf("POST inject: %v", err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 grant_required, got %d", resp.StatusCode)
		}
		errResp := decodeJSON[contract.ErrorResponse](t, resp)
		if errResp.Code != "grant_required" {
			t.Fatalf("expected grant_required, got %+v", errResp)
		}
		if !strings.HasPrefix(errResp.GrantURL, "http://127.0.0.1:18080/?") ||
			!strings.Contains(errResp.GrantURL, "artifact_id="+app.ID) ||
			strings.Contains(errResp.GrantURL, "catsco.ai") {
			t.Fatalf("expected dev-mode grant_url rooted at local server, got %q", errResp.GrantURL)
		}
	})
}

func TestSessionGrantModeCRUDAndUIAgnosticRuntimeInjection(t *testing.T) {
	h := newGrantTestHarness(t, nil)

	app := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "grant-mode-app",
		Title:      "Grant Mode App",
		Visibility: contract.VisibilityPublic,
	})

	// 1. POST without mode defaults cleanly to pinned_session.
	createDefault := h.doJSON(http.MethodPost, "/v1/apps/"+app.ID+"/grants", "alice-token", contract.CreateSessionGrantRequest{
		GrantToken:      "alice-token-1",
		TargetSessionID: "sess_alice_1",
		HarnessLabel:    "Main Chat",
	})
	if createDefault.StatusCode != http.StatusCreated {
		t.Fatalf("POST default mode: expected 201, got %d: %s", createDefault.StatusCode, readBody(t, createDefault))
	}
	aliceGrant := decodeJSON[contract.SessionGrant](t, createDefault)
	if aliceGrant.Mode != contract.GrantModePinnedSession {
		t.Fatalf("expected default mode pinned_session, got %q", aliceGrant.Mode)
	}

	// 2. POST with explicit mode=follow_active stores and returns follow_active.
	burst2 := 2
	createExplicit := h.doJSON(http.MethodPost, "/v1/apps/"+app.ID+"/grants", "bob-token", contract.CreateSessionGrantRequest{
		GrantToken:      "bob-token-1",
		TargetSessionID: "sess_bob_1",
		HarnessLabel:    "Saturday",
		Mode:            contract.GrantModeFollowActive,
		BurstLimit:      &burst2,
	})
	if createExplicit.StatusCode != http.StatusCreated {
		t.Fatalf("POST explicit mode: expected 201, got %d: %s", createExplicit.StatusCode, readBody(t, createExplicit))
	}
	bobGrant := decodeJSON[contract.SessionGrant](t, createExplicit)
	if bobGrant.Mode != contract.GrantModeFollowActive {
		t.Fatalf("expected follow_active, got %q", bobGrant.Mode)
	}

	// 3. POST with invalid mode returns 400 invalid_mode.
	badPost := h.doJSON(http.MethodPost, "/v1/apps/"+app.ID+"/grants", "carol-token", contract.CreateSessionGrantRequest{
		GrantToken: "carol-token-1",
		Mode:       contract.GrantMode("invalid_mode"),
	})
	if badPost.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST invalid mode: expected 400, got %d: %s", badPost.StatusCode, readBody(t, badPost))
	}
	badPostErr := decodeJSON[contract.ErrorResponse](t, badPost)
	if badPostErr.Code != "invalid_mode" {
		t.Fatalf("expected code invalid_mode, got %+v", badPostErr)
	}

	// 4. POST upsert updates mode cleanly (and returns 200 OK).
	upsertAlice := h.doJSON(http.MethodPost, "/v1/apps/"+app.ID+"/grants", "alice-token", contract.CreateSessionGrantRequest{
		GrantToken:      "alice-token-2",
		TargetSessionID: "sess_alice_2",
		HarnessLabel:    "Active Chat",
		Mode:            contract.GrantModeFollowActive,
	})
	if upsertAlice.StatusCode != http.StatusOK {
		t.Fatalf("POST upsert mode: expected 200, got %d: %s", upsertAlice.StatusCode, readBody(t, upsertAlice))
	}
	aliceGrant = decodeJSON[contract.SessionGrant](t, upsertAlice)
	if aliceGrant.Mode != contract.GrantModeFollowActive || aliceGrant.TargetSessionID != "sess_alice_2" {
		t.Fatalf("unexpected upserted grant: %+v", aliceGrant)
	}

	// 5. GET /v1/apps/{id}/grants and GET /v1/grants both return mode.
	appGrantsResp := h.doJSON(http.MethodGet, "/v1/apps/"+app.ID+"/grants", "alice-token", nil)
	if appGrantsResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/apps/{id}/grants: %d", appGrantsResp.StatusCode)
	}
	appGrants := decodeJSON[contract.ListSessionGrantsResponse](t, appGrantsResp)
	if len(appGrants.Grants) != 1 || appGrants.Grants[0].Mode != contract.GrantModeFollowActive {
		t.Fatalf("expected mode=follow_active in /v1/apps/{id}/grants, got %+v", appGrants.Grants)
	}

	userGrantsResp := h.doJSON(http.MethodGet, "/v1/grants", "alice-token", nil)
	if userGrantsResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/grants: %d", userGrantsResp.StatusCode)
	}
	userGrants := decodeJSON[contract.ListSessionGrantsResponse](t, userGrantsResp)
	if len(userGrants.Grants) != 1 || userGrants.Grants[0].Mode != contract.GrantModeFollowActive {
		t.Fatalf("expected mode=follow_active in /v1/grants, got %+v", userGrants.Grants)
	}

	// 6. PATCH /v1/grants/{grantID} omitting mode preserves existing mode.
	newLabel := "Renamed Chat"
	patchPreserve := h.doJSON(http.MethodPatch, "/v1/grants/"+aliceGrant.ID, "alice-token", contract.UpdateSessionGrantRequest{
		HarnessLabel: &newLabel,
	})
	if patchPreserve.StatusCode != http.StatusOK {
		t.Fatalf("PATCH preserve mode: expected 200, got %d: %s", patchPreserve.StatusCode, readBody(t, patchPreserve))
	}
	patchedAlice := decodeJSON[contract.SessionGrant](t, patchPreserve)
	if patchedAlice.Mode != contract.GrantModeFollowActive || patchedAlice.HarnessLabel != "Renamed Chat" {
		t.Fatalf("PATCH omitting mode must preserve follow_active, got %+v", patchedAlice)
	}

	// 7. PATCH /v1/apps/{id}/grants/{grantID} updates mode when supplied.
	pinned := contract.GrantModePinnedSession
	patchAppScoped := h.doJSON(http.MethodPatch, "/v1/apps/"+app.ID+"/grants/"+aliceGrant.ID, "alice-token", contract.UpdateSessionGrantRequest{
		Mode: &pinned,
	})
	if patchAppScoped.StatusCode != http.StatusOK {
		t.Fatalf("PATCH app-scoped mode: expected 200, got %d: %s", patchAppScoped.StatusCode, readBody(t, patchAppScoped))
	}
	patchedAlice = decodeJSON[contract.SessionGrant](t, patchAppScoped)
	if patchedAlice.Mode != contract.GrantModePinnedSession {
		t.Fatalf("expected mode=pinned_session after app-scoped PATCH, got %+v", patchedAlice)
	}

	// 8. PATCH with invalid or empty mode returns 400 invalid_mode.
	for _, badMode := range []contract.GrantMode{"", "everything"} {
		m := badMode
		badPatch := h.doJSON(http.MethodPatch, "/v1/grants/"+aliceGrant.ID, "alice-token", contract.UpdateSessionGrantRequest{
			Mode: &m,
		})
		if badPatch.StatusCode != http.StatusBadRequest {
			t.Fatalf("PATCH invalid mode %q: expected 400, got %d: %s", badMode, badPatch.StatusCode, readBody(t, badPatch))
		}
		errResp := decodeJSON[contract.ErrorResponse](t, badPatch)
		if errResp.Code != "invalid_mode" {
			t.Fatalf("PATCH invalid mode %q: expected code invalid_mode, got %+v", badMode, errResp)
		}
	}

	// 9. Runtime injection remains 100% UI-agnostic: ignores mode and enforces
	// only grant lookup, active/paused status, rate limits, and ChatHub forwarding.
	platformURL := h.grants.PlatformURLForArtifact(h.srv.URL, app.ID)

	// Bob has mode=follow_active; Alice has mode=pinned_session. Both inject cleanly to their target_session_id.
	for _, tc := range []struct {
		userID        string
		wantSessionID string
		msg           string
	}{
		{userID: "user-alice", wantSessionID: "sess_alice_2", msg: "hello from pinned"},
		{userID: "user-bob", wantSessionID: "sess_bob_1", msg: "hello from follow_active 1"},
	} {
		injResp := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
			UserID:  tc.userID,
			Message: tc.msg,
		})
		if injResp.StatusCode != http.StatusOK {
			t.Fatalf("inject for %s: expected 200, got %d: %s", tc.userID, injResp.StatusCode, readBody(t, injResp))
		}
		got := decodeJSON[contract.PlatformInjectMessageResponse](t, injResp)
		if got.SessionID != tc.wantSessionID {
			t.Fatalf("inject for %s: expected session %q, got %+v", tc.userID, tc.wantSessionID, got)
		}
	}

	// Pausing Bob's follow_active grant still blocks injection with 403 grant_paused (and preserves mode).
	paused := contract.GrantStatusPaused
	pauseBob := h.doJSON(http.MethodPatch, "/v1/grants/"+bobGrant.ID, "bob-token", contract.UpdateSessionGrantRequest{
		Status: &paused,
	})
	if pauseBob.StatusCode != http.StatusOK {
		t.Fatalf("pause bob: %d", pauseBob.StatusCode)
	}
	bobPaused := decodeJSON[contract.SessionGrant](t, pauseBob)
	if bobPaused.Mode != contract.GrantModeFollowActive || bobPaused.Status != contract.GrantStatusPaused {
		t.Fatalf("expected paused + preserved follow_active, got %+v", bobPaused)
	}

	pausedInj := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-bob",
		Message: "should be paused",
	})
	if pausedInj.StatusCode != http.StatusForbidden {
		t.Fatalf("paused follow_active inject: expected 403, got %d", pausedInj.StatusCode)
	}
	if errResp := decodeJSON[contract.ErrorResponse](t, pausedInj); errResp.Code != "grant_paused" {
		t.Fatalf("expected grant_paused, got %+v", errResp)
	}

	// Resuming Bob's follow_active grant enforces burst limit (limit=2; 1 already sent, 2nd succeeds, 3rd returns 429).
	active := contract.GrantStatusActive
	resumeBob := h.doJSON(http.MethodPatch, "/v1/apps/"+app.ID+"/grants/"+bobGrant.ID, "bob-token", contract.UpdateSessionGrantRequest{
		Status: &active,
	})
	if resumeBob.StatusCode != http.StatusOK {
		t.Fatalf("resume bob: %d", resumeBob.StatusCode)
	}
	resumeBob.Body.Close()

	secondInj := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-bob",
		Message: "hello from follow_active 2",
	})
	if secondInj.StatusCode != http.StatusOK {
		t.Fatalf("2nd follow_active inject: expected 200, got %d: %s", secondInj.StatusCode, readBody(t, secondInj))
	}
	secondInj.Body.Close()

	thirdInj := h.doPlatformJSON(platformURL+"/sessions/inject", "", nil, contract.PlatformInjectMessageRequest{
		UserID:  "user-bob",
		Message: "hello from follow_active 3 (rate limited)",
	})
	if thirdInj.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("3rd follow_active inject: expected 429, got %d: %s", thirdInj.StatusCode, readBody(t, thirdInj))
	}
	if errResp := decodeJSON[contract.ErrorResponse](t, thirdInj); errResp.Code != "burst_limit_exceeded" {
		t.Fatalf("expected burst_limit_exceeded, got %+v", errResp)
	}
}
