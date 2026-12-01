package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/iamseth/tao/internal/agent"
	"github.com/iamseth/tao/internal/agent/logrecord"
	"github.com/iamseth/tao/internal/agentsession"
	mergepkg "github.com/iamseth/tao/internal/merge"
	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/repoadmission"
	runpkg "github.com/iamseth/tao/internal/run"
	"github.com/iamseth/tao/internal/runstatus"
	"github.com/iamseth/tao/internal/runtimeconfig"
	"github.com/iamseth/tao/internal/taodata"
	"github.com/iamseth/tao/internal/testenv"
	"github.com/iamseth/tao/internal/workspace"
)

func TestMergeAgentConfigPromptDirectories(t *testing.T) {
	root := t.TempDir()
	batches := filepath.Join(root, "merge-batches")
	store := mergepkg.NewBatchStore(batches, filepath.Join(batches, "active.json"))
	batch := newMergeBatchAgentConfig(newTestApp(App{}), root, nil, store, runtimeconfig.ModelSelection{}, io.Discard)
	if batch.PromptDir == nil {
		t.Fatal("batch prompt directory resolver is missing")
	}
	if got, want := batch.PromptDir(mergepkg.BatchAgentSessionRequest{BatchID: "batch-a"}), filepath.Join(batches, "batch-a", "prompts"); got != want {
		t.Fatalf("batch prompt directory = %q, want %q", got, want)
	}
	if got := batch.PromptDir(mergepkg.BatchAgentSessionRequest{}); got != "" {
		t.Fatalf("empty batch prompt directory = %q", got)
	}
	detail := &plan.PlanDetail{Dir: filepath.Join(root, "plan-a")}
	single := newSingleMergeAgentConfig(newTestApp(App{}), detail, root, nil, nil, runtimeconfig.ModelSelection{})
	if single.PromptDir == nil {
		t.Fatal("single merge prompt directory resolver is missing")
	}
	for _, request := range []mergepkg.BatchAgentSessionRequest{{}, {BatchID: "ignored"}} {
		if got, want := single.PromptDir(request), filepath.Join(detail.Dir, "prompts"); got != want {
			t.Fatalf("single prompt directory = %q, want %q", got, want)
		}
	}
}

func TestMergeLogf(t *testing.T) {
	if logf := (newTestApp(App{})).mergeLogf(); logf != nil {
		t.Fatal("nil output should disable merge logging")
	}
	var out bytes.Buffer
	logf := (newTestApp(App{Out: &out})).mergeLogf()
	logf("Skipped %s: %d", "plan-a", 2)
	if got, want := out.String(), "Skipped plan-a: 2\n"; got != want {
		t.Fatalf("merge log = %q, want %q", got, want)
	}
}

func TestNewMergeBatchCoordinatorSeamsWiresProgressStore(t *testing.T) {
	for _, withOutput := range []bool{false, true} {
		t.Run(fmt.Sprintf("output=%t", withOutput), func(t *testing.T) {
			root := t.TempDir()
			store := mergepkg.NewBatchStore(root, filepath.Join(root, "active.json"))
			var out io.Writer
			if withOutput {
				out = &bytes.Buffer{}
			}
			seams := newMergeBatchCoordinatorSeams(newTestApp(App{Out: out}), store, mergepkg.Service{}, &mergepkg.BatchWorkspace{}, nil, mergepkg.BatchAgentSession{})
			progressStore, ok := seams.Store.(*mergepkg.BatchProgressStore)
			if !ok || progressStore.BatchStore != store {
				t.Fatalf("coordinator store = %#v, want progress wrapper around %p", seams.Store, store)
			}
			if seams.Progress != out {
				t.Fatalf("coordinator progress = %v, want %v", seams.Progress, out)
			}
			for name, phaseStore := range map[string]any{
				"integrator": seams.Integrator.(mergepkg.BatchIntegrator).Store,
				"resolver":   seams.Resolver.(mergepkg.BatchAgentResolver).Store,
				"reviewer":   seams.Reviewer.(mergepkg.BatchAggregateReviewer).Store,
				"lander":     seams.Lander.(mergepkg.BatchLander).Store,
				"settler":    seams.Settler.(mergepkg.BatchSettler).Store,
			} {
				if phaseStore != progressStore {
					t.Errorf("%s store = %#v, want shared progress store %p", name, phaseStore, progressStore)
				}
			}
		})
	}
}

func TestNewMergeBatchAgentConfigWiresRepositoryTelemetryStoreAndClock(t *testing.T) {
	root := t.TempDir()
	store := mergepkg.NewBatchStore(filepath.Join(root, "merge-batches"), filepath.Join(root, "merge-batches", "active.json"))
	fixed := time.Date(2026, 8, 10, 21, 0, 0, 0, time.UTC)
	transcript := mergepkg.NewBatchTranscriptWriter(store, io.Discard, nil)
	defer func() { _ = transcript.Close() }()
	config := newMergeBatchAgentConfig(newTestApp(App{Out: io.Discard, Now: func() time.Time { return fixed }}), "/control", nil, store, runtimeconfig.ModelSelection{}, transcript)
	if config.Log != transcript || !config.FramedLog || config.EventAppender != store || config.ControlRoot != "/control" || config.Now == nil || !config.Now().Equal(fixed) {
		t.Fatalf("batch agent config = %#v", config)
	}
}

func TestMergeBatchTranscriptReceivesProviderRecords(t *testing.T) {
	for _, provider := range []string{"pi", "claude"} {
		t.Run(provider, func(t *testing.T) {
			t.Setenv("TAO_AGENT", provider)
			root := t.TempDir()
			store := mergepkg.NewBatchStore(root, filepath.Join(root, "active.json"))
			if _, err := store.Initialize(mergepkg.BatchState{ID: "batch-a", Status: mergepkg.BatchStatusPlanned}, "now"); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			transcript := mergepkg.NewBatchTranscriptWriter(store, &out, nil)
			defer func() { _ = transcript.Close() }()
			calls := 0
			snapshot := runtimeconfig.RuntimeEnv()
			config := newMergeBatchAgentConfig(newTestApp(App{RuntimeEnv: &snapshot, Out: &out, ProcessStarter: mergeMetricsStarter(t, provider, "transcript", nil, &calls)}), "", nil, store, runtimeconfig.ModelSelection{}, transcript)
			session, err := mergepkg.NewBatchAgentSession(config)
			if err != nil {
				t.Fatal(err)
			}
			_, err = session.Resolve(context.Background(), mergepkg.BatchAgentSessionRequest{BatchID: "batch-a", Operation: mergepkg.BatchAgentOperationAggregateReview, Attempt: 1, IntegrationRoot: root, Prompt: "review"})
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(store.TranscriptPath("batch-a"))
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, line := range strings.Split(string(data), "\n") {
				record, ok := logrecord.Parse(line)
				if ok && record.Type == logrecord.TypeToolResult {
					found = true
					if record.Timestamp == "" || record.Content == "" {
						t.Fatalf("record = %#v", record)
					}
				}
			}
			if !found || strings.Count(out.String(), "streamed output") != 1 || strings.Contains(out.String(), logrecord.Prefix) {
				t.Fatalf("transcript=%s output=%q", data, out.String())
			}
		})
	}
}

func TestClosingMergeBatchRunnerClosesAfterSuccessAndFailure(t *testing.T) {
	for _, runErr := range []error{nil, errors.New("run failed")} {
		closer := &mergeBatchTestCloser{}
		inner := &fakeCLIMergeBatchRunner{err: runErr}
		runner := closingMergeBatchRunner{runner: inner, closer: closer}
		_, err := runner.Run(context.Background(), mergeBatchOptions{DryRun: true})
		if !errors.Is(err, runErr) || !closer.closed || inner.calls != 1 || !inner.options.DryRun {
			t.Fatalf("run=%v closed=%t inner=%#v", err, closer.closed, inner)
		}
	}
}

type mergeBatchTestCloser struct{ closed bool }

func (c *mergeBatchTestCloser) Close() error {
	c.closed = true
	return errors.New("ignored transcript failure")
}

type recordingMergeMetricsAppender struct {
	events []plan.Event
	err    error
}

func (a *recordingMergeMetricsAppender) AppendEvent(_ string, event plan.Event) error {
	a.events = append(a.events, event)
	return a.err
}

func TestNewSingleMergeAgentConfigWiresPlanTelemetryBestEffort(t *testing.T) {
	fixed := time.Date(2026, 9, 2, 20, 30, 0, 0, time.UTC)
	detail := cliMergeDetail(t)
	appender := &recordingMergeMetricsAppender{}
	var out bytes.Buffer
	runner := newCLIMergeGitRunner(t, detail.State.Repo.Root)
	config := newSingleMergeAgentConfig(newTestApp(App{Out: &out, Now: func() time.Time { return fixed }}), detail, detail.State.Repo.Root, runner, appender, runtimeconfig.ModelSelection{})
	if config.ControlRoot != detail.State.Repo.Root || config.CommandRunner == nil || config.Now == nil || !config.Now().Equal(fixed) || config.Observe == nil {
		t.Fatalf("single merge agent config = %#v", config)
	}
	request := mergepkg.BatchAgentSessionRequest{Operation: mergepkg.BatchAgentOperationSinglePlanResolution, CandidatePlanID: "plan-a"}
	result := mergepkg.BatchAgentSessionResult{Provider: agentsession.Result{Invoked: true, AgentLabel: "pi", MetricsUsable: true, Metrics: &agent.Metrics{SessionID: "session-a", OutputTokens: 9}}}
	config.Observe(request, result, nil)
	config.Observe(request, mergepkg.BatchAgentSessionResult{}, nil)
	if len(appender.events) != 1 || appender.events[0].Type != plan.EventTypeAgentMetrics || appender.events[0].PlanID != "plan-a" || appender.events[0].Message != "Captured single-plan conflict resolver agent metrics" {
		t.Fatalf("generic single-plan metrics = %#v", appender.events)
	}

	appender.err = errors.New("disk full")
	config.Observe(request, result, errors.New("provider failed"))
	if !strings.Contains(out.String(), "tao telemetry warning: append agent_metrics event: disk full") {
		t.Fatalf("append warning missing from %q", out.String())
	}
}

