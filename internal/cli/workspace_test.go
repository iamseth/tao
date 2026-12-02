package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iamseth/tao/internal/gitops"
	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/taodata"
	"github.com/iamseth/tao/internal/testenv"
	"github.com/iamseth/tao/internal/workspace"
)

// linkedLaunchFixture keeps registered identity distinct from the checkout used
// for execution. All Git operations stay in disposable local repositories.
func linkedLaunchFixture(t *testing.T) (string, string) {
	t.Helper()
	mainRoot := newCLICommitRepo(t)
	mainRoot, err := filepath.EvalSymlinks(mainRoot)
	if err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	runCLICommitGit(t, mainRoot, "worktree", "add", "-b", "launch", linked)
	linked, err = filepath.EvalSymlinks(linked)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAO_DATA_HOME", t.TempDir())
	t.Chdir(linked)
	registered, err := taodata.NewRegistry(os.Getenv("TAO_DATA_HOME")).RegisterCurrent(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if registered.Root != mainRoot {
		t.Fatalf("registered root = %q, want main checkout %q", registered.Root, mainRoot)
	}
	return mainRoot, linked
}

func TestWorkspaceManagerFromCWDKeepsLinkedLaunchPath(t *testing.T) {
	_, linked := linkedLaunchFixture(t)
	sub := filepath.Join(linked, "nested")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(sub, alias); err != nil {
		t.Fatal(err)
	}
	for _, launch := range []string{linked, sub, alias} {
		t.Run(filepath.Base(launch), func(t *testing.T) {
			t.Chdir(launch)
			want, err := filepath.EvalSymlinks(launch)
			if err != nil {
				t.Fatal(err)
			}
			var got string
			app := newTestApp(App{WorkspaceManager: func(root string) (WorkspaceManager, error) {
				got = root
				return &fakeWorkspaceManager{}, nil
			}})
			if _, err := app.workspaceManagerFromCWD(); err != nil {
				t.Fatal(err)
			}
			physical, err := filepath.EvalSymlinks(got)
			if err != nil {
				t.Fatal(err)
			}
			if physical != want {
				t.Fatalf("manager root = %q, want caller path %q", got, want)
			}
		})
	}
}

type fakeWorkspaceManager struct {
	prepareOptions       workspace.PrepareOptions
	prepareCalled        bool
	prepareHook          func(context.Context) error
	prepared             workspace.Metadata
	status               workspace.Metadata
	statusExpectedBranch string
	list                 []workspace.Metadata
	cleanPlan            workspace.CleanPlan
	cleanOptions         workspace.CleanOptions
	cleanCalled          bool
	cleanDetail          *plan.PlanDetail
	managedPlans         []workspace.ManagedCleanup
	managedOwnedBranches []string
	managedErr           error
	integrationPlans     []workspace.ManagedCleanup
	integrationErr       error
	integrationCalled    bool
	activeBatchID        string
	cleanedManaged       []workspace.ManagedCleanup
	cleanManagedOptions  []workspace.CleanOptions
	cleanManagedErr      map[string]error
}

func (f *fakeWorkspaceManager) Prepare(ctx context.Context, options workspace.PrepareOptions) (workspace.Metadata, error) {
	f.prepareCalled = true
	f.prepareOptions = options
	if f.prepareHook != nil {
		return f.prepared, f.prepareHook(ctx)
	}
	return f.prepared, ctx.Err()
}

func (f *fakeWorkspaceManager) Status(ctx context.Context, planID string, expectedBranch ...string) (workspace.Metadata, error) {
	if len(expectedBranch) > 0 {
		f.statusExpectedBranch = expectedBranch[0]
	}
	metadata := f.status
	metadata.PlanID = planID
	return metadata, ctx.Err()
}

func (f *fakeWorkspaceManager) List(ctx context.Context) ([]workspace.Metadata, error) {
	return f.list, ctx.Err()
}

func (f *fakeWorkspaceManager) PlanClean(ctx context.Context, planID string) (workspace.CleanPlan, error) {
	plan := f.cleanPlan
	plan.PlanID = planID
	return plan, ctx.Err()
}

func (f *fakeWorkspaceManager) Clean(ctx context.Context, detail *plan.PlanDetail, options workspace.CleanOptions) (workspace.CleanPlan, error) {
	f.cleanCalled = true
	f.cleanOptions = options
	f.cleanDetail = detail
	plan := f.cleanPlan
	plan.PlanID = detail.State.Plan.ID
	return plan, ctx.Err()
}

func (f *fakeWorkspaceManager) PlanManagedCleanup(ctx context.Context, ownedBranches ...string) ([]workspace.ManagedCleanup, error) {
	f.managedOwnedBranches = append([]string(nil), ownedBranches...)
	if f.managedErr != nil {
		return nil, f.managedErr
	}
	return f.managedPlans, ctx.Err()
}

func (f *fakeWorkspaceManager) PlanIntegrationCleanup(ctx context.Context, activeBatchID string) ([]workspace.ManagedCleanup, error) {
	f.integrationCalled = true
	f.activeBatchID = activeBatchID
	if f.integrationErr != nil {
		return nil, f.integrationErr
	}
	return f.integrationPlans, ctx.Err()
}

func (f *fakeWorkspaceManager) CleanManaged(ctx context.Context, item workspace.ManagedCleanup, options workspace.CleanOptions) error {
	if err := f.cleanManagedErr[item.Branch]; err != nil {
		return err
	}
	f.cleanedManaged = append(f.cleanedManaged, item)
	f.cleanManagedOptions = append(f.cleanManagedOptions, options)
	return ctx.Err()
}

func TestWorkspaceListRendersManagerWorkspaces(t *testing.T) {
	var out bytes.Buffer
	manager := &fakeWorkspaceManager{list: []workspace.Metadata{
		{PlanID: "plan-a", Branch: "tao/plan-a", Path: "/repo/.tao/workspaces/plan-a", Dirty: true},
		{PlanID: "plan-b", Branch: "tao/plan-b", Path: "/repo/.tao/workspaces/plan-b", Missing: true},
	}}
	app := workspaceTestApp(&out, manager)
	if err := app.workspace(context.Background(), fakeRepository{}, []string{"list"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PLAN ID  BRANCH  STATE  PATH", "plan-a  tao/plan-a  dirty", "plan-b  tao/plan-b  missing"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q in workspace list output %q", want, out.String())
		}
	}
}

