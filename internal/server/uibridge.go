package server

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

const (
	uiBridgeScriptPath   = "/__artifact/ui-bridge.js"
	uiBridgeScriptTag    = `<script src="/__artifact/ui-bridge.js" defer></script>`
	uiBridgeMaxHTMLBytes = 4 * 1024 * 1024
)

//go:embed assets/ui-bridge.js
var embeddedUIBridgeJS []byte

type uiBridgeClientConfig struct {
	AllowedOrigins []string `json:"allowedOrigins"`
}

// ParseUIBridgeAllowedOrigins parses a comma-separated list of exact
// http(s)://host[:port] origins, normalizing scheme/host case, stripping default
// ports, deduplicating entries, and rejecting wildcards or invalid origins.
func ParseUIBridgeAllowedOrigins(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		origin, err := normalizeUIBridgeOrigin(trimmed)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[origin]; dup {
			continue
		}
		seen[origin] = struct{}{}
		out = append(out, origin)
	}
	return out, nil
}

func normalizeUIBridgeOrigin(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "*" || strings.ContainsAny(trimmed, " \t\r\n") {
		return "", fmt.Errorf("invalid UI Bridge allowed origin %q: must be an exact http(s)://host[:port] origin", raw)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid UI Bridge allowed origin %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("invalid UI Bridge allowed origin %q: scheme must be http or https", raw)
	}
	if u.User != nil || u.Opaque != "" || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("invalid UI Bridge allowed origin %q: must not include userinfo, path, query, or fragment", raw)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.Contains(host, "*") {
		return "", fmt.Errorf("invalid UI Bridge allowed origin %q: invalid host", raw)
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("invalid UI Bridge allowed origin %q: invalid port", raw)
		}
		if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
			port = ""
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return "", fmt.Errorf("invalid UI Bridge allowed origin %q: empty port", raw)
	}

	if port != "" {
		return scheme + "://" + net.JoinHostPort(host, port), nil
	}
	if strings.Contains(host, ":") {
		return scheme + "://[" + host + "]", nil
	}
	return scheme + "://" + host, nil
}

func sanitizeUIBridgeAllowedOrigins(origins []string) []string {
	if len(origins) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(origins))
	out := make([]string, 0, len(origins))
	for _, raw := range origins {
		origin, err := normalizeUIBridgeOrigin(raw)
		if err != nil {
			continue
		}
		if _, dup := seen[origin]; dup {
			continue
		}
		seen[origin] = struct{}{}
		out = append(out, origin)
	}
	return out
}

func buildUIBridgeScript(allowedOrigins []string) []byte {
	cfgJSON, err := json.Marshal(uiBridgeClientConfig{
		AllowedOrigins: allowedOrigins,
	})
	if err != nil {
		return nil
	}
	var buf bytes.Buffer
	buf.Grow(len(cfgJSON) + len(embeddedUIBridgeJS) + 64)
	buf.WriteString("window.__ARTIFACT_UI_BRIDGE_CONFIG__ = ")
	buf.Write(cfgJSON)
	buf.WriteString(";\n")
	buf.Write(embeddedUIBridgeJS)
	return buf.Bytes()
}

func (s *Server) uiBridgeActive() bool {
	return len(s.uiBridgeScript) > 0
}