func TestNewMergeServiceRunnerWiresDeferredGuardedSinglePlanSessions(t *testing.T) {
	t.Setenv("TAO_AGENT", "invalid-unused-provider")
	t.Setenv("TAO_SESSION_TIMEOUT", "invalid-unused-timeout")
	t.Setenv("TAO_DANGEROUSLY_SKIP_PERMISSIONS", "invalid-unused-permissions")
	snapshot := runtimeconfig.RuntimeEnv()
	detail := cliMergeDetail(t)
	manager := &fakeWorkspaceManager{}
	app := newTestApp(App{
		RuntimeEnv:       &snapshot,
		Out:              io.Discard,
		WorkspaceManager: func(string) (WorkspaceManager, error) { return manager, nil },
	})
	runner, err := app.newMergeServiceRunner(context.Background(), detail, "")
	if err != nil {
		t.Fatalf("non-conflicting merge configured provider eagerly: %v", err)
	}
	service, ok := runner.(phaseReportingMergeService)
	if !ok || service.SingleResolver == nil || service.SingleReviewer == nil || service.ProposalGenerator == nil || service.Cleaner != manager || service.Progress != app.Out || service.Logf == nil {
		t.Fatalf("single-plan merge service wiring = %#v", runner)
	}
}

func TestMergeCommandRuntimeStatusLifetime(t *testing.T) {
	for _, test := range []struct {
		name    string
		err     error
		restart bool
	}{
		{name: "success"},
		{name: "verification failure", err: mergepkg.ErrVerifyFailed},
		{name: "pre-merge refusal", err: mergepkg.ErrNotApproved},
		{name: "restart", restart: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			detail := cliMergeDetail(t)
			publisher := newRecordingRuntimePublisher()
			ticker := &recordingRuntimeTicker{ticks: make(chan time.Time, 1)}
			startedAt := time.Date(2026, 9, 27, 22, 0, 0, 0, time.UTC)
			var invocation runpkg.StatusInvocation
			service := &fakeCLIMergeService{err: test.err, onMerge: func() {
				publisher.mu.Lock()
				published, removed := len(publisher.phases), publisher.removes
				publisher.mu.Unlock()
				if published == 0 || removed != 0 {
					t.Fatalf("status before Merge: publications=%d removals=%d", published, removed)
				}
				ticker.ticks <- startedAt
				select {
				case <-publisher.heartbeatCalled:
				case <-time.After(30 * time.Second):
					t.Fatal("merge was not heartbeated")
				}
			}}
			stubMergeServiceRunner(t, service)
			app := newTestApp(App{RepositoryAdmission: testRepositoryAdmission, Out: io.Discard, Now: func() time.Time { return startedAt }, StatusReporter: runtimeStatusReporter{
				newPublisher: func(got runpkg.StatusInvocation) runtimeStatusPublisher {
					invocation = got
					return publisher
				},
				newTicker: func(time.Duration) runtimeStatusTicker { return ticker },
			}})
			args := []string{"plan-a"}
			if test.restart {
				args = append([]string{"--restart"}, args...)
			}
			err := app.merge(context.Background(), fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}, args)
			if !errors.Is(err, test.err) {
				t.Fatalf("merge error = %v, want %v", err, test.err)
			}
			publisher.mu.Lock()
			defer publisher.mu.Unlock()
			if test.restart {
				if invocation.PlanID != "" || len(publisher.phases) != 0 || publisher.removes != 0 || service.restartCalls != 1 {
					t.Fatalf("restart published status: invocation=%+v phases=%v removes=%d", invocation, publisher.phases, publisher.removes)
				}
				return
			}
			want := runpkg.StatusInvocation{RepoID: taodata.RepoID(detail.State.Repo.Root), RepoName: "tao", PlanID: "plan-a", PlanTitle: "Plan A", StartedAt: startedAt}
			if invocation != want || publisher.removes != 1 || !ticker.isStopped() || service.calls != 1 {
				t.Fatalf("invocation=%+v removes=%d ticker stopped=%t merge calls=%d", invocation, publisher.removes, ticker.isStopped(), service.calls)
			}
		})
	}
}

func TestMergeCommandPublishesServicePhases(t *testing.T) {
	for _, test := range []struct {
		name       string
		verifyErr  error
		publishErr error
	}{
		{name: "success"},
		{name: "verification failure", verifyErr: errors.New("tests failed")},
		{name: "publication failure", publishErr: errors.New("status store unavailable")},
	} {
		t.Run(test.name, func(t *testing.T) {
			detail := cliMergeDetail(t)
			publisher := newRecordingRuntimePublisher()
			publisher.err = test.publishErr
			ticker := &recordingRuntimeTicker{ticks: make(chan time.Time)}
			manager := &fakeWorkspaceManager{
				cleanPlan:    workspace.CleanPlan{Branch: "tao/plan-a", Status: workspace.ManagedStatusClean, CanRemove: true},
				managedPlans: []workspace.ManagedCleanup{{Branch: "tao/plan-a", WorktreePath: detail.State.Workspace.Path, Status: workspace.ManagedStatusClean, CanRemove: true}},
			}
			gitRunner := newCLIMergeGitRunner(t, detail.State.Repo.Root)
			verified := false
			app := newTestApp(App{
				RepositoryAdmission: testRepositoryAdmission,
				Out:                 io.Discard,
				WorkspaceManager:    func(string) (WorkspaceManager, error) { return manager, nil },
				StatusReporter: runtimeStatusReporter{
					newPublisher: func(runpkg.StatusInvocation) runtimeStatusPublisher { return publisher },
					newTicker:    func(time.Duration) runtimeStatusTicker { return ticker },
				},
				CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
					if name != "sh" {
						return gitRunner(ctx, cwd, name, args, stdout, stderr)
					}
					verified = true
					publisher.mu.Lock()
					defer publisher.mu.Unlock()
					if len(publisher.phases) == 0 || publisher.phases[len(publisher.phases)-1] != runstatus.PhaseMergeVerifying || publisher.removes != 0 {
						t.Fatalf("verification status: phases=%v removals=%d", publisher.phases, publisher.removes)
					}
					return test.verifyErr
				},
			})
			err := app.merge(context.Background(), fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}, []string{"--verify-command", "test gate", "plan-a"})
			want := []runstatus.Phase{runstatus.PhaseWaitingForOwnership, runstatus.PhaseMergeIntegrating, runstatus.PhaseMergeVerifying}
			if test.verifyErr != nil {
				if !errors.Is(err, mergepkg.ErrVerifyFailed) {
					t.Fatalf("merge error = %v, want verification failure", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				want = append(want, runstatus.PhaseMergeRecording, runstatus.PhaseMergeCleanup)
			}
			publisher.mu.Lock()
			defer publisher.mu.Unlock()
			if !verified || !slices.Equal(publisher.phases, want) || publisher.removes != 1 {
				t.Fatalf("verified=%t phases=%v removals=%d", verified, publisher.phases, publisher.removes)
			}
		})
	}
}

