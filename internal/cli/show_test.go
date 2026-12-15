package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/iamseth/tao/internal/gitops"
	mergepkg "github.com/iamseth/tao/internal/merge"
	"github.com/iamseth/tao/internal/monitor"
	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/promptcapture"
	"github.com/iamseth/tao/internal/rework"
	"github.com/iamseth/tao/internal/run"
	"github.com/iamseth/tao/internal/runstatus"
	"github.com/iamseth/tao/internal/taodata"
	"github.com/iamseth/tao/internal/testenv"
	"github.com/iamseth/tao/internal/theme"
	"github.com/iamseth/tao/internal/tui"
	planview "github.com/iamseth/tao/internal/view"
)

func TestBlockerJSONParity(t *testing.T) {
	clearTaoEnv(t)
	f := newRunPlanFixture(t, plan.StatusBlocked, []string{"001-a"}, nil, "001-a", plan.StatusBlocked)
	detail, err := plan.NewFileRepository(f.root).ResolvePlan(t.Context(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	repo := fakeRepository{details: map[string]*plan.PlanDetail{f.id: detail}}
	slice := runSliceByID(detail, "001-a")
	slice.BlockerNote = "current note"
	slice.ExecutionRoot = t.TempDir()
	slice.ExpectedFiles = []string{"src"}
	detail.State.Repo.BaseCommit = strings.Repeat("a", 40)
	detail.Events = []plan.Event{
		{Type: plan.EventTypeSliceBlocked, SliceID: slice.ID, Command: "stale"},
		{Type: plan.EventTypeSliceBlocked, SliceID: slice.ID, Command: "make test", BlockerCategory: "out_of_scope_gate_failure", Paths: []string{"src/a", "owned", "other"}},
		{Type: plan.EventTypeSliceBlocked, SliceID: "002-b", Command: "unrelated"},
	}
	old := executeSinglePlan
	t.Cleanup(func() { executeSinglePlan = old })
	executeSinglePlan = func(run.Service, context.Context, run.Request) error {
		return run.NewBlockedSliceError(detail, slice.ID, "live.log", run.ErrCannotStart)
	}
	var out bytes.Buffer
	var diffErr error
	calls := 0
	app := newTestApp(App{Out: &out, Err: io.Discard, CommandRunner: func(_ context.Context, _, name string, args []string, stdout, _ io.Writer) error {
		if name != "git" || !strings.Contains(strings.Join(args, " "), "diff --name-only") {
			t.Fatalf("unexpected command %s %q", name, args)
		}
		calls++
		_, err := io.WriteString(stdout, "owned\x00")
		return errors.Join(err, diffErr)
	}})
	snapshot := func() string {
		data, err := json.Marshal([]any{detail.State, detail.Slices, detail.Events})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	show := func(wantCalls int) *blockerView {
		t.Helper()
		before := snapshot()
		want := plan.Derive(detail, time.Now()).NextAction
		out.Reset()
		calls = 0
		if err := app.show(t.Context(), repo, []string{"--json", f.id}); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Blocker *blockerView        `json:"blocker"`
			Next    plan.PlanNextAction `json:"next_action"`
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if calls != wantCalls || before != snapshot() || !reflect.DeepEqual(result.Next, want) {
			t.Fatalf("probes=%d mutated=%v next=%+v want=%+v", calls, before != snapshot(), result.Next, want)
		}
		return result.Blocker
	}
	for _, scope := range []string{"plan_owned", "unknown"} {
		if scope == "unknown" {
			diffErr = errors.New("diff unavailable")
		}
		out.Reset()
		if err := app.run(t.Context(), repo, []string{"--json", "--no-review", f.id}); ExitCode(err) != 3 {
			t.Fatalf("run: %v", err)
		}
		var live runOutcome
		if err := json.Unmarshal(out.Bytes(), &live); err != nil || live.Blocker == nil || live.Blocker.Log != "live.log" {
			t.Fatalf("run: %s (%v)", out.String(), err)
		}
		live.Blocker.Log = ""
		got := show(1)
		if !reflect.DeepEqual(got, live.Blocker) || got.Gate != "make test" || got.Note != slice.BlockerNote || len(got.Remedies) == 0 || len(got.Paths) != 3 || got.Paths[1].Scope != scope {
			t.Fatalf("show=%+v run=%+v", got, live.Blocker)
		}
	}
	detail.Events = append(detail.Events, plan.Event{Type: plan.EventTypeSliceBlocked, SliceID: slice.ID, Paths: []string{"src/a"}})
	if got := show(0); got == nil || len(got.Paths) != 1 || got.Paths[0].Scope != "expected_files" {
		t.Fatalf("expected path: %+v", got)
	}
	detail.Events = append(detail.Events, plan.Event{Type: plan.EventTypeSliceBlocked, SliceID: slice.ID})
	if got := show(0); got == nil || got.Gate != "" || got.Category != "" || len(got.Paths) != 0 || got.Note != slice.BlockerNote {
		t.Fatalf("legacy block: %+v", got)
	}
	detail.State.Status, slice.Status = plan.StatusInProgress, plan.StatusInProgress
	if show(0) != nil || strings.Contains(out.String(), `"blocker":`) {
		t.Fatal("historical blocker after unblock")
	}
}

func TestShowLiveRunnableWorkspace(t *testing.T) {
	testenv.SkipIfShort(t)
	repoRoot := newCLICommitRepo(t)
	root := filepath.Join(t.TempDir(), "linked")
	runCLICommitGit(t, repoRoot, "worktree", "add", "-b", "feature/show", root)
	base, err := gitops.NewClient(root, nil).RevParse(context.Background(), "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"matching", "drift", "error", "cleaned", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			detail := &plan.PlanDetail{State: plan.State{Status: plan.StatusPlanned, Repo: plan.Repo{Root: repoRoot}, Plan: plan.PlanState{ID: "plan-a", PendingSlices: []string{"001"}}, Workspace: &plan.Workspace{Strategy: plan.WorkspaceStrategyWorktree, Path: root, Branch: "feature/show", HeadSHA: base, LifecycleStatus: plan.WorkspaceStatusReady}}, Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "001", Status: plan.StatusPending}}}}
			want := "the next pending slice is runnable"
			switch scenario {
			case "drift":
				detail.State.Workspace.HeadSHA = "stale"
				want = "tao workspace adopt plan-a"
			case "error":
				detail.State.Repo.Root = filepath.Join(t.TempDir(), "unavailable")
			case "cleaned":
				detail.State.Workspace.LifecycleStatus = plan.WorkspaceStatusCleaned
				want = "tao workspace prepare plan-a"
			case "missing":
				detail.State.Workspace.Path = filepath.Join(t.TempDir(), "missing")
				want = "tao workspace prepare plan-a"
			}
			for _, structured := range []bool{false, true} {
				var out bytes.Buffer
				args := []string{"plan-a"}
				if structured {
					args = append(args, "--json")
				}
				app := newTestApp(App{Out: &out, Err: &out})
				if err := app.show(context.Background(), fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}, args); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out.String(), want) {
					t.Fatalf("json=%t: %s", structured, out.String())
				}
				if structured {
					var payload planview.ShowPayload
					if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
						t.Fatal(err)
					}
					if scenario == "drift" || scenario == "cleaned" || scenario == "missing" {
						if payload.NextAction.Primary.Kind != plan.PlanActionNone || payload.NextAction.Primary.Class != plan.PlanActionClassRecovery || payload.NextAction.Primary.Command != want {
							t.Fatalf("action=%+v", payload.NextAction)
						}
					}
				} else if !strings.Contains(out.String(), "Next:") {
					t.Fatal(out.String())
				}
			}
		})
	}
}

