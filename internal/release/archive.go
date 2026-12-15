package release

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	maxExtractedFiles = 10000
	maxExtractedBytes = 128 << 20 // 128 MiB uncompressed cap
)

// extractArchive auto-detects gzip+tar (.tar.gz/.tgz) or zip (.zip) from raw
// archive bytes and extracts regular files safely into destDir.
func extractArchive(archiveBytes []byte, destDir string) error {
	if len(archiveBytes) < 4 {
		return errors.New("archive is empty or truncated; upload a .tar.gz or .zip package")
	}

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("create release directory: %w", err)
	}

	switch {
	case archiveBytes[0] == 0x1f && archiveBytes[1] == 0x8b:
		return extractTarGz(archiveBytes, destDir)
	case archiveBytes[0] == 'P' && archiveBytes[1] == 'K' && (archiveBytes[2] == 0x03 || archiveBytes[2] == 0x05):
		return extractZip(archiveBytes, destDir)
	default:
		return errors.New("unsupported archive format: expected .tar.gz (gzip) or .zip archive")
	}
}

func extractTarGz(data []byte, destDir string) error {
	gzr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("invalid gzip stream: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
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

		cleanRel, skip, err := cleanArchivePath(hdr.Name)
		if err != nil {
			return err
		}
		if skip {
			continue
		}

		targetPath, err := safeJoin(destDir, cleanRel)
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
			if fileCount > maxExtractedFiles {
				return fmt.Errorf("archive exceeds maximum file count (%d)", maxExtractedFiles)
			}
			n, err := writeExtractedFile(targetPath, tr, maxExtractedBytes-totalBytes)
			if err != nil {
				return fmt.Errorf("extract %q: %w", cleanRel, err)
			}
			totalBytes += n
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("symlinks and hardlinks are not allowed in deploy archives (%q)", cleanRel)
		}
	}
	return nil
}

func extractZip(data []byte, destDir string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("invalid zip archive: %w", err)
	}

	var fileCount int
	var totalBytes int64

	for _, f := range zr.File {
		cleanRel, skip, err := cleanArchivePath(f.Name)
		if err != nil {
			return err
		}
		if skip {
			continue
		}

		targetPath, err := safeJoin(destDir, cleanRel)
		if err != nil {
			return err
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return fmt.Errorf("create dir %q: %w", cleanRel, err)
			}
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed in deploy archives (%q)", cleanRel)
		}

		fileCount++
		if fileCount > maxExtractedFiles {
			return fmt.Errorf("archive exceeds maximum file count (%d)", maxExtractedFiles)
		}

		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("open zip entry %q: %w", cleanRel, err)
		}
		n, writeErr := writeExtractedFile(targetPath, rc, maxExtractedBytes-totalBytes)
		_ = rc.Close()
		if writeErr != nil {
			return fmt.Errorf("extract %q: %w", cleanRel, writeErr)
		}
		totalBytes += n
	}
	return nil
}

func cleanArchivePath(raw string) (string, bool, error) {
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

func safeJoin(destDir, relPath string) (string, error) {
	base := filepath.Clean(destDir)
	full := filepath.Join(base, filepath.FromSlash(relPath))
	rel, err := filepath.Rel(base, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("archive path %q escapes release root", relPath)
	}
	return full, nil
}

func writeExtractedFile(targetPath string, r io.Reader, remainingBudget int64) (int64, error) {
	if remainingBudget < 0 {
		return 0, fmt.Errorf("archive exceeds maximum uncompressed size (%d bytes)", maxExtractedBytes)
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
		return n, fmt.Errorf("archive exceeds maximum uncompressed size (%d bytes)", maxExtractedBytes)
	}
	return n, nil
}