func TestMergeCommandApprovedPlanSuccess(t *testing.T) {
	unsetEnvForTest(t, runtimeconfig.EnvMergeVerifyCommand)
	t.Setenv("TAO_AGENT", "invalid-unused-provider")
	t.Setenv(runtimeconfig.EnvSessionTimeout, "invalid-unused-timeout")
	t.Setenv(runtimeconfig.EnvSkipPermissions, "invalid-unused-permissions")
	t.Setenv(runtimeconfig.EnvAggregateReviewConvergenceWindow, "invalid-unused-convergence")
	detail := cliMergeDetail(t)
	manager := &fakeWorkspaceManager{
		cleanPlan: workspace.CleanPlan{Branch: "tao/plan-a", Status: workspace.ManagedStatusClean, CanRemove: true, Reason: "workspace is clean"},
		managedPlans: []workspace.ManagedCleanup{
			{Branch: "tao/plan-a", WorktreePath: detail.State.Workspace.Path, Status: workspace.ManagedStatusClean, CanRemove: true, Reason: "merged into main"},
		},
	}
	runner := newCLIMergeGitRunner(t, detail.State.Repo.Root)
	var gotManagerRoot string
	providerCalls := 0
	var out bytes.Buffer
	app := newTestApp(App{
		RepositoryAdmission: testRepositoryAdmission,
		Out:                 &out,
		Err:                 &out,
		CommandRunner:       runner,
		ProcessStarter: func(context.Context, string, string, []string) (runpkg.Process, error) {
			providerCalls++
			return nil, errors.New("current approved merge must not start a provider")
		},
		Repository: func(plansDir string) Repository {
			return fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
		},
		WorkspaceManager: func(repoRoot string) (WorkspaceManager, error) {
			gotManagerRoot = repoRoot
			return manager, nil
		},
	})

	if err := app.Run(context.Background(), []string{"m", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	if gotManagerRoot != detail.State.Repo.Root {
		t.Fatalf("workspace manager root = %q, want %q", gotManagerRoot, detail.State.Repo.Root)
	}
	if providerCalls != 0 {
		t.Fatalf("current approved merge started %d provider sessions", providerCalls)
	}
	for _, event := range detail.Events {
		if event.Type == plan.EventTypeAgentMetrics {
			t.Fatalf("approved proposal reuse fabricated usage: %#v", event)
		}
	}
	if len(manager.cleanedManaged) != 1 || manager.cleanedManaged[0].Branch != "tao/plan-a" {
		t.Fatalf("expected managed cleanup for tao/plan-a, got %#v", manager.cleanedManaged)
	}
	for _, want := range []string{"merge verification skipped: no supported build system detected in " + detail.State.Repo.Root, "Merge completed: plan-a merged into main", "Cleanup completed: worktree/branch tao/plan-a removed"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected output to contain %q, got %q", want, out.String())
		}
	}
}

func TestSingleMergeBatchGuard(t *testing.T) {
	testenv.SkipIfShort(t)
	for _, tt := range []struct {
		name                                                     string
		args                                                     []string
		candidate, ejected, landed, corrupt, missingPaths, allow bool
	}{
		{name: "candidate", candidate: true},
		{name: "noncandidate"},
		{name: "force", args: []string{"--force"}},
		{name: "restart", args: []string{"--restart"}},
		{name: "restart record noncandidate", args: []string{"--restart", "--record-only"}},
		{name: "record candidate", args: []string{"--record-only"}, candidate: true},
		{name: "record forced candidate", args: []string{"--record-only", "--force"}, candidate: true},
		{name: "record ejected", args: []string{"--record-only"}, candidate: true, ejected: true},
		{name: "record noncandidate", args: []string{"--record-only"}, allow: true},
		{name: "landed", candidate: true, landed: true, allow: true},
		{name: "corrupt identity", corrupt: true},
		{name: "registry without batch paths", missingPaths: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			detail := cliMergeDetail(t)
			registry := logBatchRegistry{&fakeNoteRegistry{dir: t.TempDir(), current: taodata.Repo{ID: "repo", Root: detail.State.Repo.Root}}}
			store := mergepkg.NewBatchStore(registry.MergeBatchesDir(registry.current), registry.ActiveMergeBatchPath(registry.current))
			state := mergepkg.BatchState{Schema: mergepkg.BatchStateSchema, ID: "batch-guard", Status: mergepkg.BatchStatusPlanned}
			if tt.candidate {
				state.Candidates = []mergepkg.BatchCandidate{{PlanID: detail.State.Plan.ID}}
			}
			if tt.ejected {
				state.Candidates[0].Deferred = &mergepkg.BatchDeferral{PlanID: detail.State.Plan.ID}
				state.Ejection = &mergepkg.BatchEjection{PlanID: detail.State.Plan.ID, Status: "pending"}
			}
			if tt.landed {
				state.Landing = &mergepkg.BatchLanding{}
				state.LandedSHA = "landed-sha"
				state.Status = mergepkg.BatchStatusCompleted
			}
			if err := store.SaveSnapshot(state); err != nil {
				t.Fatal(err)
			}
			if err := store.SetActive(state.ID); err != nil {
				t.Fatal(err)
			}
			if tt.corrupt {
				if err := os.WriteFile(registry.ActiveMergeBatchPath(registry.current), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			service := &fakeCLIMergeService{}
			constructed, commands := 0, 0
			original := newMergeServiceRunner
			newMergeServiceRunner = func(context.Context, App, *plan.PlanDetail, string, ...string) (mergeServiceRunner, error) {
				constructed++
				return service, nil
			}
			t.Cleanup(func() { newMergeServiceRunner = original })
			var out bytes.Buffer
			app := newTestApp(App{Out: &out, Err: &out,
				Registry: func() NoteRegistry {
					if tt.missingPaths {
						return registry.fakeNoteRegistry
					}
					return registry
				},
				Repository:    func(string) Repository { return fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}} },
				CommandRunner: func(context.Context, string, string, []string, io.Writer, io.Writer) error { commands++; return nil },
			})
			err := app.Run(context.Background(), append(append([]string{"merge"}, tt.args...), "plan-a"))
			if tt.allow {
				if err != nil || constructed != 1 || service.calls != 1 {
					t.Fatalf("allowed merge: err=%v constructed=%d calls=%d", err, constructed, service.calls)
				}
				return
			}
			if constructed != 0 || commands != 0 || service.calls != 0 || service.restartCalls != 0 {
				t.Fatalf("refusal reached service or Git: constructed=%d commands=%d service=%+v", constructed, commands, service)
			}
			var refusal *mergepkg.SingleMergeBatchRefusal
			if tt.corrupt || tt.missingPaths {
				if err == nil || errors.As(err, &refusal) {
					t.Fatalf("want diagnostic error, got %v", err)
				}
				return
			}
			if !errors.As(err, &refusal) {
				t.Fatalf("want batch refusal, got %v", err)
			}
			if refusal.BatchID != state.ID || refusal.Status != state.Status || refusal.PlanID != detail.State.Plan.ID || refusal.Candidate != tt.candidate || refusal.Ejected != tt.ejected {
				t.Fatalf("refusal = %+v", refusal)
			}
			for _, want := range []string{state.ID, "tao merge --all"} {
				if !strings.Contains(err.Error()+out.String(), want) {
					t.Fatalf("missing %q in refusal: %v", want, err)
				}
			}
		})
	}
}

func TestMergeCommandRefusesAbandonedPlanBeforeServiceConstruction(t *testing.T) {
	detail := cliMergeDetail(t)
	detail.State.Status = plan.StatusAbandoned
	detail.Events = []plan.Event{{Type: plan.EventTypePlanAbandoned, Reason: "superseded"}}
	constructed := false
	original := newMergeServiceRunner
	newMergeServiceRunner = func(context.Context, App, *plan.PlanDetail, string, ...string) (mergeServiceRunner, error) {
		constructed = true
		return &fakeCLIMergeService{}, nil
	}
	t.Cleanup(func() { newMergeServiceRunner = original })
	var out bytes.Buffer
	app := newTestApp(App{
		RepositoryAdmission: testRepositoryAdmission,
		Out:                 &out, Err: &out,
		Repository: func(string) Repository {
			return fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
		},
	})

	err := app.Run(context.Background(), []string{"merge", "--force", "plan-a"})
	if err == nil || !strings.Contains(err.Error(), "plan plan-a is abandoned: superseded") {
		t.Fatalf("merge error = %v, want abandonment refusal", err)
	}
	if constructed {
		t.Fatal("abandoned merge constructed the merge service")
	}
	if strings.Contains(out.String(), "Merge completed") {
		t.Fatalf("abandoned merge reported completion: %q", out.String())
	}
}

func TestMergeCommandReloadsUnderLockBeforeSquashOrNoSquashMutation(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "squash"},
		{name: "no squash", args: []string{"--no-squash"}},
		{name: "restart record only", args: []string{"--restart", "--record-only"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateAbandonBatchData(t)
			fixture := newRunPlanFixture(t, plan.StatusReviewed, nil, []string{"001-a"}, "001-a", plan.StatusCompleted)
			inner := plan.NewFileRepository(fixture.root)
			repo := &mergeResolveRaceRepository{
				inner:    inner,
				resolved: make(chan struct{}),
				release:  make(chan struct{}),
			}
			service := &fakeCLIMergeService{}
			constructed := false
			original := newMergeServiceRunner
			newMergeServiceRunner = func(context.Context, App, *plan.PlanDetail, string, ...string) (mergeServiceRunner, error) {
				constructed = true
				return service, nil
			}
			t.Cleanup(func() { newMergeServiceRunner = original })
			var mergeOut bytes.Buffer
			app := newTestApp(App{RepositoryAdmission: testRepositoryAdmission, Out: &mergeOut, Err: &mergeOut})
			mergeDone := make(chan error, 1)
			go func() {
				mergeDone <- app.merge(context.Background(), repo, append(test.args, fixture.id))
			}()

			<-repo.resolved
			abandonErr := (newTestApp(App{Out: io.Discard, Err: io.Discard})).abandon(context.Background(), inner, []string{"--reason", "superseded concurrently", fixture.id})
			close(repo.release)
			if abandonErr != nil {
				t.Fatal(abandonErr)
			}
			mergeErr := <-mergeDone
			if mergeErr == nil || !strings.Contains(mergeErr.Error(), "plan "+fixture.id+" is abandoned: superseded concurrently") {
				t.Fatalf("merge error = %v, want reloaded abandonment refusal", mergeErr)
			}
			if constructed || service.calls != 0 {
				t.Fatalf("merge constructed=%t, mutation calls=%d", constructed, service.calls)
			}
			if repo.calls != 2 || repo.reload != fixture.dir {
				t.Fatalf("resolve calls=%d reload=%q", repo.calls, repo.reload)
			}
			if strings.Contains(mergeOut.String(), "Merge completed") {
				t.Fatalf("refused merge reported success: %q", mergeOut.String())
			}
		})
	}
}

type mergeResolveRaceRepository struct {
	inner    *plan.FileRepository
	resolved chan struct{}
	release  chan struct{}
	calls    int
	reload   string
}