func TestWorkspaceStatusRendersOptionalMetadata(t *testing.T) {
	var out bytes.Buffer
	manager := &fakeWorkspaceManager{status: workspace.Metadata{Path: "/repo/.tao/workspaces/plan-a", Branch: "tao/plan-a", BaseBranch: "main", BaseSHA: "abc123", DependencyStatus: "ready", DependencyCommand: "npm ci", Reused: true}}
	app := workspaceTestApp(&out, manager)
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": workspacePlanDetail("plan-a", plan.StatusPlanned)}}
	if err := app.workspace(context.Background(), repo, []string{"status", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Plan ID: plan-a", "State: reused", "Base Branch: main", "Base SHA: abc123", "Dependency Preparation: ready", "Dependency Command: npm ci"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q in workspace status output %q", want, out.String())
		}
	}
}

func TestWorkspaceStatusLabelsDurableAndLiveBoundaryDrift(t *testing.T) {
	var out bytes.Buffer
	manager := &fakeWorkspaceManager{status: workspace.Metadata{Path: "/repo/.tao/workspaces/plan-a", Branch: "tao/live", HeadSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}
	detail := workspacePlanDetail("plan-a", plan.StatusPlanned)
	detail.State.Workspace = &plan.Workspace{Branch: "tao/recorded", HeadSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	app := workspaceTestApp(&out, manager)
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
	if err := app.workspace(context.Background(), repo, []string{"status", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Durable Recorded Branch: tao/recorded", "Durable Recorded HEAD: aaaaa", "Live Actual Branch: tao/live", "Live Actual HEAD: bbbbb"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q in workspace status output %q", want, out.String())
		}
	}
}

func TestWorkspaceStatusLabelsMissingDurableHead(t *testing.T) {
	var out bytes.Buffer
	manager := &fakeWorkspaceManager{status: workspace.Metadata{
		Path:    "/repo/.tao/workspaces/plan-a",
		Branch:  "tao/plan-a",
		HeadSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}}
	detail := workspacePlanDetail("plan-a", plan.StatusPlanned)
	detail.State.Workspace = &plan.Workspace{Branch: "tao/plan-a"}
	app := workspaceTestApp(&out, manager)
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
	if err := app.workspace(context.Background(), repo, []string{"status", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Durable Recorded Branch: tao/plan-a",
		"Durable Recorded HEAD: (missing)",
		"Live Actual Branch: tao/plan-a",
		"Live Actual HEAD: bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q in workspace status output %q", want, out.String())
		}
	}
}

