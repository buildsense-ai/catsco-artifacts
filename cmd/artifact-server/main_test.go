package main

import (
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
			err := validateStartupConfig(tc.cfg)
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
