package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestValidateStartupConfigHandoffSecret(t *testing.T) {
	tests := []struct {
		name    string
		cfg     startupConfig
		wantErr bool
	}{
		{
			name: "fails when handoff-url is set without handoff-secret",
			cfg: startupConfig{
				AuthMode:   "dev",
				HandoffURL: "https://app.catsco.cc/auth/artifact-handoff",
			},
			wantErr: true,
		},
		{
			name: "fails when auth-mode=http and app-domain is set without handoff-secret",
			cfg: startupConfig{
				AuthMode:  "http",
				AppDomain: "app.catsco.fun",
			},
			wantErr: true,
		},
		{
			name: "fails when handoff-secret is whitespace only",
			cfg: startupConfig{
				AuthMode:      "HTTP",
				AppDomain:     "app.catsco.fun",
				HandoffSecret: "   ",
			},
			wantErr: true,
		},
		{
			name: "allows empty handoff-secret in dev mode with app-domain when handoff-url is empty",
			cfg: startupConfig{
				AuthMode:  "dev",
				AppDomain: "app.catsco.fun",
			},
			wantErr: false,
		},
		{
			name: "allows empty handoff-secret in http mode when app-domain and handoff-url are both empty",
			cfg: startupConfig{
				AuthMode: "http",
			},
			wantErr: false,
		},
		{
			name: "succeeds when handoff-secret is provided with http auth, app-domain, and handoff-url",
			cfg: startupConfig{
				AuthMode:      "http",
				AppDomain:     "app.catsco.fun",
				HandoffURL:    "https://app.catsco.cc/auth/artifact-handoff",
				HandoffSecret: "shared-production-secret",
			},
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateStartupConfig(tc.cfg)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if !strings.Contains(err.Error(), "handoff-secret") {
					t.Fatalf("expected error to mention handoff-secret, got %q", err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestDeriveListenPublicPort(t *testing.T) {
	if got := deriveListenPublicPort("https", "", "10.0.0.11:8080"); got != "" {
		t.Fatalf("https behind proxy must not leak listen port, got %q", got)
	}
	if got := deriveListenPublicPort("http", "", "127.0.0.1:18080"); got != "18080" {
		t.Fatalf("http local dev should inherit listen port, got %q", got)
	}
	if got := deriveListenPublicPort("http", "http://localhost:9000", "127.0.0.1:18080"); got != "" {
		t.Fatalf("explicit publicBaseURL should suppress listen port derivation, got %q", got)
	}
}

func TestValidateStartupConfigUIBridge(t *testing.T) {
	t.Run("accepts empty allowed origins", func(t *testing.T) {
		validated, err := validateStartupConfig(startupConfig{
			AuthMode:               "dev",
			UIBridgeAllowedOrigins: "",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(validated.UIBridgeAllowedOrigins) != 0 {
			t.Fatalf("expected empty parsed origins, got %v", validated.UIBridgeAllowedOrigins)
		}
	})

	t.Run("accepts and returns normalized comma-separated origins", func(t *testing.T) {
		validated, err := validateStartupConfig(startupConfig{
			AuthMode:               "dev",
			UIBridgeAllowedOrigins: "HTTPS://App.Example.com:443, http://localhost:3000, https://app.example.com",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"https://app.example.com", "http://localhost:3000"}
		if !reflect.DeepEqual(validated.UIBridgeAllowedOrigins, want) {
			t.Fatalf("parsed origins = %v, want %v", validated.UIBridgeAllowedOrigins, want)
		}
	})

	t.Run("rejects wildcard or malformed origins", func(t *testing.T) {
		for _, bad := range []string{"*", "https://*.example.com", "https://app.example.com/sub"} {
			_, err := validateStartupConfig(startupConfig{
				AuthMode:               "dev",
				UIBridgeAllowedOrigins: bad,
			})
			if err == nil {
				t.Fatalf("expected error for %q, got nil", bad)
			}
			if !strings.Contains(strings.ToLower(err.Error()), "ui bridge") {
				t.Fatalf("expected error to mention UI Bridge, got %q", err.Error())
			}
		}
	})
}

func TestUIBridgeEnvDefaults(t *testing.T) {
	t.Run("defaults enabled=true and empty origins when unset", func(t *testing.T) {
		t.Setenv("ARTIFACT_UI_BRIDGE_ENABLED", "")
		t.Setenv("ARTIFACT_UI_BRIDGE_ALLOWED_ORIGINS", "")
		enabled, origins := uiBridgeEnvDefaults()
		if !enabled || origins != "" {
			t.Fatalf("got (%t, %q), want (true, \"\")", enabled, origins)
		}
	})

	t.Run("reads ARTIFACT_UI_BRIDGE_* env vars", func(t *testing.T) {
		t.Setenv("ARTIFACT_UI_BRIDGE_ENABLED", "false")
		t.Setenv("ARTIFACT_UI_BRIDGE_ALLOWED_ORIGINS", "https://host.example,http://localhost:3000")
		enabled, origins := uiBridgeEnvDefaults()
		if enabled {
			t.Fatalf("expected enabled=false from ARTIFACT_UI_BRIDGE_ENABLED=false")
		}
		if origins != "https://host.example,http://localhost:3000" {
			t.Fatalf("origins = %q, want https://host.example,http://localhost:3000", origins)
		}
	})

	t.Run("ignores non-ARTIFACT prefixed UI bridge env vars", func(t *testing.T) {
		t.Setenv("ARTIFACT_UI_BRIDGE_ENABLED", "")
		t.Setenv("ARTIFACT_UI_BRIDGE_ALLOWED_ORIGINS", "")
		t.Setenv("CATSCO"+"_UI_BRIDGE_ENABLED", "false")
		t.Setenv("CATSCO"+"_UI_BRIDGE_ALLOWED_ORIGINS", "https://legacy.example")
		enabled, origins := uiBridgeEnvDefaults()
		if !enabled || origins != "" {
			t.Fatalf("got (%t, %q), want legacy env vars ignored", enabled, origins)
		}
	})
}
