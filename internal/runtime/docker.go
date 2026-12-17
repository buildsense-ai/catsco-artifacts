package runtime

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	defaultDockerCPUs        = "0.5"
	defaultDockerMemoryLimit = "512m"
	defaultDockerTmpfsSize   = "128m"
	defaultDockerPidsLimit   = 128
	defaultDataQuotaBytes    = int64(1 << 30) // 1 GiB persistent /data quota
	defaultDockerBuildTime   = 5 * time.Minute
	gatewayAlias             = "catsco-gateway"
	gatewayEgressPort        = 3128
	gatewayPlatformPort      = 3129
	gatewayIngressPort       = 18080
)

// gatewayScript runs inside the lightweight shared gateway container attached
// to both the default bridge (for host.docker.internal access) and the isolated
// --internal Artifact network. Artifact containers sit ONLY on the --internal
// network and therefore cannot bypass EgressProxy to reach host/RFC1918/metadata
// IPs via raw sockets.
const gatewayScript = `
import os, socket, threading, time

EGRESS_HOST = os.environ["EGRESS_HOST"]
EGRESS_PORT = int(os.environ["EGRESS_PORT"])
PLATFORM_PORT = int(os.environ["PLATFORM_PORT"])
ALLOWED_PREFIX = os.environ.get("ALLOWED_PREFIX", "catsco-art-")

def relay(src, dst):
    try:
        while True:
            data = src.recv(32768)
            if not data:
                break
            dst.sendall(data)
    except Exception:
        pass
    finally:
        try:
            dst.shutdown(socket.SHUT_WR)
        except Exception:
            pass

def bridge_pair(c1, c2):
    t1 = threading.Thread(target=relay, args=(c1, c2), daemon=True)
    t2 = threading.Thread(target=relay, args=(c2, c1), daemon=True)
    t1.start()
    t2.start()
    t1.join()
    t2.join()
    for s in (c1, c2):
        try:
            s.close()
        except Exception:
            pass

def tcp_forward_server(listen_port, target_host, target_port):
    srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    srv.bind(("0.0.0.0", listen_port))
    srv.listen(128)
    while True:
        client, _ = srv.accept()
        threading.Thread(target=handle_tcp_forward, args=(client, target_host, target_port), daemon=True).start()

def handle_tcp_forward(client, target_host, target_port):
    try:
        upstream = socket.create_connection((target_host, target_port), timeout=10)
        upstream.settimeout(None)
    except Exception:
        client.close()
        return
    bridge_pair(client, upstream)

def ingress_connect_server(listen_port):
    srv = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    srv.bind(("0.0.0.0", listen_port))
    srv.listen(128)
    while True:
        client, _ = srv.accept()
        threading.Thread(target=handle_connect, args=(client,), daemon=True).start()

def handle_connect(client):
    try:
        buf = b""
        while b"\r\n\r\n" not in buf and len(buf) < 8192:
            chunk = client.recv(4096)
            if not chunk:
                client.close()
                return
            buf += chunk
        header_end = buf.find(b"\r\n\r\n")
        if header_end < 0:
            client.sendall(b"HTTP/1.1 400 Bad Request\r\n\r\n")
            client.close()
            return
        head = buf[:header_end].decode("utf-8", "replace")
        rest = buf[header_end + 4:]
        first = head.split("\r\n", 1)[0].split()
        if len(first) < 2 or first[0].upper() != "CONNECT":
            client.sendall(b"HTTP/1.1 405 Method Not Allowed\r\n\r\n")
            client.close()
            return
        target = first[1]
        if ":" not in target:
            client.sendall(b"HTTP/1.1 400 Bad Request\r\n\r\n")
            client.close()
            return
        host, port_str = target.rsplit(":", 1)
        if not host.startswith(ALLOWED_PREFIX):
            client.sendall(b"HTTP/1.1 403 Forbidden\r\n\r\n")
            client.close()
            return
        upstream = None
        last_err = None
        for attempt in range(3):
            try:
                upstream = socket.create_connection((host, int(port_str)), timeout=10)
                upstream.settimeout(None)
                break
            except OSError as exc:
                last_err = exc
                if attempt < 2:
                    time.sleep(0.05)
        if upstream is None:
            raise last_err
        client.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
        if rest:
            upstream.sendall(rest)
        bridge_pair(client, upstream)
    except Exception:
        try:
            client.sendall(b"HTTP/1.1 502 Bad Gateway\r\n\r\n")
        except Exception:
            pass
        try:
            client.close()
        except Exception:
            pass

threading.Thread(target=tcp_forward_server, args=(3128, EGRESS_HOST, EGRESS_PORT), daemon=True).start()
threading.Thread(target=tcp_forward_server, args=(3129, EGRESS_HOST, PLATFORM_PORT), daemon=True).start()
ingress_connect_server(18080)
`

