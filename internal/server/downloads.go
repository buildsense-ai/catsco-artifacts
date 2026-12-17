package server

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var safeDownloadFilenameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func (s *Server) registerCLIDownloadRoutes() {
	s.api.HandleFunc("GET /dl/{filename}", s.handleCLIDownload)
}

func isSafeDownloadFilename(name string) bool {
	if name == "" || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return false
	}
	return safeDownloadFilenameRe.MatchString(name)
}

func (s *Server) handleCLIDownload(w http.ResponseWriter, r *http.Request) {
	if s.cfg.CLIDownloadsDir == "" {
		writeError(w, http.StatusNotFound, "not_found", "cli downloads are not configured")
		return
	}

	name := r.PathValue("filename")
	if !isSafeDownloadFilename(name) {
		writeError(w, http.StatusBadRequest, "invalid_filename", "invalid download filename")
		return
	}

	baseAbs, err := filepath.Abs(s.cfg.CLIDownloadsDir)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "download file not found")
		return
	}
	baseReal, err := filepath.EvalSymlinks(baseAbs)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "download file not found")
		return
	}

	target := filepath.Join(baseReal, name)
	if filepath.Dir(target) != baseReal {
		writeError(w, http.StatusBadRequest, "invalid_filename", "invalid download filename")
		return
	}

	targetReal, err := filepath.EvalSymlinks(target)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "download file not found")
		return
	}
	if filepath.Dir(targetReal) != baseReal {
		writeError(w, http.StatusNotFound, "not_found", "download file not found")
		return
	}

	f, err := os.Open(targetReal)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "download file not found")
		return
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "not_found", "download file not found")
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	http.ServeContent(w, r, name, info.ModTime(), f)
}
