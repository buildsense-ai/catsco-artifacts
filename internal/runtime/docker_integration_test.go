package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func requireDockerDaemon(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := runtime.CheckDockerDaemon(ctx, ""); err != nil {
		if req := strings.TrimSpace(os.Getenv("CATSCO_REQUIRE_DOCKER_TESTS")); req == "1" || strings.EqualFold(req, "true") {
			t.Fatalf("CATSCO_REQUIRE_DOCKER_TESTS is set, but Docker daemon is unavailable: %v", err)
		}
		t.Skipf("skipping real Docker integration test: %v", err)
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
}

const nodeAppJS = `
const http = require("http");
const fs = require("fs");
const path = require("path");

const port = parseInt(process.env.PORT || "8080", 10);
const dataDir = process.env.DATA_DIR || "/data";
const version = process.env.APP_VERSION || "v1";

const server = http.createServer((req, res) => {
  if (req.url === "/health") {
    res.writeHead(200, { "Content-Type": "text/plain" });
    return res.end("ok");
  }
  if (req.url === "/env") {
    res.writeHead(200, { "Content-Type": "application/json" });
    return res.end(JSON.stringify({
      version,
      port: process.env.PORT,
      data_dir: process.env.DATA_DIR,
      app_id: process.env.APP_ID,
      platform_api_url: process.env.PLATFORM_API_URL,
    }));
  }
  if (req.url === "/data" && req.method === "POST") {
    let body = "";
    req.on("data", (chunk) => { body += chunk; });
    req.on("end", () => {
      fs.appendFileSync(path.join(dataDir, "notes.txt"), body + "\n");
      res.writeHead(200, { "Content-Type": "text/plain" });
      res.end("saved");
    });
    return;
  }
  if (req.url === "/data" && req.method === "GET") {
    const filePath = path.join(dataDir, "notes.txt");
    const content = fs.existsSync(filePath) ? fs.readFileSync(filePath, "utf8") : "";
    res.writeHead(200, { "Content-Type": "text/plain" });
    return res.end(content);
  }
  res.writeHead(200, { "Content-Type": "text/plain" });
  res.end("node-" + version);
});

server.listen(port, "0.0.0.0", () => {
  console.log("node server listening on", port);
});
`

const pythonAppPY = `
import json, os, socket, sys, threading, urllib.error, urllib.parse, urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT = int(os.environ.get("PORT", "8080"))
DATA_DIR = os.environ.get("DATA_DIR", "/data")

# Optional crash-loop mode toggled via persistent /data/crash_on_boot file.
if os.path.exists(os.path.join(DATA_DIR, "crash_on_boot")):
    print("PYTHON_CRASH_ON_BOOT: persistent failure flag set", flush=True)
    sys.exit(42)

class Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        print(fmt % args, flush=True)

    def _send_json(self, status, payload):
        raw = json.dumps(payload).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        parsed = urllib.parse.urlparse(self.path)
        if parsed.path == "/health":
            self._send_json(200, {"status": "ok"})
            return
        if parsed.path == "/env":
            self._send_json(200, {
                "runtime": "python",
                "port": os.environ.get("PORT", ""),
                "data_dir": os.environ.get("DATA_DIR", ""),
                "app_id": os.environ.get("APP_ID", ""),
                "platform_api_url": os.environ.get("PLATFORM_API_URL", ""),
            })
            return
        if parsed.path == "/crash":
            self._send_json(200, {"crashing": True})
            print("PYTHON_INTENTIONAL_CRASH: exiting immediately", flush=True)
            threading.Timer(0.05, lambda: os._exit(1)).start()
            return
        if parsed.path == "/fetch":
            qs = urllib.parse.parse_qs(parsed.query)
            target = qs.get("url", [""])[0]
            try:
                with urllib.request.urlopen(target, timeout=8) as resp:
                    body = resp.read(512).decode("utf-8", "replace")
                    self._send_json(200, {"ok": True, "status": resp.status, "body": body})
            except urllib.error.HTTPError as e:
                self._send_json(200, {"ok": False, "status": e.code, "error": str(e)})
            except Exception as e:
                self._send_json(200, {"ok": False, "status": 0, "error": str(e)})
            return
        if parsed.path == "/raw-connect":
            qs = urllib.parse.parse_qs(parsed.query)
            host = qs.get("host", [""])[0]
            port = int(qs.get("port", ["80"])[0])
            try:
                s = socket.create_connection((host, port), timeout=3)
                s.close()
                self._send_json(200, {"connected": True})
            except Exception as e:
                self._send_json(200, {"connected": False, "error": str(e)})
            return
        self._send_json(200, {"hello": "python"})

ThreadingHTTPServer(("0.0.0.0", PORT), Handler).serve_forever()
`

func TestDockerDriverRealContainers(t *testing.T) {
	requireDockerDaemon(t)

	// Host-side simulated Platform API (explicitly allowed for containers).
	platformAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("platform-ok:" + r.URL.Path))
	}))
	t.Cleanup(platformAPI.Close)

	// Host-side forbidden internal service (must be unreachable from containers).
	forbiddenHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("forbidden-host-secret"))
	}))
	t.Cleanup(forbiddenHost.Close)
	forbiddenURL, _ := url.Parse(forbiddenHost.URL)

	driver := runtime.NewDockerDriver(
		runtime.DockerConfig{
			PlatformAPIURL: platformAPI.URL + "/v1/platform/art-py-1/devsig",
		},
		runtime.SupervisorConfig{
			HealthcheckTimeout:  30 * time.Second,
			HealthcheckInterval: 200 * time.Millisecond,
			MonitorInterval:     200 * time.Millisecond,
			RestartBackoffBase:  200 * time.Millisecond,
			MaxRestartAttempts:  3,
			IdleTimeout:         3 * time.Second,
		},
	)
	t.Cleanup(func() { _ = driver.Close() })

	ctx := context.Background()

	t.Run("Node dynamic Artifact builds, injects env, persists /data across Releases and rollback, and rejects bad Releases", func(t *testing.T) {
		dataDir := t.TempDir()
		srcV1 := t.TempDir()
		writeFiles(t, srcV1, map[string]string{
			"server.js": strings.ReplaceAll(nodeAppJS, `"v1"`, `"v1"`),
		})
		srcV2 := t.TempDir()
		writeFiles(t, srcV2, map[string]string{
			"server.js": strings.ReplaceAll(nodeAppJS, `"v1"`, `"v2"`),
		})

		// Start Release v1.
		v1, err := driver.Start(ctx, runtime.StartSpec{
			ArtifactID: "art-node-1",
			Slug:       "node-demo",
			ReleaseID:  "rel-node-v1-" + fmt.Sprintf("%d", time.Now().UnixNano()),
			SourceDir:  srcV1,
			DataDir:    dataDir,
			AlwaysOn:   true,
			Manifest: contract.Manifest{
				Runtime:     "node",
				Start:       "node server.js",
				Healthcheck: "/health",
			},
		})
		if err != nil {
			t.Fatalf("start node v1: %v\nlogs:\n%s", err, v1.BuildLog)
		}

		// Verify injected env vars.
		resp, err := http.Get(v1.Endpoint + "/env")
		if err != nil {
			t.Fatalf("GET /env: %v", err)
		}
		envBody, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatalf("read GET /env: %v", err)
		}
		var envPayload map[string]string
		if err := json.Unmarshal(envBody, &envPayload); err != nil {
			t.Fatalf("decode GET /env: %v (body=%q)", err, string(envBody))
		}
		if envPayload["data_dir"] != "/data" || envPayload["app_id"] != "art-node-1" || envPayload["port"] != "8080" || envPayload["platform_api_url"] == "" {
			t.Fatalf("unexpected container env: %+v", envPayload)
		}

		// Write persistent data in v1.
		postResp, err := http.Post(v1.Endpoint+"/data", "text/plain", strings.NewReader("row-from-v1"))
		if err != nil || postResp.StatusCode != http.StatusOK {
			t.Fatalf("POST /data v1: err=%v resp=%v", err, postResp)
		}
		postResp.Body.Close()

		// Bad release that crashes on boot must be rejected with boot logs while v1 stays live.
		srcBad := t.TempDir()
		writeFiles(t, srcBad, map[string]string{
			"server.js": `console.error("BOOT_FAILURE_MARKER_XYZ"); process.exit(1);`,
		})
		badInst, err := driver.Start(ctx, runtime.StartSpec{
			ArtifactID: "art-node-1",
			Slug:       "node-demo",
			ReleaseID:  "rel-node-bad-" + fmt.Sprintf("%d", time.Now().UnixNano()),
			SourceDir:  srcBad,
			DataDir:    dataDir,
			Manifest: contract.Manifest{
				Runtime:     "node",
				Start:       "node server.js",
				Healthcheck: "/health",
			},
		})
		if err == nil {
			t.Fatal("expected bad boot release to fail healthcheck gate")
		}
		if !strings.Contains(badInst.BuildLog, "BOOT_FAILURE_MARKER_XYZ") {
			t.Fatalf("expected captured boot failure logs, got:\n%s", badInst.BuildLog)
		}

		// Verify v1 is still healthy after bad release rejection.
		v1Ep, err := driver.ResolveEndpoint(ctx, "art-node-1", v1.ReleaseID)
		if err != nil {
			t.Fatalf("v1 should remain healthy: %v", err)
		}
		checkResp, err := http.Get(v1Ep + "/health")
		if err != nil || checkResp.StatusCode != http.StatusOK {
			t.Fatalf("v1 healthcheck failed after bad release: err=%v resp=%v", err, checkResp)
		}
		checkResp.Body.Close()

		// Promote Release v2, stop v1, verify v1's /data persists, write v2 data.
		v2, err := driver.Start(ctx, runtime.StartSpec{
			ArtifactID: "art-node-1",
			Slug:       "node-demo",
			ReleaseID:  "rel-node-v2-" + fmt.Sprintf("%d", time.Now().UnixNano()),
			SourceDir:  srcV2,
			DataDir:    dataDir,
			AlwaysOn:   true,
			Manifest: contract.Manifest{
				Runtime:     "node",
				Start:       "node server.js",
				Healthcheck: "/health",
			},
		})
		if err != nil {
			t.Fatalf("start node v2: %v\nlogs:\n%s", err, v2.BuildLog)
		}
		_ = driver.Stop(ctx, "art-node-1", v1.ReleaseID)

		dataResp, err := http.Get(v2.Endpoint + "/data")
		if err != nil {
			t.Fatalf("GET /data v2: %v", err)
		}
		dataBytes, _ := io.ReadAll(dataResp.Body)
		dataResp.Body.Close()
		if !strings.Contains(string(dataBytes), "row-from-v1") {
			t.Fatalf("expected v1 data persisted in v2, got %q", string(dataBytes))
		}

		postV2, err := http.Post(v2.Endpoint+"/data", "text/plain", strings.NewReader("row-from-v2"))
		if err != nil || postV2.StatusCode != http.StatusOK {
			t.Fatalf("POST /data v2: err=%v resp=%v", err, postV2)
		}
		postV2.Body.Close()

		// Roll back to v1 and stop v2; both v1 and v2 rows must remain intact in /data.
		v1Back, err := driver.Start(ctx, runtime.StartSpec{
			ArtifactID: "art-node-1",
			Slug:       "node-demo",
			ReleaseID:  v1.ReleaseID,
			SourceDir:  srcV1,
			DataDir:    dataDir,
			AlwaysOn:   true,
			Manifest: contract.Manifest{
				Runtime:     "node",
				Start:       "node server.js",
				Healthcheck: "/health",
			},
		})
		if err != nil {
			t.Fatalf("rollback start v1: %v", err)
		}
		_ = driver.Stop(ctx, "art-node-1", v2.ReleaseID)

		rbDataResp, err := http.Get(v1Back.Endpoint + "/data")
		if err != nil {
			t.Fatalf("GET /data after rollback: %v", err)
		}
		rbBytes, _ := io.ReadAll(rbDataResp.Body)
		rbDataResp.Body.Close()
		if !strings.Contains(string(rbBytes), "row-from-v1") || !strings.Contains(string(rbBytes), "row-from-v2") {
			t.Fatalf("expected both v1 and v2 data preserved across rollback, got %q", string(rbBytes))
		}
		_ = driver.Stop(ctx, "art-node-1", v1.ReleaseID)
	})

	t.Run("Python dynamic Artifact egress isolation, idle auto-sleep cold-wake, and crash backoff restart", func(t *testing.T) {
		dataDir := t.TempDir()
		srcPy := t.TempDir()
		writeFiles(t, srcPy, map[string]string{
			"server.py": pythonAppPY,
		})

		relID := "rel-py-" + fmt.Sprintf("%d", time.Now().UnixNano())
		inst, err := driver.Start(ctx, runtime.StartSpec{
			ArtifactID: "art-py-1",
			Slug:       "py-demo",
			ReleaseID:  relID,
			SourceDir:  srcPy,
			DataDir:    dataDir,
			AlwaysOn:   false,
			Manifest: contract.Manifest{
				Runtime:     "python",
				Start:       "python3 server.py",
				Healthcheck: "/health",
			},
		})
		if err != nil {
			t.Fatalf("start python app: %v\nlogs:\n%s", err, inst.BuildLog)
		}

		// Read in-container PLATFORM_API_URL.
		envResp, err := http.Get(inst.Endpoint + "/env")
		if err != nil {
			t.Fatalf("GET /env: %v", err)
		}
		var pyEnv map[string]string
		_ = json.NewDecoder(envResp.Body).Decode(&pyEnv)
		envResp.Body.Close()

		// 1. Egress: PLATFORM_API_URL callback must succeed.
		fetchPlatform, err := http.Get(inst.Endpoint + "/fetch?url=" + url.QueryEscape(pyEnv["platform_api_url"]+"/sessions/inject"))
		if err != nil {
			t.Fatalf("fetch platform API: %v", err)
		}
		var platRes struct {
			OK     bool   `json:"ok"`
			Status int    `json:"status"`
			Body   string `json:"body"`
			Error  string `json:"error"`
		}
		_ = json.NewDecoder(fetchPlatform.Body).Decode(&platRes)
		fetchPlatform.Body.Close()
		if !platRes.OK || platRes.Status != 200 || !strings.Contains(platRes.Body, "platform-ok:") {
			t.Fatalf("expected PLATFORM_API_URL to succeed, got %+v", platRes)
		}

		// 2. Egress: private/host/metadata IPs must be blocked via proxy AND direct socket.
		for _, blockedURL := range []string{
			"http://169.254.169.254/latest/meta-data/",
			"http://10.0.0.1/",
			"http://192.168.1.1/",
			"http://host.docker.internal:" + forbiddenURL.Port() + "/",
			"http://127.0.0.1:" + forbiddenURL.Port() + "/",
		} {
			r, err := http.Get(inst.Endpoint + "/fetch?url=" + url.QueryEscape(blockedURL))
			if err != nil {
				t.Fatalf("probe %s failed: %v", blockedURL, err)
			}
			var res struct {
				OK     bool   `json:"ok"`
				Status int    `json:"status"`
				Error  string `json:"error"`
			}
			_ = json.NewDecoder(r.Body).Decode(&res)
			r.Body.Close()
			if res.OK {
				t.Fatalf("expected blocked egress for %s, but succeeded: %+v", blockedURL, res)
			}
		}

		// Direct raw TCP socket bypass attempts to metadata / RFC1918 must also fail (isolated --internal network).
		for _, rawTarget := range [][2]string{
			{"169.254.169.254", "80"},
			{"10.0.0.1", "80"},
		} {
			r, err := http.Get(fmt.Sprintf("%s/raw-connect?host=%s&port=%s", inst.Endpoint, rawTarget[0], rawTarget[1]))
			if err != nil {
				t.Fatalf("raw-connect probe %v: %v", rawTarget, err)
			}
			var res struct {
				Connected bool   `json:"connected"`
				Error     string `json:"error"`
			}
			_ = json.NewDecoder(r.Body).Decode(&res)
			r.Body.Close()
			if res.Connected {
				t.Fatalf("expected raw TCP connect to %v to be blocked", rawTarget)
			}
		}

		// 3. Egress: public HTTPS should succeed when internet is reachable.
		pubResp, err := http.Get(inst.Endpoint + "/fetch?url=" + url.QueryEscape("https://example.com/"))
		if err != nil {
			t.Fatalf("public HTTPS probe failed: %v", err)
		}
		var pubRes struct {
			OK     bool   `json:"ok"`
			Status int    `json:"status"`
			Error  string `json:"error"`
		}
		_ = json.NewDecoder(pubResp.Body).Decode(&pubRes)
		pubResp.Body.Close()
		if !pubRes.OK || pubRes.Status < 200 || pubRes.Status >= 400 {
			t.Fatalf("expected public HTTPS https://example.com/ to succeed, got %+v", pubRes)
		}

		// 4. Idle auto-sleep + transparent cold-wake.
		waitForCondition(t, 12*time.Second, "python container auto-sleeps", func() bool {
			st, ok := driver.Status("art-py-1", relID)
			return ok && st.State == runtime.StateSleeping
		})

		wokenEp, err := driver.ResolveEndpoint(ctx, "art-py-1", relID)
		if err != nil {
			t.Fatalf("cold-wake ResolveEndpoint failed: %v", err)
		}
		wokenResp, err := http.Get(wokenEp + "/health")
		if err != nil || wokenResp.StatusCode != http.StatusOK {
			t.Fatalf("cold-wake healthcheck failed: err=%v resp=%v", err, wokenResp)
		}
		wokenResp.Body.Close()

		// 5. Crash backoff restart: single crash recovers cleanly.
		driver.SetAlwaysOn("art-py-1", true)
		crashResp, err := http.Get(wokenEp + "/crash")
		if err == nil {
			crashResp.Body.Close()
		}
		waitForCondition(t, 15*time.Second, "python container auto-restarts after single crash", func() bool {
			st, ok := driver.Status("art-py-1", relID)
			return ok && st.State == runtime.StateRunning && st.RestartAttempts >= 1
		})

		// 6. Persistent crash loop: mark crash_on_boot in /data, trigger crash -> after 3 attempts becomes unhealthy with logs.
		if err := os.WriteFile(filepath.Join(dataDir, "crash_on_boot"), []byte("1"), 0o644); err != nil {
			t.Fatalf("write crash_on_boot: %v", err)
		}
		epBeforeLoop, err := driver.ResolveEndpoint(ctx, "art-py-1", relID)
		if err != nil {
			t.Fatalf("ResolveEndpoint before crash loop: %v", err)
		}
		if resp, err := http.Get(epBeforeLoop + "/crash"); err == nil {
			resp.Body.Close()
		}

		waitForCondition(t, 25*time.Second, "python container marked unhealthy after 3 retries", func() bool {
			st, ok := driver.Status("art-py-1", relID)
			return ok && st.State == runtime.StateUnhealthy
		})

		if _, err := driver.ResolveEndpoint(ctx, "art-py-1", relID); !errors.Is(err, runtime.ErrUnhealthy) {
			t.Fatalf("expected ErrUnhealthy after crash loop, got %v", err)
		}
		logs, err := driver.Logs(ctx, "art-py-1", relID)
		if err != nil {
			t.Fatalf("Logs: %v", err)
		}
		if !strings.Contains(logs, "PYTHON_CRASH_ON_BOOT") {
			t.Fatalf("expected crash loop runtime logs, got:\n%s", logs)
		}
	})
}
