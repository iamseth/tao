package run

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/testenv"
)

type adoptRecorder struct {
	calls   [][3]string
	persist WorkspaceBoundaryRecorder
}

func (r *adoptRecorder) AdvanceWorkspaceHead(branch, previous, head string) error {
	r.calls = append(r.calls, [3]string{branch, previous, head})
	if r.persist != nil {
		return r.persist.AdvanceWorkspaceHead(branch, previous, head)
	}
	return nil
}

func TestInspectRunnableWorkspace(t *testing.T) {
	testenv.SkipIfShort(t)
	repo := t.TempDir()
	runRebaseRecoveryGit(t, repo, "init", "-b", "main")
	runRebaseRecoveryGit(t, repo, "commit", "--allow-empty", "-m", "base")
	base := rebaseRecoveryGitOutput(t, repo, "rev-parse", "HEAD")
	root := filepath.Join(t.TempDir(), "worktree")
	runRebaseRecoveryGit(t, repo, "worktree", "add", "-b", "feature/inspect", root)
	detail := &plan.PlanDetail{Dir: t.TempDir(), State: plan.State{Repo: plan.Repo{Root: repo}, Plan: plan.PlanState{ID: "inspect"}, Workspace: &plan.Workspace{Strategy: plan.WorkspaceStrategyWorktree, Path: root, Branch: "feature/inspect", HeadSHA: base, LifecycleStatus: plan.WorkspaceStatusReady}}}
	before, err := json.Marshal(detail.State)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(detail.Dir, "state.json")
	if err := os.WriteFile(statePath, before, 0600); err != nil {
		t.Fatal(err)
	}
	for _, drift := range []bool{false, true} {
		if drift {
			runRebaseRecoveryGit(t, root, "commit", "--allow-empty", "-m", "drift")
		}
		result, err := InspectRunnableWorkspace(context.Background(), detail, nil)
		if err != nil {
			t.Fatal(err)
		}
		if result.Runnable == drift {
			t.Fatalf("drift=%t result=%+v", drift, result)
		}
		if drift && result.SuggestedCommand != "tao workspace adopt inspect" {
			t.Fatalf("result=%+v", result)
		}
		// #nosec G304 -- test-owned temporary state file.
		after, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before) || detail.State.Workspace.HeadSHA != base {
			t.Fatal("inspection mutated state")
		}
	}
}

func TestAdoptWorkspaceHead(t *testing.T) {
	testenv.SkipIfShort(t)
	for _, scenario := range []string{"descendant", "equal", "dirty", "wrong branch", "non-descendant", "missing", "not ready", "rebase intent", "slice intent"} {
		t.Run(scenario, func(t *testing.T) {
			repo := t.TempDir()
			runRebaseRecoveryGit(t, repo, "init", "-b", "main")
			runRebaseRecoveryGit(t, repo, "commit", "--allow-empty", "-m", "base")
			base := rebaseRecoveryGitOutput(t, repo, "rev-parse", "HEAD")
			root := filepath.Join(t.TempDir(), "worktree")
			runRebaseRecoveryGit(t, repo, "worktree", "add", "-b", "feature/adopt", root)
			detail := &plan.PlanDetail{State: plan.State{Repo: plan.Repo{Root: repo}, Workspace: &plan.Workspace{Strategy: plan.WorkspaceStrategyWorktree, Path: root, Branch: "feature/adopt", HeadSHA: base, LifecycleStatus: plan.WorkspaceStatusReady}}}
			if scenario != "equal" {
				runRebaseRecoveryGit(t, root, "commit", "--allow-empty", "-m", "next")
			}
			head := rebaseRecoveryGitOutput(t, root, "rev-parse", "HEAD")
			switch scenario {
			case "dirty":
				if err := os.WriteFile(filepath.Join(root, "dirty"), []byte("dirty"), 0600); err != nil {
					t.Fatal(err)
				}
			case "wrong branch":
				detail.State.Workspace.Branch = "feature/other"
			case "non-descendant":
				detail.State.Workspace.HeadSHA = head
				runRebaseRecoveryGit(t, root, "reset", "--hard", base)
			case "missing":
				runRebaseRecoveryGit(t, repo, "worktree", "remove", root)
			case "not ready":
				detail.State.Workspace.LifecycleStatus = plan.WorkspaceStatusCleaned
			case "rebase intent":
				detail.State.Workspace.RebaseIntent = &plan.WorkspaceRebaseIntent{}
			case "slice intent":
				detail.Slices.Slices = []plan.Slice{{CommitIntent: &plan.SliceCommitIntent{}}}
			}
			record := &adoptRecorder{}
			if scenario == "descendant" {
				detail.Dir = t.TempDir()
				detail.State.Plan.ID = "plan-adopt"
				for name, value := range map[string]any{"state.json": detail.State, "slices.json": detail.Slices} {
					data, err := json.Marshal(value)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(detail.Dir, name), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				var err error
				record.persist, err = plan.NewPlanRecord(detail.Dir, detail)
				if err != nil {
					t.Fatal(err)
				}
			}
			result, err := AdoptWorkspaceHead(context.Background(), detail, WorkspaceAdoptDependencies{Record: record})
			if scenario != "descendant" && scenario != "equal" {
				if err == nil || len(record.calls) != 0 {
					t.Fatalf("result=%+v error=%v calls=%v", result, err, record.calls)
				}
				if scenario == "non-descendant" && !strings.Contains(err.Error(), "will not orphan recorded slice work") {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if result.Head != head || result.PreviousHead != base || result.Branch != "feature/adopt" || result.Changed != (scenario == "descendant") {
				t.Fatalf("result=%+v", result)
			}
			if scenario == "descendant" {
				data, err := os.ReadFile(filepath.Join(detail.Dir, "state.json"))
				if err != nil {
					t.Fatal(err)
				}
				var state plan.State
				if err := json.Unmarshal(data, &state); err != nil {
					t.Fatal(err)
				}
				if state.Workspace.HeadSHA != head {
					t.Fatalf("persisted head=%s want %s", state.Workspace.HeadSHA, head)
				}
			}
			if scenario == "equal" {
				if len(record.calls) != 0 {
					t.Fatal(record.calls)
				}
			} else if len(record.calls) != 1 || record.calls[0] != [3]string{"feature/adopt", base, head} {
				t.Fatal(record.calls)
			}
		})
	}
}
