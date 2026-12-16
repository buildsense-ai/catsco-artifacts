package runtime_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func TestGenerateDockerfile(t *testing.T) {
	t.Run("generates Node Dockerfile without npm install when package.json has no dependencies", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"demo","version":"1.0.0"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		df, err := runtime.GenerateDockerfile(dir, contract.Manifest{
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
		df, err := runtime.GenerateDockerfile(dir, contract.Manifest{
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
		df, err := runtime.GenerateDockerfile(dir, contract.Manifest{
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
		gotPath, cleanup, err := runtime.ResolveDockerfile(dir, contract.Manifest{Start: "echo ok"})
		if err != nil {
			t.Fatalf("ResolveDockerfile: %v", err)
		}
		defer cleanup()
		if gotPath != userDF {
			t.Fatalf("expected user Dockerfile %q, got %q", userDF, gotPath)
		}
	})
}

// startMockConnectGateway spins up a local TCP listener implementing the same
// HTTP CONNECT protocol used by DockerBackend's shared gateway container.
func startMockConnectGateway(t *testing.T, upstreamAddr string) string {
	t.Helper()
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
				if !strings.HasPrefix(line, "CONNECT catsco-art-") {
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

	return gwLn.Addr().String()
}

func TestDockerBackendLaunchAppliesIsolationCapsAndTunnelsThroughGateway(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("tunneled:" + r.URL.Path))
	}))
	t.Cleanup(upstream.Close)
	upstreamAddr := strings.TrimPrefix(upstream.URL, "http://")
	gwAddr := startMockConnectGateway(t, upstreamAddr)

	var (
		mu       sync.Mutex
		commands [][]string
	)
	fakeDocker := func(_ context.Context, _ string, args ...string) (string, error) {
		cp := append([]string(nil), args...)
		mu.Lock()
		commands = append(commands, cp)
		mu.Unlock()
		if len(args) >= 1 && args[0] == "port" {
			return gwAddr + "\n", nil
		}
		return "ok\n", nil
	}

	b := runtime.NewDockerBackend(runtime.DockerConfig{
		CPUs:           "0.5",
		MemoryLimit:    "512m",
		TmpfsSize:      "128m",
		PidsLimit:      128,
		StorageOptSize: "512m",
		PlatformAPIURL: "http://127.0.0.1:8080",
		RunCommand:     fakeDocker,
	})
	t.Cleanup(func() { _ = b.Close() })

	dataDir := t.TempDir()
	handle, err := b.Launch(context.Background(), runtime.StartSpec{
		ArtifactID:       "art_123",
		Slug:             "demo",
		ReleaseID:        "rel_2",
		DataDir:          dataDir,
		Manifest:         contract.Manifest{Start: "node app.js", Port: 8080},
		PlatformAPIURL:   "http://127.0.0.1:8080/v1/platform/art_123/deadbeef",
		PlatformAPIToken: "art_123.deadbeef",
	}, runtime.BuildResult{ImageID: "catsco-release:rel-2"})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}

	// Verify HTTP request flows through the real local forwarder -> CONNECT gateway -> upstream.
	resp, err := http.Get(fmt.Sprintf("%s/hello-world", handle.Endpoint))
	if err != nil {
		t.Fatalf("GET via launched handle endpoint: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "tunneled:/hello-world" {
		t.Fatalf("expected 200 tunneled:/hello-world, got %d %q", resp.StatusCode, string(body))
	}

	mu.Lock()
	recorded := append([][]string(nil), commands...)
	mu.Unlock()

	// 1. Network creation must isolate each Artifact container on its own dedicated
	//    --internal bridge network connected only to the gateway container.
	var netCreateArgs []string
	var artRunArgs []string
	for _, cmd := range recorded {
		if len(cmd) >= 2 && cmd[0] == "network" && cmd[1] == "create" {
			netCreateArgs = cmd
		}
		if len(cmd) >= 2 && cmd[0] == "run" && slices.Contains(cmd, "catsco-release:rel-2") {
			artRunArgs = cmd
		}
	}
	if len(netCreateArgs) == 0 {
		t.Fatalf("expected docker network create command, got %v", recorded)
	}
	if !slices.Contains(netCreateArgs, "--internal") {
		t.Fatalf("expected --internal on docker network create, got %v", netCreateArgs)
	}
	createdNet := netCreateArgs[len(netCreateArgs)-1]
	assertFlagPair(t, artRunArgs, "--network", createdNet)

	// 2. Artifact container run args must enforce read-only rootfs, CPU/mem/PID/tmpfs/storage caps,
	//    persistent /data bind mount, and per-Artifact PLATFORM_API_URL + token.
	if len(artRunArgs) == 0 {
		t.Fatalf("expected docker run command for artifact container, got %v", recorded)
	}
	if !slices.Contains(artRunArgs, "--read-only") {
		t.Fatalf("expected --read-only rootfs cap in docker run args: %v", artRunArgs)
	}
	absData, _ := filepath.Abs(dataDir)
	for _, pair := range [][2]string{
		{"--cpus", "0.5"},
		{"--memory", "512m"},
		{"--memory-swap", "512m"},
		{"--pids-limit", "128"},
		{"--tmpfs", "/tmp:rw,noexec,nosuid,size=128m"},
		{"--storage-opt", "size=512m"},
		{"--cap-drop", "ALL"},
		{"--security-opt", "no-new-privileges:true"},
		{"-v", absData + ":/data:rw"},
		{"-e", "PORT=8080"},
		{"-e", "DATA_DIR=/data"},
		{"-e", "APP_ID=art_123"},
		{"-e", "PLATFORM_API_URL=http://catsco-gateway:3129/v1/platform/art_123/deadbeef"},
		{"-e", "PLATFORM_API_TOKEN=art_123.deadbeef"},
		{"-e", "HTTP_PROXY=http://catsco-gateway:3128"},
		{"-e", "HTTPS_PROXY=http://catsco-gateway:3128"},
	} {
		assertFlagPair(t, artRunArgs, pair[0], pair[1])
	}
}

func TestDockerBackendEnforcesDataQuotaBytes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)
	gwAddr := startMockConnectGateway(t, strings.TrimPrefix(upstream.URL, "http://"))

	b := runtime.NewDockerBackend(runtime.DockerConfig{
		DataQuotaBytes: 64,
		RunCommand: func(_ context.Context, _ string, args ...string) (string, error) {
			if len(args) >= 1 && args[0] == "port" {
				return gwAddr + "\n", nil
			}
			return "ok\n", nil
		},
	})
	t.Cleanup(func() { _ = b.Close() })

	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "big.bin"), make([]byte, 128), 0o644); err != nil {
		t.Fatalf("write oversized data file: %v", err)
	}

	_, err := b.Launch(context.Background(), runtime.StartSpec{
		ArtifactID: "art_quota",
		Slug:       "quota-demo",
		ReleaseID:  "rel_1",
		DataDir:    dataDir,
		Manifest:   contract.Manifest{Start: "node app.js", Port: 8080},
	}, runtime.BuildResult{ImageID: "catsco-release:rel-1"})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "quota") {
		t.Fatalf("expected data quota error when /data exceeds DataQuotaBytes, got %v", err)
	}
}

func assertFlagPair(t *testing.T, args []string, flag, value string) {
	t.Helper()
	for i := 0; i < len(args)-1; i++ {
		if args[i] == flag && args[i+1] == value {
			return
		}
	}
	t.Fatalf("expected args to contain %q %q; got %v", flag, value, args)
}
