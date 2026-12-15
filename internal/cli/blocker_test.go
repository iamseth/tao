package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/run"
	"github.com/iamseth/tao/internal/theme"
)

func TestProjectBlocker(t *testing.T) {
	root, base := t.TempDir(), strings.Repeat("a", 40)
	detail := &plan.PlanDetail{}
	detail.State.Plan.ID = "full"
	detail.State.Repo.BaseCommit = base
	detail.Slices.Slices = []plan.Slice{{ID: "one", Status: plan.StatusBlocked, ExecutionRoot: root, ExpectedFiles: []string{"src"}, BlockerNote: "current"}}
	detail.Events = []plan.Event{
		{Type: plan.EventTypeSliceBlocked, SliceID: "one", Command: "old"},
		{Type: plan.EventTypeSliceBlocked, SliceID: "one", Command: "make test", BlockerCategory: "out_of_scope_gate_failure", Paths: []string{"src/a", "owned", "outside"}},
		{Type: plan.EventTypeSliceBlocked, SliceID: "other", Command: "wrong"},
	}
	blocked := run.NewBlockedSliceError(detail, "one", "", nil)
	calls := 0
	var diffErr error
	app := App{CommandRunner: func(_ context.Context, cwd, name string, args []string, stdout, _ io.Writer) error {
		calls++
		if cwd != "" || name != "git" || !slices.Equal(args, []string{"-C", root, "diff", "--name-only", "--no-renames", "-z", base + "..HEAD"}) {
			t.Fatalf("unexpected probe: %s %s %q", cwd, name, args)
		}
		_, err := io.WriteString(stdout, "src/a\x00owned\x00")
		return errors.Join(err, diffErr)
	}}
	project := func() blockerView { return app.projectBlocker(t.Context(), detail, blocked) }
	got := project()
	if calls != 1 || got.Gate != "make test" || got.Note != "current" || got.Log != "" || !slices.Equal(got.Paths, []blockerPath{{"src/a", "expected_files"}, {"owned", "plan_owned"}, {"outside", "outside"}}) {
		t.Fatalf("projection: %+v", got)
	}
	diffErr = errors.New("no diff")
	if got = project(); calls != 2 || got.Paths[1].Scope != "unknown" || got.Paths[0].Scope != "expected_files" {
		t.Fatalf("failed probe: %+v", got)
	}
	for _, tc := range []struct{ root, base, path, scope string }{
		{root, "", "x", "unknown"},
		{root, "--bad", "x", "unknown"},
		{"", base, "x", "unknown"},
		{"relative", base, "x", "unknown"},
		{root + "/missing", base, "x", "unknown"},
		{root, base, "src/a", "expected_files"},
		{root, base, "../escape", "unknown"},
	} {
		detail.State.Repo.BaseCommit = tc.base
		detail.Slices.Slices[0].ExecutionRoot = tc.root
		blocked.Paths = []string{tc.path}
		if got = project(); got.Paths[0].Scope != tc.scope || calls != 2 {
			t.Fatalf("%+v: %+v calls=%d", tc, got, calls)
		}
	}
	blocked.Paths = []string{"owned"}
	detail.Slices.Slices[0].Status = plan.StatusPending
	if got = project(); calls != 2 || got.Paths[0].Scope != "unknown" {
		t.Fatalf("stale block triggered probe: %+v", got)
	}
	detail.Slices.Slices[0].Status = plan.StatusBlocked
	got = app.projectBlocker(t.Context(), nil, blocked)
	if got.Note != "current" || got.Paths[0].Scope != "unknown" || got.Category != "out_of_scope_gate_failure" {
		t.Fatalf("missing detail: %+v", got)
	}
	blocked.Paths = nil
	data, err := json.Marshal(project())
	if err != nil || calls != 2 || strings.Contains(string(data), "null") || !strings.Contains(string(data), `"paths":[]`) {
		t.Fatalf("empty evidence: %s %v", data, err)
	}
}

func TestRenderBlocker(t *testing.T) {
	blocked := &run.BlockedSliceError{PlanID: "p'; echo $HOME", SliceID: "one", Category: "contract_conflict", Gate: "make\ntest", Note: "agent\x1b\u202enote", Log: "log\rfile", Paths: []string{"x\x00y"}}
	view := App{}.projectBlocker(t.Context(), nil, blocked)
	plain := renderBlocker(view, theme.Default().Palette(theme.ProfileNone))
	for _, want := range []string{
		"Blocked slice one",
		"Category: contract_conflict",
		"Gate: make test",
		"x y (unknown)",
		"Agent note: agent note",
		"What you can do",
		"--allow-file PATH", `tao run --continue 'p'\''; echo $HOME'`,
		"Break glass",
		"can change coverage",
		"tao show",
		"Agent log: log file",
	} {
		if strings.Count(plain, want) != 1 {
			t.Fatalf("want %q once in %q", want, plain)
		}
	}
	if strings.ContainsAny(plain, "\x1b\u202e\r\x00") || view.Note != blocked.Note || view.Gate != blocked.Gate {
		t.Fatalf("unsafe display or changed values: %q %+v", plain, view)
	}
	p := theme.Default().Palette(theme.ProfileTrueColor)
	styled := renderBlocker(view, p)
	for _, want := range []string{
		theme.Bold + p.Paint(theme.RoleWarn, "Blocked slice one"),
		p.Paint(theme.RoleWarn, "x y (unknown)"),
		p.Paint(theme.RoleDetailMuted, "Agent note:"),
		p.Paint(theme.RoleDetailSecondary, "agent note"),
		p.Paint(theme.RoleAccent, `tao show 'p'\''; echo $HOME'`),
	} {
		if !strings.Contains(styled, want) {
			t.Fatalf("missing %q in %q", want, styled)
		}
	}
	detail := &plan.PlanDetail{}
	detail.State.Plan.ID = blocked.PlanID
	detail.Slices.Slices = []plan.Slice{{ID: "one", VerificationRepair: &plan.VerificationRepairBinding{}}}
	blocked.Log = ""
	plain = renderBlocker(App{}.projectBlocker(t.Context(), detail, blocked), theme.Default().Palette(theme.ProfileNone))
	if !strings.Contains(plain, "unavailable") || strings.Contains(plain, "--replace-verification-command") || strings.Contains(plain, "Agent log:") {
		t.Fatalf("frozen repair: %s", plain)
	}
}
