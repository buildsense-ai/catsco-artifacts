package server_test

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func newUIBridgeTestHarness(t *testing.T, driver runtime.Driver, enabled bool, allowedOrigins []string) *testHarness {
	t.Helper()

	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "artifacts.db")
	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	verifier := auth.NewDevVerifier()
	verifier.AddUser("alice-token", "user-alice", "Alice")
	verifier.AddUser("bob-token", "user-bob", "Bob")
	verifier.AddFriend("user-alice", "user-bob")

	pipeline := release.NewPipeline(release.Config{
		Store:   st,
		DataDir: dataDir,
		Driver:  driver,
	})

	handler := server.New(server.Config{
		Store:                  st,
		Auth:                   verifier,
		Pipeline:               pipeline,
		Driver:                 driver,
		Domain:                 "localhost",
		Scheme:                 "http",
		UIBridgeEnabled:        enabled,
		UIBridgeAllowedOrigins: allowedOrigins,
	})

	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	return &testHarness{
		t:        t,
		srv:      ts,
		auth:     verifier,
		store:    st,
		dataDir:  dataDir,
		domain:   "localhost",
		client:   ts.Client(),
		pipeline: pipeline,
	}
}

func TestParseUIBridgeAllowedOrigins(t *testing.T) {
	t.Run("empty returns nil without error", func(t *testing.T) {
		got, err := server.ParseUIBridgeAllowedOrigins("   ")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("expected empty slice, got %v", got)
		}
	})

	t.Run("normalizes trims deduplicates and strips default ports", func(t *testing.T) {
		got, err := server.ParseUIBridgeAllowedOrigins(" HTTPS://Host.Example:443 , http://LocalHost:3000, https://host.example, http://example.org:80 ")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"https://host.example", "http://localhost:3000", "http://example.org"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	invalidCases := []string{
		"*",
		"https://host.example,*",
		"https://*.host.example",
		"ftp://host.example",
		"javascript:alert(1)",
		"host.example",
		"https://host.example/path",
		"https://host.example/",
		"https://host.example?a=1",
		"https://host.example#frag",
		"https://user:pass@host.example",
		"https://",
	}
	for _, raw := range invalidCases {
		t.Run("rejects_"+raw, func(t *testing.T) {
			if _, err := server.ParseUIBridgeAllowedOrigins(raw); err == nil {
				t.Fatalf("expected error for invalid origin %q, got nil", raw)
			}
		})
	}
}

func TestUIBridgeScriptEndpoint(t *testing.T) {
	t.Run("returns 404 when disabled or origins empty", func(t *testing.T) {
		cases := []struct {
			name    string
			enabled bool
			origins []string
		}{
			{name: "disabled_with_origins", enabled: false, origins: []string{"https://host.example"}},
			{name: "enabled_with_empty_origins", enabled: true, origins: nil},
			{name: "enabled_with_only_invalid_origins", enabled: true, origins: []string{"*", "not-a-url"}},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := newUIBridgeTestHarness(t, nil, tc.enabled, tc.origins)
				art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
					Slug:       "demo",
					Title:      "Demo",
					Visibility: contract.VisibilityPublic,
				})
				tarGz := makeTarGz(t, map[string]string{
					"artifact.json": `{"title":"Demo"}`,
					"index.html":    `<!doctype html><html><body><h1>Hi</h1></body></html>`,
				})
				deployResp := h.deployRaw(art.ID, "alice-token", "application/gzip", tarGz)
				deployResp.Body.Close()

				for _, method := range []string{http.MethodGet, http.MethodHead} {
					resp := h.doSubdomain(method, "demo", "/__artifact/ui-bridge.js", "", nil)
					resp.Body.Close()
					if resp.StatusCode != http.StatusNotFound {
						t.Fatalf("%s /__artifact/ui-bridge.js: expected 404, got %d", method, resp.StatusCode)
					}
				}
			})
		}
	})

	t.Run("serves valid JS with embedded allowed origins config on GET and HEAD", func(t *testing.T) {
		h := newUIBridgeTestHarness(t, nil, true, []string{"https://host.example", "http://localhost:3000"})
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "bridge-app",
			Title:      "Bridge App",
			Visibility: contract.VisibilityPublic,
		})
		tarGz := makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"Bridge App"}`,
			"index.html":    `<!doctype html><html><body><h1>Hi</h1></body></html>`,
		})
		deployResp := h.deployRaw(art.ID, "alice-token", "application/gzip", tarGz)
		deployResp.Body.Close()

		resp := h.doSubdomain(http.MethodGet, "bridge-app", "/__artifact/ui-bridge.js", "", nil)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", resp.StatusCode, body)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/javascript; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want application/javascript; charset=utf-8", ct)
		}
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("Cache-Control = %q, want no-store", cc)
		}

		wantPrefix := `window.__ARTIFACT_UI_BRIDGE_CONFIG__ = {"allowedOrigins":["https://host.example","http://localhost:3000"]};` + "\n"
		if !strings.HasPrefix(body, wantPrefix) {
			t.Fatalf("script missing expected config prefix;\ngot prefix:  %q\nwant prefix: %q", body[:min(len(body), len(wantPrefix)+20)], wantPrefix)
		}
		if !strings.Contains(body, "artifact.ui-bridge.v1") {
			t.Fatalf("expected embedded probe payload in served script")
		}

		// Verify host-agnostic purity on served script (tokens assembled dynamically
		// so Go source stays 100% free of legacy host identifiers).
		forbiddenTokens := []string{
			"open" + "_ref",
			"catsco.gateway." + "webmcp",
			"topic" + "_id",
			"bot" + "_id",
			"Xiao" + "Ba",
			"\u5c0f\u516b",
		}
		for _, forbidden := range forbiddenTokens {
			if strings.Contains(body, forbidden) {
				t.Fatalf("served script contains forbidden legacy identifier %q", forbidden)
			}
		}

		// Verify served JS parses cleanly with node --check when node is available.
		if nodeBin, err := exec.LookPath("node"); err == nil {
			tmpScript := filepath.Join(t.TempDir(), "served-ui-bridge.js")
			if err := os.WriteFile(tmpScript, []byte(body), 0o600); err != nil {
				t.Fatalf("write temp script: %v", err)
			}
			cmd := exec.Command(nodeBin, "--check", tmpScript)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("node --check failed on served /__artifact/ui-bridge.js: %v\n%s", err, string(out))
			}
		}

		// Verify HEAD returns matching Content-Length and empty body.
		headResp := h.doSubdomain(http.MethodHead, "bridge-app", "/__artifact/ui-bridge.js", "", nil)
		headBody := readBody(t, headResp)
		if headResp.StatusCode != http.StatusOK {
			t.Fatalf("HEAD expected 200, got %d", headResp.StatusCode)
		}
		if len(headBody) != 0 {
			t.Fatalf("HEAD expected empty body, got %d bytes", len(headBody))
		}
		if gotCL := headResp.Header.Get("Content-Length"); gotCL != strconv.Itoa(len(body)) {
			t.Fatalf("HEAD Content-Length = %q, want %d", gotCL, len(body))
		}

		// Unknown artifact subdomain still returns 404.
		unknownResp := h.doSubdomain(http.MethodGet, "nonexistent", "/__artifact/ui-bridge.js", "", nil)
		unknownResp.Body.Close()
		if unknownResp.StatusCode != http.StatusNotFound {
			t.Fatalf("unknown subdomain expected 404, got %d", unknownResp.StatusCode)
		}
	})
}

func TestUIBridgeStaticHTMLInjection(t *testing.T) {
	const wantTag = `<script src="/__artifact/ui-bridge.js" defer></script>`

	t.Run("injects before last body tag, handles uppercase UTF-8, missing body, idempotency, non-HTML, HEAD, and >4MiB", func(t *testing.T) {
		h := newUIBridgeTestHarness(t, nil, true, []string{"https://host.example"})
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "static-site",
			Title:      "Static Site",
			Visibility: contract.VisibilityPublic,
		})

		largeBody := "<!doctype html><html><body>" + strings.Repeat("a", 4*1024*1024+128) + "</body></html>"
		tarGz := makeTarGz(t, map[string]string{
			"artifact.json":  `{"title":"Static Site"}`,
			"index.html":     `<!doctype html><html><body><script>const s = "</body>";</script><main>Hello</main></body></html>`,
			"upper.html":     "<!doctype html><HTML><BODY><p>中文 İ İstanbul</p></BODY></HTML>",
			"fragment.html":  `<!doctype html><h1>No Closing Body</h1>`,
			"existing.html":  `<!doctype html><html><body><script src="/__artifact/ui-bridge.js" defer></script></body></html>`,
			"large.html":     largeBody,
			"assets/app.js":  `console.log("</body>");`,
			"assets/app.css": `body { color: red; }`,
			"data.json":      `{"html":"</body>"}`,
		})
		deployResp := h.deployRaw(art.ID, "alice-token", "application/gzip", tarGz)
		if deployResp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy failed: %d %s", deployResp.StatusCode, readBody(t, deployResp))
		}
		deployResp.Body.Close()

		// 1. Standard index.html -> injected before the LAST </body>
		resp := h.doSubdomain(http.MethodGet, "static-site", "/", "", nil)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /: expected 200, got %d", resp.StatusCode)
		}
		wantIndex := `<!doctype html><html><body><script>const s = "</body>";</script><main>Hello</main>` + wantTag + `</body></html>`
		if body != wantIndex {
			t.Fatalf("index.html mismatch:\ngot:  %q\nwant: %q", body, wantIndex)
		}
		if gotCL := resp.Header.Get("Content-Length"); gotCL != "" && gotCL != strconv.Itoa(len(body)) {
			t.Fatalf("Content-Length = %q, want %d", gotCL, len(body))
		}

		// 2. Uppercase </BODY> with multi-byte UTF-8 (including İ which changes byte length under unicode ToLower)
		upperResp := h.doSubdomain(http.MethodGet, "static-site", "/upper.html", "", nil)
		upperBody := readBody(t, upperResp)
		wantUpper := "<!doctype html><HTML><BODY><p>中文 İ İstanbul</p>" + wantTag + "</BODY></HTML>"
		if upperBody != wantUpper {
			t.Fatalf("upper.html mismatch:\ngot:  %q\nwant: %q", upperBody, wantUpper)
		}

		// 3. Missing </body> -> appended at end
		fragResp := h.doSubdomain(http.MethodGet, "static-site", "/fragment.html", "", nil)
		fragBody := readBody(t, fragResp)
		wantFrag := `<!doctype html><h1>No Closing Body</h1>` + wantTag
		if fragBody != wantFrag {
			t.Fatalf("fragment.html mismatch:\ngot:  %q\nwant: %q", fragBody, wantFrag)
		}

		// 4. Idempotent when already present
		existResp := h.doSubdomain(http.MethodGet, "static-site", "/existing.html", "", nil)
		existBody := readBody(t, existResp)
		if strings.Count(existBody, "/__artifact/ui-bridge.js") != 1 {
			t.Fatalf("expected exactly 1 script tag in existing.html, got %q", existBody)
		}

		// 5. Non-HTML assets untouched
		for _, tc := range []struct {
			path string
			want string
		}{
			{"/assets/app.js", `console.log("</body>");`},
			{"/assets/app.css", `body { color: red; }`},
			{"/data.json", `{"html":"</body>"}`},
		} {
			r := h.doSubdomain(http.MethodGet, "static-site", tc.path, "", nil)
			got := readBody(t, r)
			if r.StatusCode != http.StatusOK {
				t.Fatalf("GET %s: expected 200, got %d", tc.path, r.StatusCode)
			}
			if got != tc.want {
				t.Fatalf("GET %s was modified: got %q, want %q", tc.path, got, tc.want)
			}
		}

		// 6. HEAD / untouched
		headResp := h.doSubdomain(http.MethodHead, "static-site", "/", "", nil)
		headBody := readBody(t, headResp)
		if headResp.StatusCode != http.StatusOK {
			t.Fatalf("HEAD /: expected 200, got %d", headResp.StatusCode)
		}
		if len(headBody) != 0 {
			t.Fatalf("HEAD /: expected empty body, got %d bytes", len(headBody))
		}
		origIndexLen := len(`<!doctype html><html><body><script>const s = "</body>";</script><main>Hello</main></body></html>`)
		if gotCL := headResp.Header.Get("Content-Length"); gotCL != strconv.Itoa(origIndexLen) {
			t.Fatalf("HEAD / Content-Length = %q, want original %d", gotCL, origIndexLen)
		}

		// 7. Large HTML (> 4 MiB) passed through untouched
		largeResp := h.doSubdomain(http.MethodGet, "static-site", "/large.html", "", nil)
		gotLarge := readBody(t, largeResp)
		if largeResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /large.html: expected 200, got %d", largeResp.StatusCode)
		}
		if len(gotLarge) != len(largeBody) || strings.Contains(gotLarge, "/__artifact/ui-bridge.js") {
			t.Fatalf("expected >4MiB HTML to pass through unmodified (got len %d, want %d)", len(gotLarge), len(largeBody))
		}
	})

	t.Run("respects artifact.json ui_bridge.enabled=false opt-out", func(t *testing.T) {
		h := newUIBridgeTestHarness(t, nil, true, []string{"https://host.example"})
		art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "optout-static",
			Title:      "OptOut Static",
			Visibility: contract.VisibilityPublic,
		})
		origHTML := `<!doctype html><html><body><h1>Opt Out</h1></body></html>`
		tarGz := makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"OptOut Static","ui_bridge":{"enabled":false}}`,
			"index.html":    origHTML,
		})
		deployResp := h.deployRaw(art.ID, "alice-token", "application/gzip", tarGz)
		if deployResp.StatusCode != http.StatusCreated {
			t.Fatalf("deploy failed: %d %s", deployResp.StatusCode, readBody(t, deployResp))
		}
		deployResp.Body.Close()

		resp := h.doSubdomain(http.MethodGet, "optout-static", "/", "", nil)
		body := readBody(t, resp)
		if body != origHTML {
			t.Fatalf("expected opt-out static HTML untouched, got %q", body)
		}
	})

	t.Run("does not inject when gateway UI Bridge is disabled or origins empty", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			enabled bool
			origins []string
		}{
			{"disabled", false, []string{"https://host.example"}},
			{"empty_origins", true, nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newUIBridgeTestHarness(t, nil, tc.enabled, tc.origins)
				art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
					Slug:       "plain-static",
					Title:      "Plain Static",
					Visibility: contract.VisibilityPublic,
				})
				origHTML := `<!doctype html><html><body><h1>Plain</h1></body></html>`
				tarGz := makeTarGz(t, map[string]string{
					"artifact.json": `{"title":"Plain Static"}`,
					"index.html":    origHTML,
				})
				deployResp := h.deployRaw(art.ID, "alice-token", "application/gzip", tarGz)
				deployResp.Body.Close()

				resp := h.doSubdomain(http.MethodGet, "plain-static", "/", "", nil)
				body := readBody(t, resp)
				if body != origHTML {
					t.Fatalf("expected unmodified HTML when UI Bridge disabled, got %q", body)
				}
			})
		}
	})
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestUIBridgeDynamicProxyHTMLInjection(t *testing.T) {
	const wantTag = `<script src="/__artifact/ui-bridge.js" defer></script>`

	largeHTML := "<!doctype html><html><body>" + strings.Repeat("z", 4*1024*1024+256) + "</body></html>"
	var lastAcceptEncodingForRoot string
	var lastAcceptEncodingForAsset string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			lastAcceptEncodingForRoot = r.Header.Get("Accept-Encoding")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("ETag", `"v1-etag"`)
			_, _ = w.Write([]byte(`<!doctype html><html><body><h1>Dynamic</h1></body></html>`))
		case "/gzip-html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("ETag", `"gz-etag"`)
			_, _ = w.Write(gzipBytes(t, []byte(`<!doctype html><html><body><p>Gzipped</p></body></html>`)))
		case "/forced-gzip.json":
			// Non-HTML path extension prevents Accept-Encoding stripping, so ModifyResponse
			// receives raw Content-Encoding: gzip and must decompress it directly.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gzipBytes(t, []byte(`<!doctype html><html><body><p>Forced Gzip</p></body></html>`)))
		case "/large":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("ETag", `"large-plain-etag"`)
			_, _ = w.Write([]byte(largeHTML))
		case "/large-gzip.json":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("ETag", `"large-gz-etag"`)
			_, _ = w.Write(gzipBytes(t, []byte(largeHTML)))
		case "/error":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`<html><body>Error</body></html>`))
		case "/api/data":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"html":"</body>"}`))
		case "/assets/bundle.js":
			lastAcceptEncodingForAsset = r.Header.Get("Accept-Encoding")
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(`console.log("</body>");`))
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: </body>\n\n"))
		case "/download":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="report.html"`)
			_, _ = w.Write([]byte(`<html><body>Download</body></html>`))
		case "/csp":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", r.URL.Query().Get("policy"))
			_, _ = w.Write([]byte(`<!doctype html><html><body>CSP</body></html>`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<html><body>Not Found</body></html>`))
		}
	}))
	t.Cleanup(upstream.Close)

	driver := newFakeRuntimeDriver(upstream.URL)
	h := newUIBridgeTestHarness(t, driver, true, []string{"https://host.example"})

	art := h.createArtifact("alice-token", contract.CreateArtifactRequest{
		Slug:       "dyn-app",
		Title:      "Dynamic App",
		Visibility: contract.VisibilityPublic,
	})
	tarGz := makeTarGz(t, map[string]string{
		"artifact.json": `{"title":"Dynamic App","runtime":"node","start":"node server.js"}`,
		"server.js":     `console.log("hi");`,
	})
	deployResp := h.deployRaw(art.ID, "alice-token", "application/gzip", tarGz)
	if deployResp.StatusCode != http.StatusCreated {
		t.Fatalf("deploy failed: %d %s", deployResp.StatusCode, readBody(t, deployResp))
	}
	deployResp.Body.Close()

	// Disable automatic client gzip so we inspect exact Content-Encoding headers returned by gateway.
	rawClient := &http.Client{
		Transport: &http.Transport{DisableCompression: true},
	}
	doRaw := func(method, slug, path string, extra map[string]string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, h.srv.URL+path, nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Host = slug + ".artifact." + h.domain + ":8080"
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		resp, err := rawClient.Do(req)
		if err != nil {
			t.Fatalf("rawClient.Do %s %s: %v", method, path, err)
		}
		return resp
	}

	t.Run("injects plain HTML, strips br Accept-Encoding, updates Content-Length, clears ETag", func(t *testing.T) {
		resp := doRaw(http.MethodGet, "dyn-app", "/", map[string]string{"Accept-Encoding": "gzip, br"})
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		want := `<!doctype html><html><body><h1>Dynamic</h1>` + wantTag + `</body></html>`
		if body != want {
			t.Fatalf("got %q, want %q", body, want)
		}
		if strings.Contains(lastAcceptEncodingForRoot, "br") {
			t.Fatalf("expected Accept-Encoding br stripped for HTML candidate, got %q", lastAcceptEncodingForRoot)
		}
		if etag := resp.Header.Get("ETag"); etag != "" {
			t.Fatalf("expected ETag cleared after HTML rewrite, got %q", etag)
		}
		if cl := resp.Header.Get("Content-Length"); cl != strconv.Itoa(len(body)) {
			t.Fatalf("Content-Length = %q, want %d", cl, len(body))
		}
	})

	t.Run("decompresses gzipped HTML from upstream and injects", func(t *testing.T) {
		for _, tc := range []struct {
			path string
			want string
		}{
			{"/gzip-html", `<!doctype html><html><body><p>Gzipped</p>` + wantTag + `</body></html>`},
			{"/forced-gzip.json", `<!doctype html><html><body><p>Forced Gzip</p>` + wantTag + `</body></html>`},
		} {
			resp := doRaw(http.MethodGet, "dyn-app", tc.path, map[string]string{"Accept-Encoding": "gzip"})
			body := readBody(t, resp)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: expected 200, got %d", tc.path, resp.StatusCode)
			}
			if body != tc.want {
				t.Fatalf("%s: got %q, want %q", tc.path, body, tc.want)
			}
			if ce := resp.Header.Get("Content-Encoding"); ce != "" {
				t.Fatalf("%s: expected Content-Encoding cleared, got %q", tc.path, ce)
			}
			if cl := resp.Header.Get("Content-Length"); cl != strconv.Itoa(len(body)) {
				t.Fatalf("%s: Content-Length = %q, want %d", tc.path, cl, len(body))
			}
		}
	})

	t.Run("passes through >4MiB plain and gzipped HTML unmodified", func(t *testing.T) {
		for _, path := range []string{"/large", "/large-gzip.json"} {
			resp := doRaw(http.MethodGet, "dyn-app", path, map[string]string{"Accept-Encoding": "gzip"})
			body := readBody(t, resp)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: expected 200, got %d", path, resp.StatusCode)
			}
			if len(body) != len(largeHTML) || strings.Contains(body, "/__artifact/ui-bridge.js") {
				t.Fatalf("%s: expected >4MiB body unmodified (len %d, want %d)", path, len(body), len(largeHTML))
			}
			if path == "/large-gzip.json" {
				if ce := resp.Header.Get("Content-Encoding"); ce != "" {
					t.Fatalf("%s: expected Content-Encoding cleared after decompression passthrough, got %q", path, ce)
				}
				if etag := resp.Header.Get("ETag"); etag != "" {
					t.Fatalf("%s: expected stale ETag cleared after decompression passthrough, got %q", path, etag)
				}
			} else {
				if etag := resp.Header.Get("ETag"); etag != `"large-plain-etag"` {
					t.Fatalf("%s: expected plain passthrough ETag preserved, got %q", path, etag)
				}
			}
		}
	})

	t.Run("leaves non-200, HEAD, JSON, JS, SSE, and attachment downloads untouched", func(t *testing.T) {
		errResp := doRaw(http.MethodGet, "dyn-app", "/error", nil)
		errBody := readBody(t, errResp)
		if errResp.StatusCode != http.StatusInternalServerError || errBody != `<html><body>Error</body></html>` {
			t.Fatalf("/error modified: status=%d body=%q", errResp.StatusCode, errBody)
		}

		headResp := doRaw(http.MethodHead, "dyn-app", "/", nil)
		headBody := readBody(t, headResp)
		if headResp.StatusCode != http.StatusOK || len(headBody) != 0 {
			t.Fatalf("HEAD /: status=%d bodyLen=%d", headResp.StatusCode, len(headBody))
		}

		jsonResp := doRaw(http.MethodGet, "dyn-app", "/api/data", nil)
		if got := readBody(t, jsonResp); got != `{"html":"</body>"}` {
			t.Fatalf("/api/data modified: %q", got)
		}

		jsResp := doRaw(http.MethodGet, "dyn-app", "/assets/bundle.js", map[string]string{"Accept-Encoding": "gzip, br"})
		if got := readBody(t, jsResp); got != `console.log("</body>");` {
			t.Fatalf("/assets/bundle.js modified: %q", got)
		}
		if lastAcceptEncodingForAsset != "gzip, br" {
			t.Fatalf("expected non-HTML asset to preserve Accept-Encoding, got %q", lastAcceptEncodingForAsset)
		}

		sseResp := doRaw(http.MethodGet, "dyn-app", "/events", nil)
		if got := readBody(t, sseResp); got != "data: </body>\n\n" {
			t.Fatalf("/events modified: %q", got)
		}

		dlResp := doRaw(http.MethodGet, "dyn-app", "/download", nil)
		if got := readBody(t, dlResp); got != `<html><body>Download</body></html>` {
			t.Fatalf("/download modified: %q", got)
		}
	})

	t.Run("preserves CSP and ensures self in script-src without weakening other directives", func(t *testing.T) {
		cases := []struct {
			name   string
			policy string
			want   string
		}{
			{
				name:   "adds_self_to_script_src",
				policy: "default-src 'none'; script-src https://cdn.example.com; style-src 'self'",
				want:   "default-src 'none'; script-src https://cdn.example.com 'self'; style-src 'self'",
			},
			{
				name:   "keeps_existing_script_src_self_unchanged",
				policy: "script-src 'self' https://cdn.example.com; object-src 'none'",
				want:   "script-src 'self' https://cdn.example.com; object-src 'none'",
			},
			{
				name:   "replaces_script_src_none_with_self",
				policy: "script-src 'none'; style-src 'self'",
				want:   "script-src 'self'; style-src 'self'",
			},
			{
				name:   "adds_script_src_self_when_default_src_none_without_weakening_default_src",
				policy: "default-src 'none'; img-src https:",
				want:   "default-src 'none'; img-src https:; script-src 'self'",
			},
			{
				name:   "inherits_default_src_tokens_when_adding_script_src_self",
				policy: "default-src https://cdn.example.com",
				want:   "default-src https://cdn.example.com; script-src https://cdn.example.com 'self'",
			},
			{
				name:   "keeps_default_src_self_unchanged",
				policy: "default-src 'self'; img-src data:",
				want:   "default-src 'self'; img-src data:",
			},
			{
				name:   "updates_script_src_elem_when_present",
				policy: "script-src-elem https://cdn.example.com; style-src 'none'",
				want:   "script-src-elem https://cdn.example.com 'self'; style-src 'none'",
			},
			{
				name:   "leaves_unrelated_csp_directives_unchanged",
				policy: "frame-ancestors https://host.example",
				want:   "frame-ancestors https://host.example",
			},
			{
				name:   "handles_comma_separated_multi_policy_csp",
				policy: "default-src 'none', script-src https://cdn.example.com",
				want:   "default-src 'none'; script-src 'self', script-src https://cdn.example.com 'self'",
			},
			{
				name:   "handles_comma_separated_mixed_unchanged_and_restricted_policies",
				policy: "frame-ancestors https://host.example, default-src 'none'; img-src https:",
				want:   "frame-ancestors https://host.example, default-src 'none'; img-src https:; script-src 'self'",
			},
			{
				name:   "keeps_comma_separated_policies_unchanged_when_all_allow_self",
				policy: "default-src 'self', script-src 'self' https://cdn.example.com",
				want:   "default-src 'self', script-src 'self' https://cdn.example.com",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req, err := http.NewRequest(http.MethodGet, h.srv.URL+"/csp", nil)
				if err != nil {
					t.Fatalf("NewRequest: %v", err)
				}
				q := req.URL.Query()
				q.Set("policy", tc.policy)
				req.URL.RawQuery = q.Encode()
				req.Host = "dyn-app.artifact." + h.domain + ":8080"

				resp, err := rawClient.Do(req)
				if err != nil {
					t.Fatalf("Do: %v", err)
				}
				body := readBody(t, resp)
				if !strings.Contains(body, wantTag) {
					t.Fatalf("expected injected script tag, got %q", body)
				}
				gotCSP := resp.Header.Get("Content-Security-Policy")
				if gotCSP != tc.want {
					t.Fatalf("CSP mismatch:\ngot:  %q\nwant: %q", gotCSP, tc.want)
				}
				if strings.Contains(strings.ToLower(gotCSP), "unsafe-inline") {
					t.Fatalf("CSP must never add unsafe-inline, got %q", gotCSP)
				}
			})
		}
	})

	t.Run("respects artifact.json ui_bridge.enabled=false opt-out for dynamic releases", func(t *testing.T) {
		optOutArt := h.createArtifact("alice-token", contract.CreateArtifactRequest{
			Slug:       "dyn-optout",
			Title:      "Dynamic OptOut",
			Visibility: contract.VisibilityPublic,
		})
		optOutArchive := makeTarGz(t, map[string]string{
			"artifact.json": `{"title":"Dynamic OptOut","runtime":"node","start":"node server.js","ui_bridge":{"enabled":false}}`,
			"server.js":     `console.log("hi");`,
		})
		dep := h.deployRaw(optOutArt.ID, "alice-token", "application/gzip", optOutArchive)
		if dep.StatusCode != http.StatusCreated {
			t.Fatalf("deploy failed: %d %s", dep.StatusCode, readBody(t, dep))
		}
		dep.Body.Close()

		resp := doRaw(http.MethodGet, "dyn-optout", "/", nil)
		body := readBody(t, resp)
		if body != `<!doctype html><html><body><h1>Dynamic</h1></body></html>` {
			t.Fatalf("expected dynamic opt-out HTML untouched, got %q", body)
		}
	})
}
