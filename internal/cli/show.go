package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	mergepkg "github.com/iamseth/tao/internal/merge"
	"github.com/iamseth/tao/internal/monitor"
	"github.com/iamseth/tao/internal/plan"
	runpkg "github.com/iamseth/tao/internal/run"
	"github.com/iamseth/tao/internal/runstatus"
	"github.com/iamseth/tao/internal/taodata"
	"github.com/iamseth/tao/internal/theme"
	planview "github.com/iamseth/tao/internal/view"
)

var showCommand = commandMetadata{
	name:                  "show",
	minPrefix:             "s",
	usageLines:            []string{"show (s) [--json] <plan-id-or-slug>"},
	completionDescription: "Show plan details and the recommended next action",
	long:                  "Show detailed status for a Tao plan and the single safest recommended next action. Use --json for an explicit structured projection.",
	examples: "  tao show my-plan\n" +
		"  tao show --json 20260628-1618-kubectl-style-help",
	registerFlags: registerShowFlags,
	completion: completionContext{
		positional: completionPositional{index: 1, label: "plan", completer: completePlanIDs},
	},
	repository: repositoryDefault,
	execute: func(c commandContext) error {
		return c.app.show(c.ctx, c.repo, c.args)
	},
}

func registerShowFlags(fs *flag.FlagSet) {
	fs.Bool("json", false, "write JSON")
}

func (a App) show(ctx context.Context, repo plan.Repository, args []string) error {
	fs, positional, err := a.parseArgs("show", args, registerShowFlags)
	if err != nil {
		return err
	}
	if err := requirePositionals(positional, 1, "usage: tao show [--json] <plan-id-or-slug>"); err != nil {
		return err
	}
	loaded, err := planview.LoadPlan(ctx, repo, positional[0], planview.Options{})
	if err != nil {
		return err
	}
	root := strings.TrimSpace(loaded.Detail.State.Repo.Root)
	var merging *showMergeInProgress
	switch loaded.Derived.NextAction.Primary.Kind {
	case plan.PlanActionRecoverMerge, plan.PlanActionRestartMerge, plan.PlanActionRebaseAndReview:
		registry := taodata.NewRegistry("")
		repoID := taodata.RepoID(root)
		store := runstatus.NewStore(registry.RuntimeStatusDir(taodata.Repo{ID: repoID}), nil)
		if owner, ok := monitor.LiveMergeOwnerFor(loaded.Detail.Dir, loaded.Detail.State.Plan.ID, repoID, plan.ReadRunLock, store, loaded.Now); ok {
			merging = &showMergeInProgress{PID: owner.PID, Phase: owner.Phase}
		}
	}
	if root != "" && merging == nil {
		observation, inspectErr := mergepkg.NewService(root, a.mergeRunner()).InspectSingleMergeIntentRecovery(ctx, loaded.Detail)
		if inspectErr == nil {
			loaded.Detail.SingleMergeIntentRecovery = &observation
			loaded.Derived = plan.Derive(loaded.Detail, loaded.Now)
		}
	}
	ws := loaded.Detail.State.Workspace
	isolated := false
	if ws != nil {
		switch strings.TrimSpace(ws.Strategy) {
		case plan.WorkspaceStrategyWorktree, "worktree":
			isolated = true
		case "":
			isolated = strings.TrimSpace(ws.Path) != "" || strings.TrimSpace(ws.Root) != ""
		}
	}
	primary := loaded.Derived.NextAction.Primary
	if merging == nil && isolated && primary.Kind == plan.PlanActionRun && primary.Reason == "the next pending slice is runnable" {
		if inspection, inspectErr := runpkg.InspectRunnableWorkspace(ctx, loaded.Detail, a.CommandRunner); inspectErr == nil && !inspection.Runnable {
			loaded.Derived.NextAction = plan.PlanNextAction{Primary: plan.PlanAction{Kind: plan.PlanActionNone, Class: plan.PlanActionClassRecovery, Command: inspection.SuggestedCommand, Reason: inspection.Reason}, Alternatives: []plan.PlanAction{}}
		}
	}
	if flagBoolValue(fs, "json") {
		encoder := json.NewEncoder(a.Out)
		encoder.SetIndent("", "  ")
		payload := loaded.ShowPayload()
		if merging != nil {
			payload.NextAction = plan.PlanNextAction{Primary: plan.PlanAction{
				Kind: plan.PlanActionNone, Class: plan.PlanActionClassProgress,
				Instruction: "Wait for the active merge to finish.", Reason: "merge is in progress",
			}, Alternatives: []plan.PlanAction{}}
		}
		var blocker *blockerView
		if slice := runBlockedSlice(loaded.Detail, loaded.Derived); slice != nil && slice.Status == plan.StatusBlocked {
			block := runpkg.NewBlockedSliceError(loaded.Detail, slice.ID, "", nil)
			view := a.projectBlocker(ctx, loaded.Detail, block)
			blocker = &view
		}
		return encoder.Encode(struct {
			planview.ShowPayload
			Blocker         *blockerView         `json:"blocker,omitempty"`
			MergeInProgress *showMergeInProgress `json:"merge_in_progress,omitempty"`
		}{ShowPayload: payload, Blocker: blocker, MergeInProgress: merging})
	}
	a, err = a.settingsForPlanRoot(ctx, root)
	if err != nil {
		return err
	}
	budget, err := a.envSnapshot().Budget()
	if err != nil {
		return err
	}
	return a.renderPlanDetailWithMerge(a.Out, loaded, budget.Warn(), merging)
}

