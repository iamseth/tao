package run

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/iamseth/tao/internal/gitops"
	"github.com/iamseth/tao/internal/plan"

	"github.com/iamseth/tao/internal/testenv"
)

func TestInspectRecordedWorkspaceMissingReadyWorktree(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	repoRoot := t.TempDir()
	runRebaseRecoveryGit(t, repoRoot, "init", "-b", "main")
	runRebaseRecoveryGit(t, repoRoot, "commit", "--allow-empty", "-m", "base")
	head := rebaseRecoveryGitOutput(t, repoRoot, "rev-parse", "HEAD")
	root := filepath.Join(t.TempDir(), "isolated")
	runRebaseRecoveryGit(t, repoRoot, "worktree", "add", "-b", "feature/missing", root)
	runRebaseRecoveryGit(t, repoRoot, "worktree", "remove", root)
	for _, tt := range []struct {
		name      string
		cleanup   string
		lifecycle string
		intent    *plan.WorkspaceRebaseIntent
		wantErr   bool
	}{
		{name: "empty cleanup", lifecycle: plan.WorkspaceStatusReady},
		{name: "pending cleanup", lifecycle: plan.WorkspaceStatusReady, cleanup: plan.WorkspaceCleanupStatusPending},
		{name: "held cleanup", lifecycle: plan.WorkspaceStatusReady, cleanup: plan.WorkspaceCleanupStatusHeld},
		{name: "rebase intent", lifecycle: plan.WorkspaceStatusReady, intent: &plan.WorkspaceRebaseIntent{}, wantErr: true},
		{name: "cleaned", lifecycle: plan.WorkspaceStatusCleaned, cleanup: plan.WorkspaceCleanupStatusDone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			detail := &plan.PlanDetail{State: plan.State{
				Repo: plan.Repo{Root: repoRoot},
				Workspace: &plan.Workspace{Strategy: plan.WorkspaceStrategyWorktree, Path: root,
					Branch: "feature/missing", HeadSHA: head, LifecycleStatus: tt.lifecycle,
					CleanupStatus: tt.cleanup, RebaseIntent: tt.intent},
			}}
			execution := runExecution{
				Config:       ExecutionConfig{ResolvedRunOptions: ResolvedRunOptions{ExecutionMode: ExecutionModeIsolated, CommitPolicy: CommitPolicySlice}},
				Dependencies: RunDependencies{CommandRunner: defaultCommandRunner},
			}
			err := inspectRecordedWorkspaceBeforeAutomaticStart(context.Background(), detail, execution)
			if tt.wantErr {
				if err == nil {
					t.Fatal("missing worktree with rebase intent must refuse")
				}
			} else if err != nil {
				t.Fatalf("want missing worktree admitted for preparation, got: %v", err)
			}
		})
	}
}

func TestInspectSelectedTypedPlacement(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	repoRoot := t.TempDir()
	runRebaseRecoveryGit(t, repoRoot, "init", "-b", "main")
	runRebaseRecoveryGit(t, repoRoot, "commit", "--allow-empty", "-m", "base")
	head := rebaseRecoveryGitOutput(t, repoRoot, "rev-parse", "HEAD")
	worktreeRoot := filepath.Join(t.TempDir(), "isolated")
	runRebaseRecoveryGit(t, repoRoot, "worktree", "add", "-b", "feature/plan-a", worktreeRoot)
	for _, mode := range []ExecutionMode{"", ExecutionModeIsolated, ExecutionModeCurrent} {
		t.Run("mode="+mode.String(), func(t *testing.T) {
			root, branch, strategy := worktreeRoot, "feature/plan-a", ExecutionModeIsolated
			if mode == ExecutionModeCurrent {
				root, branch, strategy = repoRoot, "main", ExecutionModeCurrent
			}
			current := "001-a"
			detail := &plan.PlanDetail{
				State:  plan.State{Status: plan.StatusInProgress, Repo: plan.Repo{Root: repoRoot}, Plan: plan.PlanState{ID: "plan-a", CurrentSlice: &current, LastRunCommitPolicy: "slice"}, Workspace: &plan.Workspace{Strategy: strategy.String(), Path: root, Branch: branch, HeadSHA: head, LifecycleStatus: plan.WorkspaceStatusReady}},
				Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: current, Status: plan.StatusInProgress, ExecutionRoot: root, ExecutionStart: &plan.SliceExecutionStart{Branch: branch, Head: head, CommitPolicy: "slice", WorkspaceStrategy: strategy.String()}}}},
			}
			execution := runExecution{Config: ExecutionConfig{ResolvedRunOptions: ResolvedRunOptions{ExecutionMode: mode, CommitPolicy: CommitPolicySlice}}, Dependencies: RunDependencies{CommandRunner: defaultCommandRunner}}
			action, err := (ExecutionBoundaryController{}).InspectSelected(context.Background(), ExecutionBoundaryDurableFacts{Detail: detail}, execution)
			if err != nil {
				t.Fatal(err)
			}
			if action == nil || action.live.WorkspaceStrategy != strategy.String() || action.live.ExecutionRoot != root {
				t.Fatalf("boundary = %#v, want %s at %s", action, strategy, root)
			}
		})
	}
}

