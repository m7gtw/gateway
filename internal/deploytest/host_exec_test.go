package deploytest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Nothing an administrator configures may run code on the host: the console
// and the API can change providers, MCP servers, guardrails and alerts, but
// never start a program or load a plugin. The only processes the gateway
// starts are the aws and az CLIs, with fixed subcommands, to read cloud
// credentials on a developer machine. A new way to start a process has to
// be added here deliberately, and reviewed as a change to the threat model.
//
// The extension runtime is not a
// way to start a process: plugins are WebAssembly modules run in process by
// wazero, with no ambient capability; the test
// TestExtensionSandboxGrantsNoAmbientCapability holds that boundary.
//
// The local inference supervisor (see "Local inference" in the threat
// model) is the second place that starts a process, by design: model servers. It keeps the rule above
// in the form that matters: nothing an administrator configures through the
// console or the API chooses what runs. The executables, the directories
// weights may come from and the container images are read from the gateway
// YAML at start (local_inference.supervise, runtimes, model_dirs,
// container_images); the API has no field for them, extra_args are YAML
// only, and the arguments are built from validated typed fields with no
// shell. TestLocalInferenceManagementPostgres and
// TestLocalInferenceConfigValidation hold that boundary.
var hostExecAllowed = map[string]bool{
	"internal/cloudauth/tokens.go":          true,
	"internal/localinference/supervisor.go": true,
	"internal/localinference/proc_unix.go":  true,
	"internal/localinference/proc_other.go": true,
	"cmd/denynet/deny_darwin.go":            true,
	"cmd/denynet/deny_linux.go":             true,
	// The quality gate's timeout check runs `go list -export` with fixed
	// arguments over the repository it checks, to type-check the sources
	// against the compiler's export data. Only cmd/timeoutcheck links it;
	// no binary that ships does, and it reads no configuration.
	"internal/timeoutcheck/load.go": true,
	// `gateway antigravity` is a command a person runs on their own
	// workstation, never the server: it starts the Antigravity CLI (agy)
	// found on that person's PATH, with the arguments that person typed,
	// through its local forwarder. Nothing an administrator configures,
	// and no request, reaches it; the server never runs this code path
	// ("Subscription passthrough" in the threat model).
	"cmd/gateway/antigravity.go": true,
}

// rawExecAllowed may also start a process below os/exec (hostExecCalls).
// cmd/denynet is not part of the gateway: it is the quality gate's wrapper
// that runs each Go test binary, the one go test hands it, without outbound
// network, which needs namespace flags and exec in place. No binary that
// ships links it, and it reads no configuration.
var rawExecAllowed = map[string]bool{
	"cmd/denynet/main.go":        true,
	"cmd/denynet/deny_darwin.go": true,
	"cmd/denynet/deny_linux.go":  true,
}

var hostExecCalls = map[string][]string{
	"os":      {"StartProcess"},
	"syscall": {"Exec", "ForkExec", "StartProcess"},
	"unix":    {"Exec"},
}

func TestNoAdministratorCanExecuteCodeOnTheHost(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files := 0
	for _, dir := range []string{"cmd", "internal", "web", "api"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() && (d.Name() == "node_modules" || d.Name() == "testdata") {
				return fs.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("%s: %v", rel, err)
			}
			files++
			for _, imp := range file.Imports {
				name, _ := strconv.Unquote(imp.Path.Value)
				if (name == "os/exec" && !hostExecAllowed[rel]) || name == "plugin" {
					t.Errorf("%s imports %s: a new way to run code on the host", rel, name)
				}
			}
			ast.Inspect(file, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if pkg, ok := sel.X.(*ast.Ident); ok && slices.Contains(hostExecCalls[pkg.Name], sel.Sel.Name) && !rawExecAllowed[rel] {
					t.Errorf("%s calls %s.%s", rel, pkg.Name, sel.Sel.Name)
				}
				return true
			})
			return nil
		})
	}
	if files < 100 {
		t.Fatalf("only %d Go files scanned; the walk lost the source tree", files)
	}
}

// The cloud CLIs run with a literal program name, so no configured value can
// choose which program starts.
func TestCloudCLIsAreTheOnlyCommands(t *testing.T) {
	matches, err := filepath.Glob("../cloudauth/*.go")
	if err != nil || len(matches) == 0 {
		t.Fatalf("cloudauth sources: %v", err)
	}
	seen := map[string]bool{}
	for _, path := range matches {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Command" || len(call.Args) < 2 {
				return true
			}
			if _, ok := sel.X.(*ast.Ident); !ok {
				return true
			}
			lit, ok := call.Args[1].(*ast.BasicLit)
			program, _ := strconv.Unquote(litValue(lit, ok))
			if program != "aws" && program != "az" {
				t.Errorf("%s: command program is not a literal aws or az", filepath.Base(path))
			}
			seen[program] = true
			return true
		})
	}
	if !seen["aws"] || !seen["az"] {
		t.Fatalf("expected the aws and az calls, saw %v", seen)
	}
}

// Only internal/extensions runs WebAssembly, and it never hands a module a
// file system, environment, arguments, standard streams, real clock, real
// randomness or sockets: every capability goes through its host functions.
func TestExtensionSandboxGrantsNoAmbientCapability(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := map[string]bool{"WithFS": true, "WithFSConfig": true, "WithDirMount": true, "WithReadOnlyDirMount": true, "WithEnv": true, "WithArgs": true,
		"WithStdin": true, "WithStdout": true, "WithStderr": true, "WithSysWalltime": true, "WithSysNanotime": true, "WithSysNanosleep": true, "WithRandSource": true,
		"WithWalltime": true, "WithNanotime": true, "WithNanosleep": true, "WithOsyield": true, "WithSockConfig": true, "WithTCPListener": true}
	scanned := 0
	for _, dir := range []string{"cmd", "internal"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() && d.Name() == "testdata" {
				return fs.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("%s: %v", rel, err)
			}
			for _, imp := range file.Imports {
				name, _ := strconv.Unquote(imp.Path.Value)
				if strings.HasPrefix(name, "github.com/tetratelabs/wazero") && !strings.HasPrefix(rel, "internal/extensions/") {
					t.Errorf("%s imports %s: only internal/extensions runs WebAssembly", rel, name)
				}
				if strings.HasPrefix(name, "github.com/tetratelabs/wazero/experimental") {
					t.Errorf("%s imports %s: experimental wazero features are outside the reviewed sandbox", rel, name)
				}
			}
			if !strings.HasPrefix(rel, "internal/extensions/") {
				return nil
			}
			scanned++
			ast.Inspect(file, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && forbidden[sel.Sel.Name] {
					t.Errorf("%s calls %s: a module would get an ambient capability", rel, sel.Sel.Name)
				}
				return true
			})
			return nil
		})
	}
	if scanned < 3 {
		t.Fatalf("only %d extension runtime files scanned", scanned)
	}
}

func litValue(lit *ast.BasicLit, ok bool) string {
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	return lit.Value
}