// showMergeInProgress is transient presentation, not lifecycle evidence.
type showMergeInProgress struct {
	PID   int             `json:"pid"`
	Phase runstatus.Phase `json:"phase"`
}

// This local show projection is deliberately separate from share-safe reports.
func renderFinalContractHistory(out io.Writer, detail *plan.PlanDetail) error {
	p := detail.State.Plan
	text := func(s string) string {
		if len(s) > 512 {
			s = s[:512] + "…"
		}
		return fmt.Sprintf("%+q", s)
	}
	if c := p.FinalVerificationContract; c != nil {
		if err := writef(out, "Final contract: revision %d; comparison permitted: %t\n  Command: %s; cwd: %s\n", c.Revision, c.ComparisonPermitted, text(c.Command), text(c.CWD)); err != nil {
			return err
		}
	}
	if f := p.FinalVerification; f != nil {
		line := "Final verification: " + text(f.Result)
		if f.FailureKind != "" {
			line += "; failure kind: " + text(string(f.FailureKind))
		}
		if err := writeln(out, line); err != nil {
			return err
		}
		if f.Details != "" {
			if err := writef(out, "  Reason: %s\n", text(f.Details)); err != nil {
				return err
			}
		}
		if f.Comparison != nil {
			if err := writeln(out, "Comparison observations (diagnostic, not proof of environment equivalence):"); err != nil {
				return err
			}
			for i, observation := range f.Comparison.Runs {
				if i >= 3 {
					break
				}
				if err := writef(out, "  %s\n", text("head "+observation.HeadSHA+": "+observation.Result)); err != nil {
					return err
				}
			}
		}
	}
	history := p.FinalVerificationCorrections
	if len(history) > 16 {
		if err := writeln(out, "Earlier correction history omitted from display."); err != nil {
			return err
		}
		history = history[len(history)-16:]
	}
	for _, audit := range history {
		if err := writef(out, "Correction revision %d (audit only): %s\n  Removed coverage: %s\n  Deferred checks: %s\n  Superseded repairs: %s\n", audit.NewContract.Revision, text(audit.Ruling), text(strings.Join(audit.CoverageRemoved, ", ")), text(strings.Join(audit.DeferredChecks, ", ")), text(strings.Join(audit.SupersededSlices, ", "))); err != nil {
			return err
		}
	}
	if len(p.FinalVerificationCorrections) > 0 {
		return writef(out, "Completed work preserved; lifetime repair attempts: %d/%d (superseded attempts still count). Every correction requires passing current verification and fresh review; reduced coverage is not build-equivalent.\n", plan.VerificationRepairAttemptCount(detail), plan.VerificationRepairAttemptCap)
	}
	return nil
}

