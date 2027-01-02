package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/linux-mcp-toolkit/internal/config"
	"github.com/charlesqing/linux-mcp-toolkit/internal/sshx"
)

func TestArgStr(t *testing.T) {
	args := map[string]any{"s": "x", "n": float64(42), "b": true}
	if got := argStr(args, "s"); got != "x" {
		t.Errorf("argStr string = %q", got)
	}
	if got := argStr(args, "n"); got != "42" {
		t.Errorf("argStr number = %q", got)
	}
	if got := argStr(args, "b"); got != "true" {
		t.Errorf("argStr bool = %q", got)
	}
	if got := argStr(args, "missing"); got != "" {
		t.Errorf("argStr missing = %q", got)
	}
	if got := argStr(nil, "s"); got != "" {
		t.Errorf("argStr nil args = %q", got)
	}
}

func TestArgInt(t *testing.T) {
	args := map[string]any{"n": float64(15), "s": " 7 ", "bad": "x"}
	if got := argInt(args, "n", 30); got != 15 {
		t.Errorf("argInt float = %d", got)
	}
	if got := argInt(args, "s", 30); got != 7 {
		t.Errorf("argInt string = %d", got)
	}
	if got := argInt(args, "bad", 30); got != 30 {
		t.Errorf("argInt invalid = %d", got)
	}
	if got := argInt(args, "missing", 30); got != 30 {
		t.Errorf("argInt default = %d", got)
	}
}

