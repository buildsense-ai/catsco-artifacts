package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

// EgressConfig configures the container egress filtering proxy and the
// dedicated PLATFORM_API_URL bridge.
type EgressConfig struct {
	// BindAddr is the listen address for both the egress proxy and platform
	// bridge listeners. Defaults to "127.0.0.1:0" (DockerBackend uses "0.0.0.0:0"
	// with local/private source-IP filtering so Linux containers can reach it
	// via host.docker.internal).
	BindAddr string

	// PlatformAPIURL is the host-reachable Artifact Platform API URL that
	// containers are explicitly permitted to call via PLATFORM_API_URL.
	PlatformAPIURL string

	// AllowedPorts overrides the public destination ports allowed through the
	// egress proxy. Defaults to {"80", "443"}.
	AllowedPorts []string

	// LookupIP optionally overrides DNS resolution (primarily for tests).
	LookupIP func(ctx context.Context, host string) ([]net.IP, error)

	// DialRaw optionally overrides the final TCP dial after IP validation
	// (primarily for tests).
	DialRaw func(ctx context.Context, network, addr string) (net.Conn, error)
}

// EgressProxy runs an HTTP/HTTPS CONNECT forward proxy that blocks all private,
// loopback, host, link-local, metadata, and reserved IPs while permitting
// public HTTP/HTTPS and the configured PLATFORM_API_URL. It also exposes a
// dedicated reverse-proxy bridge forwarding exclusively to PlatformAPIURL.
type EgressProxy struct {
	cfg            EgressConfig
	allowedPorts   map[string]struct{}
	platformTarget *url.URL
	platformAddr   string

	proxyLn   net.Listener
	proxySrv  *http.Server
	bridgeLn  net.Listener
	bridgeSrv *http.Server

	closeOnce sync.Once
}

var blockedCIDRs []*net.IPNet

func init() {
	cidrs := []string{
		"0.0.0.0/8",          // RFC1122 unspecified
		"10.0.0.0/8",         // RFC1918
		"100.64.0.0/10",      // RFC6598 CGNAT / Tailscale
		"127.0.0.0/8",        // Loopback
		"169.254.0.0/16",     // Link-local & cloud metadata (169.254.169.254)
		"172.16.0.0/12",      // RFC1918 & Docker bridges
		"192.0.0.0/24",       // IETF protocol assignments
		"192.0.2.0/24",       // TEST-NET-1
		"192.168.0.0/16",     // RFC1918
		"198.18.0.0/15",      // Benchmarking
		"198.51.100.0/24",    // TEST-NET-2
		"203.0.113.0/24",     // TEST-NET-3
		"224.0.0.0/4",        // Multicast
		"240.0.0.0/4",        // Reserved / broadcast
		"::/128",             // IPv6 unspecified
		"::1/128",            // IPv6 loopback
		"fc00::/7",           // IPv6 ULA (includes AWS IPv6 IMDS fd00:ec2::254)
		"fe80::/10",          // IPv6 link-local
		"ff00::/8",           // IPv6 multicast
		"100::/64",           // Discard-only
		"2001:db8::/32",      // Documentation
	}
	for _, raw := range cidrs {
		_, ipNet, err := net.ParseCIDR(raw)
		if err != nil {
			panic("invalid blocked CIDR " + raw + ": " + err.Error())
		}
		blockedCIDRs = append(blockedCIDRs, ipNet)
	}
}

// IsBlockedIP returns true if ip belongs to any loopback, private, host,
// link-local, cloud metadata, CGNAT, multicast, or reserved range.
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, cidr := range blockedCIDRs {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

// NewEgressProxy starts both the egress forward proxy and the dedicated
// PLATFORM_API_URL bridge listener.
func NewEgressProxy(cfg EgressConfig) (*EgressProxy, error) {
	if strings.TrimSpace(cfg.BindAddr) == "" {
		cfg.BindAddr = "127.0.0.1:0"
	}
	allowedPorts := make(map[string]struct{})
	if len(cfg.AllowedPorts) == 0 {
		allowedPorts["80"] = struct{}{}
		allowedPorts["443"] = struct{}{}
	} else {
		for _, p := range cfg.AllowedPorts {
			allowedPorts[strings.TrimSpace(p)] = struct{}{}
		}
	}

	var (
		platformTarget *url.URL
		platformAddr   string
	)
	if raw := strings.TrimSpace(cfg.PlatformAPIURL); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("invalid platform API URL %q: %w", raw, err)
		}
		platformTarget = u
		platformAddr = normalizeHostPort(u.Host, defaultPortForScheme(u.Scheme))
	}

	p := &EgressProxy{
		cfg:            cfg,
		allowedPorts:   allowedPorts,
		platformTarget: platformTarget,
		platformAddr:   platformAddr,
	}

	proxyLn, err := net.Listen("tcp", cfg.BindAddr)
	if err != nil {
		return nil, fmt.Errorf("listen egress proxy on %s: %w", cfg.BindAddr, err)
	}
	bridgeLn, err := net.Listen("tcp", cfg.BindAddr)
	if err != nil {
		_ = proxyLn.Close()
		return nil, fmt.Errorf("listen platform bridge on %s: %w", cfg.BindAddr, err)
	}

	p.proxyLn = proxyLn
	p.bridgeLn = bridgeLn
	p.proxySrv = &http.Server{
		Handler:           http.HandlerFunc(p.serveProxy),
		ReadHeaderTimeout: 15 * time.Second,
	}
	p.bridgeSrv = &http.Server{
		Handler:           http.HandlerFunc(p.servePlatformBridge),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() { _ = p.proxySrv.Serve(proxyLn) }()
	go func() { _ = p.bridgeSrv.Serve(bridgeLn) }()
	return p, nil
}

