package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamseth/tao/internal/cli"
)

func TestReportExitPreservesTypedNoteRunOutcomes(t *testing.T) {
	for code, assigned := range []int{cli.NoteRunCompleted, cli.NoteRunInfrastructure, cli.NoteRunUsage, cli.NoteRunBlocked, cli.NoteRunDecision, cli.NoteRunPlanningRefusal, cli.NoteRunNothingToDo, cli.NoteRunMergePending} {
		if code != assigned {
			t.Fatalf("numeric contract: index=%d value=%d", code, assigned)
		}
		var errOut bytes.Buffer
		err := fmt.Errorf("wrapped: %w", &cli.NoteRunOutcome{Code: code, Cause: errors.New("outcome")})
		if got := reportExit(err, &errOut); got != code || !strings.Contains(errOut.String(), "wrapped: outcome") {
			t.Fatalf("code=%d got=%d stderr=%s", code, got, &errOut)
		}
	}
	merge := &cli.NoteRunOutcome{Code: cli.NoteRunMergePending}
	for _, tc := range []struct {
		err  error
		code int
	}{
		{errors.Join(merge, merge), 7},
		{errors.Join(merge, errors.New("transport")), 1},
		{errors.Join(merge, &cli.NoteRunOutcome{Code: cli.NoteRunDecision}), 1},
	} {
		var output bytes.Buffer
		if got := reportExit(tc.err, &output); got != tc.code {
			t.Fatalf("joined outcome=%d want=%d", got, tc.code)
		}
	}
	var errOut bytes.Buffer
	if reportExit(nil, &errOut) != 0 || errOut.Len() != 0 {
		t.Fatal("nil result changed")
	}
	if reportExit(errors.New("ordinary error"), &errOut) != 1 {
		t.Fatal("untyped result changed")
	}
}

func TestNoteRunUsageExitCodes(t *testing.T) {
	t.Setenv("TAO_DATA_HOME", t.TempDir())
	for _, args := range [][]string{
		{"note", "run"}, {"n", "r"}, {"note", "run", "one", "two"},
		{"n", "r", "one", "--unknown"}, {"note", "run", "one", "--max-slices=bad"},
		{"note", "run", "one", "--agent=invalid"},
	} {
		var out, errOut bytes.Buffer
		if code := run(context.Background(), args, strings.NewReader(""), &out, &errOut); code != 2 || errOut.Len() == 0 {
			t.Fatalf("%v: exit=%d stderr=%s", args, code, &errOut)
		}
	}
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"note", "run", "--help"}, 0}, {[]string{"n", "r", "--help"}, 0},
		{[]string{"run", "--unknown"}, 1}, {[]string{"note", "show"}, 1},
	} {
		var out, errOut bytes.Buffer
		if code := run(context.Background(), tc.args, strings.NewReader(""), &out, &errOut); code != tc.code {
			t.Fatalf("%v: exit=%d stderr=%s", tc.args, code, &errOut)
		}
	}
}

func TestRunBlockerOutcome(t *testing.T) {
	t.Setenv("TAO_DATA_HOME", t.TempDir())
	root := t.TempDir()
	const id = "20260430-1200-run-plan"
	dir := filepath.Join(root, id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Use a throwaway repository: run admission locks the recorded repo
	// root, and the real checkout is held while `tao merge` runs verify.
	repo := t.TempDir()
	init := exec.Command("git", "-C", repo, "init", "-q", "-b", "feature") //nolint:gosec // G204: fixed git command with test paths
	if output, err := init.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}
	for name, data := range map[string]string{
		"state.json":  fmt.Sprintf(`{"schema":"tao.plan.state.v1","status":"blocked","repo":{"root":%q,"branch":"feature"},"workspace":{"strategy":"current"},"plan":{"id":%q,"title":"Run","pending_slices":["001-a"]}}`, repo, id),
		"slices.json": fmt.Sprintf(`{"schema":"tao.plan.slices.v1","plan_id":%q,"slices":[{"id":"001-a","title":"A","status":"blocked","blocker_note":"waiting"}]}`, id),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, machine := range []bool{true, false} {
		var out, diagnostics bytes.Buffer
		args := []string{"--plans-dir", root, "run", fmt.Sprintf("--json=%t", machine), "--execution-mode=current", "--commit-policy=none", "--no-review", id}
		if code := run(t.Context(), args, strings.NewReader(""), &out, &diagnostics); code != 3 {
			t.Fatalf("exit=%d stdout=%s stderr=%s", code, &out, &diagnostics)
		}
		if !machine {
			if strings.Count(diagnostics.String(), "Blocked slice 001-a") != 1 {
				t.Fatal(diagnostics.String())
			}
			continue
		}
		var result struct {
			Status  string
			PlanID  string `json:"plan_id"`
			Blocker struct{ Slice string }
		}
		dec := json.NewDecoder(&out)
		if err := dec.Decode(&result); err != nil || result.Status != "blocked" || result.PlanID != id || result.Blocker.Slice != "001-a" || !errors.Is(dec.Decode(new(any)), io.EOF) {
			t.Fatalf("outcome=%+v err=%v", result, err)
		}
		if strings.Contains(strings.ToLower(diagnostics.String()), "blocked") {
			t.Fatal(diagnostics.String())
		}
	}
}

func TestRunReturnsExitCodes(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"help"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("help exit code = %d, stderr=%q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "Usage:") {
		t.Fatalf("expected help output, got %q", out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"does-not-exist"}, strings.NewReader(""), &out, &errOut); code != 1 {
		t.Fatalf("bad command exit code = %d", code)
	}
	if !strings.Contains(errOut.String(), "unknown command") {
		t.Fatalf("expected error output, got %q", errOut.String())
	}
}
