package tools

// Documentation consistency guard.
//
// The READMEs, the .env template and the Pages landing page are the only
// public description of the tool surface, the environment variables and the
// CLI flags. They drift easily: a tool gains or loses a parameter, an env var
// is renamed, a flag disappears — and the docs keep promising the old
// contract. This test fails the build when that happens, and because the
// release workflow runs `go test -count=1 ./...` before cutting a Release,
// a drifted doc blocks the release instead of shipping.
//
// Scope: names only. It verifies that every tool, env var and flag named in
// the docs exists in the code, and that every tool and env var the code
// exposes is named in the docs. Prose claims ("every tool accepts a port")
// are a review task, not a machine-checkable one — keep them few.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/linux-mcp-toolkit/internal/config"
	"github.com/charlesqing/linux-mcp-toolkit/internal/sshx"
)

const (
	repoRoot = "../.."

	// readmeEN / readmeCN are the two README editions; both must list the
	// same tools, otherwise the Chinese readers get a different API.
	readmeEN = "README.md"
	readmeCN = "README.zh-CN.md"
	envTmpl  = ".env.example"
	landing  = "docs/index.html"
)

var (
	// markdownToolRow matches the first column of the tool table:
	// "| `execute_command` | ... |".
	markdownToolRow = regexp.MustCompile("(?m)^\\|\\s+`([a-z_]+)`\\s+\\|")
	// htmlToolChip matches the tool chips of the landing page.
	htmlToolChip = regexp.MustCompile(`(?s)<span class="tool-chip">(.*?)</span>`)
	// htmlTag strips CSS blocks and scripts so their `--custom-property`
	// tokens are not mistaken for CLI flags.
	htmlTag = regexp.MustCompile(`(?s)<style.*?</style>|<script.*?</script>`)
	// htmlStyleAttr strips inline style attributes ("color:var(--accent)").
	htmlStyleAttr = regexp.MustCompile(`(?i)\s+style="[^"]*"`)
	// htmlTagInner removes the markup inside a chip.
	htmlTagInner = regexp.MustCompile(`<[^>]*>`)
	// docFlag matches a command line flag.
	docFlag = regexp.MustCompile(`--[a-z][a-z0-9-]*`)
	// docEnv matches the environment variables the docs talk about.
	docEnv = regexp.MustCompile(`\b(LMT_[A-Z][A-Z0-9_]*|HOST|PORT|USERNAME|PASSWORD|PRIVATE_KEY|KEY_PATH|KEY_PASSPHRASE)\b`)
	// envName matches a plausible environment variable name.
	envName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
)

// foreignFlags are flags that belong to another program and are therefore
// documented here without existing in this codebase.
var foreignFlags = map[string]bool{"now": true} // systemctl enable --now

func readFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// stripHTML removes the markup that carries CSS custom properties, so their
// `--token` names are not read as CLI flags.
func stripHTML(body string) string {
	return htmlStyleAttr.ReplaceAllString(htmlTag.ReplaceAllString(body, ""), "")
}

