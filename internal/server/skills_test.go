package server_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
)

func repoRootDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func TestDualSkillPackagesSelfContainedAndDocumented(t *testing.T) {
	root := repoRootDir(t)

	skills := []struct {
		name      string
		otherName string
		wantDocs  []string
	}{
		{
			name:      "artifact-builder",
			otherName: "artifact-operator",
			wantDocs: []string{
				"name: artifact-builder",
				"scripts/ensure-cli.mjs",
				"scripts/ensure-cli.sh",
				"--start",
				"--finish",
				"session_injection",
				"default_mode",
				"follow_active",
				"pinned_session",
				"reason",
				"deploy",
				"logs",
				"rollback",
			},
		},
		{
			name:      "artifact-operator",
			otherName: "artifact-builder",
			wantDocs: []string{
				"name: artifact-operator",
				"scripts/ensure-cli.mjs",
				"scripts/ensure-cli.sh",
				"metadata.artifact_sidebar",
				"art_",
				"app.catsco.fun",
				"--start",
				"--finish",
				"artifact-cli inspect",
				"artifact-cli call",
			},
		},
	}

	shBin, shErr := exec.LookPath("sh")

	for _, sk := range skills {
		t.Run(sk.name, func(t *testing.T) {
			skillDir := filepath.Join(root, "skills", sk.name)
			docPath := filepath.Join(skillDir, "SKILL.md")
			scriptPath := filepath.Join(skillDir, "scripts", "ensure-cli.sh")
			mjsPath := filepath.Join(skillDir, "scripts", "ensure-cli.mjs")

			docBytes, err := os.ReadFile(docPath)
			if err != nil {
				t.Fatalf("read %s: %v", docPath, err)
			}
			docText := string(docBytes)
			for _, want := range sk.wantDocs {
				if !strings.Contains(docText, want) {
					t.Fatalf("%s/SKILL.md missing required marker %q", sk.name, want)
				}
			}

			if sk.name == "artifact-operator" {
				lowerDoc := strings.ToLower(docText)
				if !strings.Contains(lowerDoc, "grep") || !strings.Contains(lowerDoc, "legacy") {
					t.Fatalf("artifact-operator/SKILL.md must explicitly forbid local workspace grepping and legacy publish skills")
				}
			}

			scriptBytes, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatalf("read %s: %v", scriptPath, err)
			}
			if bytes.Contains(scriptBytes, []byte("\r\n")) {
				t.Fatalf("%s/scripts/ensure-cli.sh must use LF line endings, found CRLF", sk.name)
			}

			scriptText := string(scriptBytes)
			for _, forbidden := range []string{
				"~/.local/bin",
				"$HOME/.local/bin",
				"${HOME}/.local/bin",
				"/usr/local/bin",
				sk.otherName,
			} {
				if strings.Contains(scriptText, forbidden) {
					t.Fatalf("%s/scripts/ensure-cli.sh must be strictly self-contained (found forbidden %q)", sk.name, forbidden)
				}
			}

			if !strings.Contains(scriptText, "/dl/") || !strings.Contains(scriptText, "/bin") {
				t.Fatalf("%s/scripts/ensure-cli.sh must download from /dl/ into its own local bin/ directory", sk.name)
			}

			if shErr == nil {
				cmd := exec.Command(shBin, "-n", scriptPath)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("sh -n %s failed: %v\n%s", scriptPath, err, string(out))
				}
			}

			mjsBytes, err := os.ReadFile(mjsPath)
			if err != nil {
				t.Fatalf("read %s: %v", mjsPath, err)
			}
			if bytes.Contains(mjsBytes, []byte("\r\n")) {
				t.Fatalf("%s/scripts/ensure-cli.mjs must use LF line endings, found CRLF", sk.name)
			}
			mjsText := string(mjsBytes)
			for _, forbidden := range []string{
				"~/.local/bin",
				"$HOME/.local/bin",
				"${HOME}/.local/bin",
				"/usr/local/bin",
				sk.otherName,
			} {
				if strings.Contains(mjsText, forbidden) {
					t.Fatalf("%s/scripts/ensure-cli.mjs must be strictly self-contained (found forbidden %q)", sk.name, forbidden)
				}
			}
			if !strings.Contains(mjsText, "/dl/") || !strings.Contains(mjsText, `"bin"`) {
				t.Fatalf("%s/scripts/ensure-cli.mjs must download from /dl/ into its own local bin/ directory", sk.name)
			}
			if nodeBin, nodeErr := exec.LookPath("node"); nodeErr == nil {
				cmd := exec.Command(nodeBin, "--check", mjsPath)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("node --check %s failed: %v\n%s", mjsPath, err, string(out))
				}
			}
		})
	}
}

