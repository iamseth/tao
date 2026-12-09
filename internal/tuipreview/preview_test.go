package tuipreview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/iamseth/tao/internal/monitor"
	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/runtimeconfig"
	"github.com/iamseth/tao/internal/theme"
	"github.com/iamseth/tao/internal/tui"
)

func TestMixedPriorityColumn(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	for _, width := range []int{120, 64, 60} {
		frame, err := Render(scenario, RenderOptions{View: ViewPlans, Width: width, Height: 30, Plain: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{"I/R/E", "H/L/S"} {
			if strings.Contains(frame, value) != (width == 120) {
				t.Errorf("width %d: unexpected priority visibility for %q", width, value)
			}
		}
		if width >= 64 && !strings.Contains(frame, "SLICES") {
			t.Errorf("width %d: missing SLICES", width)
		}
	}
}

func TestNotePlanningPreviewHelpAndDetail(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	if !strings.Contains(scenario.Notes.Notes[2].Text, "Press p to plan") {
		t.Fatal("missing planning fixture")
	}
	for _, width := range []int{40, 120} {
		for _, view := range []View{ViewNotes, ViewNoteDetail} {
			help := view == ViewNotes
			frame, err := Render(scenario, RenderOptions{View: view, Width: width, Height: 40, Plain: true, ShowShortcuts: help})
			if err != nil {
				t.Fatal(err)
			}
			want := "p plan"
			if help {
				want = "Plan note in foreground agent"
				if width == 40 {
					want = "│ p                           │ Plan n"
				}
			}
			if !strings.Contains(frame, want) {
				t.Fatalf("width=%d view=%s missing %q:\n%s", width, view, want, frame)
			}
		}
	}
}

func TestScenarioCatalogIsStableDiscoverableAndTyped(t *testing.T) {
	catalog := Scenarios()
	var names []string
	for _, scenario := range catalog {
		names = append(names, scenario.Name)
		if scenario.Now.IsZero() || scenario.Snapshot.CollectedAt.IsZero() {
			t.Fatalf("scenario %q has a live or missing clock value", scenario.Name)
		}
	}
	if want := []string{ScenarioMixed, ScenarioEmpty, ScenarioStress, ScenarioMixedInvalid}; !reflect.DeepEqual(names, want) {
		t.Fatalf("scenario names = %v, want %v", names, want)
	}
	mixed, ok := Lookup(ScenarioMixed)
	if !ok || len(mixed.Snapshot.Rows) < 10 || len(mixed.Notes.Notes) < 3 || len(mixed.Settings.Repositories) == 0 || len(mixed.Debug.RuntimeDefaults) == 0 || len(mixed.Plans) == 0 {
		t.Fatalf("mixed scenario is not comprehensive: found=%t rows=%d notes=%d repositories=%d defaults=%d plans=%d", ok, len(mixed.Snapshot.Rows), len(mixed.Notes.Notes), len(mixed.Settings.Repositories), len(mixed.Debug.RuntimeDefaults), len(mixed.Plans))
	}
	if _, ok := Lookup("missing"); ok {
		t.Fatal("Lookup found an unknown scenario")
	}

	// Every catalog call reconstructs fixtures rather than exposing shared state.
	catalog[0].Snapshot.Rows[0].PlanTitle = "mutated"
	fresh, _ := Lookup(ScenarioMixed)
	if fresh.Snapshot.Rows[0].PlanTitle == "mutated" {
		t.Fatal("scenario catalog retained caller mutation")
	}
}

func TestMixedScenarioIncludesTerminalFinalizationRecoveryGuidance(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	var recovery string
	for _, row := range scenario.Snapshot.Rows {
		if row.PlanID == "finalize" {
			recovery = row.NextAction
			if recovery == "" {
				recovery = monitor.DeriveNextAction(row)
			}
			if row.FinalizationPhase != plan.FinalizationFailurePhasePullRequest || !slices.Contains(row.AttentionReasons, monitor.AttentionFinalizationFailed) {
				t.Fatalf("finalization fixture = %+v", row)
			}
			break
		}
	}
	if recovery != "FINALIZE PR" {
		t.Fatalf("fixture recovery guidance = %q, want FINALIZE PR", recovery)
	}
}

func TestCollectorsReturnIsolatedSnapshotsAndHonorCancellation(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	plans := scenario.NewSnapshotCollector()
	notes := scenario.NewNoteSnapshotCollector()
	debug := scenario.NewDebugSnapshotCollector()
	settings := scenario.NewSettingsService()

	firstPlans, err := plans.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	firstNotes, err := notes.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	firstDebug, err := debug.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	firstSettings, err := settings.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	firstPlans.Rows[0].AttentionReasons[0] = "changed"
	firstNotes.Notes[0].Tags[0] = "changed"
	firstDebug.RuntimeDefaults[0].Value = "changed"
	*firstSettings.Repositories[0].PullRequest = true
	secondPlans, _ := plans.Collect(context.Background())
	secondNotes, _ := notes.Collect(context.Background())
	secondDebug, _ := debug.Collect(context.Background())
	secondSettings, _ := settings.Collect(context.Background())
	if secondPlans.Rows[0].AttentionReasons[0] == "changed" || secondNotes.Notes[0].Tags[0] == "changed" || secondDebug.RuntimeDefaults[0].Value == "changed" || *secondSettings.Repositories[0].PullRequest {
		t.Fatal("collector returned mutable shared fixture data")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := plans.Collect(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("plan collector cancellation error = %v", err)
	}
	if _, err := notes.Collect(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("note collector cancellation error = %v", err)
	}
	if _, err := debug.Collect(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("debug collector cancellation error = %v", err)
	}
	if _, err := settings.Collect(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("settings collector cancellation error = %v", err)
	}
}

func TestRenderEveryViewIsDeterministicAndBounded(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	tests := []struct {
		view      View
		selection int
		header    string
	}{
		{view: ViewPlans, header: "tao │ History  Backlog ▸WIP  Trends"},
		{view: ViewHistory, header: "tao │▸History  Backlog  WIP  Trends"},
		{view: ViewTrends, header: "tao │ History  Backlog  WIP ▸Trends"},
		{view: ViewNotes, selection: 1, header: "tao │ History ▸Backlog  WIP  Trends"},
		{view: ViewSettings, selection: 1, header: "tao │ History  Backlog  WIP  Trends"},
		{view: ViewDebug, header: "tao │ History  Backlog  WIP  Trends"},
		{view: ViewPlanDetail, selection: 1, header: "Tao UI | live | alpha"},
		{view: ViewPlanChanges, selection: 1, header: "Overview  Slices  Activity  [Changes]"},
		{view: ViewNoteDetail, selection: 1, header: "Tao UI | NOTE DETAIL"},
		{view: ViewSliceDetail, selection: 1, header: "Tao UI | 002-render-boundary"},
	}
	for _, test := range tests {
		t.Run(string(test.view), func(t *testing.T) {
			options := RenderOptions{View: test.view, Width: 72, Height: 18, Selection: test.selection, Plain: true}
			first, err := Render(scenario, options)
			if err != nil {
				t.Fatal(err)
			}
			second, err := Render(scenario, options)
			if err != nil {
				t.Fatal(err)
			}
			if first != second {
				t.Fatalf("%s output is not deterministic", test.view)
			}
			if !strings.Contains(first, test.header) {
				t.Fatalf("%s output missing %q:\n%s", test.view, test.header, first)
			}
			assertBoundedFrame(t, first, 72, 18)
		})
	}
}

func TestDebugPreviewShowsOnlyRepositoryRuntimeAnomalies(t *testing.T) {
	mixed, _ := Lookup(ScenarioMixed)
	frame, err := Render(mixed, RenderOptions{View: ViewDebug, Width: 120, Height: 60, Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"RUNTIME ANOMALIES", "TAO_PULL_REQUEST", "true", "false", "repository",
		"TAO_UPDATE", "warning: fixture warning", "TAO_RESOLVER_MODEL", "enabled",
		"3 active of 3 registered",
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("mixed Debug preview missing %q:\n%s", want, frame)
		}
	}
	for _, identical := range []string{"TAO_AGENT", "TAO_COMMIT_POLICY", "TAO_EXECUTION_MODE", "TAO_REVIEW", "TAO_SESSION_TIMEOUT"} {
		if strings.Contains(frame, identical) {
			t.Errorf("mixed Debug preview includes identical row %q:\n%s", identical, frame)
		}
	}

	empty, _ := Lookup(ScenarioEmpty)
	frame, err = Render(empty, RenderOptions{View: ViewDebug, Width: 120, Height: 60, Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(frame, "RUNTIME ANOMALIES") {
		t.Fatalf("empty Debug preview renders an anomaly section:\n%s", frame)
	}
	if !strings.Contains(frame, "0 active of 3 registered") {
		t.Fatalf("empty Debug preview omits repository denominators:\n%s", frame)
	}
}

func TestMixedInvalidPreviewKeepsDiagnosticsAcrossWidths(t *testing.T) {
	scenario, ok := Lookup(ScenarioMixedInvalid)
	if !ok {
		t.Fatal("missing mixed-invalid fixture")
	}
	for _, width := range []int{40, 70, 120} {
		for _, view := range []View{ViewSettings, ViewDebug} {
			options := RenderOptions{View: view, Width: width, Height: 200, Plain: true}
			frame, err := Render(scenario, options)
			if err != nil {
				t.Fatal(err)
			}
			again, err := Render(scenario, options)
			if err != nil || again != frame {
				t.Fatalf("non-deterministic %s diagnostics: %v", view, err)
			}
			assertBoundedFrame(t, frame, width, 200)
			text := strings.Join(strings.Fields(frame), " ")
			for _, want := range []string{"TAO_AGENT", "TAO_UPDATE", "bad-provider", "bad-update", "bad-budget", "bad-theme", "bad-header", "bad-bool", "rejected on consumption:", "using default"} {
				if !strings.Contains(text, want) {
					t.Errorf("%s width %d missing %q:\n%s", view, width, want, frame)
				}
			}
		}
	}
	if len(scenario.Settings.RuntimeDefaults) != len(runtimeconfig.LoadEnv(nil).Status()) || len(scenario.Debug.RuntimeDefaults) != len(scenario.Settings.RuntimeDefaults) {
		t.Fatal("mixed-invalid scenario lost runtime rows")
	}
	for i, row := range scenario.Settings.RuntimeDefaults {
		if scenario.Debug.RuntimeDefaults[i].Name != row.Name || scenario.Debug.RuntimeDefaults[i].Warning != row.Warning {
			t.Fatalf("debug lost captured diagnostic: %+v", row)
		}
	}
}

func TestSettingsPreviewLeadsWithTruthfulOverrides(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	frame, err := Render(scenario, RenderOptions{View: ViewSettings, Width: 70, Height: 20, Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(frame, "\n"), "\n")
	sectionIndex := -1
	for index := 1; index < len(lines); index++ {
		if strings.TrimSpace(lines[index]) != "" {
			sectionIndex = index
			break
		}
	}
	if sectionIndex < 0 || !strings.Contains(lines[sectionIndex], "▌ OVERRIDES ") {
		t.Fatalf("Overrides does not follow the tab strip:\n%s", frame)
	}
	for _, want := range []string{"← env", "← damaged-repo", "← default", "warning: fixture warning"} {
		if !strings.Contains(frame, want) {
			t.Errorf("Settings preview missing override %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "3 repositories") || strings.Contains(frame, "need attention") {
		t.Fatalf("Settings preview unexpectedly contains a summary:\n%s", frame)
	}

	empty, _ := Lookup(ScenarioEmpty)
	withoutOverrides, err := Render(empty, RenderOptions{View: ViewSettings, Width: 70, Height: 20, Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(withoutOverrides, "OVERRIDES") {
		t.Fatalf("Settings preview renders an empty Overrides section:\n%s", withoutOverrides)
	}
}

func TestSettingsServiceEditsOnlyMemory(t *testing.T) {
	ctx := context.Background()
	service := NewSettingsService(tui.SettingsSnapshot{Repositories: []tui.RepositorySetting{{ID: "fixture", Values: []tui.SettingsValue{
		{Key: "agent", Kind: "string", Editable: true, Source: "env", Value: "pi"},
		{Key: "budget.slice.cost.stop", Kind: "number", Editable: true},
	}}}})
	value := "claude"
	if err := service.SetSetting(ctx, "fixture", "agent", &value); err != nil {
		t.Fatal(err)
	}
	snapshot, _ := service.Collect(ctx)
	row := snapshot.Repositories[0].Values[0]
	if row.Value != "pi" || row.Stored != "claude" || row.Source != "env" {
		t.Fatalf("mask lost: %+v", row)
	}
	value = "null"
	if err := service.SetSetting(ctx, "fixture", "budget.slice.cost.stop", &value); err != nil {
		t.Fatal(err)
	}
	snapshot, _ = service.Collect(ctx)
	if snapshot.Repositories[0].Values[1].Stored != "null" {
		t.Fatal("disabled cap lost")
	}
	if err := service.SetSetting(ctx, "fixture", "agent", nil); err != nil {
		t.Fatal(err)
	}
	snapshot, _ = service.Collect(ctx)
	if snapshot.Repositories[0].Values[0].Stored != "" {
		t.Fatal("unset retained stored value")
	}
	if err := service.SetSetting(ctx, "missing", "agent", nil); err == nil {
		t.Fatal("missing repository accepted")
	}
	value = "invalid-agent"
	if err := service.SetSetting(ctx, "fixture", "agent", &value); err == nil {
		t.Fatal("invalid agent accepted")
	}
}

func TestSettingsServiceClonesScopedRows(t *testing.T) {
	snapshot := tui.SettingsSnapshot{Values: []tui.SettingsValue{{Key: "agent", Choices: []string{"pi"}}}, Paths: []tui.SettingsRuntimeDefault{{Name: "home"}}, Repositories: []tui.RepositorySetting{{Values: []tui.SettingsValue{{Key: "agent", Choices: []string{"claude"}}}}}}
	service := NewSettingsService(snapshot)
	snapshot.Values[0].Choices[0] = "changed"
	first, err := service.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	first.Values[0].Choices[0] = "changed"
	first.Paths[0].Name = "changed"
	first.Repositories[0].Values[0].Choices[0] = "changed"
	second, err := service.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second.Values[0].Choices[0] != "pi" || second.Paths[0].Name != "home" || second.Repositories[0].Values[0].Choices[0] != "claude" {
		t.Fatalf("aliased snapshot: %+v", second)
	}
}

func TestSettingsFixtureCoversEveryRuntimeStatus(t *testing.T) {
	statuses := runtimeconfig.LoadEnv(func(string) (string, bool) { return "", false }).Status()
	var want []tui.SettingsRuntimeDefault
	for _, status := range statuses {
		row := tui.SettingsRuntimeDefault{Name: status.Name, Value: status.Value, Source: status.Source, Warning: status.Warning}
		switch row.Name {
		case runtimeconfig.EnvUpdate:
			row.Warning = "fixture warning"
		case runtimeconfig.EnvPullRequest:
			row.Value, row.Source = "false", "env"
		}
		want = append(want, row)
	}
	for _, value := range []string{"", "invalid-ambient-value"} {
		for _, key := range runtimeconfig.RuntimeEnvKeys() {
			t.Setenv(key, value)
		}
		scenario, _ := Lookup(ScenarioMixed)
		if !reflect.DeepEqual(scenario.Settings.RuntimeDefaults, want) {
			t.Fatalf("fixture rows = %+v, want %+v", scenario.Settings.RuntimeDefaults, want)
		}
		empty, _ := Lookup(ScenarioEmpty)
		if len(empty.Settings.RuntimeDefaults) != len(statuses) {
			t.Fatal("empty fixture row count differs")
		}
		for index, status := range statuses {
			row := tui.SettingsRuntimeDefault{Name: status.Name, Value: status.Value, Source: status.Source, Warning: status.Warning}
			if empty.Settings.RuntimeDefaults[index] != row {
				t.Fatalf("empty fixture row %d = %+v, want %+v", index, empty.Settings.RuntimeDefaults[index], row)
			}
		}
		scenario.Settings.RuntimeDefaults[0].Value = "mutated"
		again, _ := Lookup(ScenarioMixed)
		if !reflect.DeepEqual(again.Settings.RuntimeDefaults, want) {
			t.Fatal("fixture rows retain caller mutation")
		}
	}
}

func TestSettingsPreviewExercisesFinalizedGroupsAcrossWidths(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	for _, width := range []int{120, 80, 70} {
		frame, err := Render(scenario, RenderOptions{View: ViewSettings, Width: width, Height: 45, Plain: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"OVERRIDES", "EXECUTION · all default", "WORKFLOW", "SAFETY / UPDATE", "BUDGET",
			"Commit policy", "Execution mode", "Agent", "Session timeout",
			"TAO_PULL_REQUEST", "Review", "Max rework attempts", "20m0s",
			"TAO_UPDATE", "Skip permissions",
			"SLICE WARN", "SLICE STOP", "PLAN WARN", "Output tokens", "40 000", "150 000", "disabled", "Errored messages", "0",
		} {
			if !strings.Contains(frame, want) {
				t.Errorf("width %d Settings preview missing %q:\n%s", width, want, frame)
			}
		}
		if strings.Contains(frame, "Auto rework") {
			t.Errorf("width %d renders an unset deprecated alias:\n%s", width, frame)
		}
		for _, overriddenGroup := range []string{"WORKFLOW", "SAFETY / UPDATE"} {
			if strings.Contains(frame, overriddenGroup+" · all default") {
				t.Errorf("width %d Settings preview marks overridden %s group all default:\n%s", width, overriddenGroup, frame)
			}
		}
	}
}

func TestStressViewsAreCellBoundedAcrossWidths(t *testing.T) {
	scenario, _ := Lookup(ScenarioStress)
	required := map[View][]string{
		ViewPlans:    {"NEXT", "PLAN"},
		ViewNotes:    {"PREVIEW", "TAGS", "CREATED", "UPDATED"},
		ViewSettings: {"REPOSITORY DEFAULTS", "PR"},
		ViewDebug:    {"UI", "DOCTOR"},
		ViewTrends:   {"Trends · monthly", "n=20"},
	}
	for _, width := range []int{199, 120, 100, 80, 70} {
		for _, view := range Views() {
			t.Run(fmt.Sprintf("%s/%d", view, width), func(t *testing.T) {
				options := RenderOptions{View: view, Width: width, Height: 30, Plain: true, Color: true}
				frame, err := Render(scenario, options)
				if err != nil {
					t.Fatal(err)
				}
				assertBoundedFrame(t, frame, width, 30)
				_, dashboard := required[view]
				if dashboard {
					assertFullWidthFrame(t, frame, width)
				}
				switch view {
				case ViewPlans:
					assertUnicodeTableAlignment(t, frame, "REPO", "PLAN", "stress-")
				case ViewNotes:
					if width >= 80 {
						assertUnicodeTableAlignment(t, frame, "REPO", "PREVIEW", "Stress note")
					} else if frameLineContaining(frame, "TIER", "PREVIEW") == "" {
						t.Fatal("narrow Notes table lost tier/preview columns")
					}
				}

				options.Color = false
				plain, err := Render(scenario, options)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(plain, "\x1b[") {
					t.Fatalf("ProfileNone plain frame contains an ANSI CSI sequence: %q", plain)
				}
				assertBoundedFrame(t, plain, width, 30)
				if dashboard {
					assertFullWidthFrame(t, plain, width)
				}
				for _, want := range required[view] {
					if !strings.Contains(plain, want) {
						t.Errorf("ProfileNone plain %s frame missing %q:\n%s", view, want, plain)
					}
				}
			})
		}
	}
}

func TestDashboardViewsRemoveZeroInformationColumns(t *testing.T) {
	stress, _ := Lookup(ScenarioStress)
	notes, err := Render(stress, RenderOptions{View: ViewNotes, Width: 120, Height: 30, Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	header := frameLineContaining(notes, "REPO", "PREVIEW")
	if header == "" {
		t.Fatalf("Notes preview has no list header:\n%s", notes)
	}
	for _, column := range []string{"STATUS", "ID"} {
		if slices.Contains(strings.Fields(header), column) {
			t.Errorf("Notes list retained zero-information %s column: %q", column, header)
		}
	}

	allDefaults, _ := Lookup(ScenarioEmpty)
	settings, err := Render(allDefaults, RenderOptions{View: ViewSettings, Width: 120, Height: 60, Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(settings, "all default") {
		t.Fatalf("Settings fixture does not exercise all-default groups:\n%s", settings)
	}
	if strings.Contains(settings, "SOURCE") {
		t.Fatalf("Settings all-default view retained a SOURCE column:\n%s", settings)
	}

	debug, err := Render(allDefaults, RenderOptions{View: ViewDebug, Width: 120, Height: 60, Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(debug, "RUNTIME DEFAULTS") {
		t.Fatalf("Debug view duplicated the full runtime defaults table:\n%s", debug)
	}
	for _, name := range []string{"TAO_AGENT", "TAO_COMMIT_POLICY", "TAO_EXECUTION_MODE", "TAO_REVIEW", "TAO_SESSION_TIMEOUT"} {
		if strings.Contains(debug, name) {
			t.Errorf("Debug view duplicated default runtime row %q:\n%s", name, debug)
		}
	}
}

func TestPlanDetailShortcutPreviewIsContextAware(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	frame, err := Render(scenario, RenderOptions{
		View: ViewPlanDetail, Width: 72, Height: 16, Plain: true, ShowShortcuts: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Keyboard shortcuts", "Switch detail tabs", "Previous / next plan", "PgUp / PgDn", "Scroll/select line or page", "Open slice on Slices tab", "Return to plans"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("plan detail shortcut preview missing %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "Search plans and notes") {
		t.Fatalf("plan detail shortcut preview contains dashboard search action:\n%s", frame)
	}
}

func TestSliceDetailShortcutPreviewIsContextAware(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	frame, err := Render(scenario, RenderOptions{
		View: ViewSliceDetail, Width: 72, Height: 12, Plain: true, ShowShortcuts: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Keyboard shortcuts", "PgUp / PgDn", "Scroll details / page", "Return to plan", "Close shortcuts"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("slice detail shortcut preview missing %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "Move slice selection") || strings.Contains(frame, "Search plans and notes") {
		t.Fatalf("slice detail shortcut preview contains unavailable actions:\n%s", frame)
	}
}

func TestEmptyAndStressScenarios(t *testing.T) {
	empty, _ := Lookup(ScenarioEmpty)
	plans, err := Render(empty, RenderOptions{View: ViewPlans, Width: 50, Height: 8, Plain: true})
	if err != nil || !strings.Contains(plans, "No plans.") {
		t.Fatalf("empty plans frame error=%v:\n%s", err, plans)
	}
	notes, err := Render(empty, RenderOptions{View: ViewNotes, Width: 50, Height: 8, Plain: true})
	if err != nil || !strings.Contains(notes, "No open notes.") {
		t.Fatalf("empty notes frame error=%v:\n%s", err, notes)
	}
	if _, err := Render(empty, RenderOptions{View: ViewPlanDetail, Width: 50, Height: 8}); err == nil {
		t.Fatal("empty scenario rendered unavailable plan detail")
	}
	if _, err := Render(empty, RenderOptions{View: ViewNoteDetail, Width: 50, Height: 8, Plain: true}); err == nil || !strings.Contains(err.Error(), "fixture has no notes") {
		t.Fatalf("empty scenario note detail error = %v, want actionable no-notes error", err)
	}

	stress, _ := Lookup(ScenarioStress)
	if len(stress.Snapshot.Rows) != 36 || len(stress.Notes.Notes) != 30 {
		t.Fatalf("stress fixture sizes = %d plans, %d notes", len(stress.Snapshot.Rows), len(stress.Notes.Notes))
	}
	for _, options := range []RenderOptions{
		{View: ViewPlans, Width: 44, Height: 9, Selection: 25, Plain: true},
		{View: ViewNotes, Width: 44, Height: 9, Selection: 25, Plain: true},
		{View: ViewPlanDetail, Width: 44, Height: 9, Selection: 1, Plain: true},
	} {
		frame, err := Render(stress, options)
		if err != nil {
			t.Fatalf("stress %s: %v", options.View, err)
		}
		assertBoundedFrame(t, frame, options.Width, options.Height)
	}
	if !strings.Contains(stress.Notes.Notes[0].Text, "日本語") || !strings.Contains(stress.Plans[0].Log, "🧭") {
		t.Fatal("stress fixture lost unicode values")
	}
}

func TestDetailRepositoryLookupLogsAndCancellation(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	repository := scenario.NewDetailRepository()
	planDir := scenario.Plans[0].PlanDir
	for _, row := range scenario.Snapshot.Rows {
		if row.PlanDir == "" {
			continue
		}
		if _, err := repository.ResolvePlan(context.Background(), row.PlanDir); err != nil {
			t.Fatalf("plan row %q has no detail fixture: %v", row.PlanID, err)
		}
		if _, err := repository.ReadLogTail(row.PlanDir, 1); err != nil {
			t.Fatalf("plan row %q has no log fixture: %v", row.PlanID, err)
		}
	}

	detail, err := repository.ResolvePlan(context.Background(), planDir)
	if err != nil {
		t.Fatal(err)
	}
	if detail.State.Plan.ID != "live" || detail.Dir != planDir {
		t.Fatalf("resolved detail = id %q dir %q", detail.State.Plan.ID, detail.Dir)
	}
	detail.State.Plan.Title = "mutated"
	fresh, _ := repository.ResolvePlan(context.Background(), planDir)
	if fresh.State.Plan.Title == "mutated" {
		t.Fatal("detail repository returned shared plan data")
	}

	tail, err := repository.ReadLogTail(planDir, 2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(strings.TrimSuffix(tail, "\n"), "\n") != 1 || !strings.Contains(tail, "go test") {
		t.Fatalf("two-line fixture tail = %q", tail)
	}
	if _, err := repository.ResolvePlan(context.Background(), "fixture://missing"); !errors.Is(err, ErrUnknownPlan) {
		t.Fatalf("unknown detail error = %v", err)
	}
	if _, err := repository.ReadLogTail("fixture://missing", 1); !errors.Is(err, ErrUnknownPlan) {
		t.Fatalf("unknown log error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	followed := make(chan error, 1)
	go func() { followed <- repository.FollowLog(ctx, planDir, io.Discard) }()
	select {
	case err := <-followed:
		t.Fatalf("FollowLog returned before cancellation: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-followed:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("FollowLog cancellation error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("FollowLog did not stop after cancellation")
	}
}

func TestPlansPreviewUsesSelectedTheme(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	gruvbox, ok := theme.Lookup("gruvbox")
	if !ok {
		t.Fatal("gruvbox is not available")
	}
	for _, color := range []bool{true, false} {
		options := RenderOptions{View: ViewPlans, Width: 120, Height: 30, Plain: true, Color: color, Theme: theme.Default()}
		defaultFrame, err := Render(scenario, options)
		if err != nil {
			t.Fatal(err)
		}
		options.Theme = gruvbox
		gruvboxFrame, err := Render(scenario, options)
		if err != nil {
			t.Fatal(err)
		}
		if color && defaultFrame == gruvboxFrame {
			t.Fatal("colored plans frames are identical under different themes")
		}
		if stripCSI(defaultFrame) != stripCSI(gruvboxFrame) {
			t.Fatal("theme selection changed visible text")
		}
		if !color && defaultFrame != gruvboxFrame {
			t.Fatal("theme selection changed non-color output")
		}
	}
}

func TestPlainOutputRemovesOnlyScreenControls(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	frame, err := Render(scenario, RenderOptions{View: ViewPlans, Width: 120, Height: 30, Color: true, Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(frame, "\x1b[H") || strings.Contains(frame, "\x1b[2J") {
		t.Fatalf("plain frame retained screen controls: %q", frame[:min(len(frame), 20)])
	}
	if !strings.Contains(frame, "\x1b[38;2;") || !strings.Contains(frame, "\x1b[0m") {
		t.Fatal("plain colored frame stripped intentional SGR styling")
	}

	styled := "\x1b[?1049h\x1b[?25l\x1b[H\x1b[2J\x1b[36mvisible\x1b[0m\n"
	if got, want := PlainFrame(styled), "\x1b[36mvisible\x1b[0m\n"; got != want {
		t.Fatalf("PlainFrame() = %q, want %q", got, want)
	}
}

func TestRenderRejectsInvalidOptions(t *testing.T) {
	scenario, _ := Lookup(ScenarioMixed)
	for _, options := range []RenderOptions{
		{View: ViewPlans, Height: 10},
		{View: ViewPlans, Width: 10},
		{View: ViewPlans, Width: 10, Height: 10, Selection: -1},
		{View: View("unknown"), Width: 10, Height: 10},
		{View: ViewNotes, Width: 10, Height: 10, Selection: 99},
		{View: ViewPlanDetail, Width: 10, Height: 10, PlanDir: "fixture://missing"},
		{View: ViewSliceDetail, Width: 10, Height: 10, SliceID: "missing"},
		{View: ViewNoteDetail, Width: 10, Height: 10, ShowShortcuts: true},
		{View: ViewPlanDetail, Width: 10, Height: 10, SearchQuery: "owner"},
	} {
		if _, err := Render(scenario, options); err == nil {
			t.Fatalf("Render accepted invalid options: %+v", options)
		}
	}
}

func assertBoundedFrame(t *testing.T, frame string, width, height int) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(frame, "\n"), "\n")
	if len(lines) > height {
		t.Fatalf("frame has %d lines, height is %d:\n%s", len(lines), height, frame)
	}
	for _, line := range lines {
		if got := fixtureVisibleWidth(line); got > width {
			t.Fatalf("frame line has %d visible cells, width is %d: %q", got, width, line)
		}
	}
}

func assertFullWidthFrame(t *testing.T, frame string, width int) {
	t.Helper()
	for index, line := range strings.Split(strings.TrimSuffix(frame, "\n"), "\n") {
		if got := fixtureVisibleWidth(line); got != width {
			t.Fatalf("frame line %d has %d visible cells, want %d: %q", index+1, got, width, line)
		}
	}
}

func frameLineContaining(frame string, values ...string) string {
	for _, line := range strings.Split(strings.TrimSuffix(frame, "\n"), "\n") {
		matches := true
		for _, value := range values {
			matches = matches && strings.Contains(line, value)
		}
		if matches {
			return stripCSI(line)
		}
	}
	return ""
}

func assertUnicodeTableAlignment(t *testing.T, frame, firstHeader, secondHeader, rowSecond string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(frame, "\n"), "\n")
	var header string
	for _, line := range lines {
		plain := stripCSI(line)
		if strings.Contains(plain, firstHeader) && strings.Contains(plain, secondHeader) {
			header = plain
			break
		}
	}
	if header == "" {
		t.Fatalf("frame has no %s/%s table header:\n%s", firstHeader, secondHeader, frame)
	}
	firstStart := fixtureCellOffset(t, header, firstHeader)
	secondStart := fixtureCellOffset(t, header, secondHeader)
	seen := make(map[string]bool)
	for _, line := range lines {
		plain := stripCSI(line)
		if !strings.HasPrefix(plain, "  ") || !strings.Contains(plain, rowSecond) {
			continue
		}
		for _, repository := range []string{"日本語リポジトリ", "emoji-🧭-workspace", "combining-é-repo"} {
			if !strings.Contains(plain, repository) {
				continue
			}
			seen[repository] = true
			if got := fixtureCellOffset(t, plain, repository); got != firstStart {
				t.Errorf("%s row starts at cell %d, %s header starts at %d: %q", repository, got, firstHeader, firstStart, plain)
			}
			if got := fixtureCellOffset(t, plain, rowSecond); got != secondStart {
				t.Errorf("%s row %s column starts at cell %d, header starts at %d: %q", repository, secondHeader, got, secondStart, plain)
			}
		}
	}
	for _, repository := range []string{"日本語リポジトリ", "emoji-🧭-workspace", "combining-é-repo"} {
		if !seen[repository] {
			t.Errorf("frame has no visible %s table row for %q", secondHeader, repository)
		}
	}
}

func fixtureCellOffset(t *testing.T, line, marker string) int {
	t.Helper()
	index := strings.Index(line, marker)
	if index < 0 {
		t.Fatalf("line has no marker %q: %q", marker, line)
	}
	return fixtureVisibleWidth(line[:index])
}

func fixtureVisibleWidth(value string) int {
	width := 0
	for _, r := range stripCSI(value) {
		switch {
		case r == 0 || unicode.IsControl(r) || unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
			continue
		case r >= 0x1100 && (r <= 0x115F || r == 0x2329 || r == 0x232A ||
			(r >= 0x2E80 && r <= 0xA4CF) || (r >= 0xAC00 && r <= 0xD7A3) ||
			(r >= 0xF900 && r <= 0xFAFF) || (r >= 0xFE10 && r <= 0xFE19) ||
			(r >= 0xFE30 && r <= 0xFE6F) || (r >= 0xFF00 && r <= 0xFF60) ||
			(r >= 0xFFE0 && r <= 0xFFE6) || (r >= 0x1F000 && r <= 0x1FAFF) ||
			(r >= 0x20000 && r <= 0x3FFFD)):
			width += 2
		default:
			width++
		}
	}
	return width
}

func stripCSI(value string) string {
	var result strings.Builder
	for index := 0; index < len(value); {
		if value[index] == '\x1b' && index+1 < len(value) && value[index+1] == '[' {
			index += 2
			for index < len(value) {
				final := value[index] >= '@' && value[index] <= '~'
				index++
				if final {
					break
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(value[index:])
		result.WriteRune(r)
		index += size
	}
	return result.String()
}
