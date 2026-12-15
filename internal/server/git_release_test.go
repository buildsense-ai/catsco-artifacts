package server_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/gitrepo"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

type gitTestHarness struct {
	*testHarness
	gitMgr *gitrepo.Manager
}

func newGitTestHarness(t *testing.T, driver runtime.Driver) *gitTestHarness {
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

	gitMgr := gitrepo.NewManager(dataDir)

	pipeline := release.NewPipeline(release.Config{
		Store:     st,
		DataDir:   dataDir,
		Driver:    driver,
		Committer: gitMgr,
	})

	handler := server.New(server.Config{
		Store:    st,
		Auth:     verifier,
		Pipeline: pipeline,
		Driver:   driver,
		Git:      gitMgr,
		Domain:   "localhost",
		Scheme:   "http",
	})

	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	return &gitTestHarness{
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
		gitMgr: gitMgr,
	}
}

func withBasicAuthURL(t *testing.T, rawURL, username, password string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse url %q: %v", rawURL, err)
	}
	if password != "" {
		u.User = url.UserPassword(username, password)
	} else if username != "" {
		u.User = url.User(username)
	}
	return u.String()
}

func runGit(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	fullArgs := append([]string{"-c", "credential.helper="}, args...)
	cmd := exec.Command("git", fullArgs...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"GCM_INTERACTIVE=never",
		"GIT_AUTHOR_NAME=Test Agent",
		"GIT_AUTHOR_EMAIL=agent@example.com",
		"GIT_COMMITTER_NAME=Test Agent",
		"GIT_COMMITTER_EMAIL=agent@example.com",
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func mustRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runGit(t, dir, args...)
	if err != nil {
		t.Fatalf("git %v failed: %v\noutput:\n%s", args, err, out)
	}
	return strings.TrimSpace(out)
}

func TestDeployCommitsIntoBareGitAndCloneReflectsLatest(t *testing.T) {
	h := newGitTestHarness(t, nil)

	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "notes-app",
		Title:      "Notes App",
		Visibility: contract.VisibilityPrivate,
	})
	if art.GitURL == "" {
		t.Fatalf("expected non-empty git_url on created Artifact")
	}
	if !strings.HasSuffix(art.GitURL, ".git") {
		t.Fatalf("expected git_url to end with .git, got %q", art.GitURL)
	}

	// Deploy v1 via tar.gz upload
	v1Tar := makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Notes v1"}`,
		"index.html":    "<h1>Notes v1</h1>",
		"old.txt":       "remove me in v2",
	})
	resp := h.deployRaw(art.ID, "alice-token", "application/gzip", v1Tar)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("v1 deploy: expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
	}
	v1 := decodeJSON[contract.DeployResponse](t, resp)
	if v1.Release.CommitSHA == "" {
		t.Fatalf("expected deploy v1 to record CommitSHA in bare Git repo")
	}

	// Anonymous clone of private Artifact must be rejected
	anonDir := filepath.Join(t.TempDir(), "anon-clone")
	if out, err := runGit(t, "", "clone", art.GitURL, anonDir); err == nil {
		t.Fatalf("expected anonymous git clone of private Artifact to fail, output:\n%s", out)
	}

	// Non-owner clone of private Artifact must be rejected
	bobDir := filepath.Join(t.TempDir(), "bob-clone")
	bobURL := withBasicAuthURL(t, art.GitURL, "x-access-token", "bob-token")
	if out, err := runGit(t, "", "clone", bobURL, bobDir); err == nil {
		t.Fatalf("expected non-owner git clone of private Artifact to fail, output:\n%s", out)
	}

	// Owner clone with HTTP Basic auth succeeds and matches deployed v1
	aliceDir := filepath.Join(t.TempDir(), "alice-clone")
	aliceURL := withBasicAuthURL(t, art.GitURL, "x-access-token", "alice-token")
	mustRunGit(t, "", "clone", aliceURL, aliceDir)

	gotHTML, err := os.ReadFile(filepath.Join(aliceDir, "index.html"))
	if err != nil {
		t.Fatalf("read cloned index.html: %v", err)
	}
	if string(gotHTML) != "<h1>Notes v1</h1>" {
		t.Fatalf("expected cloned index.html v1, got %q", string(gotHTML))
	}
	headSHA := mustRunGit(t, aliceDir, "rev-parse", "HEAD")
	if headSHA != v1.Release.CommitSHA {
		t.Fatalf("expected cloned HEAD %q to equal v1 CommitSHA %q", headSHA, v1.Release.CommitSHA)
	}

	// Deploy v2 via zip upload (without old.txt)
	v2Zip := makeZip(t, map[string]string{
		"artifact.json": `{"title":"Notes v2"}`,
		"index.html":    "<h1>Notes v2</h1>",
	})
	resp = h.deployMultipart(art.ID, "alice-token", "v2.zip", v2Zip)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("v2 deploy: expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
	}
	v2 := decodeJSON[contract.DeployResponse](t, resp)
	if v2.Release.CommitSHA == "" || v2.Release.CommitSHA == v1.Release.CommitSHA {
		t.Fatalf("expected distinct v2 CommitSHA, got %q (v1 was %q)", v2.Release.CommitSHA, v1.Release.CommitSHA)
	}

	// Pulling in existing clone updates working tree to v2 and removes old.txt
	mustRunGit(t, aliceDir, "pull", "--ff-only")
	gotHTML, err = os.ReadFile(filepath.Join(aliceDir, "index.html"))
	if err != nil {
		t.Fatalf("read pulled index.html: %v", err)
	}
	if string(gotHTML) != "<h1>Notes v2</h1>" {
		t.Fatalf("expected pulled index.html v2, got %q", string(gotHTML))
	}
	if _, err := os.Stat(filepath.Join(aliceDir, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected old.txt to be removed after v2 deploy, stat err: %v", err)
	}
	headSHA = mustRunGit(t, aliceDir, "rev-parse", "HEAD")
	if headSHA != v2.Release.CommitSHA {
		t.Fatalf("expected pulled HEAD %q to equal v2 CommitSHA %q", headSHA, v2.Release.CommitSHA)
	}

	// Sanity check commit history has 2 commits
	countStr := mustRunGit(t, aliceDir, "rev-list", "--count", "HEAD")
	if countStr != fmt.Sprintf("%d", 2) {
		t.Fatalf("expected 2 commits in history, got %s", countStr)
	}
}

