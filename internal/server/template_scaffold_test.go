package server_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func TestCreateArtifactWithStarterTemplate(t *testing.T) {
	t.Run("rejects invalid template name with 400", func(t *testing.T) {
		h := newGitTestHarness(t, nil)
		resp := h.doJSON(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
			Slug:     "bad-tpl-app",
			Title:    "Bad Template",
			Template: "ruby",
		})
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid template, got %d: %s", resp.StatusCode, readBody(t, resp))
		}
		errResp := decodeJSON[contract.ErrorResponse](t, resp)
		if errResp.Code != "invalid_template" {
			t.Fatalf("expected invalid_template code, got %+v", errResp)
		}
	})

	t.Run("static template scaffolds, commits to Git, and immediately serves live HTML", func(t *testing.T) {
		h := newGitTestHarness(t, nil)
		resp := h.doJSON(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
			Slug:       "scaffold-static",
			Title:      "Scaffold Static",
			Visibility: contract.VisibilityPublic,
			Template:   "static",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create static template: status %d: %s", resp.StatusCode, readBody(t, resp))
		}
		art := decodeJSON[contract.Artifact](t, resp)
		if art.Mode != contract.HostingModeStatic || art.LiveReleaseID == "" {
			t.Fatalf("expected live static Artifact immediately after template create, got %+v", art)
		}

		page := h.doSubdomain(http.MethodGet, art.Slug, "/", "", nil)
		body := readBody(t, page)
		if page.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(body), "<!doctype html>") {
			t.Fatalf("expected live HTML from static template, got %d %q", page.StatusCode, body)
		}

		// Bare Git repository should contain the scaffolded commit.
		cloneDir := filepath.Join(t.TempDir(), "static-clone")
		mustRunGit(t, "", "clone", withBasicAuthURL(t, art.GitURL, "x-access-token", "alice-token"), cloneDir)
		if _, err := os.Stat(filepath.Join(cloneDir, "index.html")); err != nil {
			t.Fatalf("expected index.html in scaffolded Git repo: %v", err)
		}
		if _, err := os.Stat(filepath.Join(cloneDir, "SKILL.md")); err != nil {
			t.Fatalf("expected SKILL.md in scaffolded Git repo: %v", err)
		}
	})

	t.Run("node template commits and deploys when RuntimeDriver is configured", func(t *testing.T) {
		driver := newPerReleaseDynamicDriver(t)
		h := newGitTestHarness(t, driver)
		resp := h.doJSON(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
			Slug:       "scaffold-node",
			Title:      "Scaffold Node",
			Visibility: contract.VisibilityPublic,
			Template:   "node",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create node template: status %d: %s", resp.StatusCode, readBody(t, resp))
		}
		art := decodeJSON[contract.Artifact](t, resp)
		if art.Mode != contract.HostingModeDynamic || art.LiveReleaseID == "" {
			t.Fatalf("expected live dynamic Artifact for node template, got %+v", art)
		}
		page := h.doSubdomain(http.MethodGet, art.Slug, "/", "", nil)
		body := readBody(t, page)
		if page.StatusCode != http.StatusOK || !strings.Contains(body, art.LiveReleaseID) {
			t.Fatalf("expected live response from scaffolded dynamic node Artifact, got %d %q", page.StatusCode, body)
		}
	})

	t.Run("python template gracefully commits scaffolded source to Git when RuntimeDriver is nil", func(t *testing.T) {
		h := newGitTestHarness(t, nil)
		resp := h.doJSON(http.MethodPost, "/v1/apps", "alice-token", contract.CreateArtifactRequest{
			Slug:       "scaffold-python-nogit-rt",
			Title:      "Scaffold Python",
			Visibility: contract.VisibilityPrivate,
			Template:   "python",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create python template without runtime: status %d: %s", resp.StatusCode, readBody(t, resp))
		}
		art := decodeJSON[contract.Artifact](t, resp)

		cloneDir := filepath.Join(t.TempDir(), "python-clone")
		mustRunGit(t, "", "clone", withBasicAuthURL(t, art.GitURL, "x-access-token", "alice-token"), cloneDir)
		for _, f := range []string{"artifact.json", "server.py", "SKILL.md"} {
			if _, err := os.Stat(filepath.Join(cloneDir, f)); err != nil {
				t.Fatalf("expected %s in scaffolded python Git repo: %v", f, err)
			}
		}
	})
}
