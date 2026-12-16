package server_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

type testHarness struct {
	t        *testing.T
	srv      *httptest.Server
	auth     *auth.DevVerifier
	store    store.Store
	dataDir  string
	domain   string
	client   *http.Client
	pipeline *release.Pipeline
}

func newTestHarness(t *testing.T, driver runtime.Driver) *testHarness {
	t.Helper()

	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "artifacts.db")
	st, err := store.OpenSQLite(dbPath)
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

	handler := server.New(server.Config{
		Store:    st,
		Auth:     verifier,
		Pipeline: pipeline,
		Driver:   driver,
		Domain:   "localhost",
		Scheme:   "http",
	})

	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	return &testHarness{
		t:        t,
		srv:      ts,
		auth:     verifier,
		store:    st,
		dataDir:  dataDir,
		domain:   "localhost",
		client:   ts.Client(),
		pipeline: pipeline,
	}
}

func (h *testHarness) doJSON(method, path, token string, body any) *http.Response {
	h.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			h.t.Fatalf("encode body: %v", err)
		}
	}
	req, err := http.NewRequest(method, h.srv.URL+path, &buf)
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("do request %s %s: %v", method, path, err)
	}
	return resp
}

func decodeJSON[T any](t *testing.T, resp *http.Response) T {
	t.Helper()
	defer resp.Body.Close()
	var out T
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode json (status %d): %v", resp.StatusCode, err)
	}
	return out
}

func TestCreateArtifact(t *testing.T) {
	h := newTestHarness(t, nil)

	t.Run("rejects unauthenticated creation", func(t *testing.T) {
		resp := h.doJSON(http.MethodPost, "/v1/apps", "", contract.CreateArtifactRequest{
			Slug:  "my-notes",
			Title: "My Notes",
		})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", resp.StatusCode)
		}
	})

	t.Run("creates private Artifact by default with subdomain URL", func(t *testing.T) {
		resp := h.doJSON(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
			Slug:        "my-notes",
			Title:       "My Notes",
			Description: "Personal notes",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("expected 201, got %d", resp.StatusCode)
		}
		art := decodeJSON[contract.Artifact](t, resp)
		if art.ID == "" {
			t.Fatal("expected non-empty Artifact ID")
		}
		if art.Slug != "my-notes" {
			t.Fatalf("expected slug my-notes, got %q", art.Slug)
		}
		if art.OwnerID != "user-alice" {
			t.Fatalf("expected owner user-alice, got %q", art.OwnerID)
		}
		if art.Visibility != contract.VisibilityPrivate {
			t.Fatalf("expected default visibility private, got %q", art.Visibility)
		}
		if art.URL != "http://my-notes.artifact.localhost" {
			t.Fatalf("expected url http://my-notes.artifact.localhost, got %q", art.URL)
		}
	})

	t.Run("rejects duplicate slug with conflict", func(t *testing.T) {
		resp := h.doJSON(http.MethodPost, "/v1/apps", "bob-token", contract.CreateArtifactRequest{
			Slug:  "my-notes",
			Title: "Duplicate",
		})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("expected 409, got %d", resp.StatusCode)
		}
	})

	t.Run("rejects invalid or reserved slug", func(t *testing.T) {
		for _, badSlug := range []string{"UPPER", "api", "-leading", "has.dot"} {
			resp := h.doJSON(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
				Slug:  badSlug,
				Title: "Bad",
			})
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("slug %q: expected 400, got %d", badSlug, resp.StatusCode)
			}
		}
	})
}

type fakeRuntimeDriver struct {
	mu         sync.Mutex
	startCalls int
	endpoints  map[string]string // releaseID -> endpoint
	startErr   error
	defaultURL string
}

func newFakeRuntimeDriver(defaultURL string) *fakeRuntimeDriver {
	return &fakeRuntimeDriver{
		endpoints:  make(map[string]string),
		defaultURL: defaultURL,
	}
}