// docTools returns the tool names a document claims to provide.
func docTools(t *testing.T, rel string) map[string]bool {
	t.Helper()
	body := readFile(t, rel)
	out := map[string]bool{}
	switch rel {
	case landing:
		for _, m := range htmlToolChip.FindAllStringSubmatch(body, -1) {
			name := strings.TrimSpace(htmlTagInner.ReplaceAllString(m[1], ""))
			if name != "" {
				out[name] = true
			}
		}
	default:
		for _, m := range markdownToolRow.FindAllStringSubmatch(body, -1) {
			out[m[1]] = true
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s: no tool names found — the extraction rule needs updating", rel)
	}
	return out
}

// registeredTools returns the tools the MCP server actually exposes.
func registeredTools(t *testing.T) map[string]bool {
	t.Helper()
	s := server.NewMCPServer("test", "test")
	RegisterAll(s, config.Config{Host: "127.0.0.1", Port: 22, Username: "root", Password: "x"},
		sshx.NewManager(), NewTaskManager(), nil)
	out := map[string]bool{}
	for name := range s.ListTools() {
		out[name] = true
	}
	return out
}

// TestDocsListEveryTool keeps the tool table, the Chinese edition and the
// landing page in sync with the registered tools, in both directions.
func TestDocsListEveryTool(t *testing.T) {
	registered := registeredTools(t)
	for _, doc := range []string{readmeEN, readmeCN, landing} {
		claimed := docTools(t, doc)
		for name := range claimed {
			if !registered[name] {
				t.Errorf("%s documents unknown tool %q — the server does not register it", doc, name)
			}
		}
		for name := range registered {
			if !claimed[name] {
				t.Errorf("%s does not mention tool %q — it is registered but undocumented", doc, name)
			}
		}
	}
}

// TestDocsOnlyMentionRealEnvVars makes sure every environment variable the
// docs tell users to set is actually read by the code.
func TestDocsOnlyMentionRealEnvVars(t *testing.T) {
	known := codeEnvVars(t)
	for _, doc := range []string{readmeEN, readmeCN, envTmpl, landing} {
		body := readFile(t, doc)
		if doc == landing {
			body = stripHTML(body)
		}
		for _, name := range docEnv.FindAllString(body, -1) {
			if !known[name] {
				t.Errorf("%s mentions environment variable %s, which the code never reads", doc, name)
			}
		}
	}
}

// TestCodeEnvVarsAreDocumented is the reverse direction: an env var the code
// reads but the docs never mention is a hidden switch.
func TestCodeEnvVarsAreDocumented(t *testing.T) {
	known := codeEnvVars(t)
	documented := map[string]bool{}
	for _, doc := range []string{readmeEN, readmeCN, envTmpl, landing} {
		body := readFile(t, doc)
		if doc == landing {
			body = stripHTML(body)
		}
		for _, name := range docEnv.FindAllString(body, -1) {
			documented[name] = true
		}
	}
	for name := range known {
		if !documented[name] {
			t.Errorf("code reads environment variable %s but no document mentions it", name)
		}
	}
}

// TestDocsOnlyMentionRealFlags checks the CLI flags named in the docs.
func TestDocsOnlyMentionRealFlags(t *testing.T) {
	known := codeFlags(t)
	for _, doc := range []string{readmeEN, readmeCN, envTmpl, landing} {
		body := readFile(t, doc)
		if doc == landing {
			body = stripHTML(body)
		}
		for _, flag := range docFlag.FindAllString(body, -1) {
			name := strings.TrimPrefix(flag, "--")
			if foreignFlags[name] {
				continue
			}
			if !known[name] {
				t.Errorf("%s documents flag %s, which the binary does not define", doc, flag)
			}
		}
	}
}

// codeEnvVars collects the environment variables the non-test sources read.
// It parses the Go sources instead of grepping them so that a default value
// ("127.0.0.1") is never mistaken for a variable name.
func codeEnvVars(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	forEachGoFile(t, func(fset *token.FileSet, file *ast.File, rel string) {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fn := call.Fun.(type) {
			case *ast.SelectorExpr:
				// os.Getenv("X")
				if fn.Sel.Name != "Getenv" || len(call.Args) == 0 {
					return true
				}
				if id, ok := fn.X.(*ast.Ident); !ok || id.Name != "os" {
					return true
				}
				addEnv(out, call.Args[0])
			case *ast.Ident:
				switch fn.Name {
				case "envFirst": // envFirst("A", "B") — every argument is a name
					for _, a := range call.Args {
						addEnv(out, a)
					}
				case "envOr", "envIntOr": // envOr("A", "default") — only the first
					if len(call.Args) > 0 {
						addEnv(out, call.Args[0])
					}
				}
			}
			return true
		})
	})
	return out
}

// codeFlags collects the flags the http subcommand defines, plus the two
// handled by hand in main().
func codeFlags(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{"version": true, "help": true}
	rel := filepath.Join("cmd", "linux-mcp-toolkit", "main.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(repoRoot, rel), nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "String", "Int", "Bool":
		default:
			return true
		}
		if lit, ok := call.Args[0].(*ast.BasicLit); ok {
			out[strings.Trim(lit.Value, `"`)] = true
		}
		return true
	})
	return out
}

func addEnv(out map[string]bool, expr ast.Expr) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok {
		return
	}
	name := strings.Trim(lit.Value, `"`)
	if envName.MatchString(name) {
		out[name] = true
	}
}

// forEachGoFile walks every non-test Go source of the repository.
func forEachGoFile(t *testing.T, fn func(fset *token.FileSet, file *ast.File, rel string)) {
	t.Helper()
	err := filepath.Walk(repoRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			base := info.Name()
			if base == ".git" || base == "vendor" || base == "legacy-python" || base == "build" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, rerr := filepath.Rel(repoRoot, path)
		if rerr != nil {
			return rerr
		}
		fset := token.NewFileSet()
		file, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		fn(fset, file, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("walk sources: %v", err)
	}
}

// sortedKeys is a helper for readable failure output.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