func TestHostPort(t *testing.T) {
	cfg := config.Config{Host: "10.0.0.1", Port: 22}
	if h, p := hostPort("192.168.0.123", cfg); h != "192.168.0.123" || p != 22 {
		t.Errorf("hostPort plain = %s:%d", h, p)
	}
	if h, p := hostPort("192.168.0.123:2222", cfg); h != "192.168.0.123" || p != 2222 {
		t.Errorf("hostPort with port = %s:%d", h, p)
	}
	if h, p := hostPort("", cfg); h != "10.0.0.1" || p != 22 {
		t.Errorf("hostPort empty = %s:%d", h, p)
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote("/tmp/a b"); got != `'/tmp/a b'` {
		t.Errorf("shellQuote space = %q", got)
	}
	if got := shellQuote("it's"); got != `'it'"'"'s'` {
		t.Errorf("shellQuote quote = %q", got)
	}
}

func TestParseHosts(t *testing.T) {
	hosts, err := parseHosts([]any{
		map[string]any{"ip_address": "10.0.0.1"},
		map[string]any{"ip_address": "10.0.0.2", "port": float64(2222), "username": "ops"},
	})
	if err != nil {
		t.Fatalf("parseHosts: %v", err)
	}
	if len(hosts) != 2 || hosts[0].IP != "10.0.0.1" ||
		hosts[1].IP != "10.0.0.2" || hosts[1].Port != 2222 || hosts[1].Username != "ops" {
		t.Fatalf("parseHosts = %+v", hosts)
	}
	if _, err := parseHosts("nope"); err == nil {
		t.Error("parseHosts non-array should error")
	}
	if _, err := parseHosts([]any{map[string]any{}}); err == nil {
		t.Error("parseHosts missing ip_address should error")
	}
}

func TestTrimOutput(t *testing.T) {
	if got := trimOutput("  abc  ", 10); got != "abc" {
		t.Errorf("trimOutput short = %q", got)
	}
	long := make([]byte, 100)
	for i := range long {
		long[i] = 'x'
	}
	got := trimOutput(string(long), 10)
	if len(got) <= 10 || got[10] != '\n' {
		t.Errorf("trimOutput long truncated wrong = %q", got[:min(20, len(got))])
	}
}

func TestDecodeLocal(t *testing.T) {
	if got := decodeLocal("hello"); got != "hello" {
		t.Errorf("decodeLocal utf8 passthrough = %q", got)
	}
	// GBK bytes for 中文
	gbk := []byte{0xD6, 0xD0, 0xCE, 0xC4}
	if got := decodeLocal(string(gbk)); got != "中文" {
		t.Errorf("decodeLocal gbk = %q", got)
	}
}

func TestHostPortIPv6(t *testing.T) {
	cfg := config.Config{Host: "10.0.0.1", Port: 22}
	cases := []struct {
		in   string
		host string
		port int
	}{
		{"::1", "::1", 22},
		{"[::1]:2222", "::1", 2222},
		{"2001:db8::1", "2001:db8::1", 22},
		{"192.168.0.123:2200", "192.168.0.123", 2200},
	}
	for _, c := range cases {
		h, p := hostPort(c.in, cfg)
		if h != c.host || p != c.port {
			t.Errorf("hostPort(%q) = %s:%d, want %s:%d", c.in, h, p, c.host, c.port)
		}
	}
}

func TestValidatePingHost(t *testing.T) {
	for _, good := range []string{"192.168.0.123", "::1", "example.com", "a", "host-1.local"} {
		if err := validatePingHost(good); err != nil {
			t.Errorf("validatePingHost(%q) = %v", good, err)
		}
	}
	for _, bad := range []string{"", "-n 100", "8.8.8.8; id", "host name", "--help", strings.Repeat("a", 254)} {
		if err := validatePingHost(bad); err == nil {
			t.Errorf("validatePingHost(%q) should fail", bad)
		}
	}
}

func TestServiceNameValidation(t *testing.T) {
	for _, good := range []string{"nginx", "nginx.service", "zabbix-agent@1", "docker"} {
		if !serviceNameRe.MatchString(good) {
			t.Errorf("serviceNameRe should accept %q", good)
		}
	}
	for _, bad := range []string{"nginx; id", "-foo", "a b", "$(id)", "nginx\nreboot"} {
		if serviceNameRe.MatchString(bad) {
			t.Errorf("serviceNameRe should reject %q", bad)
		}
	}
}

func TestTrimOutputUTF8(t *testing.T) {
	s := strings.Repeat("中文", 20)
	got := trimOutput(s, 15)
	if strings.ContainsRune(got, utf8.RuneError) {
		t.Errorf("trimOutput produced U+FFFD: %q", got)
	}
	if !strings.Contains(got, "truncated") {
		t.Errorf("trimOutput should mark truncation: %q", got)
	}
}

func TestTimeoutOf(t *testing.T) {
	args := map[string]any{"t": float64(9999), "low": float64(-3), "bad": "x"}
	if got := timeoutOf(args, "t", 30); got.Seconds() != maxCommandSecs {
		t.Errorf("timeoutOf high = %v", got)
	}
	if got := timeoutOf(args, "low", 30); got.Seconds() != 30 {
		t.Errorf("timeoutOf low = %v", got)
	}
	if got := timeoutOf(args, "bad", 15); got.Seconds() != 15 {
		t.Errorf("timeoutOf default = %v", got)
	}
}

func TestSendInputResultHidesSecret(t *testing.T) {
	res := sendInputResult("super-secret-password", "Successfully authenticated\n")
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), "super-secret-password") {
		t.Errorf("sendInputResult echoed the secret: %s", raw)
	}
	if !strings.Contains(string(raw), "21 characters") || !strings.Contains(string(raw), "Successfully authenticated") {
		t.Errorf("sendInputResult missing length/response: %s", raw)
	}
}