func (f *fakeRuntimeDriver) Start(_ context.Context, spec runtime.StartSpec) (runtime.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCalls++
	if f.startErr != nil {
		return runtime.Instance{}, f.startErr
	}
	ep := f.defaultURL
	f.endpoints[spec.ReleaseID] = ep
	return runtime.Instance{
		ReleaseID: spec.ReleaseID,
		Endpoint:  ep,
		BuildLog:  "fake runtime started",
	}, nil
}

func (f *fakeRuntimeDriver) Stop(_ context.Context, _, releaseID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.endpoints, releaseID)
	return nil
}

func (f *fakeRuntimeDriver) ResolveEndpoint(_ context.Context, _, releaseID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ep, ok := f.endpoints[releaseID]
	if !ok {
		return "", fmt.Errorf("release %s not running", releaseID)
	}
	return ep, nil
}

func (f *fakeRuntimeDriver) StartCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startCalls
}

func makeTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar write header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("tar write body %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func (h *testHarness) createArtifact(token string, req contract.CreateArtifactRequest) contract.Artifact {
	h.t.Helper()
	resp := h.doJSON(http.MethodPost, "/v1/apps", token, req)
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		h.t.Fatalf("createArtifact %q: status %d: %s", req.Slug, resp.StatusCode, string(body))
	}
	return decodeJSON[contract.Artifact](h.t, resp)
}