func TestShowCapturedPromptPointer(t *testing.T) {
	fixture := newRunPlanFixture(t, plan.StatusPlanned, []string{"001-a"}, nil, "001-a", plan.StatusPending)
	for _, captured := range []bool{false, true} {
		if captured {
			writeLogPrompt(t, promptcapture.Dir(fixture.dir), "private prompt")
		}
		for _, structured := range []bool{false, true} {
			var out bytes.Buffer
			args := []string{"--plans-dir", fixture.root, "show", fixture.id}
			want := "Prompts: 1 captured (tao log --prompts " + fixture.id + ")"
			if structured {
				args = append(args, "--json")
				want = `"prompt_capture"`
			}
			if err := (newTestApp(App{Out: &out, Err: &out})).Run(context.Background(), args); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), want) != captured {
				t.Fatalf("captured=%t json=%t: %s", captured, structured, out.String())
			}
			if strings.Contains(out.String(), "private prompt") {
				t.Fatal("show exposed prompt body")
			}
		}
	}
}

func TestShowPrintsElapsedAndSliceRows(t *testing.T) {
	started := time.Date(2026, 4, 27, 18, 0, 0, 0, time.UTC)
	completed := started.Add(90 * time.Second)
	planCreated := started.Add(2*time.Minute + 5*time.Second)
	var out bytes.Buffer
	repo := fakeRepository{details: map[string]*plan.PlanDetail{
		"20260427-1810": {
			State: plan.State{
				Status:    plan.StatusCompleted,
				CreatedAt: planCreated,
				Repo:      plan.Repo{Name: "repo", Branch: "main"},
				Plan: plan.PlanState{
					ID:     "20260427-1810-example",
					Title:  "Example Plan",
					Timing: plan.PlanTiming{StartedAt: &started},
				},
			},
			Slices: plan.SlicesFile{Slices: []plan.Slice{{
				ID:     "001-example",
				Title:  "Example slice",
				Status: plan.StatusCompleted,
				Goal:   "Render the planned slice work in show output while keeping long summary text aligned under a stable summary indentation for terminal readability.",
				Timing: plan.SliceTiming{StartedAt: &started, CompletedAt: &completed},
			}, {
				ID:     "002-empty-goal",
				Title:  "Empty goal slice",
				Status: plan.StatusPending,
			}}},
			PlanningSession: plan.PlanningSessionArtifacts{Stats: &plan.PlanningSessionStats{
				SessionID:         "planning-session-123",
				PlanningStartedAt: &started,
				ProviderID:        "test-provider",
				ModelID:           "gpt-5.5",
				TotalTokens:       12345,
				TotalMessages:     17,
				Cost:              0.0567,
			}},
		},
	}}

	err := newTestApp(App{Out: &out, Err: &out}).show(context.Background(), repo, []string{"20260427-1810"})
	if err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"Example Plan", "Elapsed: 1m30s", "Planning Session:", "Duration: 2m05s", "Tokens: 12345", "Messages: 17", "Model: gpt-5.5", "Provider: test-provider", "Cost: $0.0567", "Session ID: planning-session-123", "001-example", "Example slice", "Summary:   Render the planned slice work in show output while keeping long summary", "             text aligned under a stable summary indentation for terminal", "             readability.", "002-empty-goal  Empty goal slice"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in output:\n%s", want, text)
		}
	}
	foundEmptyGoalPlaceholder := false
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Contains(line, "Summary:") && strings.HasSuffix(line, " -") {
			foundEmptyGoalPlaceholder = true
		}
	}
	if !foundEmptyGoalPlaceholder {
		t.Fatalf("expected empty slice goal placeholder in output:\n%s", text)
	}
}

func TestRenderShowSliceRulings(t *testing.T) {
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	started := now.Add(-2 * time.Minute)
	completed := now.Add(-time.Minute)
	slice := plan.Slice{
		ID: "001-example", Title: "Example slice", Status: plan.StatusCompleted,
		Goal: "Render slice details.",
		Notes: "Ordinary implementation notes.\n" +
			"Ruling: Use the existing helper to preserve the established slice rendering contract without adding a new API.\n" +
			"More ordinary notes.\nRuling: Keep the existing symbol name.\n",
		Timing: plan.SliceTiming{StartedAt: &started, CompletedAt: &completed},
	}
	var out bytes.Buffer
	if err := renderShowSlice(&out, slice, now, theme.Palette{}); err != nil {
		t.Fatal(err)
	}
	want := "completed  001-example  Example slice\n" +
		"  Duration:  1m00s\n" +
		"  Started:   2m\n" +
		"  Completed: 1m\n" +
		"  Summary:   Render slice details.\n" +
		"  Rulings:\n" +
		"           Use the existing helper to preserve the established slice rendering\n" +
		"           contract without adding a new API.\n" +
		"           Keep the existing symbol name.\n"
	if got := out.String(); got != want {
		t.Fatalf("slice output = %q, want %q", got, want)
	}
}

func TestRenderShowSliceWithoutRulingsUnchanged(t *testing.T) {
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	started := now.Add(-2 * time.Minute)
	completed := now.Add(-time.Minute)
	slice := plan.Slice{
		ID: "001-example", Title: "Example slice", Status: plan.StatusCompleted,
		Goal:   "Render the planned slice work in show output while keeping long summary text aligned under a stable summary indentation for terminal readability.",
		Notes:  "Ordinary implementation notes.\nVerification passed.",
		Timing: plan.SliceTiming{StartedAt: &started, CompletedAt: &completed},
	}
	var out bytes.Buffer
	if err := renderShowSlice(&out, slice, now, theme.Palette{}); err != nil {
		t.Fatal(err)
	}
	want := "completed  001-example  Example slice\n" +
		"  Duration:  1m00s\n" +
		"  Started:   2m\n" +
		"  Completed: 1m\n" +
		"  Summary:   Render the planned slice work in show output while keeping long summary\n" +
		"             text aligned under a stable summary indentation for terminal\n" +
		"             readability.\n"
	if got := out.String(); got != want || strings.Contains(got, "Rulings:") || strings.Contains(got, "Amendments:") {
		t.Fatalf("legacy slice output = %q, want %q", got, want)
	}
}

func TestRenderShowSliceAmendments(t *testing.T) {
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	started := now.Add(-2 * time.Minute)
	slice := plan.Slice{
		ID: "001-example", Title: "Example slice", Status: plan.StatusBlocked,
		Goal:        "Render slice details.",
		Notes:       "Ruling: Keep the existing symbol name.\n",
		BlockerNote: "Missing expected file.",
		Amendments: []plan.SliceAmendment{
			{
				AmendedAt: now.Add(-90 * time.Second),
				Fields:    []string{"expected_files", "tasks"},
				Reason:    "Allow the theme helper file so the blocked slice can continue without hand-editing slices.json.",
			},
			{
				AmendedAt:            now.Add(-30 * time.Second),
				Fields:               []string{"goal"},
				Reason:               "Narrow the goal.",
				VerificationCommands: []plan.VerificationCommandReplacement{{Old: "old", New: "new"}},
			},
		},
		Timing: plan.SliceTiming{StartedAt: &started},
	}
	var out bytes.Buffer
	if err := renderShowSlice(&out, slice, now, theme.Palette{}); err != nil {
		t.Fatal(err)
	}
	want := "blocked  001-example  Example slice\n" +
		"  Duration:  2m00s\n" +
		"  Started:   2m\n" +
		"  Completed: -\n" +
		"  Summary:   Render slice details.\n" +
		"  Rulings:\n" +
		"           Keep the existing symbol name.\n" +
		"  Amendments:\n" +
		"              2026-09-26T11:58:30Z [expected_files, tasks]: Allow the theme helper\n" +
		"              file so the blocked slice can continue without hand-editing slices.json.\n" +
		"              2026-09-26T11:59:30Z [goal]: Narrow the goal.; old -> new\n" +
		"  Blocker Reason: Missing expected file.\n"
	if got := out.String(); got != want {
		t.Fatalf("slice output = %q, want %q", got, want)
	}
}