func (r *mergeResolveRaceRepository) ResolvePlan(ctx context.Context, input string) (*plan.PlanDetail, error) {
	detail, err := r.inner.ResolvePlan(ctx, input)
	if err != nil {
		return nil, err
	}
	r.calls++
	if r.calls == 2 {
		r.reload = input
	}
	if r.calls == 1 {
		close(r.resolved)
		select {
		case <-r.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return detail, nil
}

func TestMergeDirtyStatusEscapesMachineBytes(t *testing.T) {
	for _, status := range []string{"?? tab\tline\n.txt\x00", "?? truncated"} {
		var out strings.Builder
		err := renderMergeDirtyWorktree(&out, &plan.PlanDetail{}, "plan", &mergepkg.DirtyWorktreeError{Status: status})
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(out.String(), "\x00\t") || strings.Contains(out.String(), "tab\tline\n.txt") {
			t.Fatalf("unsafe output %q", out.String())
		}
	}
}

func TestMergeCommandRendersTypedFailures(t *testing.T) {
	tests := []struct {
		name string
		err  error
		is   error
		want []string
	}{
		{
			name: "final verification required",
			err:  fmt.Errorf("%w: stale verification", mergepkg.ErrFinalVerificationRequired),
			is:   mergepkg.ErrFinalVerificationRequired,
			want: []string{"Merge refused:", "stale verification", "current-contract verification", "workspace head", "tao run --reverify plan-a", "tao merge plan-a"},
		},
		{
			name: "not approved",
			err:  &mergepkg.NotApprovedError{PlanID: "plan-a", Reason: "review status \"completed\" verdict \"changes_requested\""},
			is:   mergepkg.ErrNotApproved,
			want: []string{"Merge refused:", "not approved", "tao review --run plan-a", "--force"},
		},
		{
			name: "review base mismatch",
			err:  &mergepkg.ReviewBaseMismatchError{ReviewBase: "review-base", MergeBase: "merge-base", DefaultBranch: "main", PlanBranch: "tao/plan-a"},
			is:   mergepkg.ErrReviewBaseMismatch,
			want: []string{"Merge refused: review base mismatch", "Review Base: review-base", "Merge Base: merge-base", "tao review --run plan-a", "--force"},
		},
		{
			name: "dirty worktree",
			err:  &mergepkg.DirtyWorktreeError{Status: " M internal/cli/merge.go\x00?? cache.pyc\x00"},
			is:   mergepkg.ErrDirtyWorktree,
			want: []string{"Merge refused: worktree is dirty\n", "Status:", "M internal/cli/merge.go", "commit, stash, or discard"},
		},
		{
			name: "untracked-only dirty worktree",
			err:  &mergepkg.DirtyWorktreeError{Status: "?? tests/__pycache__/test_frontend.cpython-312.pyc\x00"},
			is:   mergepkg.ErrDirtyWorktree,
			want: []string{"Merge refused: worktree is dirty (untracked files only)", "Status:", "?? tests/__pycache__/test_frontend.cpython-312.pyc", "every dirty entry is untracked", "deleted or added to .gitignore in the repository root", "tao merge plan-a", "pass --force only if you intentionally bypass the dirty-worktree gate"},
		},
		{
			name: "nothing to integrate",
			err:  &mergepkg.NoChangesToIntegrateError{PlanBranch: "tao/plan-a", DefaultBranch: "main", DefaultHead: "pre123", CleanupErrors: []error{errors.New("checkout warning")}},
			is:   mergepkg.ErrNoChangesToIntegrate,
			want: []string{"Nothing to integrate: squashing tao/plan-a onto main produced no changes", "main already contains this plan's content; Tao created no commit and restored main at pre123", "Rollback warnings:", "checkout warning", "tao merge --record-only --force plan-a", "this was not a merge conflict"},
		},
		{
			name: "conflict",
			err:  &mergepkg.MergeConflictError{Phase: "rebase", Files: []string{"internal/cli/merge.go", "README.md"}, Cause: errors.New("conflict")},
			is:   mergepkg.ErrMergeConflict,
			want: []string{"Merge conflict during rebase", "internal/cli/merge.go", "README.md", "Tao aborted", "resolve conflicts"},
		},
		{
			name: "verify failed",
			err:  &mergepkg.VerifyFailedError{Command: "make test", RepoRoot: "/repo", Output: "FAIL\npackage failed", Cause: errors.New("exit 1")},
			is:   mergepkg.ErrVerifyFailed,
			want: []string{"Verification failed after merge", "Command: make test", "Output:", "FAIL", "--no-verify"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detail := cliMergeDetail(t)
			service := &fakeCLIMergeService{err: tt.err}
			stubMergeServiceRunner(t, service)
			var out bytes.Buffer
			app := newTestApp(App{RepositoryAdmission: testRepositoryAdmission, Out: &out, Err: &out, Repository: func(plansDir string) Repository {
				return fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
			}})

			err := app.Run(context.Background(), []string{"merge", "plan-a"})
			if err == nil {
				t.Fatal("expected merge failure")
			}
			if !errors.Is(err, tt.is) {
				t.Fatalf("expected error %v, got %v", tt.is, err)
			}
			if service.calls != 1 || service.detail != detail {
				t.Fatalf("expected fake service to receive detail once, calls=%d detail=%#v", service.calls, service.detail)
			}
			for _, want := range tt.want {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("expected output to contain %q, got %q", want, out.String())
				}
			}
			if errors.Is(tt.err, mergepkg.ErrFinalVerificationRequired) && (strings.Contains(out.String(), "review") || strings.Contains(out.String(), "--force")) {
				t.Fatalf("verification refusal suggested approval bypass: %q", out.String())
			}
			if errors.Is(tt.err, mergepkg.ErrNoChangesToIntegrate) && (strings.Contains(out.String(), "Merge conflict") || strings.Contains(out.String(), "resolve conflicts")) {
				t.Fatalf("empty squash mislabeled: %q", out.String())
			}
		})
	}
}

func TestRenderMergeAutomaticResolutionAndReviewFailuresAreActionable(t *testing.T) {
	tests := []struct {
		name   string
		detail func(*plan.PlanDetail)
		err    error
		want   []string
	}{
		{
			name: "unsafe resolver edits",
			err:  errors.Join(mergepkg.ErrSingleResolutionRejected, errors.New("resolver left conflict markers in README.md")),
			want: []string{"rejected unsafe or unresolved edits", "restored main", "one attempt", "--force cannot bypass"},
		},
		{
			name: "confinement preflight unavailable",
			err:  errors.Join(mergepkg.ErrSingleResolutionRejected, mergepkg.ErrSingleResolutionPreflight, errors.New("bubblewrap is unavailable")),
			want: []string{"could not start safely", "sent no attributed prompt", "recorded no one-shot resolution request", "tao doctor", "tao merge plan-a", "will not retry automatically"},
		},
		{
			name: "proven prompt rejection rearmed",
			err: errors.Join(mergepkg.ErrSingleResolutionRejected, &mergepkg.SingleResolutionStartupError{
				Capability: plan.SingleMergeStartupPromptAcceptance, PromptAcceptance: "rejected",
				Authority: mergepkg.SingleResolutionAuthorityRearmed, Cause: errors.New("provider rejected prompt"),
			}),
			want: []string{"Failed capability: prompt acceptance", "One-shot authority rearmed", "no prompt was accepted", "explicitly rerun `tao merge plan-a`", "will not retry automatically"},
		},
		{
			name: "ambiguous startup consumed",
			err: errors.Join(mergepkg.ErrSingleResolutionRejected, &mergepkg.SingleResolutionStartupError{
				Capability: plan.SingleMergeStartupRPCInitialization, PromptAcceptance: "unknown",
				Authority: mergepkg.SingleResolutionAuthorityConsumed, Cause: errors.New("response missing after transmission"),
			}),
			want: []string{"Failed capability: rpc initialization", "One-shot authority consumed", "reconcile the recorded transaction manually", "do not use --force"},
		},
		{
			name: "changes requested with rollback warning",
			detail: func(detail *plan.PlanDetail) {
				detail.State.Plan.MergeCommitIntent = &plan.SingleMergeCommitIntent{Resolution: &plan.SingleMergeResolution{Review: &plan.SingleMergeResolutionReview{
					Status: plan.ReviewStatusCompleted, Verdict: plan.ReviewVerdictChangesRequested, Summary: "Fix the merged behavior.",
					Findings: []plan.ReviewFinding{{File: "internal/merge/service.go", Message: "Handle the edge case."}},
				}}}
			},
			err:  errors.Join(mergepkg.ErrSingleReviewNotApproved, errors.New("automatic rollback refused because Git no longer matches the exact resolved transaction")),
			want: []string{"review requested changes", "Fix the merged behavior", "internal/merge/service.go", "Rollback warning", "automatic review is not retried", "--no-verify"},
		},
		{
			name: "exact recovery refusal",
			err:  errors.Join(mergepkg.ErrSingleResolutionDrift, errors.New("source ref changed")),
			want: []string{"recovery refused", "recorded default/source SHAs", "reconcile the transaction manually"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detail := cliMergeDetail(t)
			if tt.detail != nil {
				tt.detail(detail)
			}
			var out bytes.Buffer
			if err := renderMergeFailure(&out, detail, tt.err); err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("output missing %q: %q", want, out.String())
				}
			}
			if strings.Contains(out.String(), "merge --all") {
				t.Fatalf("single-plan failure suggested batch workaround: %q", out.String())
			}
		})
	}
}

func TestRenderMergeSuccessNoChanges(t *testing.T) {
	detail := cliMergeDetail(t)
	detail.Slices.Slices = []plan.Slice{{
		CommitIntent: &plan.SliceCommitIntent{Policy: "slice"},
		Completion:   &plan.SliceCompletionOutcome{Outcome: plan.SliceCompletionNoChanges, CommitSHA: "source123"},
	}}
	detail.Events = []plan.Event{
		{Type: plan.EventTypePlanMerged, MergedDefaultSHA: "old123"},
		{Type: plan.EventTypePlanReopened},
		{Type: plan.EventTypePlanMerged, MergedDefaultSHA: "earlier123"},
		{Type: plan.EventTypePlanMerged, MergedDefaultSHA: "default456"},
	}
	var out bytes.Buffer
	if err := renderMergeSuccess(&out, detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Merge completed: plan-a produced no changes; completion recorded at default456") || !strings.Contains(out.String(), "Cleanup completed:") || strings.Contains(out.String(), "merged into") {
		t.Fatalf("no-changes success output = %q", out.String())
	}
}