// DockerConfig configures the V1 local Docker RuntimeDriver backend.
type DockerConfig struct {
	DockerBin      string
	NetworkPrefix  string
	GatewayImage   string
	CPUs           string
	MemoryLimit    string
	TmpfsSize      string
	PidsLimit      int
	StorageOptSize string // optional e.g. "512m" when backed by xfs+pquota
	DataQuotaBytes int64  // persistent /data directory quota in bytes (default 1 GiB)
	PlatformAPIURL string
	BuildTimeout   time.Duration

	// RunCommand optionally overrides executing the docker CLI (primarily for tests).
	RunCommand func(ctx context.Context, name string, args ...string) (string, error)
}

// DockerBackend implements Backend against a local Docker daemon using
// isolated --internal bridge networking + host-side EgressProxy enforcement.
type DockerBackend struct {
	cfg        DockerConfig
	instanceID string

	mu            sync.Mutex
	initialized   bool
	closed        bool
	gatewayName   string
	gatewayAddr   string // host loopback 127.0.0.1:<port> for ingress CONNECT tunnel
	egressProxy   *EgressProxy
	forwarders    map[string]net.Listener // containerName -> local loopback forwarder
	containers    map[string]struct{}     // tracked managed Artifact containers
	containerNets map[string]string       // containerName -> dedicated per-container --internal network
	platformPath  string
}

var _ Backend = (*DockerBackend)(nil)

// NewDockerBackend creates a lazy-initialized DockerBackend.
func NewDockerBackend(cfg DockerConfig) *DockerBackend {
	if strings.TrimSpace(cfg.DockerBin) == "" {
		cfg.DockerBin = "docker"
	}
	if strings.TrimSpace(cfg.NetworkPrefix) == "" {
		cfg.NetworkPrefix = "catsco-internal"
	}
	if strings.TrimSpace(cfg.GatewayImage) == "" {
		cfg.GatewayImage = defaultPythonImage
	}
	if strings.TrimSpace(cfg.CPUs) == "" {
		cfg.CPUs = defaultDockerCPUs
	}
	if strings.TrimSpace(cfg.MemoryLimit) == "" {
		cfg.MemoryLimit = defaultDockerMemoryLimit
	}
	if strings.TrimSpace(cfg.TmpfsSize) == "" {
		cfg.TmpfsSize = defaultDockerTmpfsSize
	}
	if cfg.PidsLimit <= 0 {
		cfg.PidsLimit = defaultDockerPidsLimit
	}
	if cfg.DataQuotaBytes <= 0 {
		cfg.DataQuotaBytes = defaultDataQuotaBytes
	}
	if cfg.BuildTimeout <= 0 {
		cfg.BuildTimeout = defaultDockerBuildTime
	}

	var platformPath string
	if raw := strings.TrimSpace(cfg.PlatformAPIURL); raw != "" {
		if u, err := url.Parse(raw); err == nil {
			platformPath = strings.TrimRight(u.Path, "/")
		}
	}

	shortID := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	return &DockerBackend{
		cfg:           cfg,
		instanceID:    shortID,
		gatewayName:   "catsco-gw-" + shortID,
		forwarders:    make(map[string]net.Listener),
		containers:    make(map[string]struct{}),
		containerNets: make(map[string]string),
		platformPath:  platformPath,
	}
}