func (s *Server) handleSubdomainUIBridgeScript(w http.ResponseWriter, r *http.Request) {
	if !s.uiBridgeActive() {
		writeError(w, http.StatusNotFound, "not_found", "ui bridge is disabled")
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(s.uiBridgeScript)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(s.uiBridgeScript)
}

func (s *Server) shouldInjectUIBridgeForRelease(rel contract.Release) bool {
	if !s.uiBridgeActive() {
		return false
	}
	manifest, err := contract.ParseManifest([]byte(rel.ManifestJSON))
	if err != nil {
		return true
	}
	return manifest.UIBridge.IsEnabled()
}

func isHTMLContentType(ct string) bool {
	ct = strings.TrimSpace(ct)
	if ct == "" {
		return false
	}
	if semi := strings.IndexByte(ct, ';'); semi >= 0 {
		ct = strings.TrimSpace(ct[:semi])
	}
	return strings.EqualFold(ct, "text/html")
}

func isAttachmentDisposition(cd string) bool {
	cd = strings.TrimSpace(cd)
	if cd == "" {
		return false
	}
	if semi := strings.IndexByte(cd, ';'); semi >= 0 {
		cd = strings.TrimSpace(cd[:semi])
	}
	return strings.EqualFold(cd, "attachment")
}

func lastIndexFoldASCII(haystack, needle []byte) int {
	n := len(needle)
	if n == 0 || len(haystack) < n {
		return -1
	}
	for i := len(haystack) - n; i >= 0; i-- {
		matched := true
		for j := 0; j < n; j++ {
			a := haystack[i+j]
			b := needle[j]
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func injectUIBridgeHTML(body []byte) ([]byte, bool) {
	if bytes.Contains(body, []byte(uiBridgeScriptPath)) {
		return body, false
	}
	tag := []byte(uiBridgeScriptTag)
	idx := lastIndexFoldASCII(body, []byte("</body>"))
	out := make([]byte, 0, len(body)+len(tag))
	if idx >= 0 {
		out = append(out, body[:idx]...)
		out = append(out, tag...)
		out = append(out, body[idx:]...)
	} else {
		out = append(out, body...)
		out = append(out, tag...)
	}
	return out, true
}

func serveStaticWithUIBridge(w http.ResponseWriter, r *http.Request, storagePath string, inject bool) {
	fileHandler := http.FileServer(http.Dir(storagePath))
	if !inject || r.Method == http.MethodHead {
		fileHandler.ServeHTTP(w, r)
		return
	}
	rw := &uiBridgeHTMLResponseWriter{
		ResponseWriter: w,
		maxBytes:       uiBridgeMaxHTMLBytes,
	}
	fileHandler.ServeHTTP(rw, r)
	rw.finish()
}

type uiBridgeHTMLResponseWriter struct {
	http.ResponseWriter
	maxBytes    int
	statusCode  int
	wroteHeader bool
	buffering   bool
	passthrough bool
	buf         bytes.Buffer
}

func (rw *uiBridgeHTMLResponseWriter) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

func (rw *uiBridgeHTMLResponseWriter) WriteHeader(code int) {
	if rw.wroteHeader {
		return
	}
	rw.wroteHeader = true
	rw.statusCode = code

	if rw.shouldBuffer(code) {
		rw.buffering = true
		return
	}
	rw.passthrough = true
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *uiBridgeHTMLResponseWriter) shouldBuffer(code int) bool {
	if code != http.StatusOK {
		return false
	}
	hdr := rw.Header()
	if !isHTMLContentType(hdr.Get("Content-Type")) {
		return false
	}
	if isAttachmentDisposition(hdr.Get("Content-Disposition")) {
		return false
	}
	if ce := strings.ToLower(strings.TrimSpace(hdr.Get("Content-Encoding"))); ce != "" && ce != "identity" {
		return false
	}
	if clStr := strings.TrimSpace(hdr.Get("Content-Length")); clStr != "" {
		if cl, err := strconv.ParseInt(clStr, 10, 64); err == nil && cl > int64(rw.maxBytes) {
			return false
		}
	}
	return true
}

func (rw *uiBridgeHTMLResponseWriter) Write(p []byte) (int, error) {
	if !rw.wroteHeader {
		if rw.Header().Get("Content-Type") == "" {
			rw.Header().Set("Content-Type", http.DetectContentType(p))
		}
		rw.WriteHeader(http.StatusOK)
	}
	if rw.passthrough {
		return rw.ResponseWriter.Write(p)
	}
	if rw.buf.Len()+len(p) > rw.maxBytes {
		rw.buffering = false
		rw.passthrough = true
		rw.ResponseWriter.WriteHeader(rw.statusCode)
		if rw.buf.Len() > 0 {
			if _, err := rw.ResponseWriter.Write(rw.buf.Bytes()); err != nil {
				rw.buf.Reset()
				return 0, err
			}
			rw.buf.Reset()
		}
		return rw.ResponseWriter.Write(p)
	}
	return rw.buf.Write(p)
}

func (rw *uiBridgeHTMLResponseWriter) Flush() {
	if rw.passthrough {
		if fl, ok := rw.ResponseWriter.(http.Flusher); ok {
			fl.Flush()
		}
	}
}

func (rw *uiBridgeHTMLResponseWriter) finish() {
	if !rw.buffering {
		return
	}
	rw.buffering = false
	body := rw.buf.Bytes()
	rewritten, changed := injectUIBridgeHTML(body)
	if changed {
		rw.Header().Set("Content-Length", strconv.Itoa(len(rewritten)))
		rw.Header().Del("ETag")
		ensureCSPScriptSelfHeaders(rw.Header())
	}
	rw.ResponseWriter.WriteHeader(rw.statusCode)
	_, _ = rw.ResponseWriter.Write(rewritten)
}

func ensureCSPScriptSelfHeaders(h http.Header) {
	values := h.Values("Content-Security-Policy")
	if len(values) == 0 {
		return
	}
	updated := make([]string, len(values))
	changedAny := false
	for i, v := range values {
		next, changed := ensureCSPScriptSelf(v)
		updated[i] = next
		if changed {
			changedAny = true
		}
	}
	if !changedAny {
		return
	}
	h.Del("Content-Security-Policy")
	for _, v := range updated {
		h.Add("Content-Security-Policy", v)
	}
}

func ensureCSPScriptSelf(policy string) (string, bool) {
	if strings.TrimSpace(policy) == "" {
		return policy, false
	}
	rawDirectives := strings.Split(policy, ";")
	directives := make([]string, 0, len(rawDirectives)+1)
	scriptSrcIdx := -1
	scriptSrcElemIdx := -1
	defaultSrcIdx := -1
	var defaultSrcTokens []string

	for _, raw := range rawDirectives {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}
		name := strings.ToLower(fields[0])
		idx := len(directives)
		directives = append(directives, trimmed)
		switch name {
		case "script-src":
			if scriptSrcIdx < 0 {
				scriptSrcIdx = idx
			}
		case "script-src-elem":
			if scriptSrcElemIdx < 0 {
				scriptSrcElemIdx = idx
			}
		case "default-src":
			if defaultSrcIdx < 0 {
				defaultSrcIdx = idx
				defaultSrcTokens = fields[1:]
			}
		}
	}

	changed := false
	if scriptSrcElemIdx >= 0 {
		if next, ok := addSelfToCSPDirective(directives[scriptSrcElemIdx]); ok {
			directives[scriptSrcElemIdx] = next
			changed = true
		}
	}
	if scriptSrcIdx >= 0 {
		if next, ok := addSelfToCSPDirective(directives[scriptSrcIdx]); ok {
			directives[scriptSrcIdx] = next
			changed = true
		}
	}
	if scriptSrcIdx < 0 && scriptSrcElemIdx < 0 && defaultSrcIdx >= 0 {
		if !cspTokensContainSelf(defaultSrcTokens) {
			filtered := make([]string, 0, len(defaultSrcTokens)+2)
			filtered = append(filtered, "script-src")
			for _, tok := range defaultSrcTokens {
				if strings.EqualFold(tok, "'none'") {
					continue
				}
				filtered = append(filtered, tok)
			}
			filtered = append(filtered, "'self'")
			directives = append(directives, strings.Join(filtered, " "))
			changed = true
		}
	}

	if !changed {
		return policy, false
	}
	return strings.Join(directives, "; "), true
}

func cspTokensContainSelf(tokens []string) bool {
	for _, tok := range tokens {
		if strings.EqualFold(tok, "'self'") {
			return true
		}
	}
	return false
}

func addSelfToCSPDirective(directive string) (string, bool) {
	fields := strings.Fields(directive)
	if len(fields) == 0 {
		return directive, false
	}
	tokens := fields[1:]
	if cspTokensContainSelf(tokens) {
		return directive, false
	}
	out := make([]string, 0, len(fields)+1)
	out = append(out, fields[0])
	for _, tok := range tokens {
		if strings.EqualFold(tok, "'none'") {
			continue
		}
		out = append(out, tok)
	}
	out = append(out, "'self'")
	return strings.Join(out, " "), true
}

var nonHTMLAssetExtensions = map[string]struct{}{
	".js": {}, ".mjs": {}, ".cjs": {}, ".css": {}, ".map": {},
	".png": {}, ".jpg": {}, ".jpeg": {}, ".gif": {}, ".webp": {}, ".svg": {}, ".ico": {}, ".avif": {},
	".woff": {}, ".woff2": {}, ".ttf": {}, ".otf": {}, ".eot": {},
	".json": {}, ".xml": {}, ".txt": {}, ".csv": {}, ".pdf": {},
	".zip": {}, ".gz": {}, ".tar": {}, ".wasm": {},
	".mp3": {}, ".mp4": {}, ".webm": {}, ".ogg": {}, ".wav": {},
}

func isHTMLCandidateRequest(r *http.Request) bool {
	if r == nil || r.Method == http.MethodHead {
		return false
	}
	if ext := strings.ToLower(path.Ext(r.URL.Path)); ext != "" {
		if _, nonHTML := nonHTMLAssetExtensions[ext]; nonHTML {
			return false
		}
	}
	if accept := strings.ToLower(strings.TrimSpace(r.Header.Get("Accept"))); accept != "" {
		if !strings.Contains(accept, "text/html") &&
			!strings.Contains(accept, "*/*") &&
			!strings.Contains(accept, "text/*") {
			return false
		}
	}
	return true
}

type multiCloserReadCloser struct {
	io.Reader
	closers []io.Closer
}

func (m *multiCloserReadCloser) Close() error {
	var firstErr error
	for _, c := range m.closers {
		if c == nil {
			continue
		}
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func modifyDynamicUIBridgeResponse(resp *http.Response) error {
	if resp == nil {
		return nil
	}
	if resp.Request != nil && resp.Request.Method == http.MethodHead {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	if !isHTMLContentType(resp.Header.Get("Content-Type")) {
		return nil
	}
	if isAttachmentDisposition(resp.Header.Get("Content-Disposition")) {
		return nil
	}

	ce := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if ce != "" && ce != "identity" && ce != "gzip" {
		return nil
	}

	origBody := resp.Body
	if origBody == nil {
		return nil
	}

	if ce == "gzip" {
		gz, err := gzip.NewReader(origBody)
		if err != nil {
			return err
		}
		prefix, err := io.ReadAll(io.LimitReader(gz, uiBridgeMaxHTMLBytes+1))
		if err != nil {
			_ = gz.Close()
			_ = origBody.Close()
			return err
		}
		if len(prefix) > uiBridgeMaxHTMLBytes {
			resp.Body = &multiCloserReadCloser{
				Reader:  io.MultiReader(bytes.NewReader(prefix), gz),
				closers: []io.Closer{gz, origBody},
			}
			resp.ContentLength = -1
			resp.Header.Del("Content-Length")
			resp.Header.Del("Content-Encoding")
			return nil
		}
		_ = gz.Close()
		_ = origBody.Close()

		rewritten, changed := injectUIBridgeHTML(prefix)
		resp.Body = io.NopCloser(bytes.NewReader(rewritten))
		resp.ContentLength = int64(len(rewritten))
		resp.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
		resp.Header.Del("Content-Encoding")
		resp.Header.Del("ETag")
		if changed {
			ensureCSPScriptSelfHeaders(resp.Header)
		}
		return nil
	}

	if resp.ContentLength > uiBridgeMaxHTMLBytes {
		return nil
	}

	prefix, err := io.ReadAll(io.LimitReader(origBody, uiBridgeMaxHTMLBytes+1))
	if err != nil {
		_ = origBody.Close()
		return err
	}
	if len(prefix) > uiBridgeMaxHTMLBytes {
		resp.Body = &multiCloserReadCloser{
			Reader:  io.MultiReader(bytes.NewReader(prefix), origBody),
			closers: []io.Closer{origBody},
		}
		return nil
	}
	_ = origBody.Close()

	rewritten, changed := injectUIBridgeHTML(prefix)
	resp.Body = io.NopCloser(bytes.NewReader(rewritten))
	if changed {
		resp.ContentLength = int64(len(rewritten))
		resp.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
		resp.Header.Del("ETag")
		ensureCSPScriptSelfHeaders(resp.Header)
	}
	return nil
}
