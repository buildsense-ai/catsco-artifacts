package server_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func TestCLIDownloadsUnconfiguredReturns404(t *testing.T) {
	h := newTestHarness(t, nil)

	resp, err := h.client.Get(h.srv.URL + "/dl/artifact-cli-linux-amd64")
	if err != nil {
		t.Fatalf("GET /dl/artifact-cli-linux-amd64: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unconfigured GET /dl/ status = %d, want 404", resp.StatusCode)
	}
}

func TestCLIDownloadsServingAndSecurity(t *testing.T) {
	baseDir := t.TempDir()
	downloadsDir := filepath.Join(baseDir, "downloads")
	if err := os.MkdirAll(filepath.Join(downloadsDir, "nested"), 0o755); err != nil {
		t.Fatalf("mkdir downloads: %v", err)
	}

	linuxBin := []byte("#!/bin/sh\necho linux-amd64-binary\n")
	winBin := []byte("MZ-windows-amd64-binary")
	secretOutside := []byte("top-secret-outside-downloads")

	if err := os.WriteFile(filepath.Join(downloadsDir, "artifact-cli-linux-amd64"), linuxBin, 0o755); err != nil {
		t.Fatalf("write linux bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(downloadsDir, "artifact-cli-windows-amd64.exe"), winBin, 0o644); err != nil {
		t.Fatalf("write win bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(downloadsDir, ".hidden"), []byte("hidden"), 0o644); err != nil {
		t.Fatalf("write hidden file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(downloadsDir, "nested", "inner.bin"), []byte("nested"), 0o644); err != nil {
		t.Fatalf("write nested file: %v", err)
	}
	secretPath := filepath.Join(baseDir, "secret.txt")
	if err := os.WriteFile(secretPath, secretOutside, 0o644); err != nil {
		t.Fatalf("write secret file: %v", err)
	}

	// Best-effort symlink escape fixture (skip if OS permissions prevent creating symlinks).
	escapeLink := filepath.Join(downloadsDir, "escape-link")
	hasSymlink := os.Symlink(secretPath, escapeLink) == nil

	dataDir := filepath.Join(baseDir, "data")
	st, err := store.OpenSQLite(filepath.Join(dataDir, "dl.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	devAuth := auth.NewDevVerifier()
	devAuth.AddUser("alice-token", "alice", "Alice")
	pipe := release.NewPipeline(release.Config{Store: st, DataDir: dataDir})
	srv := server.New(server.Config{
		Store:           st,
		Auth:            devAuth,
		Pipeline:        pipe,
		Domain:          "localhost",
		Scheme:          "http",
		CLIDownloadsDir: downloadsDir,
	})
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	t.Run("serves valid single-segment binary files", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			want []byte
		}{
			{"artifact-cli-linux-amd64", linuxBin},
			{"artifact-cli-windows-amd64.exe", winBin},
		} {
			resp, err := noRedirect.Get(ts.URL + "/dl/" + tc.name)
			if err != nil {
				t.Fatalf("GET /dl/%s: %v", tc.name, err)
			}
			got, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /dl/%s status = %d, want 200", tc.name, resp.StatusCode)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("GET /dl/%s body mismatch: got %q, want %q", tc.name, got, tc.want)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "application/octet-stream" {
				t.Fatalf("GET /dl/%s Content-Type = %q, want application/octet-stream", tc.name, ct)
			}
			if nosniff := resp.Header.Get("X-Content-Type-Options"); nosniff != "nosniff" {
				t.Fatalf("GET /dl/%s X-Content-Type-Options = %q, want nosniff", tc.name, nosniff)
			}
			if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, tc.name) {
				t.Fatalf("GET /dl/%s Content-Disposition = %q, want filename %q", tc.name, cd, tc.name)
			}
		}
	})

	t.Run("returns 404 for missing files and subdirectories", func(t *testing.T) {
		for _, path := range []string{
			"/dl/missing-binary",
			"/dl/nested",
			"/dl/",
		} {
			resp, err := noRedirect.Get(ts.URL + path)
			if err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("GET %s status = %d, want 404", path, resp.StatusCode)
			}
		}
	})

	t.Run("rejects path traversal, nested segments, hidden files, and unsafe characters", func(t *testing.T) {
		badPaths := []string{
			"/dl/../secret.txt",
			"/dl/..%2Fsecret.txt",
			"/dl/..%5Csecret.txt",
			"/dl/%2e%2e",
			"/dl/nested/inner.bin",
			"/dl/nested%2Finner.bin",
			"/dl/nested%5Cinner.bin",
			"/dl/.hidden",
			"/dl/foo..bar",
		}
		for _, path := range badPaths {
			resp, err := noRedirect.Get(ts.URL + path)
			if err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				t.Fatalf("GET %s unexpectedly returned 200 (body=%q)", path, string(body))
			}
			if bytes.Contains(body, secretOutside) {
				t.Fatalf("GET %s leaked outside secret content!", path)
			}
		}
	})

	t.Run("rejects symlink escaping downloads directory", func(t *testing.T) {
		if !hasSymlink {
			t.Skipf("symlink creation unavailable on %s", runtime.GOOS)
		}
		resp, err := noRedirect.Get(ts.URL + "/dl/escape-link")
		if err != nil {
			t.Fatalf("GET /dl/escape-link: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET /dl/escape-link status = %d, want 404", resp.StatusCode)
		}
		if bytes.Contains(body, secretOutside) {
			t.Fatalf("GET /dl/escape-link leaked outside secret content")
		}
	})

	t.Run("is strictly read-only", func(t *testing.T) {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			req, _ := http.NewRequest(method, ts.URL+"/dl/artifact-cli-linux-amd64", strings.NewReader("overwrite"))
			resp, err := noRedirect.Do(req)
			if err != nil {
				t.Fatalf("%s /dl/...: %v", method, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotFound {
				t.Fatalf("%s /dl/... status = %d, want 405 or 404", method, resp.StatusCode)
			}
		}
	})

	t.Run("subdomain traffic does not serve control-plane /dl/", func(t *testing.T) {
		art, err := st.CreateArtifact(t.Context(), contract.Artifact{
			ID:         "art_dl_iso",
			Slug:       "dl-iso",
			Title:      "DL Isolation",
			OwnerID:    "alice",
			Visibility: contract.VisibilityPublic,
		})
		if err != nil {
			t.Fatalf("CreateArtifact: %v", err)
		}
		archive := makeTarGz(t, map[string]string{"index.html": "<html>ok</html>"})
		if _, _, err := pipe.DeployArchive(t.Context(), art.ID, bytes.NewReader(archive)); err != nil {
			t.Fatalf("DeployArchive: %v", err)
		}
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/dl/artifact-cli-linux-amd64", nil)
		req.Host = "dl-iso.artifact.localhost"
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatalf("subdomain GET /dl/...: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("subdomain GET /dl/... status = %d, want 404 (body=%q)", resp.StatusCode, string(body))
		}
	})
}