// NewDockerDriver constructs a full V1 Docker RuntimeDriver wrapped in
// Supervisor (healthcheck gate, crash backoff restart, idle auto-sleep, and
// cold-wake request holding).
func NewDockerDriver(dockerCfg DockerConfig, supCfg SupervisorConfig) *Supervisor {
	return NewSupervisor(NewDockerBackend(dockerCfg), supCfg)
}

// CheckDockerDaemon returns nil if the local Docker daemon is reachable.
func CheckDockerDaemon(ctx context.Context, dockerBin string) error {
	if strings.TrimSpace(dockerBin) == "" {
		dockerBin = "docker"
	}
	cmd := exec.CommandContext(ctx, dockerBin, "info", "--format", "{{.ServerVersion}}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker daemon not reachable: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Build builds (or reuses a cached) Docker image for a dynamic Release.
func (d *DockerBackend) Build(ctx context.Context, spec StartSpec) (BuildResult, error) {
	imageTag := imageTagForRelease(spec.ReleaseID)

	// Reuse existing image on rollback or re-start of an immutable Release.
	if _, err := d.runDocker(ctx, "image", "inspect", imageTag); err == nil {
		return BuildResult{
			ImageID:  imageTag,
			BuildLog: fmt.Sprintf("reused cached image %s", imageTag),
		}, nil
	}

	dockerfilePath, cleanup, err := ResolveDockerfile(spec.SourceDir, spec.Manifest)
	if err != nil {
		return BuildResult{BuildLog: err.Error()}, err
	}
	defer cleanup()

	buildCtx, cancel := context.WithTimeout(ctx, d.cfg.BuildTimeout)
	defer cancel()

	out, err := d.runDocker(buildCtx, "build", "-f", dockerfilePath, "-t", imageTag, spec.SourceDir)
	if err != nil {
		return BuildResult{BuildLog: out}, fmt.Errorf("docker build failed: %w", err)
	}
	return BuildResult{
		ImageID:  imageTag,
		BuildLog: out,
	}, nil
}

// Launch starts an isolated container on its own dedicated --internal network
// (shared only with the gateway container so sibling Artifacts have zero L2/L3
// path to one another) and opens a local loopback TCP forwarder tunneled
// through the gateway container.
func (d *DockerBackend) Launch(ctx context.Context, spec StartSpec, build BuildResult) (Handle, error) {
	if err := d.ensureNetworkAndGateway(ctx, spec.PlatformAPIURL); err != nil {
		return Handle{}, err
	}

	nonce := strings.ReplaceAll(uuid.NewString(), "-", "")[:6]
	containerName := fmt.Sprintf("catsco-art-%s-%s-%s",
		sanitizeDockerToken(spec.Slug, 16),
		sanitizeDockerToken(spec.ReleaseID, 12),
		nonce,
	)
	containerNet := fmt.Sprintf("%s-%s-%s", d.cfg.NetworkPrefix, d.instanceID, nonce)

	args, err := d.buildRunArgs(containerName, containerNet, build.ImageID, spec)
	if err != nil {
		return Handle{}, err
	}

	cleanupLaunch := func() {
		bg := context.Background()
		_, _ = d.runDocker(bg, "rm", "-f", containerName)
		_, _ = d.runDocker(bg, "network", "disconnect", "-f", containerNet, d.gatewayName)
		_, _ = d.runDocker(bg, "network", "rm", containerNet)
	}

	if out, err := d.runDocker(ctx, "network", "create", "--internal", containerNet); err != nil {
		return Handle{}, fmt.Errorf("create isolated docker network %s: %w (%s)", containerNet, err, strings.TrimSpace(out))
	}
	if out, err := d.runDocker(ctx, "network", "connect", "--alias", gatewayAlias, containerNet, d.gatewayName); err != nil {
		cleanupLaunch()
		return Handle{}, fmt.Errorf("connect gateway to isolated network %s: %w (%s)", containerNet, err, strings.TrimSpace(out))
	}

	if out, err := d.runDocker(ctx, args...); err != nil {
		cleanupLaunch()
		return Handle{}, fmt.Errorf("docker run %s failed: %w (%s)", containerName, err, strings.TrimSpace(out))
	}

	port := spec.Manifest.Port
	if port <= 0 {
		port = defaultContainerPort
	}

	ln, endpoint, err := d.startLocalForwarder(containerName, port)
	if err != nil {
		cleanupLaunch()
		return Handle{}, err
	}

	d.mu.Lock()
	d.containers[containerName] = struct{}{}
	d.containerNets[containerName] = containerNet
	d.forwarders[containerName] = ln
	d.mu.Unlock()

	return Handle{
		ID:       containerName,
		Endpoint: endpoint,
	}, nil
}

// Stop stops the container and closes its local loopback forwarder.
func (d *DockerBackend) Stop(ctx context.Context, handle Handle) error {
	if handle.ID == "" {
		return nil
	}
	d.closeForwarder(handle.ID)
	_, err := d.runDocker(ctx, "stop", "-t", "5", handle.ID)
	if err != nil && isNoSuchContainer(err) {
		return nil
	}
	return err
}

// Remove force-removes the container, tears down its dedicated --internal
// network, and cleans up any remaining forwarder.
func (d *DockerBackend) Remove(ctx context.Context, handle Handle) error {
	if handle.ID == "" {
		return nil
	}
	d.closeForwarder(handle.ID)
	d.mu.Lock()
	delete(d.containers, handle.ID)
	containerNet := d.containerNets[handle.ID]
	delete(d.containerNets, handle.ID)
	gatewayName := d.gatewayName
	d.mu.Unlock()

	_, err := d.runDocker(ctx, "rm", "-f", handle.ID)
	if err != nil && isNoSuchContainer(err) {
		err = nil
	}
	if containerNet != "" {
		_, _ = d.runDocker(ctx, "network", "disconnect", "-f", containerNet, gatewayName)
		_, _ = d.runDocker(ctx, "network", "rm", containerNet)
	}
	return err
}

// Logs captures the recent stdout/stderr of the container.
func (d *DockerBackend) Logs(ctx context.Context, handle Handle) (string, error) {
	if handle.ID == "" {
		return "", nil
	}
	out, err := d.runDocker(ctx, "logs", "--tail", "500", handle.ID)
	if err != nil && isNoSuchContainer(err) {
		return "", nil
	}
	return out, err
}

// Inspect checks whether the container is currently running or has exited.
func (d *DockerBackend) Inspect(ctx context.Context, handle Handle) (ProcessState, error) {
	if handle.ID == "" {
		return ProcessState{Running: false, ExitCode: 1}, nil
	}
	out, err := d.runDocker(ctx, "inspect", "--format", "{{.State.Running}}|{{.State.ExitCode}}|{{.State.Error}}", handle.ID)
	if err != nil {
		if isNoSuchContainer(err) {
			return ProcessState{Running: false, ExitCode: 1, Error: "container removed"}, nil
		}
		return ProcessState{}, err
	}
	parts := strings.SplitN(strings.TrimSpace(out), "|", 3)
	if len(parts) < 2 {
		return ProcessState{}, fmt.Errorf("unexpected docker inspect output %q", out)
	}
	running := parts[0] == "true"
	exitCode, _ := strconv.Atoi(parts[1])
	var errMsg string
	if len(parts) == 3 {
		errMsg = strings.TrimSpace(parts[2])
	}
	return ProcessState{
		Running:  running,
		ExitCode: exitCode,
		Error:    errMsg,
	}, nil
}

// Close tears down all managed Artifact containers, their per-container
// --internal Docker networks, the shared gateway container, and the host
// EgressProxy.
func (d *DockerBackend) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	containers := make([]string, 0, len(d.containers))
	for name := range d.containers {
		containers = append(containers, name)
	}
	nets := make([]string, 0, len(d.containerNets))
	for _, netName := range d.containerNets {
		nets = append(nets, netName)
	}
	for name, ln := range d.forwarders {
		_ = ln.Close()
		delete(d.forwarders, name)
	}
	d.containers = make(map[string]struct{})
	d.containerNets = make(map[string]string)
	initDone := d.initialized
	gatewayName := d.gatewayName
	egressProxy := d.egressProxy
	d.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	for _, name := range containers {
		_, _ = d.runDocker(ctx, "rm", "-f", name)
	}
	if initDone {
		_, _ = d.runDocker(ctx, "rm", "-f", gatewayName)
	}
	for _, netName := range nets {
		_, _ = d.runDocker(ctx, "network", "rm", netName)
	}
	if egressProxy != nil {
		_ = egressProxy.Close()
	}
	return nil
}

func (d *DockerBackend) ensureNetworkAndGateway(ctx context.Context, specPlatformAPIURL string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed {
		return errors.New("docker backend is closed")
	}
	if d.initialized {
		return nil
	}

	platformURL := strings.TrimSpace(d.cfg.PlatformAPIURL)
	if platformURL == "" {
		platformURL = strings.TrimSpace(specPlatformAPIURL)
	}
	if platformURL != "" && d.platformPath == "" {
		if u, err := url.Parse(platformURL); err == nil {
			d.platformPath = strings.TrimRight(u.Path, "/")
		}
	}

	proxy, err := NewEgressProxy(EgressConfig{
		BindAddr:       "0.0.0.0:0",
		PlatformAPIURL: platformURL,
	})
	if err != nil {
		return fmt.Errorf("start egress proxy: %w", err)
	}

	cleanupOnErr := func() {
		_, _ = d.runDocker(context.Background(), "rm", "-f", d.gatewayName)
		_ = proxy.Close()
	}

	gwArgs := []string{
		"run", "-d",
		"--name", d.gatewayName,
		"--add-host", "host.docker.internal:host-gateway",
		"-p", fmt.Sprintf("127.0.0.1:0:%d", gatewayIngressPort),
		"--cpus", "0.25",
		"--memory", "128m",
		"--pids-limit", "128",
		"--label", "catsco.managed=true",
		"--label", "catsco.role=gateway",
		"-e", "EGRESS_HOST=host.docker.internal",
		"-e", fmt.Sprintf("EGRESS_PORT=%d", proxy.ProxyPort()),
		"-e", fmt.Sprintf("PLATFORM_PORT=%d", proxy.PlatformBridgePort()),
		"-e", "ALLOWED_PREFIX=catsco-art-",
		d.cfg.GatewayImage,
		"python3", "-u", "-c", gatewayScript,
	}
	if out, err := d.runDocker(ctx, gwArgs...); err != nil {
		cleanupOnErr()
		return fmt.Errorf("start egress gateway container %s: %w (%s)", d.gatewayName, err, strings.TrimSpace(out))
	}

	portOut, err := d.runDocker(ctx, "port", d.gatewayName, fmt.Sprintf("%d/tcp", gatewayIngressPort))
	if err != nil {
		cleanupOnErr()
		return fmt.Errorf("query gateway published port: %w (%s)", err, strings.TrimSpace(portOut))
	}
	gwAddr := parseDockerPortLine(portOut)
	if gwAddr == "" {
		cleanupOnErr()
		return fmt.Errorf("unexpected docker port output: %q", portOut)
	}

	// Wait briefly until the gateway Python script is listening on port 18080.
	readyDeadline := time.Now().Add(10 * time.Second)
	var dialErr error
	for time.Now().Before(readyDeadline) {
		conn, err := net.DialTimeout("tcp", gwAddr, 300*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			dialErr = nil
			break
		}
		dialErr = err
		time.Sleep(100 * time.Millisecond)
	}
	if dialErr != nil {
		gwLogs, _ := d.runDocker(context.Background(), "logs", d.gatewayName)
		cleanupOnErr()
		return fmt.Errorf("gateway %s did not become ready on %s: %v (logs: %s)", d.gatewayName, gwAddr, dialErr, strings.TrimSpace(gwLogs))
	}

	d.egressProxy = proxy
	d.gatewayAddr = gwAddr
	d.initialized = true
	return nil
}

func (d *DockerBackend) buildRunArgs(containerName, internalNet, imageID string, spec StartSpec) ([]string, error) {
	port := spec.Manifest.Port
	if port <= 0 {
		port = defaultContainerPort
	}

	if strings.TrimSpace(spec.DataDir) == "" {
		return nil, errors.New("StartSpec.DataDir is required for persistent /data mount")
	}
	absDataDir, err := filepath.Abs(spec.DataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve absolute data dir: %w", err)
	}
	if err := os.MkdirAll(absDataDir, 0o755); err != nil {
		return nil, fmt.Errorf("ensure data dir %s: %w", absDataDir, err)
	}
	// Containers run with --cap-drop ALL (no CAP_DAC_OVERRIDE), and may run as
	// UID 0 or a non-root image user (e.g. node=1000) that differs from the
	// host service UID. Ensure the per-Artifact isolated /data mount is writable
	// inside the container on Linux (including 0700 temp dirs in CI).
	if err := os.Chmod(absDataDir, 0o777); err != nil {
		return nil, fmt.Errorf("chmod data dir %s: %w", absDataDir, err)
	}
	if d.cfg.DataQuotaBytes > 0 {
		used, err := directorySizeBytes(absDataDir)
		if err != nil {
			return nil, fmt.Errorf("measure data dir %s: %w", absDataDir, err)
		}
		if used > d.cfg.DataQuotaBytes {
			return nil, fmt.Errorf("persistent /data quota exceeded (%d > %d bytes)", used, d.cfg.DataQuotaBytes)
		}
	}

	platformPath := d.platformPath
	if strings.TrimSpace(spec.PlatformAPIURL) != "" {
		if u, err := url.Parse(strings.TrimSpace(spec.PlatformAPIURL)); err == nil {
			if p := strings.TrimRight(u.Path, "/"); p != "" {
				platformPath = p
			}
		}
	}
	inContainerPlatformURL := fmt.Sprintf("http://%s:%d%s", gatewayAlias, gatewayPlatformPort, platformPath)
	inContainerProxyURL := fmt.Sprintf("http://%s:%d", gatewayAlias, gatewayEgressPort)

	args := []string{
		"run", "-d",
		"--name", containerName,
		"--network", internalNet,
		"--read-only",
		"--cpus", d.cfg.CPUs,
		"--memory", d.cfg.MemoryLimit,
		"--memory-swap", d.cfg.MemoryLimit,
		"--pids-limit", strconv.Itoa(d.cfg.PidsLimit),
		"--tmpfs", fmt.Sprintf("/tmp:rw,noexec,nosuid,size=%s", d.cfg.TmpfsSize),
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges:true",
		"--log-opt", "max-size=10m",
		"--log-opt", "max-file=2",
		"--label", "catsco.managed=true",
		"--label", "catsco.artifact_id=" + spec.ArtifactID,
		"--label", "catsco.release_id=" + spec.ReleaseID,
		"--label", "catsco.slug=" + spec.Slug,
		"-v", absDataDir + ":/data:rw",
		"-e", fmt.Sprintf("PORT=%d", port),
		"-e", "DATA_DIR=/data",
		"-e", "APP_ID=" + spec.ArtifactID,
		"-e", "PLATFORM_API_URL=" + inContainerPlatformURL,
		"-e", "HTTP_PROXY=" + inContainerProxyURL,
		"-e", "HTTPS_PROXY=" + inContainerProxyURL,
		"-e", "http_proxy=" + inContainerProxyURL,
		"-e", "https_proxy=" + inContainerProxyURL,
		"-e", fmt.Sprintf("NO_PROXY=localhost,127.0.0.1,%s", gatewayAlias),
		"-e", fmt.Sprintf("no_proxy=localhost,127.0.0.1,%s", gatewayAlias),
		"-e", "NODE_USE_ENV_PROXY=1",
		"-e", "PYTHONDONTWRITEBYTECODE=1",
	}

	if tok := strings.TrimSpace(spec.PlatformAPIToken); tok != "" {
		args = append(args, "-e", "PLATFORM_API_TOKEN="+tok)
	}
	if size := strings.TrimSpace(d.cfg.StorageOptSize); size != "" {
		args = append(args, "--storage-opt", "size="+size)
	}

	args = append(args, imageID)
	return args, nil
}

func (d *DockerBackend) startLocalForwarder(containerName string, containerPort int) (net.Listener, string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", fmt.Errorf("listen local forwarder for %s: %w", containerName, err)
	}

	d.mu.Lock()
	gwAddr := d.gatewayAddr
	d.mu.Unlock()

	target := fmt.Sprintf("%s:%d", containerName, containerPort)

	go func() {
		for {
			clientConn, err := ln.Accept()
			if err != nil {
				return
			}
			go tunnelViaGateway(clientConn, gwAddr, target)
		}
	}()

	return ln, "http://" + ln.Addr().String(), nil
}

