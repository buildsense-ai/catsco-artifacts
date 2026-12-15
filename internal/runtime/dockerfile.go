package runtime

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

const (
	defaultContainerPort = 8080
	defaultNodeImage     = "node:22-alpine"
	defaultPythonImage   = "python:3.12-alpine"
)

// ResolveDockerfile returns the path to a user-provided Dockerfile in sourceDir
// when present, or writes an auto-generated Dockerfile to a temporary file
// (keeping sourceDir immutable) and returns a cleanup callback.
func ResolveDockerfile(sourceDir string, manifest contract.Manifest) (string, func(), error) {
	userDockerfile := filepath.Join(sourceDir, "Dockerfile")
	if info, err := os.Stat(userDockerfile); err == nil && !info.IsDir() {
		return userDockerfile, func() {}, nil
	}

	content, err := GenerateDockerfile(sourceDir, manifest)
	if err != nil {
		return "", func() {}, err
	}

	tmp, err := os.CreateTemp("", "catsco-dockerfile-*")
	if err != nil {
		return "", func() {}, fmt.Errorf("create temp Dockerfile: %w", err)
	}
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return "", func() {}, fmt.Errorf("write temp Dockerfile: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return "", func() {}, fmt.Errorf("close temp Dockerfile: %w", err)
	}
	path := tmp.Name()
	return path, func() { _ = os.Remove(path) }, nil
}

// GenerateDockerfile synthesizes a minimal Node or Python Dockerfile from
// artifact.json and sourceDir files when the Artifact does not supply its own
// Dockerfile.
func GenerateDockerfile(sourceDir string, manifest contract.Manifest) (string, error) {
	startCmd := strings.TrimSpace(manifest.Start)
	if startCmd == "" {
		return "", errors.New("dynamic Artifact requires a non-empty \"start\" command in artifact.json")
	}

	kind, err := detectRuntimeKind(sourceDir, manifest)
	if err != nil {
		return "", err
	}

	port := manifest.Port
	if port <= 0 {
		port = defaultContainerPort
	}

	cmdJSON, err := json.Marshal([]string{"sh", "-c", startCmd})
	if err != nil {
		return "", fmt.Errorf("marshal CMD: %w", err)
	}

	var b strings.Builder
	switch kind {
	case "node":
		fmt.Fprintf(&b, "FROM %s\n", defaultNodeImage)
		b.WriteString("WORKDIR /app\n")
		b.WriteString("COPY . .\n")
		if buildCmd := strings.TrimSpace(manifest.Build); buildCmd != "" {
			fmt.Fprintf(&b, "RUN %s\n", buildCmd)
		} else if hasNodeDependencies(sourceDir) {
			if fileExists(filepath.Join(sourceDir, "package-lock.json")) {
				b.WriteString("RUN npm ci --omit=dev\n")
			} else {
				b.WriteString("RUN npm install --omit=dev\n")
			}
		}

	case "python":
		fmt.Fprintf(&b, "FROM %s\n", defaultPythonImage)
		b.WriteString("WORKDIR /app\n")
		b.WriteString("COPY . .\n")
		if hasPythonRequirements(sourceDir) {
			b.WriteString("RUN pip install --no-cache-dir -r requirements.txt\n")
		}
		if buildCmd := strings.TrimSpace(manifest.Build); buildCmd != "" {
			fmt.Fprintf(&b, "RUN %s\n", buildCmd)
		}

	default:
		return "", fmt.Errorf("unsupported runtime kind %q", kind)
	}

	fmt.Fprintf(&b, "ENV PORT=%d\n", port)
	b.WriteString("ENV DATA_DIR=/data\n")
	fmt.Fprintf(&b, "EXPOSE %d\n", port)
	fmt.Fprintf(&b, "CMD %s\n", string(cmdJSON))
	return b.String(), nil
}

func detectRuntimeKind(sourceDir string, manifest contract.Manifest) (string, error) {
	rt := strings.ToLower(strings.TrimSpace(manifest.Runtime))
	switch rt {
	case "node", "nodejs", "node20", "node22", "javascript", "js", "typescript", "ts":
		return "node", nil
	case "python", "python3", "py":
		return "python", nil
	case "":
		// Infer below.
	default:
		return "", fmt.Errorf("unsupported runtime %q: supported runtimes are \"node\" and \"python\" (or provide a custom Dockerfile)", manifest.Runtime)
	}

	fields := strings.Fields(strings.TrimSpace(manifest.Start))
	if len(fields) > 0 {
		bin := strings.ToLower(filepath.Base(fields[0]))
		switch bin {
		case "node", "npm", "npx", "yarn", "pnpm", "tsx":
			return "node", nil
		case "python", "python3", "uvicorn", "gunicorn", "flask", "fastapi":
			return "python", nil
		}
	}

	if fileExists(filepath.Join(sourceDir, "package.json")) {
		return "node", nil
	}
	if fileExists(filepath.Join(sourceDir, "requirements.txt")) || fileExists(filepath.Join(sourceDir, "pyproject.toml")) {
		return "python", nil
	}
	return "", errors.New("unable to detect dynamic runtime: add a Dockerfile or set \"runtime\" to \"node\" or \"python\" in artifact.json")
}

func hasNodeDependencies(sourceDir string) bool {
	raw, err := os.ReadFile(filepath.Join(sourceDir, "package.json"))
	if err != nil {
		return false
	}
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return false
	}
	return len(pkg.Dependencies) > 0
}

func hasPythonRequirements(sourceDir string) bool {
	f, err := os.Open(filepath.Join(sourceDir, "requirements.txt"))
	if err != nil {
		return false
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			return true
		}
	}
	return false
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
