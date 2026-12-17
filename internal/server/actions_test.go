package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func TestActionManifestDiscovery(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	driver := newFakeRuntimeDriver(upstream.URL)
	h := newTestHarness(t, driver)

	manifestJSON := `{
		"title": "Task Board",
		"description": "Shared task tracker",
		"start": "node server.js",
		"actions": [
			{
				"name": "list_tasks",
				"description": "List all tasks",
				"method": "GET",
				"path": "/api/tasks",
				"input_schema": {"type":"object","properties":{"status":{"type":"string"}}}
			},
			{
				"name": "create_task",
				"description": "Create a new task",
				"method": "POST",
				"path": "/api/tasks",
				"input_schema": {"type":"object","required":["title"],"properties":{"title":{"type":"string"}}}
			}
		]
	}`
	skillMD := "# Task Board Skill\nUse `list_tasks` before `create_task`.\n"

	archive := makeTarGz(t, map[string]string{
		"artifact.json": manifestJSON,
		"SKILL.md":      skillMD,
		"server.js":     "// fake dynamic server",
	})

	pubArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "task-board-pub",
		Title:      "Task Board",
		Visibility: contract.VisibilityPublic,
	})
	if resp := h.deployRaw(pubArt.ID, "alice-token", "application/gzip", archive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy public artifact: %d %s", resp.StatusCode, readBody(t, resp))
	} else {
		resp.Body.Close()
	}

	privArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "task-board-priv",
		Title:      "Private Board",
		Visibility: contract.VisibilityPrivate,
	})
	if resp := h.deployRaw(privArt.ID, "alice-token", "application/gzip", archive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy private artifact: %d %s", resp.StatusCode, readBody(t, resp))
	} else {
		resp.Body.Close()
	}

	friendsArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "task-board-friends",
		Title:      "Friends Board",
		Visibility: contract.VisibilityFriends,
	})
	if resp := h.deployRaw(friendsArt.ID, "alice-token", "application/gzip", archive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy friends artifact: %d %s", resp.StatusCode, readBody(t, resp))
	} else {
		resp.Body.Close()
	}

	t.Run("returns declared actions and default /SKILL.md for anonymous Visitor on public Artifact", func(t *testing.T) {
		resp := h.doJSON(http.MethodGet, "/v1/apps/"+pubArt.ID+"/manifest", "", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		got := decodeJSON[contract.ArtifactManifestResponse](t, resp)
		if got.AppID != pubArt.ID {
			t.Fatalf("expected app_id %q, got %q", pubArt.ID, got.AppID)
		}
		if got.Slug != pubArt.Slug {
			t.Fatalf("expected slug %q, got %q", pubArt.Slug, got.Slug)
		}
		if got.Mode != contract.HostingModeDynamic {
			t.Fatalf("expected dynamic mode, got %q", got.Mode)
		}
		if got.GuidePath != "/SKILL.md" {
			t.Fatalf("expected guide_path /SKILL.md, got %q", got.GuidePath)
		}
		if got.Guide != skillMD {
			t.Fatalf("expected guide %q, got %q", skillMD, got.Guide)
		}
		if len(got.Actions) != 2 {
			t.Fatalf("expected 2 actions, got %d", len(got.Actions))
		}
		if got.Actions[0].Name != "list_tasks" || got.Actions[0].Method != "GET" || got.Actions[0].Path != "/api/tasks" {
			t.Fatalf("unexpected first action: %+v", got.Actions[0])
		}
		if got.Actions[1].Name != "create_task" || got.Actions[1].Method != "POST" {
			t.Fatalf("unexpected second action: %+v", got.Actions[1])
		}
		var schema map[string]any
		if err := json.Unmarshal(got.Actions[1].InputSchema, &schema); err != nil {
			t.Fatalf("expected valid input_schema JSON: %v", err)
		}
		if schema["type"] != "object" {
			t.Fatalf("expected input_schema.type=object, got %v", schema)
		}
	})

	t.Run("enforces visibility on private and friends Artifacts without leaking manifest", func(t *testing.T) {
		// Anonymous on private -> 401
		resp := h.doJSON(http.MethodGet, "/v1/apps/"+privArt.ID+"/manifest", "", nil)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous on private: expected 401, got %d: %s", resp.StatusCode, body)
		}
		if strings.Contains(body, "list_tasks") || strings.Contains(body, "Task Board") {
			t.Fatalf("unauthorized response leaked manifest details: %s", body)
		}

		// Friend Bob on private -> 403
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+privArt.ID+"/manifest", "bob-token", nil)
		body = readBody(t, resp)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("friend on private: expected 403, got %d: %s", resp.StatusCode, body)
		}
		if strings.Contains(body, "list_tasks") || strings.Contains(body, "SKILL") {
			t.Fatalf("forbidden response leaked manifest details: %s", body)
		}

		// Owner Alice on private -> 200
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+privArt.ID+"/manifest", "alice-token", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("owner on private: expected 200, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()

		// Non-friend Carol on friends -> 403
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+friendsArt.ID+"/manifest", "carol-token", nil)
		body = readBody(t, resp)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("stranger on friends: expected 403, got %d: %s", resp.StatusCode, body)
		}
		if strings.Contains(body, "create_task") {
			t.Fatalf("forbidden friends response leaked manifest details: %s", body)
		}

		// Friend Bob on friends -> 200
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+friendsArt.ID+"/manifest", "bob-token", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("friend on friends: expected 200, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		got := decodeJSON[contract.ArtifactManifestResponse](t, resp)
		if len(got.Actions) != 2 {
			t.Fatalf("expected 2 actions for friend, got %d", len(got.Actions))
		}
	})
}

