package archive

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	DefaultMaxFiles = 10000
	DefaultMaxBytes = int64(128 << 20) // 128 MiB uncompressed cap
)

// ExtractTarStream safely extracts regular files and directories from a tar
// stream into destDir, rejecting symlinks, hardlinks, path traversal, and
// archives exceeding maxFiles or maxBytes.
func ExtractTarStream(r io.Reader, destDir string, maxFiles int, maxBytes int64) error {
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("create release directory: %w", err)
	}

	tr := tar.NewReader(r)
	var fileCount int
	var totalBytes int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}

		cleanRel, skip, err := CleanRelPath(hdr.Name)
		if err != nil {
			return err
		}
		if skip {
			continue
		}

		targetPath, err := SafeJoinPath(destDir, cleanRel)
		if err != nil {
			return err
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return fmt.Errorf("create dir %q: %w", cleanRel, err)
			}
		case tar.TypeReg:
			fileCount++
			if fileCount > maxFiles {
				return fmt.Errorf("archive exceeds maximum file count (%d)", maxFiles)
			}
			n, err := WriteFileWithBudget(targetPath, tr, maxBytes-totalBytes, maxBytes)
			if err != nil {
				return fmt.Errorf("extract %q: %w", cleanRel, err)
			}
			totalBytes += n
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("symlinks and hardlinks are not allowed in Artifact releases (%q)", cleanRel)
		}
	}
	return nil
}

// CleanRelPath normalizes a tar/zip entry path and rejects absolute or escaping paths.
func CleanRelPath(raw string) (string, bool, error) {
	p := strings.ReplaceAll(raw, "\\", "/")
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	if p == "" || p == "." || p == "/" {
		return "", true, nil
	}
	if strings.HasPrefix(p, "/") {
		return "", false, fmt.Errorf("archive path %q must be relative", raw)
	}
	cleaned := path.Clean(p)
	if cleaned == "." {
		return "", true, nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false, fmt.Errorf("archive path %q escapes release root", raw)
	}
	return cleaned, false, nil
}

// SafeJoinPath joins relPath under destDir and verifies the result cannot escape destDir.
func SafeJoinPath(destDir, relPath string) (string, error) {
	base := filepath.Clean(destDir)
	full := filepath.Join(base, filepath.FromSlash(relPath))
	rel, err := filepath.Rel(base, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("archive path %q escapes release root", relPath)
	}
	return full, nil
}

// WriteFileWithBudget writes r into targetPath while enforcing remainingBudget bytes.
func WriteFileWithBudget(targetPath string, r io.Reader, remainingBudget, maxBytes int64) (int64, error) {
	if remainingBudget < 0 {
		return 0, fmt.Errorf("archive exceeds maximum uncompressed size (%d bytes)", maxBytes)
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	limited := io.LimitReader(r, remainingBudget+1)
	n, copyErr := io.Copy(f, limited)
	closeErr := f.Close()
	if copyErr != nil {
		return n, copyErr
	}
	if closeErr != nil {
		return n, closeErr
	}
	if n > remainingBudget {
		return n, fmt.Errorf("archive exceeds maximum uncompressed size (%d bytes)", maxBytes)
	}
	return n, nil
}
