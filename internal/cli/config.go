package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	configDirName  = "catsco-artifacts"
	configFileName = "config.json"
)

// LocalConfig stores persisted CLI authentication credentials and target server.
type LocalConfig struct {
	Server      string `json:"server,omitempty"`
	Token       string `json:"token,omitempty"`
	UserID      string `json:"user_id,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	TokenID     string `json:"token_id,omitempty"`
	Label       string `json:"label,omitempty"`
}

func resolveConfigPath(explicit string, getenv func(string) string) (string, error) {
	if p := strings.TrimSpace(explicit); p != "" {
		return p, nil
	}
	if getenv != nil {
		if p := strings.TrimSpace(getenv("ARTIFACT_CONFIG")); p != "" {
			return p, nil
		}
		if xdg := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); xdg != "" {
			return filepath.Join(xdg, configDirName, configFileName), nil
		}
		if home := strings.TrimSpace(getenv("HOME")); home != "" {
			return filepath.Join(home, ".config", configDirName, configFileName), nil
		}
		if home := strings.TrimSpace(getenv("USERPROFILE")); home != "" {
			return filepath.Join(home, ".config", configDirName, configFileName), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home directory for config: %w", err)
	}
	return filepath.Join(home, ".config", configDirName, configFileName), nil
}

func loadLocalConfig(path string) (LocalConfig, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return LocalConfig{}, false, nil
		}
		return LocalConfig{}, false, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg LocalConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return LocalConfig{}, true, fmt.Errorf("parse config %q: %w", path, err)
	}
	return cfg, true, nil
}

func saveLocalConfig(path string, cfg LocalConfig) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory %q: %w", dir, err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config JSON: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace config file %q: %w", path, err)
	}
	cleanup = false
	_ = os.Chmod(path, 0o600)
	return nil
}

func removeLocalConfig(path string) (bool, error) {
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("remove config %q: %w", path, err)
	}
	return true, nil
}