func TestRenderMergeSuccessNamesIndependentApprovalAfterRecordMerged(t *testing.T) {
	detail := cliMergeDetail(t)
	integrationHead := strings.Repeat("c", 40)
	detail.State.Plan.MergeCommitIntent = &plan.SingleMergeCommitIntent{Resolution: &plan.SingleMergeResolution{
		Phase: plan.SingleMergeResolutionPhaseReviewed, IntegrationHead: integrationHead,
		Review: &plan.SingleMergeResolutionReview{Status: plan.ReviewStatusCompleted, Verdict: plan.ReviewVerdictApprove},
	}}
	record, err := plan.NewPlanRecordWithStore(fakeRepository{}, detail.Dir, detail)
	if err != nil {
		t.Fatal(err)
	}
	if err := record.RecordMerged("tao/plan-a", integrationHead, time.Date(2026, 9, 3, 1, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if detail.State.Plan.MergeCommitIntent != nil {
		t.Fatal("RecordMerged retained active resolution intent")
	}

	var out bytes.Buffer
	if err := renderMergeSuccess(&out, detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Independent review approved the exact conflict-resolved integration") || !strings.Contains(out.String(), "Merge completed") {
		t.Fatalf("success output = %q", out.String())
	}
}

func TestMergeRestartStopsAfterSinglePlanRecoveryWithoutBatchMutation(t *testing.T) {
	detail := cliMergeDetail(t)
	intent := plan.SingleMergeCommitIntent{
		PlanID: "plan-a", DefaultBranch: "main", DefaultParent: "parent-a", SourceHead: "head-a",
	}
	service := &fakeCLIMergeService{restartResult: mergepkg.SingleMergeRestartResult{
		Recovery:   mergepkg.SingleMergeIntentRecovery{Phase: mergepkg.SingleMergeIntentPhaseUnresolved, Verdict: mergepkg.SingleMergeIntentRecoveryRestartable, Reason: "the source is unchanged and the default branch advanced cleanly"},
		Discarded:  &intent,
		NextAction: "rebase tao/plan-a onto main, then run tao review --run plan-a",
	}}
	stubMergeServiceRunner(t, service)
	batch := &fakeCLIMergeBatchRunner{}
	stubMergeBatchRunner(t, batch)
	var out bytes.Buffer
	app := newTestApp(App{RepositoryAdmission: testRepositoryAdmission, Out: &out, Err: &out, Repository: func(string) Repository {
		return fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
	}})

	if err := app.Run(context.Background(), []string{"merge", "--restart", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	if service.restartCalls != 1 || service.calls != 0 {
		t.Fatalf("single restart calls=%d merge calls=%d", service.restartCalls, service.calls)
	}
	if batch.calls != 0 {
		t.Fatalf("single-plan restart touched batch state through %d calls", batch.calls)
	}
	for _, want := range []string{"Discarded stale single-plan merge intent", "Default Parent: parent-a", "Source Head: head-a", "Intent Phase: unresolved", "Next: rebase tao/plan-a onto main, then run tao review --run plan-a."} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("restart output missing %q: %q", want, out.String())
		}
	}
}

func TestRenderMergeBatchRestartPreviewStopsBeforeStaleOutput(t *testing.T) {
	var out bytes.Buffer
	preview := &mergepkg.BatchRestartPlan{BatchID: "old-batch", Branch: "tao/integration/old-batch", WorktreePath: "/integration/old-batch", RemoveBranch: true, RemoveWorktree: true, RemoveRecovery: true}
	result := mergeBatchResult{DryRun: true, Restarted: preview, Resumed: true, Candidates: []mergepkg.BatchCandidate{{PlanID: "stale-candidate"}}}
	if err := renderMergeBatchResult(&out, result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Proposed restart removals: "+preview.RemovalSummary()) || !strings.Contains(out.String(), "Preview only") {
		t.Fatalf("preview output: %s", out.String())
	}
	for _, forbidden := range []string{"Restarted", "Resuming", "stale-candidate", "verified"} {
		if strings.Contains(out.String(), forbidden) {
			t.Fatalf("preview contains %q: %s", forbidden, out.String())
		}
	}
}

func TestMergeBatchRestartDoesNotConstructSinglePlanService(t *testing.T) {
	batch := &fakeCLIMergeBatchRunner{}
	stubMergeBatchRunner(t, batch)
	constructed := false
	original := newMergeServiceRunner
	newMergeServiceRunner = func(context.Context, App, *plan.PlanDetail, string, ...string) (mergeServiceRunner, error) {
		constructed = true
		return &fakeCLIMergeService{}, nil
	}
	t.Cleanup(func() { newMergeServiceRunner = original })
	app := newTestApp(App{Out: io.Discard, Err: io.Discard, Repository: func(string) Repository { return fakeRepository{} }})

	if err := app.Run(context.Background(), []string{"merge", "--all", "--restart"}); err != nil {
		t.Fatal(err)
	}
	if batch.calls != 1 || !batch.options.Restart {
		t.Fatalf("batch restart options=%#v calls=%d", batch.options, batch.calls)
	}
	if constructed {
		t.Fatal("batch restart constructed the single-plan merge service")
	}
}

func TestMergeRestartRejectsForceBeforeDiscardingReviewedResolutionAuthority(t *testing.T) {
	detail := cliMergeDetail(t)
	detail.State.Plan.MergeCommitIntent = &plan.SingleMergeCommitIntent{
		PlanID: "plan-a", DefaultBranch: "main", DefaultParent: "parent-a", SourceHead: "head-a",
		Resolution: &plan.SingleMergeResolution{Phase: plan.SingleMergeResolutionPhaseReviewed},
	}
	service := &fakeCLIMergeService{}
	stubMergeServiceRunner(t, service)
	app := newTestApp(App{Out: io.Discard, Err: io.Discard, Repository: func(string) Repository {
		return fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
	}})

	err := app.Run(context.Background(), []string{"merge", "--restart", "--force", "plan-a"})
	if err == nil || !strings.Contains(err.Error(), "--restart cannot be combined with --force") {
		t.Fatalf("force restart error = %v", err)
	}
	if service.restartCalls != 0 || service.calls != 0 {
		t.Fatalf("force restart reached mutation: restart=%d merge=%d", service.restartCalls, service.calls)
	}
}

func TestRenderSingleMergeIntentDriftUsesClassifierNextAction(t *testing.T) {
	tests := []struct {
		name    string
		verdict mergepkg.SingleMergeIntentRecoveryVerdict
		phase   mergepkg.SingleMergeIntentPhase
		want    string
		notWant string
	}{
		{name: "restartable stale intent", verdict: mergepkg.SingleMergeIntentRecoveryRestartable, phase: mergepkg.SingleMergeIntentPhaseUnresolved, want: "Next: `tao merge --restart plan-a`", notWant: "then rerun `tao merge`"},
		{name: "textual conflict rollback", verdict: mergepkg.SingleMergeIntentRecoveryRebaseAndReviewRequired, phase: mergepkg.SingleMergeIntentPhaseRolledBack, want: "rebase tao/plan-a onto main, then run `tao review --run plan-a`", notWant: "tao merge plan-a"},
		{name: "exact authority settlement", verdict: mergepkg.SingleMergeIntentRecoverySettleExistingResolution, phase: mergepkg.SingleMergeIntentPhaseReviewed, want: "then run `tao review --run plan-a`", notWant: "tao merge plan-a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detail := cliMergeDetail(t)
			drift := &mergepkg.SingleMergeIntentDriftError{
				PlanID: "plan-a", DefaultBranch: "main", DefaultParent: "parent-a", LiveDefault: "default-b", SourceHead: "head-a",
				Phase: tt.phase, Verdict: tt.verdict, Reason: "classified recovery reason",
			}
			var out bytes.Buffer
			if err := renderMergeFailure(&out, detail, drift); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"Stale Parent: parent-a", "Live Default: default-b", "Source Head: head-a", "Intent Phase: " + string(tt.phase), tt.want} {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("output missing %q: %q", want, out.String())
				}
			}
			if strings.Contains(out.String(), tt.notWant) {
				t.Fatalf("output contains stale guidance %q: %q", tt.notWant, out.String())
			}
		})
	}
}

func TestRenderSingleMergeRestartExactLandingDoesNotRerunMerge(t *testing.T) {
	var out bytes.Buffer
	result := mergepkg.SingleMergeRestartResult{
		Recovery:         mergepkg.SingleMergeIntentRecovery{Phase: mergepkg.SingleMergeIntentPhaseUnresolved, Verdict: mergepkg.SingleMergeIntentRecoverySettleExistingResolution, Reason: "the exact intended squash is already present"},
		MergedDefaultSHA: "landed-a", NextAction: "merge is recorded; no restart is required",
	}
	if err := renderSingleMergeRestartResult(&out, result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already landed at landed-a") || !strings.Contains(out.String(), "merge is recorded; no restart is required") || strings.Contains(out.String(), "tao merge plan-a") {
		t.Fatalf("exact landing output = %q", out.String())
	}
}

func TestMergeCommandPassesForceNoSquashNoVerifyAndVerifyCommandOptions(t *testing.T) {
	detail := cliMergeDetail(t)
	service := &fakeCLIMergeService{}
	stubMergeServiceRunner(t, service)
	var out bytes.Buffer
	app := newTestApp(App{RepositoryAdmission: testRepositoryAdmission, Out: &out, Err: &out, Repository: func(plansDir string) Repository {
		return fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
	}})

	if err := app.Run(context.Background(), []string{"merge", "--force", "--no-squash", "--no-verify", "--verify-command", "custom verify", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	if !service.options.Force || !service.options.NoSquash || !service.options.NoVerify || service.options.VerifyCommand != "custom verify" {
		t.Fatalf("expected force, no-squash, no-verify, and verify-command options, got %#v", service.options)
	}
}

func TestMergeCommandPassesSignalContextToBatchAndSinglePlan(t *testing.T) {
	for _, mode := range []string{"batch", "single-plan"} {
		t.Run(mode, func(t *testing.T) {
			type signalContextKey struct{}
			stopped := false
			withCLICommandSignalContext(t, func(parent context.Context) (context.Context, context.CancelFunc) {
				return context.WithValue(parent, signalContextKey{}, "signal-context"), func() { stopped = true }
			})
			batch := &fakeCLIMergeBatchRunner{}
			service := &fakeCLIMergeService{}
			stubMergeBatchRunner(t, batch)
			stubMergeServiceRunner(t, service)
			detail := cliMergeDetail(t)
			app := newTestApp(App{RepositoryAdmission: testRepositoryAdmission, Out: io.Discard, Err: io.Discard, Repository: func(string) Repository {
				return fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
			}})
			args := []string{"merge", "plan-a"}
			if mode == "batch" {
				args = []string{"merge", "--all", "--dry-run"}
			}
			if err := app.Run(context.Background(), args); err != nil {
				t.Fatal(err)
			}
			ctx := service.ctx
			if mode == "batch" {
				ctx = batch.ctx
			}
			if ctx == nil || ctx.Value(signalContextKey{}) != "signal-context" {
				t.Fatal("merge runner did not receive the signal-aware context")
			}
			if !stopped {
				t.Fatal("signal handler was not stopped")
			}
		})
	}
}

func TestMergeAllCommandPassesBatchOptionsAndRendersInvariant(t *testing.T) {
	batch := &fakeCLIMergeBatchRunner{result: mergeBatchResult{
		DryRun: true,
		State:  mergepkg.BatchState{ID: "batch-a", Status: mergepkg.BatchStatusPlanned, ChosenOrder: []string{"plan-a", "plan-b"}},
		Candidates: []mergepkg.BatchCandidate{
			{PlanID: "plan-a", Branch: "tao/plan-a", SourceTip: "head-a", ReviewBase: "base", ReviewHead: "head-a"},
			{PlanID: "plan-b", Branch: "tao/plan-b", SourceTip: "head-b", ReviewBase: "base", ReviewHead: "head-b"},
		},
		Deferred: []mergepkg.BatchDeferral{{PlanID: "plan-b", Reason: "verification failed"}},
	}}
	stubMergeBatchRunner(t, batch)
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out, Repository: func(string) Repository { return fakeRepository{} }})

	if err := app.Run(context.Background(), []string{"merge", "--all", "--dry-run", "--verify-command", "make verify"}); err != nil {
		t.Fatal(err)
	}
	if batch.calls != 1 || !batch.options.DryRun || batch.options.VerifyCommand != "make verify" {
		t.Fatalf("batch options = %#v, calls=%d", batch.options, batch.calls)
	}
	for _, want := range []string{"Candidate snapshot:", "plan-a", "Order: plan-a -> plan-b", "Deferred plan-b: verification failed", "Dry run:", "No verification command ran; verification happens once on the staged aggregate in a real run.", "Default branch has not moved."} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected output to contain %q, got %q", want, out.String())
		}
	}
}