func (h *testHarness) deployRaw(artifactID, token, contentType string, archive []byte) *http.Response {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/apps/"+artifactID+"/deploy", bytes.NewReader(archive))
	if err != nil {
		h.t.Fatalf("new deploy request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("deployRaw: %v", err)
	}
	return resp
}

func (h *testHarness) deployMultipart(artifactID, token, filename string, archive []byte) *http.Response {
	h.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("archive", filename)
	if err != nil {
		h.t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(archive); err != nil {
		h.t.Fatalf("write form file: %v", err)
	}
	if err := mw.Close(); err != nil {
		h.t.Fatalf("close multipart: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/apps/"+artifactID+"/deploy", &buf)
	if err != nil {
		h.t.Fatalf("new multipart deploy request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("deployMultipart: %v", err)
	}
	return resp
}

func (h *testHarness) doSubdomain(method, slug, path, token string, extraHeaders map[string]string) *http.Response {
	h.t.Helper()
	req, err := http.NewRequest(method, h.srv.URL+path, nil)
	if err != nil {
		h.t.Fatalf("new subdomain request: %v", err)
	}
	req.Host = slug + ".artifact." + h.domain + ":8080"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("doSubdomain %s %s: %v", slug, path, err)
	}
	return resp
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

func TestStaticDeployAndSubdomainServing(t *testing.T) {
	driver := newFakeRuntimeDriver("")
	h := newTestHarness(t, driver)

	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "landing",
		Title:      "Landing Page",
		Visibility: contract.VisibilityPublic,
	})

	t.Run("non-owner cannot deploy", func(t *testing.T) {
		tarGz := makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"Landing"}`,
			"index.html":    "<h1>v1</h1>",
		})
		resp := h.deployRaw(art.ID, "bob-token", "application/gzip", tarGz)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403, got %d", resp.StatusCode)
		}
	})

	var rel1ID string
	t.Run("deploys static tar.gz without starting any container and serves on subdomain", func(t *testing.T) {
		tarGz := makeTarGz(t, map[string]string{
			"./artifact.json": `{"title":"Landing Page"}`,
			"./index.html":    "<h1>Hello Static v1</h1>",
			"./assets/app.js": "console.log('v1');",
		})
		resp := h.deployRaw(art.ID, "alice-token", "application/gzip", tarGz)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		deployed := decodeJSON[contract.DeployResponse](t, resp)
		rel1ID = deployed.Release.ID
		if deployed.Release.Mode != contract.HostingModeStatic {
			t.Fatalf("expected static mode, got %q", deployed.Release.Mode)
		}
		if deployed.Release.Status != contract.ReleaseStatusLive {
			t.Fatalf("expected live status, got %q", deployed.Release.Status)
		}
		if deployed.Release.Version != 1 {
			t.Fatalf("expected version 1, got %d", deployed.Release.Version)
		}
		if deployed.Artifact.LiveReleaseID != rel1ID {
			t.Fatalf("expected live_release_id %q, got %q", rel1ID, deployed.Artifact.LiveReleaseID)
		}
		if driver.StartCount() != 0 {
			t.Fatalf("expected 0 container starts for static Artifact, got %d", driver.StartCount())
		}

		// Serve root index.html on subdomain
		pageResp := h.doSubdomain(http.MethodGet, "landing", "/", "", nil)
		body := readBody(t, pageResp)
		if pageResp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on subdomain root, got %d: %s", pageResp.StatusCode, body)
		}
		if !strings.Contains(body, "Hello Static v1") {
			t.Fatalf("expected v1 body, got %q", body)
		}

		// Serve nested asset on subdomain
		assetResp := h.doSubdomain(http.MethodGet, "landing", "/assets/app.js", "", nil)
		assetBody := readBody(t, assetResp)
		if assetResp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on asset, got %d", assetResp.StatusCode)
		}
		if !strings.Contains(assetBody, "console.log('v1')") {
			t.Fatalf("expected js body, got %q", assetBody)
		}
	})

	t.Run("deploys second Release via multipart zip and promotes atomically", func(t *testing.T) {
		zipBytes := makeZip(t, map[string]string{
			"index.html": "<h1>Hello Static v2</h1>",
		})
		resp := h.deployMultipart(art.ID, "alice-token", "bundle.zip", zipBytes)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		deployed := decodeJSON[contract.DeployResponse](t, resp)
		if deployed.Release.Version != 2 {
			t.Fatalf("expected version 2, got %d", deployed.Release.Version)
		}
		if deployed.Release.ID == rel1ID {
			t.Fatalf("expected distinct release ID from v1")
		}
		if driver.StartCount() != 0 {
			t.Fatalf("expected 0 container starts for static zip deploy, got %d", driver.StartCount())
		}

		pageResp := h.doSubdomain(http.MethodGet, "landing", "/", "", nil)
		body := readBody(t, pageResp)
		if pageResp.StatusCode != http.StatusOK || !strings.Contains(body, "Hello Static v2") {
			t.Fatalf("expected 200 with v2 body, got %d %q", pageResp.StatusCode, body)
		}
	})

	t.Run("returns 404 for unknown subdomain slug", func(t *testing.T) {
		resp := h.doSubdomain(http.MethodGet, "does-not-exist", "/", "", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", resp.StatusCode)
		}
	})
}

func TestManifestValidationPreservesLiveRelease(t *testing.T) {
	driver := newFakeRuntimeDriver("")
	driver.startErr = fmt.Errorf("healthcheck failed on /health")
	h := newTestHarness(t, driver)

	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "validated-app",
		Title:      "Validated App",
		Visibility: contract.VisibilityPublic,
	})

	// Deploy valid static v1 first
	v1Resp := h.deployRaw(art.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Validated App"}`,
		"index.html":    "<h1>Live v1</h1>",
	}))
	if v1Resp.StatusCode != http.StatusCreated {
		t.Fatalf("v1 deploy failed: %d %s", v1Resp.StatusCode, readBody(t, v1Resp))
	}
	v1 := decodeJSON[contract.DeployResponse](t, v1Resp)

	assertV1StillLive := func(t *testing.T) {
		t.Helper()
		page := h.doSubdomain(http.MethodGet, "validated-app", "/", "", nil)
		body := readBody(t, page)
		if page.StatusCode != http.StatusOK || !strings.Contains(body, "Live v1") {
			t.Fatalf("expected v1 to remain live, got %d %q", page.StatusCode, body)
		}
	}

	t.Run("rejects manifest with neither start nor index.html", func(t *testing.T) {
		badArchive := makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"Missing Index"}`,
			"notes.txt":     "no index.html here",
		})
		resp := h.deployRaw(art.ID, "alice-token", "application/gzip", badArchive)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		errResp := decodeJSON[contract.ErrorResponse](t, resp)
		if !strings.Contains(errResp.Error, "index.html") || !strings.Contains(errResp.Error, "start") {
			t.Fatalf("expected actionable error mentioning index.html and start, got %q", errResp.Error)
		}
		if errResp.ReleaseID == "" {
			t.Fatal("expected failed release_id to be returned for diagnostics")
		}
		assertV1StillLive(t)
	})

	t.Run("rejects malformed artifact.json", func(t *testing.T) {
		badArchive := makeTarGz(t, map[string]string{
			"artifact.json": `{not-json`,
			"index.html":    "<h1>Broken</h1>",
		})
		resp := h.deployRaw(art.ID, "alice-token", "application/gzip", badArchive)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		errResp := decodeJSON[contract.ErrorResponse](t, resp)
		if !strings.Contains(errResp.Error, "artifact.json") {
			t.Fatalf("expected error mentioning artifact.json, got %q", errResp.Error)
		}
		assertV1StillLive(t)
	})

	t.Run("rejects path traversal in archive", func(t *testing.T) {
		badArchive := makeTarGz(t, map[string]string{
			"../escape.html": "<h1>Nope</h1>",
			"index.html":     "<h1>Bad</h1>",
		})
		resp := h.deployRaw(art.ID, "alice-token", "application/gzip", badArchive)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()
		assertV1StillLive(t)
	})

	t.Run("failed dynamic runtime start preserves existing static live Release", func(t *testing.T) {
		dynArchive := makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"Now Dynamic","start":"node server.js"}`,
			"server.js":     "console.log('hi')",
		})
		resp := h.deployRaw(art.ID, "alice-token", "application/gzip", dynArchive)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected 502, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		errResp := decodeJSON[contract.ErrorResponse](t, resp)
		if !strings.Contains(errResp.Error, "healthcheck failed") {
			t.Fatalf("expected runtime error message, got %q", errResp.Error)
		}
		assertV1StillLive(t)
	})

	t.Run("owner can inspect persisted Release history including failures", func(t *testing.T) {
		resp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/releases", "alice-token", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		list := decodeJSON[contract.ListReleasesResponse](t, resp)
		if len(list.Releases) != 5 {
			t.Fatalf("expected 5 releases (1 live + 4 failed), got %d", len(list.Releases))
		}
		var foundLive bool
		for _, r := range list.Releases {
			if r.ID == v1.Release.ID && r.Status == contract.ReleaseStatusLive {
				foundLive = true
			}
		}
		if !foundLive {
			t.Fatalf("expected v1 release %q to remain live in release history", v1.Release.ID)
		}
	})
}