func TestGitPushTriggersReleaseAndUpdatesLiveTraffic(t *testing.T) {
	h := newGitTestHarness(t, nil)

	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "git-pushed-app",
		Title:      "Git Pushed App",
		Visibility: contract.VisibilityPublic,
	})

	workDir := filepath.Join(t.TempDir(), "local-repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}
	mustRunGit(t, workDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(workDir, "artifact.json"), []byte(`{"title":"Git Pushed v1"}`), 0o644); err != nil {
		t.Fatalf("write artifact.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "index.html"), []byte("<h1>Pushed v1</h1>"), 0o644); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	mustRunGit(t, workDir, "add", ".")
	mustRunGit(t, workDir, "commit", "-m", "initial commit")
	v1SHA := mustRunGit(t, workDir, "rev-parse", "HEAD")

	// Anonymous push must be rejected
	if out, err := runGit(t, workDir, "push", art.GitURL, "main"); err == nil {
		t.Fatalf("expected anonymous git push to fail, output:\n%s", out)
	}

	// Non-owner push (even on a public Artifact) must be rejected
	bobPushURL := withBasicAuthURL(t, art.GitURL, "x-access-token", "bob-token")
	if out, err := runGit(t, workDir, "push", bobPushURL, "main"); err == nil {
		t.Fatalf("expected non-owner git push to fail, output:\n%s", out)
	}

	// Owner push succeeds and promotes Release v1 synchronously
	alicePushURL := withBasicAuthURL(t, art.GitURL, "x-access-token", "alice-token")
	mustRunGit(t, workDir, "push", alicePushURL, "main")

	page := h.doSubdomain(http.MethodGet, "git-pushed-app", "/", "", nil)
	body := readBody(t, page)
	if page.StatusCode != http.StatusOK || !strings.Contains(body, "Pushed v1") {
		t.Fatalf("expected subdomain to serve Pushed v1, got %d %q", page.StatusCode, body)
	}

	relsResp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/releases", "alice-token", nil)
	if relsResp.StatusCode != http.StatusOK {
		t.Fatalf("list releases: expected 200, got %d", relsResp.StatusCode)
	}
	rels := decodeJSON[contract.ListReleasesResponse](t, relsResp)
	if len(rels.Releases) != 1 {
		t.Fatalf("expected 1 release after push, got %d", len(rels.Releases))
	}
	if rels.Releases[0].CommitSHA != v1SHA || rels.Releases[0].Status != contract.ReleaseStatusLive {
		t.Fatalf("unexpected release v1: %+v (want commit %q live)", rels.Releases[0], v1SHA)
	}

	// Push v2 using token-as-username Basic Auth + slug URL
	if err := os.WriteFile(filepath.Join(workDir, "index.html"), []byte("<h1>Pushed v2</h1>"), 0o644); err != nil {
		t.Fatalf("write index.html v2: %v", err)
	}
	mustRunGit(t, workDir, "add", "index.html")
	mustRunGit(t, workDir, "commit", "-m", "update to v2")
	v2SHA := mustRunGit(t, workDir, "rev-parse", "HEAD")

	slugGitURL := h.srv.URL + "/git/" + art.Slug + ".git"
	aliceUserOnlyURL := withBasicAuthURL(t, slugGitURL, "alice-token", "")
	mustRunGit(t, workDir, "push", aliceUserOnlyURL, "main")

	page = h.doSubdomain(http.MethodGet, "git-pushed-app", "/", "", nil)
	body = readBody(t, page)
	if page.StatusCode != http.StatusOK || !strings.Contains(body, "Pushed v2") {
		t.Fatalf("expected subdomain to serve Pushed v2, got %d %q", page.StatusCode, body)
	}

	relsResp = h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/releases", "alice-token", nil)
	rels = decodeJSON[contract.ListReleasesResponse](t, relsResp)
	if len(rels.Releases) != 2 {
		t.Fatalf("expected 2 releases, got %d", len(rels.Releases))
	}
	if rels.Releases[0].CommitSHA != v2SHA || rels.Releases[0].Status != contract.ReleaseStatusLive {
		t.Fatalf("expected v2 live with commit %q, got %+v", v2SHA, rels.Releases[0])
	}
	if rels.Releases[1].CommitSHA != v1SHA || rels.Releases[1].Status != contract.ReleaseStatusSuperseded {
		t.Fatalf("expected v1 superseded with commit %q, got %+v", v1SHA, rels.Releases[1])
	}
}

func TestFailedReleaseLogsPreserveLiveRelease(t *testing.T) {
	driver := newFakeRuntimeDriver("")
	driver.startErr = fmt.Errorf("container build failed: missing dependency")
	h := newGitTestHarness(t, driver)

	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "logs-app",
		Title:      "Logs App",
		Visibility: contract.VisibilityPublic,
	})

	// No releases yet -> 404 on latest logs
	resp := h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/deployments/latest/logs", "alice-token", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 before any release, got %d", resp.StatusCode)
	}

	// Push valid static v1
	workDir := filepath.Join(t.TempDir(), "logs-repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	mustRunGit(t, workDir, "init", "-b", "main")
	_ = os.WriteFile(filepath.Join(workDir, "artifact.json"), []byte(`{"title":"Logs v1"}`), 0o644)
	_ = os.WriteFile(filepath.Join(workDir, "index.html"), []byte("<h1>Stable v1</h1>"), 0o644)
	mustRunGit(t, workDir, "add", ".")
	mustRunGit(t, workDir, "commit", "-m", "v1")
	v1SHA := mustRunGit(t, workDir, "rev-parse", "HEAD")

	alicePushURL := withBasicAuthURL(t, art.GitURL, "x-access-token", "alice-token")
	mustRunGit(t, workDir, "push", alicePushURL, "main")

	// Non-owner cannot view logs
	resp = h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/deployments/latest/logs", "bob-token", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner logs, got %d", resp.StatusCode)
	}

	// Owner sees v1 live logs
	resp = h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/deployments/latest/logs", "alice-token", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for v1 logs, got %d: %s", resp.StatusCode, readBody(t, resp))
	}
	v1Logs := decodeJSON[contract.ReleaseLogsResponse](t, resp)
	if v1Logs.Status != contract.ReleaseStatusLive || v1Logs.CommitSHA != v1SHA {
		t.Fatalf("unexpected v1 logs: %+v", v1Logs)
	}

	// Push invalid v2 (missing index.html and no start command)
	_ = os.Remove(filepath.Join(workDir, "index.html"))
	_ = os.WriteFile(filepath.Join(workDir, "README.md"), []byte("broken static app"), 0o644)
	mustRunGit(t, workDir, "add", "-A")
	mustRunGit(t, workDir, "commit", "-m", "break static manifest")
	v2SHA := mustRunGit(t, workDir, "rev-parse", "HEAD")
	v2PushOut := mustRunGit(t, workDir, "push", alicePushURL, "main")
	if !strings.Contains(v2PushOut, "index.html") || !strings.Contains(v2PushOut, "artifact-cli logs") {
		t.Fatalf("expected git push output to report actionable Release failure feedback, got:\n%s", v2PushOut)
	}

	// Previous live Release v1 must still be serving
	page := h.doSubdomain(http.MethodGet, "logs-app", "/", "", nil)
	body := readBody(t, page)
	if page.StatusCode != http.StatusOK || !strings.Contains(body, "Stable v1") {
		t.Fatalf("expected v1 to remain live after failed push, got %d %q", page.StatusCode, body)
	}

	// Latest logs must return v2's persisted validation failure
	resp = h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/deployments/latest/logs", "alice-token", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for latest failed logs, got %d: %s", resp.StatusCode, readBody(t, resp))
	}
	v2Logs := decodeJSON[contract.ReleaseLogsResponse](t, resp)
	if v2Logs.Status != contract.ReleaseStatusFailed || v2Logs.CommitSHA != v2SHA {
		t.Fatalf("expected failed v2 logs for commit %q, got %+v", v2SHA, v2Logs)
	}
	if !strings.Contains(v2Logs.BuildLog, "index.html") || !strings.Contains(v2Logs.ErrorMessage, "index.html") {
		t.Fatalf("expected actionable index.html failure in logs, got %+v", v2Logs)
	}

	// Push failing dynamic v3
	_ = os.WriteFile(filepath.Join(workDir, "artifact.json"), []byte(`{"title":"Dynamic v3","start":"node app.js"}`), 0o644)
	_ = os.WriteFile(filepath.Join(workDir, "app.js"), []byte("broken"), 0o644)
	mustRunGit(t, workDir, "add", "-A")
	mustRunGit(t, workDir, "commit", "-m", "failing dynamic build")
	v3PushOut := mustRunGit(t, workDir, "push", alicePushURL, "main")
	if !strings.Contains(v3PushOut, "missing dependency") || !strings.Contains(v3PushOut, "artifact-cli logs") {
		t.Fatalf("expected git push output to report dynamic Release failure feedback, got:\n%s", v3PushOut)
	}

	// Still serving v1
	page = h.doSubdomain(http.MethodGet, "logs-app", "/", "", nil)
	body = readBody(t, page)
	if page.StatusCode != http.StatusOK || !strings.Contains(body, "Stable v1") {
		t.Fatalf("expected v1 to remain live after failed dynamic push, got %d %q", page.StatusCode, body)
	}

	resp = h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/deployments/latest/logs", "alice-token", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for v3 failed logs, got %d: %s", resp.StatusCode, readBody(t, resp))
	}
	v3Logs := decodeJSON[contract.ReleaseLogsResponse](t, resp)
	if v3Logs.Status != contract.ReleaseStatusFailed || !strings.Contains(v3Logs.BuildLog, "missing dependency") {
		t.Fatalf("expected runtime failure log, got %+v", v3Logs)
	}

	// Per-release logs endpoint returns v1's healthy logs
	resp = h.doJSON(http.MethodGet, "/v1/apps/"+art.ID+"/releases/"+v1Logs.ReleaseID+"/logs", "alice-token", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for per-release logs, got %d", resp.StatusCode)
	}
	gotV1 := decodeJSON[contract.ReleaseLogsResponse](t, resp)
	if gotV1.ReleaseID != v1Logs.ReleaseID || gotV1.Status != contract.ReleaseStatusLive {
		t.Fatalf("unexpected per-release logs: %+v", gotV1)
	}

	// Failed deploy upload also records retrievable failure logs without polluting Git
	art2 := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "deploy-fail-logs",
		Title:      "Deploy Fail Logs",
		Visibility: contract.VisibilityPrivate,
	})
	okResp := h.deployRaw(art2.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
		"index.html": "<h1>Good Deploy v1</h1>",
	}))
	if okResp.StatusCode != http.StatusCreated {
		t.Fatalf("good deploy failed: %d", okResp.StatusCode)
	}
	goodDep := decodeJSON[contract.DeployResponse](t, okResp)

	badResp := h.deployRaw(art2.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Broken Upload"}`,
		"readme.txt":    "no index",
	}))
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on bad upload, got %d", badResp.StatusCode)
	}

	resp = h.doJSON(http.MethodGet, "/v1/apps/"+art2.ID+"/deployments/latest/logs", "alice-token", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on latest logs after bad upload, got %d", resp.StatusCode)
	}
	badLogs := decodeJSON[contract.ReleaseLogsResponse](t, resp)
	if badLogs.Status != contract.ReleaseStatusFailed || !strings.Contains(badLogs.BuildLog, "index.html") {
		t.Fatalf("expected failed upload logs, got %+v", badLogs)
	}

	// Cloning art2 must still reflect good v1 (not the rejected upload)
	cloneDir := filepath.Join(t.TempDir(), "art2-clone")
	mustRunGit(t, "", "clone", withBasicAuthURL(t, art2.GitURL, "x-access-token", "alice-token"), cloneDir)
	if head := mustRunGit(t, cloneDir, "rev-parse", "HEAD"); head != goodDep.Release.CommitSHA {
		t.Fatalf("expected clone HEAD %q to equal good v1 commit %q", head, goodDep.Release.CommitSHA)
	}
}