func TestRenderPlanDetailUsesLifecycleStatusProjection(t *testing.T) {
	now := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	detail := &plan.PlanDetail{
		State: plan.State{
			Status: plan.StatusReviewed,
			Plan: plan.PlanState{
				ID:          "plan-a",
				Title:       "Plan A",
				PullRequest: &plan.PullRequest{Number: 42, HeadSHA: "head123"},
			},
		},
		Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "001-a", Status: plan.StatusCompleted}}},
	}
	plan.SetPersistedReview(detail, plan.PlanReview{Status: plan.ReviewStatusCompleted, Verdict: plan.ReviewVerdictApprove, Head: "head123"})

	var out bytes.Buffer
	if err := (newTestApp(App{})).renderPlanDetail(&out, planview.Plan{Detail: detail, Derived: plan.Derive(detail, now), Now: now}); err != nil {
		t.Fatal(err)
	}
	text := stripANSI(out.String())
	if !strings.Contains(text, "Status: completed\n") || strings.Contains(text, "Status: reviewed\n") {
		t.Fatalf("detail did not use projected lifecycle status:\n%s", text)
	}
	if detail.State.Status != plan.StatusReviewed {
		t.Fatalf("render mutated persisted status to %q", detail.State.Status)
	}
}

func TestRenderPlanDetailShowsCurrentRunAbort(t *testing.T) {
	for _, kind := range []string{plan.RunAbortKindCanceled, ""} {
		t.Run("kind="+kind, func(t *testing.T) {
			now := time.Date(2026, 10, 3, 19, 0, 0, 0, time.UTC)
			detail := &plan.PlanDetail{Events: []plan.Event{{Type: plan.EventTypeRunAborted, AbortKind: kind, Timestamp: now, Message: "driver stopped"}}}
			wantKind := kind
			if wantKind == "" {
				wantKind = "other"
			}
			for _, superseded := range []bool{false, true} {
				if superseded {
					detail.Events = append(detail.Events, plan.Event{Type: plan.EventTypeRunContext, Timestamp: now.Add(time.Second)})
				}
				var out bytes.Buffer
				if err := (newTestApp(App{})).renderPlanDetail(&out, planview.Plan{Detail: detail, Now: now}); err != nil {
					t.Fatal(err)
				}
				want := "Last run exited (" + wantKind + ") at 2026-10-03T19:00:00Z: driver stopped"
				if !superseded && !strings.Contains(out.String(), want) {
					t.Fatalf("missing %q:\n%s", want, out.String())
				}
				if superseded && strings.Contains(out.String(), "Last run exited") {
					t.Fatalf("superseded exit shown:\n%s", out.String())
				}
			}
		})
	}
}

func TestRenderPlanDetailUsesHumanTimestamps(t *testing.T) {
	now := time.Date(2026, 5, 25, 12, 0, 0, 0, time.UTC)
	started := now.Add(-2 * time.Hour)
	completed := now.Add(-30 * time.Minute)
	lastActivity := now.Add(-25 * time.Hour)
	var out bytes.Buffer
	detail := &plan.PlanDetail{
		State: plan.State{
			Status: plan.StatusCompleted,
			Repo:   plan.Repo{Name: "repo", Branch: "main"},
			Plan: plan.PlanState{
				ID:    "20260525-1000-example",
				Title: "Example Plan",
				Timing: plan.PlanTiming{
					StartedAt:      &started,
					CompletedAt:    &completed,
					LastActivityAt: &lastActivity,
				},
			},
		},
		Slices: plan.SlicesFile{Slices: []plan.Slice{{
			ID:     "001-example",
			Title:  "Example slice",
			Status: plan.StatusCompleted,
			Goal:   "Example goal",
			Timing: plan.SliceTiming{StartedAt: &started, CompletedAt: &completed},
		}}},
	}

	if err := (newTestApp(App{})).renderPlanDetail(&out, planview.Plan{Detail: detail, Derived: plan.DerivedPlan{Elapsed: 90 * time.Minute}, Now: now}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"Started: 2h", "Completed: 30m", "Last Activity: 2026-05-24", "Started:   2h", "Completed: 30m"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in output:\n%s", want, text)
		}
	}
	if strings.Contains(text, "10:00:00") {
		t.Fatalf("expected compact timestamps, got:\n%s", text)
	}
}

