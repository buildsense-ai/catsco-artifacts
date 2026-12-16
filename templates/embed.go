package templates

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

//go:embed static node python
var FS embed.FS

var canonicalNames = []string{"static", "node", "python"}

// Names returns the list of supported starter template names.
func Names() []string {
	out := make([]string, len(canonicalNames))
	copy(out, canonicalNames)
	return out
}

// Normalize trims and lowercases a template name.
func Normalize(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// IsValid reports whether name is one of the embedded starter templates.
func IsValid(name string) bool {
	switch Normalize(name) {
	case "static", "node", "python":
		return true
	default:
		return false
	}
}

// IsDynamic reports whether the named starter template runs inside a container.
func IsDynamic(name string) bool {
	switch Normalize(name) {
	case "node", "python":
		return true
	default:
		return false
	}
}

// Materialize copies all files of the named embedded starter template into dstDir.
func Materialize(name, dstDir string) error {
	tpl := Normalize(name)
	if !IsValid(tpl) {
		return fmt.Errorf("invalid template %q: must be one of %s", name, strings.Join(canonicalNames, ", "))
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("create template destination %s: %w", dstDir, err)
	}

	return fs.WalkDir(FS, tpl, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == tpl {
			return nil
		}
		if d.IsDir() && d.Name() == "__pycache__" {
			return fs.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".pyc") {
			return nil
		}
		rel := strings.TrimPrefix(p, tpl+"/")
		if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") {
			return fmt.Errorf("invalid embedded template path %q", p)
		}
		target := filepath.Join(dstDir, filepath.FromSlash(path.Clean(rel)))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := FS.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read embedded template file %s: %w", p, err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}
