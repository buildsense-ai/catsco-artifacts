package runtime

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func TestGenerateDockerfile(t *testing.T) {
	t.Run("generates Node Dockerfile without npm install when package.json has no dependencies", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"demo","version":"1.0.0"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		df, err := GenerateDockerfile(dir, contract.Manifest{
			Start: "node server.js",
		})
		if err != nil {
			t.Fatalf("GenerateDockerfile: %v", err)
		}
		if !strings.Contains(df, "FROM node:22-alpine") {
			t.Fatalf("expected node base image, got:\n%s", df)
		}
		if strings.Contains(df, "npm install") {
			t.Fatalf("did not expect npm install when dependencies are empty, got:\n%s", df)
		}
		if !strings.Contains(df, `CMD ["sh","-c","node server.js"]`) {
			t.Fatalf("expected CMD for start command, got:\n%s", df)
		}
	})

	t.Run("generates Node Dockerfile with npm install when package.json declares dependencies", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"demo","dependencies":{"express":"^4.19.0"}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		df, err := GenerateDockerfile(dir, contract.Manifest{
			Runtime: "node",
			Start:   "node index.js",
			Port:    3000,
		})
		if err != nil {
			t.Fatalf("GenerateDockerfile: %v", err)
		}
		if !strings.Contains(df, "RUN npm install --omit=dev") {
			t.Fatalf("expected npm install step, got:\n%s", df)
		}
		if !strings.Contains(df, "ENV PORT=3000") || !strings.Contains(df, "EXPOSE 3000") {
			t.Fatalf("expected port 3000 configured, got:\n%s", df)
		}
	})

	t.Run("generates Python Dockerfile with pip install when requirements.txt is non-empty", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "requirements.txt"), []byte("# deps\nflask==3.0.0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		df, err := GenerateDockerfile(dir, contract.Manifest{
			Start: "python3 app.py",
			Build: "python3 -m compileall .",
		})
		if err != nil {
			t.Fatalf("GenerateDockerfile: %v", err)
		}
		if !strings.Contains(df, "FROM python:3.12-alpine") {
			t.Fatalf("expected python base image, got:\n%s", df)
		}
		if !strings.Contains(df, "RUN pip install --no-cache-dir -r requirements.txt") {
			t.Fatalf("expected pip install step, got:\n%s", df)
		}
		if !strings.Contains(df, "RUN python3 -m compileall .") {
			t.Fatalf("expected custom build step, got:\n%s", df)
		}
	})

	t.Run("honors user-provided Dockerfile directly without generating a temp file", func(t *testing.T) {
		dir := t.TempDir()
		userDF := filepath.Join(dir, "Dockerfile")
		if err := os.WriteFile(userDF, []byte("FROM alpine:3.20\nCMD [\"echo\",\"ok\"]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gotPath, cleanup, err := ResolveDockerfile(dir, contract.Manifest{Start: "echo ok"})
		if err != nil {
			t.Fatalf("ResolveDockerfile: %v", err)
		}
		defer cleanup()
		if gotPath != userDF {
			t.Fatalf("expected user Dockerfile %q, got %q", userDF, gotPath)
		}
	})
}

func TestDockerBuildRunArgsIncludesCapsEnvAndDataMount(t *testing.T) {
	b := NewDockerBackend(DockerConfig{
		CPUs:           "0.5",
		MemoryLimit:    "512m",
		TmpfsSize:      "128m",
		PidsLimit:      128,
		PlatformAPIURL: "http://127.0.0.1:8080/v1/platform",
	})
	dataDir := t.TempDir()
	args, err := b.buildRunArgs(
		"catsco-art-demo-rel1",
		"catsco-internal-test",
		"catsco-release:rel1",
		StartSpec{
			ArtifactID: "art_123",
			Slug:       "demo",
			ReleaseID:  "rel_1",
			DataDir:    dataDir,
			Manifest:   contract.Manifest{Start: "node app.js", Port: 8080},
		},
	)
	if err != nil {
		t.Fatalf("buildRunArgs: %v", err)
	}

	absData, _ := filepath.Abs(dataDir)
	requiredPairs := [][2]string{
		{"--network", "catsco-internal-test"},
		{"--cpus", "0.5"},
		{"--memory", "512m"},
		{"--memory-swap", "512m"},
		{"--pids-limit", "128"},
		{"--tmpfs", "/tmp:rw,noexec,nosuid,size=128m"},
		{"--cap-drop", "ALL"},
		{"--security-opt", "no-new-privileges:true"},
		{"-v", absData + ":/data:rw"},
		{"-e", "PORT=8080"},
		{"-e", "DATA_DIR=/data"},
		{"-e", "APP_ID=art_123"},
		{"-e", "PLATFORM_API_URL=http://catsco-gateway:3129/v1/platform"},
		{"-e", "HTTP_PROXY=http://catsco-gateway:3128"},
		{"-e", "HTTPS_PROXY=http://catsco-gateway:3128"},
	}

	for _, pair := range requiredPairs {
		found := false
		for i := 0; i < len(args)-1; i++ {
			if args[i] == pair[0] && args[i+1] == pair[1] {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected docker run args to contain %q %q; got args: %v", pair[0], pair[1], args)
		}
	}
	if !slices.Contains(args, "catsco-release:rel1") {
		t.Fatalf("expected image tag in args: %v", args)
	}
}

func TestDockerBuildRunArgsHonorsPerArtifactPlatformURLAndToken(t *testing.T) {
	b := NewDockerBackend(DockerConfig{
		PlatformAPIURL: "http://127.0.0.1:8080",
	})
	dataDir := t.TempDir()
	args, err := b.buildRunArgs(
		"catsco-art-demo-rel2",
		"catsco-internal-test",
		"catsco-release:rel2",
		StartSpec{
			ArtifactID:       "art_123",
			Slug:             "demo",
			ReleaseID:        "rel_2",
			DataDir:          dataDir,
			Manifest:         contract.Manifest{Start: "node app.js", Port: 8080},
			PlatformAPIURL:   "http://127.0.0.1:8080/v1/platform/art_123/deadbeef",
			PlatformAPIToken: "art_123.deadbeef",
		},
	)
	if err != nil {
		t.Fatalf("buildRunArgs: %v", err)
	}
	if !slices.Contains(args, "PLATFORM_API_URL=http://catsco-gateway:3129/v1/platform/art_123/deadbeef") {
		t.Fatalf("expected per-artifact PLATFORM_API_URL in args: %v", args)
	}
	if !slices.Contains(args, "PLATFORM_API_TOKEN=art_123.deadbeef") {
		t.Fatalf("expected PLATFORM_API_TOKEN in args: %v", args)
	}
}

func TestLocalForwarderTunnelsHTTPThroughConnectGateway(t *testing.T) {
	// Simulated Artifact HTTP server sitting behind the gateway.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("tunneled:" + r.URL.Path))
	}))
	t.Cleanup(upstream.Close)
	upstreamAddr := strings.TrimPrefix(upstream.URL, "http://")

	// Simulated gateway CONNECT listener matching gatewayScript behavior.
	gwLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock gateway: %v", err)
	}
	t.Cleanup(func() { _ = gwLn.Close() })

	go func() {
		for {
			c, err := gwLn.Accept()
			if err != nil {
				return
			}
			go func(client net.Conn) {
				defer client.Close()
				br := bufio.NewReader(client)
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				for {
					hdr, err := br.ReadString('\n')
					if err != nil || hdr == "\r\n" || hdr == "\n" {
						break
					}
				}
				if !strings.HasPrefix(line, "CONNECT catsco-art-demo:8080 ") {
					_, _ = client.Write([]byte("HTTP/1.1 403 Forbidden\r\n\r\n"))
					return
				}
				up, err := net.Dial("tcp", upstreamAddr)
				if err != nil {
					_, _ = client.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
					return
				}
				defer up.Close()
				_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
				done := make(chan struct{})
				go func() {
					_, _ = io.Copy(up, br)
					close(done)
				}()
				_, _ = io.Copy(client, up)
				<-done
			}(c)
		}
	}()

	b := NewDockerBackend(DockerConfig{})
	b.gatewayAddr = gwLn.Addr().String()

	ln, endpoint, err := b.startLocalForwarder("catsco-art-demo", 8080)
	if err != nil {
		t.Fatalf("startLocalForwarder: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	resp, err := http.Get(fmt.Sprintf("%s/hello-world", endpoint))
	if err != nil {
		t.Fatalf("GET via local forwarder: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "tunneled:/hello-world" {
		t.Fatalf("expected 200 tunneled:/hello-world, got %d %q", resp.StatusCode, string(body))
	}
}
