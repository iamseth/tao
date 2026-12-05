package gitops

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/iamseth/tao/internal/commandrunner"
	"github.com/iamseth/tao/internal/testenv"
)

func TestRunFixedInvokesRunnerWithFixedArgv(t *testing.T) {
	t.Parallel()
	stdin := strings.NewReader("a\x00b\x00")
	want := errors.New("runner failed")
	var seen struct {
		cwd, name string
		args      []string
		stdin     io.Reader
	}
	runner := func(ctx context.Context, cwd string, name string, args []string, stdout io.Writer, stderr io.Writer) error {
		seen.cwd, seen.name, seen.args = cwd, name, args
		seen.stdin = commandrunner.Stdin(ctx)
		_, _ = io.WriteString(stdout, "out \n\n")
		_, _ = io.WriteString(stderr, " err\x00\n")
		return want
	}
	stdout, stderr, err := RunFixed(context.Background(), runner, "/repo/root", stdin, "check-attr", "--stdin", "-z", "conflict-marker-size")
	// errors.Is plus a nil Unwrap proves the runner error came back as-is.
	if !errors.Is(err, want) || errors.Unwrap(err) != nil {
		t.Fatalf("err = %v, want the runner error unwrapped", err)
	}
	if seen.cwd != "" || seen.name != "git" {
		t.Fatalf("cwd=%q name=%q, want cwd \"\" name \"git\"", seen.cwd, seen.name)
	}
	wantArgs := []string{"-C", "/repo/root", "check-attr", "--stdin", "-z", "conflict-marker-size"}
	if !reflect.DeepEqual(seen.args, wantArgs) {
		t.Fatalf("args = %q, want %q", seen.args, wantArgs)
	}
	if seen.stdin != stdin {
		t.Fatalf("Stdin(ctx) = %v, want the supplied reader", seen.stdin)
	}
	if stdout != "out \n\n" || stderr != " err\x00\n" {
		t.Fatalf("stdout=%q stderr=%q, want verbatim writes", stdout, stderr)
	}
}

func TestRunFixedNilStdinLeavesContextStdinUnset(t *testing.T) {
	t.Parallel()
	runner := func(ctx context.Context, _ string, _ string, _ []string, _ io.Writer, _ io.Writer) error {
		if got := commandrunner.Stdin(ctx); got != nil {
			t.Errorf("Stdin(ctx) = %v, want nil", got)
		}
		return nil
	}
	if _, _, err := RunFixed(context.Background(), runner, "/repo", nil, "status"); err != nil {
		t.Fatal(err)
	}
}

func TestRunFixedNilRunnerUsesRealGit(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	root, _, _, _ := commitSeriesRepository(t)
	stdout, stderr, err := RunFixed(context.Background(), nil, root, nil, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		t.Fatalf("RunFixed: %v\n%s", err, stderr)
	}
	if stdout != "true\n" || stderr != "" {
		t.Fatalf("stdout=%q stderr=%q, want \"true\\n\" and empty stderr", stdout, stderr)
	}
	var buf bytes.Buffer
	buf.WriteString("unused")
	if _, _, err := RunFixed(context.Background(), nil, t.TempDir(), &buf, "rev-parse", "--is-inside-work-tree"); err == nil {
		t.Fatal("rev-parse outside a repository succeeded")
	}
}