func TestInspectSelectedAuthorizesOnlyCleanDescendantBlockedRestart(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	repoRoot := t.TempDir()
	runRebaseRecoveryGit(t, repoRoot, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoRoot, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runRebaseRecoveryGit(t, repoRoot, "add", "base.txt")
	runRebaseRecoveryGit(t, repoRoot, "commit", "-m", "base")
	oldHead := rebaseRecoveryGitOutput(t, repoRoot, "rev-parse", "HEAD")
	worktreeRoot := filepath.Join(t.TempDir(), "worktree")
	runRebaseRecoveryGit(t, repoRoot, "worktree", "add", "-b", "feature/restart", worktreeRoot, oldHead)
	if err := os.WriteFile(filepath.Join(repoRoot, "landed.txt"), []byte("landed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runRebaseRecoveryGit(t, repoRoot, "add", "landed.txt")
	runRebaseRecoveryGit(t, repoRoot, "commit", "-m", "dependency landed")
	newHead := rebaseRecoveryGitOutput(t, repoRoot, "rev-parse", "HEAD")

	current := "001-a"
	detail := &plan.PlanDetail{
		State:  plan.State{Status: plan.StatusBlocked, Repo: plan.Repo{Root: repoRoot, Branch: "release"}, Plan: plan.PlanState{ID: "plan-a", CurrentSlice: &current, PendingSlices: []string{current}, LastRunCommitPolicy: "slice"}, Workspace: &plan.Workspace{Strategy: plan.WorkspaceStrategyWorktree, Path: worktreeRoot, Branch: "feature/restart", BaseBranch: "release", HeadSHA: oldHead, LifecycleStatus: plan.WorkspaceStatusReady}},
		Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: current, Status: plan.StatusBlocked, ExecutionRoot: worktreeRoot, ExecutionStart: &plan.SliceExecutionStart{Branch: "feature/restart", Head: oldHead, CommitPolicy: "slice", WorkspaceStrategy: plan.WorkspaceStrategyWorktree}}}},
	}
	execution := runExecution{Config: ExecutionConfig{ResolvedRunOptions: ResolvedRunOptions{ExecutionMode: ExecutionModeIsolated, CommitPolicy: CommitPolicySlice}}, Dependencies: RunDependencies{CommandRunner: defaultCommandRunner}}
	action, err := (ExecutionBoundaryController{}).InspectSelected(context.Background(), ExecutionBoundaryDurableFacts{Detail: detail, RestartBlocked: true}, execution)
	if err != nil {
		t.Fatal(err)
	}
	if action.Disposition != InterruptedSliceBlockedRestart || action.live.BaselineBranch != "main" || action.live.BaselineHead != newHead || !action.live.BoundaryAncestor {
		t.Fatalf("restart action = %#v, want automatic default-branch baseline main at %s", action, newHead)
	}

	if err := os.WriteFile(filepath.Join(worktreeRoot, "dirty.txt"), []byte("dirty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	action, err = (ExecutionBoundaryController{}).InspectSelected(context.Background(), ExecutionBoundaryDurableFacts{Detail: detail, RestartBlocked: true}, execution)
	if err != nil {
		t.Fatal(err)
	}
	if action.Disposition != InterruptedSliceRefuse || !strings.Contains(action.Diagnostics.Reason, "clean") {
		t.Fatalf("dirty restart action = %#v, want no-side-effect refusal", action)
	}
}

type workspaceBoundaryAdvanceRecord struct {
	PlanMutationRecord
	detail        *plan.PlanDetail
	currentBranch string
	currentHead   string
	advanceErr    error
	calls         [][3]string
}

func (r *workspaceBoundaryAdvanceRecord) AdvanceWorkspaceHead(expectedBranch, expectedHead, newHead string) error {
	r.calls = append(r.calls, [3]string{expectedBranch, expectedHead, newHead})
	if r.advanceErr != nil {
		return r.advanceErr
	}
	if r.currentBranch != expectedBranch {
		return errors.New("workspace branch changed")
	}
	if r.currentHead != newHead {
		if r.currentHead != expectedHead {
			return errors.New("workspace head changed")
		}
		r.currentHead = newHead
	}
	r.detail.State.Workspace.HeadSHA = r.currentHead
	return nil
}

func TestInspectRecordedWorkspaceAdvancesProvenStaleHeadWithCompareAndSet(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		currentBranch string
		currentHead   string
		advanceErr    error
		wantErr       string
		wantHead      string
	}{
		{name: "success", currentBranch: "tao/plan-a", currentHead: "base", wantHead: "after-001-a"},
		{name: "exact new head retry", currentBranch: "tao/plan-a", currentHead: "after-001-a", wantHead: "after-001-a"},
		{name: "branch conflict", currentBranch: "tao/other", currentHead: "base", wantErr: "workspace branch changed", wantHead: "base"},
		{name: "head conflict", currentBranch: "tao/plan-a", currentHead: "other", wantErr: "workspace head changed", wantHead: "base"},
		{name: "persistence failure", currentBranch: "tao/plan-a", currentHead: "base", advanceErr: errors.New("write state: disk full"), wantErr: "disk full", wantHead: "base"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detail, workspaceRoot := staleWorkspaceBoundaryDetail(t)
			var calls []string
			runner := interruptedServiceGitRunner(t, workspaceRoot, &calls, func() string { return "" }, "tao/plan-a", "after-001-a")
			baseRecord, err := memoryPlanRecordFactory(detail)
			if err != nil {
				t.Fatal(err)
			}
			record := &workspaceBoundaryAdvanceRecord{
				PlanMutationRecord: baseRecord, detail: detail,
				currentBranch: tt.currentBranch, currentHead: tt.currentHead, advanceErr: tt.advanceErr,
			}
			execution := runExecution{
				Config:       ExecutionConfig{ResolvedRunOptions: ResolvedRunOptions{ExecutionMode: ExecutionModeIsolated, CommitPolicy: CommitPolicySlice}},
				Dependencies: RunDependencies{CommandRunner: runner, PlanRecordFactory: func(*plan.PlanDetail) (PlanMutationRecord, error) { return record, nil }},
			}

			err = inspectRecordedWorkspaceBeforeAutomaticStart(context.Background(), detail, execution)
			if tt.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if len(record.calls) != 1 || record.calls[0] != [3]string{"tao/plan-a", "base", "after-001-a"} {
				t.Fatalf("head advance calls = %#v", record.calls)
			}
			if got := detail.State.Workspace.HeadSHA; got != tt.wantHead {
				t.Fatalf("published workspace head = %q, want %q", got, tt.wantHead)
			}
		})
	}
}

