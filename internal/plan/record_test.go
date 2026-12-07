package plan

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/iamseth/tao/internal/testenv"
)

func TestRecordMergedExternalAuthorization(t *testing.T) {
	for _, mode := range []string{"ancestry", "missing", "stale-head", "stale-contract", "empty-head", "default"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			detail := startSliceDetail(dir)
			detail.State.Workspace = &Workspace{HeadSHA: "head123"}
			detail.State.Plan.Review = &PlanReview{Status: ReviewStatusCompleted, Verdict: ReviewVerdictComment, Head: "head123"}
			contract := &FinalVerificationContract{Revision: 1, Command: "true", CWD: ".", Purpose: "test", Coverage: []string{"test"}, Provenance: "owner"}
			detail.State.Plan.FinalVerificationContract = contract
			digest, err := contract.Digest()
			if err != nil {
				t.Fatal(err)
			}
			detail.State.Plan.FinalVerification = &FinalVerification{Result: "passed", ContractDigest: digest, HeadSHA: "head123"}
			switch mode {
			case "missing":
				detail.State.Plan.FinalVerification = nil
			case "stale-head":
				detail.State.Plan.FinalVerification.HeadSHA = "old"
			case "stale-contract":
				detail.State.Plan.FinalVerification.ContractDigest = "old"
			case "empty-head":
				detail.State.Workspace.HeadSHA = ""
			}
			record := testRecord(dir, detail)
			if mode == "default" {
				err = record.RecordMerged("tao/plan-a", "merged123", time.Now())
			} else {
				err = record.RecordMerged("tao/plan-a", "merged123", time.Now(), RecordMergedOptions{AncestryProven: true})
			}
			if mode == "ancestry" {
				if err != nil {
					t.Fatal(err)
				}
				if !PlanIsMerged(detail.Events) {
					t.Fatal("missing plan_merged evidence")
				}
				return
			}
			want := "final verification required"
			if mode == "default" {
				want = "fresh approval required"
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("RecordMerged() = %v, want %s", err, want)
			}
			if PlanIsMerged(detail.Events) {
				t.Fatal("refusal recorded plan_merged")
			}
		})
	}
}

