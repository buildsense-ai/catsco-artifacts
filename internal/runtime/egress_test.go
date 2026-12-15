package runtime_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
)

func TestEgressProxyBlocksPrivateAndAllowsPublicAndPlatformAPI(t *testing.T) {
	// Simulated Platform API on loopback (must be allowed ONLY as PLATFORM_API_URL).
	platformAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("platform-api-ok:" + r.URL.Path))
	}))
	t.Cleanup(platformAPI.Close)

	// Simulated forbidden host service on another loopback port (must be blocked).
	forbiddenHostSvc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("secret-host-data"))
	}))
	t.Cleanup(forbiddenHostSvc.Close)

	// Simulated "public" HTTP/HTTPS upstream reached through a custom test dialer
	// so the test is deterministic and offline-safe while exercising the real
	// CIDR validation logic against public vs. private resolved IPs.
	publicHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("public-http-ok:" + r.URL.Path))
	}))
	t.Cleanup(publicHTTP.Close)

	publicHTTPS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("public-https-ok:" + r.URL.Path))
	}))
	t.Cleanup(publicHTTPS.Close)

	publicHTTPAddr := strings.TrimPrefix(publicHTTP.URL, "http://")
	publicHTTPSAddr := strings.TrimPrefix(publicHTTPS.URL, "https://")

	proxy, err := runtime.NewEgressProxy(runtime.EgressConfig{
		PlatformAPIURL: platformAPI.URL,
		// Custom resolver maps test hostnames to specific public or private IPs.
		LookupIP: func(_ context.Context, host string) ([]net.IP, error) {
			switch host {
			case "public.example":
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			case "public-tls.example":
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			case "rebind-private.example":
				return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("10.0.0.5")}, nil
			case "metadata.internal":
				return []net.IP{net.ParseIP("169.254.169.254")}, nil
			case "localhost":
				return []net.IP{net.ParseIP("127.0.0.1")}, nil
			default:
				if ip := net.ParseIP(host); ip != nil {
					return []net.IP{ip}, nil
				}
				return nil, &net.DNSError{Err: "no such host", Name: host}
			}
		},
		// Raw dialer redirects the validated public IP 93.184.216.34 to our local test servers.
		DialRaw: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err == nil && host == "93.184.216.34" {
				if port == "80" {
					return (&net.Dialer{}).DialContext(ctx, network, publicHTTPAddr)
				}
				if port == "443" {
					return (&net.Dialer{}).DialContext(ctx, network, publicHTTPSAddr)
				}
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	})
	if err != nil {
		t.Fatalf("NewEgressProxy: %v", err)
	}
	t.Cleanup(func() { _ = proxy.Close() })

	proxyURL, err := url.Parse(proxy.ProxyURL())
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	proxiedClient := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, // matches publicHTTPS test server cert
			},
		},
	}

	t.Run("blocks loopback, RFC1918, metadata, CGNAT, and DNS returning any private IP", func(t *testing.T) {
		blockedTargets := []string{
			forbiddenHostSvc.URL + "/secret",
			"http://127.0.0.1:80/",
			"http://[::1]:80/",
			"http://localhost:80/",
			"http://10.0.0.1/",
			"http://172.16.0.1/",
			"http://192.168.1.1/",
			"http://169.254.169.254/latest/meta-data/",
			"http://100.64.0.1/",
			"http://[::ffff:127.0.0.1]:80/",
			"http://[::ffff:169.254.169.254]:80/",
			"http://metadata.internal/",
			"http://rebind-private.example/",
		}
		for _, target := range blockedTargets {
			resp, err := proxiedClient.Get(target)
			if err != nil {
				t.Fatalf("GET %s via proxy returned transport error %v (expected 403)", target, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("GET %s: expected 403 Forbidden, got %d (%s)", target, resp.StatusCode, string(body))
			}
		}
	})

	t.Run("blocks HTTPS CONNECT to private and metadata IPs", func(t *testing.T) {
		for _, target := range []string{
			"https://169.254.169.254/latest/meta-data/",
			"https://127.0.0.1:443/",
			"https://10.0.0.1:443/",
			"https://192.168.1.1:443/",
		} {
			resp, err := proxiedClient.Get(target)
			if err == nil {
				resp.Body.Close()
				t.Fatalf("HTTPS %s should have been blocked by CONNECT proxy, got status %d", target, resp.StatusCode)
			}
			if !strings.Contains(strings.ToLower(err.Error()), "forbidden") && !strings.Contains(err.Error(), "403") {
				t.Fatalf("HTTPS %s: expected proxy 403 Forbidden error, got: %v", target, err)
			}
		}
	})

	t.Run("allows public HTTP and HTTPS through proxy", func(t *testing.T) {
		resp, err := proxiedClient.Get("http://public.example/hello")
		if err != nil {
			t.Fatalf("public HTTP failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != "public-http-ok:/hello" {
			t.Fatalf("public HTTP got %d %q", resp.StatusCode, string(body))
		}

		tlsResp, err := proxiedClient.Get("https://public-tls.example/secure")
		if err != nil {
			t.Fatalf("public HTTPS failed: %v", err)
		}
		tlsBody, _ := io.ReadAll(tlsResp.Body)
		tlsResp.Body.Close()
		if tlsResp.StatusCode != http.StatusOK || string(tlsBody) != "public-https-ok:/secure" {
			t.Fatalf("public HTTPS got %d %q", tlsResp.StatusCode, string(tlsBody))
		}
	})

	t.Run("allows PLATFORM_API_URL both through egress proxy and dedicated platform bridge", func(t *testing.T) {
		// Through proxy directly
		resp, err := proxiedClient.Get(platformAPI.URL + "/v1/platform/ping")
		if err != nil {
			t.Fatalf("platform API via proxy failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != "platform-api-ok:/v1/platform/ping" {
			t.Fatalf("platform API via proxy got %d %q", resp.StatusCode, string(body))
		}

		// Through dedicated PlatformBridgeURL (used by containers on --internal network)
		bridgeResp, err := http.Get(proxy.PlatformBridgeURL() + "/v1/platform/inject")
		if err != nil {
			t.Fatalf("platform API via bridge failed: %v", err)
		}
		bridgeBody, _ := io.ReadAll(bridgeResp.Body)
		bridgeResp.Body.Close()
		if bridgeResp.StatusCode != http.StatusOK || string(bridgeBody) != "platform-api-ok:/v1/platform/inject" {
			t.Fatalf("platform API via bridge got %d %q", bridgeResp.StatusCode, string(bridgeBody))
		}
	})
}