func TestVisibilityAndTrustedHeaderStripping(t *testing.T) {
	// Upstream echo server representing a dynamic Artifact backend that records
	// every incoming X-Catsco-* header it observes.
	var (
		mu             sync.Mutex
		upstreamHits   int
		lastSeenHeader http.Header
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		upstreamHits++
		lastSeenHeader = r.Header.Clone()
		mu.Unlock()

		seen := make(map[string]string)
		for k, vals := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-catsco-") {
				seen[k] = strings.Join(vals, ",")
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(seen)
	}))
	t.Cleanup(upstream.Close)

	driver := newFakeRuntimeDriver(upstream.URL)
	h := newTestHarness(t, driver)

	dynArchive := makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Echo App","start":"node server.js"}`,
		"server.js":     "// fake dynamic app",
	})
	staticArchive := makeTarGz(t, map[string]string{
		"index.html": "<h1>Static Visibility</h1>",
	})

	privateArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-private",
		Title:      "Alice Private",
		Visibility: contract.VisibilityPrivate,
	})
	if resp := h.deployRaw(privateArt.ID, "alice-token", "application/gzip", staticArchive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy private: %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	friendsArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-friends",
		Title:      "Alice Friends",
		Visibility: contract.VisibilityFriends,
	})
	if resp := h.deployRaw(friendsArt.ID, "alice-token", "application/gzip", dynArchive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy friends: %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	publicArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-public",
		Title:      "Alice Public",
		Visibility: contract.VisibilityPublic,
	})
	if resp := h.deployRaw(publicArt.ID, "alice-token", "application/gzip", dynArchive); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy public: %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	t.Run("private Artifact allows only owner", func(t *testing.T) {
		if resp := h.doSubdomain(http.MethodGet, "alice-private", "/", "", nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous on private: expected 401, got %d", resp.StatusCode)
		} else {
			resp.Body.Close()
		}
		if resp := h.doSubdomain(http.MethodGet, "alice-private", "/", "bob-token", nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("friend on private: expected 403, got %d", resp.StatusCode)
		} else {
			resp.Body.Close()
		}
		resp := h.doSubdomain(http.MethodGet, "alice-private", "/", "alice-token", nil)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Static Visibility") {
			t.Fatalf("owner on private: expected 200, got %d %q", resp.StatusCode, body)
		}
	})

	t.Run("friends-only Artifact allows owner and friend, blocks anonymous and stranger before upstream", func(t *testing.T) {
		mu.Lock()
		hitsBefore := upstreamHits
		mu.Unlock()

		if resp := h.doSubdomain(http.MethodGet, "alice-friends", "/", "", map[string]string{
			"X-Catsco-User-Id": "user-alice",
		}); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous with forged header on friends: expected 401, got %d", resp.StatusCode)
		} else {
			resp.Body.Close()
		}

		if resp := h.doSubdomain(http.MethodGet, "alice-friends", "/", "carol-token", map[string]string{
			"X-Catsco-User-Id": "user-alice",
		}); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-friend Carol on friends: expected 403, got %d", resp.StatusCode)
		} else {
			resp.Body.Close()
		}

		mu.Lock()
		if upstreamHits != hitsBefore {
			t.Fatalf("unauthorized requests must never reach Artifact upstream (got %d hits)", upstreamHits-hitsBefore)
		}
		mu.Unlock()

		// Friend Bob accesses via Bearer token
		resp := h.doSubdomain(http.MethodGet, "alice-friends", "/", "bob-token", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("friend Bob: expected 200, got %d", resp.StatusCode)
		}
		seen := decodeJSON[map[string]string](t, resp)
		if seen[contract.HeaderUserID] != "user-bob" {
			t.Fatalf("expected X-Catsco-User-Id=user-bob, got %v", seen)
		}
	})

	t.Run("public Artifact allows anonymous read and strips all forged X-Catsco-* headers", func(t *testing.T) {
		resp := h.doSubdomain(http.MethodGet, "alice-public", "/", "", map[string]string{
			"X-Catsco-User-Id":   "forged-admin",
			"X-Catsco-User-Name": "Forged Admin",
			"X-Catsco-Evil":      "injected",
			"x-catsco-lower":     "spoofed",
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("anonymous on public: expected 200, got %d", resp.StatusCode)
		}
		seen := decodeJSON[map[string]string](t, resp)
		if _, exists := seen[contract.HeaderUserID]; exists {
			t.Fatalf("forged X-Catsco-User-Id leaked for anonymous Visitor: %v", seen)
		}
		if _, exists := seen[contract.HeaderUserName]; exists {
			t.Fatalf("forged X-Catsco-User-Name leaked for anonymous Visitor: %v", seen)
		}
		if _, exists := seen["X-Catsco-Evil"]; exists {
			t.Fatalf("forged X-Catsco-Evil leaked: %v", seen)
		}
		if _, exists := seen["X-Catsco-Lower"]; exists {
			t.Fatalf("forged x-catsco-lower leaked: %v", seen)
		}
		if seen[contract.HeaderArtifactID] != publicArt.ID {
			t.Fatalf("expected trusted X-Catsco-Artifact-Id=%q, got %v", publicArt.ID, seen)
		}
	})

	t.Run("public Artifact stamps trusted X-Catsco-User-Id for signed-in Visitor and overwrites forged value", func(t *testing.T) {
		resp := h.doSubdomain(http.MethodGet, "alice-public", "/", "", map[string]string{
			"Cookie":           auth.DevSessionCookieName + "=carol-token",
			"X-Catsco-User-Id": "user-alice",
			"X-Catsco-Spoof":   "must-be-stripped",
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("signed-in Carol via cookie on public: expected 200, got %d", resp.StatusCode)
		}
		seen := decodeJSON[map[string]string](t, resp)
		if seen[contract.HeaderUserID] != "user-carol" {
			t.Fatalf("expected stamped X-Catsco-User-Id=user-carol, got %v", seen)
		}
		if seen[contract.HeaderUserName] != "Carol" {
			t.Fatalf("expected stamped X-Catsco-User-Name=Carol, got %v", seen)
		}
		if _, exists := seen["X-Catsco-Spoof"]; exists {
			t.Fatalf("forged X-Catsco-Spoof leaked: %v", seen)
		}

		mu.Lock()
		defer mu.Unlock()
		if got := lastSeenHeader.Get(contract.HeaderUserID); got != "user-carol" {
			t.Fatalf("upstream observed header %q, want user-carol", got)
		}
	})
}

func TestSidebarListAndAccessCheck(t *testing.T) {
	h := newTestHarness(t, nil)

	alicePriv := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-priv",
		Title:      "Alice Secret",
		Visibility: contract.VisibilityPrivate,
	})
	aliceFriends := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-friends",
		Title:      "Alice Circle",
		Visibility: contract.VisibilityFriends,
	})
	alicePub := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-pub",
		Title:      "Alice Public",
		Visibility: contract.VisibilityPublic,
	})
	bobPriv := h.createArtifact("bob-token", contract.CreateArtifactRequest{
		Slug:       "bob-priv",
		Title:      "Bob Secret",
		Visibility: contract.VisibilityPrivate,
	})

	listSlugs := func(t *testing.T, path, token string) map[string]bool {
		t.Helper()
		resp := h.doJSON(http.MethodGet, path, token, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s (token=%q): expected 200, got %d: %s", path, token, resp.StatusCode, readBody(t, resp))
		}
		out := decodeJSON[contract.ListArtifactsResponse](t, resp)
		slugs := make(map[string]bool, len(out.Artifacts))
		for _, a := range out.Artifacts {
			slugs[a.Slug] = true
			if a.URL == "" {
				t.Fatalf("expected URL populated on %q", a.Slug)
			}
		}
		return slugs
	}

	assertSlugSet := func(t *testing.T, got map[string]bool, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("slug set mismatch: got %v, want %v", got, want)
		}
		for _, w := range want {
			if !got[w] {
				t.Fatalf("missing expected slug %q in %v", w, got)
			}
		}
	}

	t.Run("GET /v1/apps filters accurately by viewer access", func(t *testing.T) {
		assertSlugSet(t, listSlugs(t, "/v1/apps", ""), "alice-pub")
		assertSlugSet(t, listSlugs(t, "/v1/apps", "alice-token"), "alice-priv", "alice-friends", "alice-pub")
		assertSlugSet(t, listSlugs(t, "/v1/apps", "bob-token"), "bob-priv", "alice-friends", "alice-pub")
		assertSlugSet(t, listSlugs(t, "/v1/apps", "carol-token"), "alice-pub")
		assertSlugSet(t, listSlugs(t, "/v1/apps?mine=true", "bob-token"), "bob-priv")

		resp := h.doJSON(http.MethodGet, "/v1/apps?mine=true", "", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous ?mine=true: expected 401, got %d", resp.StatusCode)
		}
	})

	t.Run("GET /v1/apps/{id}/access enforces visibility without leaking private metadata", func(t *testing.T) {
		// Private: anonymous -> 401, no title leak
		resp := h.doJSON(http.MethodGet, "/v1/apps/"+alicePriv.ID+"/access", "", nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("private anon access: expected 401, got %d", resp.StatusCode)
		}
		denied := decodeJSON[contract.AccessCheckResponse](t, resp)
		if denied.Allowed || denied.Title != "" || denied.Slug != "" {
			t.Fatalf("expected denied with no leaked metadata, got %+v", denied)
		}

		// Private: friend Bob -> 403, no title leak
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+alicePriv.ID+"/access", "bob-token", nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("private friend access: expected 403, got %d", resp.StatusCode)
		}
		denied = decodeJSON[contract.AccessCheckResponse](t, resp)
		if denied.Allowed || denied.Title != "" {
			t.Fatalf("expected denied with no leaked metadata, got %+v", denied)
		}

		// Private: owner Alice -> 200
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+alicePriv.ID+"/access", "alice-token", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("private owner access: expected 200, got %d", resp.StatusCode)
		}
		okResp := decodeJSON[contract.AccessCheckResponse](t, resp)
		if !okResp.Allowed || !okResp.IsOwner || okResp.AppID != alicePriv.ID || okResp.Title != "Alice Secret" || okResp.VisitorUserID != "user-alice" {
			t.Fatalf("unexpected owner access response: %+v", okResp)
		}

		// Friends-only: Carol -> 403, Bob -> 200
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+aliceFriends.ID+"/access", "carol-token", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("friends non-friend access: expected 403, got %d", resp.StatusCode)
		}
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+aliceFriends.ID+"/access", "bob-token", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("friends Bob access: expected 200, got %d", resp.StatusCode)
		}
		okResp = decodeJSON[contract.AccessCheckResponse](t, resp)
		if !okResp.Allowed || okResp.IsOwner || okResp.VisitorUserID != "user-bob" || okResp.URL != "http://alice-friends.artifact.localhost" {
			t.Fatalf("unexpected friend access response: %+v", okResp)
		}

		// Public: anonymous -> 200 (unauthenticated), Carol -> 200 (authenticated)
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+alicePub.ID+"/access", "", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("public anon access: expected 200, got %d", resp.StatusCode)
		}
		okResp = decodeJSON[contract.AccessCheckResponse](t, resp)
		if !okResp.Allowed || okResp.Authenticated || okResp.VisitorUserID != "" || okResp.Title != "Alice Public" {
			t.Fatalf("unexpected public anon access response: %+v", okResp)
		}

		resp = h.doJSON(http.MethodGet, "/v1/apps/"+alicePub.ID+"/access", "carol-token", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("public carol access: expected 200, got %d", resp.StatusCode)
		}
		okResp = decodeJSON[contract.AccessCheckResponse](t, resp)
		if !okResp.Allowed || !okResp.Authenticated || okResp.VisitorUserID != "user-carol" {
			t.Fatalf("unexpected public carol access response: %+v", okResp)
		}

		// Missing artifact -> 404
		resp = h.doJSON(http.MethodGet, "/v1/apps/art_missing/access", "alice-token", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("missing artifact access: expected 404, got %d", resp.StatusCode)
		}
	})

	t.Run("PATCH and DELETE enforce owner-only mutations and update access immediately", func(t *testing.T) {
		pub := contract.VisibilityPublic
		// Bob cannot update Alice's Artifact
		resp := h.doJSON(http.MethodPatch, "/v1/apps/"+alicePriv.ID, "bob-token", contract.UpdateArtifactRequest{
			Visibility: &pub,
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-owner PATCH: expected 403, got %d", resp.StatusCode)
		}

		// Alice updates alice-priv to public
		resp = h.doJSON(http.MethodPatch, "/v1/apps/"+alicePriv.ID, "alice-token", contract.UpdateArtifactRequest{
			Visibility: &pub,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("owner PATCH: expected 200, got %d", resp.StatusCode)
		}
		updated := decodeJSON[contract.Artifact](t, resp)
		if updated.Visibility != contract.VisibilityPublic {
			t.Fatalf("expected updated visibility public, got %q", updated.Visibility)
		}

		// Anonymous can now access alice-priv
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+alicePriv.ID+"/access", "", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("anonymous access after making public: expected 200, got %d", resp.StatusCode)
		}

		// Owner can delete bobPriv; Alice cannot
		resp = h.doJSON(http.MethodDelete, "/v1/apps/"+bobPriv.ID, "alice-token", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-owner DELETE: expected 403, got %d", resp.StatusCode)
		}
		resp = h.doJSON(http.MethodDelete, "/v1/apps/"+bobPriv.ID, "bob-token", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("owner DELETE: expected 204, got %d", resp.StatusCode)
		}
		resp = h.doJSON(http.MethodGet, "/v1/apps/"+bobPriv.ID, "bob-token", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET after DELETE: expected 404, got %d", resp.StatusCode)
		}
	})
}