func TestMergeBatchResultVerificationAttribution(t *testing.T) {
	tests := []struct {
		name        string
		attribution *mergepkg.BatchVerificationAttribution
		want        string
		notWant     []string
	}{
		{
			name: "attributed",
			attribution: &mergepkg.BatchVerificationAttribution{
				Status: "attributed", PlanID: "plan-b", PassingSHA: "passing-head", FailingSHA: "failing-head", GateRuns: 3,
			},
			want: "Verification: command=make verify passed=false\nVerification attribution:\n- Status: attributed\n- Plan: plan-b\n- Passing prefix: passing-head\n- Failing prefix: failing-head\n- Gate runs: 3\n",
		},
		{
			name:        "baseline failure",
			attribution: &mergepkg.BatchVerificationAttribution{Status: "baseline_failed", FailingSHA: "default-head", GateRuns: 1},
			want:        "Verification attribution:\n- Status: baseline_failed\n- Failing prefix: default-head\n- Gate runs: 1\n",
			notWant:     []string{"- Plan:", "- Passing prefix:"},
		},
		{
			name:        "unattributed",
			attribution: &mergepkg.BatchVerificationAttribution{Status: "unattributed"},
			want:        "Verification attribution:\n- Status: unattributed\n- Gate runs: 0\n",
			notWant:     []string{"- Plan:", "- Passing prefix:", "- Failing prefix:"},
		},
		{
			name:    "legacy absent attribution",
			want:    "Verification: command=make verify passed=false\n",
			notWant: []string{"Verification attribution:"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			result := mergeBatchResult{State: mergepkg.BatchState{
				Verification:            &mergepkg.BatchVerification{Command: "make verify"},
				VerificationAttribution: tt.attribution,
			}}
			if err := renderMergeBatchResult(&out, result); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tt.want) {
				t.Errorf("expected %q in %q", tt.want, out.String())
			}
			for _, notWant := range tt.notWant {
				if strings.Contains(out.String(), notWant) {
					t.Errorf("did not expect %q in %q", notWant, out.String())
				}
			}
		})
	}
}

func TestMergeAllAutoEjectEnablesSameRunEjectAndReland(t *testing.T) {
	reason := "aggregate review not converging on internal/cli/merge.go (plan plan-a)"
	batch := &fakeCLIMergeBatchRunner{result: mergeBatchResult{
		State: mergepkg.BatchState{
			ID: "batch-a", Status: mergepkg.BatchStatusCompleted,
			Ejection: &mergepkg.BatchEjection{PlanID: "plan-a", Reason: reason, Status: "completed"},
		},
		DefaultMoved: true,
	}}
	stubMergeBatchRunner(t, batch)
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out, Repository: func(string) Repository { return fakeRepository{} }})

	if err := app.Run(context.Background(), []string{"merge", "--all", "--auto-eject"}); err != nil {
		t.Fatal(err)
	}
	if batch.calls != 1 || !batch.options.AutoEject {
		t.Fatalf("auto-eject batch options = %#v, calls=%d", batch.options, batch.calls)
	}
	if !strings.Contains(out.String(), "Ejected plan-a: "+reason) {
		t.Fatalf("successful auto-ejection attribution missing from output: %q", out.String())
	}
}

func TestMergeAllRerunTriggeredEjectionRendersAttribution(t *testing.T) {
	reason := "aggregate review not converging on internal/cli/merge.go (plan plan-a)"
	batch := &fakeCLIMergeBatchRunner{result: mergeBatchResult{
		Resumed: true,
		State: mergepkg.BatchState{
			ID: "batch-a", Status: mergepkg.BatchStatusCompleted,
			Ejection: &mergepkg.BatchEjection{PlanID: "plan-a", Reason: reason, Status: "completed"},
		},
		DefaultMoved: true,
	}}
	stubMergeBatchRunner(t, batch)
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out, Repository: func(string) Repository { return fakeRepository{} }})

	if err := app.Run(context.Background(), []string{"merge", "--all"}); err != nil {
		t.Fatal(err)
	}
	if batch.calls != 1 || batch.options.AutoEject {
		t.Fatalf("rerun batch options = %#v, calls=%d", batch.options, batch.calls)
	}
	for _, want := range []string{"Resuming merge batch batch-a", "Ejected plan-a: " + reason} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("successful rerun-triggered ejection output missing %q: %q", want, out.String())
		}
	}
}

func TestMergeAllDefaultStopsWithAttributedNonConvergenceOffer(t *testing.T) {
	reason := "aggregate review not converging on internal/cli/merge.go (plan plan-a)"
	candidates := []mergepkg.BatchCandidate{{PlanID: "plan-a"}, {PlanID: "plan-b"}}
	batch := &fakeCLIMergeBatchRunner{
		result: mergeBatchResult{
			State: mergepkg.BatchState{
				ID: "batch-a", Status: mergepkg.BatchStatusBlocked, BlockedReason: reason,
				Candidates:     candidates,
				NonConvergence: &mergepkg.BatchNonConvergence{Files: []string{"internal/cli/merge.go"}, PlanID: "plan-a", Reason: reason},
			},
			Candidates: candidates,
		},
		err: errors.New(reason),
	}
	stubMergeBatchRunner(t, batch)
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out, Repository: func(string) Repository { return fakeRepository{} }})

	err := app.Run(context.Background(), []string{"merge", "--all"})
	if err == nil || !strings.Contains(err.Error(), "not converging") {
		t.Fatalf("expected non-convergence error, got %v", err)
	}
	if batch.options.AutoEject {
		t.Fatal("default merge unexpectedly enabled auto-eject")
	}
	for _, want := range []string{
		"Aggregate review is not converging:",
		"Plan: plan-a",
		"File: internal/cli/merge.go",
		"Batch remains blocked",
		"Rerun `tao merge --all` to eject plan-a",
		"Use `--auto-eject`",
		"Default branch has not moved.",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected output to contain %q, got %q", want, out.String())
		}
	}
}

func TestMergeAllResumeFailureOffersRestartPreviewIndependentOfDryRun(t *testing.T) {
	resumeErr := &mergepkg.BatchResumeError{
		Drifts:         []mergepkg.BatchDrift{{Scope: "integration branch", Expected: "head-a", Actual: "head-b", Reason: "tip changed"}},
		RestartVerdict: mergepkg.BatchRestartVerdictRestartable,
	}
	var outputs []string
	for _, args := range [][]string{{"merge", "--all"}, {"merge", "--all", "--dry-run"}} {
		batch := &fakeCLIMergeBatchRunner{err: fmt.Errorf("resume merge batch: %w", resumeErr)}
		stubMergeBatchRunner(t, batch)
		var out bytes.Buffer
		app := newTestApp(App{Out: &out, Err: &out, Repository: func(string) Repository { return fakeRepository{} }})

		err := app.Run(context.Background(), args)
		if !errors.Is(err, resumeErr) {
			t.Fatalf("merge error = %v, want original resume error", err)
		}
		for _, want := range []string{
			"integration branch: tip changed",
			`expected "head-a", actual "head-b"`,
			"Restart preview lists only proposed pre-landing removals and stops without changing recovery or discovering fresh candidates.",
			"Next: `tao merge --all --restart --dry-run`",
		} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("resume failure output missing %q: %q", want, out.String())
			}
		}
		outputs = append(outputs, out.String())
	}
	if outputs[0] != outputs[1] {
		t.Fatalf("resume guidance changed with --dry-run:\nwithout: %q\nwith: %q", outputs[0], outputs[1])
	}
}

type emptyRecoveryDiscovery struct{}

func (emptyRecoveryDiscovery) Discover(context.Context) (mergepkg.BatchPreflightResult, error) {
	return mergepkg.BatchPreflightResult{}, nil
}

func TestMergeAllRecoveryGuidancePreviewsStaleBatchRemovals(t *testing.T) {
	testenv.SkipIfShort(t)
	root := initTestGitRepo(t)
	initRunGit(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "base")
	cmd := exec.Command("git", "-C", root, "rev-parse", "HEAD") //nolint:gosec // test-owned repository
	head, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	batches := t.TempDir()
	store := mergepkg.NewBatchStore(batches, filepath.Join(batches, "active.json"))
	state := mergepkg.BatchState{
		Schema: mergepkg.BatchStateSchema, ID: "stale-batch", Status: mergepkg.BatchStatusIntegrating,
		RepoRoot: root, DefaultBranch: "main", DefaultStartSHA: strings.TrimSpace(string(head)),
	}
	if _, err := store.Initialize(state, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	owner, err := mergepkg.NewBatchWorkspace(root, batches, nil)
	if err != nil {
		t.Fatal(err)
	}
	denyAdmission := func(context.Context, repoadmission.Request, func(context.Context) error) error {
		t.Fatal("dry-run requested exclusive repository admission")
		return nil
	}
	owner.RepositoryAdmission = denyAdmission
	coordinator := mergepkg.NewBatchCoordinator(mergepkg.BatchCoordinatorSeams{
		Store: store, Workspace: owner, Discovery: emptyRecoveryDiscovery{}, RepositoryAdmission: denyAdmission,
	})
	stubMergeBatchRunner(t, coordinator)
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out, Repository: func(string) Repository { return fakeRepository{} }})
	if err := app.Run(context.Background(), []string{"merge", "--all", "--dry-run"}); err == nil {
		t.Fatal("missing integration workspace did not refuse resume")
	}
	if !strings.Contains(out.String(), "Next: `tao merge --all --restart --dry-run`") {
		t.Fatalf("restart guidance missing: %s", out.String())
	}
	if err := app.Run(context.Background(), []string{"merge", "--all", "--restart", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if active, err := store.ActiveID(); err != nil || active != state.ID {
		t.Fatalf("restart preview changed active batch: %q, %v", active, err)
	}
	if recovered, err := store.Load(state.ID); err != nil || recovered.ID != state.ID {
		t.Fatalf("restart preview removed recovery: %+v, %v", recovered, err)
	}
	if !strings.Contains(out.String(), "Preview only; no resources removed") {
		t.Fatalf("restart preview disclaimer missing: %s", out.String())
	}
	var resumeErr *mergepkg.BatchResumeError
	if err := app.Run(context.Background(), []string{"merge", "--all", "--dry-run"}); !errors.As(err, &resumeErr) {
		t.Fatalf("restart preview changed resume refusal: %v", err)
	}
}

func TestMergeAllResumeFailureDoesNotOfferUnsafeRestart(t *testing.T) {
	tests := []struct {
		name    string
		verdict mergepkg.BatchRestartVerdict
		reason  string
	}{
		{name: "landed", verdict: mergepkg.BatchRestartVerdictNotRestartable, reason: "batch has landed"},
		{name: "unknown probe result", verdict: mergepkg.BatchRestartVerdictUnknown, reason: "restart probe failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resumeErr := &mergepkg.BatchResumeError{
				Drifts:         []mergepkg.BatchDrift{{Scope: "default branch", Expected: "base-a", Actual: "landed-a", Reason: tt.reason}},
				RestartVerdict: tt.verdict,
			}
			batch := &fakeCLIMergeBatchRunner{err: resumeErr}
			stubMergeBatchRunner(t, batch)
			var out bytes.Buffer
			app := newTestApp(App{Out: &out, Err: &out, Repository: func(string) Repository { return fakeRepository{} }})

			if err := app.Run(context.Background(), []string{"merge", "--all"}); !errors.Is(err, resumeErr) {
				t.Fatalf("merge error = %v, want original resume error", err)
			}
			if !strings.Contains(out.String(), tt.reason) {
				t.Fatalf("drift evidence missing from %q", out.String())
			}
			if strings.Contains(out.String(), "tao merge --all --restart --dry-run") {
				t.Fatalf("unsafe restart was recommended: %q", out.String())
			}
		})
	}
}