type perReleaseDynamicDriver struct {
	t         *testing.T
	endpoints map[string]string
	dataDirs  map[string]string
}

func newPerReleaseDynamicDriver(t *testing.T) *perReleaseDynamicDriver {
	return &perReleaseDynamicDriver{
		t:         t,
		endpoints: make(map[string]string),
		dataDirs:  make(map[string]string),
	}
}

func (d *perReleaseDynamicDriver) Start(_ context.Context, spec runtime.StartSpec) (runtime.Instance, error) {
	relID := spec.ReleaseID
	dataDir := spec.DataDir
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		state, _ := os.ReadFile(filepath.Join(dataDir, "state.txt"))
		_, _ = fmt.Fprintf(w, "release=%s;data=%s", relID, strings.TrimSpace(string(state)))
	}))
	d.t.Cleanup(srv.Close)
	d.endpoints[relID] = srv.URL
	d.dataDirs[relID] = dataDir
	return runtime.Instance{
		ReleaseID: relID,
		Endpoint:  srv.URL,
		BuildLog:  "started " + relID,
	}, nil
}

func (d *perReleaseDynamicDriver) Stop(_ context.Context, _, releaseID string) error {
	delete(d.endpoints, releaseID)
	return nil
}

func (d *perReleaseDynamicDriver) ResolveEndpoint(_ context.Context, _, releaseID string) (string, error) {
	ep, ok := d.endpoints[releaseID]
	if !ok {
		return "", fmt.Errorf("release %s stopped", releaseID)
	}
	return ep, nil
}