func TestShowPlanningSessionUnavailableStates(t *testing.T) {
	planCreated := time.Date(2026, 4, 27, 18, 2, 5, 0, time.UTC)
	planningStarted := planCreated.Add(-2*time.Minute - 5*time.Second)
	repo := fakeRepository{details: map[string]*plan.PlanDetail{
		"missing": {State: plan.State{Status: plan.StatusPlanned, CreatedAt: planCreated, Plan: plan.PlanState{ID: "missing", Title: "Missing Stats"}}},
		"suspect": {
			State: plan.State{Status: plan.StatusPlanned, CreatedAt: planCreated, Plan: plan.PlanState{ID: "suspect", Title: "Suspect Stats"}},
			PlanningSession: plan.PlanningSessionArtifacts{Stats: &plan.PlanningSessionStats{
				PlanningStartedAt:    &planningStarted,
				CaptureSuspect:       true,
				CaptureSuspectReason: "stale planning session",
				TotalTokens:          99999,
				TotalMessages:        88,
			}},
		},
	}}

	var missingOut bytes.Buffer
	if err := (newTestApp(App{Out: &missingOut, Err: &missingOut})).show(context.Background(), repo, []string{"missing"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(missingOut.String(), "Planning Session:") {
		t.Fatalf("expected missing planning stats to stay quiet, got:\n%s", missingOut.String())
	}

	var suspectOut bytes.Buffer
	if err := (newTestApp(App{Out: &suspectOut, Err: &suspectOut})).show(context.Background(), repo, []string{"suspect"}); err != nil {
		t.Fatal(err)
	}
	text := suspectOut.String()
	if !strings.Contains(text, "Planning Session:") || !strings.Contains(text, "Unavailable: stale planning session") {
		t.Fatalf("expected suspect unavailable state, got:\n%s", text)
	}
	for _, hidden := range []string{"99999", "88"} {
		if strings.Contains(text, hidden) {
			t.Fatalf("expected suspect metrics to be hidden, got:\n%s", text)
		}
	}
}

func TestShowTelemetryTextAndJSON(t *testing.T) {
	detail := &plan.PlanDetail{State: plan.State{Status: plan.StatusPlanned, Plan: plan.PlanState{ID: "plan-a"}}}
	for _, metrics := range []plan.AgentMetrics{
		{Role: plan.AgentRoleExecution, Availability: plan.AgentMetricsReported, SessionID: "session-secret", TotalTokensPresent: true, CostPresent: true, Status: plan.StatusCompleted},
		{Role: plan.AgentRoleReview, Availability: plan.AgentMetricsPartial, SessionID: "session-secret", OutputTokens: 12, TotalTokens: 12, Cost: 0.25, Result: "failed"},
		{Role: "untrusted-role-secret", Availability: plan.AgentMetricsUnavailable},
		{TotalTokens: 3, Cost: 0.5},
	} {
		detail.Events = append(detail.Events, plan.Event{Type: plan.EventTypeAgentMetrics, Metrics: &metrics})
	}
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
	var text, structured bytes.Buffer
	if err := (newTestApp(App{Out: &text})).show(context.Background(), repo, []string{"plan-a"}); err != nil {
		t.Fatal(err)
	}
	if err := (newTestApp(App{Out: &structured})).show(context.Background(), repo, []string{"--json", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	var payload planview.ShowPayload
	if err := json.Unmarshal(structured.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(payload.Telemetry, planview.ProjectShowTelemetry(detail.Events)) {
		t.Fatalf("JSON does not match safe projection: %s", structured.String())
	}
	for _, want := range []string{
		"Total: partial recorded totals; sessions 1; attempts 4; failed 1",
		"Tokens: 15; input unavailable/unknown; output 12;",
		"cost $0.7500", "Availability: reported 1; partial 1; unavailable 1; unknown/legacy 1",
		"execution: reported; sessions 1; attempts 1; failed 0", "Tokens: 0;", "cost $0.0000",
		"review: partial recorded totals;", "unknown: partial recorded totals;",
		"missing phase events do not prove the phase did not run", "Interactive planning is not collected", "Merge-batch usage is separate",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("missing %q in text:\n%s", want, text.String())
		}
	}
	for _, secret := range []string{"session-secret", "untrusted-role-secret"} {
		if strings.Contains(text.String(), secret) || strings.Contains(structured.String(), secret) {
			t.Fatalf("telemetry leaked %q", secret)
		}
	}
	if strings.Index(text.String(), "execution: reported") > strings.Index(text.String(), "review: partial") || strings.Index(text.String(), "review: partial") > strings.Index(text.String(), "unknown: partial") {
		t.Fatal("text roles are not sorted")
	}
}

func TestShowPrintsAgentBudgetWarnings(t *testing.T) {
	started := time.Date(2026, 4, 27, 18, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	repo := fakeRepository{details: map[string]*plan.PlanDetail{
		"20260427-1810": {
			State: plan.State{Status: plan.StatusCompleted, Plan: plan.PlanState{ID: "20260427-1810-example", Title: "Example Plan"}},
			Events: []plan.Event{{
				Type:      plan.EventTypeAgentMetrics,
				Timestamp: started,
				PlanID:    "20260427-1810-example",
				SliceID:   "001-example",
				Metrics: &plan.AgentMetrics{
					SessionID:         "session-1",
					Status:            plan.StatusCompleted,
					AssistantMessages: 81,
				},
			}},
		},
	}}

	err := newTestApp(App{Out: &out, Err: &out}).show(context.Background(), repo, []string{"20260427-1810"})
	if err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{"Agent Metrics Budget Warnings:", "assistant_messages", "observed 81 > threshold 80", "001-example"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in output:\n%s", want, text)
		}
	}
}

func TestShowScopeDecisionAmendmentAcceptsGeneratedFiles(t *testing.T) {
	original := plan.Slice{ID: "001-original", Status: plan.StatusCompleted, ExpectedFiles: []string{"original.go"}}
	detail := &plan.PlanDetail{Slices: plan.SlicesFile{Slices: []plan.Slice{original}}}
	generated := rework.GenerateSlices(detail, []plan.ReviewFinding{{File: "original.go", Severity: "major", Message: "needs regression coverage", RequiredFiles: []string{"foreign_test.go"}}}, 1)
	if len(generated) != 1 {
		t.Fatalf("generated slices = %+v", generated)
	}
	id := generated[0].ID
	fixture := newRunPlanFixture(t, plan.StatusInProgress, []string{id}, []string{original.ID}, id, plan.StatusPending)
	repo := plan.NewFileRepository(fixture.root)
	loaded, err := repo.GetPlan(context.Background(), fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Slices.Slices = append([]plan.Slice{original}, generated...)
	payload, err := json.Marshal(loaded.Slices)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.dir, "slices.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err = repo.GetPlan(context.Background(), fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := errors.AsType[*plan.ReworkScopeDecisionError](plan.AnalyzeLifecycle(loaded).RunnableError); !ok {
		t.Fatalf("expected scope refusal: %+v", plan.AnalyzeLifecycle(loaded))
	}
	next := plan.DeriveNextAction(loaded)
	if next.Primary.Kind != plan.PlanActionAmendScope {
		t.Fatalf("next = %+v", next)
	}
	reasonFile := writeAmendInput(t, "reason.txt", "Accept required regression coverage")
	command := strings.ReplaceAll(next.Primary.Command, "--reason-file FILE", "--reason-file "+reasonFile)
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out})
	noOpArgs := []string{"--plans-dir", fixture.root, "edit", "amend", fixture.id, id, "--reason-file", reasonFile, "--allow-file", "original.go"}
	if err := app.Run(context.Background(), noOpArgs); err == nil || !strings.Contains(err.Error(), "does not change slice") {
		t.Fatalf("unrelated duplicate should remain a no-op: %v", err)
	}
	args := append([]string{"--plans-dir", fixture.root}, strings.Fields(command)[1:]...)
	if err := app.Run(context.Background(), append([]string(nil), args...)); err != nil {
		t.Fatal(err)
	}
	loaded, err = repo.GetPlan(context.Background(), fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if lifecycle := plan.AnalyzeLifecycle(loaded); !lifecycle.Runnable {
		t.Fatalf("ordinary run refused: %v", lifecycle.RunnableError)
	}
	amended := sliceByID(loaded, id)
	if len(amended.Amendments) != 1 || !reflect.DeepEqual(amended.Amendments[0].Fields, []string{"expected_files"}) {
		t.Fatalf("amendments = %+v", amended.Amendments)
	}
	if !reflect.DeepEqual(amended.ExpectedFiles, generated[0].ExpectedFiles) {
		t.Fatalf("expected files changed: %v", amended.ExpectedFiles)
	}
}

func TestShowScopeDecisionNextAction(t *testing.T) {
	detail := &plan.PlanDetail{
		State: plan.State{Status: plan.StatusInProgress, Plan: plan.PlanState{ID: "plan-a", PendingSlices: []string{"r101-fix"}, CompletedSlices: []string{"001-original"}}},
		Slices: plan.SlicesFile{Slices: []plan.Slice{
			{ID: "001-original", Status: plan.StatusCompleted, ExpectedFiles: []string{"original.go"}},
			{ID: "r101-fix", Status: plan.StatusPending, ExpectedFiles: []string{"foreign.go"}},
		}},
	}
	wantCommand := "tao edit amend plan-a r101-fix --reason-file FILE --allow-file foreign.go"
	var out bytes.Buffer
	next := plan.DeriveNextAction(detail)
	if err := renderNextAction(&out, next); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Next:") || !strings.Contains(out.String(), wantCommand) {
		t.Fatalf("rendered next = %q", out.String())
	}
	out.Reset()
	app := newTestApp(App{Out: &out, Err: &out})
	if err := app.show(context.Background(), fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}, []string{"plan-a", "--json"}); err != nil {
		t.Fatal(err)
	}
	var payload planview.ShowPayload
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.NextAction.Primary.Kind != plan.PlanActionAmendScope || payload.NextAction.Primary.Command != wantCommand || !reflect.DeepEqual(payload.NextAction, next) {
		t.Fatalf("JSON next = %+v", payload.NextAction)
	}
}

func TestShowJSONUsesExplicitNextActionProjection(t *testing.T) {
	detail := &plan.PlanDetail{
		State: plan.State{Status: plan.StatusPlanned, Repo: plan.Repo{Name: "repo", Branch: "main"}, Plan: plan.PlanState{
			ID: "plan-a", Title: "Plan A", PendingSlices: []string{"001-a"},
		}},
		Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "001-a", Status: plan.StatusPending}}},
	}
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out})
	if err := app.show(context.Background(), fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}, []string{"plan-a", "--json"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "\x1b[") {
		t.Fatalf("structured output contains ANSI control sequences: %q", out.String())
	}
	var payload planview.ShowPayload
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("show output is not clean JSON: %v\n%s", err, out.String())
	}
	if payload.Schema != "tao.show.v1" || payload.ID != "plan-a" {
		t.Fatalf("unexpected payload identity: %+v", payload)
	}
	if !reflect.DeepEqual(payload.NextAction, plan.Derive(detail, time.Time{}).NextAction) {
		t.Fatalf("JSON recommendation = %+v, want shared projection %+v", payload.NextAction, plan.Derive(detail, time.Time{}).NextAction)
	}
	if payload.NextAction.Primary.Command != "tao run plan-a" {
		t.Fatalf("unexpected next action: %+v", payload.NextAction)
	}
}

