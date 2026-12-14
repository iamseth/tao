package issueprovider_test

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func TestAdapterIsolation(t *testing.T) {
	if err := checkAdapterImports(os.DirFS("../..")); err != nil {
		t.Fatal(err)
	}
}

func inTree(name, root string) bool {
	return name == root || strings.HasPrefix(name, root+"/")
}

func checkAdapterImports(root fs.FS) error {
	const adapters = "internal/issueprovider/adapters"
	return fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name == "." {
				return nil
			}
			if !inTree(name, "internal") && !inTree(name, "cmd") {
				return fs.SkipDir
			}
			// Linked worktrees have a .git file rather than a directory.
			if _, err := fs.Lstat(root, name+"/.git"); err == nil {
				return fs.SkipDir
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		}
		if !entry.Type().IsRegular() || path.Dir(name) == "." || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}

		src, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir := path.Dir(name)
		if inTree(dir, adapters) || inTree(dir, "internal/cli") {
			return nil
		}
		for _, spec := range file.Imports {
			target, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if inTree(target, "github.com/iamseth/tao/"+adapters) {
				return fmt.Errorf("%s: concrete tracker import %q outside adapters or CLI", name, target)
			}
		}
		return nil
	})
}

func TestAdapterImportGuard(t *testing.T) {
	const provider = "github.com/iamseth/tao/internal/issueprovider"
	const adapter = provider + "/adapters/example"
	for _, tc := range []struct {
		file, alias, target string
		forbidden           bool
	}{
		{"internal/issue/model.go", "", adapter, true},
		{"internal/run/start.go", "tracker", adapter + "/client", true},
		{"internal/issueprovider/contracts.go", "_", adapter, true},
		{"internal/issueprovider/contracttest/check.go", ".", provider + "/adapters", true},
		{"cmd/tao/main.go", "", adapter, true},
		{"internal/client/api.go", "", adapter, true},
		{"internal/issueprovider/adapters2/api.go", "", adapter, true},
		{"internal/run/start.go", "", provider, false},
		{"internal/run/start.go", "", provider + "/adaptersupport", false},
		{"internal/issueprovider/adapters/example/api.go", "", adapter + "/client", false},
		{"internal/cli/setup.go", "tracker", adapter, false},
		{"internal/run/start_test.go", "", adapter, false},
	} {
		source := "//go:build hypothetical\n\npackage p\nimport " + tc.alias + " `" + tc.target + "`\n"
		files := fstest.MapFS{tc.file: {Data: []byte(source)}}
		err := checkAdapterImports(files)
		if !tc.forbidden && err != nil {
			t.Errorf("%s importing %s: %v", tc.file, tc.target, err)
		}
		if tc.forbidden && (err == nil || !strings.Contains(err.Error(), tc.file) || !strings.Contains(err.Error(), tc.target)) {
			t.Errorf("want violation for %s importing %s, got %v", tc.file, tc.target, err)
		}
	}
}

func TestAdapterScanBoundaries(t *testing.T) {
	files := fstest.MapFS{
		"internal/link.go":  {Mode: fs.ModeSymlink, Data: []byte("../bad.go")},
		"bad.go":            {Data: []byte("invalid")},
		"cmd/nested/.git":   {},
		"cmd/nested/bad.go": {Data: []byte("invalid")},
	}
	if err := checkAdapterImports(files); err != nil {
		t.Fatal(err)
	}
	files["internal/bad.go"] = &fstest.MapFile{Data: []byte("package p\nimport (")}
	if err := checkAdapterImports(files); err == nil || !strings.Contains(err.Error(), "internal/bad.go") {
		t.Fatalf("expected parse error, got %v", err)
	}
}