func TestInspectRecordedWorkspaceDoesNotAdvanceUnsafeOrUnprovenBoundary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		branch  string
		status  string
		unprove bool
		wantErr string
	}{
		{name: "unsafe branch", branch: "master", wantErr: "unsafe ready workspace branch"},
		{name: "dirty workspace", branch: "tao/plan-a", status: testenv.StatusFixture(" M unproven.go"), wantErr: "contains unattributed changes"},
		{name: "unproven clean head", branch: "tao/plan-a", unprove: true, wantErr: "differs from durable workspace metadata"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detail, workspaceRoot := staleWorkspaceBoundaryDetail(t)
			if tt.unprove {
				detail.Slices.Slices[0].Completion = nil
			}
			var calls []string
			runner := interruptedServiceGitRunner(t, workspaceRoot, &calls, func() string { return tt.status }, tt.branch, "after-001-a")
			factoryCalls := 0
			execution := runExecution{
				Config: ExecutionConfig{ResolvedRunOptions: ResolvedRunOptions{ExecutionMode: ExecutionModeIsolated, CommitPolicy: CommitPolicySlice}},
				Dependencies: RunDependencies{CommandRunner: runner, PlanRecordFactory: func(*plan.PlanDetail) (PlanMutationRecord, error) {
					factoryCalls++
					return memoryPlanRecordFactory(detail)
				}},
			}

			err := inspectRecordedWorkspaceBeforeAutomaticStart(context.Background(), detail, execution)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want %q", err, tt.wantErr)
			}
			if tt.unprove && !strings.Contains(err.Error(), "tao workspace adopt plan-a") {
				t.Fatal(err)
			}
			if factoryCalls != 0 || detail.State.Workspace.HeadSHA != "base" {
				t.Fatalf("factory calls = %d, workspace = %#v; want no mutation", factoryCalls, detail.State.Workspace)
			}
		})
	}
}

