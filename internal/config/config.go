// Package config loads connection defaults from environment variables.
//
// Precedence everywhere: explicit tool argument > env (HOST/PORT/USERNAME/
// PASSWORD/PRIVATE_KEY/KEY_PATH/KEY_PASSPHRASE) > built-in default. The
// Python original also scraped MCP config JSON files as a fallback; that path
// is gone on purpose — WorkBuddy (and any compliant MCP host) injects the
// same values via the `env` block.
package config

import (
	"fmt"
	"os"
	"strconv"
)

const (
	defaultPort     = 22
	defaultUsername = "root"
)

// Config holds default SSH connection parameters. Credentials may be a
// password, a private key, or both; at least one is required to connect.
type Config struct {
	Host          string
	Port          int
	Username      string
	Password      string // no built-in password; connect fails loudly without credentials
	PrivateKey    string // PEM content (PRIVATE_KEY)
	KeyPath       string // PEM file path (KEY_PATH)
	KeyPassphrase string // for encrypted keys (KEY_PASSPHRASE)
}

// Load reads defaults from the process environment.
func Load() Config {
	cfg := Config{
		Host:          os.Getenv("HOST"),
		Port:          defaultPort,
		Username:      os.Getenv("USERNAME"),
		KeyPassphrase: os.Getenv("KEY_PASSPHRASE"),
	}
	if cfg.Username == "" {
		cfg.Username = defaultUsername
	}
	if pw := os.Getenv("PASSWORD"); pw != "" {
		cfg.Password = pw
	}
	if key := os.Getenv("PRIVATE_KEY"); key != "" {
		cfg.PrivateKey = key
	}
	if p := os.Getenv("KEY_PATH"); p != "" {
		cfg.KeyPath = p
	}
	if raw := os.Getenv("PORT"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 && v < 65536 {
			cfg.Port = v
		}
	}
	return cfg
}

// Resolve merges per-call overrides onto the defaults. Empty host means the
// caller never supplied one and none is configured. Key overrides follow the
// same rule: explicit key data wins, otherwise a key path, otherwise env.
func (c Config) Resolve(host string, port int, username, password, privateKey, keyPath, keyPassphrase string) Config {
	out := c
	if host != "" {
		out.Host = host
	}
	if port > 0 && port < 65536 {
		out.Port = port
	}
	if username != "" {
		out.Username = username
	}
	if password != "" {
		out.Password = password
	}
	if privateKey != "" {
		out.PrivateKey = privateKey
	}
	if keyPath != "" {
		out.KeyPath = keyPath
	}
	if keyPassphrase != "" {
		out.KeyPassphrase = keyPassphrase
	}
	return out
}

// Validate reports whether the resolved config can open a connection.
func (c Config) Validate() error {
	if c.Host == "" {
		return fmt.Errorf("no target host: pass ip_address or set HOST in the MCP server env")
	}
	if c.Password == "" && c.PrivateKey == "" && c.KeyPath == "" {
		return fmt.Errorf("no credentials: pass password or private_key/key_path (or set PASSWORD/PRIVATE_KEY/KEY_PATH env)")
	}
	return nil
}