func TestSingleMergeReviewRequiredFilesValidation(t *testing.T) {
	t.Parallel()
	paths := make([]string, 17)
	for i := range paths {
		paths[i] = "a.go"
	}
	for _, test := range []struct {
		name    string
		paths   []string
		invalid bool
	}{
		{"absent", nil, false},
		{"at bounds", []string{strings.Repeat("界", 512)}, false},
		{"at count", paths[:16], false},
		{"over count", paths, true},
		{"over runes", []string{strings.Repeat("界", 513)}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			now := time.Now().UTC()
			intent := SingleMergeCommitIntent{DefaultParent: strings.Repeat("a", 40)}
			resolution := SingleMergeResolution{IntegrationHead: strings.Repeat("b", 40), CommittedAt: now}
			resolution.Review = &SingleMergeResolutionReview{Status: ReviewStatusCompleted, Verdict: ReviewVerdictComment, Summary: "review", FindingsCount: 1, Findings: []ReviewFinding{{RequiredFiles: test.paths}}, Base: intent.DefaultParent, Head: resolution.IntegrationHead, Agent: "test", ReviewedAt: now}
			err := validateSingleMergeResolutionReview(intent, resolution)
			if test.invalid {
				if err == nil || !strings.Contains(err.Error(), "finding 0") || !strings.Contains(err.Error(), "required_files") {
					t.Fatalf("error = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPlanRecordClearSingleMergeIntentReplaysInterruptedJournalIdempotently(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	for _, operation := range []string{"state", "remove"} {
		t.Run(operation, func(t *testing.T) {
			root := t.TempDir()
			writeMinimalPlan(t, root, "merge-intent", "Merge Intent")
			planDir := filepath.Join(root, "merge-intent")
			repo := NewFileRepository(root)
			detail, err := repo.GetPlan(context.Background(), "merge-intent")
			if err != nil {
				t.Fatal(err)
			}
			intent := SingleMergeCommitIntent{
				Message: "fix(merge): retain exact recovery\n\nWhat:\nClear stale state.\n\nWhy:\nResume safely.",
				PlanID:  "merge-intent", SourceHead: "source123", DefaultBranch: "main", DefaultParent: "base123",
				CreatedAt: time.Date(2026, 9, 4, 21, 0, 0, 0, time.UTC),
			}
			initial, err := NewPlanRecord(planDir, detail)
			if err != nil {
				t.Fatal(err)
			}
			if err := initial.RecordSingleMergeCommitIntent(intent); err != nil {
				t.Fatal(err)
			}
			detail, err = repo.GetPlan(context.Background(), "merge-intent")
			if err != nil {
				t.Fatal(err)
			}
			ioStore := &failingMutationJournalIO{delegate: fileMutationJournalIO{}, failOperation: operation}
			store := journalArtifactMutationStore{fileArtifactStore: fileArtifactStore{}, journalIO: ioStore}
			record, err := newPlanRecord(store, planDir, detail)
			if err != nil {
				t.Fatal(err)
			}

			err = record.ClearSingleMergeCommitIntent(intent)
			if err == nil || !strings.Contains(err.Error(), "injected "+operation+" failure") {
				t.Fatalf("clear error = %v, want injected %s failure", err, operation)
			}
			if detail.State.Plan.MergeCommitIntent == nil {
				t.Fatal("failed clear published an uncommitted in-memory mutation")
			}
			if _, err := os.Stat(filepath.Join(planDir, mutationJournalFile)); err != nil {
				t.Fatalf("interrupted clear did not retain mutation journal: %v", err)
			}

			// A retry through the stale record settles the exact journal first,
			// then observes that the requested clear is already complete.
			if err := record.ClearSingleMergeCommitIntent(intent); err != nil {
				t.Fatalf("resume interrupted clear: %v", err)
			}
			if detail.State.Plan.MergeCommitIntent != nil {
				t.Fatalf("resumed clear retained intent: %#v", detail.State.Plan.MergeCommitIntent)
			}
			reloaded, err := repo.GetPlan(context.Background(), "merge-intent")
			if err != nil {
				t.Fatal(err)
			}
			if reloaded.State.Plan.MergeCommitIntent != nil {
				t.Fatalf("persisted resumed clear retained intent: %#v", reloaded.State.Plan.MergeCommitIntent)
			}
			if _, err := os.Stat(filepath.Join(planDir, mutationJournalFile)); !os.IsNotExist(err) {
				t.Fatalf("resumed clear retained mutation journal: %v", err)
			}
		})
	}
}

func TestRestartBlockedSliceSupersedesExactBoundaryWithDurableEvidence(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	started := time.Date(2026, 8, 27, 1, 0, 0, 0, time.UTC)
	boundary := SliceExecutionStart{Branch: "feature/plan-a", Head: "old-head", CommitPolicy: "slice", WorkspaceStrategy: WorkspaceStrategyWorktree}
	if err := record.StartSlice("001-a", SliceStartRequest{ExecutionRoot: "/worktrees/plan-a", Run: &SliceRunStart{CommitPolicy: "slice"}, Boundary: &boundary, StartedAt: started}); err != nil {
		t.Fatal(err)
	}
	if err := record.BlockSlice("001-a", "waiting for dependency", started.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	restarted := started.Add(2 * time.Minute)
	if err := record.RestartBlockedSlice(BlockedSliceRestartRequest{
		SliceID: "001-a", PriorRoot: "/worktrees/plan-a", PriorBoundary: boundary,
		BaselineBranch: "main", BaselineHead: "new-head", Reason: "dependency landed", RestartedAt: restarted,
	}); err != nil {
		t.Fatal(err)
	}

	files, err := loadPlanFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	reloaded := &PlanDetail{Dir: dir, State: files.state, Slices: files.slices, Events: files.events}
	slice := reloaded.Slices.Slices[0]
	if reloaded.State.Status != StatusInProgress || reloaded.State.Plan.CurrentSlice != nil || slice.Status != StatusPending || slice.ExecutionRoot != "" || slice.ExecutionStart != nil || slice.BlockerNote != "" {
		t.Fatalf("restart lifecycle = state:%#v slice:%#v", reloaded.State, slice)
	}
	var event *Event
	for i := range reloaded.Events {
		if reloaded.Events[i].Type == EventTypeSliceRestarted {
			event = &reloaded.Events[i]
		}
	}
	if event == nil || event.PriorRoot != "/worktrees/plan-a" || event.PriorBranch != boundary.Branch || event.PriorHead != boundary.Head || event.BaselineBranch != "main" || event.BaselineHead != "new-head" || event.Reason != "dependency landed" {
		t.Fatalf("restart event = %#v", event)
	}
	if event.Actor != "operator" || event.Trigger != "run_restart" || event.AttributionVersion != 1 {
		t.Fatalf("restart attribution = %#v", event)
	}
	before := reloaded
	staleRecord := testRecord(dir, before)
	if err := staleRecord.RestartBlockedSlice(BlockedSliceRestartRequest{SliceID: "001-a", PriorRoot: "/worktrees/plan-a", PriorBoundary: boundary, BaselineBranch: "main", BaselineHead: "other", RestartedAt: restarted}); err == nil {
		t.Fatal("expected retry against superseded boundary to fail")
	}
}

func TestRestartAttributionPreservesLegacySemanticMatchingAndExactReplay(t *testing.T) {
	legacy := Event{Type: EventTypeSliceRestarted, PlanID: "plan-a", SliceID: "001-a", PriorHead: "old", BaselineHead: "new"}
	attributed := WithInterventionAttribution(legacy, "operator", "run_restart")
	for _, event := range []Event{legacy, attributed} {
		if !eventsWereRecorded([]Event{event}, []Event{event}) {
			t.Fatal("exact replay failed")
		}
		if !semanticEventsWereRecorded([]Event{event}, []Event{attributed}) {
			t.Fatal("diagnostics changed semantic matching")
		}
		changed := attributed
		changed.BaselineHead = "other"
		if semanticEventsWereRecorded([]Event{event}, []Event{changed}) {
			t.Fatal("attribution weakened boundary matching")
		}
	}
	if eventsWereRecorded([]Event{legacy}, []Event{attributed}) {
		t.Fatal("exact replay must not backfill legacy attribution")
	}
	if legacy.Actor != "" || legacy.Trigger != "" || legacy.AttributionVersion != 0 {
		t.Fatal("legacy event changed")
	}
}

func TestRestartBlockedSliceSettlesJournalOnExactRetry(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	writeStartSliceArtifacts(t, dir, detail)
	boundary := SliceExecutionStart{Branch: "feature/plan-a", Head: "old-head", CommitPolicy: "slice", WorkspaceStrategy: WorkspaceStrategyWorktree}
	started := time.Date(2026, 8, 27, 2, 0, 0, 0, time.UTC)
	setup := testRecord(dir, detail)
	if err := setup.StartSlice("001-a", SliceStartRequest{ExecutionRoot: "/worktrees/plan-a", Run: &SliceRunStart{CommitPolicy: "slice"}, Boundary: &boundary, StartedAt: started}); err != nil {
		t.Fatal(err)
	}
	if err := setup.BlockSlice("001-a", "dependency", started.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	original := clonePlanDetail(detail)
	ioStore := &failingMutationJournalIO{delegate: fileMutationJournalIO{}, failOperation: "state"}
	store := journalArtifactMutationStore{fileArtifactStore: fileArtifactStore{}, journalIO: ioStore}
	record, err := newPlanRecord(store, dir, detail)
	if err != nil {
		t.Fatal(err)
	}
	request := BlockedSliceRestartRequest{SliceID: "001-a", PriorRoot: "/worktrees/plan-a", PriorBoundary: boundary, BaselineBranch: "main", BaselineHead: "new-head", RestartedAt: started.Add(2 * time.Minute)}
	if err := record.RestartBlockedSlice(request); err == nil || !strings.Contains(err.Error(), "injected state failure") {
		t.Fatalf("restart error = %v, want injected failure", err)
	}
	if !reflect.DeepEqual(detail, original) {
		t.Fatal("failed restart published its postimage")
	}
	ioStore.failOperation = ""
	if err := record.RestartBlockedSlice(request); err != nil {
		t.Fatalf("settle exact restart retry: %v", err)
	}
	if detail.State.Plan.CurrentSlice != nil || detail.Slices.Slices[0].ExecutionStart != nil {
		t.Fatalf("settled restart = state:%#v slice:%#v", detail.State, detail.Slices.Slices[0])
	}
	count := 0
	for _, event := range detail.Events {
		if event.Type == EventTypeSliceRestarted {
			if event.Actor != "operator" || event.Trigger != "run_restart" || event.AttributionVersion != 1 {
				t.Fatalf("replayed attribution = %#v", event)
			}
			count++
		}
	}
	if count != 1 {
		t.Fatalf("restart events = %d, want 1", count)
	}
}

func TestRecordWorkspacePreparationTransitionsPreserveAndClearDependencyEvidence(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	intent := WorkspaceRebaseIntent{
		Branch: "tao/plan-a", BaseBranch: "main", OldHeadSHA: "abc1234", OldBaseSHA: "def1234",
		NewBaseSHA: "fed1234", CommitSeriesFingerprint: "v1:series", CreatedAt: time.Date(2026, 8, 25, 8, 0, 0, 0, time.UTC),
	}
	detail.State.Workspace = &Workspace{
		DependencyFailure: "old failure", DependencyFingerprint: "successful-lockfile", RebaseIntent: &intent,
	}
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	createdAt := time.Date(2026, 8, 25, 9, 0, 0, 0, time.FixedZone("test", 2*60*60))

	if err := record.RecordWorkspacePreparing(WorkspacePreparingRequest{
		Strategy: WorkspaceStrategyWorktree, Root: "/worktrees", Path: "/worktrees/plan-a", Branch: "tao/plan-a",
		BaseBranch: "main", BaseSHA: "def1234", BaseCurrentSHA: "def1234", BaseStatus: WorkspaceBaseStatusCurrent,
		HeadSHA: "abc1234", RefreshStatus: WorkspaceRefreshStatusNotNeeded, RebaseStatus: WorkspaceRebaseStatusNotNeeded,
		Created: true, RecordedAt: createdAt,
	}); err != nil {
		t.Fatal(err)
	}
	workspace := detail.State.Workspace
	if workspace.LifecycleStatus != WorkspaceStatusPreparing || workspace.Path != "/worktrees/plan-a" || workspace.HeadSHA != "abc1234" {
		t.Fatalf("preparing workspace = %#v", workspace)
	}
	if workspace.DependencyFailure != "old failure" || workspace.DependencyFingerprint != "successful-lockfile" || workspace.RebaseIntent == nil || *workspace.RebaseIntent != intent {
		t.Fatalf("preparing mutation replaced unrelated evidence: %#v", workspace)
	}
	if workspace.Timing.CreatedAt == nil || !workspace.Timing.CreatedAt.Equal(createdAt.UTC()) || workspace.Timing.LastActivityAt == nil || !workspace.Timing.LastActivityAt.Equal(createdAt.UTC()) {
		t.Fatalf("preparing timing = %#v", workspace.Timing)
	}

	startedAt := createdAt.Add(time.Minute).UTC()
	completedAt := startedAt.Add(time.Minute)
	if err := record.RecordWorkspaceDependencyFailure(WorkspaceDependencyFailureRequest{
		Status: DependencyPreparationStatusFailed, Command: "npm ci", StartedAt: &startedAt, CompletedAt: &completedAt, Failure: "registry unavailable",
	}); err != nil {
		t.Fatal(err)
	}
	workspace = detail.State.Workspace
	if workspace.LifecycleStatus != WorkspaceStatusFailed || workspace.DependencyFailure != "registry unavailable" || workspace.DependencyFingerprint != "successful-lockfile" {
		t.Fatalf("failed workspace = %#v", workspace)
	}

	readyAt := completedAt.Add(time.Minute)
	if err := record.RecordWorkspaceReady(WorkspaceReadyRequest{
		DependencyStatus: DependencyPreparationStatusFailed, DependencyCommand: "npm ci", DependencyStartedAt: &startedAt,
		DependencyCompletedAt: &completedAt, DependencyFailure: "registry unavailable", PreparedAt: readyAt,
	}); err != nil {
		t.Fatal(err)
	}
	workspace = detail.State.Workspace
	if workspace.LifecycleStatus != WorkspaceStatusReady || workspace.DependencyFailure != "registry unavailable" || workspace.DependencyFingerprint != "successful-lockfile" {
		t.Fatalf("reused-failure ready workspace = %#v", workspace)
	}

	successAt := readyAt.Add(time.Minute)
	if err := record.RecordWorkspaceReady(WorkspaceReadyRequest{
		DependencyStatus: DependencyPreparationStatusReady, DependencyCommand: "npm ci", DependencyStartedAt: &startedAt,
		DependencyCompletedAt: &completedAt, ClearDependencyFailure: true, ClearDependencyFingerprint: true, PreparedAt: successAt,
	}); err != nil {
		t.Fatal(err)
	}
	workspace = detail.State.Workspace
	if workspace.DependencyFailure != "" || workspace.DependencyFingerprint != "" || workspace.LifecycleStatus != WorkspaceStatusReady {
		t.Fatalf("successful ready workspace = %#v", workspace)
	}
	if workspace.RebaseIntent == nil || *workspace.RebaseIntent != intent {
		t.Fatalf("workspace rebase intent changed: %#v", workspace.RebaseIntent)
	}
	persisted := readStateFile(t, dir)
	if persisted.Workspace == nil || persisted.Workspace.DependencyFailure != "" || persisted.Workspace.DependencyFingerprint != "" {
		t.Fatalf("persisted successful ready workspace = %#v", persisted.Workspace)
	}
}

func TestRecordWorkspacePreparingRefreshesStaleDisjointWriter(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	initial := startSliceDetail(dir)
	writeStartSliceArtifacts(t, dir, initial)
	files, err := loadPlanFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	stale := detailFromFiles(files)
	lifecycleRecord := testRecord(dir, detailFromFiles(files))
	startedAt := time.Date(2026, 8, 25, 10, 0, 0, 0, time.UTC)
	if err := lifecycleRecord.StartSlice("001-a", SliceStartRequest{StartedAt: startedAt}); err != nil {
		t.Fatal(err)
	}

	workspaceRecord := testRecord(dir, stale)
	if err := workspaceRecord.RecordWorkspacePreparing(WorkspacePreparingRequest{
		Strategy: WorkspaceStrategyWorktree, Path: "/worktrees/plan-a", Branch: "tao/plan-a", RecordedAt: startedAt.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	persisted := readStateFile(t, dir)
	if persisted.Status != StatusInProgress || persisted.Plan.CurrentSlice == nil || *persisted.Plan.CurrentSlice != "001-a" {
		t.Fatalf("workspace writer erased concurrent lifecycle state: %#v", persisted.Plan)
	}
	if persisted.Workspace == nil || persisted.Workspace.Path != "/worktrees/plan-a" || persisted.Workspace.LifecycleStatus != WorkspaceStatusPreparing {
		t.Fatalf("workspace mutation was not persisted: %#v", persisted.Workspace)
	}
	if stale.State.Status != StatusInProgress || stale.Slices.Slices[0].Status != StatusInProgress {
		t.Fatalf("workspace record did not publish refreshed settled detail: state=%#v slices=%#v", stale.State, stale.Slices)
	}
}

func TestRecordWorkspaceReadyRetryRecoversJournalWithoutPublishingFailedPostimage(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	detail.State.Workspace = &Workspace{
		Strategy: WorkspaceStrategyWorktree, LifecycleStatus: WorkspaceStatusPreparing,
		DependencyFailure: "install failed", DependencyFingerprint: "old-lockfile",
	}
	writeStartSliceArtifacts(t, dir, detail)
	original := clonePlanDetail(detail)
	ioStore := &failingMutationJournalIO{delegate: fileMutationJournalIO{}, failOperation: "state"}
	store := journalArtifactMutationStore{fileArtifactStore: fileArtifactStore{}, journalIO: ioStore}
	record, err := newPlanRecord(store, dir, detail)
	if err != nil {
		t.Fatal(err)
	}
	request := WorkspaceReadyRequest{
		DependencyStatus: DependencyPreparationStatusReady, ClearDependencyFailure: true,
		DependencyFingerprint: "new-lockfile", PreparedAt: time.Date(2026, 8, 25, 11, 0, 0, 0, time.UTC),
	}

	if err := record.RecordWorkspaceReady(request); err == nil || !strings.Contains(err.Error(), "injected state failure") {
		t.Fatalf("ready error = %v, want injected state failure", err)
	}
	if !reflect.DeepEqual(detail, original) {
		t.Fatalf("failed ready mutation published postimage:\n got: %#v\nwant: %#v", detail, original)
	}
	if _, err := os.Stat(filepath.Join(dir, mutationJournalFile)); err != nil {
		t.Fatalf("pending journal missing: %v", err)
	}

	if err := record.RecordWorkspaceReady(request); err != nil {
		t.Fatalf("retry ready mutation: %v", err)
	}
	if detail.State.Workspace == nil || detail.State.Workspace.LifecycleStatus != WorkspaceStatusReady || detail.State.Workspace.DependencyFailure != "" || detail.State.Workspace.DependencyFingerprint != "new-lockfile" {
		t.Fatalf("retried ready workspace = %#v", detail.State.Workspace)
	}
	persisted := readStateFile(t, dir)
	if persisted.Workspace == nil || !reflect.DeepEqual(persisted.Workspace, detail.State.Workspace) {
		t.Fatalf("persisted retry workspace = %#v, in-memory = %#v", persisted.Workspace, detail.State.Workspace)
	}
	if _, err := os.Stat(filepath.Join(dir, mutationJournalFile)); !os.IsNotExist(err) {
		t.Fatalf("settled retry journal remains: %v", err)
	}
}

func TestAdvanceWorkspaceHeadAdvancesExactBoundaryAndPreservesUnknownFields(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	detail.State.Workspace = &Workspace{Branch: "feature/plan-a", HeadSHA: "old-head", BaseSHA: "base-head"}
	writeStartSliceArtifacts(t, dir, detail)

	var raw map[string]any
	readJSONFile(t, filepath.Join(dir, "state.json"), &raw)
	raw["unknown_state_field"] = "keep"
	raw["workspace"].(map[string]any)["unknown_workspace_field"] = "keep"
	payload, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	slicesBefore, err := os.ReadFile(filepath.Join(dir, "slices.json")) // #nosec G304 -- path is under a test-owned temporary plan directory.
	if err != nil {
		t.Fatal(err)
	}
	record := testRecord(dir, detail)

	if err := record.AdvanceWorkspaceHead("feature/plan-a", "old-head", "new-head"); err != nil {
		t.Fatal(err)
	}
	if detail.State.Workspace == nil || detail.State.Workspace.HeadSHA != "new-head" || detail.State.Workspace.BaseSHA != "base-head" {
		t.Fatalf("advanced workspace = %#v", detail.State.Workspace)
	}
	firstState, err := os.ReadFile(filepath.Join(dir, "state.json")) // #nosec G304 -- path is under a test-owned temporary plan directory.
	if err != nil {
		t.Fatal(err)
	}
	if err := record.AdvanceWorkspaceHead("feature/plan-a", "old-head", "new-head"); err != nil {
		t.Fatalf("exact postimage retry: %v", err)
	}
	secondState, err := os.ReadFile(filepath.Join(dir, "state.json")) // #nosec G304 -- path is under a test-owned temporary plan directory.
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(secondState, firstState) {
		t.Fatal("exact postimage retry rewrote state")
	}
	slicesAfter, err := os.ReadFile(filepath.Join(dir, "slices.json")) // #nosec G304 -- path is under a test-owned temporary plan directory.
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(slicesAfter, slicesBefore) {
		t.Fatal("workspace head advance rewrote slices")
	}
	readJSONFile(t, filepath.Join(dir, "state.json"), &raw)
	workspace := raw["workspace"].(map[string]any)
	if raw["unknown_state_field"] != "keep" || workspace["unknown_workspace_field"] != "keep" || workspace["head_sha"] != "new-head" {
		t.Fatalf("advanced state did not preserve unknown fields: %#v", raw)
	}
}

func TestAdvanceWorkspaceHeadRejectsInvalidBoundary(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	t.Run("missing expected branch", func(t *testing.T) {
		dir := t.TempDir()
		detail := startSliceDetail(dir)
		detail.State.Workspace = &Workspace{Branch: "feature/plan-a", HeadSHA: "old-head"}
		writeStartSliceArtifacts(t, dir, detail)
		err := testRecord(dir, detail).AdvanceWorkspaceHead("", "old-head", "new-head")
		if err == nil || !strings.Contains(err.Error(), "expected branch") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("missing workspace", func(t *testing.T) {
		dir := t.TempDir()
		detail := startSliceDetail(dir)
		writeStartSliceArtifacts(t, dir, detail)
		err := testRecord(dir, detail).AdvanceWorkspaceHead("feature/plan-a", "old-head", "new-head")
		if err == nil || !strings.Contains(err.Error(), "no workspace") {
			t.Fatalf("error = %v", err)
		}
	})

	for _, test := range []struct {
		name           string
		branch, head   string
		expectedBranch string
		expectedHead   string
		newHead        string
		wantError      string
	}{
		{name: "branch conflict before idempotence", branch: "other", head: "new-head", expectedBranch: "feature/plan-a", expectedHead: "old-head", newHead: "new-head", wantError: "branch changed"},
		{name: "head conflict", branch: "feature/plan-a", head: "other-head", expectedBranch: "feature/plan-a", expectedHead: "old-head", newHead: "new-head", wantError: "head changed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			detail := startSliceDetail(dir)
			detail.State.Workspace = &Workspace{Branch: test.branch, HeadSHA: test.head}
			writeStartSliceArtifacts(t, dir, detail)
			original := clonePlanDetail(detail)
			err := testRecord(dir, detail).AdvanceWorkspaceHead(test.expectedBranch, test.expectedHead, test.newHead)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error = %v, want %q", err, test.wantError)
			}
			if !reflect.DeepEqual(detail, original) || readStateFile(t, dir).Workspace.HeadSHA != test.head {
				t.Fatalf("conflict mutated workspace: %#v", detail.State.Workspace)
			}
		})
	}
}

func TestAdvanceWorkspaceHeadUsesExactBoundedValues(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	detail.State.Workspace = &Workspace{Branch: " feature/plan-a ", HeadSHA: " old head "}
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	if err := record.AdvanceWorkspaceHead(" feature/plan-a ", " old head ", " new head "); err != nil {
		t.Fatalf("exact non-SHA boundary: %v", err)
	}
	if detail.State.Workspace.HeadSHA != " new head " {
		t.Fatalf("head was normalized to %q", detail.State.Workspace.HeadSHA)
	}
	oversized := strings.Repeat("x", maxWorkspaceHeadAdvanceValueBytes+1)
	for label, values := range map[string][3]string{
		"branch": {oversized, " new head ", "next"},
		"head":   {" feature/plan-a ", oversized, "next"},
		"new":    {" feature/plan-a ", " new head ", oversized},
	} {
		if err := record.AdvanceWorkspaceHead(values[0], values[1], values[2]); err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("oversized %s error = %v", label, err)
		}
	}
}

func TestAdvanceWorkspaceHeadRejectsStaleConcurrentBoundaryChange(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	initial := startSliceDetail(dir)
	initial.State.Workspace = &Workspace{Branch: "feature/plan-a", HeadSHA: "old-head"}
	writeStartSliceArtifacts(t, dir, initial)
	files, err := loadPlanFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	stale := detailFromFiles(files)
	concurrent := detailFromFiles(files)
	if err := testRecord(dir, concurrent).AdvanceWorkspaceHead("feature/plan-a", "old-head", "concurrent-head"); err != nil {
		t.Fatal(err)
	}

	err = testRecord(dir, stale).AdvanceWorkspaceHead("feature/plan-a", "old-head", "requested-head")
	if err == nil || !strings.Contains(err.Error(), "head changed") {
		t.Fatalf("stale advance error = %v", err)
	}
	if stale.State.Workspace.HeadSHA != "old-head" {
		t.Fatalf("conflicting postimage published to stale detail: %#v", stale.State.Workspace)
	}
	if got := readStateFile(t, dir).Workspace.HeadSHA; got != "concurrent-head" {
		t.Fatalf("stale advance replaced concurrent head with %q", got)
	}
}

func TestAdvanceWorkspaceHeadRetryRecoversJournalWithoutPublishingFailedPostimage(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	detail.State.Workspace = &Workspace{Branch: "feature/plan-a", HeadSHA: "old-head"}
	writeStartSliceArtifacts(t, dir, detail)
	original := clonePlanDetail(detail)
	ioStore := &failingMutationJournalIO{delegate: fileMutationJournalIO{}, failOperation: "state"}
	store := journalArtifactMutationStore{fileArtifactStore: fileArtifactStore{}, journalIO: ioStore}
	record, err := newPlanRecord(store, dir, detail)
	if err != nil {
		t.Fatal(err)
	}

	if err := record.AdvanceWorkspaceHead("feature/plan-a", "old-head", "new-head"); err == nil || !strings.Contains(err.Error(), "injected state failure") {
		t.Fatalf("advance error = %v, want injected state failure", err)
	}
	if !reflect.DeepEqual(detail, original) {
		t.Fatalf("failed advance published postimage:\n got: %#v\nwant: %#v", detail, original)
	}
	if got := readStateFile(t, dir).Workspace.HeadSHA; got != "old-head" {
		t.Fatalf("failed advance persisted head %q", got)
	}
	journalData, err := os.ReadFile(filepath.Join(dir, mutationJournalFile)) // #nosec G304 -- path is under a test-owned temporary plan directory.
	if err != nil {
		t.Fatalf("read pending journal: %v", err)
	}
	journal, err := decodeMutationJournal(journalData, detail.State.Plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if journal.State == nil || journal.Slices != nil || len(journal.Events) != 0 {
		t.Fatalf("head advance journal is not state-only: %#v", journal)
	}

	if err := record.AdvanceWorkspaceHead("feature/plan-a", "old-head", "new-head"); err != nil {
		t.Fatalf("recovered retry: %v", err)
	}
	if detail.State.Workspace.HeadSHA != "new-head" || readStateFile(t, dir).Workspace.HeadSHA != "new-head" {
		t.Fatalf("recovered retry workspace = %#v", detail.State.Workspace)
	}
	if _, err := os.Stat(filepath.Join(dir, mutationJournalFile)); !os.IsNotExist(err) {
		t.Fatalf("settled retry journal remains: %v", err)
	}
}

func TestRecordPRFeedbackTriageWritesStateAndEvent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	triagedAt := time.Date(2026, 8, 13, 16, 0, 0, 0, time.UTC)
	result := PRFeedbackTriageResult{
		"PRRT_change":   {Kind: "change", Rationale: "Requests a concrete correction."},
		"PRRT_question": {Kind: "question", Rationale: "Asks about the chosen behavior."},
	}

	if err := record.RecordPRFeedbackTriage(result, triagedAt); err != nil {
		t.Fatal(err)
	}

	state := readStateFile(t, dir)
	if !reflect.DeepEqual(state.Plan.PRFeedbackTriage, result) {
		t.Fatalf("persisted triage = %#v, want %#v", state.Plan.PRFeedbackTriage, result)
	}
	if !state.UpdatedAt.Equal(triagedAt) || state.Plan.Timing.LastActivityAt == nil || !state.Plan.Timing.LastActivityAt.Equal(triagedAt) {
		t.Fatalf("triage activity timestamps = updated %v, last activity %v", state.UpdatedAt, state.Plan.Timing.LastActivityAt)
	}
	events := readRecordTestEvents(t, dir)
	event := requireRecordTestTriageEvents(t, events, 1)[0]
	if event.MutationID == "" || !event.Timestamp.Equal(triagedAt) || !reflect.DeepEqual(event.PRFeedbackTriage, result) {
		t.Fatalf("triage event = %#v", event)
	}
}

func TestRecordPRFeedbackTriageIsIdempotentForUnchangedThreadSet(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	firstAt := time.Date(2026, 8, 13, 16, 0, 0, 0, time.UTC)
	first := PRFeedbackTriageResult{"PRRT_1": {Kind: "change", Rationale: "Keep the binding."}}
	if err := record.RecordPRFeedbackTriage(first, firstAt); err != nil {
		t.Fatal(err)
	}

	reclassified := PRFeedbackTriageResult{"PRRT_1": {Kind: "question", Rationale: "A later agent answered differently."}}
	if err := record.RecordPRFeedbackTriage(reclassified, firstAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	state := readStateFile(t, dir)
	if !reflect.DeepEqual(state.Plan.PRFeedbackTriage, first) {
		t.Fatalf("idempotent triage = %#v, want original %#v", state.Plan.PRFeedbackTriage, first)
	}
	if !state.UpdatedAt.Equal(firstAt) {
		t.Fatalf("idempotent repeat updated timestamp to %v, want %v", state.UpdatedAt, firstAt)
	}
	requireRecordTestTriageEvents(t, readRecordTestEvents(t, dir), 1)
}

func TestRecordPRFeedbackTriageSupersedesChangedThreadSet(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	firstAt := time.Date(2026, 8, 13, 16, 0, 0, 0, time.UTC)
	if err := record.RecordPRFeedbackTriage(PRFeedbackTriageResult{
		"PRRT_1": {Kind: "change", Rationale: "First request."},
	}, firstAt); err != nil {
		t.Fatal(err)
	}
	secondAt := firstAt.Add(time.Hour)
	superseding := PRFeedbackTriageResult{
		"PRRT_1": {Kind: "change", Rationale: "First request."},
		"PRRT_2": {Kind: "scope", Rationale: "New unrelated request."},
	}
	if err := record.RecordPRFeedbackTriage(superseding, secondAt); err != nil {
		t.Fatal(err)
	}

	state := readStateFile(t, dir)
	if !reflect.DeepEqual(state.Plan.PRFeedbackTriage, superseding) {
		t.Fatalf("superseding triage = %#v, want %#v", state.Plan.PRFeedbackTriage, superseding)
	}
	events := requireRecordTestTriageEvents(t, readRecordTestEvents(t, dir), 2)
	latest := events[len(events)-1]
	if !latest.Timestamp.Equal(secondAt) || !reflect.DeepEqual(latest.PRFeedbackTriage, superseding) {
		t.Fatalf("superseding triage event = %#v", latest)
	}
}

func TestReopenFromPullRequestConsumesThreadAcrossCompletedPRCycle(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := completedReopenDetail()
	detail.State.Plan.PullRequest = &PullRequest{Number: 17, URL: "https://github.com/owner/repo/pull/17", CreatedAt: detail.State.UpdatedAt, Branch: "feature", HeadSHA: "old-head"}
	detail.State.Plan.Review = &PlanReview{Status: ReviewStatusCompleted, Verdict: ReviewVerdictApprove, Head: "old-head", ReviewedAt: detail.State.UpdatedAt}
	detail.State.Plan.PRFeedbackTriage = PRFeedbackTriageResult{
		"PRRT_change":   {Kind: "change", Rationale: "Requests a lifecycle fix."},
		"PRRT_question": {Kind: "question", Rationale: "Asks why this is needed."},
	}
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	reopenedAt := time.Date(2026, 8, 13, 17, 0, 0, 0, time.UTC)
	newSlices := []Slice{newReopenSlice("002-pr-fix", "Fix pull request feedback", reopenedAt)}

	if err := record.ReopenFromPullRequest(newSlices, []string{"PRRT_change"}, reopenedAt); err != nil {
		t.Fatal(err)
	}
	// Model attributed historical evidence; a retry must preserve its exact bytes.
	var history []byte
	for _, event := range readRecordTestEvents(t, dir) {
		if event.Type == EventTypePlanReopened {
			event = WithInterventionAttribution(event, "operator", "rework_pr")
		}
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		history = append(history, append(data, '\n')...)
	}
	eventPath := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(eventPath, history, 0600); err != nil {
		t.Fatal(err)
	}
	if err := record.ReopenFromPullRequest(newSlices, []string{"PRRT_change"}, reopenedAt); err != nil {
		t.Fatalf("retry atomic reopen: %v", err)
	}
	afterRetry, readErr := os.ReadFile(eventPath) // #nosec G304 -- test-owned temporary event history.
	if readErr != nil || string(afterRetry) != string(history) {
		t.Fatalf("retry rewrote history: %v", readErr)
	}

	state := readStateFile(t, dir)
	if !reflect.DeepEqual(state.Plan.PRFeedbackConsumedThreadIDs, []string{"PRRT_change"}) {
		t.Fatalf("consumed thread IDs = %#v, want PRRT_change", state.Plan.PRFeedbackConsumedThreadIDs)
	}
	if state.Status != StatusInProgress || !reflect.DeepEqual(state.Plan.PendingSlices, []string{"002-pr-fix"}) {
		t.Fatalf("reopened state = status %q pending %v", state.Status, state.Plan.PendingSlices)
	}
	var reopenEvents []Event
	for _, event := range readRecordTestEvents(t, dir) {
		if event.Type == EventTypePlanReopened {
			reopenEvents = append(reopenEvents, event)
		}
	}
	if len(reopenEvents) != 1 || reopenEvents[0].MutationID == "" || !reopenEvents[0].Timestamp.Equal(reopenedAt) {
		t.Fatalf("reopen events = %#v", reopenEvents)
	}

	// Complete the generated work, approve its new head, and refresh the
	// recorded pull request just as a full pull-request rework cycle does.
	startedAt := reopenedAt.Add(time.Minute)
	if err := record.StartSlice("002-pr-fix", SliceStartRequest{StartedAt: startedAt}); err != nil {
		t.Fatal(err)
	}
	completedAt := startedAt.Add(time.Minute)
	if err := record.CompleteSlice("002-pr-fix", "fixed", nil, completedAt); err != nil {
		t.Fatal(err)
	}
	reviewedAt := completedAt.Add(time.Minute)
	if err := record.RecordReviewCompleted(PlanReview{Status: ReviewStatusCompleted, Verdict: ReviewVerdictApprove, Head: "new-head", ReviewedAt: reviewedAt}, "pi"); err != nil {
		t.Fatal(err)
	}
	prAt := reviewedAt.Add(time.Minute)
	if err := record.RecordPullRequest(PullRequest{Number: 17, URL: "https://github.com/owner/repo/pull/17", CreatedAt: prAt}, "feature", "new-head"); err != nil {
		t.Fatal(err)
	}
	if record.Detail().State.Status != StatusCompleted {
		t.Fatalf("completed pull-request cycle status = %q, want completed", record.Detail().State.Status)
	}

	// The same unresolved thread remains consumed while a newly arrived thread
	// can be triaged and converted in a later invocation.
	refreshed := PRFeedbackTriageResult{
		"PRRT_change": {Kind: "change", Rationale: "Requests a lifecycle fix."},
		"PRRT_new":    {Kind: "change", Rationale: "Requests a newly arrived fix."},
	}
	if err := record.RecordPRFeedbackTriage(refreshed, prAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	beforeSlices := len(record.Detail().Slices.Slices)
	err := record.ReopenFromPullRequest([]Slice{newReopenSlice("003-duplicate", "Duplicate pull request feedback", prAt.Add(2*time.Minute))}, []string{"PRRT_change"}, prAt.Add(2*time.Minute))
	if err == nil || !strings.Contains(err.Error(), "already consumed") {
		t.Fatalf("second conversion error = %v, want consumed-thread refusal", err)
	}
	if len(record.Detail().Slices.Slices) != beforeSlices || record.Detail().State.Status != StatusCompleted {
		t.Fatal("consumed-thread refusal mutated the completed plan")
	}

	if err := record.ReopenFromPullRequest([]Slice{newReopenSlice("003-new", "Fix new pull request feedback", prAt.Add(3*time.Minute))}, []string{"PRRT_new"}, prAt.Add(3*time.Minute)); err != nil {
		t.Fatalf("reopen for newly arrived thread: %v", err)
	}
	state = readStateFile(t, dir)
	if !reflect.DeepEqual(state.Plan.PRFeedbackConsumedThreadIDs, []string{"PRRT_change", "PRRT_new"}) {
		t.Fatalf("consumed thread IDs after new thread = %#v", state.Plan.PRFeedbackConsumedThreadIDs)
	}
}

func TestReopenFromPullRequestRejectsUntriagedThreadWithoutMutation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	detail := completedReopenDetail()
	detail.State.Plan.PRFeedbackTriage = PRFeedbackTriageResult{
		"PRRT_change": {Kind: "change", Rationale: "Requests a lifecycle fix."},
	}
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	beforeState, err := os.ReadFile(filepath.Join(dir, "state.json")) //nolint:gosec // test-controlled temporary plan path
	if err != nil {
		t.Fatal(err)
	}
	beforeSlices, err := os.ReadFile(filepath.Join(dir, "slices.json")) //nolint:gosec // test-controlled temporary plan path
	if err != nil {
		t.Fatal(err)
	}
	reopenedAt := time.Date(2026, 8, 13, 17, 0, 0, 0, time.UTC)

	err = record.ReopenFromPullRequest(
		[]Slice{newReopenSlice("002-pr-fix", "Fix pull request feedback", reopenedAt)},
		[]string{"PRRT_change", "PRRT_missing"},
		reopenedAt,
	)
	if err == nil || !strings.Contains(err.Error(), "PRRT_missing") {
		t.Fatalf("reopen error = %v, want missing triage refusal", err)
	}
	afterState, err := os.ReadFile(filepath.Join(dir, "state.json")) //nolint:gosec // test-controlled temporary plan path
	if err != nil {
		t.Fatal(err)
	}
	afterSlices, err := os.ReadFile(filepath.Join(dir, "slices.json")) //nolint:gosec // test-controlled temporary plan path
	if err != nil {
		t.Fatal(err)
	}
	if string(afterState) != string(beforeState) || string(afterSlices) != string(beforeSlices) {
		t.Fatal("refused pull-request reopen changed persisted artifacts")
	}
	if _, err := os.Stat(filepath.Join(dir, "events.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("refused pull-request reopen created events: %v", err)
	}
}

func TestLegacyPlanStateOmitsAbsentPRFeedbackTriage(t *testing.T) {
	t.Parallel()
	var state State
	if err := json.Unmarshal([]byte(`{"schema":"tao.plan.state.v1","plan":{"id":"legacy"}}`), &state); err != nil {
		t.Fatal(err)
	}
	if state.Plan.PRFeedbackTriage != nil || state.Plan.PRFeedbackConsumedThreadIDs != nil {
		t.Fatalf("legacy pull-request feedback state = triage %#v consumed %#v, want nil", state.Plan.PRFeedbackTriage, state.Plan.PRFeedbackConsumedThreadIDs)
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "pr_feedback_triage") || strings.Contains(string(encoded), "pr_feedback_consumed_thread_ids") {
		t.Fatalf("legacy state unexpectedly added pull-request feedback fields: %s", encoded)
	}
}

func readRecordTestEvents(t *testing.T, dir string) []Event {
	t.Helper()
	events, warnings, err := readEvents(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("read event warnings: %v", warnings)
	}
	return events
}

func requireRecordTestTriageEvents(t *testing.T, events []Event, want int) []Event {
	t.Helper()
	var triageEvents []Event
	for _, event := range events {
		if event.Type == EventTypePRFeedbackTriaged {
			triageEvents = append(triageEvents, event)
		}
	}
	if len(triageEvents) != want {
		t.Fatalf("pr_feedback_triaged events = %d, want %d: %#v", len(triageEvents), want, events)
	}
	return triageEvents
}

func TestRecordReviewRejectsUnsettledWorkWithoutMutation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		apply func(*PlanRecord, PlanReview) error
	}{
		{
			name: "completed",
			apply: func(record *PlanRecord, review PlanReview) error {
				return record.RecordReviewCompleted(review, "pi")
			},
		},
		{
			name: "error",
			apply: func(record *PlanRecord, review PlanReview) error {
				return record.RecordReviewError(review, "pi")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			detail := startSliceDetail(dir)
			current := "001-a"
			detail.State.Status = StatusInProgress
			detail.State.Plan.CurrentSlice = &current
			detail.Slices.Slices[0].Status = StatusInProgress
			detail.State.Plan.Review = &PlanReview{Status: ReviewStatusCompleted, Verdict: ReviewVerdictChangesRequested, Summary: "keep this actionable review"}
			detail.State.Plan.MergeCommitIntent = &SingleMergeCommitIntent{PlanID: "plan-a", SourceHead: "old-head", DefaultBranch: "main", DefaultParent: "base", Message: "fix(plan): old\n\nWhat:\nKeep it.\n\nWhy:\nIt is reviewed.", CreatedAt: time.Date(2026, 8, 5, 3, 0, 0, 0, time.UTC)}
			writeStartSliceArtifacts(t, dir, detail)
			record := testRecord(dir, detail)
			beforeDetail := clonePlanDetail(detail)
			beforeState, err := os.ReadFile(filepath.Join(dir, "state.json")) //nolint:gosec // G304: test-controlled temporary plan path
			if err != nil {
				t.Fatal(err)
			}
			beforeSlices, err := os.ReadFile(filepath.Join(dir, "slices.json")) //nolint:gosec // G304: test-controlled temporary plan path
			if err != nil {
				t.Fatal(err)
			}

			review := PlanReview{Status: ReviewStatusCompleted, Verdict: ReviewVerdictApprove, Summary: "replacement", Head: "new-head", ReviewedAt: time.Date(2026, 8, 5, 4, 0, 0, 0, time.UTC)}
			err = tt.apply(record, review)
			if err == nil || !strings.Contains(err.Error(), "001-a") || !strings.Contains(err.Error(), "tao run plan-a") {
				t.Fatalf("review record error = %v, want actionable unsettled-work refusal", err)
			}
			if !reflect.DeepEqual(detail, beforeDetail) {
				t.Fatalf("refused review changed in-memory detail:\n got: %#v\nwant: %#v", detail, beforeDetail)
			}
			afterState, err := os.ReadFile(filepath.Join(dir, "state.json")) //nolint:gosec // G304: test-controlled temporary plan path
			if err != nil {
				t.Fatal(err)
			}
			afterSlices, err := os.ReadFile(filepath.Join(dir, "slices.json")) //nolint:gosec // G304: test-controlled temporary plan path
			if err != nil {
				t.Fatal(err)
			}
			if string(afterState) != string(beforeState) || string(afterSlices) != string(beforeSlices) {
				t.Fatal("refused review changed persisted plan artifacts")
			}
			if _, err := os.Stat(filepath.Join(dir, "events.jsonl")); !os.IsNotExist(err) {
				t.Fatalf("refused review created an event artifact: %v", err)
			}
		})
	}
}

func TestReopenFromPullRequestRecordsTheRoundItCreated(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := completedReopenDetail()
	detail.State.Plan.PullRequest = &PullRequest{Number: 21, URL: "https://github.com/owner/repo/pull/21", CreatedAt: detail.State.UpdatedAt, Branch: "feature", HeadSHA: "old-head"}
	detail.State.Plan.Review = &PlanReview{Status: ReviewStatusCompleted, Verdict: ReviewVerdictApprove, Head: "old-head", ReviewedAt: detail.State.UpdatedAt}
	detail.State.Plan.PRFeedbackTriage = PRFeedbackTriageResult{
		"PRRT_change": {Kind: "change", Rationale: "Requests a lifecycle fix."},
	}
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	reopenedAt := time.Date(2026, 9, 17, 9, 0, 0, 0, time.UTC)
	newSlices := []Slice{newReopenSlice("r201-pr-fix", "Fix pull request feedback", reopenedAt)}

	roundEvents := func() []Event {
		var rounds []Event
		for _, event := range readRecordTestEvents(t, dir) {
			if event.Type == EventTypeReworkRound || event.Type == EventTypePlanReopened {
				if event.Actor != "operator" || event.Trigger != "rework_pr" || event.AttributionVersion != 1 {
					t.Fatalf("PR attribution = %#v", event)
				}
			}
			if event.Type == EventTypeReworkRound {
				rounds = append(rounds, event)
			}
		}
		return rounds
	}

	if err := record.ReopenFromPullRequest(newSlices, []string{"PRRT_change"}, reopenedAt); err != nil {
		t.Fatal(err)
	}
	rounds := roundEvents()
	if len(rounds) != 1 {
		t.Fatalf("rework round events = %#v, want exactly one for the round the reopen created", rounds)
	}

	// The same atomic transaction stays idempotent now that it records two
	// events: the recorded-event check and the emission must agree.
	if err := record.ReopenFromPullRequest(newSlices, []string{"PRRT_change"}, reopenedAt); err != nil {
		t.Fatalf("retry atomic reopen: %v", err)
	}
	if rounds = roundEvents(); len(rounds) != 1 {
		t.Fatalf("retried reopen duplicated rework round events: %#v", rounds)
	}
	if rounds[0].Round != 2 || !rounds[0].Timestamp.Equal(reopenedAt) || rounds[0].MutationID == "" {
		t.Fatalf("pull-request rework round event = %#v", rounds[0])
	}
	// A pull-request round opens a window rather than consuming an automatic
	// attempt, so it carries no attempt or fingerprint evidence.
	if rounds[0].Attempts != 0 || rounds[0].Fingerprint != "" {
		t.Fatalf("pull-request round carried automatic attempt evidence: %#v", rounds[0])
	}
}

func TestReopenFromPullRequestOmitsRoundEventForUnencodedSlices(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	dir := t.TempDir()
	detail := completedReopenDetail()
	detail.State.Plan.PullRequest = &PullRequest{Number: 22, URL: "https://github.com/owner/repo/pull/22", CreatedAt: detail.State.UpdatedAt, Branch: "feature", HeadSHA: "old-head"}
	detail.State.Plan.Review = &PlanReview{Status: ReviewStatusCompleted, Verdict: ReviewVerdictApprove, Head: "old-head", ReviewedAt: detail.State.UpdatedAt}
	detail.State.Plan.PRFeedbackTriage = PRFeedbackTriageResult{
		"PRRT_change": {Kind: "change", Rationale: "Requests a lifecycle fix."},
	}
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	reopenedAt := time.Date(2026, 9, 17, 10, 0, 0, 0, time.UTC)

	if err := record.ReopenFromPullRequest([]Slice{newReopenSlice("002-pr-fix", "Fix pull request feedback", reopenedAt)}, []string{"PRRT_change"}, reopenedAt); err != nil {
		t.Fatal(err)
	}

	for _, event := range readRecordTestEvents(t, dir) {
		if event.Type == EventTypeReworkRound {
			t.Fatalf("unencoded reopen slices recorded a rework round: %#v", event)
		}
	}
}