func TestInspectRecordedWorkspaceAdvancesManualCompletionOnlyForCleanDescendant(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, branch, status, wantErr string
		ancestorErr                   error
		wantAncestry                  int
	}{
		{name: "descendant", branch: "tao/plan-a", wantAncestry: 1},
		{name: "non descendant", branch: "tao/plan-a", ancestorErr: &exec.ExitError{}, wantAncestry: 1, wantErr: "differs from durable workspace metadata"},
		{name: "ancestry error", branch: "tao/plan-a", ancestorErr: errors.New("git unavailable"), wantAncestry: 1, wantErr: "differs from durable workspace metadata"},
		{name: "dirty", branch: "tao/plan-a", status: testenv.StatusFixture(" M file.go"), wantErr: "contains unattributed changes"},
		{name: "protected", branch: "main", wantErr: "unsafe ready workspace branch"},
		{name: "changed branch", branch: "tao/other", wantErr: "differs from durable workspace metadata"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			detail, root := staleWorkspaceBoundaryDetail(t)
			detail.Slices.Slices[0].CommitIntent.Policy = CommitPolicyNone.String()
			detail.Slices.Slices[0].Completion = &plan.SliceCompletionOutcome{Outcome: plan.SliceCompletionManualUncommitted}
			var calls []string
			delegate := interruptedServiceGitRunner(t, root, &calls, func() string { return tt.status }, tt.branch, "after-manual")
			ancestryCalls, factoryCalls := 0, 0
			runner := func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
				if name == "git" && runGitKey(args) == "merge-base --is-ancestor base after-manual" {
					ancestryCalls++
					return tt.ancestorErr
				}
				return delegate(ctx, cwd, name, args, stdout, stderr)
			}
			record := &workspaceBoundaryAdvanceRecord{detail: detail, currentBranch: "tao/plan-a", currentHead: "base"}
			execution := runExecution{
				Config: ExecutionConfig{ResolvedRunOptions: ResolvedRunOptions{ExecutionMode: ExecutionModeIsolated, CommitPolicy: CommitPolicySlice}},
				Dependencies: RunDependencies{CommandRunner: runner, PlanRecordFactory: func(*plan.PlanDetail) (PlanMutationRecord, error) {
					factoryCalls++
					return record, nil
				}},
			}
			err := inspectRecordedWorkspaceBeforeAutomaticStart(context.Background(), detail, execution)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				if tt.wantErr == "differs from durable workspace metadata" && !strings.Contains(err.Error(), "tao workspace status plan-a") {
					t.Fatalf("missing recovery guidance: %v", err)
				}
				if factoryCalls != 0 || len(record.calls) != 0 || detail.State.Workspace.HeadSHA != "base" {
					t.Fatal("refusal mutated boundary")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if err := inspectRecordedWorkspaceBeforeAutomaticStart(context.Background(), detail, execution); err != nil {
					t.Fatal(err)
				}
				if factoryCalls != 1 || len(record.calls) != 1 || record.calls[0] != [3]string{"tao/plan-a", "base", "after-manual"} || detail.State.Workspace.HeadSHA != "after-manual" {
					t.Fatalf("unexpected advancement: %#v, factory calls %d", record, factoryCalls)
				}
			}
			if ancestryCalls != tt.wantAncestry {
				t.Fatalf("ancestry calls = %d, want %d", ancestryCalls, tt.wantAncestry)
			}
		})
	}
}