func TestArtifactURLPreservesNonStandardPort(t *testing.T) {
	cases := []struct {
		name          string
		domain        string
		scheme        string
		publicBaseURL string
		publicPort    string
		wantURL       string
	}{
		{
			name:          "non-standard http port from PublicBaseURL",
			domain:        "localhost",
			scheme:        "http",
			publicBaseURL: "http://127.0.0.1:18080",
			wantURL:       "http://reading-vault.artifact.localhost:18080",
		},
		{
			name:       "non-standard http port from PublicPort",
			domain:     "localhost",
			scheme:     "http",
			publicPort: "18080",
			wantURL:    "http://reading-vault.artifact.localhost:18080",
		},
		{
			name:          "standard http port 80 omitted",
			domain:        "localhost",
			scheme:        "http",
			publicBaseURL: "http://127.0.0.1:80",
			wantURL:       "http://reading-vault.artifact.localhost",
		},
		{
			name:          "standard https port 443 omitted",
			domain:        "catsco.ai",
			scheme:        "https",
			publicBaseURL: "https://catsco.ai:443",
			wantURL:       "https://reading-vault.artifact.catsco.ai",
		},
		{
			name:          "non-standard https port 8443 preserved",
			domain:        "catsco.ai",
			scheme:        "https",
			publicBaseURL: "https://catsco.ai:8443",
			wantURL:       "https://reading-vault.artifact.catsco.ai:8443",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			st, err := store.OpenSQLite(filepath.Join(dataDir, "artifacts.db"))
			if err != nil {
				t.Fatalf("OpenSQLite: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })

			verifier := auth.NewDevVerifier()
			verifier.AddUser("alice-token", "user-alice", "Alice")

			handler := server.New(server.Config{
				Store:         st,
				Auth:          verifier,
				Domain:        tc.domain,
				Scheme:        tc.scheme,
				PublicBaseURL: tc.publicBaseURL,
				PublicPort:    tc.publicPort,
			})
			ts := httptest.NewServer(handler)
			t.Cleanup(ts.Close)

			body, _ := json.Marshal(contract.CreateArtifactRequest{
				Slug:       "reading-vault",
				Title:      "Reading Vault",
				Visibility: contract.VisibilityPublic,
			})
			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/apps", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer alice-token")
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatalf("POST /v1/apps: %v", err)
			}
			if resp.StatusCode != http.StatusCreated {
				t.Fatalf("expected 201, got %d", resp.StatusCode)
			}
			created := decodeJSON[contract.Artifact](t, resp)
			if created.URL != tc.wantURL {
				t.Fatalf("create URL: got %q, want %q", created.URL, tc.wantURL)
			}

			accResp, err := ts.Client().Get(ts.URL + "/v1/apps/" + created.ID + "/access")
			if err != nil {
				t.Fatalf("GET /access: %v", err)
			}
			acc := decodeJSON[contract.AccessCheckResponse](t, accResp)
			if acc.URL != tc.wantURL {
				t.Fatalf("access URL: got %q, want %q", acc.URL, tc.wantURL)
			}
		})
	}
}