// Tool-level guards must fire before any SSH dial happens.
func TestToolCallInputGuards(t *testing.T) {
	s := server.NewMCPServer("test", "test")
	RegisterAll(s, config.Config{Host: "127.0.0.1", Port: 22, Username: "root", Password: "x"}, sshx.NewManager(), NewTaskManager(), nil)

	tooMany := make([]map[string]any, maxBatchHosts+1)
	for i := range tooMany {
		tooMany[i] = map[string]any{"ip_address": "127.0.0.1"}
	}
	cases := []struct {
		name   string
		params map[string]any
		want   string
	}{
		{"service_control", map[string]any{"service": "nginx; id", "action": "restart"}, "invalid systemd unit name"},
		{"service_control", map[string]any{"service": "nginx", "action": "bogus"}, "invalid action"},
		{"service_control", map[string]any{"action": "logs"}, "service is required"},
		{"service_control", map[string]any{"service": "-x", "action": "logs"}, "invalid systemd unit name"},
		{"ping_host", map[string]any{"host": "-n 100"}, "invalid host"},
		{"execute_batch", map[string]any{"command": "true", "hosts": tooMany}, "too many hosts"},
		{"file_operations", map[string]any{"operation": "write", "path": "/tmp/x"}, "one of content"},
		{"file_operations", map[string]any{"operation": "write", "path": "/tmp/x", "content": "a", "local_path": "/tmp/y"}, "mutually exclusive"},
		{"file_operations", map[string]any{"operation": "read", "path": "/tmp/x", "mode": "999"}, "invalid mode"},
		{"file_operations", map[string]any{"operation": "read", "path": "/tmp/x", "encoding": "hex"}, "encoding must be"},
	}
	for _, c := range cases {
		call := map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": c.name, "arguments": c.params},
		}
		raw, _ := json.Marshal(call)
		resp := s.HandleMessage(context.Background(), raw)
		out, _ := json.Marshal(resp)
		if !strings.Contains(string(out), c.want) {
			t.Errorf("%s guard did not fire: %s", c.name, out)
		}
	}
}

func TestBuildServiceCommand(t *testing.T) {
	cases := []struct {
		action  string
		service string
		lines   int
		want    string
	}{
		{"restart", "astro-mountain", 100, "systemctl restart 'astro-mountain'"},
		{"reload", "nginx", 100, "systemctl reload 'nginx'"},
		{"daemon-reload", "", 0, "systemctl daemon-reload"},
		{"logs", "astro-mountain", 200, "SYSTEMD_COLORS=0 journalctl -u 'astro-mountain' -n 200 --no-pager"},
		{"logs", "astro-mountain", 0, "SYSTEMD_COLORS=0 journalctl -u 'astro-mountain' -n 100 --no-pager"},
		{"logs", "astro-mountain", 99999, "SYSTEMD_COLORS=0 journalctl -u 'astro-mountain' -n 1000 --no-pager"},
	}
	for _, c := range cases {
		got, err := buildServiceCommand(c.action, c.service, c.lines)
		if err != nil || got != c.want {
			t.Errorf("buildServiceCommand(%q,%q,%d) = %q, %v; want %q", c.action, c.service, c.lines, got, err, c.want)
		}
	}
	for _, bad := range []struct {
		action, service string
	}{
		{"unknown", "nginx"}, {"logs", ""}, {"reload", "nginx; id"}, {"restart", "--no-block"},
	} {
		if _, err := buildServiceCommand(bad.action, bad.service, 10); err == nil {
			t.Errorf("buildServiceCommand(%q,%q) should fail", bad.action, bad.service)
		}
	}
}

func TestRenderExecResultStructured(t *testing.T) {
	res := renderExecResult(sshx.ExecResult{ExitCode: 0, Stdout: "up 12 days\n", Stderr: ""})
	m, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("StructuredContent type = %T", res.StructuredContent)
	}
	if m["exit_code"] != 0 || m["stdout"] != "up 12 days\n" || m["stderr"] != "" {
		t.Errorf("structured = %v", m)
	}
	if len(res.Content) == 0 || !strings.Contains(res.Content[0].(mcp.TextContent).Text, "up 12 days") {
		t.Error("text fallback must still carry command output")
	}
	// JSON round-trip check that both fields serialize.
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), `"structuredContent"`) {
		t.Errorf("marshaled result missing structuredContent: %s", raw)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
