package release

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"os"

	"github.com/buildsense-ai/catsco-artifacts/internal/archive"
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
	return archive.ExtractTarStream(gzr, destDir, archive.DefaultMaxFiles, archive.DefaultMaxBytes)
}

func extractZip(data []byte, destDir string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("invalid zip archive: %w", err)
	}

	var fileCount int
	var totalBytes int64

	for _, f := range zr.File {
		cleanRel, skip, err := archive.CleanRelPath(f.Name)
		if err != nil {
			return err
		}
		if skip {
			continue
		}

		targetPath, err := archive.SafeJoinPath(destDir, cleanRel)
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
		if fileCount > archive.DefaultMaxFiles {
			return fmt.Errorf("archive exceeds maximum file count (%d)", archive.DefaultMaxFiles)
		}

		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("open zip entry %q: %w", cleanRel, err)
		}
		n, writeErr := archive.WriteFileWithBudget(targetPath, rc, archive.DefaultMaxBytes-totalBytes, archive.DefaultMaxBytes)
		_ = rc.Close()
		if writeErr != nil {
			return fmt.Errorf("extract %q: %w", cleanRel, writeErr)
		}
		totalBytes += n
	}
	return nil
}