func staleWorkspaceBoundaryDetail(t *testing.T) (*plan.PlanDetail, string) {
	t.Helper()
	workspaceRoot := t.TempDir()
	detail := runPlanDetail(plan.StatusInProgress, []string{"002-b"}, []string{"001-a"}, "001-a", plan.StatusCompleted, nil, nil)
	detail.State.Repo.Root = t.TempDir()
	detail.State.Repo.Branch = "master"
	detail.State.Workspace = &plan.Workspace{
		Strategy: plan.WorkspaceStrategyWorktree, Root: filepath.Dir(workspaceRoot), Path: workspaceRoot,
		Branch: "tao/plan-a", HeadSHA: "base", LifecycleStatus: plan.WorkspaceStatusReady,
	}
	slice := &detail.Slices.Slices[0]
	slice.ExecutionStart = &plan.SliceExecutionStart{Branch: "tao/plan-a", Head: "base"}
	slice.CommitIntent = &plan.SliceCommitIntent{Policy: CommitPolicySlice.String(), StartingBranch: "tao/plan-a", StartingHead: "base"}
	slice.Completion = &plan.SliceCompletionOutcome{Outcome: plan.SliceCompletionCommitted, CommitSHA: "after-001-a"}
	return detail, workspaceRoot
}

type rebaseRecoveryRecord struct {
	PlanMutationRecord
	detail  *plan.PlanDetail
	cleared bool
}

func (r *rebaseRecoveryRecord) ClearWorkspaceRebaseIntent(expected plan.WorkspaceRebaseIntent) error {
	if r.detail.State.Workspace.RebaseIntent == nil || *r.detail.State.Workspace.RebaseIntent != expected {
		return os.ErrInvalid
	}
	r.detail.State.Workspace.RebaseIntent = nil
	r.cleared = true
	return nil
}

func (r *rebaseRecoveryRecord) SettleWorkspaceRebase(expected plan.WorkspaceRebaseIntent, settlement plan.WorkspaceRebaseSettlement) error {
	if r.detail.State.Workspace.RebaseIntent == nil || *r.detail.State.Workspace.RebaseIntent != expected {
		return os.ErrInvalid
	}
	workspace := r.detail.State.Workspace
	workspace.Branch = settlement.Branch
	workspace.BaseSHA = settlement.BaseSHA
	workspace.BaseCurrentSHA = settlement.BaseCurrentSHA
	workspace.HeadSHA = settlement.HeadSHA
	workspace.BaseStatus = settlement.BaseStatus
	workspace.RefreshStatus = settlement.RefreshStatus
	workspace.RebaseStatus = settlement.RebaseStatus
	workspace.LifecycleStatus = settlement.LifecycleStatus
	workspace.RebaseIntent = nil
	r.cleared = true
	return nil
}

func TestInspectRecordedWorkspaceRecoversIntentPersistedBeforeGitMutation(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	repo, oldBase, oldHead, newBase := newRebaseRecoveryRepo(t, false)
	intent := rebaseRecoveryIntent(t, repo, oldBase, oldHead, newBase)
	detail, record := rebaseRecoveryDetail(t, intent)

	err := recoverWorkspaceRebaseIntent(context.Background(), detail, runExecution{Dependencies: RunDependencies{
		PlanRecordFactory: func(*plan.PlanDetail) (PlanMutationRecord, error) { return record, nil },
	}}, gitops.NewClient(repo, nil), "ready workspace", intent.Branch, oldHead, InterruptedSliceFacts{})
	if err != nil {
		t.Fatal(err)
	}
	if !record.cleared || detail.State.Workspace.RebaseIntent != nil {
		t.Fatal("expected exact untouched rebase intent to be cleared")
	}
	if detail.State.Workspace.HeadSHA != oldHead || detail.State.Workspace.BaseSHA != oldBase {
		t.Fatalf("untouched recovery changed workspace boundary: %#v", detail.State.Workspace)
	}
}

func TestInspectRecordedWorkspaceRecoversIntentAfterConflictAbort(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	repo, oldBase, oldHead, newBase := newRebaseRecoveryRepo(t, true)
	intent := rebaseRecoveryIntent(t, repo, oldBase, oldHead, newBase)
	if err := runRebaseRecoveryGitError(repo, "rebase", "master"); err == nil {
		t.Fatal("expected conflicting rebase to fail")
	}
	runRebaseRecoveryGit(t, repo, "rebase", "--abort")
	if got := rebaseRecoveryGitOutput(t, repo, "rev-parse", "HEAD"); got != oldHead {
		t.Fatalf("rebase abort restored HEAD %s, want %s", got, oldHead)
	}
	detail, record := rebaseRecoveryDetail(t, intent)

	err := recoverWorkspaceRebaseIntent(context.Background(), detail, runExecution{Dependencies: RunDependencies{
		PlanRecordFactory: func(*plan.PlanDetail) (PlanMutationRecord, error) { return record, nil },
	}}, gitops.NewClient(repo, nil), "ready workspace", intent.Branch, oldHead, InterruptedSliceFacts{})
	if err != nil {
		t.Fatal(err)
	}
	if !record.cleared || detail.State.Workspace.RebaseIntent != nil {
		t.Fatal("expected successfully aborted rebase intent to be cleared")
	}
}