func TestWorkspaceRejectsUsageErrors(t *testing.T) {
	app := workspaceTestApp(&bytes.Buffer{}, &fakeWorkspaceManager{})
	for _, args := range [][]string{nil, {"wat"}, {"list", "extra"}, {"status"}, {"adopt"}, {"prepare"}, {"clean", "--bad", "plan-a"}, {"clean", "a", "b"}} {
		if err := app.workspace(context.Background(), fakeRepository{}, args); err == nil {
			t.Fatalf("expected usage error for args %#v", args)
		}
	}
}

func TestWorkspaceAdopt(t *testing.T) {
	testenv.SkipIfShort(t)
	for _, scenario := range []string{"success", "noop", "refusal"} {
		t.Run(scenario, func(t *testing.T) {
			repoRoot := newCLICommitRepo(t)
			root := filepath.Join(t.TempDir(), "linked")
			runCLICommitGit(t, repoRoot, "worktree", "add", "-b", "feature/adopt", root)
			detail := persistedWorkspaceCleanDetail(t, plan.StatusPlanned)
			detail.State.Repo.Root = repoRoot
			// Resolve both boundaries through the same client used by the command.
			git := gitops.NewClient(root, nil)
			base, err := git.RevParse(context.Background(), "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			detail.State.Workspace = &plan.Workspace{Strategy: plan.WorkspaceStrategyWorktree, Path: root, Branch: "feature/adopt", HeadSHA: base, LifecycleStatus: plan.WorkspaceStatusReady}
			if scenario == "success" {
				runCLICommitGit(t, root, "commit", "--allow-empty", "-m", "next")
			}
			if scenario == "refusal" {
				detail.State.Workspace.RebaseIntent = &plan.WorkspaceRebaseIntent{}
			}
			data, err := json.Marshal(detail.State)
			if err != nil {
				t.Fatal(err)
			}
			statePath := filepath.Join(detail.Dir, "state.json")
			if err := os.WriteFile(statePath, data, 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			app := newTestApp(App{Out: &out, Err: &out})
			err = app.workspace(context.Background(), fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}, []string{"adopt", "plan-a"})
			after, readErr := os.ReadFile(statePath) //nolint:gosec // G304: test-owned temporary state path
			if readErr != nil {
				t.Fatal(readErr)
			}
			if scenario == "refusal" {
				if err == nil || !bytes.Equal(data, after) {
					t.Fatalf("error=%v state changed=%v", err, !bytes.Equal(data, after))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := "Unchanged"
			if scenario == "success" {
				want = "Adopted"
			}
			if !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "Previous HEAD: "+base) {
				t.Fatal(out.String())
			}
			var state plan.State
			if err := json.Unmarshal(after, &state); err != nil {
				t.Fatal(err)
			}
			head, err := git.RevParse(context.Background(), "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			if state.Workspace.HeadSHA != head {
				t.Fatalf("persisted head=%s want %s", state.Workspace.HeadSHA, head)
			}
		})
	}
}

func TestWorkspacePrepareUsesPlanRepoRootAndBaseBranch(t *testing.T) {
	var out bytes.Buffer
	manager := &fakeWorkspaceManager{prepared: workspace.Metadata{PlanID: "plan-a", Path: "/repo/.tao/workspaces/plan-a", Branch: "tao/plan-a", BaseBranch: "master", Created: true}}
	var gotRepoRoot string
	app := newTestApp(App{Out: &out, Err: &out, WorkspaceManager: func(repoRoot string) (WorkspaceManager, error) {
		gotRepoRoot = repoRoot
		return manager, nil
	}})
	detail := workspacePlanDetail("plan-a", plan.StatusPlanned)
	detail.Dir = t.TempDir()
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}

	if err := app.workspace(context.Background(), repo, []string{"prepare", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	if gotRepoRoot != "/repo" {
		t.Fatalf("expected manager to use control repo root, got %q", gotRepoRoot)
	}
	if manager.prepareOptions.PlanID != "plan-a" || manager.prepareOptions.BaseBranch != "master" {
		t.Fatalf("unexpected prepare options: %#v", manager.prepareOptions)
	}
	if !strings.Contains(out.String(), "State: created") || !strings.Contains(out.String(), "Plan Dir: "+detail.Dir) {
		t.Fatalf("unexpected prepare output: %q", out.String())
	}
}

func TestWorkspacePrepareRefusesAbandonedPlan(t *testing.T) {
	manager := &fakeWorkspaceManager{}
	app := workspaceTestApp(&bytes.Buffer{}, manager)
	detail := workspacePlanDetail("plan-a", plan.StatusAbandoned)
	detail.Dir = t.TempDir()
	current := "001-work"
	detail.State.Plan.CurrentSlice = &current
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}

	err := app.workspace(context.Background(), repo, []string{"prepare", "plan-a"})
	if err == nil || !strings.Contains(err.Error(), "plan plan-a is abandoned") {
		t.Fatalf("prepare error = %v, want abandonment refusal", err)
	}
	if manager.prepareCalled {
		t.Fatal("abandoned prepare called workspace manager")
	}
}

type workspacePrepareInterleavingRepository struct {
	inner           *plan.FileRepository
	initialResolved chan struct{}
	continuePrepare chan struct{}
	calls           int
}

func (r *workspacePrepareInterleavingRepository) ResolvePlan(ctx context.Context, input string) (*plan.PlanDetail, error) {
	detail, err := r.inner.ResolvePlan(ctx, input)
	if err != nil {
		return nil, err
	}
	r.calls++
	if r.calls == 1 {
		close(r.initialResolved)
		select {
		case <-r.continuePrepare:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return detail, nil
}

func TestWorkspacePrepareReloadsAbandonmentUnderPlanLock(t *testing.T) {
	isolateAbandonBatchData(t)
	fixture := newRunPlanFixture(t, plan.StatusPlanned, []string{"001-a"}, nil, "001-a", plan.StatusPending)
	inner := plan.NewFileRepository(fixture.root)
	repo := &workspacePrepareInterleavingRepository{
		inner:           inner,
		initialResolved: make(chan struct{}),
		continuePrepare: make(chan struct{}),
	}
	manager := &fakeWorkspaceManager{}
	managerCreated := false
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out, WorkspaceManager: func(string) (WorkspaceManager, error) {
		managerCreated = true
		return manager, nil
	}})

	prepareDone := make(chan error, 1)
	go func() {
		prepareDone <- app.workspace(context.Background(), repo, []string{"prepare", fixture.id})
	}()
	<-repo.initialResolved

	var abandonOut bytes.Buffer
	abandonErr := (newTestApp(App{Out: &abandonOut, Err: &abandonOut})).abandon(context.Background(), inner, []string{"--reason", "superseded", fixture.id})
	close(repo.continuePrepare)
	if abandonErr != nil {
		t.Fatal(abandonErr)
	}
	if err := <-prepareDone; err == nil || !strings.Contains(err.Error(), "is abandoned") {
		t.Fatalf("prepare error = %v, want post-lock abandonment refusal", err)
	}
	if repo.calls != 2 {
		t.Fatalf("ResolvePlan calls = %d, want initial resolution and locked reload", repo.calls)
	}
	if managerCreated || manager.prepareCalled {
		t.Fatalf("abandoned interleaving reached workspace mutation: managerCreated=%t prepareCalled=%t", managerCreated, manager.prepareCalled)
	}
}

func TestWorkspacePrepareAndStatusUseTypedPlanBranch(t *testing.T) {
	const planID = "20260812-183359-native-pr-format"
	detail := workspacePlanDetail(planID, plan.StatusPlanned)
	detail.Dir = t.TempDir()
	detail.State.Plan.ChangeType = plan.ChangeTypeFeat
	repo := fakeRepository{details: map[string]*plan.PlanDetail{planID: detail}}
	manager := &fakeWorkspaceManager{prepared: workspace.Metadata{PlanID: planID, Branch: "feature/native-pr-format", Created: true}}
	app := workspaceTestApp(&bytes.Buffer{}, manager)

	if err := app.workspace(context.Background(), repo, []string{"prepare", planID}); err != nil {
		t.Fatal(err)
	}
	if manager.prepareOptions.Branch != "feature/native-pr-format" || !manager.prepareOptions.RequireNewBranch {
		t.Fatalf("typed prepare options = %#v", manager.prepareOptions)
	}
	if err := app.workspace(context.Background(), repo, []string{"status", planID}); err != nil {
		t.Fatal(err)
	}
	if manager.statusExpectedBranch != "feature/native-pr-format" {
		t.Fatalf("typed status expected branch = %q", manager.statusExpectedBranch)
	}
}

func persistedWorkspaceCleanDetail(t *testing.T, status string) *plan.PlanDetail {
	t.Helper()
	detail := workspacePlanDetail("plan-a", status)
	detail.Dir = t.TempDir()
	detail.State.Workspace = &plan.Workspace{Branch: "tao/plan-a", HeadSHA: "abc1234", Path: "/repo/.tao/workspaces/plan-a", LifecycleStatus: plan.WorkspaceStatusReady}
	for name, value := range map[string]any{"state.json": detail.State, "slices.json": detail.Slices} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(detail.Dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return detail
}

func TestWorkspaceCleanPreviewsByDefault(t *testing.T) {
	var out bytes.Buffer
	manager := &fakeWorkspaceManager{cleanPlan: workspace.CleanPlan{Path: "/repo/.tao/workspaces/plan-a", Branch: "tao/plan-a", Status: "clean", CanRemove: true, Reason: "workspace is clean", Actions: []string{"git worktree remove /repo/.tao/workspaces/plan-a"}}}
	app := workspaceTestApp(&out, manager)
	detail := persistedWorkspaceCleanDetail(t, plan.StatusCompleted)
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
	before := readText(t, filepath.Join(detail.Dir, "state.json"))
	if err := app.workspace(context.Background(), repo, []string{"clean", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	if after := readText(t, filepath.Join(detail.Dir, "state.json")); after != before {
		t.Fatal("preview changed state")
	}
	if manager.cleanCalled {
		t.Fatal("clean without --force should not remove workspace")
	}
	for _, want := range []string{"Branch: tao/plan-a", "Status: clean", "Clean: would clean", "Actions: git worktree remove /repo/.tao/workspaces/plan-a"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q in preview output, got %q", want, out.String())
		}
	}
}

func TestWorkspaceCleanPreviewsAbandonedPlanWithPreservedCurrentSlice(t *testing.T) {
	var out bytes.Buffer
	manager := &fakeWorkspaceManager{cleanPlan: workspace.CleanPlan{
		Path:      "/repo/.tao/workspaces/plan-a",
		Branch:    "tao/plan-a",
		Status:    "clean",
		CanRemove: true,
		Reason:    "workspace is clean",
		Actions:   []string{"git worktree remove /repo/.tao/workspaces/plan-a"},
	}}
	app := workspaceTestApp(&out, manager)
	detail := workspacePlanDetail("plan-a", plan.StatusAbandoned)
	current := "001-work"
	detail.State.Plan.CurrentSlice = &current
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}

	if err := app.workspace(context.Background(), repo, []string{"clean", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	if manager.cleanCalled {
		t.Fatal("abandoned cleanup preview should not remove workspace")
	}
	if !strings.Contains(out.String(), "Clean: would clean") {
		t.Fatalf("expected cleanup preview, got %q", out.String())
	}
}

func TestWorkspaceCleanRefusesActiveMissingProtectedAndUnmerged(t *testing.T) {
	for _, test := range []struct {
		name      string
		status    string
		cleanPlan workspace.CleanPlan
		args      []string
		want      string
	}{
		{name: "active", status: plan.StatusInProgress, cleanPlan: workspace.CleanPlan{Path: "/repo/.tao/workspaces/plan-a"}, args: []string{"clean", "plan-a"}, want: "--force-active"},
		{name: "missing", status: plan.StatusCompleted, cleanPlan: workspace.CleanPlan{Path: "/repo/.tao/workspaces/plan-a", Missing: true, Status: "missing", Reason: "workspace is missing"}, args: []string{"clean", "plan-a"}, want: "missing workspace"},
		{name: "protected", status: plan.StatusCompleted, cleanPlan: workspace.CleanPlan{Path: "/repo", Branch: "master", ProtectedBranch: true, Status: "protected-branch", Reason: "workspace branch is protected"}, args: []string{"clean", "plan-a"}, want: "protected branch"},
		{name: "unmerged", status: plan.StatusCompleted, cleanPlan: workspace.CleanPlan{Path: "/repo/.tao/workspaces/plan-a", Branch: "tao/plan-a", Status: "unmerged", Reason: "workspace branch is not merged"}, args: []string{"clean", "--force", "plan-a"}, want: "--force-dirty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager := &fakeWorkspaceManager{cleanPlan: test.cleanPlan}
			app := workspaceTestApp(&bytes.Buffer{}, manager)
			repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": persistedWorkspaceCleanDetail(t, test.status)}}

			detail := repo.details["plan-a"]
			before := readText(t, filepath.Join(detail.Dir, "state.json"))
			err := app.workspace(context.Background(), repo, test.args)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected %q error, got %v", test.want, err)
			}
			if manager.cleanCalled {
				t.Fatal("refused cleanup should not remove workspace")
			}
			if after := readText(t, filepath.Join(detail.Dir, "state.json")); after != before {
				t.Fatal("refused cleanup changed state")
			}
		})
	}
}

func TestWorkspaceCleanPreviewsDirtyWithoutRemoving(t *testing.T) {
	var out bytes.Buffer
	manager := &fakeWorkspaceManager{cleanPlan: workspace.CleanPlan{Path: "/repo/.tao/workspaces/plan-a", Branch: "tao/plan-a", Status: "dirty", Dirty: true, Reason: "workspace has uncommitted changes", Actions: []string{"git worktree remove --force /repo/.tao/workspaces/plan-a"}}}
	app := workspaceTestApp(&out, manager)
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": workspacePlanDetail("plan-a", plan.StatusCompleted)}}

	if err := app.workspace(context.Background(), repo, []string{"clean", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	if manager.cleanCalled {
		t.Fatal("dirty preview should not remove workspace")
	}
	if !strings.Contains(out.String(), "Status: dirty") || !strings.Contains(out.String(), "git worktree remove --force") {
		t.Fatalf("expected preview output, got %q", out.String())
	}
}

func TestWorkspaceCleanPreviewsUnmergedWithoutRemoving(t *testing.T) {
	var out bytes.Buffer
	manager := &fakeWorkspaceManager{cleanPlan: workspace.CleanPlan{Status: "unmerged", Reason: "workspace branch is not merged"}}
	app := workspaceTestApp(&out, manager)
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": workspacePlanDetail("plan-a", plan.StatusCompleted)}}
	if err := app.workspace(context.Background(), repo, []string{"clean", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	if manager.cleanCalled || !strings.Contains(out.String(), "Status: unmerged") {
		t.Fatalf("expected unmerged preview only, called=%v output=%q", manager.cleanCalled, out.String())
	}
}

func TestWorkspaceCleanCurrentSliceAndOverrideForwarding(t *testing.T) {
	for _, status := range []string{plan.StatusPlanned, plan.StatusInProgress} {
		t.Run(status, func(t *testing.T) {
			manager := &fakeWorkspaceManager{cleanPlan: workspace.CleanPlan{Dirty: true, Status: "dirty"}}
			app := workspaceTestApp(&bytes.Buffer{}, manager)
			detail := persistedWorkspaceCleanDetail(t, status)
			current := "001-work"
			detail.State.Plan.CurrentSlice = &current
			repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
			if err := app.workspace(context.Background(), repo, []string{"clean", "plan-a"}); err == nil || !strings.Contains(err.Error(), "--force-active") {
				t.Fatalf("active preview error = %v", err)
			}
			if err := app.workspace(context.Background(), repo, []string{"clean", "--force-active", "--force-dirty", "plan-a"}); err != nil {
				t.Fatal(err)
			}
			if manager.cleanCalled {
				t.Fatal("override flags without --force must remain preview-only")
			}
			if err := app.workspace(context.Background(), repo, []string{"clean", "--force", "--force-active", "--force-dirty", "plan-a"}); err != nil {
				t.Fatal(err)
			}
			want := workspace.CleanOptions{Force: true, ForceActive: true, ForceDirty: true}
			if !manager.cleanCalled || manager.cleanOptions != want || manager.cleanDetail != detail {
				t.Fatalf("cleanup forwarding: called=%v options=%+v detail=%p; want %+v %p", manager.cleanCalled, manager.cleanOptions, manager.cleanDetail, want, detail)
			}
		})
	}
}

func TestWorkspaceCleanUsesExplicitPlansDirectoryContext(t *testing.T) {
	// Any fallback lookup through the default data home would fail.
	dataHome := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(dataHome, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAO_DATA_HOME", dataHome)
	fixture := newRunPlanFixture(t, plan.StatusInProgress, []string{"001-a"}, nil, "001-a", plan.StatusInProgress)
	manager := &fakeWorkspaceManager{cleanPlan: workspace.CleanPlan{Status: "clean", CanRemove: true}}
	app := workspaceTestApp(&bytes.Buffer{}, manager)
	if err := app.Run(context.Background(), []string{"--plans-dir", fixture.root, "workspace", "clean", "--force", "--force-active", fixture.id}); err != nil {
		t.Fatal(err)
	}
	if !manager.cleanCalled || manager.cleanDetail == nil || manager.cleanDetail.Dir != fixture.dir || manager.cleanDetail.State.Plan.ID != fixture.id || manager.cleanDetail.State.Status != plan.StatusInProgress {
		t.Fatalf("expected resolved explicit-directory context, got %+v", manager.cleanDetail)
	}
	if manager.cleanOptions != (workspace.CleanOptions{Force: true, ForceActive: true}) {
		t.Fatalf("cleanup options = %+v", manager.cleanOptions)
	}
}

func TestWorkspaceCleanRequiresExplicitForceForDirtyAndActive(t *testing.T) {
	manager := &fakeWorkspaceManager{cleanPlan: workspace.CleanPlan{Path: "/repo/.tao/workspaces/plan-a", Dirty: true, Reason: "workspace has uncommitted changes"}}
	app := workspaceTestApp(&bytes.Buffer{}, manager)
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": persistedWorkspaceCleanDetail(t, plan.StatusCompleted)}}

	err := app.workspace(context.Background(), repo, []string{"clean", "--force", "plan-a"})
	if err == nil || !strings.Contains(err.Error(), "--force-dirty") {
		t.Fatalf("expected dirty force error, got %v", err)
	}

	activeRepo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": persistedWorkspaceCleanDetail(t, plan.StatusInProgress)}}
	err = app.workspace(context.Background(), activeRepo, []string{"clean", "--force", "--force-dirty", "plan-a"})
	if err == nil || !strings.Contains(err.Error(), "--force-active") {
		t.Fatalf("expected active force error, got %v", err)
	}
}

func TestWorkspaceCleanForceRemovesWithDirtyOverride(t *testing.T) {
	var out bytes.Buffer
	manager := &fakeWorkspaceManager{cleanPlan: workspace.CleanPlan{Path: "/repo/.tao/workspaces/plan-a", Dirty: true, Reason: "workspace has uncommitted changes"}}
	app := workspaceTestApp(&out, manager)
	detail := persistedWorkspaceCleanDetail(t, plan.StatusCompleted)
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}

	if err := app.workspace(context.Background(), repo, []string{"clean", "--force", "--force-dirty", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	if !manager.cleanCalled || !manager.cleanOptions.ForceDirty {
		t.Fatalf("expected dirty forced clean, called=%v options=%#v", manager.cleanCalled, manager.cleanOptions)
	}
	var state plan.State
	if err := json.Unmarshal([]byte(readText(t, filepath.Join(detail.Dir, "state.json"))), &state); err != nil {
		t.Fatal(err)
	}
	if state.Workspace.LifecycleStatus != plan.WorkspaceStatusCleaned || state.Workspace.CleanupStatus != plan.WorkspaceCleanupStatusDone || state.Workspace.Timing.CleanedAt == nil {
		t.Fatalf("unsettled workspace: %+v", state.Workspace)
	}
	if !strings.Contains(out.String(), "Clean: cleaned") {
		t.Fatalf("expected cleaned output, got %q", out.String())
	}
}

func TestWorkspaceCleanReportsUnsettledRecordAfterRemoval(t *testing.T) {
	detail := persistedWorkspaceCleanDetail(t, plan.StatusCompleted)
	detail.State.Workspace = nil
	data, err := json.Marshal(detail.State)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(detail.Dir, "state.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	manager := &fakeWorkspaceManager{cleanPlan: workspace.CleanPlan{Status: "clean", CanRemove: true}}
	app := workspaceTestApp(&bytes.Buffer{}, manager)
	repo := fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
	err = app.workspace(context.Background(), repo, []string{"clean", "--force", "plan-a"})
	if err == nil || !strings.Contains(err.Error(), "worktree was removed") || !strings.Contains(err.Error(), "record was not settled") {
		t.Fatalf("expected partial success error, got %v", err)
	}
	if !manager.cleanCalled {
		t.Fatal("expected Git removal before settlement failure")
	}
}

func workspaceTestApp(out *bytes.Buffer, manager *fakeWorkspaceManager) App {
	return newTestApp(App{Out: out, Err: out, WorkspaceManager: func(repoRoot string) (WorkspaceManager, error) { return manager, nil }})
}

func workspacePlanDetail(id string, status string) *plan.PlanDetail {
	return &plan.PlanDetail{
		Dir: "/repo/.tao/plans/" + id,
		State: plan.State{
			Status: status,
			Repo:   plan.Repo{Root: "/repo", Branch: "master"},
			Plan:   plan.PlanState{ID: id},
		},
	}
}