func TestShowProjectsSafeAbandonmentEvidenceInTextAndJSON(t *testing.T) {
	abandonedAt := time.Date(2026, 9, 1, 17, 0, 0, 0, time.FixedZone("offset", 3600))
	reason := "superseded\nby\ta safer path\x1b[31m " + strings.Repeat("界", 120)
	detail := &plan.PlanDetail{
		State:  plan.State{Status: plan.StatusAbandoned, Plan: plan.PlanState{ID: "plan-a", Title: "Plan A"}},
		Events: []plan.Event{{Type: plan.EventTypePlanAbandoned, Timestamp: abandonedAt, Reason: reason, Message: "Plan abandoned"}},
	}
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}

	var textOut bytes.Buffer
	if err := (newTestApp(App{Out: &textOut, Err: &textOut})).show(context.Background(), repo, []string{"plan-a"}); err != nil {
		t.Fatal(err)
	}
	text := stripANSI(textOut.String())
	// The pre-existing terminal excerpt is 95 runes followed by an ellipsis.
	wantExcerpt := "superseded by a safer path [31m " + strings.Repeat("界", 63) + "…"
	for _, want := range []string{"Status: abandoned", "Abandoned: 2026-09-01T16:00:00Z", "Abandonment reason: " + wantExcerpt + "\n", "Next: No action", "Reason: the plan was abandoned"} {
		if !strings.Contains(text, want) {
			t.Fatalf("show output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "\nby") || strings.Contains(text, "\t") || strings.Contains(text, "\x1b") || strings.Contains(text, strings.Repeat("界", 100)) {
		t.Fatalf("show rendered unsafe or unbounded abandonment reason: %q", text)
	}

	var jsonOut bytes.Buffer
	if err := (newTestApp(App{Out: &jsonOut, Err: &jsonOut})).show(context.Background(), repo, []string{"plan-a", "--json"}); err != nil {
		t.Fatal(err)
	}
	var payload planview.ShowPayload
	if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	wantReason := "superseded by a safer path [31m " + strings.Repeat("界", 120)
	if payload.Schema != "tao.show.v1" || payload.Abandonment == nil || payload.Abandonment.AbandonedAt == nil || payload.Abandonment.AbandonedAt.Format(time.RFC3339) != "2026-09-01T16:00:00Z" || payload.Abandonment.Reason != wantReason {
		t.Fatalf("show JSON abandonment = %+v", payload.Abandonment)
	}
	if payload.NextAction.Primary.Reason != "the plan was abandoned" {
		t.Fatalf("show JSON duplicated raw abandonment reason: %+v", payload.NextAction)
	}
}

func TestShowHandlesAbandonedStatusWithMissingOrEmptyEvidence(t *testing.T) {
	for _, tt := range []struct {
		name   string
		events []plan.Event
	}{
		{name: "missing evidence"},
		{name: "empty reason and zero timestamp", events: []plan.Event{{Type: plan.EventTypePlanAbandoned, Reason: " \n\t\x00\u2003 "}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			detail := &plan.PlanDetail{
				State:  plan.State{Status: plan.StatusAbandoned, Plan: plan.PlanState{ID: "plan-a", Title: "Plan A"}},
				Events: tt.events,
			}
			repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
			var out bytes.Buffer
			app := newTestApp(App{Out: &out, Err: &out})
			if err := app.show(context.Background(), repo, []string{"plan-a", "--json"}); err != nil {
				t.Fatal(err)
			}
			var payload planview.ShowPayload
			if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Schema != "tao.show.v1" || payload.Status != plan.StatusAbandoned || payload.NextAction.Primary.Reason != "the plan was abandoned" {
				t.Fatalf("abandoned payload = %+v", payload)
			}
			if tt.events == nil {
				if payload.Abandonment != nil || strings.Contains(out.String(), `"abandonment"`) {
					t.Fatalf("missing evidence should be omitted: %s", out.String())
				}
			} else if payload.Abandonment == nil || payload.Abandonment.Reason != "No abandonment reason was recorded." || payload.Abandonment.AbandonedAt != nil || strings.Contains(out.String(), `"abandoned_at"`) {
				t.Fatalf("empty evidence projection = %s", out.String())
			}
			out.Reset()
			if err := app.show(context.Background(), repo, []string{"plan-a"}); err != nil {
				t.Fatal(err)
			}
			if tt.events == nil {
				if strings.Contains(out.String(), "Abandoned:") || strings.Contains(out.String(), "Abandonment reason:") {
					t.Fatalf("missing evidence rendered: %s", out.String())
				}
			} else if !strings.Contains(out.String(), "Abandoned: -\nAbandonment reason: No abandonment reason was recorded.\n") {
				t.Fatalf("empty evidence output = %s", out.String())
			}
		})
	}
}

func TestShowProjectsDurableFinalizationRecoveryInTextJSONAndEvents(t *testing.T) {
	failedAt := time.Date(2026, 8, 29, 20, 0, 0, 0, time.UTC)
	failure := &plan.FinalizationFailure{
		Phase: plan.FinalizationFailurePhasePullRequest, Category: "publication_failed", Branch: "fix/plan-a", HeadSHA: "head-secret",
		FailedAt: failedAt, RecoveryAction: "resume_pull_request",
	}
	detail := &plan.PlanDetail{
		State: plan.State{Status: plan.StatusReviewed, Repo: plan.Repo{Name: "repo", Branch: "main"}, Workspace: &plan.Workspace{Branch: "fix/plan-a", HeadSHA: "head-secret"}, Plan: plan.PlanState{
			ID: "plan-a", Title: "Plan A", CompletedSlices: []string{"001-a"}, FinalizationFailure: failure,
		}},
		Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "001-a", Status: plan.StatusCompleted}}},
		Events: []plan.Event{{Type: plan.EventTypeFinalizationFailed, Timestamp: failedAt, FinalizationFailure: failure, Message: "Plan finalization failed"}},
	}
	plan.SetPersistedReview(detail, plan.PlanReview{Status: plan.ReviewStatusCompleted, Verdict: plan.ReviewVerdictApprove, Head: "head-secret"})
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}

	var textOut bytes.Buffer
	if err := (newTestApp(App{Out: &textOut, Err: &textOut})).show(context.Background(), repo, []string{"plan-a"}); err != nil {
		t.Fatal(err)
	}
	text := stripANSI(textOut.String())
	for _, want := range []string{
		"Next: tao run --pull-request plan-a", "Finalization failure: pull_request_finalization (publication_failed)",
		"finalization_failed pull_request_finalization publication_failed; recovery: resume_pull_request",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("show output missing %q:\n%s", want, text)
		}
	}

	var jsonOut bytes.Buffer
	if err := (newTestApp(App{Out: &jsonOut, Err: &jsonOut})).show(context.Background(), repo, []string{"plan-a", "--json"}); err != nil {
		t.Fatal(err)
	}
	var payload planview.ShowPayload
	if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Finalization == nil || payload.Finalization.Phase != plan.FinalizationFailurePhasePullRequest || payload.NextAction.Primary.Command != "tao run --pull-request plan-a" {
		t.Fatalf("show JSON recovery = finalization %+v next %+v", payload.Finalization, payload.NextAction.Primary)
	}
	if strings.Contains(jsonOut.String(), "head-secret") || strings.Contains(jsonOut.String(), "fix/plan-a") {
		t.Fatalf("show JSON exposed exact recovery boundaries: %s", jsonOut.String())
	}
}

