package gitops

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// gitExecExemptPrefixes lists the production packages allowed to invoke Git
// directly: internal/gitops holds the runner-backed Git helpers themselves;
// internal/commandrunner owns DefaultLocal, the single exec boundary;
// internal/steal scouts foreign repositories with its own guarded fetch;
// internal/testenv is a test-only fixture helper compiled as production code;
// internal/durableintent/crashfixture is the crash-test Git fixture.
//
// This is a bounded syntax guard, not dataflow analysis. It reports only a
// string literal "git" passed as the executable to exec.Command or
// exec.CommandContext through the os/exec import (aliased or dot imported).
// Variable-executable invocations, such as internal/merge/merge_confinement.go
// running a LookPath result, are out of scope.
var gitExecExemptPrefixes = []string{
	"internal/gitops/",
	"internal/commandrunner/",
	"internal/steal/",
	"internal/testenv/",
	"internal/durableintent/crashfixture/",
}

func TestGitExecArchitecture(t *testing.T) {
	root := filepath.Join("..", "..")
	violations, err := scanGitExecSources(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, violation := range violations {
		t.Error(violation)
	}
}

func scanGitExecSources(root fs.FS) ([]string, error) {
	var violations []string
	err := fs.WalkDir(root, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", ".tao", "bin", "dist", "build", "node_modules":
				return fs.SkipDir
			}
			// Linked checkouts carry a .git file. Never descend into them.
			if path != "." {
				if _, err := fs.Stat(root, path+"/.git"); err == nil {
					return fs.SkipDir
				} else if !os.IsNotExist(err) {
					return err
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		for _, prefix := range gitExecExemptPrefixes {
			if strings.HasPrefix(path, prefix) {
				return nil
			}
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("production source symlink outside scan contract: %s", path)
		}
		data, err := fs.ReadFile(root, path)
		if err != nil {
			return err
		}
		found, err := checkGitExecSource(path, data)
		violations = append(violations, found...)
		return err
	})
	return violations, err
}

func checkGitExecSource(path string, source []byte) ([]string, error) {
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, path, source, 0)
	if err != nil {
		return nil, err
	}
	// Collect every local name bound to os/exec; "." marks a dot import.
	aliases := map[string]bool{}
	for _, spec := range file.Imports {
		imported, _ := strconv.Unquote(spec.Path.Value)
		if imported != "os/exec" {
			continue
		}
		alias := "exec"
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		aliases[alias] = true
	}
	if len(aliases) == 0 {
		return nil, nil
	}
	isGitLiteral := func(expr ast.Expr) bool {
		literal, ok := expr.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return false
		}
		value, err := strconv.Unquote(literal.Value)
		return err == nil && value == "git"
	}
	var violations []string
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		var function string
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			base, ok := fun.X.(*ast.Ident)
			if !ok || !aliases[base.Name] {
				return true
			}
			function = fun.Sel.Name
		case *ast.Ident:
			if !aliases["."] {
				return true
			}
			function = fun.Name
		default:
			return true
		}
		var executable int
		switch function {
		case "Command":
			executable = 0
		case "CommandContext":
			executable = 1
		default:
			return true
		}
		if len(call.Args) <= executable || !isGitLiteral(call.Args[executable]) {
			return true
		}
		violations = append(violations, fmt.Sprintf("%s: raw exec.%s(\"git\") outside the Git invocation boundary; use commandrunner.Runner (for example gitops.RunFixed) or a gitops helper", positions.Position(call.Pos()), function))
		return true
	})
	return violations, nil
}

func TestGitExecGuardExamples(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		bad          bool
	}{
		{"command", `import "os/exec"; var c = exec.Command("git", "status")`, true},
		{"command context", `import ("context"; "os/exec"); var c = exec.CommandContext(context.Background(), "git", "status")`, true},
		{"aliased import", `import osexec "os/exec"; var c = osexec.Command("git")`, true},
		{"dot import", `import . "os/exec"; var c = Command("git")`, true},
		{"variable executable", `import "os/exec"; var path, _ = exec.LookPath("git"); var c = exec.Command(path, "status")`, false},
		{"non-git literal", `import "os/exec"; var c = exec.Command("go", "version")`, false},
		{"git as argument", `import "os/exec"; var c = exec.Command("sh", "-c", "git")`, false},
		{"prose", `import "fmt"` + "\n" + `// exec.Command("git", "status") is not allowed here.` + "\n" + `var help = fmt.Sprint("use exec.Command(\"git\") never")`, false},
		{"other package named exec", `import exec "github.com/example/exec"; var c = exec.Command("git")`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := checkGitExecSource("internal/example/example.go", []byte("package example;\n"+tc.source))
			if err != nil || (len(found) > 0) != tc.bad {
				t.Fatalf("violations=%v error=%v, want bad=%t", found, err, tc.bad)
			}
			if tc.bad && !strings.Contains(found[0], "commandrunner.Runner") {
				t.Fatalf("violation message lacks guidance: %q", found[0])
			}
		})
	}
	if _, err := checkGitExecSource("internal/example/example.go", []byte("package example; func {")); err == nil {
		t.Fatal("unparsable source silently accepted")
	}
}

func TestGitExecGuardScanScope(t *testing.T) {
	bad := &fstest.MapFile{Data: []byte(`package p; import "os/exec"; var c = exec.Command("git", "status")`)}
	tree := fstest.MapFS{
		"internal/p/p.go": bad, "internal/p/p_test.go": bad,
		"internal/gitops/g.go": bad, "internal/commandrunner/r.go": bad, "internal/steal/s.go": bad,
		"internal/testenv/t.go": bad, "internal/durableintent/crashfixture/c.go": bad,
		"internal/durableintent/d.go": {Data: []byte(`package d`)},
		".git/hidden.go":              bad, ".tao/workspaces/w/p.go": bad,
		"bin/generated.go": bad, "dist/generated.go": bad, "build/generated.go": bad, "node_modules/m/m.go": bad,
		"linked/.git": {Data: []byte("gitdir: elsewhere")}, "linked/p.go": bad,
	}
	found, err := scanGitExecSources(tree)
	if err != nil || len(found) != 1 || !strings.Contains(found[0], "internal/p/p.go:") {
		t.Fatalf("scan scope: %v, %v", found, err)
	}
	if _, err := scanGitExecSources(unreadableGitExecFS{tree}); err == nil {
		t.Fatal("unreadable production source silently ignored")
	}
}

type unreadableGitExecFS struct{ fs.FS }

func (f unreadableGitExecFS) ReadFile(path string) ([]byte, error) {
	if path == "internal/p/p.go" {
		return nil, fs.ErrPermission
	}
	return fs.ReadFile(f.FS, path)
}
