package run

import (
	"context"
	"fmt"

	"github.com/iamseth/tao/internal/gitops"
	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/workspace"
)

// WorkspaceInspection is a read-only presentation verdict, never recovery authority.
type WorkspaceInspection struct {
	Runnable         bool
	Reason           string
	SuggestedCommand string
}

// InspectRunnableWorkspace inspects the automatic-start boundary without recording
// advancement or recovering a rebase. Inspection errors leave presentation to callers.
func InspectRunnableWorkspace(ctx context.Context, detail *plan.PlanDetail, runner CommandRunner) (WorkspaceInspection, error) {
	if runner == nil {
		runner = defaultCommandRunner
	}
	execution := runExecution{Config: ExecutionConfig{ResolvedRunOptions: ResolvedRunOptions{ExecutionMode: ExecutionModeIsolated, CommitPolicy: CommitPolicySlice}}, Dependencies: RunDependencies{CommandRunner: runner}}
	verdict, err := classifyRecordedWorkspaceBeforeAutomaticStart(ctx, detail, execution)
	if err != nil {
		return WorkspaceInspection{}, err
	}
	switch verdict.kind {
	case recordedWorkspaceRefuse:
		return WorkspaceInspection{Reason: verdict.reason, SuggestedCommand: verdict.suggestedCommand}, nil
	case recordedWorkspaceRecoverRebase:
		return WorkspaceInspection{Reason: "run tao run to recover the workspace rebase", SuggestedCommand: "tao run " + detail.State.Plan.ID}, nil
	default:
		return WorkspaceInspection{Runnable: true}, nil
	}
}

// WorkspaceAdoptDependencies supplies live inspection and compare-and-set persistence.
type WorkspaceAdoptDependencies struct {
	CommandRunner CommandRunner
	Record        WorkspaceBoundaryRecorder
}

// WorkspaceAdoptResult describes a workspace mirror update, not lifecycle authority.
type WorkspaceAdoptResult struct {
	Branch, PreviousHead, Head string
	Changed                    bool
}

// AdoptWorkspaceHead re-pins a clean descendant boundary. Callers must hold plan ownership.
func AdoptWorkspaceHead(ctx context.Context, detail *plan.PlanDetail, deps WorkspaceAdoptDependencies) (WorkspaceAdoptResult, error) {
	var result WorkspaceAdoptResult
	if detail == nil || detail.State.Workspace == nil {
		return result, fmt.Errorf("adopt requires a recorded isolated worktree")
	}
	ws := detail.State.Workspace
	if !recordedAutomaticWorktree(ws) {
		return result, fmt.Errorf("adopt requires an isolated worktree")
	}
	if ws.LifecycleStatus != plan.WorkspaceStatusReady {
		return result, fmt.Errorf("adopt requires workspace lifecycle_status ready")
	}
	if ws.Branch == "" || ws.HeadSHA == "" {
		return result, fmt.Errorf("adopt requires a recorded branch and HEAD")
	}
	if ws.RebaseIntent != nil {
		return result, fmt.Errorf("adopt refuses an unsettled rebase intent")
	}
	for _, slice := range detail.Slices.Slices {
		if slice.CommitIntent != nil && (slice.Completion == nil || slice.Status != plan.StatusCompleted) {
			return result, fmt.Errorf("adopt refuses unsettled slice-completion intent for %s", slice.ID)
		}
	}
	root := workspace.ResolveRecordedWorktree(detail).Path
	if reason := recordedWorktreeIdentityError(detail, root); reason != "" {
		return result, fmt.Errorf("adopt: %s", reason)
	}
	if err := inspectLinkedWorktreeIdentity(ctx, detail, root, deps.CommandRunner); err != nil {
		return result, err
	}
	active, err := gitops.ActiveOperation(root)
	if err != nil {
		return result, err
	}
	if active != "" {
		return result, fmt.Errorf("adopt refuses active Git operation %q", active)
	}
	git := gitops.NewClient(root, deps.CommandRunner)
	status, err := git.StatusPorcelain(ctx)
	if err != nil {
		return result, err
	}
	facts := interruptedSliceFacts(InterruptedSliceInput{PorcelainStatus: status})
	if facts.AmbiguousStatus || facts.Conflicted || facts.Dirty {
		return result, fmt.Errorf("adopt requires clean and unambiguous git status")
	}
	branch, err := git.CurrentBranch(ctx)
	if err != nil {
		return result, err
	}
	if branch != ws.Branch {
		return result, fmt.Errorf("adopt requires recorded branch %q; live branch is %q", ws.Branch, branch)
	}
	head, err := git.RevParse(ctx, "HEAD")
	if err != nil {
		return result, err
	}
	result = WorkspaceAdoptResult{Branch: branch, PreviousHead: ws.HeadSHA, Head: head}
	if head == ws.HeadSHA {
		return result, nil
	}
	ancestor, err := git.IsAncestor(ctx, ws.HeadSHA, head)
	if err != nil {
		return result, err
	}
	if !ancestor {
		return result, fmt.Errorf("recorded HEAD has commits the live HEAD does not contain; adopt will not orphan recorded slice work")
	}
	if deps.Record == nil {
		return result, fmt.Errorf("adopt requires a workspace boundary recorder")
	}
	if err := deps.Record.AdvanceWorkspaceHead(branch, ws.HeadSHA, head); err != nil {
		return result, err
	}
	result.Changed = true
	return result, nil
}
