package config

import (
	"runtime"
	"strings"
	"testing"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"HOST", "PORT", "USERNAME", "PASSWORD", "PRIVATE_KEY", "KEY_PATH", "KEY_PASSPHRASE",
		"LMT_HOST", "LMT_PORT", "LMT_USERNAME", "LMT_PASSWORD", "LMT_PRIVATE_KEY", "LMT_KEY_PATH", "LMT_KEY_PASSPHRASE",
	} {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.Host != "" || cfg.Port != 22 || cfg.Username != "root" {
		t.Fatalf("defaults = %+v", cfg)
	}
}

func TestLoadLegacyEnv(t *testing.T) {
	clearEnv(t)
	t.Setenv("HOST", "192.168.0.123")
	t.Setenv("PORT", "2222")
	t.Setenv("USERNAME", "ops")
	t.Setenv("PASSWORD", "secret")
	cfg := Load()
	if cfg.Host != "192.168.0.123" || cfg.Port != 2222 || cfg.Username != "ops" || cfg.Password != "secret" {
		t.Fatalf("legacy env = %+v", cfg)
	}
}

func TestLoadLMTOverridesLegacy(t *testing.T) {
	clearEnv(t)
	t.Setenv("HOST", "10.0.0.1")
	t.Setenv("LMT_HOST", "10.0.0.2")
	t.Setenv("PORT", "22")
	t.Setenv("LMT_PORT", "2200")
	t.Setenv("USERNAME", "admin")
	t.Setenv("LMT_USERNAME", "root")
	t.Setenv("PASSWORD", "old")
	t.Setenv("LMT_PASSWORD", "new")
	t.Setenv("KEY_PASSPHRASE", "old-pass")
	t.Setenv("LMT_KEY_PASSPHRASE", "new-pass")
	cfg := Load()
	if cfg.Host != "10.0.0.2" || cfg.Port != 2200 || cfg.Username != "root" ||
		cfg.Password != "new" || cfg.KeyPassphrase != "new-pass" {
		t.Fatalf("LMT precedence = %+v", cfg)
	}
}

func TestLoadWindowsSystemUsername(t *testing.T) {
	if runtime.GOOS != "windows" {
		return
	}
	clearEnv(t)
	// Windows always has USERNAME set to the OS account name.
	t.Setenv("USERNAME", "Administrator")
	if got := Load().Username; got != "root" {
		t.Errorf("system USERNAME leaked into SSH default: %q", got)
	}
	t.Setenv("LMT_USERNAME", "ops")
	if got := Load().Username; got != "ops" {
		t.Errorf("explicit LMT_USERNAME ignored: %q", got)
	}
}

func TestResolveAndValidate(t *testing.T) {
	clearEnv(t)
	base := Config{Host: "10.0.0.1", Port: 22, Username: "root", Password: "pw"}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	got := base.Resolve("10.0.0.9", 2222, "ops", "", "", "/tmp/key", "")
	if got.Host != "10.0.0.9" || got.Port != 2222 || got.Username != "ops" ||
		got.Password != "pw" || got.KeyPath != "/tmp/key" {
		t.Fatalf("Resolve = %+v", got)
	}
	if err := (Config{Host: "", Password: "pw"}).Validate(); err == nil || !strings.Contains(err.Error(), "no target host") {
		t.Errorf("missing host should error, got %v", err)
	}
	if err := (Config{Host: "10.0.0.1", Port: 22}).Validate(); err == nil || !strings.Contains(err.Error(), "no credentials") {
		t.Errorf("missing credentials should error, got %v", err)
	}
	if err := (Config{Host: "10.0.0.1", Port: 70000, Password: "pw"}).Validate(); err == nil {
		t.Error("invalid port should error")
	}
}