func TestRollbackSwitchesLiveReleaseAtomically(t *testing.T) {
	t.Run("static one-click and explicit release rollback", func(t *testing.T) {
		h := newGitTestHarness(t, nil)
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "rollback-static",
			Title:      "Rollback Static",
			Visibility: contract.VisibilityPublic,
		})

		// Deploy v1 and v2, then failed v3
		r1 := decodeJSON[contract.DeployResponse](t, h.deployRaw(art.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
			"index.html": "<h1>Static v1</h1>",
		})))
		r2 := decodeJSON[contract.DeployResponse](t, h.deployRaw(art.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
			"index.html": "<h1>Static v2</h1>",
		})))
		badResp := h.deployRaw(art.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"Broken v3"}`,
		}))
		badErr := decodeJSON[contract.ErrorResponse](t, badResp)

		// Non-owner cannot rollback
		resp := h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/rollback", "bob-token", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-owner rollback: expected 403, got %d", resp.StatusCode)
		}

		// Cannot rollback to a failed release
		resp = h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/rollback", "alice-token", contract.RollbackRequest{
			ReleaseID: badErr.ReleaseID,
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("rollback to failed release: expected 422, got %d", resp.StatusCode)
		}

		// Unknown release -> 404
		resp = h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/rollback", "alice-token", contract.RollbackRequest{
			ReleaseID: "rel_does_not_exist",
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("rollback to missing release: expected 404, got %d", resp.StatusCode)
		}

		// One-click rollback with empty body switches live traffic from v2 back to v1
		resp = h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/rollback", "alice-token", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("one-click rollback: expected 200, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		rb1 := decodeJSON[contract.RollbackResponse](t, resp)
		if rb1.Release.ID != r1.Release.ID || rb1.Artifact.LiveReleaseID != r1.Release.ID {
			t.Fatalf("expected rollback to v1 %q, got %+v", r1.Release.ID, rb1)
		}

		page := h.doSubdomain(http.MethodGet, "rollback-static", "/", "", nil)
		if body := readBody(t, page); page.StatusCode != http.StatusOK || !strings.Contains(body, "Static v1") {
			t.Fatalf("expected subdomain to serve Static v1 after rollback, got %d %q", page.StatusCode, body)
		}

		// Explicit rollback forward to v2
		resp = h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/rollback", "alice-token", contract.RollbackRequest{
			ReleaseID: r2.Release.ID,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("explicit rollback to v2: expected 200, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		rb2 := decodeJSON[contract.RollbackResponse](t, resp)
		if rb2.Release.ID != r2.Release.ID || rb2.Artifact.LiveReleaseID != r2.Release.ID {
			t.Fatalf("expected rollback to v2 %q, got %+v", r2.Release.ID, rb2)
		}

		page = h.doSubdomain(http.MethodGet, "rollback-static", "/", "", nil)
		if body := readBody(t, page); page.StatusCode != http.StatusOK || !strings.Contains(body, "Static v2") {
			t.Fatalf("expected subdomain to serve Static v2, got %d %q", page.StatusCode, body)
		}
	})

	t.Run("dynamic rollback restarts stopped Release and preserves persistent /data", func(t *testing.T) {
		driver := newPerReleaseDynamicDriver(t)
		h := newGitTestHarness(t, driver)

		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "rollback-dynamic",
			Title:      "Rollback Dynamic",
			Visibility: contract.VisibilityPublic,
		})

		dynV1 := decodeJSON[contract.DeployResponse](t, h.deployRaw(art.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"Dyn v1","start":"node server.js"}`,
			"server.js":     "v1",
		})))
		if err := os.WriteFile(filepath.Join(driver.dataDirs[dynV1.Release.ID], "state.txt"), []byte("user-business-data"), 0o644); err != nil {
			t.Fatalf("write persistent data: %v", err)
		}

		dynV2 := decodeJSON[contract.DeployResponse](t, h.deployRaw(art.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"Dyn v2","start":"node server.js"}`,
			"server.js":     "v2",
		})))
		_ = dynV2

		// Simulate v1 container having been stopped after superseding
		_ = driver.Stop(t.Context(), art.ID, dynV1.Release.ID)

		// Rollback to v1 must restart it and preserve /data
		resp := h.doJSON(http.MethodPost, "/v1/apps/"+art.ID+"/rollback", "alice-token", contract.RollbackRequest{
			ReleaseID: dynV1.Release.ID,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("dynamic rollback: expected 200, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()

		page := h.doSubdomain(http.MethodGet, "rollback-dynamic", "/", "", nil)
		body := readBody(t, page)
		want := fmt.Sprintf("release=%s;data=user-business-data", dynV1.Release.ID)
		if page.StatusCode != http.StatusOK || body != want {
			t.Fatalf("expected %q after dynamic rollback, got %d %q", want, page.StatusCode, body)
		}
	})
}

func TestForkPublicArtifactClonesRepoWithoutCopyingData(t *testing.T) {
	driver := newPerReleaseDynamicDriver(t)
	h := newGitTestHarness(t, driver)

	alicePriv := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-priv-fork",
		Title:      "Alice Private",
		Visibility: contract.VisibilityPrivate,
	})
	aliceFriends := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-friends-fork",
		Title:      "Alice Friends",
		Visibility: contract.VisibilityFriends,
	})
	alicePub := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:        "alice-pub-tool",
		Title:       "Alice Open Tool",
		Description: "Open-source community artifact",
		Visibility:  contract.VisibilityPublic,
	})

	// Deploy 2 static releases to alicePub so it has multi-commit history
	if resp := h.deployRaw(alicePub.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Alice Open Tool"}`,
		"index.html":    "<h1>Alice Tool v1</h1>",
	})); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy v1: %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := h.deployRaw(alicePub.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Alice Open Tool"}`,
		"index.html":    "<h1>Alice Tool v2</h1>",
	})); resp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy v2: %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	// Simulate private persistent /data for alicePub
	aliceDataDir := filepath.Join(h.dataDir, "volumes", alicePub.ID)
	if err := os.MkdirAll(aliceDataDir, 0o755); err != nil {
		t.Fatalf("mkdir aliceDataDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(aliceDataDir, "state.txt"), []byte("alice-top-secret"), 0o644); err != nil {
		t.Fatalf("write alice secret data: %v", err)
	}

	// Anonymous fork rejected with 401
	resp := h.doJSON(http.MethodPost, "/v1/apps/"+alicePub.ID+"/fork", "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous fork: expected 401, got %d", resp.StatusCode)
	}

	// Private and friends-only Artifacts cannot be forked
	for _, id := range []string{alicePriv.ID, aliceFriends.ID} {
		resp = h.doJSON(http.MethodPost, "/v1/apps/"+id+"/fork", "bob-token", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("fork non-public %s: expected 403, got %d", id, resp.StatusCode)
		}
	}

	// Bob forks alicePub with default options
	resp = h.doJSON(http.MethodPost, "/v1/apps/"+alicePub.ID+"/fork", "bob-token", nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("bob fork: expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
	}
	bobFork := decodeJSON[contract.Artifact](t, resp)
	if bobFork.OwnerID != "user-bob" {
		t.Fatalf("expected fork owner user-bob, got %q", bobFork.OwnerID)
	}
	if bobFork.ForkedFromID != alicePub.ID {
		t.Fatalf("expected forked_from_id %q, got %q", alicePub.ID, bobFork.ForkedFromID)
	}
	if bobFork.ID == alicePub.ID || bobFork.Slug == alicePub.Slug {
		t.Fatalf("expected distinct ID and slug on fork, got %+v", bobFork)
	}
	if bobFork.Visibility != contract.VisibilityPrivate {
		t.Fatalf("expected forked Artifact default visibility private, got %q", bobFork.Visibility)
	}
	if bobFork.GitURL == "" {
		t.Fatalf("expected non-empty git_url on fork")
	}

	// Alice's /data must NOT be copied to Bob's fork
	bobSecretPath := filepath.Join(h.dataDir, "volumes", bobFork.ID, "state.txt")
	if _, err := os.Stat(bobSecretPath); !os.IsNotExist(err) {
		t.Fatalf("private /data was unexpectedly copied to fork at %s", bobSecretPath)
	}

	// Bob's fork already serves Alice's code on Bob's subdomain
	page := h.doSubdomain(http.MethodGet, bobFork.Slug, "/", "bob-token", nil)
	if body := readBody(t, page); page.StatusCode != http.StatusOK || !strings.Contains(body, "Alice Tool v2") {
		t.Fatalf("expected Bob fork subdomain to serve Alice Tool v2, got %d %q", page.StatusCode, body)
	}

	// Bob clones his fork, verifies 2-commit history, and pushes a customization
	bobCloneDir := filepath.Join(t.TempDir(), "bob-fork-clone")
	bobGitURL := withBasicAuthURL(t, bobFork.GitURL, "x-access-token", "bob-token")
	mustRunGit(t, "", "clone", bobGitURL, bobCloneDir)

	if count := mustRunGit(t, bobCloneDir, "rev-list", "--count", "HEAD"); count != "2" {
		t.Fatalf("expected cloned fork to preserve 2 commits, got %s", count)
	}
	if err := os.WriteFile(filepath.Join(bobCloneDir, "index.html"), []byte("<h1>Bob Custom Fork</h1>"), 0o644); err != nil {
		t.Fatalf("write bob index.html: %v", err)
	}
	mustRunGit(t, bobCloneDir, "add", "index.html")
	mustRunGit(t, bobCloneDir, "commit", "-m", "bob customize")
	mustRunGit(t, bobCloneDir, "push", "origin", "main")

	// Bob's subdomain reflects his push; Alice's original Artifact is untouched
	page = h.doSubdomain(http.MethodGet, bobFork.Slug, "/", "bob-token", nil)
	if body := readBody(t, page); page.StatusCode != http.StatusOK || !strings.Contains(body, "Bob Custom Fork") {
		t.Fatalf("expected Bob fork subdomain to serve Bob Custom Fork, got %d %q", page.StatusCode, body)
	}
	page = h.doSubdomain(http.MethodGet, alicePub.Slug, "/", "", nil)
	if body := readBody(t, page); page.StatusCode != http.StatusOK || !strings.Contains(body, "Alice Tool v2") {
		t.Fatalf("expected Alice original Artifact untouched, got %d %q", page.StatusCode, body)
	}

	// Dynamic public Artifact fork starts with isolated empty /data (never copies Alice's /data)
	aliceDyn := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-dyn-pub",
		Title:      "Alice Dynamic Public",
		Visibility: contract.VisibilityPublic,
	})
	dynDep := decodeJSON[contract.DeployResponse](t, h.deployRaw(aliceDyn.ID, "alice-token", "application/gzip", makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Alice Dyn","start":"node server.js"}`,
		"server.js":     "console.log('dyn')",
	})))
	if err := os.WriteFile(filepath.Join(driver.dataDirs[dynDep.Release.ID], "state.txt"), []byte("alice-only-secret"), 0o644); err != nil {
		t.Fatalf("write alice dyn secret: %v", err)
	}

	resp = h.doJSON(http.MethodPost, "/v1/apps/"+aliceDyn.ID+"/fork", "carol-token", contract.ForkArtifactRequest{
		Slug:       "carol-dyn-fork",
		Visibility: contract.VisibilityPublic,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("carol dyn fork: expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
	}
	carolFork := decodeJSON[contract.Artifact](t, resp)

	// Carol's dynamic fork must see empty /data, while Alice's keeps hers
	carolPage := h.doSubdomain(http.MethodGet, carolFork.Slug, "/", "", nil)
	carolBody := readBody(t, carolPage)
	if carolPage.StatusCode != http.StatusOK || strings.Contains(carolBody, "alice-only-secret") {
		t.Fatalf("carol dynamic fork leaked Alice's /data or failed: %d %q", carolPage.StatusCode, carolBody)
	}
	alicePage := h.doSubdomain(http.MethodGet, aliceDyn.Slug, "/", "", nil)
	aliceBody := readBody(t, alicePage)
	if alicePage.StatusCode != http.StatusOK || !strings.Contains(aliceBody, "alice-only-secret") {
		t.Fatalf("alice dynamic app lost its /data: %d %q", alicePage.StatusCode, aliceBody)
	}

	// Duplicate slug on fork returns 409 Conflict
	resp = h.doJSON(http.MethodPost, "/v1/apps/"+aliceDyn.ID+"/fork", "carol-token", contract.ForkArtifactRequest{
		Slug: "carol-dyn-fork",
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate fork slug: expected 409, got %d", resp.StatusCode)
	}

	// Forking an empty public Artifact (no commits yet) succeeds cleanly
	emptyPub := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "alice-empty-pub",
		Title:      "Empty Public",
		Visibility: contract.VisibilityPublic,
	})
	resp = h.doJSON(http.MethodPost, "/v1/apps/"+emptyPub.ID+"/fork", "bob-token", nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("fork empty public artifact: expected 201, got %d: %s", resp.StatusCode, readBody(t, resp))
	}
	emptyFork := decodeJSON[contract.Artifact](t, resp)
	if emptyFork.ForkedFromID != emptyPub.ID || emptyFork.LiveReleaseID != "" {
		t.Fatalf("unexpected empty fork: %+v", emptyFork)
	}

	// Anonymous clone of public Artifact succeeds
	anonPubClone := filepath.Join(t.TempDir(), "anon-pub-clone")
	mustRunGit(t, "", "clone", alicePub.GitURL, anonPubClone)
	if html, err := os.ReadFile(filepath.Join(anonPubClone, "index.html")); err != nil || !strings.Contains(string(html), "Alice Tool v2") {
		t.Fatalf("expected anonymous clone of public Artifact to contain Alice Tool v2, got %q (err=%v)", string(html), err)
	}
}