func TestEnsureCLIScriptsDownloadIntoOwnSkillBinOnly(t *testing.T) {
	shBin, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not installed; skipping ensure-cli.sh runtime test")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		if _, wErr := exec.LookPath("wget"); wErr != nil {
			t.Skip("neither curl nor wget installed; skipping ensure-cli.sh runtime test")
		}
	}

	root := repoRootDir(t)
	baseDir := t.TempDir()
	downloadsDir := filepath.Join(baseDir, "downloads")
	if err := os.MkdirAll(downloadsDir, 0o755); err != nil {
		t.Fatalf("mkdir downloads: %v", err)
	}

	payload := []byte("#!/bin/sh\necho fake-artifact-cli-v1.2\n")
	for _, asset := range []string{
		"artifact-cli-linux-amd64",
		"artifact-cli-linux-arm64",
		"artifact-cli-darwin-amd64",
		"artifact-cli-darwin-arm64",
		"artifact-cli-windows-amd64.exe",
		"artifact-cli-windows-arm64.exe",
	} {
		if err := os.WriteFile(filepath.Join(downloadsDir, asset), payload, 0o755); err != nil {
			t.Fatalf("write %s: %v", asset, err)
		}
	}

	dataDir := filepath.Join(baseDir, "data")
	st, err := store.OpenSQLite(filepath.Join(dataDir, "skills.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	srv := server.New(server.Config{
		Store:           st,
		Auth:            auth.NewDevVerifier(),
		Pipeline:        release.NewPipeline(release.Config{Store: st, DataDir: dataDir}),
		Domain:          "localhost",
		Scheme:          "http",
		CLIDownloadsDir: downloadsDir,
	})

	var dlHits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/") {
			dlHits.Add(1)
		}
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	expectedBinName := "artifact-cli"
	if runtime.GOOS == "windows" {
		expectedBinName = "artifact-cli.exe"
	}

	for _, skillName := range []string{"artifact-builder", "artifact-operator"} {
		t.Run(skillName, func(t *testing.T) {
			dlHits.Store(0)

			// Copy ONLY this skill's ensure-cli.sh into an isolated temp skill directory.
			isolatedSkillDir := filepath.Join(t.TempDir(), skillName)
			isolatedScriptDir := filepath.Join(isolatedSkillDir, "scripts")
			if err := os.MkdirAll(isolatedScriptDir, 0o755); err != nil {
				t.Fatalf("mkdir isolated script dir: %v", err)
			}
			srcScript := filepath.Join(root, "skills", skillName, "scripts", "ensure-cli.sh")
			rawScript, err := os.ReadFile(srcScript)
			if err != nil {
				t.Fatalf("read %s: %v", srcScript, err)
			}
			dstScript := filepath.Join(isolatedScriptDir, "ensure-cli.sh")
			if err := os.WriteFile(dstScript, rawScript, 0o755); err != nil {
				t.Fatalf("write isolated script: %v", err)
			}

			runEnsure := func() string {
				t.Helper()
				cmd := exec.Command(shBin, dstScript)
				cmd.Env = append(os.Environ(), "ARTIFACT_SERVER_URL="+ts.URL)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("ensure-cli.sh failed: %v\noutput: %s", err, string(out))
				}
				return strings.TrimSpace(string(out))
			}

			firstOut := runEnsure()
			if !strings.HasSuffix(firstOut, "/bin/"+expectedBinName) && !strings.HasSuffix(firstOut, `\bin\`+expectedBinName) {
				t.Fatalf("stdout = %q, want path ending with /bin/%s", firstOut, expectedBinName)
			}
			if dlHits.Load() != 1 {
				t.Fatalf("expected exactly 1 /dl/ request on initial bootstrap, got %d", dlHits.Load())
			}

			expectedLocalBin := filepath.Join(isolatedSkillDir, ".cache", "bin", expectedBinName)
			gotBytes, err := os.ReadFile(expectedLocalBin)
			if err != nil {
				t.Fatalf("expected downloaded binary at %s: %v", expectedLocalBin, err)
			}
			if !bytes.Equal(gotBytes, payload) {
				t.Fatalf("downloaded binary content mismatch: got %q, want %q", gotBytes, payload)
			}

			// Second invocation must reuse the skill-local binary without downloading again.
			secondOut := runEnsure()
			if secondOut != firstOut {
				t.Fatalf("second run stdout = %q, want %q", secondOut, firstOut)
			}
			if dlHits.Load() != 1 {
				t.Fatalf("expected cached local binary to avoid re-downloading, got %d /dl/ hits", dlHits.Load())
			}
		})
	}
}

func TestEnsureCLIMjsDownloadsIntoOwnSkillBinOnly(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipping ensure-cli.mjs runtime test")
	}

	root := repoRootDir(t)
	baseDir := t.TempDir()
	downloadsDir := filepath.Join(baseDir, "downloads")
	if err := os.MkdirAll(downloadsDir, 0o755); err != nil {
		t.Fatalf("mkdir downloads: %v", err)
	}

	payload := []byte("fake-artifact-cli-mjs-v1.2\n")
	for _, asset := range []string{
		"artifact-cli-linux-amd64",
		"artifact-cli-linux-arm64",
		"artifact-cli-darwin-amd64",
		"artifact-cli-darwin-arm64",
		"artifact-cli-windows-amd64.exe",
		"artifact-cli-windows-arm64.exe",
	} {
		if err := os.WriteFile(filepath.Join(downloadsDir, asset), payload, 0o755); err != nil {
			t.Fatalf("write %s: %v", asset, err)
		}
	}

	dataDir := filepath.Join(baseDir, "data")
	st, err := store.OpenSQLite(filepath.Join(dataDir, "skills-mjs.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	srv := server.New(server.Config{
		Store:           st,
		Auth:            auth.NewDevVerifier(),
		Pipeline:        release.NewPipeline(release.Config{Store: st, DataDir: dataDir}),
		Domain:          "localhost",
		Scheme:          "http",
		CLIDownloadsDir: downloadsDir,
	})

	var dlHits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/") {
			dlHits.Add(1)
		}
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	expectedBinName := "artifact-cli"
	if runtime.GOOS == "windows" {
		expectedBinName = "artifact-cli.exe"
	}

	for _, skillName := range []string{"artifact-builder", "artifact-operator"} {
		t.Run(skillName, func(t *testing.T) {
			dlHits.Store(0)

			isolatedSkillDir := filepath.Join(t.TempDir(), skillName)
			isolatedScriptDir := filepath.Join(isolatedSkillDir, "scripts")
			if err := os.MkdirAll(isolatedScriptDir, 0o755); err != nil {
				t.Fatalf("mkdir isolated script dir: %v", err)
			}
			srcScript := filepath.Join(root, "skills", skillName, "scripts", "ensure-cli.mjs")
			rawScript, err := os.ReadFile(srcScript)
			if err != nil {
				t.Fatalf("read %s: %v", srcScript, err)
			}
			dstScript := filepath.Join(isolatedScriptDir, "ensure-cli.mjs")
			if err := os.WriteFile(dstScript, rawScript, 0o755); err != nil {
				t.Fatalf("write isolated script: %v", err)
			}

			runEnsure := func() string {
				t.Helper()
				cmd := exec.Command(nodeBin, dstScript)
				cmd.Env = append(os.Environ(), "ARTIFACT_SERVER_URL="+ts.URL)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("ensure-cli.mjs failed: %v\noutput: %s", err, string(out))
				}
				return strings.TrimSpace(string(out))
			}

			firstOut := runEnsure()
			if !strings.HasSuffix(firstOut, "/bin/"+expectedBinName) && !strings.HasSuffix(firstOut, `\bin\`+expectedBinName) {
				t.Fatalf("stdout = %q, want path ending with /bin/%s", firstOut, expectedBinName)
			}
			if dlHits.Load() != 1 {
				t.Fatalf("expected exactly 1 /dl/ request on initial bootstrap, got %d", dlHits.Load())
			}

			expectedLocalBin := filepath.Join(isolatedSkillDir, ".cache", "bin", expectedBinName)
			gotBytes, err := os.ReadFile(expectedLocalBin)
			if err != nil {
				t.Fatalf("expected downloaded binary at %s: %v", expectedLocalBin, err)
			}
			if !bytes.Equal(gotBytes, payload) {
				t.Fatalf("downloaded binary content mismatch: got %q, want %q", gotBytes, payload)
			}

			secondOut := runEnsure()
			if secondOut != firstOut {
				t.Fatalf("second run stdout = %q, want %q", secondOut, firstOut)
			}
			if dlHits.Load() != 1 {
				t.Fatalf("expected cached local binary to avoid re-downloading, got %d /dl/ hits", dlHits.Load())
			}
		})
	}
}