func (a App) renderPlanDetail(out io.Writer, loaded planview.Plan) error {
	return a.renderPlanDetailWithThresholds(out, loaded, plan.DefaultAgentBudgetThresholds())
}

func (a App) renderPlanDetailWithThresholds(out io.Writer, loaded planview.Plan, thresholds plan.AgentBudgetThresholds) error {
	return a.renderPlanDetailWithMerge(out, loaded, thresholds, nil)
}

func (a App) renderPlanDetailWithMerge(out io.Writer, loaded planview.Plan, thresholds plan.AgentBudgetThresholds, merging *showMergeInProgress) error {
	detail := loaded.Detail
	derived := loaded.Derived
	now := loaded.Now
	state := detail.State
	lifecycleStatus := plan.PlanLifecycleStatus(detail)
	palette := a.outputPalette(out)
	if err := writef(out, "%s\n", state.Plan.Title); err != nil {
		return err
	}
	if err := writef(out, "ID: %s\n", state.Plan.ID); err != nil {
		return err
	}
	statusText := lifecycleStatus
	if lifecycleStatus == plan.StatusBlocked {
		statusText += " (waiting for outside action)"
	}
	statusText = colorStatus(palette, statusText, lifecycleStatus)
	if err := writef(out, "Status: %s\n", statusText); err != nil {
		return err
	}
	payload := loaded.ShowPayload()
	if capture := payload.PromptCapture; capture != nil {
		if err := writef(out, "Prompts: %d captured (tao log --prompts %s)\n", capture.Count, state.Plan.ID); err != nil {
			return err
		}
	}
	if abandonment := payload.Abandonment; abandonment != nil {
		abandonedAt := "-"
		if abandonment.AbandonedAt != nil {
			abandonedAt = abandonment.AbandonedAt.Format(time.RFC3339)
		}
		if err := writef(out, "Abandoned: %s\nAbandonment reason: %s\n", abandonedAt, planview.FormatAbandonmentText(abandonment.Reason)); err != nil {
			return err
		}
	}
	if merging != nil {
		phase := string(merging.Phase)
		if phase == "" {
			phase = "-"
		}
		if err := writef(out, "Merge in progress: pid %d, phase %s\n", merging.PID, phase); err != nil {
			return err
		}
	} else {
		if err := renderNextAction(out, loaded.DisplayNextAction()); err != nil {
			return err
		}
		if event := plan.LatestRunAbort(detail.Events); event != nil {
			kind := event.AbortKind
			if kind == "" {
				kind = plan.RunAbortKindOther
			}
			if err := writef(out, "Last run exited (%s) at %s: %s\n", kind, event.Timestamp.Format(time.RFC3339), event.Message); err != nil {
				return err
			}
		}
	}
	if err := renderFinalContractHistory(out, detail); err != nil {
		return err
	}
	if recovery := derived.FinalizationRecovery; recovery != nil {
		if err := writef(out, "Finalization failure: %s (%s)\n", recovery.Phase, recovery.Category); err != nil {
			return err
		}
		if err := writef(out, "Failed at: %s\n", recovery.FailedAt.UTC().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	if err := writef(out, "Repo: %s %s\n", state.Repo.Name, state.Repo.Branch); err != nil {
		return err
	}
	if err := writef(out, "Started: %s\n", plan.FormatHumanTime(state.Plan.Timing.StartedAt, now)); err != nil {
		return err
	}
	if err := writef(out, "Completed: %s\n", plan.FormatHumanTime(state.Plan.Timing.CompletedAt, now)); err != nil {
		return err
	}
	if err := writef(out, "Elapsed: %s\n", plan.FormatDuration(derived.Elapsed)); err != nil {
		return err
	}
	if err := writef(out, "Last Activity: %s\n", plan.FormatHumanTime(state.Plan.Timing.LastActivityAt, now)); err != nil {
		return err
	}
	if len(detail.Warnings) > 0 {
		if err := writeln(out, "Warnings:"); err != nil {
			return err
		}
		for _, warning := range detail.Warnings {
			if err := writef(out, "- %s\n", warning); err != nil {
				return err
			}
		}
	}
	if err := planview.RenderAgentBudgetWarnings(out, plan.AgentBudgetWarnings(detail, thresholds)); err != nil {
		return err
	}
	if err := planview.RenderShowTelemetry(out, planview.ProjectShowTelemetry(detail.Events)); err != nil {
		return err
	}
	if err := planview.RenderShowRework(out, planview.ProjectShowRework(detail.Events)); err != nil {
		return err
	}
	if stats := detail.PlanningSession.Stats; stats != nil {
		planningSummary := plan.SummarizePlanningSessionMetrics(stats, state.CreatedAt)
		if err := writeln(out, "\nPlanning Session:"); err != nil {
			return err
		}
		if !planningSummary.Valid {
			reason := planningSummary.UnavailableReason
			if reason == "" {
				reason = "planning metrics unavailable"
			}
			return writef(out, "Unavailable: %s\n", reason)
		}
		if err := writef(out, "Duration: %s\n", plan.FormatDuration(planningSummary.Duration)); err != nil {
			return err
		}
		if err := writef(out, "Tokens: %d\n", stats.TotalTokens); err != nil {
			return err
		}
		if err := writef(out, "Messages: %d\n", stats.TotalMessages); err != nil {
			return err
		}
		if err := writef(out, "Model: %s\n", planview.Empty(stats.ModelID)); err != nil {
			return err
		}
		if err := writef(out, "Provider: %s\n", planview.Empty(stats.ProviderID)); err != nil {
			return err
		}
		if err := writef(out, "Cost: $%.4f\n", stats.Cost); err != nil {
			return err
		}
		if err := writef(out, "Session ID: %s\n", planview.Empty(stats.SessionID)); err != nil {
			return err
		}
	}

	if err := writeln(out, "\nSlices:"); err != nil {
		return err
	}
	for i, slice := range detail.Slices.Slices {
		if i > 0 {
			if err := writeln(out, ""); err != nil {
				return err
			}
		}
		if err := renderShowSlice(out, slice, now, palette); err != nil {
			return err
		}
		if err := renderShowBlockerEvidence(out, detail, slice); err != nil {
			return err
		}
	}

	if len(detail.Events) > 0 {
		if err := writeln(out, "\nRecent Events:"); err != nil {
			return err
		}
		start := max(len(detail.Events)-5, 0)
		for _, event := range detail.Events[start:] {
			message := event.Message
			switch event.Type {
			case plan.EventTypeFinalVerification:
				if event.Result == "failed" {
					if hint := planview.FormatFinalVerificationHint(event.Reason); hint != "" {
						message = event.Message + ": first failing " + hint
					}
				}
			case plan.EventTypeSliceBlocked:
				message = planview.FormatBlockerText(event.Reason).Concise
			case plan.EventTypeFinalizationFailed, plan.EventTypeFinalizationFailureCleared:
				if recovery := plan.FinalizationRecoveryFromFailure(event.FinalizationFailure); recovery != nil {
					message = string(recovery.Phase) + " " + recovery.Category + "; recovery: " + recovery.RecoveryAction
				}
			}
			if err := writef(out, "- %s %s %s\n", event.Timestamp.Format(time.RFC3339), event.Type, message); err != nil {
				return err
			}
		}
	}

	return nil
}

func renderNextAction(out io.Writer, next plan.PlanNextAction) error {
	if err := renderPrimaryNextAction(out, next); err != nil {
		return err
	}
	for _, alternative := range next.Alternatives {
		if err := writef(out, "  Alternative (%s): %s — %s\n", alternative.Class, alternative.Command, alternative.Reason); err != nil {
			return err
		}
	}
	return nil
}

// renderPrimaryNextAction keeps ordinary command guidance aligned with the
// shared read-only lifecycle projection without promoting administrative
// alternatives alongside the safest recommendation.
func renderPrimaryNextAction(out io.Writer, next plan.PlanNextAction) error {
	guidance := next.Primary.Command
	if guidance == "" {
		guidance = next.Primary.Instruction
	}
	if guidance == "" {
		guidance = "No action"
	}
	if err := writef(out, "Next: %s\n", guidance); err != nil {
		return err
	}
	return writef(out, "Reason: %s\n", next.Primary.Reason)
}

func renderShowBlockerEvidence(out io.Writer, detail *plan.PlanDetail, slice plan.Slice) error {
	if slice.Status != plan.StatusBlocked {
		return nil
	}
	for i := len(detail.Events) - 1; i >= 0; i-- {
		event := detail.Events[i]
		if event.Type != plan.EventTypeSliceBlocked || event.SliceID != slice.ID {
			continue
		}
		if event.BlockerClassification == plan.BlockerClassificationPlanOwned {
			return writef(out, "  Classification: plan_owned (%s)\n  Paths: %s\n",
				planview.FormatBlockerText(event.Command).Detailed,
				planview.FormatBlockerText(strings.Join(event.Paths, ", ")).Detailed)
		}
		break
	}
	return nil
}

func renderShowSlice(out io.Writer, slice plan.Slice, now time.Time, palette theme.Palette) error {
	const labelWidth = len("Completed:")
	const summaryWidth = 72

	statusText := colorStatus(palette, slice.Status, slice.Status)
	if err := writef(out, "%s  %s  %s\n", statusText, slice.ID, planview.Empty(slice.Title)); err != nil {
		return err
	}
	fields := []struct {
		label string
		value string
	}{
		{label: "Duration", value: plan.FormatDuration(plan.SliceDuration(slice, now))},
		{label: "Started", value: plan.FormatHumanTime(slice.Timing.StartedAt, now)},
		{label: "Completed", value: plan.FormatHumanTime(slice.Timing.CompletedAt, now)},
	}
	for _, field := range fields {
		if err := writef(out, "  %-*s %s\n", labelWidth, field.label+":", field.value); err != nil {
			return err
		}
	}

	lines := wrapText(planview.Empty(slice.Goal), summaryWidth)
	if err := writef(out, "  %-*s %s\n", labelWidth, "Summary:", lines[0]); err != nil {
		return err
	}
	indent := "  " + strings.Repeat(" ", labelWidth) + " "
	for _, line := range lines[1:] {
		if err := writef(out, "%s%s\n", indent, line); err != nil {
			return err
		}
	}
	rulings := plan.SliceRulings(slice.Notes)
	for i, ruling := range rulings {
		rulings[i] = strings.TrimSpace(strings.TrimPrefix(ruling, "Ruling:"))
	}
	if err := renderShowSliceBlock(out, "Rulings", rulings, summaryWidth); err != nil {
		return err
	}
	amendments := make([]string, 0, len(slice.Amendments))
	for _, amendment := range slice.Amendments {
		text := fmt.Sprintf("%s [%s]: %s",
			amendment.AmendedAt.UTC().Format(time.RFC3339),
			strings.Join(amendment.Fields, ", "),
			amendment.Reason)
		for _, pair := range amendment.VerificationCommands {
			text += fmt.Sprintf("; %s -> %s", pair.Old, pair.New)
		}
		amendments = append(amendments, text)
	}
	if err := renderShowSliceBlock(out, "Amendments", amendments, summaryWidth); err != nil {
		return err
	}
	if slice.Status == plan.StatusBlocked {
		blockerLines := wrapText(planview.FormatBlockerText(slice.BlockerNote).Detailed, summaryWidth)
		if err := writef(out, "  Blocker Reason: %s\n", blockerLines[0]); err != nil {
			return err
		}
		blockerIndent := strings.Repeat(" ", len("  Blocker Reason: "))
		for _, line := range blockerLines[1:] {
			if err := writef(out, "%s%s\n", blockerIndent, line); err != nil {
				return err
			}
		}
	}
	return nil
}

// renderShowSliceBlock prints a labeled block of wrapped entries beneath a
// slice, such as agent Rulings or operator Amendments, and prints nothing
// when there are no entries.
func renderShowSliceBlock(out io.Writer, label string, entries []string, width int) error {
	if len(entries) == 0 {
		return nil
	}
	if err := writef(out, "  %s:\n", label); err != nil {
		return err
	}
	indent := strings.Repeat(" ", len("  "+label+": "))
	for _, entry := range entries {
		for _, line := range wrapText(entry, width) {
			if err := writef(out, "%s%s\n", indent, line); err != nil {
				return err
			}
		}
	}
	return nil
}