func TestMergeBatchResultWarnsAboutOrphanedIntegrations(t *testing.T) {
	t.Parallel()
	result := mergeBatchResult{
		Candidates: []mergepkg.BatchCandidate{{PlanID: "plan-a"}},
		OrphanedIntegrations: []workspace.IntegrationWorkspace{
			{BatchID: "orphan-a", Path: "/integration/orphan-a", Branch: "tao/integration/orphan-a"},
			{BatchID: "orphan-b", Path: "/integration/orphan-b", Branch: "tao/integration/orphan-b", Missing: true},
		},
	}
	var out bytes.Buffer
	if err := renderMergeBatchResult(&out, result); err != nil {
		t.Fatal(err)
	}
	want := "warning: integration worktree /integration/orphan-a (branch tao/integration/orphan-a) is not referenced by any active merge batch; inspect with tao cleanup --dry-run\n" +
		"warning: branch tao/integration/orphan-b has no worktree and is not referenced by any active merge batch; inspect with tao cleanup --dry-run\n" +
		"Candidate snapshot:\n"
	if !strings.HasPrefix(out.String(), want) {
		t.Fatalf("expected warnings before candidates:\n%s\ngot:\n%s", want, out.String())
	}
}

func TestMergeBatchResultRendersIntegratedSkips(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("dryRun=%t", dryRun), func(t *testing.T) {
			var out bytes.Buffer
			result := mergeBatchResult{
				DryRun:     dryRun,
				Candidates: []mergepkg.BatchCandidate{{PlanID: "clean"}},
				Integrated: []mergepkg.BatchIntegratedSkip{{PlanID: "landed", Reason: "already integrated; run tao merge landed to record completion"}},
			}
			if err := renderMergeBatchResult(&out, result); err != nil {
				t.Fatal(err)
			}
			want := "Already integrated landed: already integrated; run tao merge landed to record completion\n"
			if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "Blocked [") {
				t.Fatalf("unexpected rendering: %s", out.String())
			}
		})
	}
}

func TestMergeBatchResultCharacterizesBlockersNewBatchAndOrdinaryResume(t *testing.T) {
	candidate := mergepkg.BatchCandidate{PlanID: "plan-a", Branch: "tao/plan-a", SourceTip: "head-a", ReviewBase: "base", ReviewHead: "head-a"}
	tests := []struct {
		name    string
		result  mergeBatchResult
		want    []string
		notWant []string
	}{
		{
			name: "preflight blockers remain renderable with the candidate snapshot",
			result: mergeBatchResult{
				Candidates: []mergepkg.BatchCandidate{candidate},
				Blockers:   []mergepkg.BatchBlocker{{PlanID: "plan-a", Stage: "preflight", Reason: "review head is stale"}},
			},
			want: []string{"Candidate snapshot:", "Blocked [preflight] plan-a: review head is stale", "Default branch has not moved."},
		},
		{
			name: "new batch",
			result: mergeBatchResult{
				State:      mergepkg.BatchState{ID: "batch-new", Status: mergepkg.BatchStatusReviewing, ChosenOrder: []string{"plan-a"}},
				Candidates: []mergepkg.BatchCandidate{candidate},
			},
			want:    []string{"Candidate snapshot:", "Order: plan-a", "Default branch has not moved."},
			notWant: []string{"Resuming merge batch"},
		},
		{
			name: "ordinary resume",
			result: mergeBatchResult{
				State:      mergepkg.BatchState{ID: "batch-active", Status: mergepkg.BatchStatusIntegrating, ChosenOrder: []string{"plan-a"}},
				Candidates: []mergepkg.BatchCandidate{candidate}, Resumed: true,
			},
			want: []string{"Resuming merge batch batch-active from integrating", "Candidate snapshot:", "Order: plan-a", "Default branch has not moved."},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := renderMergeBatchResult(&out, tt.result); err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("expected %q in %q", want, out.String())
				}
			}
			for _, notWant := range tt.notWant {
				if strings.Contains(out.String(), notWant) {
					t.Fatalf("did not expect %q in %q", notWant, out.String())
				}
			}
		})
	}
}

func TestMergeAllDoesNotOfferUnavailableOperatorEjection(t *testing.T) {
	tests := []struct {
		name  string
		state mergepkg.BatchState
	}{
		{
			name: "only candidate",
			state: mergepkg.BatchState{
				ID: "batch-one", Status: mergepkg.BatchStatusBlocked,
				Candidates:     []mergepkg.BatchCandidate{{PlanID: "plan-a"}},
				NonConvergence: &mergepkg.BatchNonConvergence{PlanID: "plan-a", Reason: "not converging"},
			},
		},
		{
			name: "prior ejection",
			state: mergepkg.BatchState{
				ID: "batch-ejected", Status: mergepkg.BatchStatusBlocked,
				Candidates:     []mergepkg.BatchCandidate{{PlanID: "plan-a"}, {PlanID: "plan-b"}, {PlanID: "plan-c"}},
				NonConvergence: &mergepkg.BatchNonConvergence{PlanID: "plan-b", Reason: "still not converging"},
				Ejection:       &mergepkg.BatchEjection{PlanID: "plan-a", Status: "completed"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := renderMergeBatchResult(&out, mergeBatchResult{Resumed: true, State: tt.state, Candidates: tt.state.Candidates}); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "Rerun `tao merge --all` to eject") || strings.Contains(out.String(), "Use `--auto-eject`") {
				t.Fatalf("unavailable ejection was advertised: %q", out.String())
			}
			if !strings.Contains(out.String(), "not eligible for operator ejection") || !strings.Contains(out.String(), "review the findings manually") {
				t.Fatalf("manual-only guidance missing: %q", out.String())
			}
		})
	}
}

func TestMergeAllFlagCompatibilityAndPositionals(t *testing.T) {
	app := newTestApp(App{Out: io.Discard, Err: io.Discard, Repository: func(string) Repository { return fakeRepository{} }})
	for _, args := range [][]string{
		{"merge", "--all", "plan-a"},
		{"merge", "--dry-run", "plan-a"},
		{"merge", "--auto-eject", "plan-a"},
		{"merge", "--restart", "--force", "plan-a"},
		{"merge", "--all", "--force"},
		{"merge", "--all", "--auto-eject", "--force"},
		{"merge", "--all", "--record-only"},
		{"merge", "--all", "--no-squash"},
		{"merge", "--all", "--no-verify"},
	} {
		if err := app.Run(context.Background(), args); err == nil {
			t.Fatalf("expected %v to fail", args)
		}
	}
}

func TestMergeAllResumeRendersLandedSettlementRecovery(t *testing.T) {
	batch := &fakeCLIMergeBatchRunner{result: mergeBatchResult{
		Resumed:      true,
		DefaultMoved: true,
		State: mergepkg.BatchState{
			ID: "batch-a", Status: mergepkg.BatchStatusCompleted,
			Settlement: []mergepkg.BatchSettlement{
				{PlanID: "plan-a", MergeEvidenceRecorded: true, Completed: true, WorkspaceCleaned: true, BranchCleaned: true},
				{PlanID: "plan-b", MergeEvidenceRecorded: true, Completed: true, RequiresAttention: true, Error: "worktree is dirty"},
			},
		},
		Candidates: []mergepkg.BatchCandidate{{PlanID: "plan-a"}, {PlanID: "plan-b"}},
	}}
	stubMergeBatchRunner(t, batch)
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out, Repository: func(string) Repository { return fakeRepository{} }})
	if err := app.Run(context.Background(), []string{"merge", "--all"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Resuming merge batch batch-a from completed", "Settlement plan-a: cleaned", "Settlement plan-b: requires attention: worktree is dirty", "Merge batch settlement completed", "Default branch moved"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q in %q", want, out.String())
		}
	}
}

func TestMergeAllZeroCandidatesIsSuccessfulNoOp(t *testing.T) {
	batch := &fakeCLIMergeBatchRunner{}
	stubMergeBatchRunner(t, batch)
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out, Repository: func(string) Repository { return fakeRepository{} }})
	if err := app.Run(context.Background(), []string{"merge", "--all"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no reviewed and approved plans; nothing to do") || !strings.Contains(out.String(), "Default branch has not moved") {
		t.Fatalf("unexpected no-op output %q", out.String())
	}
}