func TestManifestGuidePathResolutionAndSafety(t *testing.T) {
	h := newTestHarness(t, nil)

	// Place a sensitive file outside any Release directory to verify path
	// traversal attempts in guide_path can never escape the Release root.
	secretFile := filepath.Join(h.dataDir, "releases", "outside-secret.txt")
	if err := os.MkdirAll(filepath.Dir(secretFile), 0o755); err != nil {
		t.Fatalf("mkdir releases: %v", err)
	}
	if err := os.WriteFile(secretFile, []byte("TOP-SECRET-DATA"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}

	t.Run("resolves custom guide_path inside Release root", func(t *testing.T) {
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "custom-guide",
			Title:      "Custom Guide App",
			Visibility: contract.VisibilityPublic,
		})
		guideText := "# Custom Agent Guide\nFollow these steps.\n"
		archive := makeTarGz(t, map[string]string{
			"artifact.json":   `{"title":"Custom Guide App","guide_path":"/docs/AGENT_GUIDE.md"}`,
			"index.html":      "<h1>Docs</h1>",
			"docs/AGENT_GUIDE.md": guideText,
		})
		resp := h.deployRaw(art.ID, "alice-token", "application/gzip", archive)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy: %d %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()

		mResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/manifest", "", nil)
		if mResp.StatusCode != http.StatusOK {
			t.Fatalf("manifest: expected 200, got %d: %s", mResp.StatusCode, readBody(t, mResp))
		}
		got := decodeJSON[contract.ArtifactManifestResponse](t, mResp)
		if got.GuidePath != "/docs/AGENT_GUIDE.md" {
			t.Fatalf("expected guide_path /docs/AGENT_GUIDE.md, got %q", got.GuidePath)
		}
		if got.Guide != guideText {
			t.Fatalf("expected custom guide content, got %q", got.Guide)
		}
		if got.Actions == nil || len(got.Actions) != 0 {
			t.Fatalf("expected empty non-nil actions slice, got %#v", got.Actions)
		}
	})

	t.Run("omits guide when neither SKILL.md nor guide_path exists", func(t *testing.T) {
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "no-guide",
			Title:      "No Guide App",
			Visibility: contract.VisibilityPublic,
		})
		archive := makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"No Guide App"}`,
			"index.html":    "<h1>Plain</h1>",
		})
		resp := h.deployRaw(art.ID, "alice-token", "application/gzip", archive)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy: %d %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()

		mResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/manifest", "", nil)
		if mResp.StatusCode != http.StatusOK {
			t.Fatalf("manifest: expected 200, got %d", mResp.StatusCode)
		}
		got := decodeJSON[contract.ArtifactManifestResponse](t, mResp)
		if got.Guide != "" || got.GuidePath != "" {
			t.Fatalf("expected empty guide and guide_path, got path=%q guide=%q", got.GuidePath, got.Guide)
		}
	})

	t.Run("blocks path traversal in guide_path and never reads outside Release root", func(t *testing.T) {
		for i, badGuide := range []string{
			"../../outside-secret.txt",
			"/../../outside-secret.txt",
			"docs/../../../outside-secret.txt",
			`..\..\outside-secret.txt`,
		} {
			slug := "escape-guide-" + string(rune('a'+i))
			art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
				Slug:       slug,
				Title:      "Escape Attempt",
				Visibility: contract.VisibilityPublic,
			})
			manifestBytes, _ := json.Marshal(map[string]string{
				"title":      "Escape Attempt",
				"guide_path": badGuide,
			})
			archive := makeTarGz(t, map[string]string{
				"artifact.json": string(manifestBytes),
				"index.html":    "<h1>Hi</h1>",
			})
			resp := h.deployRaw(art.ID, "alice-token", "application/gzip", archive)
			if resp.StatusCode != http.StatusCreated {
				t.Fatalf("deploy %q: %d %s", badGuide, resp.StatusCode, readBody(t, resp))
			}
			resp.Body.Close()

			mResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/manifest", "", nil)
			body := readBody(t, mResp)
			if mResp.StatusCode != http.StatusOK {
				t.Fatalf("guide %q: expected 200 with omitted guide, got %d: %s", badGuide, mResp.StatusCode, body)
			}
			if strings.Contains(body, "TOP-SECRET-DATA") {
				t.Fatalf("guide_path %q leaked file outside Release root: %s", badGuide, body)
			}
			var got contract.ArtifactManifestResponse
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatalf("decode manifest: %v", err)
			}
			if got.Guide != "" || got.GuidePath != "" {
				t.Fatalf("guide_path %q should be rejected/omitted, got path=%q guide=%q", badGuide, got.GuidePath, got.Guide)
			}
		}
	})

	t.Run("returns structured 404 when Artifact has no live Release or does not exist", func(t *testing.T) {
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "undeployed-app",
			Title:      "Undeployed",
			Visibility: contract.VisibilityPublic,
		})
		resp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/manifest", "", nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("undeployed manifest: expected 404, got %d", resp.StatusCode)
		}
		errResp := decodeJSON[contract.ErrorResponse](t, resp)
		if errResp.Code != "no_live_release" {
			t.Fatalf("expected code no_live_release, got %+v", errResp)
		}

		missing := h.doJSON(http.MethodGet, "/v1/apps/art_does_not_exist/manifest", "", nil)
		if missing.StatusCode != http.StatusNotFound {
			t.Fatalf("missing artifact manifest: expected 404, got %d", missing.StatusCode)
		}
		missingErr := decodeJSON[contract.ErrorResponse](t, missing)
		if missingErr.Code != "not_found" {
			t.Fatalf("expected code not_found, got %+v", missingErr)
		}
	})
}

type recordedUpstreamRequest struct {
	Method  string
	Path    string
	Query   string
	Body    string
	Headers http.Header
}

func (h *testHarness) callAction(artifactID, actionName, query, token string, body any, extraHeaders map[string]string) *http.Response {
	h.t.Helper()
	var bodyReader io.Reader
	if body != nil {
		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			h.t.Fatalf("encode action body: %v", err)
		}
		bodyReader = &buf
	}
	endpoint := h.srv.URL + "/v1/apps/" + artifactID + "/actions/" + actionName
	if query != "" {
		endpoint += "?" + query
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bodyReader)
	if err != nil {
		h.t.Fatalf("new action request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("callAction %s/%s: %v", artifactID, actionName, err)
	}
	return resp
}

func TestActionProxyForwardingAndTrustedHeaders(t *testing.T) {
	var (
		mu       sync.Mutex
		recorded []recordedUpstreamRequest
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		mu.Lock()
		recorded = append(recorded, recordedUpstreamRequest{
			Method:  r.Method,
			Path:    r.URL.Path,
			Query:   r.URL.RawQuery,
			Body:    string(rawBody),
			Headers: r.Header.Clone(),
		})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"method": r.Method,
			"path":   r.URL.Path,
			"actor":  r.Header.Get(contract.HeaderActorType),
			"user":   r.Header.Get(contract.HeaderUserID),
		})
	}))
	t.Cleanup(upstream.Close)

	driver := newFakeRuntimeDriver(upstream.URL)
	h := newTestHarness(t, driver)

	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "notes-api",
		Title:      "Notes API",
		Visibility: contract.VisibilityPublic,
	})
	archive := makeTarGz(t, map[string]string{
		"artifact.json": `{
			"title": "Notes API",
			"start": "node server.js",
			"actions": [
				{"name": "list_notes", "method": "GET", "path": "/api/notes?source=action"},
				{"name": "create_note", "method": "POST", "path": "/api/notes"},
				{"name": "patch_note", "method": "PATCH", "path": "/api/notes/latest"}
			]
		}`,
		"server.js": "// fake backend",
	})
	if resp := h.deployRaw(art.ID, "alice-token", "application/gzip", archive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy: %d %s", resp.StatusCode, readBody(t, resp))
	} else {
		resp.Body.Close()
	}

	t.Run("strips forged X-Catsco-* headers, omits platform auth credentials, stamps owner agent headers, and forwards payload", func(t *testing.T) {
		resp := h.callAction(art.ID, "create_note", "", "alice-token", map[string]any{
			"title": "Finish Ticket #5",
		}, map[string]string{
			"X-Catsco-User-Id":    "forged-user",
			"X-Catsco-Actor-Type": "human",
			"X-Catsco-Is-Owner":   "false",
			"X-Catsco-Evil":       "must-not-pass",
			"Cookie":              "catsco_session=alice-token",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("expected 201 from upstream, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		out := decodeJSON[map[string]any](t, resp)
		if out["ok"] != true || out["actor"] != string(contract.ActorTypeAgent) || out["user"] != "user-alice" {
			t.Fatalf("unexpected action response: %v", out)
		}

		mu.Lock()
		last := recorded[len(recorded)-1]
		mu.Unlock()

		if last.Method != http.MethodPost {
			t.Fatalf("expected upstream method POST, got %q", last.Method)
		}
		if last.Path != "/api/notes" {
			t.Fatalf("expected upstream path /api/notes, got %q", last.Path)
		}
		if !strings.Contains(last.Body, `"Finish Ticket #5"`) {
			t.Fatalf("expected forwarded JSON payload, got %q", last.Body)
		}
		if got := last.Headers.Get(contract.HeaderActorType); got != string(contract.ActorTypeAgent) {
			t.Fatalf("expected %s=%q, got %q", contract.HeaderActorType, contract.ActorTypeAgent, got)
		}
		if got := last.Headers.Get(contract.HeaderUserID); got != "user-alice" {
			t.Fatalf("expected %s=user-alice, got %q", contract.HeaderUserID, got)
		}
		if got := last.Headers.Get(contract.HeaderUserName); got != "Alice" {
			t.Fatalf("expected %s=Alice, got %q", contract.HeaderUserName, got)
		}
		if got := last.Headers.Get(contract.HeaderIsOwner); got != "true" {
			t.Fatalf("expected %s=true for owner, got %q", contract.HeaderIsOwner, got)
		}
		if got := last.Headers.Get(contract.HeaderArtifactID); got != art.ID {
			t.Fatalf("expected %s=%q, got %q", contract.HeaderArtifactID, art.ID, got)
		}
		if got := last.Headers.Get(contract.HeaderArtifactSlug); got != art.Slug {
			t.Fatalf("expected %s=%q, got %q", contract.HeaderArtifactSlug, art.Slug, got)
		}
		if got := last.Headers.Get("X-Catsco-Evil"); got != "" {
			t.Fatalf("forged X-Catsco-Evil header leaked: %q", got)
		}
		if got := last.Headers.Get("Authorization"); got != "" {
			t.Fatalf("platform Authorization header must not leak to Artifact container, got %q", got)
		}
		if got := last.Headers.Get("Cookie"); got != "" {
			t.Fatalf("platform Cookie header must not leak to Artifact container, got %q", got)
		}
	})

	t.Run("stamps X-Catsco-Is-Owner=false for non-owner signed-in Visitor and forwards PATCH method", func(t *testing.T) {
		resp := h.callAction(art.ID, "patch_note", "", "bob-token", map[string]any{
			"done": true,
		}, map[string]string{
			"X-Catsco-Is-Owner": "true",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()

		mu.Lock()
		last := recorded[len(recorded)-1]
		mu.Unlock()

		if last.Method != http.MethodPatch || last.Path != "/api/notes/latest" {
			t.Fatalf("expected PATCH /api/notes/latest, got %s %s", last.Method, last.Path)
		}
		if got := last.Headers.Get(contract.HeaderUserID); got != "user-bob" {
			t.Fatalf("expected user-bob, got %q", got)
		}
		if got := last.Headers.Get(contract.HeaderUserName); got != "Bob" {
			t.Fatalf("expected Bob, got %q", got)
		}
		if got := last.Headers.Get(contract.HeaderIsOwner); got != "false" {
			t.Fatalf("expected X-Catsco-Is-Owner=false for Bob, got %q", got)
		}
	})

	t.Run("merges declared action query params with caller query params for GET action", func(t *testing.T) {
		resp := h.callAction(art.ID, "list_notes", "limit=5", "bob-token", nil, nil)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()

		mu.Lock()
		last := recorded[len(recorded)-1]
		mu.Unlock()

		if last.Method != http.MethodGet || last.Path != "/api/notes" {
			t.Fatalf("expected GET /api/notes, got %s %s", last.Method, last.Path)
		}
		if !strings.Contains(last.Query, "source=action") || !strings.Contains(last.Query, "limit=5") {
			t.Fatalf("expected merged query params source=action and limit=5, got %q", last.Query)
		}
	})
}

type wakingFakeRuntimeDriver struct {
	mu          sync.Mutex
	endpoints   map[string]string // releaseID -> endpoint
	sleeping    map[string]bool   // releaseID -> sleeping
	wakeCalls   int
	resolveErr  error
	defaultURL  string
}

func newWakingFakeRuntimeDriver(defaultURL string) *wakingFakeRuntimeDriver {
	return &wakingFakeRuntimeDriver{
		endpoints:  make(map[string]string),
		sleeping:   make(map[string]bool),
		defaultURL: defaultURL,
	}
}

func (d *wakingFakeRuntimeDriver) Start(_ context.Context, spec runtime.StartSpec) (runtime.Instance, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.endpoints[spec.ReleaseID] = d.defaultURL
	d.sleeping[spec.ReleaseID] = false
	return runtime.Instance{
		ReleaseID: spec.ReleaseID,
		Endpoint:  d.defaultURL,
		BuildLog:  "started dynamic container",
	}, nil
}

func (d *wakingFakeRuntimeDriver) Stop(_ context.Context, _, releaseID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.endpoints, releaseID)
	delete(d.sleeping, releaseID)
	return nil
}

func (d *wakingFakeRuntimeDriver) Sleep(releaseID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sleeping[releaseID] = true
}

func (d *wakingFakeRuntimeDriver) IsSleeping(releaseID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sleeping[releaseID]
}

func (d *wakingFakeRuntimeDriver) WakeCalls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.wakeCalls
}

func (d *wakingFakeRuntimeDriver) ResolveEndpoint(_ context.Context, _, releaseID string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.resolveErr != nil {
		return "", d.resolveErr
	}
	ep, ok := d.endpoints[releaseID]
	if !ok {
		return "", fmt.Errorf("release %s not registered", releaseID)
	}
	if d.sleeping[releaseID] {
		d.sleeping[releaseID] = false
		d.wakeCalls++
	}
	return ep, nil
}

func TestActionAuthorizationAndReadWriteSemantics(t *testing.T) {
	var (
		mu       sync.Mutex
		hits     int
		lastReq  recordedUpstreamRequest
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		mu.Lock()
		hits++
		lastReq = recordedUpstreamRequest{
			Method:  r.Method,
			Path:    r.URL.Path,
			Query:   r.URL.RawQuery,
			Body:    string(rawBody),
			Headers: r.Header.Clone(),
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	}))
	t.Cleanup(upstream.Close)

	driver := newWakingFakeRuntimeDriver(upstream.URL)
	h := newTestHarness(t, driver)

	archive := makeTarGz(t, map[string]string{
		"artifact.json": `{
			"title": "Semantic Actions",
			"start": "node server.js",
			"actions": [
				{"name": "get_summary", "method": "GET", "path": "/api/summary"},
				{"name": "search_query", "method": "POST", "path": "/api/search", "read_only": true},
				{"name": "access_read_post", "method": "POST", "path": "/api/query", "access": "read"},
				{"name": "create_item", "method": "POST", "path": "/api/items"},
				{"name": "default_method_write", "path": "/api/default-write"},
				{"name": "delete_item", "method": "DELETE", "path": "/api/items/1"},
				{"name": "get_marked_write_bool", "method": "GET", "path": "/api/mutate", "read_only": false},
				{"name": "get_marked_write_access", "method": "GET", "path": "/api/mutate2", "access": "write"},
				{"name": "get_auth_required", "method": "GET", "path": "/api/me", "auth": "required"},
				{"name": "owner_reset", "method": "POST", "path": "/api/reset", "auth": "owner"}
			]
		}`,
		"server.js": "// fake backend",
	})

	pubArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "sem-public",
		Title:      "Public Semantic",
		Visibility: contract.VisibilityPublic,
	})
	pubDeployResp := h.deployRaw(pubArt.ID, "alice-token", "application/gzip", archive)
	if pubDeployResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy pub: %d %s", pubDeployResp.StatusCode, readBody(t, pubDeployResp))
	}
	pubDeploy := decodeJSON[contract.DeployResponse](t, pubDeployResp)

	privArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "sem-private",
		Title:      "Private Semantic",
		Visibility: contract.VisibilityPrivate,
	})
	if resp := h.deployRaw(privArt.ID, "alice-token", "application/gzip", archive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy priv: %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	friendsArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "sem-friends",
		Title:      "Friends Semantic",
		Visibility: contract.VisibilityFriends,
	})
	if resp := h.deployRaw(friendsArt.ID, "alice-token", "application/gzip", archive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy friends: %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	t.Run("anonymous Visitor is rejected on write actions without hitting upstream or waking sleeping container", func(t *testing.T) {
		driver.Sleep(pubDeploy.Release.ID)
		mu.Lock()
		hitsBefore := hits
		mu.Unlock()
		wakesBefore := driver.WakeCalls()

		writeActions := []string{
			"create_item",
			"default_method_write",
			"delete_item",
			"get_marked_write_bool",
			"get_marked_write_access",
			"get_auth_required",
			"owner_reset",
		}
		for _, actName := range writeActions {
			resp := h.callAction(pubArt.ID, actName, "", "", map[string]any{"x": 1}, map[string]string{
				"X-Catsco-User-Id": "forged-alice",
			})
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("anonymous %s: expected 401, got %d: %s", actName, resp.StatusCode, readBody(t, resp))
			}
			errResp := decodeJSON[contract.ErrorResponse](t, resp)
			if errResp.Code != "authentication_required" {
				t.Fatalf("anonymous %s: expected code authentication_required, got %+v", actName, errResp)
			}
		}

		mu.Lock()
		hitsAfter := hits
		mu.Unlock()
		if hitsAfter != hitsBefore {
			t.Fatalf("rejected anonymous write actions must never reach upstream (got %d hits)", hitsAfter-hitsBefore)
		}
		if driver.WakeCalls() != wakesBefore || !driver.IsSleeping(pubDeploy.Release.ID) {
			t.Fatalf("rejected anonymous write actions must not wake sleeping container (wakes=%d, sleeping=%v)",
				driver.WakeCalls()-wakesBefore, driver.IsSleeping(pubDeploy.Release.ID))
		}
	})

	t.Run("anonymous Visitor can invoke read-only actions on public Artifact with clean agent headers", func(t *testing.T) {
		for _, actName := range []string{"get_summary", "search_query", "access_read_post"} {
			resp := h.callAction(pubArt.ID, actName, "", "", map[string]any{"q": "hello"}, map[string]string{
				"X-Catsco-User-Id":    "forged-admin",
				"X-Catsco-User-Name":  "Forged Admin",
				"X-Catsco-Is-Owner":   "true",
				"X-Catsco-Actor-Type": "human",
			})
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("anonymous read-only %s: expected 200, got %d: %s", actName, resp.StatusCode, readBody(t, resp))
			}
			resp.Body.Close()

			mu.Lock()
			seen := lastReq.Headers
			mu.Unlock()
			if seen.Get(contract.HeaderActorType) != string(contract.ActorTypeAgent) {
				t.Fatalf("%s: expected X-Catsco-Actor-Type=agent, got %q", actName, seen.Get(contract.HeaderActorType))
			}
			if seen.Get(contract.HeaderIsOwner) != "false" {
				t.Fatalf("%s: expected X-Catsco-Is-Owner=false for anonymous, got %q", actName, seen.Get(contract.HeaderIsOwner))
			}
			if seen.Get(contract.HeaderUserID) != "" {
				t.Fatalf("%s: forged X-Catsco-User-Id leaked for anonymous Visitor: %q", actName, seen.Get(contract.HeaderUserID))
			}
			if seen.Get(contract.HeaderUserName) != "" {
				t.Fatalf("%s: forged X-Catsco-User-Name leaked for anonymous Visitor: %q", actName, seen.Get(contract.HeaderUserName))
			}
		}
	})

	t.Run("owner-only action rejects non-owner with 403 and allows owner", func(t *testing.T) {
		resp := h.callAction(pubArt.ID, "owner_reset", "", "bob-token", nil, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-owner on owner action: expected 403, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		errResp := decodeJSON[contract.ErrorResponse](t, resp)
		if errResp.Code != "forbidden" {
			t.Fatalf("expected forbidden code, got %+v", errResp)
		}

		resp = h.callAction(pubArt.ID, "owner_reset", "", "alice-token", nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("owner on owner action: expected 200, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()
	})

	t.Run("enforces Artifact visibility for private and friends Artifacts", func(t *testing.T) {
		// Private: friend Bob gets 403, owner Alice gets 200
		resp := h.callAction(privArt.ID, "get_summary", "", "bob-token", nil, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("friend on private action: expected 403, got %d", resp.StatusCode)
		}
		resp.Body.Close()

		resp = h.callAction(privArt.ID, "create_item", "", "alice-token", map[string]any{"name": "ok"}, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("owner on private action: expected 200, got %d", resp.StatusCode)
		}
		resp.Body.Close()

		// Friends: stranger Carol gets 403, friend Bob gets 200
		resp = h.callAction(friendsArt.ID, "get_summary", "", "carol-token", nil, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("stranger on friends action: expected 403, got %d", resp.StatusCode)
		}
		resp.Body.Close()

		resp = h.callAction(friendsArt.ID, "create_item", "", "bob-token", map[string]any{"name": "from-bob"}, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("friend on friends action: expected 200, got %d", resp.StatusCode)
		}
		resp.Body.Close()
	})
}

func TestActionWakesSleepingDynamicArtifact(t *testing.T) {
	var (
		mu      sync.Mutex
		lastReq recordedUpstreamRequest
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastReq = recordedUpstreamRequest{
			Method:  r.Method,
			Path:    r.URL.Path,
			Body:    string(rawBody),
			Headers: r.Header.Clone(),
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"woken":  true,
			"result": "saved",
		})
	}))
	t.Cleanup(upstream.Close)

	driver := newWakingFakeRuntimeDriver(upstream.URL)
	h := newTestHarness(t, driver)

	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "sleepy-dynamic",
		Title:      "Sleepy Dynamic App",
		Visibility: contract.VisibilityPrivate,
	})
	archive := makeTarGz(t, map[string]string{
		"artifact.json": `{
			"title": "Sleepy Dynamic App",
			"start": "python app.py",
			"actions": [
				{"name": "write_result", "method": "PUT", "path": "/api/results/42"}
			]
		}`,
		"app.py": "# fake python backend",
	})
	deployResp := h.deployRaw(art.ID, "alice-token", "application/gzip", archive)
	if deployResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy: %d %s", deployResp.StatusCode, readBody(t, deployResp))
	}
	deployed := decodeJSON[contract.DeployResponse](t, deployResp)

	// Simulate 15-minute idle auto-sleep.
	driver.Sleep(deployed.Release.ID)
	if !driver.IsSleeping(deployed.Release.ID) {
		t.Fatal("expected release to be marked sleeping")
	}

	resp := h.callAction(art.ID, "write_result", "", "alice-token", map[string]any{
		"summary": "analysis complete",
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after waking sleeping container, got %d: %s", resp.StatusCode, readBody(t, resp))
	}
	out := decodeJSON[map[string]any](t, resp)
	if out["woken"] != true || out["result"] != "saved" {
		t.Fatalf("unexpected wake action response: %v", out)
	}

	if driver.IsSleeping(deployed.Release.ID) {
		t.Fatal("expected container to be awake after Action invocation")
	}
	if driver.WakeCalls() != 1 {
		t.Fatalf("expected exactly 1 container wake via ResolveEndpoint, got %d", driver.WakeCalls())
	}

	mu.Lock()
	got := lastReq
	mu.Unlock()
	if got.Method != http.MethodPut || got.Path != "/api/results/42" {
		t.Fatalf("expected PUT /api/results/42, got %s %s", got.Method, got.Path)
	}
	if !strings.Contains(got.Body, "analysis complete") {
		t.Fatalf("expected forwarded payload, got %q", got.Body)
	}
	if got.Headers.Get(contract.HeaderActorType) != string(contract.ActorTypeAgent) {
		t.Fatalf("expected agent actor type header, got %q", got.Headers.Get(contract.HeaderActorType))
	}
	if got.Headers.Get(contract.HeaderUserID) != "user-alice" {
		t.Fatalf("expected user-alice header, got %q", got.Headers.Get(contract.HeaderUserID))
	}
}

func TestActionErrorsDoNotLeakInternalState(t *testing.T) {
	var upstreamHits int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	driver := newWakingFakeRuntimeDriver(upstream.URL)
	h := newTestHarness(t, driver)

	privArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "secret-ops",
		Title:      "Secret Ops",
		Visibility: contract.VisibilityPrivate,
	})
	dynArchive := makeTarGz(t, map[string]string{
		"artifact.json": `{
			"title": "Secret Ops",
			"start": "node server.js",
			"actions": [
				{"name": "real_secret_action", "method": "POST", "path": "/api/secret"},
				{"name": "bad_ssrf_action", "method": "POST", "path": "http://169.254.169.254/latest/meta-data"},
				{"name": "bad_traversal_action", "method": "POST", "path": "/api/../../etc/passwd"}
			]
		}`,
		"server.js": "// backend",
	})
	if resp := h.deployRaw(privArt.ID, "alice-token", "application/gzip", dynArchive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy priv: %d %s", resp.StatusCode, readBody(t, resp))
	} else {
		resp.Body.Close()
	}

	staticArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "static-with-action",
		Title:      "Static App",
		Visibility: contract.VisibilityPublic,
	})
	staticArchive := makeTarGz(t, map[string]string{
		"artifact.json": `{
			"title": "Static App",
			"actions": [
				{"name": "ping", "method": "GET", "path": "/api/ping"}
			]
		}`,
		"index.html": "<h1>Static</h1>",
	})
	if resp := h.deployRaw(staticArt.ID, "alice-token", "application/gzip", staticArchive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy static: %d %s", resp.StatusCode, readBody(t, resp))
	} else {
		resp.Body.Close()
	}

	t.Run("calling undeclared Action returns structured 404 without leaking declared actions or paths", func(t *testing.T) {
		resp := h.callAction(privArt.ID, "nonexistent_action", "", "alice-token", nil, nil)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404, got %d: %s", resp.StatusCode, body)
		}
		var errResp contract.ErrorResponse
		if err := json.Unmarshal([]byte(body), &errResp); err != nil {
			t.Fatalf("expected JSON error response: %v", err)
		}
		if errResp.Code != "action_not_found" {
			t.Fatalf("expected code action_not_found, got %+v", errResp)
		}
		if strings.Contains(body, "real_secret_action") || strings.Contains(body, h.dataDir) || strings.Contains(body, upstream.URL) {
			t.Fatalf("undeclared action error leaked internal state: %s", body)
		}
	})

	t.Run("unauthorized Visitor gets identical 403/401 whether Action exists or not (no action enumeration)", func(t *testing.T) {
		respDeclared := h.callAction(privArt.ID, "real_secret_action", "", "bob-token", nil, nil)
		bodyDeclared := readBody(t, respDeclared)
		respUndeclared := h.callAction(privArt.ID, "totally_made_up", "", "bob-token", nil, nil)
		bodyUndeclared := readBody(t, respUndeclared)

		if respDeclared.StatusCode != http.StatusForbidden || respUndeclared.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for both, got %d and %d", respDeclared.StatusCode, respUndeclared.StatusCode)
		}
		if bodyDeclared != bodyUndeclared {
			t.Fatalf("unauthorized error differed between declared and undeclared actions (enumeration leak):\ndeclared:   %s\nundeclared: %s",
				bodyDeclared, bodyUndeclared)
		}
		if strings.Contains(bodyDeclared, "real_secret_action") || strings.Contains(bodyDeclared, "Secret Ops") {
			t.Fatalf("unauthorized error leaked artifact/action details: %s", bodyDeclared)
		}
	})

	t.Run("calling Action on unknown Artifact returns structured 404", func(t *testing.T) {
		resp := h.callAction("art_unknown", "any_action", "", "alice-token", nil, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", resp.StatusCode)
		}
		errResp := decodeJSON[contract.ErrorResponse](t, resp)
		if errResp.Code != "not_found" {
			t.Fatalf("expected not_found, got %+v", errResp)
		}
	})

	t.Run("rejects unsafe Action target paths without hitting upstream", func(t *testing.T) {
		for _, badAction := range []string{"bad_ssrf_action", "bad_traversal_action"} {
			resp := h.callAction(privArt.ID, badAction, "", "alice-token", nil, nil)
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("%s: expected 422, got %d: %s", badAction, resp.StatusCode, readBody(t, resp))
			}
			errResp := decodeJSON[contract.ErrorResponse](t, resp)
			if errResp.Code != "invalid_action_spec" {
				t.Fatalf("%s: expected invalid_action_spec, got %+v", badAction, errResp)
			}
		}
		if upstreamHits != 0 {
			t.Fatalf("expected 0 upstream hits for invalid action targets, got %d", upstreamHits)
		}
	})

	t.Run("calling Action on static Artifact returns structured 400 without leaking storage paths", func(t *testing.T) {
		resp := h.callAction(staticArt.ID, "ping", "", "", nil, nil)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s", resp.StatusCode, body)
		}
		var errResp contract.ErrorResponse
		if err := json.Unmarshal([]byte(body), &errResp); err != nil {
			t.Fatalf("expected structured JSON error: %v", err)
		}
		if errResp.Code != "unsupported_mode" {
			t.Fatalf("expected unsupported_mode, got %+v", errResp)
		}
		if strings.Contains(body, h.dataDir) {
			t.Fatalf("static action error leaked host filesystem path: %s", body)
		}
	})

	t.Run("runtime ResolveEndpoint failure returns structured 502 without leaking raw internal driver error", func(t *testing.T) {
		driver.mu.Lock()
		driver.resolveErr = fmt.Errorf("docker daemon 10.0.0.5:2375 container c-secret-999 exited 137")
		driver.mu.Unlock()
		t.Cleanup(func() {
			driver.mu.Lock()
			driver.resolveErr = nil
			driver.mu.Unlock()
		})

		resp := h.callAction(privArt.ID, "real_secret_action", "", "alice-token", map[string]any{"k": "v"}, nil)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected 502, got %d: %s", resp.StatusCode, body)
		}
		var errResp contract.ErrorResponse
		if err := json.Unmarshal([]byte(body), &errResp); err != nil {
			t.Fatalf("expected structured JSON error: %v", err)
		}
		if errResp.Code != "runtime_unavailable" {
			t.Fatalf("expected runtime_unavailable, got %+v", errResp)
		}
		for _, secret := range []string{"10.0.0.5", "c-secret-999", "exited 137", "docker daemon"} {
			if strings.Contains(body, secret) {
				t.Fatalf("runtime error leaked internal detail %q: %s", secret, body)
			}
		}
	})
}

func TestSessionInjectionManifestValidationAndExposure(t *testing.T) {
	h := newTestHarness(t, nil)

	t.Run("exposes declared session_injection on both /access and /manifest", func(t *testing.T) {
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "inject-hint-app",
			Title:      "Inject Hint App",
			Visibility: contract.VisibilityPublic,
		})
		archive := makeTarGz(t, map[string]string{
			"artifact.json": `{
				"title": "Inject Hint App",
				"session_injection": {
					"enabled": true,
					"default_mode": "follow_active",
					"reason": "Send task updates to your active chat"
				}
			}`,
			"index.html": "<h1>Inject Hint</h1>",
		})
		resp := h.deployRaw(art.ID, "alice-token", "application/gzip", archive)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy: expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()

		accessResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/access", "", nil)
		if accessResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /access: expected 200, got %d: %s", accessResp.StatusCode, readBody(t, accessResp))
		}
		accessGot := decodeJSON[contract.AccessCheckResponse](t, accessResp)
		if accessGot.SessionInjection == nil {
			t.Fatalf("expected session_injection on /access, got nil: %+v", accessGot)
		}
		if !accessGot.SessionInjection.Enabled ||
			accessGot.SessionInjection.DefaultMode != contract.GrantModeFollowActive ||
			accessGot.SessionInjection.Reason != "Send task updates to your active chat" {
			t.Fatalf("unexpected /access session_injection: %+v", accessGot.SessionInjection)
		}

		manifestResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/manifest", "", nil)
		if manifestResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /manifest: expected 200, got %d: %s", manifestResp.StatusCode, readBody(t, manifestResp))
		}
		manifestGot := decodeJSON[contract.ArtifactManifestResponse](t, manifestResp)
		if manifestGot.SessionInjection == nil {
			t.Fatalf("expected session_injection on /manifest, got nil: %+v", manifestGot)
		}
		if !manifestGot.SessionInjection.Enabled ||
			manifestGot.SessionInjection.DefaultMode != contract.GrantModeFollowActive ||
			manifestGot.SessionInjection.Reason != "Send task updates to your active chat" {
			t.Fatalf("unexpected /manifest session_injection: %+v", manifestGot.SessionInjection)
		}
	})

	t.Run("defaults omitted session_injection.default_mode to pinned_session", func(t *testing.T) {
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "inject-default-mode",
			Title:      "Default Mode App",
			Visibility: contract.VisibilityPublic,
		})
		archive := makeTarGz(t, map[string]string{
			"artifact.json": `{
				"title": "Default Mode App",
				"session_injection": {
					"enabled": true
				}
			}`,
			"index.html": "<h1>Default Mode</h1>",
		})
		resp := h.deployRaw(art.ID, "alice-token", "application/gzip", archive)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy: expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()

		accessResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/access", "", nil)
		if accessResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /access: expected 200, got %d", accessResp.StatusCode)
		}
		accessGot := decodeJSON[contract.AccessCheckResponse](t, accessResp)
		if accessGot.SessionInjection == nil || !accessGot.SessionInjection.Enabled || accessGot.SessionInjection.DefaultMode != contract.GrantModePinnedSession {
			t.Fatalf("expected default_mode=pinned_session on /access, got %+v", accessGot.SessionInjection)
		}

		manifestResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/manifest", "", nil)
		if manifestResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /manifest: expected 200, got %d", manifestResp.StatusCode)
		}
		manifestGot := decodeJSON[contract.ArtifactManifestResponse](t, manifestResp)
		if manifestGot.SessionInjection == nil || !manifestGot.SessionInjection.Enabled || manifestGot.SessionInjection.DefaultMode != contract.GrantModePinnedSession {
			t.Fatalf("expected default_mode=pinned_session on /manifest, got %+v", manifestGot.SessionInjection)
		}
	})

	t.Run("omits session_injection cleanly when absent or before first deploy", func(t *testing.T) {
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "plain-display-app",
			Title:      "Plain Display",
			Visibility: contract.VisibilityPublic,
		})

		// Before first deploy: /access still returns 200 and omits session_injection.
		preAccess := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/access", "", nil)
		if preAccess.StatusCode != http.StatusOK {
			t.Fatalf("pre-deploy /access: expected 200, got %d", preAccess.StatusCode)
		}
		var preMap map[string]any
		if err := json.Unmarshal([]byte(readBody(t, preAccess)), &preMap); err != nil {
			t.Fatalf("decode pre-deploy /access JSON: %v", err)
		}
		if _, exists := preMap["session_injection"]; exists {
			t.Fatalf("expected session_injection to be omitted before deploy, got %v", preMap)
		}

		archive := makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"Plain Display"}`,
			"index.html":    "<h1>Plain</h1>",
		})
		resp := h.deployRaw(art.ID, "alice-token", "application/gzip", archive)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy: expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()

		accessResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/access", "", nil)
		if accessResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /access: expected 200, got %d", accessResp.StatusCode)
		}
		var accessMap map[string]any
		if err := json.Unmarshal([]byte(readBody(t, accessResp)), &accessMap); err != nil {
			t.Fatalf("decode /access JSON: %v", err)
		}
		if _, exists := accessMap["session_injection"]; exists {
			t.Fatalf("expected session_injection to be omitted on /access when absent, got %v", accessMap)
		}

		manifestResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/manifest", "", nil)
		if manifestResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /manifest: expected 200, got %d", manifestResp.StatusCode)
		}
		var manifestMap map[string]any
		if err := json.Unmarshal([]byte(readBody(t, manifestResp)), &manifestMap); err != nil {
			t.Fatalf("decode /manifest JSON: %v", err)
		}
		if _, exists := manifestMap["session_injection"]; exists {
			t.Fatalf("expected session_injection to be omitted on /manifest when absent, got %v", manifestMap)
		}
	})

	t.Run("does not leak session_injection on denied /access for private Artifact", func(t *testing.T) {
		privArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "private-inject-hint",
			Title:      "Private Inject",
			Visibility: contract.VisibilityPrivate,
		})
		archive := makeTarGz(t, map[string]string{
			"artifact.json": `{
				"title": "Private Inject",
				"session_injection": {
					"enabled": true,
					"default_mode": "follow_active",
					"reason": "SECRET-PRIVATE-REASON"
				}
			}`,
			"index.html": "<h1>Private</h1>",
		})
		resp := h.deployRaw(privArt.ID, "alice-token", "application/gzip", archive)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy: expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()

		denied := h.doJSON(http.MethodGet, "/v1/apps/"+privArt.ID+"/access", "bob-token", nil)
		deniedBody := readBody(t, denied)
		if denied.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for non-owner on private /access, got %d: %s", denied.StatusCode, deniedBody)
		}
		if strings.Contains(deniedBody, "session_injection") || strings.Contains(deniedBody, "SECRET-PRIVATE-REASON") {
			t.Fatalf("denied /access leaked session_injection details: %s", deniedBody)
		}
	})

	t.Run("rejects invalid session_injection.default_mode at deploy and preserves previous live Release", func(t *testing.T) {
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "invalid-inject-mode",
			Title:      "Invalid Mode App",
			Visibility: contract.VisibilityPublic,
		})

		goodArchive := makeTarGz(t, map[string]string{
			"artifact.json": `{
				"title": "Invalid Mode App",
				"session_injection": {
					"enabled": true,
					"default_mode": "pinned_session",
					"reason": "Good v1"
				}
			}`,
			"index.html": "<h1>Good v1</h1>",
		})
		goodResp := h.deployRaw(art.ID, "alice-token", "application/gzip", goodArchive)
		if goodResp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy good v1: expected 201, got %d: %s", goodResp.StatusCode, readBody(t, goodResp))
		}
		goodDeploy := decodeJSON[contract.DeployResponse](t, goodResp)

		badArchive := makeTarGz(t, map[string]string{
			"artifact.json": `{
				"title": "Invalid Mode App",
				"session_injection": {
					"enabled": true,
					"default_mode": "broadcast_all"
				}
			}`,
			"index.html": "<h1>Bad v2</h1>",
		})
		badResp := h.deployRaw(art.ID, "alice-token", "application/gzip", badArchive)
		if badResp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("deploy invalid default_mode: expected 422, got %d: %s", badResp.StatusCode, readBody(t, badResp))
		}
		errResp := decodeJSON[contract.ErrorResponse](t, badResp)
		if errResp.Code != "validation_failed" {
			t.Fatalf("expected validation_failed, got %+v", errResp)
		}

		// Previous healthy v1 Release remains live and untouched.
		accessResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/access", "", nil)
		if accessResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /access after rejected deploy: expected 200, got %d", accessResp.StatusCode)
		}
		accessGot := decodeJSON[contract.AccessCheckResponse](t, accessResp)
		if accessGot.SessionInjection == nil || accessGot.SessionInjection.Reason != "Good v1" {
			t.Fatalf("expected live v1 session_injection to remain intact, got %+v", accessGot.SessionInjection)
		}
		manifestResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/manifest", "", nil)
		manifestGot := decodeJSON[contract.ArtifactManifestResponse](t, manifestResp)
		if manifestGot.ReleaseID != goodDeploy.Release.ID {
			t.Fatalf("expected live release %q to remain unchanged, got %q", goodDeploy.Release.ID, manifestGot.ReleaseID)
		}
	})
}
