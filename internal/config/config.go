// Package config loads connection defaults from environment variables.
//
// Precedence everywhere: explicit tool argument > env (HOST/PORT/USERNAME/
// PASSWORD) > built-in default. The Python original also scraped MCP config
// JSON files as a fallback; that path is gone on purpose — WorkBuddy (and any
// compliant MCP host) injects the same values via the `env` block.
package config

import (
	"fmt"
	"os"
	"strconv"
)

const (
	defaultPort      = 22
	defaultUsername  = "root"
	defaultPassword   = "" // no built-in password; connect fails loudly without one
)

// Config holds default SSH connection parameters.
type Config struct {
	Host     string
	Port     int
	Username string
	Password string
}

// Load reads defaults from the process environment.
func Load() Config {
	cfg := Config{
		Host:     os.Getenv("HOST"),
		Port:     defaultPort,
		Username: os.Getenv("USERNAME"),
		Password: defaultPassword,
	}
	if cfg.Username == "" {
		cfg.Username = defaultUsername
	}
	if pw := os.Getenv("PASSWORD"); pw != "" {
		cfg.Password = pw
	}
	if raw := os.Getenv("PORT"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 && v < 65536 {
			cfg.Port = v
		}
	}
	return cfg
}

// Resolve merges per-call overrides onto the defaults. Empty host means the
// caller never supplied one and none is configured.
func (c Config) Resolve(host string, port int, username, password string) Config {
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
	return out
}

// Validate reports whether the resolved config can open a connection.
func (c Config) Validate() error {
	if c.Host == "" {
		return fmt.Errorf("no target host: pass ip_address or set HOST in the MCP server env")
	}
	if c.Password == "" {
		return fmt.Errorf("no password: pass password or set PASSWORD in the MCP server env")
	}
	return nil
}