func TestShowProjectsNonRetryablePullRequestRecoveryActions(t *testing.T) {
	tests := []struct {
		name      string
		category  string
		action    string
		wantText  string
		wantCmd   string
		wantInstr string
	}{
		{name: "missing or mismatched linked worktree", category: "workspace_mismatch", action: plan.FinalizationRecoveryResumePullRequest, wantText: "Repair or restore the plan's recorded linked worktree", wantInstr: "recorded path, branch, and HEAD"},
		{name: "head drift", category: "head_drift", action: plan.FinalizationRecoveryResumePullRequest, wantText: "Restore the plan worktree to its recorded branch and HEAD", wantInstr: "recorded branch and HEAD"},
		{name: "dirty worktree", category: "workspace_dirty", action: plan.FinalizationRecoveryRestoreBoundary, wantText: "Restore a clean plan worktree", wantInstr: "clean plan worktree"},
		{name: "review mismatch", category: "review_head_mismatch", action: plan.FinalizationRecoveryRerunReview, wantText: "Next: tao review --run plan-a", wantCmd: "tao review --run plan-a"},
		{name: "intent mismatch", category: "intent_mismatch", action: plan.FinalizationRecoveryRepairIntent, wantText: "Repair the conflicting durable pull-request intent", wantInstr: "durable pull-request intent"},
		{name: "identity mismatch", category: "identity_mismatch", action: plan.FinalizationRecoveryRepairIntent, wantText: "Repair the stale recorded pull-request number and URL", wantInstr: "do not adopt a remotely discovered identity"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			failedAt := time.Date(2026, 8, 31, 17, 0, 0, 0, time.UTC)
			detail := &plan.PlanDetail{
				State: plan.State{Status: plan.StatusReviewed, Workspace: &plan.Workspace{Branch: "fix/plan-a", HeadSHA: "head-secret"}, Plan: plan.PlanState{
					ID: "plan-a", Title: "Plan A", CompletedSlices: []string{"001-a"}, FinalizationFailure: &plan.FinalizationFailure{
						Phase: plan.FinalizationFailurePhasePullRequest, Category: test.category, Branch: "fix/plan-a", HeadSHA: "head-secret", FailedAt: failedAt, RecoveryAction: test.action,
					},
				}},
				Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "001-a", Status: plan.StatusCompleted}}},
			}
			plan.SetPersistedReview(detail, plan.PlanReview{Status: plan.ReviewStatusCompleted, Verdict: plan.ReviewVerdictApprove, Head: "head-secret"})
			repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}

			var textOut bytes.Buffer
			if err := (newTestApp(App{Out: &textOut, Err: &textOut})).show(context.Background(), repo, []string{"plan-a"}); err != nil {
				t.Fatal(err)
			}
			if text := stripANSI(textOut.String()); !strings.Contains(text, test.wantText) || strings.Contains(text, "Next: tao run --pull-request") {
				t.Fatalf("show text recovery:\n%s", text)
			}

			var jsonOut bytes.Buffer
			if err := (newTestApp(App{Out: &jsonOut, Err: &jsonOut})).show(context.Background(), repo, []string{"plan-a", "--json"}); err != nil {
				t.Fatal(err)
			}
			var payload planview.ShowPayload
			if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.NextAction.Primary.Command != test.wantCmd || !strings.Contains(payload.NextAction.Primary.Instruction, test.wantInstr) {
				t.Fatalf("show JSON next action = %#v", payload.NextAction.Primary)
			}
			if test.category == "identity_mismatch" && payload.Finalization.RecoveryAction != plan.FinalizationRecoveryRepairIdentity {
				t.Fatalf("show JSON identity recovery = finalization %+v", payload.Finalization)
			}
		})
	}
}

func TestShowProjectsPostCorrectionRecoveryActions(t *testing.T) {
	tests := []struct {
		name      string
		category  string
		action    string
		wantText  string
		wantCmd   string
		wantInstr string
	}{
		{name: "head drift", category: "head_drift", action: plan.FinalizationRecoveryRerunReview, wantText: "Restore the plan worktree to its recorded branch and HEAD", wantInstr: "recorded branch and HEAD"},
		{name: "workspace mismatch", category: "workspace_mismatch", action: plan.FinalizationRecoveryRestoreBoundary, wantText: "Repair or restore the plan's recorded linked worktree", wantInstr: "recorded path, branch, and HEAD"},
		{name: "dirty worktree", category: "workspace_dirty", action: plan.FinalizationRecoveryRerunReview, wantText: "Restore a clean plan worktree", wantInstr: "clean plan worktree"},
		{name: "intent mismatch", category: "intent_mismatch", action: plan.FinalizationRecoveryRepairIntent, wantText: "Repair the conflicting durable pull-request intent", wantInstr: "durable pull-request intent"},
		{name: "invalid proposal", category: "proposal_invalid", action: plan.FinalizationRecoveryRerunReview, wantText: "Next: tao review --run plan-a", wantCmd: "tao review --run plan-a"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			failedAt := time.Date(2026, 8, 31, 17, 30, 0, 0, time.UTC)
			detail := &plan.PlanDetail{
				State: plan.State{Status: plan.StatusReviewed, Plan: plan.PlanState{
					ID: "plan-a", Title: "Plan A", CompletedSlices: []string{"001-a"}, FinalizationFailure: &plan.FinalizationFailure{
						Phase: plan.FinalizationFailurePhaseProposalRepair, Category: test.category, ReviewBase: "base123", ReviewHead: "head123", FailedAt: failedAt, RecoveryAction: test.action,
					},
				}},
				Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "001-a", Status: plan.StatusCompleted}}},
			}
			plan.SetPersistedReview(detail, plan.PlanReview{Status: plan.ReviewStatusCompleted, Verdict: plan.ReviewVerdictApprove, Base: "base123", Head: "head123"})
			repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}

			var textOut bytes.Buffer
			if err := (newTestApp(App{Out: &textOut, Err: &textOut})).show(context.Background(), repo, []string{"plan-a"}); err != nil {
				t.Fatal(err)
			}
			if text := stripANSI(textOut.String()); !strings.Contains(text, test.wantText) {
				t.Fatalf("show text recovery missing %q:\n%s", test.wantText, text)
			}

			var jsonOut bytes.Buffer
			if err := (newTestApp(App{Out: &jsonOut, Err: &jsonOut})).show(context.Background(), repo, []string{"plan-a", "--json"}); err != nil {
				t.Fatal(err)
			}
			var payload planview.ShowPayload
			if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Finalization == nil || payload.Finalization.RecoveryAction != plan.ProposalRepairRecoveryAction(test.category) || payload.NextAction.Primary.Command != test.wantCmd || !strings.Contains(payload.NextAction.Primary.Instruction, test.wantInstr) {
				t.Fatalf("show JSON recovery = finalization %+v next %+v", payload.Finalization, payload.NextAction.Primary)
			}
		})
	}
}