func TestInspectRecordedWorkspaceRecoversRebaseIntentForNonePolicy(t *testing.T) {
	tests := []struct {
		name          string
		rebaseBefore  bool
		wantBaseAtEnd bool
	}{
		{name: "before git mutation"},
		{name: "after git mutation before settlement", rebaseBefore: true, wantBaseAtEnd: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoRoot, workspaceRoot, oldBase, oldHead, newBase := newLinkedRebaseRecoveryRepo(t)
			intent := rebaseRecoveryIntent(t, workspaceRoot, oldBase, oldHead, newBase)
			detail, record := rebaseRecoveryDetail(t, intent)
			detail.State.Repo.Root = repoRoot
			detail.State.Workspace.Root = filepath.Dir(workspaceRoot)
			detail.State.Workspace.Path = workspaceRoot
			if tt.rebaseBefore {
				runRebaseRecoveryGit(t, workspaceRoot, "-c", "commit.gpgSign=false", "rebase", "--onto", newBase, oldBase)
			}
			execution := runExecution{
				Config:       ExecutionConfig{ResolvedRunOptions: ResolvedRunOptions{CommitPolicy: CommitPolicyNone, ExecutionMode: ExecutionModeIsolated}},
				Dependencies: RunDependencies{PlanRecordFactory: func(*plan.PlanDetail) (PlanMutationRecord, error) { return record, nil }},
			}

			if err := inspectRecordedWorkspaceBeforeAutomaticStart(context.Background(), detail, execution); err != nil {
				t.Fatal(err)
			}
			if !record.cleared || detail.State.Workspace.RebaseIntent != nil {
				t.Fatal("expected none-policy run to settle the durable rebase intent")
			}
			wantHead, wantBase := oldHead, oldBase
			if tt.wantBaseAtEnd {
				wantHead = rebaseRecoveryGitOutput(t, workspaceRoot, "rev-parse", "HEAD")
				wantBase = newBase
			}
			if detail.State.Workspace.HeadSHA != wantHead || detail.State.Workspace.BaseSHA != wantBase {
				t.Fatalf("recovered boundary = head %s base %s, want head %s base %s", detail.State.Workspace.HeadSHA, detail.State.Workspace.BaseSHA, wantHead, wantBase)
			}
		})
	}
}

func newRebaseRecoveryRepo(t *testing.T, conflict bool) (repo, oldBase, oldHead, newBase string) {
	t.Helper()
	repo = t.TempDir()
	runRebaseRecoveryGit(t, repo, "init", "-b", "master")
	writeRebaseRecoveryFile(t, repo, "shared.txt", "base\n")
	runRebaseRecoveryGit(t, repo, "add", "shared.txt")
	runRebaseRecoveryGit(t, repo, "commit", "-m", "base")
	oldBase = rebaseRecoveryGitOutput(t, repo, "rev-parse", "HEAD")
	runRebaseRecoveryGit(t, repo, "switch", "-c", "tao/plan-a")
	featurePath := "feature.txt"
	if conflict {
		featurePath = "shared.txt"
	}
	writeRebaseRecoveryFile(t, repo, featurePath, "feature\n")
	runRebaseRecoveryGit(t, repo, "add", featurePath)
	runRebaseRecoveryGit(t, repo, "commit", "-m", "feature work")
	oldHead = rebaseRecoveryGitOutput(t, repo, "rev-parse", "HEAD")
	runRebaseRecoveryGit(t, repo, "switch", "master")
	basePath := "base.txt"
	if conflict {
		basePath = "shared.txt"
	}
	writeRebaseRecoveryFile(t, repo, basePath, "default\n")
	runRebaseRecoveryGit(t, repo, "add", basePath)
	runRebaseRecoveryGit(t, repo, "commit", "-m", "advance default")
	newBase = rebaseRecoveryGitOutput(t, repo, "rev-parse", "HEAD")
	runRebaseRecoveryGit(t, repo, "switch", "tao/plan-a")
	return repo, oldBase, oldHead, newBase
}