// ProxyAddr returns the TCP host:port of the forward egress proxy.
func (p *EgressProxy) ProxyAddr() string {
	return p.proxyLn.Addr().String()
}

// ProxyPort returns the numeric port of the forward egress proxy.
func (p *EgressProxy) ProxyPort() int {
	return p.proxyLn.Addr().(*net.TCPAddr).Port
}

// ProxyURL returns the http:// URL of the forward egress proxy.
func (p *EgressProxy) ProxyURL() string {
	return "http://" + p.ProxyAddr()
}

// PlatformBridgePort returns the numeric port of the dedicated PLATFORM_API_URL bridge.
func (p *EgressProxy) PlatformBridgePort() int {
	return p.bridgeLn.Addr().(*net.TCPAddr).Port
}

// PlatformBridgeURL returns the http:// URL of the dedicated PLATFORM_API_URL bridge.
func (p *EgressProxy) PlatformBridgeURL() string {
	return "http://" + p.bridgeLn.Addr().String()
}

// Close shuts down both proxy listeners cleanly.
func (p *EgressProxy) Close() error {
	var firstErr error
	p.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := p.proxySrv.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			firstErr = err
		}
		if err := p.bridgeSrv.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) && firstErr == nil {
			firstErr = err
		}
	})
	return firstErr
}

func (p *EgressProxy) servePlatformBridge(w http.ResponseWriter, r *http.Request) {
	if !isLocalOrPrivateRemote(r.RemoteAddr) {
		http.Error(w, "forbidden source", http.StatusForbidden)
		return
	}
	if p.platformTarget == nil {
		http.Error(w, "platform API URL is not configured", http.StatusServiceUnavailable)
		return
	}
	target := p.platformTarget
	resolvedPath := r.URL.Path
	if prefix := strings.TrimRight(target.Path, "/"); prefix != "" {
		if r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/") {
			cp := *target
			cp.Path = ""
			cp.RawPath = ""
			target = &cp
		} else {
			resolvedPath = prefix + r.URL.Path
		}
	}
	if !isAllowedPlatformCallbackPath(resolvedPath, r.URL.RawPath, r.RequestURI) {
		http.Error(w, "forbidden platform bridge path", http.StatusForbidden)
		return
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
		},
	}
	rp.ServeHTTP(w, r)
}

func (p *EgressProxy) serveProxy(w http.ResponseWriter, r *http.Request) {
	if !isLocalOrPrivateRemote(r.RemoteAddr) {
		http.Error(w, "forbidden proxy client", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *EgressProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	targetAddr := normalizeHostPort(r.Host, "443")
	conn, status, err := p.dialValidated(r.Context(), targetAddr, false)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		_ = conn.Close()
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	clientConn, bufRW, err := hijacker.Hijack()
	if err != nil {
		_ = conn.Close()
		return
	}

	if _, err := clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = conn.Close()
		_ = clientConn.Close()
		return
	}

	// Flush any already-buffered bytes from clientConn before streaming.
	var clientReader io.Reader = clientConn
	if bufRW.Reader.Buffered() > 0 {
		clientReader = io.MultiReader(bufRW.Reader, clientConn)
	}

	relayBidirectional(conn, conn, clientConn, clientReader)
	_ = conn.Close()
	_ = clientConn.Close()
}

func (p *EgressProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	targetURL := r.URL
	if !targetURL.IsAbs() {
		http.Error(w, "proxy request requires absolute URL", http.StatusBadRequest)
		return
	}
	if targetURL.Scheme != "http" && targetURL.Scheme != "https" {
		http.Error(w, "egress blocked: only http and https are allowed", http.StatusForbidden)
		return
	}

	targetAddr := normalizeHostPort(targetURL.Host, defaultPortForScheme(targetURL.Scheme))
	allowPlatform := isAllowedPlatformCallbackPath(targetURL.Path, targetURL.RawPath, r.RequestURI)
	resolvedAddr, status, err := p.validateDestination(r.Context(), targetAddr, allowPlatform)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}

	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return p.dialRaw(ctx, network, resolvedAddr)
		},
		DisableCompression: false,
	}
	defer transport.CloseIdleConnections()

	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	removeHopByHopHeaders(outReq.Header)

	resp, err := transport.RoundTrip(outReq)
	if err != nil {
		http.Error(w, "egress upstream error: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	removeHopByHopHeaders(resp.Header)
	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *EgressProxy) dialValidated(ctx context.Context, targetAddr string, allowPlatform bool) (net.Conn, int, error) {
	resolvedAddr, status, err := p.validateDestination(ctx, targetAddr, allowPlatform)
	if err != nil {
		return nil, status, err
	}
	conn, err := p.dialRaw(ctx, "tcp", resolvedAddr)
	if err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("egress dial failed: %w", err)
	}
	return conn, http.StatusOK, nil
}

