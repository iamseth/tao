package merge

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/iamseth/tao/internal/commandrunner"
	"github.com/iamseth/tao/internal/testenv"
)

// recordingGitRunner captures one fixed-Git invocation for the boundary and
// check-attr paths.
type recordingGitRunner struct {
	cwd, name string
	args      []string
	stdin     []byte
	stdinErr  error
}

func (r *recordingGitRunner) runner(stdout, stderr string, err error) func(context.Context, string, string, []string, io.Writer, io.Writer) error {
	return func(ctx context.Context, cwd string, name string, args []string, out io.Writer, errOut io.Writer) error {
		r.cwd, r.name, r.args = cwd, name, args
		if in := commandrunner.Stdin(ctx); in != nil {
			r.stdin, r.stdinErr = io.ReadAll(in)
		}
		_, _ = io.WriteString(out, stdout)
		_, _ = io.WriteString(errOut, stderr)
		return err
	}
}

func TestRunGitBoundaryCommandFailureCombinesStreams(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("exit status 128")
	rec := &recordingGitRunner{}
	output, err := runGitBoundaryCommand(context.Background(), rec.runner("out ", "err\n", sentinel), "/repo", "rev-parse", "--absolute-git-dir")
	if output != "" {
		t.Fatalf("output = %q, want empty on failure", output)
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want wrapped sentinel", err)
	}
	if want := "git rev-parse --absolute-git-dir: exit status 128: out err"; err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
	if rec.cwd != "" || rec.name != "git" {
		t.Fatalf("cwd=%q name=%q, want cwd \"\" name \"git\"", rec.cwd, rec.name)
	}
	if want := []string{"-C", "/repo", "rev-parse", "--absolute-git-dir"}; !reflect.DeepEqual(rec.args, want) {
		t.Fatalf("args = %q, want %q", rec.args, want)
	}
}

func TestRunGitBoundaryCommandSuccessReturnsUntrimmedOutput(t *testing.T) {
	t.Parallel()
	rec := &recordingGitRunner{}
	output, err := runGitBoundaryCommand(context.Background(), rec.runner("  /repo/.git\n\n", "", nil), "/repo", "rev-parse", "--absolute-git-dir")
	if err != nil {
		t.Fatal(err)
	}
	if output != "  /repo/.git\n\n" {
		t.Fatalf("output = %q, want untrimmed stdout", output)
	}
}

func TestRunGitBoundaryCommandRealGitFailureShape(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	_, err := runGitBoundaryCommand(context.Background(), nil, t.TempDir(), "rev-parse", "--absolute-git-dir")
	if err == nil {
		t.Fatal("rev-parse outside a repository succeeded")
	}
	if !strings.HasPrefix(err.Error(), "git rev-parse --absolute-git-dir: exit status 128: fatal: ") {
		t.Fatalf("err = %q, want the `git ...: exit status 128: fatal: ...` shape", err.Error())
	}
}

func TestGitBoundaryPathResolvesRelativeOutput(t *testing.T) {
	t.Parallel()
	rec := &recordingGitRunner{}
	path, err := gitBoundaryPath(context.Background(), rec.runner(" .git/worktrees/wt \n", "", nil), "/repo", "--absolute-git-dir")
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Clean("/repo/.git/worktrees/wt") {
		t.Fatalf("path = %q", path)
	}
	if want := []string{"-C", "/repo", "rev-parse", "--absolute-git-dir"}; !reflect.DeepEqual(rec.args, want) {
		t.Fatalf("args = %q, want %q", rec.args, want)
	}
}

func TestGitBoundaryDirsRejectsOneLineAnswer(t *testing.T) {
	t.Parallel()
	rec := &recordingGitRunner{}
	_, _, err := gitBoundaryDirs(context.Background(), rec.runner("/repo/.git\n", "", nil), "/repo")
	if err == nil || err.Error() != "resolve gitdirs: git returned 1 paths, want 2" {
		t.Fatalf("err = %v, want the two-path message", err)
	}
	if want := []string{"-C", "/repo", "rev-parse", "--absolute-git-dir", "--path-format=absolute", "--git-common-dir"}; !reflect.DeepEqual(rec.args, want) {
		t.Fatalf("args = %q, want %q", rec.args, want)
	}
}