func newLinkedRebaseRecoveryRepo(t *testing.T) (repoRoot, workspaceRoot, oldBase, oldHead, newBase string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	repoRoot = t.TempDir()
	workspaceRoot = filepath.Join(t.TempDir(), "plan-a")
	runRebaseRecoveryGit(t, repoRoot, "init", "-b", "master")
	writeRebaseRecoveryFile(t, repoRoot, "shared.txt", "base\n")
	runRebaseRecoveryGit(t, repoRoot, "add", "shared.txt")
	runRebaseRecoveryGit(t, repoRoot, "commit", "-m", "base")
	oldBase = rebaseRecoveryGitOutput(t, repoRoot, "rev-parse", "HEAD")
	runRebaseRecoveryGit(t, repoRoot, "worktree", "add", "-b", "tao/plan-a", workspaceRoot, oldBase)
	writeRebaseRecoveryFile(t, workspaceRoot, "feature.txt", "feature\n")
	runRebaseRecoveryGit(t, workspaceRoot, "add", "feature.txt")
	runRebaseRecoveryGit(t, workspaceRoot, "commit", "-m", "feature work")
	oldHead = rebaseRecoveryGitOutput(t, workspaceRoot, "rev-parse", "HEAD")
	writeRebaseRecoveryFile(t, repoRoot, "base.txt", "default\n")
	runRebaseRecoveryGit(t, repoRoot, "add", "base.txt")
	runRebaseRecoveryGit(t, repoRoot, "commit", "-m", "advance default")
	newBase = rebaseRecoveryGitOutput(t, repoRoot, "rev-parse", "HEAD")
	return repoRoot, workspaceRoot, oldBase, oldHead, newBase
}

func rebaseRecoveryIntent(t *testing.T, repo, oldBase, oldHead, newBase string) plan.WorkspaceRebaseIntent {
	t.Helper()
	proof, err := gitops.NewClient(repo, nil).CommitSeriesRebaseProof(context.Background(), oldBase, newBase, oldBase, oldHead)
	if err != nil {
		t.Fatal(err)
	}
	return plan.WorkspaceRebaseIntent{
		Branch: "tao/plan-a", BaseBranch: "master", OldHeadSHA: oldHead, OldBaseSHA: oldBase,
		NewBaseSHA: newBase, CommitCount: proof.Count, CommitSeriesFingerprint: proof.Fingerprint,
		CreatedAt: time.Date(2026, 8, 5, 1, 2, 3, 0, time.UTC),
	}
}

func rebaseRecoveryDetail(t *testing.T, intent plan.WorkspaceRebaseIntent) (*plan.PlanDetail, *rebaseRecoveryRecord) {
	t.Helper()
	detail := &plan.PlanDetail{State: plan.State{Plan: plan.PlanState{ID: "plan-a"}, Workspace: &plan.Workspace{
		Strategy: plan.WorkspaceStrategyWorktree, LifecycleStatus: plan.WorkspaceStatusReady,
		Branch: intent.Branch, HeadSHA: intent.OldHeadSHA, BaseSHA: intent.OldBaseSHA, RebaseIntent: &intent,
	}}}
	baseRecord, err := memoryPlanRecordFactory(detail)
	if err != nil {
		t.Fatal(err)
	}
	record := &rebaseRecoveryRecord{PlanMutationRecord: baseRecord, detail: detail}
	return detail, record
}

func writeRebaseRecoveryFile(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runRebaseRecoveryGit(t *testing.T, cwd string, args ...string) {
	t.Helper()
	if err := runRebaseRecoveryGitError(cwd, args...); err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
}

func runRebaseRecoveryGitError(cwd string, args ...string) error {
	cmd := exec.Command("git", args...) // #nosec G204 -- fixed test Git command with test-controlled arguments.
	cmd.Dir = cwd
	return cmd.Run()
}

func rebaseRecoveryGitOutput(t *testing.T, cwd string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) // #nosec G204 -- fixed test Git command with test-controlled arguments.
	cmd.Dir = cwd
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
	return string(bytes.TrimSpace(stdout.Bytes()))
}
