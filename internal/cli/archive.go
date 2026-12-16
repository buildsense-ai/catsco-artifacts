package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// packDeploySource prepares a deploy payload from a local directory (packed as
// .tar.gz while skipping .git) or an existing .tar.gz/.zip archive file.
func packDeploySource(sourcePath string) ([]byte, string, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return nil, "", fmt.Errorf("stat deploy path %q: %w", sourcePath, err)
	}
	if !info.IsDir() {
		raw, err := os.ReadFile(sourcePath)
		if err != nil {
			return nil, "", fmt.Errorf("read archive %q: %w", sourcePath, err)
		}
		ct := "application/gzip"
		if strings.HasSuffix(strings.ToLower(sourcePath), ".zip") {
			ct = "application/zip"
		}
		return raw, ct, nil
	}

	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)

	err = filepath.WalkDir(sourcePath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == sourcePath {
			return nil
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		rel, err := filepath.Rel(sourcePath, p)
		if err != nil {
			return err
		}
		tarPath := filepath.ToSlash(rel)

		entryInfo, err := d.Info()
		if err != nil {
			return err
		}

		if d.IsDir() {
			hdr := &tar.Header{
				Name:     tarPath + "/",
				Mode:     0o755,
				Typeflag: tar.TypeDir,
				ModTime:  entryInfo.ModTime(),
			}
			return tw.WriteHeader(hdr)
		}

		if entryInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed in deploy archives (%s)", tarPath)
		}
		if !entryInfo.Mode().IsRegular() {
			return nil
		}

		mode := int64(0o644)
		if entryInfo.Mode()&0o111 != 0 {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name:     tarPath,
			Size:     entryInfo.Size(),
			Mode:     mode,
			Typeflag: tar.TypeReg,
			ModTime:  entryInfo.ModTime(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tw, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		_ = tw.Close()
		_ = gzw.Close()
		return nil, "", fmt.Errorf("package deploy directory %q: %w", sourcePath, err)
	}
	if err := tw.Close(); err != nil {
		_ = gzw.Close()
		return nil, "", fmt.Errorf("finalize tar archive: %w", err)
	}
	if err := gzw.Close(); err != nil {
		return nil, "", fmt.Errorf("finalize gzip archive: %w", err)
	}
	return buf.Bytes(), "application/gzip", nil
}