func TestShowProjectsFailedProposalCorrectionForLegacyEmptyReviewBase(t *testing.T) {
	failedAt := time.Date(2026, 8, 30, 1, 0, 0, 0, time.UTC)
	failure := &plan.FinalizationFailure{
		Phase: plan.FinalizationFailurePhaseProposalRepair, Category: "proposal_invalid", ReviewBase: "workspace-base", ReviewHead: "head123",
		FailedAt: failedAt, RecoveryAction: "rerun_review",
	}
	detail := &plan.PlanDetail{
		State: plan.State{
			Status:    plan.StatusReviewed,
			Repo:      plan.Repo{Name: "repo", Branch: "main", BaseCommit: "plan-base"},
			Workspace: &plan.Workspace{BaseSHA: "workspace-base"},
			Plan: plan.PlanState{
				ID: "plan-a", Title: "Plan A", CompletedSlices: []string{"001-a"}, FinalizationFailure: failure,
			},
		},
		Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "001-a", Status: plan.StatusCompleted}}},
	}
	plan.SetPersistedReview(detail, plan.PlanReview{Status: plan.ReviewStatusCompleted, Verdict: plan.ReviewVerdictApprove, Head: "head123"})
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}

	var textOut bytes.Buffer
	if err := (newTestApp(App{Out: &textOut, Err: &textOut})).show(context.Background(), repo, []string{"plan-a"}); err != nil {
		t.Fatal(err)
	}
	text := stripANSI(textOut.String())
	for _, want := range []string{"Next: tao review --run plan-a", "Finalization failure: proposal_repair (proposal_invalid)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("legacy proposal recovery output missing %q:\n%s", want, text)
		}
	}

	var jsonOut bytes.Buffer
	if err := (newTestApp(App{Out: &jsonOut, Err: &jsonOut})).show(context.Background(), repo, []string{"plan-a", "--json"}); err != nil {
		t.Fatal(err)
	}
	var payload planview.ShowPayload
	if err := json.Unmarshal(jsonOut.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Finalization == nil || payload.Finalization.RecoveryAction != "rerun_review" || payload.NextAction.Primary.Command != "tao review --run plan-a" {
		t.Fatalf("legacy proposal recovery JSON = finalization %+v next %+v", payload.Finalization, payload.NextAction.Primary)
	}
}

func TestShowLiveMergeOwnerAvoidsGitInspection(t *testing.T) {
	for _, signal := range []string{"lock", "heartbeat"} {
		t.Run(signal, func(t *testing.T) {
			t.Setenv("TAO_DATA_HOME", t.TempDir())
			root, planDir := t.TempDir(), t.TempDir()
			detail := &plan.PlanDetail{Dir: planDir, State: plan.State{
				Status: plan.StatusReviewed, Repo: plan.Repo{Root: root},
				Plan: plan.PlanState{ID: "plan-a", MergeCommitIntent: &plan.SingleMergeCommitIntent{PlanID: "plan-a"}},
			}}
			want := fmt.Sprintf("Merge in progress: pid %d, phase -", os.Getpid())
			if signal == "lock" {
				lock, err := plan.AcquireRunLock(planDir, "plan-a", time.Now())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = lock.Release() }()
			} else {
				registry := taodata.NewRegistry("")
				repoID := taodata.RepoID(root)
				store := runstatus.NewStore(registry.RuntimeStatusDir(taodata.Repo{ID: repoID}), nil)
				if err := store.Write(runstatus.Record{Schema: runstatus.Schema, RepoID: repoID, PlanID: "plan-a", InvocationID: "merge-test",
					Phase: runstatus.PhaseMergeCleanup, InvocationStartedAt: time.Now(), HeartbeatAt: time.Now()}); err != nil {
					t.Fatal(err)
				}
				want = "Merge in progress: pid 0, phase merge_cleanup"
			}
			var out bytes.Buffer
			app := newTestApp(App{Out: &out, CommandRunner: func(context.Context, string, string, []string, io.Writer, io.Writer) error {
				t.Fatal("live merge must not inspect Git recovery boundaries")
				return nil
			}})
			if err := app.show(context.Background(), fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}, []string{"plan-a"}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "Next:") {
				t.Fatalf("show = %s, want %s", out.String(), want)
			}
		})
	}
}