func TestGitBoundaryDirsResolvesRelativePaths(t *testing.T) {
	t.Parallel()
	rec := &recordingGitRunner{}
	gitDir, commonDir, err := gitBoundaryDirs(context.Background(), rec.runner(".git/worktrees/wt\n/common/.git\n", "", nil), "/repo")
	if err != nil {
		t.Fatal(err)
	}
	if gitDir != filepath.Clean("/repo/.git/worktrees/wt") || commonDir != filepath.Clean("/common/.git") {
		t.Fatalf("dirs = %q, %q", gitDir, commonDir)
	}
}

func checkAttrRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestEffectiveConflictMarkerSizesFromSendsPathsOverStdin(t *testing.T) {
	t.Parallel()
	root := checkAttrRoot(t)
	paths := []string{"a.txt", "dir/with\nnewline", "bin\xff"}
	var response bytes.Buffer
	for i, path := range paths {
		response.WriteString(path)
		response.WriteByte(0)
		response.WriteString("conflict-marker-size")
		response.WriteByte(0)
		response.WriteString([]string{"unspecified", "12", "0"}[i])
		response.WriteByte(0)
	}
	for _, cached := range []bool{false, true} {
		rec := &recordingGitRunner{}
		sizes, err := effectiveConflictMarkerSizesFrom(context.Background(), rec.runner(response.String(), "", nil), root, paths, cached)
		if err != nil {
			t.Fatal(err)
		}
		if want := []int{defaultConflictMarkerSize, 12, defaultConflictMarkerSize}; !reflect.DeepEqual(sizes, want) {
			t.Fatalf("cached=%v sizes = %v, want %v", cached, sizes, want)
		}
		wantArgs := []string{"-C", root, "check-attr", "-z"}
		if cached {
			wantArgs = append(wantArgs, "--cached")
		}
		wantArgs = append(wantArgs, "--stdin", "conflict-marker-size")
		if !reflect.DeepEqual(rec.args, wantArgs) {
			t.Fatalf("cached=%v args = %q, want %q", cached, rec.args, wantArgs)
		}
		if rec.stdinErr != nil {
			t.Fatal(rec.stdinErr)
		}
		if want := "a.txt\x00dir/with\nnewline\x00bin\xff\x00"; string(rec.stdin) != want {
			t.Fatalf("cached=%v stdin = %q, want %q", cached, rec.stdin, want)
		}
	}
}

func TestEffectiveConflictMarkerSizesFromWrapsRunnerError(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("exit status 128")
	rec := &recordingGitRunner{}
	_, err := effectiveConflictMarkerSizesFrom(context.Background(), rec.runner("", "fatal: nope\n", sentinel), checkAttrRoot(t), []string{"a.txt"}, false)
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want wrapped sentinel", err)
	}
	if want := "inspect effective conflict-marker sizes: exit status 128"; err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
}

func TestEffectiveConflictMarkerSizesFromRejectsMalformedResponses(t *testing.T) {
	t.Parallel()
	root := checkAttrRoot(t)
	cases := []struct {
		name, response, want string
	}{
		{"missing trailing NUL", "a.txt\x00conflict-marker-size\x007", "inspect effective conflict-marker sizes: malformed git check-attr output"},
		{"incomplete", "a.txt\x00conflict-marker-size\x00", "inspect effective conflict-marker sizes: incomplete git check-attr output"},
		{"mismatched path", "b.txt\x00conflict-marker-size\x007\x00", "inspect effective conflict-marker sizes: mismatched git check-attr output"},
		{"mismatched attribute", "a.txt\x00other\x007\x00", "inspect effective conflict-marker sizes: mismatched git check-attr output"},
	}
	for _, tc := range cases {
		rec := &recordingGitRunner{}
		_, err := effectiveConflictMarkerSizesFrom(context.Background(), rec.runner(tc.response, "", nil), root, []string{"a.txt"}, false)
		if err == nil || err.Error() != tc.want {
			t.Fatalf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}
