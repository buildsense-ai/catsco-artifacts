package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/gitrepo"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
)

func main() {
	var (
		addr           = flag.String("addr", envOrDefault("ARTIFACT_ADDR", ":8080"), "HTTP listen address")
		domain         = flag.String("domain", envOrDefault("ARTIFACT_DOMAIN", "localhost"), "base domain for <slug>.artifact.<domain>")
		scheme         = flag.String("scheme", envOrDefault("ARTIFACT_SCHEME", "http"), "public URL scheme (http or https)")
		dataDir        = flag.String("data-dir", envOrDefault("ARTIFACT_DATA_DIR", "./data"), "data directory for SQLite DB and immutable Releases")
		dbPath         = flag.String("db-path", envOrDefault("ARTIFACT_DB_PATH", ""), "SQLite database path (default: <data-dir>/catsco-artifacts.db)")
		authMode       = flag.String("auth-mode", envOrDefault("ARTIFACT_AUTH_MODE", "dev"), "auth adapter mode: dev or http")
		authURL        = flag.String("auth-url", envOrDefault("ARTIFACT_AUTH_URL", ""), "upstream auth verify URL when auth-mode=http")
		publicBaseURL  = flag.String("public-base-url", envOrDefault("ARTIFACT_PUBLIC_BASE_URL", ""), "optional public base URL for control-plane and Git Smart HTTP URLs")
		runtimeMode    = flag.String("runtime", envOrDefault("ARTIFACT_RUNTIME", "docker"), "dynamic Artifact runtime driver: docker or none")
		idleTimeout    = flag.Duration("idle-timeout", 15*time.Minute, "idle auto-sleep window for dynamic Artifacts")
		platformAPIURL = flag.String("platform-api-url", envOrDefault("ARTIFACT_PLATFORM_API_URL", ""), "host-reachable Platform API URL exposed to containers as PLATFORM_API_URL")
	)
	flag.Parse()

	resolvedDBPath := strings.TrimSpace(*dbPath)
	if resolvedDBPath == "" {
		resolvedDBPath = filepath.Join(*dataDir, "catsco-artifacts.db")
	}

	st, err := store.OpenSQLite(resolvedDBPath)
	if err != nil {
		log.Fatalf("open sqlite store: %v", err)
	}
	defer func() { _ = st.Close() }()

	var verifier auth.Verifier
	switch strings.ToLower(strings.TrimSpace(*authMode)) {
	case "http":
		if strings.TrimSpace(*authURL) == "" {
			log.Fatal("ARTIFACT_AUTH_URL / --auth-url is required when --auth-mode=http")
		}
		verifier = auth.NewHTTPVerifier(*authURL, nil)
	case "dev":
		dev := auth.NewDevVerifier()
		dev.AddUser("dev-token", "dev-user", "Dev User")
		dev.AddUser("friend-token", "friend-user", "Friend User")
		dev.AddFriend("dev-user", "friend-user")
		verifier = dev
	default:
		log.Fatalf("unsupported --auth-mode %q (expected dev or http)", *authMode)
	}

	var driver runtime.Driver
	switch strings.ToLower(strings.TrimSpace(*runtimeMode)) {
	case "docker":
		resolvedPlatformAPI := strings.TrimSpace(*platformAPIURL)
		if resolvedPlatformAPI == "" {
			listenAddr := strings.TrimSpace(*addr)
			if strings.HasPrefix(listenAddr, ":") {
				listenAddr = "127.0.0.1" + listenAddr
			}
			resolvedPlatformAPI = "http://" + listenAddr
		}
		dockerDriver := runtime.NewDockerDriver(
			runtime.DockerConfig{PlatformAPIURL: resolvedPlatformAPI},
			runtime.SupervisorConfig{IdleTimeout: *idleTimeout},
		)
		defer func() { _ = dockerDriver.Close() }()
		driver = dockerDriver
	case "none", "":
		driver = nil
	default:
		log.Fatalf("unsupported --runtime %q (expected docker or none)", *runtimeMode)
	}

	gitMgr := gitrepo.NewManager(*dataDir)

	pipeline := release.NewPipeline(release.Config{
		Store:          st,
		DataDir:        *dataDir,
		Driver:         driver,
		Committer:      gitMgr,
		PlatformAPIURL: *platformAPIURL,
	})

	handler := server.New(server.Config{
		Store:         st,
		Auth:          verifier,
		Pipeline:      pipeline,
		Driver:        driver,
		Git:           gitMgr,
		Domain:        *domain,
		Scheme:        *scheme,
		PublicBaseURL: *publicBaseURL,
	})

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("artifact-server listening on %s (domain=*.artifact.%s, auth=%s)", *addr, *domain, *authMode)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server failed: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("graceful shutdown error: %v", err)
	}
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
