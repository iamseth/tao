package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/run"
	"github.com/iamseth/tao/internal/term"
	"github.com/iamseth/tao/internal/testenv"
)

func TestRunJSONProgress(t *testing.T) {
	testenv.SkipIfShort(t)
	clearTaoEnv(t)
	t.Setenv("TERM", "xterm-256color")
	f := newRunPlanFixture(t, plan.StatusPlanned, []string{"001-a"}, nil, "001-a", plan.StatusPending)
	size := term.Size{Width: 100, Height: 30}
	out, diagnostics := newFakeRunHeaderTerminalWriter(size), newFakeRunHeaderTerminalWriter(size)
	app := newTestApp(App{Out: out, Err: diagnostics, CommandRunner: func(_ context.Context, _, _ string, args []string, stdout, _ io.Writer) error {
		writeRunGitOutput(stdout, args)
		return nil
	}, ProcessStarter: fakeCLIProcessStarter(t, "agent output", func(string) {
		f.write(plan.StatusCompleted, nil, []string{"001-a"}, "001-a", plan.StatusCompleted)
	})})
	err := app.run(t.Context(), plan.NewFileRepository(f.root), []string{"--json", "--no-run-header=false", "--execution-mode=current", "--commit-policy=none", "--no-review", f.id})
	if err != nil || out.String() != fmt.Sprintf("{\"status\":\"success\",\"plan_id\":%q}\n", f.id) {
		t.Fatalf("out=%q err=%v", out.String(), err)
	}
	if got := diagnostics.String(); !strings.Contains(got, "Running slice 001-a") || strings.Contains(got, eraseTerminalLineSequence) {
		t.Fatalf("progress or header: %q", got)
	}
}

func TestRunJSONOutcomes(t *testing.T) {
	clearTaoEnv(t)
	f := newRunPlanFixture(t, plan.StatusPlanned, []string{"001-a"}, nil, "001-a", plan.StatusPending)
	repo := plan.NewFileRepository(f.root)
	old := executeSinglePlan
	t.Cleanup(func() { executeSinglePlan = old })
	block := &run.BlockedSliceError{PlanID: f.id, SliceID: "001-a", Note: "agent note", Cause: run.ErrCannotStart}
	wrapped := fmt.Errorf("raw wrapper: %w", block)
	for _, tc := range []struct {
		name   string
		cause  error
		status string
		code   int
	}{
		{"partial", nil, "success", 0},
		{"blocked", wrapped, "blocked", 3},
		{"approval", &plan.ApprovalRequiredError{}, "failed", 1},
		{"transport", errors.New("transport"), "failed", 1},
		{"cancel", context.Canceled, "failed", 1},
		{"joined", errors.Join(wrapped, context.Canceled), "failed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			executeSinglePlan = func(_ run.Service, _ context.Context, req run.Request) error {
				if req.MaxSlices != 1 {
					t.Fatal("missing slice limit")
				}
				return tc.cause
			}
			var out bytes.Buffer
			app := newTestApp(App{Out: &out, Err: io.Discard})
			err := app.run(t.Context(), repo, []string{"--json", "--max-slices=1", "--no-review", f.id[:13]})
			var result runOutcome
			if !errors.Is(err, tc.cause) || ExitCode(err) != tc.code || json.Unmarshal(out.Bytes(), &result) != nil || result.Status != tc.status || result.PlanID != f.id || (result.Blocker != nil) != (tc.code == 3) || strings.Contains(out.String(), "raw wrapper") {
				t.Fatalf("out=%q err=%v", out.String(), err)
			}
			if tc.code != 3 {
				return
			}
			if result.Blocker.Note != block.Note || ExitCode(fmt.Errorf("outer: %w", err)) != 3 {
				t.Fatalf("blocked identity or exit: %v", err)
			}
			if ExitCode(errors.Join(err, context.Canceled)) != 1 || ExitCode(classifyNoteRunError(err)) != 1 {
				t.Fatal("blocked exit leaked into cancellation or note run")
			}
		})
	}
}

func TestRunJSONEarlyFailureAndWriter(t *testing.T) {
	clearTaoEnv(t)
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: io.Discard})
	if err := app.run(t.Context(), nil, []string{"--json", "--restart", "--continue", "plan"}); ExitCode(err) != 1 || out.String() != "{\"status\":\"failed\"}\n" {
		t.Fatalf("out=%q err=%v", out.String(), err)
	}
	f := newRunPlanFixture(t, plan.StatusBlocked, []string{"001-a"}, nil, "001-a", plan.StatusBlocked)
	app.Out = failingWriter{io.ErrClosedPipe}
	err := app.run(t.Context(), plan.NewFileRepository(f.root), []string{"--json", f.id})
	if ExitCode(err) != 1 || !ShouldReportError(err) || !errors.Is(err, io.ErrClosedPipe) || !errors.Is(err, run.ErrCannotStart) {
		t.Fatalf("lost joined failure: %v", err)
	}
}