func (p *EgressProxy) validateDestination(ctx context.Context, targetAddr string, allowPlatform bool) (string, int, error) {
	host, port, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return "", http.StatusBadRequest, fmt.Errorf("invalid destination address %q", targetAddr)
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return "", http.StatusBadRequest, errors.New("empty destination host")
	}

	// Explicit exception: PLATFORM_API_URL is allowed ONLY for strict platform session callbacks.
	if p.platformAddr != "" && strings.EqualFold(net.JoinHostPort(host, port), p.platformAddr) {
		if allowPlatform {
			return p.platformAddr, http.StatusOK, nil
		}
		return "", http.StatusForbidden, errors.New("egress blocked: only platform session callback paths are allowed")
	}

	if _, ok := p.allowedPorts[port]; !ok {
		return "", http.StatusForbidden, fmt.Errorf("egress blocked: destination port %s is not allowed", port)
	}

	// Block obvious host aliases immediately.
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		host == "host.docker.internal" || host == "gateway.docker.internal" ||
		host == "metadata.google.internal" {
		return "", http.StatusForbidden, fmt.Errorf("egress blocked: host %q is forbidden", host)
	}

	ips, err := p.lookupIP(ctx, host)
	if err != nil || len(ips) == 0 {
		return "", http.StatusBadGateway, fmt.Errorf("egress DNS lookup failed for %q: %v", host, err)
	}

	// Reject the entire request if ANY resolved IP falls into a blocked range
	// (prevents DNS rebinding / multi-record bypasses).
	for _, ip := range ips {
		if IsBlockedIP(ip) {
			return "", http.StatusForbidden, fmt.Errorf("egress blocked: destination %q resolved to forbidden IP %s", host, ip.String())
		}
	}

	return net.JoinHostPort(ips[0].String(), port), http.StatusOK, nil
}

func (p *EgressProxy) lookupIP(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	if p.cfg.LookupIP != nil {
		return p.cfg.LookupIP(ctx, host)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.IP)
	}
	return out, nil
}

func (p *EgressProxy) dialRaw(ctx context.Context, network, addr string) (net.Conn, error) {
	if p.cfg.DialRaw != nil {
		return p.cfg.DialRaw(ctx, network, addr)
	}
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return d.DialContext(ctx, network, addr)
}

func normalizeHostPort(hostport, defaultPort string) string {
	hostport = strings.TrimSpace(hostport)
	if _, _, err := net.SplitHostPort(hostport); err == nil {
		return hostport
	}
	return net.JoinHostPort(strings.Trim(hostport, "[]"), defaultPort)
}

func defaultPortForScheme(scheme string) string {
	if strings.EqualFold(scheme, "https") {
		return "443"
	}
	return "80"
}

func isLocalOrPrivateRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func removeHopByHopHeaders(h http.Header) {
	for _, key := range []string{
		"Connection",
		"Proxy-Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Te",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
	} {
		h.Del(key)
	}
}

// isAllowedPlatformCallbackPath restricts container access through the platform
// bridge strictly to:
//   - /v1/platform/{artifactID}/{token}/sessions/create
//   - /v1/platform/{artifactID}/{token}/sessions/inject
// so untrusted containers cannot reach control-plane endpoints such as
// /v1/dev/context or /v1/apps.
func isAllowedPlatformCallbackPath(resolvedPath, rawPath, requestURI string) bool {
	if strings.Contains(resolvedPath, "\\") || strings.Contains(resolvedPath, "\x00") || strings.Contains(resolvedPath, "..") {
		return false
	}
	rawCheck := strings.ToLower(rawPath + " " + requestURI)
	if strings.Contains(rawCheck, "..") || strings.Contains(rawCheck, "%2e") || strings.Contains(rawCheck, "%2f") || strings.Contains(rawCheck, "%5c") {
		return false
	}
	if !strings.HasPrefix(resolvedPath, "/") {
		return false
	}
	segs := strings.Split(strings.TrimPrefix(resolvedPath, "/"), "/")
	if len(segs) != 6 {
		return false
	}
	if segs[0] != "v1" || segs[1] != "platform" || segs[4] != "sessions" {
		return false
	}
	if segs[2] == "" || segs[2] == "." || segs[2] == ".." {
		return false
	}
	if segs[3] == "" || segs[3] == "." || segs[3] == ".." {
		return false
	}
	return segs[5] == "create" || segs[5] == "inject"
}

// relayBidirectional copies bytes in both directions between two TCP connections
// and half-closes each write side upon EOF.
func relayBidirectional(a net.Conn, aReader io.Reader, b net.Conn, bReader io.Reader) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(a, bReader)
		if tc, ok := a.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(b, aReader)
		if tc, ok := b.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}
