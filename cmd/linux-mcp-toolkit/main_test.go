package main

import "testing"

func TestEnvOr(t *testing.T) {
	t.Setenv("LMT_TEST_VAR", "  value  ")
	if got := envOr("LMT_TEST_VAR", "fallback"); got != "value" {
		t.Errorf("envOr set = %q", got)
	}
	t.Setenv("LMT_TEST_VAR", "")
	if got := envOr("LMT_TEST_VAR", "fallback"); got != "fallback" {
		t.Errorf("envOr empty = %q", got)
	}
}

func TestEnvIntOr(t *testing.T) {
	t.Setenv("LMT_TEST_INT", "9300")
	if got := envIntOr("LMT_TEST_INT", 9210); got != 9300 {
		t.Errorf("envIntOr valid = %d", got)
	}
	t.Setenv("LMT_TEST_INT", "not-a-number")
	if got := envIntOr("LMT_TEST_INT", 9210); got != 9210 {
		t.Errorf("envIntOr invalid = %d", got)
	}
	t.Setenv("LMT_TEST_INT", "-1")
	if got := envIntOr("LMT_TEST_INT", 9210); got != 9210 {
		t.Errorf("envIntOr negative = %d", got)
	}
}

func TestParseHTTPFlags(t *testing.T) {
	t.Setenv("LMT_HTTP_HOST", "127.0.0.1")
	t.Setenv("LMT_HTTP_PORT", "9300")
	t.Setenv("LMT_HTTP_PATH", "/mcp")
	t.Setenv("LMT_HTTP_TOKEN", "env-token")
	opts, err := parseHTTPFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.Host != "127.0.0.1" || opts.Port != 9300 || opts.Path != "/mcp" || opts.Token != "env-token" || opts.Stateless {
		t.Fatalf("env options = %+v", opts)
	}
	opts, err = parseHTTPFlags([]string{"--host", "0.0.0.0", "--port", "9443", "--path", "/api", "--token", "flag-token", "--stateless"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.Host != "0.0.0.0" || opts.Port != 9443 || opts.Path != "/api" || opts.Token != "flag-token" || !opts.Stateless {
		t.Fatalf("flag options = %+v", opts)
	}
	if _, err := parseHTTPFlags([]string{"--unknown-flag"}); err == nil {
		t.Error("unknown flag should fail")
	}
}
