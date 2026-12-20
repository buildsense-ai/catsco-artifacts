package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
	"github.com/buildsense-ai/catsco-artifacts/internal/chathub"
	"github.com/buildsense-ai/catsco-artifacts/internal/gitrepo"
	"github.com/buildsense-ai/catsco-artifacts/internal/grants"
	"github.com/buildsense-ai/catsco-artifacts/internal/release"
	"github.com/buildsense-ai/catsco-artifacts/internal/runtime"
	"github.com/buildsense-ai/catsco-artifacts/internal/scheduler"
	"github.com/buildsense-ai/catsco-artifacts/internal/server"
	"github.com/buildsense-ai/catsco-artifacts/internal/store"
)

func main() {
	defaultUIBridgeEnabled, defaultUIBridgeAllowedOrigins := uiBridgeEnvDefaults()
	var (
		addr            = flag.String("addr", envOrDefault("ARTIFACT_ADDR", ":8080"), "HTTP listen address")
		domain          = flag.String("domain", envOrDefault("ARTIFACT_DOMAIN", "localhost"), "base domain for <slug>.artifact.<domain>")
		appDomain       = flag.String("app-domain", envOrDefault("ARTIFACT_APP_DOMAIN", ""), "independent hosted Artifact domain suffix (e.g. app.catsco.fun -> <slug>.app.catsco.fun)")
		scheme          = flag.String("scheme", envOrDefault("ARTIFACT_SCHEME", "http"), "public URL scheme (http or https)")
		dataDir         = flag.String("data-dir", envOrDefault("ARTIFACT_DATA_DIR", "./data"), "data directory for SQLite DB and immutable Releases")
		dbPath          = flag.String("db-path", envOrDefault("ARTIFACT_DB_PATH", ""), "SQLite database path (default: <data-dir>/catsco-artifacts.db)")
		authMode         = flag.String("auth-mode", envOrDefault("ARTIFACT_AUTH_MODE", "dev"), "auth adapter mode: dev or http")
		authURL          = flag.String("auth-url", envOrDefault("ARTIFACT_AUTH_URL", ""), "upstream auth verify URL when auth-mode=http")
		authVerifySecret = flag.String("auth-verify-secret", envOrDefault("ARTIFACT_AUTH_VERIFY_SECRET", ""), "optional shared secret sent as X-Internal-Secret to --auth-url")
		chathubMode     = flag.String("chathub-mode", envOrDefault("ARTIFACT_CHATHUB_MODE", "dev"), "ChatHub adapter mode: dev or http")
		chathubURL      = flag.String("chathub-url", envOrDefault("ARTIFACT_CHATHUB_URL", ""), "upstream CatsCompany ChatHub base URL when chathub-mode=http")
		grantURL        = flag.String("grant-url", envOrDefault("ARTIFACT_GRANT_URL", ""), "CatsCompany Session Grant authorization URL returned in grant_required responses")
		grantKey        = flag.String("grant-key", envOrDefault("ARTIFACT_GRANT_KEY", ""), "AES-256-GCM encryption key material for Session Grants at rest")
		platformSecret  = flag.String("platform-secret", envOrDefault("ARTIFACT_PLATFORM_SECRET", ""), "HMAC secret for per-Artifact PLATFORM_API_URL authentication")
		publicBaseURL   = flag.String("public-base-url", envOrDefault("ARTIFACT_PUBLIC_BASE_URL", ""), "optional public base URL for control-plane and Git Smart HTTP URLs")
		handoffSecret   = flag.String("handoff-secret", envOrDefault("ARTIFACT_HANDOFF_SECRET", ""), "shared HMAC secret for cross-domain handoff_code SSO and catsco_app_session cookies")
		handoffURL      = flag.String("handoff-url", envOrDefault("ARTIFACT_HANDOFF_URL", ""), "optional main-site handoff URL for unauthenticated private/friends browser visits")
		cliDownloadsDir = flag.String("cli-downloads-dir", envOrDefault("ARTIFACT_CLI_DOWNLOADS_DIR", ""), "optional directory of platform artifact-cli binaries served read-only at GET /dl/{filename}")
		runtimeMode      = flag.String("runtime", envOrDefault("ARTIFACT_RUNTIME", "docker"), "dynamic Artifact runtime driver: docker or none")
		dockerStorageOpt = flag.String("docker-storage-opt", envOrDefault("ARTIFACT_DOCKER_STORAGE_OPT", ""), "optional Docker --storage-opt size cap (e.g. 512m on xfs+pquota)")
		dataQuotaBytes   = flag.Int64("data-quota-bytes", envInt64OrDefault("ARTIFACT_DATA_QUOTA_BYTES", 1<<30), "persistent /data volume quota per Artifact in bytes (default 1 GiB)")
		idleTimeout      = flag.Duration("idle-timeout", 15*time.Minute, "idle auto-sleep window for dynamic Artifacts")
		platformAPIURL         = flag.String("platform-api-url", envOrDefault("ARTIFACT_PLATFORM_API_URL", ""), "host-reachable Platform API URL exposed to containers as PLATFORM_API_URL")
		enableScheduler        = flag.Bool("enable-scheduler", envBoolOrDefault("ARTIFACT_ENABLE_SCHEDULER", true), "enable Cron scheduler for artifact.json schedules[]")
		uiBridgeEnabled        = flag.Bool("ui-bridge-enabled", defaultUIBridgeEnabled, "enable edge-gateway /__artifact/ui-bridge.js hosting and HTML auto-injection (remains disabled when --ui-bridge-allowed-origins is empty)")
		uiBridgeAllowedOrigins = flag.String("ui-bridge-allowed-origins", defaultUIBridgeAllowedOrigins, "comma-separated exact http(s)://host[:port] host origins allowed to connect to UI Bridge")
	)
	flag.Parse()

	validatedCfg, err := validateStartupConfig(startupConfig{
		AuthMode:               *authMode,
		AppDomain:              *appDomain,
		HandoffSecret:          *handoffSecret,
		HandoffURL:             *handoffURL,
		UIBridgeAllowedOrigins: *uiBridgeAllowedOrigins,
	})
	if err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}
	parsedUIBridgeOrigins := validatedCfg.UIBridgeAllowedOrigins

	resolvedDBPath := strings.TrimSpace(*dbPath)
	if resolvedDBPath == "" {
		resolvedDBPath = filepath.Join(*dataDir, "catsco-artifacts.db")
	}

	st, err := store.OpenSQLiteWithOptions(resolvedDBPath, store.Options{
		EncryptionKey: strings.TrimSpace(*grantKey),
	})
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
		httpVerifier := auth.NewHTTPVerifier(*authURL, nil)
		httpVerifier.InternalSecret = strings.TrimSpace(*authVerifySecret)
		verifier = httpVerifier
	case "dev":
		dev := auth.NewDevVerifier()
		dev.AddUser("alice-token", "alice", "Alice")
		dev.AddUser("bob-token", "bob", "Bob")
		dev.AddUser("charlie-token", "charlie", "Charlie")
		dev.AddFriend("alice", "bob")
		dev.AddFriend("bob", "alice")
		dev.AddUser("dev-token", "dev-user", "Dev User")
		dev.AddUser("friend-token", "friend-user", "Friend User")
		dev.AddFriend("dev-user", "friend-user")
		dev.AddFriend("friend-user", "dev-user")
		verifier = dev
	default:
		log.Fatalf("unsupported --auth-mode %q (expected dev or http)", *authMode)
	}

	var (
		hubClient chathub.Client
		devInbox  *chathub.DevInboxClient
	)
	switch strings.ToLower(strings.TrimSpace(*chathubMode)) {
	case "http":
		if strings.TrimSpace(*chathubURL) == "" {
			log.Fatal("ARTIFACT_CHATHUB_URL / --chathub-url is required when --chathub-mode=http")
		}
		hubClient = chathub.NewHTTPClient(*chathubURL, nil)
	case "dev":
		devInbox = chathub.NewDevInboxClient()
		hubClient = devInbox
	default:
		log.Fatalf("unsupported --chathub-mode %q (expected dev or http)", *chathubMode)
	}

	resolvedPlatformSecret := strings.TrimSpace(*platformSecret)
	if resolvedPlatformSecret == "" {
		resolvedPlatformSecret = strings.TrimSpace(*grantKey)
	}
	resolvedGrantURL := grants.ResolveGrantBaseURL(*grantURL, *chathubMode, *publicBaseURL, *addr, *scheme)
	grantSvc := grants.NewService(grants.Config{
		Store:          st,
		ChatHub:        hubClient,
		GrantBaseURL:   resolvedGrantURL,
		PlatformSecret: resolvedPlatformSecret,
	})

	resolvedPlatformAPI := strings.TrimSpace(*platformAPIURL)
	if resolvedPlatformAPI == "" {
		listenAddr := strings.TrimSpace(*addr)
		if strings.HasPrefix(listenAddr, ":") {
			listenAddr = "127.0.0.1" + listenAddr
		}
		resolvedPlatformAPI = "http://" + listenAddr
	}

	var driver runtime.Driver
	switch strings.ToLower(strings.TrimSpace(*runtimeMode)) {
	case "docker":
		dockerDriver := runtime.NewDockerDriver(
			runtime.DockerConfig{
				PlatformAPIURL: resolvedPlatformAPI,
				StorageOptSize: strings.TrimSpace(*dockerStorageOpt),
				DataQuotaBytes: *dataQuotaBytes,
			},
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
		DataQuotaBytes: *dataQuotaBytes,
		PlatformAPIURL: resolvedPlatformAPI,
		PlatformURLBuilder: func(artifactID string) (string, string) {
			return grantSvc.PlatformURLForArtifact(resolvedPlatformAPI, artifactID), grantSvc.PlatformToken(artifactID)
		},
	})

	derivedPublicPort := deriveListenPublicPort(*scheme, *publicBaseURL, *addr)

	handler := server.New(server.Config{
		Store:         st,
		Auth:          verifier,
		Pipeline:      pipeline,
		Driver:        driver,
		Git:           gitMgr,
		Grants:        grantSvc,
		DevInbox:      devInbox,
		Domain:        *domain,
		AppDomain:     *appDomain,
		Scheme:        *scheme,
		PublicPort:    derivedPublicPort,
		PublicBaseURL: *publicBaseURL,
		HandoffSecret:          *handoffSecret,
		HandoffURL:             *handoffURL,
		CLIDownloadsDir:        *cliDownloadsDir,
		UIBridgeEnabled:        *uiBridgeEnabled,
		UIBridgeAllowedOrigins: parsedUIBridgeOrigins,
	})

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *enableScheduler && driver != nil {
		sched := scheduler.New(scheduler.Config{
			Store:  st,
			Driver: driver,
			Logger: log.Default(),
		})
		go sched.Run(ctx)
	}

	go func() {
		appHostPattern := "*.artifact." + *domain
		if strings.TrimSpace(*appDomain) != "" {
			appHostPattern = "*." + strings.Trim(strings.TrimSpace(*appDomain), ".")
		}
		uiBridgeActive := *uiBridgeEnabled && len(parsedUIBridgeOrigins) > 0
		log.Printf("artifact-server listening on %s (apps=%s, auth=%s, chathub=%s, ui_bridge=%t)", *addr, appHostPattern, *authMode, *chathubMode, uiBridgeActive)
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

type startupConfig struct {
	AuthMode               string
	AppDomain              string
	HandoffSecret          string
	HandoffURL             string
	UIBridgeAllowedOrigins string
}

type validatedStartupConfig struct {
	UIBridgeAllowedOrigins []string
}

func uiBridgeEnvDefaults() (enabled bool, allowedOrigins string) {
	return envBoolOrDefault("ARTIFACT_UI_BRIDGE_ENABLED", true),
		envOrDefault("ARTIFACT_UI_BRIDGE_ALLOWED_ORIGINS", "")
}

// deriveListenPublicPort inherits the local listen port ONLY for plain HTTP
// local/dev deployments when --public-base-url is omitted. Under --scheme=https
// the server always sits behind a TLS reverse proxy, so leaking an internal
// listen port such as :8080 into https:// Artifact URLs would break links.
func deriveListenPublicPort(scheme, publicBaseURL, listenAddr string) string {
	if strings.TrimSpace(publicBaseURL) != "" {
		return ""
	}
	if !strings.EqualFold(strings.TrimSpace(scheme), "http") {
		return ""
	}
	_, port, err := net.SplitHostPort(strings.TrimSpace(listenAddr))
	if err != nil {
		return ""
	}
	return port
}

func validateStartupConfig(cfg startupConfig) (validatedStartupConfig, error) {
	if strings.TrimSpace(cfg.HandoffSecret) == "" {
		hasHandoffURL := strings.TrimSpace(cfg.HandoffURL) != ""
		isHTTPWithAppDomain := strings.EqualFold(strings.TrimSpace(cfg.AuthMode), "http") && strings.TrimSpace(cfg.AppDomain) != ""
		if hasHandoffURL || isHTTPWithAppDomain {
			return validatedStartupConfig{}, errors.New("ARTIFACT_HANDOFF_SECRET / --handoff-secret is required when --handoff-url is set or when --auth-mode=http with --app-domain")
		}
	}
	parsedOrigins, err := server.ParseUIBridgeAllowedOrigins(cfg.UIBridgeAllowedOrigins)
	if err != nil {
		return validatedStartupConfig{}, err
	}
	return validatedStartupConfig{
		UIBridgeAllowedOrigins: parsedOrigins,
	}, nil
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBoolOrDefault(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func envInt64OrDefault(key string, fallback int64) int64 {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return fallback
	}
	return n
}