func TestMergeCommandHelpDocumentsVerifyCommand(t *testing.T) {
	var out bytes.Buffer
	app := newTestApp(App{Out: &out, Err: &out})

	if err := app.Run(context.Background(), []string{"merge", "--help"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--all", "--dry-run", "an interrupted dry run removes its disposable integration worktree before exiting", "preview batch candidates and order without durable changes or verification", "verifies the staged aggregate once", "attributes an aggregate verification failure to one candidate", "--restart", "--auto-eject", "eject-and-reland", "--verify-command", "override the post-merge build/test verification command", "one automatic resolver attempt", "independent fresh-session review", "--force cannot bypass these safety and review gates", "--no-verify skips only command verification", "--no-squash rebase conflicts remain manual", "bounded agent resolution", "aggregate approval before one fast-forward", "For one plan, --restart safely discards only an eligible stale pre-landing merge intent", "--all --restart discards only pre-landing batch recovery", "Batch mode rejects --force, --record-only, --no-squash, and --no-verify", "single-plan only", "Usage:\n  tao merge (m) [--model NAME] [--effort NAME] [--force [--via LABEL]] [--record-only] [--no-squash] [--no-verify] [--verify-command CMD]", "merge (m) --restart <plan-id-or-slug-or-path>", "merge (m) --all [--model NAME] [--effort NAME] [--dry-run] [--restart] [--auto-eject] [--verify-command CMD]"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected help to contain %q, got %q", want, out.String())
		}
	}
}

type fakeCLIMergeBatchRunner struct {
	ctx     context.Context
	result  mergeBatchResult
	err     error
	calls   int
	options mergeBatchOptions
}

func (f *fakeCLIMergeBatchRunner) Run(ctx context.Context, options mergeBatchOptions) (mergeBatchResult, error) {
	f.ctx = ctx
	f.calls++
	f.options = options
	return f.result, f.err
}

func stubMergeBatchRunner(t *testing.T, runner mergeBatchRunner) {
	t.Helper()
	original := newMergeBatchRunner
	newMergeBatchRunner = func(context.Context, App, mergepkg.BatchPlanRepository, string, ...string) (mergeBatchRunner, error) {
		return runner, nil
	}
	t.Cleanup(func() { newMergeBatchRunner = original })
}

type fakeCLIMergeService struct {
	onMerge       func()
	ctx           context.Context
	err           error
	calls         int
	detail        *plan.PlanDetail
	options       mergepkg.Options
	restartResult mergepkg.SingleMergeRestartResult
	restartErr    error
	restartCalls  int
	restartDir    string
}

func (f *fakeCLIMergeService) Merge(ctx context.Context, detail *plan.PlanDetail, options mergepkg.Options, _ runpkg.PhaseReporter) error {
	if f.onMerge != nil {
		f.onMerge()
	}
	f.ctx = ctx
	f.calls++
	f.detail = detail
	f.options = options
	return f.err
}

func (f *fakeCLIMergeService) RestartSingleMerge(_ context.Context, planDir string) (mergepkg.SingleMergeRestartResult, error) {
	f.restartCalls++
	f.restartDir = planDir
	return f.restartResult, f.restartErr
}

func stubMergeServiceRunner(t *testing.T, service mergeServiceRunner) {
	t.Helper()
	original := newMergeServiceRunner
	newMergeServiceRunner = func(_ context.Context, a App, detail *plan.PlanDetail, _ string, _ ...string) (mergeServiceRunner, error) {
		return service, nil
	}
	t.Cleanup(func() { newMergeServiceRunner = original })
}

func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	value, ok := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if ok {
			if err := os.Setenv(key, value); err != nil {
				t.Fatal(err)
			}
			return
		}
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	})
}

func cliMergeDetail(t *testing.T) *plan.PlanDetail {
	t.Helper()
	repoRoot := t.TempDir()
	planDir := t.TempDir()
	return &plan.PlanDetail{
		Dir: planDir,
		State: plan.State{
			Status: plan.StatusCompleted,
			Repo:   plan.Repo{Name: "tao", Root: repoRoot, Branch: "main"},
			Plan: plan.PlanState{
				ID:              "plan-a",
				Title:           "Plan A",
				CompletedSlices: []string{"001-a"},
				Review: &plan.PlanReview{
					Status: plan.ReviewStatusCompleted, Verdict: plan.ReviewVerdictApprove, Base: "base123", Head: "head123",
					CommitMessage: &plan.ReviewCommitMessage{Subject: "feat(merge): use approved review message", Body: "What:\nCreate the reviewed squash.\n\nWhy:\nAvoid another model session."},
				},
			},
			Workspace: &plan.Workspace{Strategy: plan.WorkspaceStrategyWorktree, Root: repoRoot, Path: repoRoot + "/.tao/workspaces/plan-a", Branch: "tao/plan-a", BaseBranch: "main"},
		},
		Slices: plan.SlicesFile{PlanID: "plan-a", Slices: []plan.Slice{{ID: "001-a", Status: plan.StatusCompleted}}},
	}
}

type cliMergeStagedDiffError struct{}

func (cliMergeStagedDiffError) Error() string { return "staged changes" }
func (cliMergeStagedDiffError) ExitCode() int { return 1 }

func newCLIMergeGitRunner(t *testing.T, repoRoot string) CommandRunner {
	t.Helper()
	var revParseMainCalls int
	return func(ctx context.Context, cwd string, name string, args []string, stdout io.Writer, stderr io.Writer) error {
		_ = ctx
		_ = stderr
		if cwd != "" {
			t.Fatalf("git cwd = %q, want empty cwd with git -C", cwd)
		}
		if name != "git" {
			t.Fatalf("unexpected command %q %v", name, args)
		}
		if len(args) < 3 || args[0] != "-C" {
			t.Fatalf("unexpected git args %#v", args)
		}
		dir := args[1]
		command := strings.Join(args[2:], " ")
		// The pre-merge gate also checks the isolated plan worktree's cleanliness
		// through a worktree-bound git client (git -C <worktree> status). Accept
		// that probe and report a clean worktree.
		if dir == repoRoot+"/.tao/workspaces/plan-a" {
			if command != "status --porcelain --no-renames -z" {
				t.Fatalf("unexpected plan-worktree git command %q", command)
			}
			return nil
		}
		if dir != repoRoot {
			t.Fatalf("unexpected git args %#v, want -C %q or the plan worktree", args, repoRoot)
		}
		switch command {
		case "status --porcelain --no-renames -z", "status --porcelain=v1 -z --untracked-files=all":
			return nil
		case "symbolic-ref --quiet --short refs/remotes/origin/HEAD":
			_, _ = io.WriteString(stdout, "origin/main\n")
			return nil
		case "merge-base main tao/plan-a", "merge-base pre123 head123":
			_, _ = io.WriteString(stdout, "base123\n")
			return nil
		case "merge-base --is-ancestor tao/plan-a main", "merge-base --is-ancestor head123 main":
			return errors.New("not ancestor")
		// External-merge detection resolves the live plan branch tip and each
		// recorded head snapshot to discard snapshots the branch moved past.
		case "rev-parse tao/plan-a", "rev-parse head123":
			_, _ = io.WriteString(stdout, "head123\n")
			return nil
		case "diff --cached --quiet":
			return cliMergeStagedDiffError{}
		case "rev-parse HEAD":
			_, _ = io.WriteString(stdout, "merged123\n")
			return nil
		case "rev-parse main":
			revParseMainCalls++
			if revParseMainCalls <= 2 {
				_, _ = io.WriteString(stdout, "pre123\n")
			} else {
				_, _ = io.WriteString(stdout, "merged123\n")
			}
			return nil
		case "merge-base --is-ancestor main tao/plan-a", "checkout main", "merge --squash tao/plan-a", "reset --hard pre123", "clean -fd":
			return nil
		default:
			if strings.HasPrefix(command, "commit -m feat(merge): use approved review message\n\nWhat:\nCreate the reviewed squash.\n\nWhy:\nAvoid another model session.\n\nTao-Plan: plan-a\nTao-Source-Head: head123") {
				return nil
			}
			t.Fatalf("unexpected git command %q", command)
			return nil
		}
	}
}

func TestMergeCommandRejectsInvalidViaBeforeDependencies(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "without force", args: []string{"merge", "--via", "orchestrator", "plan-a"}, want: "--via requires --force"},
		{name: "with all", args: []string{"merge", "--all", "--via", "orchestrator"}, want: "--all cannot be combined with --via"},
		{name: "oversized", args: []string{"merge", "--force", "--via", strings.Repeat("x", 129), "plan-a"}, want: "--via:"},
		{name: "control character", args: []string{"merge", "--force", "--via", "bad\nlabel", "plan-a"}, want: "--via:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			constructed := false
			original := newMergeServiceRunner
			newMergeServiceRunner = func(context.Context, App, *plan.PlanDetail, string, ...string) (mergeServiceRunner, error) {
				constructed = true
				return &fakeCLIMergeService{}, nil
			}
			t.Cleanup(func() { newMergeServiceRunner = original })
			var out bytes.Buffer
			app := newTestApp(App{RepositoryAdmission: testRepositoryAdmission, Out: &out, Err: &out, Repository: func(string) Repository {
				return fakeRepository{}
			}})
			err := app.Run(context.Background(), tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("merge error = %v, want %q", err, tc.want)
			}
			if constructed {
				t.Fatal("invalid --via constructed the merge service")
			}
		})
	}
}

func TestMergeCommandPassesViaWithForce(t *testing.T) {
	detail := cliMergeDetail(t)
	service := &fakeCLIMergeService{}
	stubMergeServiceRunner(t, service)
	var out bytes.Buffer
	app := newTestApp(App{RepositoryAdmission: testRepositoryAdmission, Out: &out, Err: &out, Repository: func(plansDir string) Repository {
		return fakeRepository{details: map[string]*plan.PlanDetail{"plan-a": detail}}
	}})
	const label = "claude-code-workflow wf_43dba409-ce8"
	if err := app.Run(context.Background(), []string{"merge", "--force", "--via", " " + label + " ", "plan-a"}); err != nil {
		t.Fatal(err)
	}
	if !service.options.Force || service.options.Via != label {
		t.Fatalf("expected force with trimmed via %q, got %#v", label, service.options)
	}
}