func tunnelViaGateway(clientConn net.Conn, gatewayAddr, target string) {
	defer clientConn.Close()

	gwConn, err := net.DialTimeout("tcp", gatewayAddr, 5*time.Second)
	if err != nil {
		return
	}
	defer gwConn.Close()

	connectReq := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	if _, err := gwConn.Write([]byte(connectReq)); err != nil {
		return
	}

	br := bufio.NewReader(gwConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200") {
		return
	}
	// Consume remaining headers until blank line.
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}

	var gwReader io.Reader = gwConn
	if br.Buffered() > 0 {
		gwReader = io.MultiReader(br, gwConn)
	}

	relayBidirectional(gwConn, gwReader, clientConn, clientConn)
}

func (d *DockerBackend) closeForwarder(containerName string) {
	d.mu.Lock()
	ln, ok := d.forwarders[containerName]
	if ok {
		delete(d.forwarders, containerName)
	}
	d.mu.Unlock()
	if ok && ln != nil {
		_ = ln.Close()
	}
}

func (d *DockerBackend) runDocker(ctx context.Context, args ...string) (string, error) {
	if d.cfg.RunCommand != nil {
		return d.cfg.RunCommand(ctx, d.cfg.DockerBin, args...)
	}
	cmd := exec.CommandContext(ctx, d.cfg.DockerBin, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func directorySizeBytes(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

var nonDockerTokenRe = regexp.MustCompile(`[^a-z0-9-]+`)

func sanitizeDockerToken(raw string, maxLen int) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = nonDockerTokenRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "x"
	}
	if maxLen > 0 && len(s) > maxLen {
		s = strings.TrimRight(s[:maxLen], "-")
	}
	return s
}

func imageTagForRelease(releaseID string) string {
	return "catsco-release:" + sanitizeDockerToken(releaseID, 48)
}

func parseDockerPortLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Example: "127.0.0.1:54321"
		if strings.HasPrefix(line, "127.0.0.1:") {
			return line
		}
		if _, port, err := net.SplitHostPort(line); err == nil && port != "" {
			return "127.0.0.1:" + port
		}
	}
	return ""
}

func isNoSuchContainer(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such container") || strings.Contains(msg, "not found")
}