func TestShowUsesLiveGitToResumeExactBoundaryAndRestartStaleIntent(t *testing.T) {
	t.Setenv("TAO_DATA_HOME", t.TempDir())
	root := t.TempDir()
	runCLICommitGit(t, root, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("initial\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runCLICommitGit(t, root, "add", "README.md")
	runCLICommitGit(t, root, "commit", "-m", "initial")
	parent := strings.TrimSpace(runCLICommitGit(t, root, "rev-parse", "HEAD"))
	runCLICommitGit(t, root, "branch", "tao/plan-a", parent)

	detail := &plan.PlanDetail{State: plan.State{
		Status: plan.StatusReviewed,
		Repo:   plan.Repo{Name: "repo", Root: root, Branch: "main", BaseCommit: parent},
		Plan: plan.PlanState{ID: "plan-a", Title: "Plan A", MergeCommitIntent: &plan.SingleMergeCommitIntent{
			Message: "feat(merge): apply plan", PlanID: "plan-a", SourceHead: parent,
			DefaultBranch: "main", DefaultParent: parent, CreatedAt: time.Now().UTC(),
		}},
		Workspace: &plan.Workspace{Strategy: plan.WorkspaceStrategyCurrent, Root: root, Path: root, Branch: "tao/plan-a", BaseBranch: "main"},
	}}
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
	render := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := (newTestApp(App{Out: &out, Err: &out})).show(context.Background(), repo, []string{"plan-a"}); err != nil {
			t.Fatal(err)
		}
		return stripANSI(out.String())
	}

	detail.Dir = t.TempDir()
	registry := taodata.NewRegistry("")
	registered := taodata.Repo{Schema: taodata.RepoSchema, ID: taodata.RepoID(root), Name: "repo", Root: root}
	if err := registry.WriteRepo(registered); err != nil {
		t.Fatal(err)
	}
	lock, err := plan.AcquireRunLock(detail.Dir, "plan-a", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	store := runstatus.NewStore(registry.RuntimeStatusDir(registered), nil)
	record := runstatus.Record{Schema: runstatus.Schema, RepoID: registered.ID, PlanID: "plan-a", InvocationID: "merge-test",
		Phase: runstatus.PhaseMergeVerifying, InvocationStartedAt: time.Now(), HeartbeatAt: time.Now()}
	if err := store.Write(record); err != nil {
		t.Fatal(err)
	}
	live := render()
	if !strings.Contains(live, fmt.Sprintf("Merge in progress: pid %d, phase merge_verifying", os.Getpid())) || strings.Contains(live, "Next:") || strings.Contains(live, "recorded source and default boundary") {
		t.Fatalf("live merge text:\n%s", live)
	}
	var structured bytes.Buffer
	if err := (newTestApp(App{Out: &structured})).show(context.Background(), repo, []string{"--json", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		MergeInProgress *struct {
			PID   int    `json:"pid"`
			Phase string `json:"phase"`
		} `json:"merge_in_progress"`
		NextAction plan.PlanNextAction `json:"next_action"`
	}
	if err := json.Unmarshal(structured.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.MergeInProgress == nil || payload.MergeInProgress.PID != os.Getpid() || payload.MergeInProgress.Phase != "merge_verifying" || payload.NextAction.Primary.Kind == plan.PlanActionRecoverMerge {
		t.Fatalf("live merge JSON = %s", structured.String())
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	record.HeartbeatAt = time.Now().Add(-2 * runstatus.StaleThreshold)
	if err := store.Write(record); err != nil {
		t.Fatal(err)
	}
	structured.Reset()
	if err := (newTestApp(App{Out: &structured})).show(context.Background(), repo, []string{"--json", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	payload.MergeInProgress = nil
	if err := json.Unmarshal(structured.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.MergeInProgress != nil || payload.NextAction.Primary.Kind != plan.PlanActionRecoverMerge {
		t.Fatalf("inactive merge JSON = %s", structured.String())
	}

	exact := render()
	if !strings.Contains(exact, "Next: tao merge plan-a") || !strings.Contains(exact, "recorded source and default boundary") || strings.Contains(exact, "tao merge --restart plan-a") {
		t.Fatalf("exact-boundary show recommendation is not resumable settlement:\n%s", exact)
	}

	if err := os.WriteFile(filepath.Join(root, "default.txt"), []byte("advanced\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runCLICommitGit(t, root, "add", "default.txt")
	runCLICommitGit(t, root, "commit", "-m", "advance default")
	stale := render()
	if !strings.Contains(stale, "Next: tao merge --restart plan-a") || !strings.Contains(stale, "default branch advanced cleanly") {
		t.Fatalf("stale show recommendation is not restart:\n%s", stale)
	}

	restartedAt := time.Now().UTC()
	detail.State.Plan.MergeCommitIntent = nil
	detail.Events = append(detail.Events, plan.Event{
		Type: plan.EventTypeSingleMergeIntentRestarted, Timestamp: restartedAt, PlanID: "plan-a",
		Branch: "tao/plan-a", PriorHead: parent, BaselineBranch: "main",
		BaselineHead: strings.TrimSpace(runCLICommitGit(t, root, "rev-parse", "main")),
	})
	postClear := render()
	if !strings.Contains(postClear, "Manually rebase the plan branch tao/plan-a onto main, then run tao review --run plan-a") || strings.Contains(postClear, "Next: tao merge plan-a") {
		t.Fatalf("post-clear show recommendation bypassed restart settlement:\n%s", postClear)
	}
}

func TestStaleSingleMergeIntentPrimaryActionMatchesShowMergeAndTUI(t *testing.T) {
	const (
		command = "tao merge --restart plan-a"
		reason  = "the source is unchanged and the default branch advanced cleanly"
	)
	intent := &plan.SingleMergeCommitIntent{
		PlanID: "plan-a", DefaultBranch: "main", DefaultParent: "parent-a",
		SourceHead: "head-a", Message: "feat(core): change\n\nwhat and why",
	}
	detail := &plan.PlanDetail{
		State: plan.State{Status: plan.StatusReviewed, Repo: plan.Repo{Branch: "main"}, Plan: plan.PlanState{
			ID: "plan-a", Title: "Plan A", MergeCommitIntent: intent,
		}},
		SingleMergeIntentRecovery: &plan.SingleMergeIntentRecovery{
			Phase: "unresolved", Verdict: plan.SingleMergeRecoveryRestartable, Reason: reason,
		},
	}
	next := plan.DeriveNextAction(detail)
	if next.Primary.Kind != plan.PlanActionRestartMerge || next.Primary.Command != command || next.Primary.Reason != reason {
		t.Fatalf("stale fixture action = %+v", next.Primary)
	}

	var showOut bytes.Buffer
	if err := (newTestApp(App{})).renderPlanDetail(&showOut, planview.Plan{Detail: detail, Derived: plan.Derive(detail, time.Time{}), Now: time.Now()}); err != nil {
		t.Fatal(err)
	}

	drift := &mergepkg.SingleMergeIntentDriftError{
		PlanID: "plan-a", DefaultBranch: "main", DefaultParent: "parent-a", LiveDefault: "live-a",
		SourceHead: "head-a", Phase: mergepkg.SingleMergeIntentPhaseUnresolved,
		Verdict: mergepkg.SingleMergeIntentRecoveryRestartable, Reason: reason,
	}
	var mergeOut bytes.Buffer
	if err := renderMergeFailure(&mergeOut, detail, drift); err != nil {
		t.Fatal(err)
	}

	row := monitor.Row{
		RepositoryName: "repo", PlanID: "plan-a", Status: plan.StatusReviewed,
		RecommendedAction: next.Primary, NextAction: "RESTART MERGE",
	}
	tuiOut := tui.Render(tui.Model{Snapshot: monitor.Snapshot{Rows: []monitor.Row{row}}, Page: tui.PagePlans})
	for name, output := range map[string]string{
		"tao show": stripANSI(showOut.String()), "merge refusal": mergeOut.String(), "TUI": tuiOut,
	} {
		if !strings.Contains(output, command) || !strings.Contains(output, reason) {
			t.Errorf("%s did not print identical command %q and reason %q:\n%s", name, command, reason, output)
		}
	}
}

func TestRenderPlanDetailProminentlyShowsReasonAndSubordinateAlternatives(t *testing.T) {
	detail := &plan.PlanDetail{
		State:  plan.State{Status: plan.StatusInReview, Plan: plan.PlanState{ID: "plan-a", Title: "Plan A", CompletedSlices: []string{"001-a"}}},
		Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "001-a", Status: plan.StatusCompleted}}},
	}
	loaded := planview.Plan{Detail: detail, Derived: plan.Derive(detail, time.Time{}), Now: time.Now()}
	var out bytes.Buffer
	if err := (newTestApp(App{})).renderPlanDetail(&out, loaded); err != nil {
		t.Fatal(err)
	}
	text := stripANSI(out.String())
	if strings.Count(text, "Next:") != 1 || !strings.Contains(text, "Next: tao review --run plan-a\nReason: completed slice work needs a current approved review\n") {
		t.Fatalf("expected one prominent recommendation and reason:\n%s", text)
	}
	alternative := "  Alternative (administrative): tao merge --force plan-a"
	if !strings.Contains(text, alternative) || strings.Index(text, alternative) < strings.Index(text, "Reason:") {
		t.Fatalf("expected subordinate administrative alternative:\n%s", text)
	}
}

func TestShowCommentReviewWithFindingsRecommendsRework(t *testing.T) {
	detail := &plan.PlanDetail{
		State: plan.State{Status: plan.StatusReviewed, Plan: plan.PlanState{
			ID: "plan-a", Title: "Plan A", CompletedSlices: []string{"001-a"},
			Review: &plan.PlanReview{
				Status: plan.ReviewStatusCompleted, Verdict: plan.ReviewVerdictComment,
				Findings: []plan.ReviewFinding{{Message: "clarify the boundary"}},
			},
		}},
		Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "001-a", Status: plan.StatusCompleted}}},
	}
	loaded := planview.Plan{Detail: detail, Derived: plan.Derive(detail, time.Time{}), Now: time.Now()}
	var out bytes.Buffer
	if err := (newTestApp(App{})).renderPlanDetail(&out, loaded); err != nil {
		t.Fatal(err)
	}
	text := stripANSI(out.String())
	if !strings.Contains(text, "Next: tao rework plan-a\nReason: the current review is a comment verdict with 1 findings;") {
		t.Fatalf("expected comment verdict to explain the rework recommendation:\n%s", text)
	}
}

func TestRenderPrimaryNextActionShowsRecoveryInstruction(t *testing.T) {
	var out bytes.Buffer
	next := plan.PlanNextAction{Primary: plan.PlanAction{
		Kind:        plan.PlanActionRecoverSliceCompletion,
		Class:       plan.PlanActionClassRecovery,
		Instruction: "Rerun the original complete tao slice-complete invocation with all previously supplied file arguments",
		Reason:      "an automatic slice commit intent is not settled",
	}}
	if err := renderPrimaryNextAction(&out, next); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "Next: Rerun the original complete tao slice-complete invocation") || strings.Contains(text, "Next: tao slice-complete\n") {
		t.Fatalf("expected non-executable recovery guidance, got:\n%s", text)
	}
}

func TestRenderPlanDetailShowsTerminalNoActionGuidance(t *testing.T) {
	detail := &plan.PlanDetail{State: plan.State{Status: plan.StatusCompleted, Plan: plan.PlanState{ID: "done", Title: "Done"}}}
	loaded := planview.Plan{Detail: detail, Derived: plan.Derive(detail, time.Time{}), Now: time.Now()}
	var out bytes.Buffer
	if err := (newTestApp(App{})).renderPlanDetail(&out, loaded); err != nil {
		t.Fatal(err)
	}
	text := stripANSI(out.String())
	if !strings.Contains(text, "Next: No action\nReason: legacy completed state is preserved without asserting merge evidence\n") {
		t.Fatalf("expected terminal no-action guidance:\n%s", text)
	}
	if strings.Contains(text, "Alternative (") {
		t.Fatalf("terminal guidance should not invent alternatives:\n%s", text)
	}
}

func TestShowUsageAndRepoErrors(t *testing.T) {
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out})
	if err := app.show(context.Background(), fakeRepository{}, nil); err == nil {
		t.Fatal("expected show usage error")
	}
	err := app.show(context.Background(), fakeRepository{err: errors.New("nope")}, []string{"x"})
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("expected repo error, got %v", err)
	}
}
