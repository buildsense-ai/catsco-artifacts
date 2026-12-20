package contract_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

func TestManifestUIBridgeConfig(t *testing.T) {
	t.Run("nil config defaults to enabled", func(t *testing.T) {
		var cfg *contract.UIBridgeConfig
		if !cfg.IsEnabled() {
			t.Fatal("expected nil UIBridgeConfig.IsEnabled() to be true")
		}
	})

	t.Run("omitted ui_bridge in manifest defaults to enabled", func(t *testing.T) {
		m, err := contract.ParseManifest([]byte(`{"title":"Sample App"}`))
		if err != nil {
			t.Fatalf("ParseManifest: %v", err)
		}
		if m.UIBridge != nil {
			t.Fatalf("expected nil UIBridge, got %+v", m.UIBridge)
		}
		if !m.UIBridge.IsEnabled() {
			t.Fatal("expected omitted ui_bridge to default to enabled")
		}
	})

	t.Run("empty ui_bridge object defaults to enabled", func(t *testing.T) {
		m, err := contract.ParseManifest([]byte(`{"title":"Sample App","ui_bridge":{}}`))
		if err != nil {
			t.Fatalf("ParseManifest: %v", err)
		}
		if m.UIBridge == nil || m.UIBridge.Enabled != nil {
			t.Fatalf("expected non-nil UIBridge with nil Enabled, got %+v", m.UIBridge)
		}
		if !m.UIBridge.IsEnabled() {
			t.Fatal("expected empty ui_bridge object to default to enabled")
		}
	})

	t.Run("explicit enabled true", func(t *testing.T) {
		m, err := contract.ParseManifest([]byte(`{"title":"Sample App","ui_bridge":{"enabled":true}}`))
		if err != nil {
			t.Fatalf("ParseManifest: %v", err)
		}
		if !m.UIBridge.IsEnabled() {
			t.Fatal("expected explicit enabled=true to return true")
		}
	})

	t.Run("explicit enabled false opts out", func(t *testing.T) {
		m, err := contract.ParseManifest([]byte(`{"title":"Opt-Out App","ui_bridge":{"enabled":false}}`))
		if err != nil {
			t.Fatalf("ParseManifest: %v", err)
		}
		if m.UIBridge.IsEnabled() {
			t.Fatal("expected explicit enabled=false to return false")
		}

		encoded, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if !strings.Contains(string(encoded), `"ui_bridge":{"enabled":false}`) {
			t.Fatalf("expected ui_bridge enabled=false in JSON output, got %s", encoded)
		}
	})
}
