package plan

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/iamseth/tao/internal/agentinput"
	commitpkg "github.com/iamseth/tao/internal/commit"
)

// PlanRecord binds one loaded plan detail to the directory that owns its mutable artifacts.
type PlanRecord struct {
	dir      string
	detail   *PlanDetail
	baseline *PlanDetail
	store    artifactMutationStore
}

// SliceRunStart contains the run metadata to record when starting a slice.
type SliceRunStart struct {
	CommitPolicy       string
	StartingDirtyPaths []string
}

// SliceStartRequest contains the optional execution and run metadata for a slice
// start. A nil Run preserves existing run metadata; a nil Boundary leaves the
// execution boundary unchanged. StartedAt is the recorded start time. Re-applying
// the same request for a torn start is idempotent for state-advanced,
// slices-advanced, and missing-event prefixes.
type SliceStartRequest struct {
	ExecutionRoot string
	Run           *SliceRunStart
	Boundary      *SliceExecutionStart
	StartedAt     time.Time
}

// WorkspacePreparingRequest contains the workspace identity and Git boundary
// established before dependency preparation begins.
type WorkspacePreparingRequest struct {
	Strategy       string
	Root           string
	Path           string
	Branch         string
	BaseBranch     string
	BaseSHA        string
	BaseCurrentSHA string
	BaseStatus     string
	HeadSHA        string
	RefreshStatus  string
	RebaseStatus   string
	Created        bool
	RecordedAt     time.Time
}

// WorkspaceDependencyFailureRequest contains one failed dependency preparation
// attempt. The existing successful dependency fingerprint remains authoritative.
type WorkspaceDependencyFailureRequest struct {
	Status      string
	Command     string
	StartedAt   *time.Time
	CompletedAt *time.Time
	Failure     string
}

// WorkspaceReadyRequest contains the dependency result and completion time for
// a prepared workspace. Empty failure or fingerprint values preserve settled
// evidence unless the matching Clear field is set.
type WorkspaceReadyRequest struct {
	DependencyStatus           string
	DependencyCommand          string
	DependencyStartedAt        *time.Time
	DependencyCompletedAt      *time.Time
	DependencyFailure          string
	ClearDependencyFailure     bool
	DependencyFingerprint      string
	ClearDependencyFingerprint bool
	PreparedAt                 time.Time
}

const maxWorkspaceHeadAdvanceValueBytes = 1024

// BlockedSliceRestartRequest binds a blocked automatic slice's exact prior
// boundary to the fresh baseline selected from live Git evidence.
type BlockedSliceRestartRequest struct {
	SliceID        string
	PriorRoot      string
	PriorBoundary  SliceExecutionStart
	BaselineBranch string
	BaselineHead   string
	Reason         string
	RestartedAt    time.Time
}

// NewPlanRecord prepares a file-backed record for lifecycle and edit mutations.
func NewPlanRecord(planDir string, detail *PlanDetail) (*PlanRecord, error) {
	return newPlanRecord(fileArtifactStore{}, planDir, detail)
}

// ArtifactStore is the combined exported mutation interface for plan record operations.
// Implement it to redirect plan artifact mutations, for example to an in-memory
// store in a test-support package.
type ArtifactStore interface {
	WriteState(planDir string, payload []byte) error
	WriteSlices(planDir string, payload []byte) error
	AppendEvent(planDir string, event Event) error
}

// NewPlanRecordWithStore creates a plan record backed by the provided store.
// Test-support packages use this to redirect mutations away from the filesystem.
func NewPlanRecordWithStore(store ArtifactStore, planDir string, detail *PlanDetail) (*PlanRecord, error) {
	return newPlanRecord(artStoreAdapter{store: store}, planDir, detail)
}

type artStoreAdapter struct{ store ArtifactStore }

func (a artStoreAdapter) writeState(d string, s State) error {
	payload, err := marshalPreparedArtifact(s)
	if err != nil {
		return err
	}
	return a.store.WriteState(d, payload)
}
func (a artStoreAdapter) withMutationLock(_ string, operation func() error) error {
	return operation()
}
func (a artStoreAdapter) refreshMutationDetailLocked(string, string, bool) (mutationDetailRefresh, error) {
	return mutationDetailRefresh{}, nil
}
func (a artStoreAdapter) settleMutationLocked(planDir string, journal mutationJournal) error {
	if journal.Review != nil {
		return fmt.Errorf("review artifact mutations require the file-backed artifact store")
	}
	if journal.State != nil {
		if err := a.store.WriteState(planDir, append([]byte(nil), journal.State.Payload...)); err != nil {
			return err
		}
	}
	if journal.Slices != nil {
		if err := a.store.WriteSlices(planDir, append([]byte(nil), journal.Slices.Payload...)); err != nil {
			return err
		}
	}
	for _, entry := range journal.Events {
		var event Event
		if err := json.Unmarshal(entry.Payload, &event); err != nil {
			return fmt.Errorf("decode prepared events.jsonl: %w", err)
		}
		if err := a.store.AppendEvent(planDir, event); err != nil {
			return fmt.Errorf("append events.jsonl: %w", err)
		}
	}
	return nil
}

func marshalPreparedArtifact(value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, encoded, "", "  "); err != nil {
		return nil, err
	}
	return append(formatted.Bytes(), '\n'), nil
}

func newPlanRecord(store artifactMutationStore, planDir string, detail *PlanDetail) (*PlanRecord, error) {
	if detail == nil {
		return nil, fmt.Errorf("plan detail is nil")
	}
	dir := planDir
	if dir == "" {
		dir = detail.Dir
	}
	if dir == "" {
		return nil, fmt.Errorf("plan directory is required")
	}
	if detail.Dir != "" && !samePlanDir(dir, detail.Dir) {
		return nil, fmt.Errorf("plan directory %q does not match loaded detail directory %q", dir, detail.Dir)
	}
	if store == nil {
		store = fileArtifactStore{}
	}
	baseline := clonePlanDetail(detail)
	hasLoadedBaseline := detail.loadedStateBaseline != nil
	if detail.loadedStateBaseline != nil {
		baseline.State = cloneState(*detail.loadedStateBaseline)
	}
	if detail.loadedSlicesBaseline != nil {
		baseline.Slices = cloneSlicesFile(*detail.loadedSlicesBaseline)
	}
	if _, fileBacked := store.(fileArtifactStore); fileBacked {
		persisted, recovered, err := loadFileMutationBaseline(dir, detail.State.Plan.ID)
		if err != nil {
			return nil, err
		}
		if persisted != nil && recovered {
			if conflictingArtifactStructureChanges(baseline, detail, persisted) {
				return nil, fmt.Errorf("bind plan record: concurrent structural change; reload the plan and retry")
			}
			rebased := clonePlanDetail(persisted)
			rebased.State = rebaseArtifact(baseline.State, detail.State, persisted.State)
			rebased.Slices = rebaseArtifact(baseline.Slices, detail.Slices, persisted.Slices)
			baseline = clonePlanDetail(persisted)
			*detail = *rebased
		} else if persisted != nil && !hasLoadedBaseline {
			baseline = clonePlanDetail(persisted)
		}
	}
	return &PlanRecord{dir: dir, detail: detail, baseline: baseline, store: store}, nil
}

// Dir returns the artifact directory bound to the record.
func (r *PlanRecord) Dir() string {
	if r == nil {
		return ""
	}
	return r.dir
}

// Detail returns the loaded detail bound to the record.
func (r *PlanRecord) Detail() *PlanDetail {
	if r == nil {
		return nil
	}
	return r.detail
}

// StartSlice atomically persists lifecycle start metadata and any Git boundary
// prepared for automatic slice work. Re-applying the request with its previously
// validated boundary and original StartedAt completes a torn start idempotently
// for state-advanced, slices-advanced, and missing-event prefixes.
func (r *PlanRecord) StartSlice(sliceID string, request SliceStartRequest) error {
	return r.apply(startSliceRequestMutation(sliceID, request))
}

// RepairMissingSliceStartedEvent restores only missing start-event evidence for
// an otherwise complete start, retaining the lifecycle's original timestamp.
func (r *PlanRecord) RepairMissingSliceStartedEvent(sliceID string, startedAt time.Time) error {
	return r.apply(repairMissingSliceStartedEventMutation(sliceID, startedAt))
}

// RepairSliceStartedAt restores only missing timing from durable start evidence.
// It neither starts work nor changes lifecycle authority or event history.
func (r *PlanRecord) RepairSliceStartedAt(sliceID string) error {
	return r.apply(func(detail *PlanDetail) (lifecycleMutation, error) {
		startedAt, recovered, err := ResolveSliceStartedAt(detail, sliceID)
		if err != nil {
			return lifecycleMutation{}, err
		}
		if recovered {
			findSlice(detail, sliceID).Timing.StartedAt = &startedAt
		}
		return lifecycleMutation{State: detail.State, Slices: detail.Slices}, nil
	})
}

func (r *PlanRecord) CompleteSlice(sliceID string, notes string, verificationResults []VerificationRun, now time.Time) error {
	return r.apply(completeSliceMutation(sliceID, notes, verificationResults, now))
}

// RecordSliceVerification persists the latest observed attempt without completing
// the slice or advancing lifecycle clocks. A stale writer must reload before
// replacing evidence; an exact replay of an already settled attempt is harmless.
func (r *PlanRecord) RecordSliceVerification(sliceID string, snapshot SliceVerificationSnapshot) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	if err := snapshot.Validate(); err != nil {
		return err
	}
	slice := findSlice(r.detail, sliceID)
	if slice == nil {
		return classify(ErrNotFound, "slice %s not found", sliceID)
	}
	expected := cloneSliceVerificationSnapshot(slice.VerificationAttempt)
	stored := cloneSliceVerificationSnapshot(&snapshot)
	return r.applySlicesUpdate(store, func(detail *PlanDetail, _ *artifactChangeSet) error {
		return markSliceVerification(detail, sliceID, expected, *stored)
	})
}

// RecordSliceCommitIntent durably records completion intent before Git mutation.
func (r *PlanRecord) RecordSliceCommitIntent(sliceID string, intent SliceCommitIntent) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	if err := markSliceCommitIntent(clonePlanDetail(r.detail), sliceID, intent); err != nil {
		return err
	}
	return r.applySlicesUpdate(store, func(detail *PlanDetail, _ *artifactChangeSet) error {
		return markSliceCommitIntent(detail, sliceID, intent)
	})
}

// CompleteSliceWithOutcome persists lifecycle completion and its Git outcome.
func (r *PlanRecord) CompleteSliceWithOutcome(sliceID string, notes string, verificationResults []VerificationRun, outcome SliceCompletionOutcome, now time.Time) error {
	return r.apply(completeSliceWithOutcomeMutation(sliceID, notes, verificationResults, &outcome, now))
}

// ApproveSlice records a direct approval without a provenance label.
func (r *PlanRecord) ApproveSlice(sliceID string, approvedBy string, now time.Time) error {
	return r.ApproveSliceVia(sliceID, approvedBy, "", now)
}

// ApproveSliceVia records approval together with an optional bounded via
// label naming who or what relayed the decision. The label is provenance
// only; approval still requires approvedBy and grants no further authority.
func (r *PlanRecord) ApproveSliceVia(sliceID string, approvedBy string, via string, now time.Time) error {
	return r.apply(approveSliceMutation(sliceID, approvedBy, via, now))
}

// BlockSlice records an exceptional stop without discarding execution-boundary metadata.
func (r *PlanRecord) BlockSlice(sliceID string, reason string, now time.Time) error {
	return r.BlockSliceWithEvidence(sliceID, reason, nil, now)
}

// BlockSliceWithEvidence records an exceptional stop with structured verification evidence.
func (r *PlanRecord) BlockSliceWithEvidence(sliceID string, reason string, evidence *SliceBlockedEvidence, now time.Time) error {
	return r.apply(blockSliceMutation(sliceID, reason, evidence, now))
}

// BlockSliceForBudget records an enforced telemetry stop, including when the
// active agent already persisted completion before its metrics were available.
func (r *PlanRecord) BlockSliceForBudget(sliceID string, reason string, now time.Time) error {
	return r.apply(blockSliceForBudgetMutation(sliceID, reason, now))
}

func (r *PlanRecord) ContinueBlocked(now time.Time) error {
	return r.applyWithRecoveredMatch(continueBlockedMutation(now), blockedContinuationWasRecovered)
}

// RestartBlockedSlice supersedes an exact clean pre-intent boundary and records
// its replacement baseline before a workspace refresh or fresh attempt begins.
func (r *PlanRecord) RestartBlockedSlice(request BlockedSliceRestartRequest) error {
	return r.applyWithRecoveredMatch(blockedSliceRestartMutation(request), blockedSliceRestartWasRecovered(request))
}

func (r *PlanRecord) RemoveSlice(sliceID string, now time.Time) error {
	return r.apply(removeSliceMutation(sliceID, now))
}

// SliceAmendmentRequest carries one operator amendment of a pending or
// blocked slice's contract. Goal replaces the slice goal when non-empty; the
// list fields append entries that are not already present.
type SliceAmendmentRequest struct {
	// MechanicalReason replaces Reason for a file-only mechanical amendment.
	// Empty retains ordinary amendment behavior.
	MechanicalReason            string
	ReplaceVerificationCommands []VerificationCommandReplacement
	Reason                      string
	Goal                        string
	AddTasks                    []string
	AllowFiles                  []string
	AddManualChecks             []string
}

// normalize trims and bounds the request, dropping blank list entries and
// refusing unsafe expected-file paths, empty reasons, and empty requests.
func (request SliceAmendmentRequest) normalize() (SliceAmendmentRequest, error) {
	reason := strings.TrimSpace(request.Reason)
	mechanical := strings.TrimSpace(request.MechanicalReason)
	if request.MechanicalReason != "" {
		if mechanical == "" || len([]rune(mechanical)) > maxBlockerNoteRunes {
			return SliceAmendmentRequest{}, fmt.Errorf("mechanical reason must be nonblank and at most %d runes", maxBlockerNoteRunes)
		}
		if len(trimmedNonEmpty(request.AllowFiles)) == 0 || request.Goal != "" || len(request.AddTasks) > 0 || len(request.AddManualChecks) > 0 || len(request.ReplaceVerificationCommands) > 0 {
			return SliceAmendmentRequest{}, fmt.Errorf("mechanical amendment requires allowed files and forbids other contract changes")
		}
		reason = mechanical
	}
	if reason == "" {
		return SliceAmendmentRequest{}, fmt.Errorf("amendment reason is required")
	}
	normalized := SliceAmendmentRequest{
		MechanicalReason: mechanical,
		Reason:           agentinput.CapRunes(reason, maxBlockerNoteRunes),
		Goal:             strings.TrimSpace(request.Goal),
		AddTasks:         trimmedNonEmpty(request.AddTasks),
		AllowFiles:       trimmedNonEmpty(request.AllowFiles),
		AddManualChecks:  trimmedNonEmpty(request.AddManualChecks),
	}
	pairs, err := normalizeVerificationCommandReplacements(request.ReplaceVerificationCommands)
	if err != nil {
		return SliceAmendmentRequest{}, err
	}
	normalized.ReplaceVerificationCommands = pairs
	for _, path := range normalized.AllowFiles {
		if problem := unsafeExpectedFile(path); problem != "" {
			return SliceAmendmentRequest{}, fmt.Errorf("cannot allow expected file %q: %s", path, problem)
		}
	}
	if normalized.Goal == "" && len(normalized.AddTasks) == 0 && len(normalized.AllowFiles) == 0 && len(normalized.AddManualChecks) == 0 && len(normalized.ReplaceVerificationCommands) == 0 {
		return SliceAmendmentRequest{}, fmt.Errorf("amendment must supply a goal, task, allowed file, manual check, or verification-command replacement")
	}
	return normalized, nil
}

func normalizeVerificationCommandReplacements(replacements []VerificationCommandReplacement) ([]VerificationCommandReplacement, error) {
	var result []VerificationCommandReplacement
	seen := make(map[string]bool)
	for _, pair := range replacements {
		pair.Old = strings.TrimSpace(pair.Old)
		pair.New = strings.TrimSpace(pair.New)
		if pair.Old == "" || pair.New == "" {
			return nil, fmt.Errorf("verification-command replacement requires non-empty old and new commands")
		}
		if pair.Old == pair.New {
			return nil, fmt.Errorf("verification-command replacement must change %q", pair.Old)
		}
		if seen[pair.Old] {
			return nil, fmt.Errorf("duplicate old verification command %q", pair.Old)
		}
		seen[pair.Old] = true
		result = append(result, pair)
	}
	return result, nil
}

func trimmedNonEmpty(values []string) []string {
	var result []string
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

// AmendSlice records one operator amendment of a pending or blocked slice's
// contract through the mutation journal. It never changes slice status,
// blocker notes, approval, or execution boundaries.
func (r *PlanRecord) AmendSlice(sliceID string, request SliceAmendmentRequest, now time.Time) error {
	return r.apply(amendSliceMutation(sliceID, request, now))
}

func (r *PlanRecord) SkipSlice(sliceID string, now time.Time) error {
	return r.apply(skipSliceMutation(sliceID, now))
}

func (r *PlanRecord) ReorderPendingSlices(pendingOrder []string, now time.Time) error {
	return r.apply(reorderPendingSlicesMutation(pendingOrder, now))
}

// Abandon records an intentional terminal outcome without changing slice,
// review, transaction, Git, workspace, or timing evidence. An abandoned record
// keeps its first event as the authoritative reason and timestamp.
func (r *PlanRecord) Abandon(reason string, abandonedAt time.Time) error {
	if err := ValidateAbandonmentReason(reason); err != nil {
		return err
	}
	if abandonedAt.IsZero() {
		return fmt.Errorf("abandonment timestamp is required")
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	abandonedAt = abandonedAt.UTC()
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		if detail.State.Status == StatusAbandoned && ProjectAbandonment(detail.Events) != nil {
			return nil, nil
		}
		if err := requireAbandonable(detail); err != nil {
			return nil, err
		}

		detail.State.Status = StatusAbandoned
		if ProjectAbandonment(detail.Events) != nil {
			return nil, nil
		}
		return []Event{{
			Type: EventTypePlanAbandoned, Timestamp: abandonedAt, PlanID: detail.State.Plan.ID,
			Reason: reason, Message: "Plan abandoned",
		}}, nil
	})
}

// storeOrDefault returns the record's store (defaulting to the file-backed
// store) after validating the record's essential fields. It is the shared guard
// for PlanRecord operations that write selected artifacts directly.
func (r *PlanRecord) storeOrDefault() (artifactMutationStore, error) {
	if r == nil {
		return nil, fmt.Errorf("plan record is nil")
	}
	if r.detail == nil {
		return nil, fmt.Errorf("plan detail is nil")
	}
	if r.dir == "" {
		return nil, fmt.Errorf("plan directory is required")
	}
	if r.store != nil {
		return r.store, nil
	}
	return fileArtifactStore{}, nil
}

// PersistState writes the record's current in-memory state to the artifact
// directory without any lifecycle transition or event. Use this for incremental
// metadata stamps (workspace preparation milestones, starting-branch recording)
// that only update state.json and generate no events.
func (r *PlanRecord) PersistState() error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateUpdate(store, r.stateBaseline(), r.detail.State, nil)
}

// persistStateChanges persists state edits made through changes. Reapplying the
// typed intent after a stale-record rebase prevents a concurrent settled value
// from overriding an explicit clear or replacement.
func (r *PlanRecord) persistStateChanges(changes *artifactChangeSet) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	if changes == nil || changes.detail != r.detail {
		return fmt.Errorf("artifact change set is not bound to this plan record")
	}
	return r.applyStateUpdate(store, r.stateBaseline(), r.detail.State, changes)
}

// RecordFinalVerification stamps repository-wide verification state and its
// activity timestamps, then persists state.json without exposing artifact
// layout or timestamp-field selection to the caller.
func (r *PlanRecord) RecordFinalVerification(verification FinalVerification) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	err = r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		if err := markFinalVerification(detail, verification); err != nil {
			return nil, err
		}
		if err := changes.replaceFinalVerification(*detail.State.Plan.FinalVerification); err != nil {
			return nil, err
		}
		return nil, nil
	})
	if err != nil {
		_ = markFinalVerification(r.detail, verification)
	}
	return err
}

// PersistArtifacts writes the record's current state and slices to the artifact
// directory without any lifecycle transition or event. Both targets settle
// through the same recoverable journal used by lifecycle mutations.
func (r *PlanRecord) PersistArtifacts() error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	err = applyArtifactMutationPreservingDetail(store, r.dir, r.detail, r.baseline, func(detail *PlanDetail) (lifecycleMutation, error) {
		return lifecycleMutation{State: detail.State, Slices: detail.Slices}, nil
	})
	if err == nil {
		r.advanceBaseline()
	}
	return err
}

// RecordStartingBranch persists the resolved current-checkout branch as both
// repository metadata and the prepared workspace identity consumed by run
// packets. The fields remain separate so later workspace preparation can
// diverge without changing repository metadata.
func (r *PlanRecord) RecordStartingBranch(branch string) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	baseline := r.stateBaseline()
	r.detail.State.Repo.Branch = branch
	if r.detail.State.Workspace == nil {
		r.detail.State.Workspace = &Workspace{}
	}
	r.detail.State.Workspace.Branch = branch
	return r.applyStateUpdate(store, baseline, r.detail.State, nil)
}

// markWorkspacePreparing applies the in-memory preparing milestone without
// changing dependency or rebase transaction evidence.
func markWorkspacePreparing(detail *PlanDetail, request WorkspacePreparingRequest) error {
	if detail == nil {
		return fmt.Errorf("plan detail is nil")
	}
	if detail.State.Workspace == nil {
		detail.State.Workspace = &Workspace{}
	}
	workspace := detail.State.Workspace
	workspace.Strategy = request.Strategy
	workspace.Root = request.Root
	workspace.Path = request.Path
	workspace.Branch = request.Branch
	workspace.BaseBranch = request.BaseBranch
	workspace.BaseSHA = request.BaseSHA
	workspace.BaseCurrentSHA = request.BaseCurrentSHA
	workspace.BaseStatus = request.BaseStatus
	workspace.HeadSHA = request.HeadSHA
	workspace.RefreshStatus = request.RefreshStatus
	workspace.RebaseStatus = request.RebaseStatus
	workspace.LifecycleStatus = WorkspaceStatusPreparing
	recordedAt := request.RecordedAt.UTC()
	if request.Created && workspace.Timing.CreatedAt == nil {
		workspace.Timing.CreatedAt = &recordedAt
	}
	workspace.Timing.LastActivityAt = &recordedAt
	return nil
}

// markWorkspaceDependencyFailure applies a failed dependency attempt while
// preserving the fingerprint from the last successful installation.
func markWorkspaceDependencyFailure(detail *PlanDetail, request WorkspaceDependencyFailureRequest) error {
	if detail == nil {
		return fmt.Errorf("plan detail is nil")
	}
	if detail.State.Workspace == nil {
		detail.State.Workspace = &Workspace{}
	}
	workspace := detail.State.Workspace
	workspace.DependencyPreparation = request.Status
	workspace.DependencyCommand = request.Command
	workspace.DependencyStartedAt = cloneTimePointer(request.StartedAt)
	workspace.DependencyCompletedAt = cloneTimePointer(request.CompletedAt)
	if request.Failure != "" {
		workspace.DependencyFailure = request.Failure
	}
	workspace.LifecycleStatus = WorkspaceStatusFailed
	return nil
}

// markWorkspaceReady applies dependency evidence and the ready milestone.
func markWorkspaceReady(detail *PlanDetail, request WorkspaceReadyRequest) error {
	if detail == nil {
		return fmt.Errorf("plan detail is nil")
	}
	if request.ClearDependencyFailure && request.DependencyFailure != "" {
		return fmt.Errorf("workspace ready request cannot replace and clear dependency failure")
	}
	if request.ClearDependencyFingerprint && request.DependencyFingerprint != "" {
		return fmt.Errorf("workspace ready request cannot replace and clear dependency fingerprint")
	}
	if detail.State.Workspace == nil {
		detail.State.Workspace = &Workspace{}
	}
	workspace := detail.State.Workspace
	workspace.DependencyPreparation = request.DependencyStatus
	workspace.DependencyCommand = request.DependencyCommand
	workspace.DependencyStartedAt = cloneTimePointer(request.DependencyStartedAt)
	workspace.DependencyCompletedAt = cloneTimePointer(request.DependencyCompletedAt)
	switch {
	case request.ClearDependencyFailure:
		workspace.DependencyFailure = ""
	case request.DependencyFailure != "":
		workspace.DependencyFailure = request.DependencyFailure
	}
	switch {
	case request.ClearDependencyFingerprint:
		workspace.DependencyFingerprint = ""
	case request.DependencyFingerprint != "":
		workspace.DependencyFingerprint = request.DependencyFingerprint
	}
	workspace.LifecycleStatus = WorkspaceStatusReady
	preparedAt := request.PreparedAt.UTC()
	workspace.Timing.PreparedAt = &preparedAt
	workspace.Timing.LastActivityAt = &preparedAt
	return nil
}

func cloneTimePointer(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}

// RecordWorkspacePreparing refreshes settled state and records only the
// workspace identity, Git boundary, and preparing timing milestone.
func (r *PlanRecord) RecordWorkspacePreparing(request WorkspacePreparingRequest) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		return nil, markWorkspacePreparing(detail, request)
	})
}

// RecordWorkspaceDependencyFailure refreshes settled state and records one hard
// dependency failure without replacing successful fingerprint evidence.
func (r *PlanRecord) RecordWorkspaceDependencyFailure(request WorkspaceDependencyFailureRequest) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		return nil, markWorkspaceDependencyFailure(detail, request)
	})
}

// RecordWorkspaceReady refreshes settled state and records the ready milestone,
// including explicit preserve, replace, or clear dependency evidence semantics.
func (r *PlanRecord) RecordWorkspaceReady(request WorkspaceReadyRequest) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		if request.ClearDependencyFailure {
			changes.ClearWorkspaceDependencyFailure()
		}
		if request.ClearDependencyFingerprint {
			changes.ClearWorkspaceDependencyFingerprint()
		}
		return nil, markWorkspaceReady(detail, request)
	})
}

// WorkspaceCleanedRequest records when Git worktree removal completed.
type WorkspaceCleanedRequest struct {
	CleanedAt time.Time
}

// RecordWorkspaceCleaned settles cleanup without replacing workspace provenance.
func (r *PlanRecord) RecordWorkspaceCleaned(request WorkspaceCleanedRequest) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		workspace := detail.State.Workspace
		if workspace == nil {
			return nil, fmt.Errorf("plan %s has no workspace to mark cleaned", detail.State.Plan.ID)
		}
		cleanedAt := request.CleanedAt.UTC()
		workspace.LifecycleStatus = WorkspaceStatusCleaned
		workspace.CleanupStatus = WorkspaceCleanupStatusDone
		workspace.Timing.CleanedAt = &cleanedAt
		workspace.Timing.LastActivityAt = &cleanedAt
		return nil, nil
	})
}

// AdvanceWorkspaceHead advances the durable workspace HEAD only from the exact
// branch and HEAD inspected by the caller. An exact postimage is an idempotent
// success so recovery can safely retry a journaled mutation.
func (r *PlanRecord) AdvanceWorkspaceHead(expectedBranch, expectedHead, newHead string) error {
	if expectedBranch == "" {
		return fmt.Errorf("workspace head advance requires an expected branch")
	}
	for label, value := range map[string]string{
		"expected branch": expectedBranch,
		"expected head":   expectedHead,
		"new head":        newHead,
	} {
		if len(value) > maxWorkspaceHeadAdvanceValueBytes {
			return fmt.Errorf("workspace head advance %s exceeds %d bytes", label, maxWorkspaceHeadAdvanceValueBytes)
		}
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		workspace := detail.State.Workspace
		if workspace == nil {
			return nil, fmt.Errorf("plan %s has no workspace head to advance", detail.State.Plan.ID)
		}
		if workspace.Branch != expectedBranch {
			return nil, fmt.Errorf("plan %s workspace branch changed: expected %q, got %q", detail.State.Plan.ID, expectedBranch, workspace.Branch)
		}
		switch workspace.HeadSHA {
		case newHead:
			return nil, nil
		case expectedHead:
			workspace.HeadSHA = newHead
			if detail.State.Plan.FinalizationFailure != nil {
				changes.ClearPlanFinalizationFailure()
			}
			return nil, nil
		default:
			return nil, fmt.Errorf("plan %s workspace head changed: expected %q, got %q", detail.State.Plan.ID, expectedHead, workspace.HeadSHA)
		}
	})
}

// RecordWorkspaceRebaseIntent durably records the exact boundary required to
// recover a workspace rebase. An exact retry is idempotent; a different live
// transaction must not overwrite unsettled intent.
func (r *PlanRecord) RecordWorkspaceRebaseIntent(intent WorkspaceRebaseIntent) error {
	if err := validateWorkspaceRebaseIntent(intent); err != nil {
		return err
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		if detail.State.Workspace == nil {
			detail.State.Workspace = &Workspace{}
		}
		if existing := detail.State.Workspace.RebaseIntent; existing != nil {
			if *existing == intent {
				return nil, nil
			}
			return nil, fmt.Errorf("plan %s has a conflicting workspace rebase intent", detail.State.Plan.ID)
		}
		stored := intent
		detail.State.Workspace.RebaseIntent = &stored
		return nil, nil
	})
}

// SettleWorkspaceRebase atomically replaces the workspace boundary and status
// associated with an exact durable intent, then explicitly clears that intent.
func (r *PlanRecord) SettleWorkspaceRebase(expected WorkspaceRebaseIntent, settlement WorkspaceRebaseSettlement) error {
	if err := validateWorkspaceRebaseIntent(expected); err != nil {
		return err
	}
	if err := validateWorkspaceRebaseSettlement(expected, settlement); err != nil {
		return err
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		if detail.State.Workspace == nil || detail.State.Workspace.RebaseIntent == nil {
			return nil, fmt.Errorf("plan %s has no workspace rebase intent to settle", detail.State.Plan.ID)
		}
		if *detail.State.Workspace.RebaseIntent != expected {
			return nil, fmt.Errorf("plan %s workspace rebase intent changed; reload and retry", detail.State.Plan.ID)
		}
		workspace := detail.State.Workspace
		workspace.Branch = settlement.Branch
		workspace.BaseSHA = settlement.BaseSHA
		workspace.BaseCurrentSHA = settlement.BaseCurrentSHA
		workspace.HeadSHA = settlement.HeadSHA
		workspace.BaseStatus = settlement.BaseStatus
		workspace.RefreshStatus = settlement.RefreshStatus
		workspace.RebaseStatus = settlement.RebaseStatus
		workspace.LifecycleStatus = settlement.LifecycleStatus
		changes.ClearWorkspaceRebaseIntent()
		return nil, nil
	})
}

func validateWorkspaceRebaseSettlement(intent WorkspaceRebaseIntent, settlement WorkspaceRebaseSettlement) error {
	if settlement.Branch != intent.Branch {
		return fmt.Errorf("workspace rebase settlement branch %q does not match intent branch %q", settlement.Branch, intent.Branch)
	}
	if settlement.BaseSHA != intent.NewBaseSHA || settlement.BaseCurrentSHA != intent.NewBaseSHA {
		return fmt.Errorf("workspace rebase settlement base does not match intent new base")
	}
	if !isSHALike(settlement.HeadSHA) {
		return fmt.Errorf("workspace rebase settlement requires a valid head SHA")
	}
	for label, value := range map[string]string{"base status": settlement.BaseStatus, "refresh status": settlement.RefreshStatus, "rebase status": settlement.RebaseStatus, "lifecycle status": settlement.LifecycleStatus} {
		if strings.TrimSpace(value) == "" || value != strings.TrimSpace(value) || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("workspace rebase settlement requires a valid %s", label)
		}
	}
	return nil
}

// ClearWorkspaceRebaseIntent clears only the exact intent inspected by the
// caller, so stale recovery cannot erase a newer transaction.
func (r *PlanRecord) ClearWorkspaceRebaseIntent(expected WorkspaceRebaseIntent) error {
	if err := validateWorkspaceRebaseIntent(expected); err != nil {
		return err
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		if detail.State.Workspace == nil || detail.State.Workspace.RebaseIntent == nil {
			return nil, nil
		}
		if *detail.State.Workspace.RebaseIntent != expected {
			return nil, fmt.Errorf("plan %s workspace rebase intent changed; reload and retry", detail.State.Plan.ID)
		}
		changes.ClearWorkspaceRebaseIntent()
		return nil, nil
	})
}

func validateWorkspaceRebaseIntent(intent WorkspaceRebaseIntent) error {
	for label, value := range map[string]string{"branch": intent.Branch, "base branch": intent.BaseBranch} {
		if strings.TrimSpace(value) == "" || value != strings.TrimSpace(value) || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("workspace rebase intent requires a valid %s", label)
		}
	}
	for label, value := range map[string]string{"old head SHA": intent.OldHeadSHA, "old base SHA": intent.OldBaseSHA, "new base SHA": intent.NewBaseSHA} {
		if !isSHALike(value) {
			return fmt.Errorf("workspace rebase intent requires a valid %s", label)
		}
	}
	if intent.CommitCount < 0 {
		return fmt.Errorf("workspace rebase intent commit count cannot be negative")
	}
	if !validCommitSeriesFingerprint(intent.CommitSeriesFingerprint) {
		return fmt.Errorf("workspace rebase intent requires a valid versioned commit-series fingerprint")
	}
	if intent.CreatedAt.IsZero() || intent.CreatedAt.Location() != time.UTC {
		return fmt.Errorf("workspace rebase intent requires a non-zero UTC creation time")
	}
	return nil
}

func isSHALike(value string) bool {
	if value != strings.TrimSpace(value) || len(value) < 7 || len(value) > 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validCommitSeriesFingerprint(value string) bool {
	prefix := ""
	for _, supported := range []string{"v1:sha256:", "v2:sha256:", "v3:sha256:", "v4:sha256:", "v5:sha256:"} {
		if strings.HasPrefix(value, supported) {
			prefix = supported
			break
		}
	}
	if prefix == "" || len(value) != len(prefix)+64 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, prefix))
	return err == nil && value == strings.ToLower(value)
}

// RecordPRFeedbackTriage atomically persists one stable classification for the
// current pull-request thread set and appends its lifecycle event. A retry for
// the same thread IDs retains the first result without appending another event.
func (r *PlanRecord) RecordPRFeedbackTriage(result PRFeedbackTriageResult, triagedAt time.Time) error {
	if len(result) == 0 {
		return fmt.Errorf("pull request feedback triage requires at least one thread")
	}
	for threadID, entry := range result {
		if strings.TrimSpace(threadID) == "" {
			return fmt.Errorf("pull request feedback triage contains an empty thread node ID")
		}
		if strings.TrimSpace(entry.Kind) == "" || strings.TrimSpace(entry.Rationale) == "" {
			return fmt.Errorf("pull request feedback triage for thread %q requires kind and rationale", threadID)
		}
	}
	if triagedAt.IsZero() {
		return fmt.Errorf("pull request feedback triage requires a timestamp")
	}
	result = clonePRFeedbackTriageResult(result)
	triagedAt = triagedAt.UTC()

	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		if samePRFeedbackThreadSet(detail.State.Plan.PRFeedbackTriage, result) {
			return nil, nil
		}
		detail.State.Plan.PRFeedbackTriage = clonePRFeedbackTriageResult(result)
		detail.State.UpdatedAt = triagedAt
		detail.State.Plan.Timing.LastActivityAt = &triagedAt
		event := Event{
			Type:             EventTypePRFeedbackTriaged,
			Timestamp:        triagedAt,
			PlanID:           detail.State.Plan.ID,
			PRFeedbackTriage: clonePRFeedbackTriageResult(result),
			Message:          "Pull request feedback triaged",
		}
		return []Event{event}, nil
	})
}

// RecordAutomaticReworkStop appends a stop decision without changing plan
// state, review, or slices. Equivalent evidence is recorded at most once.
func (r *PlanRecord) RecordAutomaticReworkStop(evidence AutomaticReworkStop) error {
	if err := evidence.Validate(); err != nil {
		return err
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		event := automaticReworkStopEvent(detail.State.Plan.ID, evidence)
		if semanticEventsWereRecorded(detail.Events, []Event{event}) {
			return nil, nil
		}
		return []Event{event}, nil
	})
}

func automaticReworkStopEvent(planID string, evidence AutomaticReworkStop) Event {
	return WithInterventionAttribution(Event{
		Type: EventTypeReworkStopped, Timestamp: evidence.StoppedAt, PlanID: planID,
		Round: evidence.Round, Attempts: evidence.Attempts, Fingerprint: evidence.Fingerprint,
		Reason: evidence.Reason, Message: evidence.Reason,
	}, "automatic", "rework_stop")
}

// ReopenFromPullRequest atomically appends pull-request rework slices and
// records the corresponding triaged change thread IDs as consumed. Consumption
// evidence is append-only and independent of later triage snapshots.
func (r *PlanRecord) ReopenFromPullRequest(newSlices []Slice, consumedThreadIDs []string, now time.Time) error {
	if len(consumedThreadIDs) == 0 {
		return fmt.Errorf("pull request feedback reopen requires at least one consumed thread")
	}
	threadIDs := append([]string(nil), consumedThreadIDs...)
	seen := make(map[string]struct{}, len(threadIDs))
	for _, threadID := range threadIDs {
		if strings.TrimSpace(threadID) == "" || threadID != strings.TrimSpace(threadID) {
			return fmt.Errorf("pull request feedback reopen contains an invalid thread node ID")
		}
		if _, duplicate := seen[threadID]; duplicate {
			return fmt.Errorf("pull request feedback reopen contains duplicate thread node ID %q", threadID)
		}
		seen[threadID] = struct{}{}
	}
	slices.Sort(threadIDs)

	round := reworkRoundOfSlices(newSlices)

	return r.apply(func(detail *PlanDetail) (lifecycleMutation, error) {
		expected := []Event{WithInterventionAttribution(planReopenedEvent(detail.State.Plan.ID, now), "operator", "rework_pr")}
		if round > 0 {
			expected = append(expected, pullRequestReworkRoundEvent(detail.State.Plan.ID, round, now))
		}
		if semanticEventsWereRecorded(detail.Events, expected) && reopenPostconditionMatches(detail, newSlices) && prFeedbackThreadsConsumed(detail.State.Plan.PRFeedbackConsumedThreadIDs, threadIDs) {
			return unchangedLifecycleMutation(detail), nil
		}
		return applyLifecycleMutation(detail, func(changes *artifactChangeSet) ([]Event, error) {
			for _, threadID := range threadIDs {
				entry, ok := detail.State.Plan.PRFeedbackTriage[threadID]
				if !ok {
					return nil, fmt.Errorf("pull request feedback thread %q has no persisted triage", threadID)
				}
				if strings.TrimSpace(entry.Kind) != "change" {
					return nil, fmt.Errorf("pull request feedback thread %q is triaged as %q, not change", threadID, entry.Kind)
				}
				if slices.Contains(detail.State.Plan.PRFeedbackConsumedThreadIDs, threadID) {
					return nil, fmt.Errorf("pull request feedback thread %q was already consumed", threadID)
				}
			}
			event, err := reopen(detail, changes, newSlices, now)
			if err != nil {
				return nil, err
			}
			event = WithInterventionAttribution(event, "operator", "rework_pr")
			detail.State.Plan.PRFeedbackConsumedThreadIDs = append(detail.State.Plan.PRFeedbackConsumedThreadIDs, threadIDs...)
			if round <= 0 {
				return []Event{event}, nil
			}
			return []Event{event, pullRequestReworkRoundEvent(detail.State.Plan.ID, round, now)}, nil
		})
	})
}

// reworkRoundOfSlices reports the round encoded in generated rework slice IDs,
// or zero when the slices carry no durable round encoding.
func reworkRoundOfSlices(newSlices []Slice) int {
	round := 0
	for _, slice := range newSlices {
		if encoded := ReworkRoundFromSliceID(slice.ID); encoded > round {
			round = encoded
		}
	}
	return round
}

func prFeedbackThreadsConsumed(consumed []string, threadIDs []string) bool {
	for _, threadID := range threadIDs {
		if !slices.Contains(consumed, threadID) {
			return false
		}
	}
	return true
}

func samePRFeedbackThreadSet(left, right PRFeedbackTriageResult) bool {
	if len(left) != len(right) {
		return false
	}
	for threadID := range left {
		if _, ok := right[threadID]; !ok {
			return false
		}
	}
	return true
}

// RecordFinalizationFailure atomically records current bounded failure
// evidence and its append-only lifecycle event. An exact retry is idempotent;
// different evidence must first be safely superseded by an explicit clear or a
// lifecycle mutation that replaces its review/head boundary.
func (r *PlanRecord) RecordFinalizationFailure(failure FinalizationFailure) error {
	failure.FailedAt = failure.FailedAt.UTC()
	if err := failure.Validate(); err != nil {
		return err
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		if existing := detail.State.Plan.FinalizationFailure; existing != nil {
			if *existing == failure {
				return nil, nil
			}
			return nil, fmt.Errorf("plan %s has conflicting finalization failure evidence", detail.State.Plan.ID)
		}
		detail.State.Plan.FinalizationFailure = cloneFinalizationFailure(&failure)
		detail.State.UpdatedAt = failure.FailedAt
		detail.State.Plan.Timing.LastActivityAt = new(failure.FailedAt)
		event := Event{
			Type: EventTypeFinalizationFailed, Timestamp: failure.FailedAt, PlanID: detail.State.Plan.ID,
			FinalizationFailure: cloneFinalizationFailure(&failure), Message: "Plan finalization failed",
		}
		return []Event{event}, nil
	})
}

// ReplaceFinalizationFailure atomically supersedes exact current evidence at
// the same durable boundary. An interrupted retry recognizes the replacement
// as its postcondition, while a concurrent change fails the compare-and-swap.
func (r *PlanRecord) ReplaceFinalizationFailure(expected, replacement FinalizationFailure) error {
	expected.FailedAt = expected.FailedAt.UTC()
	if err := expected.Validate(); err != nil {
		return fmt.Errorf("expected finalization failure: %w", err)
	}
	replacement.FailedAt = replacement.FailedAt.UTC()
	if err := replacement.Validate(); err != nil {
		return fmt.Errorf("replacement finalization failure: %w", err)
	}
	if !sameFinalizationFailureBoundary(expected, replacement) {
		return fmt.Errorf("replacement finalization failure must preserve the durable boundary")
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		existing := detail.State.Plan.FinalizationFailure
		if existing != nil && *existing == replacement {
			return nil, nil
		}
		if existing == nil || *existing != expected {
			return nil, fmt.Errorf("plan %s finalization failure evidence changed; reload and retry", detail.State.Plan.ID)
		}
		detail.State.Plan.FinalizationFailure = cloneFinalizationFailure(&replacement)
		detail.State.UpdatedAt = replacement.FailedAt
		detail.State.Plan.Timing.LastActivityAt = new(replacement.FailedAt)
		return []Event{
			WithInterventionAttribution(Event{
				Type: EventTypeFinalizationFailureCleared, Timestamp: replacement.FailedAt, PlanID: detail.State.Plan.ID,
				FinalizationFailure: cloneFinalizationFailure(existing), Message: "Plan finalization failure cleared",
			}, "automatic", "finalization_recovery"),
			{
				Type: EventTypeFinalizationFailed, Timestamp: replacement.FailedAt, PlanID: detail.State.Plan.ID,
				FinalizationFailure: cloneFinalizationFailure(&replacement), Message: "Plan finalization failed",
			},
		}, nil
	})
}

func sameFinalizationFailureBoundary(left, right FinalizationFailure) bool {
	return left.Phase == right.Phase &&
		left.Branch == right.Branch && left.HeadSHA == right.HeadSHA &&
		left.ReviewBase == right.ReviewBase && left.ReviewHead == right.ReviewHead
}

// ClearFinalizationFailure clears only the exact evidence inspected by the
// caller and records that supersession. Failure evidence itself grants no
// authority to call this operation.
func (r *PlanRecord) ClearFinalizationFailure(expected FinalizationFailure, clearedAt time.Time) error {
	expected.FailedAt = expected.FailedAt.UTC()
	if err := expected.Validate(); err != nil {
		return err
	}
	if clearedAt.IsZero() {
		return fmt.Errorf("finalization failure clear timestamp is required")
	}
	clearedAt = clearedAt.UTC()
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		existing := detail.State.Plan.FinalizationFailure
		if existing == nil {
			return nil, nil
		}
		if *existing != expected {
			return nil, fmt.Errorf("plan %s finalization failure evidence changed; reload and retry", detail.State.Plan.ID)
		}
		changes.ClearPlanFinalizationFailure()
		detail.State.UpdatedAt = clearedAt
		detail.State.Plan.Timing.LastActivityAt = new(clearedAt)
		event := WithInterventionAttribution(Event{
			Type: EventTypeFinalizationFailureCleared, Timestamp: clearedAt, PlanID: detail.State.Plan.ID,
			FinalizationFailure: cloneFinalizationFailure(existing), Message: "Plan finalization failure cleared",
		}, "automatic", "finalization_recovery")
		return []Event{event}, nil
	})
}

// RecordPullRequestIntent persists an uncertain PR creation attempt. Number and
// URL are the ownership evidence used by recovery; branch/head-only values are
// retained for compatibility but must not authorize remote metadata mutation.
func (r *PlanRecord) RecordPullRequestIntent(pr PullRequest, branch, headSHA string) error {
	pr.Branch = strings.TrimSpace(branch)
	pr.HeadSHA = strings.TrimSpace(headSHA)
	hasNumber := pr.Number > 0
	hasURL := strings.TrimSpace(pr.URL) != ""
	if pr.Number < 0 || hasNumber != hasURL || (!hasNumber && !pr.CreatedAt.IsZero()) || pr.Branch == "" || pr.HeadSHA == "" {
		return fmt.Errorf("pull request intent requires branch and head SHA, with number and URL set together and creation time only when identity is known")
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		if existing := detail.State.Plan.PullRequestIntent; existing != nil {
			if *existing == pr {
				return nil, nil
			}
			if !pullRequestHasIdentity(*existing) && pullRequestIntentMatchesRun(*existing, pr.Branch, pr.HeadSHA) && pullRequestHasIdentity(pr) {
				detail.State.Plan.PullRequestIntent = clonePullRequest(&pr)
				return nil, nil
			}
			return nil, fmt.Errorf("plan %s has a conflicting pull request intent", detail.State.Plan.ID)
		}
		if err := requireCurrentFinalApproval(detail, pr.HeadSHA); err != nil {
			return nil, err
		}
		detail.State.Plan.PullRequestIntent = clonePullRequest(&pr)
		return nil, nil
	})
}

func pullRequestHasIdentity(pr PullRequest) bool {
	return pr.Number > 0 && strings.TrimSpace(pr.URL) != ""
}

func pullRequestIntentMatchesRun(intent PullRequest, branch, headSHA string) bool {
	return intent.Branch == strings.TrimSpace(branch) && intent.HeadSHA == strings.TrimSpace(headSHA)
}

// RecordPullRequest stamps pull request metadata onto state, updates workspace
// tracking fields, clears matching partial-creation intent, and appends a
// pull_request_created event. When it completes the matching approved-review
// evidence, the same mutation completes the plan.
func (r *PlanRecord) RecordPullRequest(pr PullRequest, branch, headSHA string) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		if detail.State.Plan.PullRequestIntent == nil {
			if err := requireCurrentFinalApproval(detail, headSHA); err != nil {
				return nil, err
			}
		}
		pr.Branch = branch
		pr.HeadSHA = headSHA
		if intent := detail.State.Plan.PullRequestIntent; intent != nil {
			matches := pullRequestIntentMatchesRun(*intent, branch, headSHA)
			if pullRequestHasIdentity(*intent) {
				matches = *intent == pr
			}
			if !matches {
				return nil, fmt.Errorf("plan %s pull request does not match recorded intent", detail.State.Plan.ID)
			}
		}
		detail.State.Plan.PullRequest = &pr
		detail.State.Plan.PullRequestIntent = nil
		if detail.State.Plan.FinalizationFailure != nil {
			changes.ClearPlanFinalizationFailure()
		}
		if detail.State.Workspace == nil {
			detail.State.Workspace = &Workspace{}
		}
		detail.State.Workspace.Branch = branch
		detail.State.Workspace.HeadSHA = headSHA
		detail.State.Workspace.PushedSHA = headSHA
		if sliceWorkSettled(detail) && !PlanIsMerged(detail.Events) {
			detail.State.Status = reviewProjectedStatus(CurrentReview(detail))
			if PlanIsPullRequestComplete(detail) {
				detail.State.Status = StatusCompleted
			}
		}
		detail.State.UpdatedAt = pr.CreatedAt
		detail.State.Plan.Timing.LastActivityAt = &pr.CreatedAt
		event := Event{Type: EventTypePullRequestCreated, Timestamp: pr.CreatedAt, PlanID: detail.State.Plan.ID, PullRequest: &pr, Message: "Pull request created"}
		return []Event{event}, nil
	})
}

// RecordSingleMergeCommitIntent persists the exact squash transaction boundary
// before Tao checks out or mutates the default branch. Matching retries are
// idempotent; callers must explicitly clear a stale source intent first.
func (r *PlanRecord) RecordSingleMergeCommitIntent(intent SingleMergeCommitIntent) error {
	if err := validateSingleMergeCommitIntent(intent); err != nil {
		return err
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		existing := detail.State.Plan.MergeCommitIntent
		if existing != nil {
			if reflect.DeepEqual(*existing, intent) {
				return nil, nil
			}
			return nil, fmt.Errorf("plan %s has a conflicting single-merge commit intent", detail.State.Plan.ID)
		}
		if err := requireCurrentFinalApproval(detail, intent.SourceHead); err != nil {
			return nil, err
		}
		detail.State.Plan.MergeCommitIntent = cloneSingleMergeCommitIntent(&intent)
		return nil, nil
	})
}

// RecordSingleMergeResolution adds a validated pre-mutation request to the
// exact intent inspected by the caller. An exact post-write retry is a no-op.
func (r *PlanRecord) RecordSingleMergeResolution(expected SingleMergeCommitIntent, resolution SingleMergeResolution) error {
	if expected.Resolution != nil {
		return fmt.Errorf("single-merge resolution recording requires an intent without resolution evidence")
	}
	if err := validateSingleMergeResolutionCandidate(expected, resolution); err != nil {
		return err
	}
	if resolution.Phase != SingleMergeResolutionPhaseRequested {
		return fmt.Errorf("single-merge resolution must begin in requested phase")
	}
	return r.mutateSingleMergeResolution(expected, resolution, singleMergeResolutionRecord)
}

// AdvanceSingleMergeResolution advances one exact durable phase. Earlier phase
// evidence is immutable, and an exact retry after a successful write is a no-op.
func (r *PlanRecord) AdvanceSingleMergeResolution(expected SingleMergeCommitIntent, next SingleMergeResolution) error {
	if next.Phase == SingleMergeResolutionPhaseRolledBack {
		return fmt.Errorf("single-merge resolution rollback requires exact rollback settlement")
	}
	if expected.Resolution == nil {
		return fmt.Errorf("single-merge resolution advancement requires expected resolution evidence")
	}
	if err := validateSingleMergeCommitIntent(expected); err != nil {
		return err
	}
	if err := validateSingleMergeResolutionCandidate(expected, next); err != nil {
		return err
	}
	if err := validateSingleMergeResolutionTransition(*expected.Resolution, next); err != nil {
		return err
	}
	return r.mutateSingleMergeResolution(expected, next, singleMergeResolutionAdvance)
}

// SettleSingleMergeResolutionRollback records that Git was restored to the
// exact durable parent after a committed or reviewed integration failed. The
// append-only event retains diagnostics after lifecycle operations supersede
// the inactive intent.
func (r *PlanRecord) SettleSingleMergeResolutionRollback(expected SingleMergeCommitIntent, settled SingleMergeResolution) error {
	if expected.Resolution == nil {
		return fmt.Errorf("single-merge resolution rollback settlement requires expected resolution evidence")
	}
	if settled.Phase != SingleMergeResolutionPhaseRolledBack {
		return fmt.Errorf("single-merge resolution rollback settlement requires rolled_back phase")
	}
	if err := validateSingleMergeCommitIntent(expected); err != nil {
		return err
	}
	if err := validateSingleMergeResolutionCandidate(expected, settled); err != nil {
		return err
	}
	if err := validateSingleMergeResolutionTransition(*expected.Resolution, settled); err != nil {
		return err
	}
	return r.mutateSingleMergeResolution(expected, settled, singleMergeResolutionRollback)
}

// RearmSingleMergeResolution compare-and-sets the exact provisional request
// after the caller has independently proved both pre-acceptance and exact Git
// rollback. It clears only resolution request authority and retains a bounded,
// non-authoritative diagnostic event.
func (r *PlanRecord) RearmSingleMergeResolution(expected SingleMergeCommitIntent, failure SingleMergeStartupFailure) error {
	if expected.Resolution == nil || expected.Resolution.Phase != SingleMergeResolutionPhaseRequested {
		return fmt.Errorf("single-merge resolution rearm requires exact requested evidence")
	}
	if err := validateSingleMergeCommitIntent(expected); err != nil {
		return err
	}
	if err := failure.Validate(); err != nil {
		return err
	}
	if failure.FailedAt.Before(expected.Resolution.RequestedAt) {
		return fmt.Errorf("single-merge startup failure predates its request")
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		existing := detail.State.Plan.MergeCommitIntent
		if existing == nil {
			return nil, fmt.Errorf("plan %s has no single-merge commit intent", detail.State.Plan.ID)
		}
		if !reflect.DeepEqual(existing, &expected) {
			return nil, fmt.Errorf("plan %s single-merge resolution evidence changed; reload and retry", detail.State.Plan.ID)
		}
		changes.ClearSingleMergeResolution()
		event := Event{
			Type: EventTypeSingleMergeRearmed, Timestamp: failure.FailedAt,
			PlanID: detail.State.Plan.ID, SingleMergeResolution: projectSingleMergeResolutionEvent(expected.Resolution),
			SingleMergeStartup: &failure, Reason: string(failure.Capability),
			Message: "Single-plan merge resolution rearmed after proven pre-acceptance failure",
		}
		event = WithInterventionAttribution(event, "automatic", "merge_rearm")
		if err := validateSingleMergeResolutionEventSize(event); err != nil {
			return nil, err
		}
		return []Event{event}, nil
	})
}

// ReplaceSingleMergeResolution compare-and-sets only requested, pre-mutation
// evidence. Resolved or committed authority must be advanced or settled.
func (r *PlanRecord) ReplaceSingleMergeResolution(expected SingleMergeCommitIntent, replacement SingleMergeResolution) error {
	if expected.Resolution == nil || expected.Resolution.Phase != SingleMergeResolutionPhaseRequested {
		return fmt.Errorf("only requested single-merge resolution evidence can be replaced")
	}
	if replacement.Phase != SingleMergeResolutionPhaseRequested {
		return fmt.Errorf("single-merge resolution replacement must remain in requested phase")
	}
	if err := validateSingleMergeCommitIntent(expected); err != nil {
		return err
	}
	if err := validateSingleMergeResolutionCandidate(expected, replacement); err != nil {
		return err
	}
	return r.mutateSingleMergeResolution(expected, replacement, singleMergeResolutionReplace)
}

type singleMergeResolutionMutation uint8

const (
	singleMergeResolutionRecord singleMergeResolutionMutation = iota
	singleMergeResolutionAdvance
	singleMergeResolutionReplace
	singleMergeResolutionRollback
)

func (r *PlanRecord) mutateSingleMergeResolution(expected SingleMergeCommitIntent, next SingleMergeResolution, kind singleMergeResolutionMutation) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		existing := detail.State.Plan.MergeCommitIntent
		if existing == nil {
			return nil, fmt.Errorf("plan %s has no single-merge commit intent", detail.State.Plan.ID)
		}
		postcondition := cloneSingleMergeCommitIntent(&expected)
		postcondition.Resolution = cloneSingleMergeResolution(&next)
		if reflect.DeepEqual(existing, postcondition) {
			return nil, nil
		}
		if !reflect.DeepEqual(existing, &expected) {
			return nil, fmt.Errorf("plan %s single-merge resolution evidence changed; reload and retry", detail.State.Plan.ID)
		}
		if kind == singleMergeResolutionRecord && existing.Resolution != nil {
			return nil, fmt.Errorf("plan %s already has single-merge resolution evidence", detail.State.Plan.ID)
		}
		if kind == singleMergeResolutionReplace && existing.Resolution.Phase != SingleMergeResolutionPhaseRequested {
			return nil, fmt.Errorf("plan %s single-merge resolution is no longer safely replaceable", detail.State.Plan.ID)
		}
		existing.Resolution = cloneSingleMergeResolution(&next)
		if kind != singleMergeResolutionRollback {
			return nil, nil
		}
		event := Event{
			Type: EventTypeSingleMergeRolledBack, Timestamp: next.RolledBackAt,
			PlanID: detail.State.Plan.ID, SingleMergeResolution: projectSingleMergeResolutionEvent(&next),
			Reason: string(next.RollbackReason), Message: "Single-plan merge resolution rolled back",
		}
		event = WithInterventionAttribution(event, "automatic", "merge_rollback")
		if err := validateSingleMergeResolutionEventSize(event); err != nil {
			return nil, err
		}
		return []Event{event}, nil
	})
}

// ClearSingleMergeCommitIntent clears only the exact intent the caller
// inspected, preventing a stale recovery path from deleting newer intent.
// Committed resolution authority is cleared only by merge settlement.
func (r *PlanRecord) ClearSingleMergeCommitIntent(expected SingleMergeCommitIntent) error {
	return r.clearSingleMergeCommitIntent(expected, nil)
}

// ClearSingleMergeCommitIntentForRestart atomically clears an exact stale
// intent and appends the bounded boundary that keeps retries stop-and-instruct.
func (r *PlanRecord) ClearSingleMergeCommitIntentForRestart(expected SingleMergeCommitIntent, event Event) error {
	if event.Type != EventTypeSingleMergeIntentRestarted || event.PlanID != expected.PlanID || event.Branch == "" || event.PriorHead != expected.SourceHead || event.BaselineBranch != expected.DefaultBranch || !isSHALike(event.BaselineHead) || event.Timestamp.IsZero() || event.Timestamp.Location() != time.UTC {
		return fmt.Errorf("single-merge restart event does not match the exact intent boundary")
	}
	return r.clearSingleMergeCommitIntent(expected, &event)
}

func (r *PlanRecord) clearSingleMergeCommitIntent(expected SingleMergeCommitIntent, restartEvent *Event) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, _ *artifactChangeSet) ([]Event, error) {
		existing := detail.State.Plan.MergeCommitIntent
		if existing == nil {
			return nil, nil
		}
		if !reflect.DeepEqual(*existing, expected) {
			return nil, fmt.Errorf("plan %s single-merge commit intent changed; reload and retry", detail.State.Plan.ID)
		}
		if singleMergeResolutionHasCommittedAuthority(existing.Resolution) {
			return nil, fmt.Errorf("plan %s single-merge commit intent has committed resolution authority and must be settled", detail.State.Plan.ID)
		}
		detail.State.Plan.MergeCommitIntent = nil
		if restartEvent == nil {
			return nil, nil
		}
		return []Event{*restartEvent}, nil
	})
}

const (
	maxSingleMergeResolutionPaths         = 256
	maxSingleMergeResolutionPathBytes     = 1024
	maxSingleMergeResolutionSummaryRunes  = 8 * 1024
	maxSingleMergeResolutionFindings      = 50
	maxSingleMergeResolutionIdentityBytes = 1024
	maxSingleMergeFindingSeverityRunes    = 64
	maxSingleMergeFindingFileRunes        = 512
	maxSingleMergeFindingRequiredFiles    = 16
	maxSingleMergeFindingTextRunes        = 4 * 1024
)

// Validate rejects malformed modern resolution evidence while retaining the
// historical validation contract for intents that predate conflict resolution.
func (intent SingleMergeCommitIntent) Validate() error {
	return validateSingleMergeCommitIntent(intent)
}

func validateSingleMergeCommitIntent(intent SingleMergeCommitIntent) error {
	if strings.TrimSpace(intent.Message) == "" || intent.Message != strings.TrimSpace(intent.Message) {
		return fmt.Errorf("single-merge commit intent requires an exact trimmed message")
	}
	for label, value := range map[string]string{
		"plan id": intent.PlanID, "source head": intent.SourceHead,
		"default branch": intent.DefaultBranch, "default parent": intent.DefaultParent,
	} {
		if strings.TrimSpace(value) == "" || value != strings.TrimSpace(value) || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("single-merge commit intent requires a valid %s", label)
		}
	}
	if intent.CreatedAt.IsZero() {
		return fmt.Errorf("single-merge commit intent requires creation time")
	}
	if intent.Resolution != nil {
		if !isSHALike(intent.SourceHead) || !isSHALike(intent.DefaultParent) {
			return fmt.Errorf("single-merge resolution requires valid source and default revisions")
		}
		if len(intent.PlanID) > maxSingleMergeResolutionIdentityBytes || len(intent.DefaultBranch) > maxSingleMergeResolutionIdentityBytes {
			return fmt.Errorf("single-merge resolution intent identities are unbounded")
		}
		if utf8.RuneCountInString(intent.Message) > agentinput.MaxTextRunes {
			return fmt.Errorf("single-merge resolution intent message is unbounded")
		}
		if intent.CreatedAt.Location() != time.UTC {
			return fmt.Errorf("single-merge resolution requires a UTC intent creation time")
		}
		if err := commitpkg.ValidateMessage(intent.Message); err != nil {
			return fmt.Errorf("single-merge resolution requires an exact centrally validated intent message: %w", err)
		}
		if err := validateSingleMergeResolution(intent, *intent.Resolution); err != nil {
			return err
		}
	}
	return nil
}

func validateSingleMergeResolutionCandidate(intent SingleMergeCommitIntent, resolution SingleMergeResolution) error {
	candidate := intent
	candidate.Resolution = cloneSingleMergeResolution(&resolution)
	return validateSingleMergeCommitIntent(candidate)
}

func validateSingleMergeResolution(intent SingleMergeCommitIntent, resolution SingleMergeResolution) error {
	if !slices.Contains([]SingleMergeResolutionPhase{
		SingleMergeResolutionPhaseRequested, SingleMergeResolutionPhaseResolved,
		SingleMergeResolutionPhaseCommitted, SingleMergeResolutionPhaseReviewed,
		SingleMergeResolutionPhaseRolledBack,
	}, resolution.Phase) {
		return fmt.Errorf("single-merge resolution phase %q is invalid", resolution.Phase)
	}
	if err := validateSingleMergePaths("conflict files", resolution.ConflictFiles, true); err != nil {
		return err
	}
	if resolution.RequestedAt.IsZero() || resolution.RequestedAt.Location() != time.UTC || resolution.RequestedAt.Before(intent.CreatedAt) {
		return fmt.Errorf("single-merge resolution requires a non-zero UTC request time at or after intent creation")
	}
	if resolution.Phase == SingleMergeResolutionPhaseRequested {
		if resolution.Outcome != "" || resolution.Summary != "" || len(resolution.ChangedPaths) != 0 || resolution.ContentFingerprint != "" || resolution.CommitMessage != "" || !resolution.ResolvedAt.IsZero() || resolution.IntegrationHead != "" || !resolution.CommittedAt.IsZero() || resolution.Review != nil || resolution.RollbackReason != "" || !resolution.RolledBackAt.IsZero() {
			return fmt.Errorf("requested single-merge resolution contains premature outcome evidence")
		}
		return nil
	}
	if resolution.Outcome != SingleMergeResolutionOutcomeResolved {
		return fmt.Errorf("single-merge resolution outcome %q is invalid", resolution.Outcome)
	}
	if err := validateBoundedSingleMergeText("summary", resolution.Summary, maxSingleMergeResolutionSummaryRunes, true); err != nil {
		return err
	}
	if err := validateSingleMergePaths("changed paths", resolution.ChangedPaths, true); err != nil {
		return err
	}
	if !validLowerSHA256(resolution.ContentFingerprint) {
		return fmt.Errorf("single-merge resolution content fingerprint must be a lowercase SHA-256")
	}
	if utf8.RuneCountInString(resolution.CommitMessage) > agentinput.MaxTextRunes {
		return fmt.Errorf("single-merge resolution commit message is unbounded")
	}
	if err := commitpkg.ValidateMessage(resolution.CommitMessage); err != nil {
		return fmt.Errorf("single-merge resolution commit message is not exact and centrally valid: %w", err)
	}
	if resolution.ResolvedAt.IsZero() || resolution.ResolvedAt.Location() != time.UTC || resolution.ResolvedAt.Before(resolution.RequestedAt) {
		return fmt.Errorf("single-merge resolution requires a non-zero UTC resolution time at or after its request")
	}
	if resolution.Phase == SingleMergeResolutionPhaseResolved {
		if resolution.IntegrationHead != "" || !resolution.CommittedAt.IsZero() || resolution.Review != nil || resolution.RollbackReason != "" || !resolution.RolledBackAt.IsZero() {
			return fmt.Errorf("resolved single-merge resolution contains premature commit, review, or rollback evidence")
		}
		return nil
	}
	if !isSHALike(resolution.IntegrationHead) {
		return fmt.Errorf("single-merge resolution requires a valid integration head")
	}
	if resolution.CommittedAt.IsZero() || resolution.CommittedAt.Location() != time.UTC || resolution.CommittedAt.Before(resolution.ResolvedAt) {
		return fmt.Errorf("single-merge resolution requires a non-zero UTC commit time at or after resolution")
	}
	if resolution.Phase == SingleMergeResolutionPhaseCommitted {
		if resolution.Review != nil || resolution.RollbackReason != "" || !resolution.RolledBackAt.IsZero() {
			return fmt.Errorf("committed single-merge resolution contains premature review or rollback evidence")
		}
		return nil
	}
	if resolution.Phase == SingleMergeResolutionPhaseReviewed {
		if resolution.Review == nil {
			return fmt.Errorf("reviewed single-merge resolution requires independent review evidence")
		}
		if resolution.RollbackReason != "" || !resolution.RolledBackAt.IsZero() {
			return fmt.Errorf("reviewed single-merge resolution contains premature rollback evidence")
		}
		return validateSingleMergeResolutionReview(intent, resolution)
	}
	if !slices.Contains([]SingleMergeResolutionRollbackReason{
		SingleMergeResolutionRollbackVerificationFailed,
		SingleMergeResolutionRollbackReviewUnavailable,
		SingleMergeResolutionRollbackReviewNotApproved,
		SingleMergeResolutionRollbackMergeRecordingFailed,
		SingleMergeResolutionRollbackRecoveredInterruption,
	}, resolution.RollbackReason) {
		return fmt.Errorf("single-merge resolution rollback reason %q is invalid", resolution.RollbackReason)
	}
	if resolution.RolledBackAt.IsZero() || resolution.RolledBackAt.Location() != time.UTC || resolution.RolledBackAt.Before(resolution.CommittedAt) {
		return fmt.Errorf("single-merge resolution requires a non-zero UTC rollback time at or after commit")
	}
	if resolution.Review != nil {
		return validateSingleMergeResolutionReview(intent, resolution)
	}
	return nil
}

func validateSingleMergeResolutionTransition(current, next SingleMergeResolution) error {
	order := map[SingleMergeResolutionPhase]int{
		SingleMergeResolutionPhaseRequested: 0, SingleMergeResolutionPhaseResolved: 1,
		SingleMergeResolutionPhaseCommitted: 2, SingleMergeResolutionPhaseReviewed: 3,
	}
	rollback := next.Phase == SingleMergeResolutionPhaseRolledBack &&
		(current.Phase == SingleMergeResolutionPhaseCommitted || current.Phase == SingleMergeResolutionPhaseReviewed)
	if !rollback && order[next.Phase] != order[current.Phase]+1 {
		return fmt.Errorf("unsupported single-merge resolution transition %q to %q", current.Phase, next.Phase)
	}
	if !reflect.DeepEqual(current.ConflictFiles, next.ConflictFiles) || !current.RequestedAt.Equal(next.RequestedAt) {
		return fmt.Errorf("single-merge resolution request evidence changed during phase advancement")
	}
	if current.Phase != SingleMergeResolutionPhaseRequested && (current.Outcome != next.Outcome || current.Summary != next.Summary || !reflect.DeepEqual(current.ChangedPaths, next.ChangedPaths) || current.ContentFingerprint != next.ContentFingerprint || current.CommitMessage != next.CommitMessage || !current.ResolvedAt.Equal(next.ResolvedAt)) {
		return fmt.Errorf("single-merge resolution outcome evidence changed during phase advancement")
	}
	if current.Phase == SingleMergeResolutionPhaseCommitted || current.Phase == SingleMergeResolutionPhaseReviewed {
		if current.IntegrationHead != next.IntegrationHead || !current.CommittedAt.Equal(next.CommittedAt) {
			return fmt.Errorf("single-merge resolution commit evidence changed during phase advancement")
		}
	}
	if rollback && !reflect.DeepEqual(current.Review, next.Review) {
		return fmt.Errorf("single-merge resolution review evidence changed during rollback settlement")
	}
	return nil
}

func validateSingleMergeResolutionReview(intent SingleMergeCommitIntent, resolution SingleMergeResolution) error {
	review := resolution.Review
	if review.Status != ReviewStatusCompleted {
		return fmt.Errorf("single-merge resolution review status %q is invalid", review.Status)
	}
	if !slices.Contains([]string{ReviewVerdictApprove, ReviewVerdictChangesRequested, ReviewVerdictComment}, review.Verdict) {
		return fmt.Errorf("single-merge resolution review verdict %q is invalid", review.Verdict)
	}
	if err := validateBoundedSingleMergeText("review summary", review.Summary, maxSingleMergeResolutionSummaryRunes, true); err != nil {
		return err
	}
	if review.FindingsCount != len(review.Findings) || len(review.Findings) > maxSingleMergeResolutionFindings {
		return fmt.Errorf("single-merge resolution review findings are incomplete or unbounded")
	}
	for i, finding := range review.Findings {
		if len(finding.RequiredFiles) > maxSingleMergeFindingRequiredFiles {
			return fmt.Errorf("single-merge resolution review finding %d required_files exceeds %d entries", i, maxSingleMergeFindingRequiredFiles)
		}
		for _, value := range finding.RequiredFiles {
			if err := validateBoundedSingleMergeText(fmt.Sprintf("review finding %d required_files", i), value, maxSingleMergeFindingFileRunes, false); err != nil {
				return err
			}
		}
		if finding.Line < 0 {
			return fmt.Errorf("single-merge resolution review finding %d has a negative line", i)
		}
		for label, value := range map[string]string{"severity": finding.Severity, "file": finding.File, "message": finding.Message, "suggestion": finding.Suggestion} {
			limit := maxSingleMergeFindingTextRunes
			switch label {
			case "severity":
				limit = maxSingleMergeFindingSeverityRunes
			case "file":
				limit = maxSingleMergeFindingFileRunes
			}
			if err := validateBoundedSingleMergeText(fmt.Sprintf("review finding %d %s", i, label), value, limit, false); err != nil {
				return err
			}
		}
	}
	if review.Base != intent.DefaultParent || review.Head != resolution.IntegrationHead || !isSHALike(review.Base) || !isSHALike(review.Head) {
		return fmt.Errorf("single-merge resolution review is not bound to the exact default parent and integration head")
	}
	if err := validateBoundedSingleMergeText("review agent", review.Agent, 128, true); err != nil || strings.ContainsAny(review.Agent, "\r\n") {
		return fmt.Errorf("single-merge resolution review agent is invalid")
	}
	if review.ReviewedAt.IsZero() || review.ReviewedAt.Location() != time.UTC || review.ReviewedAt.Before(resolution.CommittedAt) {
		return fmt.Errorf("single-merge resolution review requires a non-zero UTC timestamp at or after commit")
	}
	return nil
}

func validateSingleMergePaths(label string, paths []string, required bool) error {
	if (required && len(paths) == 0) || len(paths) > maxSingleMergeResolutionPaths {
		return fmt.Errorf("single-merge resolution %s must contain 1-%d paths", label, maxSingleMergeResolutionPaths)
	}
	if !slices.IsSorted(paths) {
		return fmt.Errorf("single-merge resolution %s must be sorted", label)
	}
	for i, value := range paths {
		if value == "" || len(value) > maxSingleMergeResolutionPathBytes || value != strings.TrimSpace(value) || strings.ContainsAny(value, "\\\r\n") || path.IsAbs(value) || path.Clean(value) != value || value == "." || strings.HasPrefix(value, "../") || (i > 0 && paths[i-1] == value) {
			return fmt.Errorf("single-merge resolution %s contains an invalid or duplicate path", label)
		}
	}
	return nil
}

func validateBoundedSingleMergeText(label, value string, maxRunes int, required bool) error {
	if value != strings.TrimSpace(value) || utf8.RuneCountInString(value) > maxRunes || (required && value == "") || strings.ContainsRune(value, '\r') {
		return fmt.Errorf("single-merge resolution %s is empty, inexact, or unbounded", label)
	}
	return nil
}

func validLowerSHA256(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func singleMergeResolutionHasCommittedAuthority(resolution *SingleMergeResolution) bool {
	return resolution != nil && (resolution.Phase == SingleMergeResolutionPhaseCommitted || resolution.Phase == SingleMergeResolutionPhaseReviewed)
}

func validateSingleMergeResolutionEventSize(event Event) error {
	// applyArtifactMutation adds one fixed-width mutation ID before marshaling.
	event.MutationID = strings.Repeat("0", 32)
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode single-merge resolution event: %w", err)
	}
	if len(payload)+1 > maxEventJSONLLineBytes {
		return fmt.Errorf("single-merge resolution event exceeds %d-byte events.jsonl line limit", maxEventJSONLLineBytes)
	}
	return nil
}

// RecordReviewError stamps a failed-review result onto state and appends a
// plan_reviewed event. The caller sets review.ReviewedAt before calling.
func (r *PlanRecord) RecordReviewError(review PlanReview, agent string) error {
	review.CommitMessage = nil
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		if err := automaticSliceCompletionError(detail); err != nil {
			return nil, fmt.Errorf("record plan review: %w", err)
		}
		if err := RequireSliceWorkSettled(detail); err != nil {
			return nil, fmt.Errorf("record plan review: %w", err)
		}
		reviewedAt := review.ReviewedAt
		if err := invalidateStaleSingleMergeIntent(detail, review); err != nil {
			return nil, err
		}
		if detail.State.Plan.FinalizationFailure != nil {
			changes.ClearPlanFinalizationFailure()
		}
		if err := changes.ReplacePlanReview(review); err != nil {
			return nil, err
		}
		persistedReview := clonePlanReview(detail.State.Plan.Review)
		eventReview := reviewEventSnapshot(persistedReview)
		if sliceWorkSettled(detail) && !PlanIsMerged(detail.Events) {
			detail.State.Status = StatusInReview
		}
		detail.State.UpdatedAt = reviewedAt
		detail.State.Plan.Timing.LastActivityAt = &reviewedAt
		event := Event{Type: EventTypePlanReviewed, Timestamp: reviewedAt, PlanID: detail.State.Plan.ID, Agent: agent, Review: eventReview, Message: "Plan review failed"}
		return []Event{event}, nil
	})
}

// RecordReviewCompleted stamps a completed review onto state and appends a
// plan_reviewed event. The caller sets review.ReviewedAt before calling.
func (r *PlanRecord) RecordReviewCompleted(review PlanReview, agent string) error {
	return r.recordReviewCompleted(review, agent, nil, nil)
}

// RecordReviewCompletedWithArtifact persists review.md with the completed
// review metadata after the refreshed settled-work gate accepts the mutation.
func (r *PlanRecord) RecordReviewCompletedWithArtifact(review PlanReview, agent, content string) error {
	return r.recordReviewCompleted(review, agent, &content, nil)
}

// ConsumeReviewProposalCorrection atomically records that the one correction
// attempt for the exact current review range has been consumed. A fresh review
// with an unusable proposal is intentionally projected as a non-approval while
// its raw artifact retains the substantive approval. When repairedWorkspace is
// non-nil, the same mutation supersedes that exact
// pre-correction workspace failure, avoiding a clear-then-consume window.
func (r *PlanRecord) ConsumeReviewProposalCorrection(repairedWorkspace *FinalizationFailure, attempt FinalizationFailure) error {
	attempt.FailedAt = attempt.FailedAt.UTC()
	if err := attempt.Validate(); err != nil {
		return fmt.Errorf("proposal correction attempt: %w", err)
	}
	if attempt.Phase != FinalizationFailurePhaseProposalRepair {
		return fmt.Errorf("proposal correction attempt must use proposal repair phase")
	}
	var repaired *FinalizationFailure
	if repairedWorkspace != nil {
		copy := *repairedWorkspace
		copy.FailedAt = copy.FailedAt.UTC()
		if err := copy.Validate(); err != nil {
			return fmt.Errorf("repaired proposal correction workspace failure: %w", err)
		}
		if copy.Phase != FinalizationFailurePhasePullRequest || (copy.Category != "workspace_dirty" && copy.Category != "workspace_preflight_failed") {
			return fmt.Errorf("repaired proposal correction evidence must be a pull-request workspace failure")
		}
		repaired = &copy
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	return r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		currentReview := CurrentReview(detail)
		if currentReview == nil || currentReview.Status != ReviewStatusCompleted {
			return nil, fmt.Errorf("plan %s completed review changed; reload and retry", detail.State.Plan.ID)
		}
		base, head := finalizationReviewRange(detail, currentReview)
		if base != attempt.ReviewBase || head != attempt.ReviewHead {
			return nil, fmt.Errorf("plan %s review range changed; reload and retry", detail.State.Plan.ID)
		}
		existing := detail.State.Plan.FinalizationFailure
		if existing != nil && *existing == attempt {
			return nil, nil
		}
		if repaired == nil {
			if existing != nil {
				return nil, fmt.Errorf("plan %s has conflicting finalization failure evidence", detail.State.Plan.ID)
			}
		} else {
			workspace := detail.State.Workspace
			if workspace == nil || repaired.Branch != strings.TrimSpace(workspace.Branch) || repaired.HeadSHA != strings.TrimSpace(workspace.HeadSHA) || repaired.HeadSHA != head {
				return nil, fmt.Errorf("plan %s repaired workspace failure is not bound to the approved review head", detail.State.Plan.ID)
			}
			if existing == nil || *existing != *repaired {
				return nil, fmt.Errorf("plan %s finalization failure evidence changed; reload and retry", detail.State.Plan.ID)
			}
		}
		if err := changes.ReplacePlanFinalizationFailure(attempt); err != nil {
			return nil, err
		}
		detail.State.UpdatedAt = attempt.FailedAt
		detail.State.Plan.Timing.LastActivityAt = new(attempt.FailedAt)
		events := make([]Event, 0, 2)
		if repaired != nil {
			events = append(events, WithInterventionAttribution(Event{
				Type: EventTypeFinalizationFailureCleared, Timestamp: attempt.FailedAt, PlanID: detail.State.Plan.ID,
				FinalizationFailure: cloneFinalizationFailure(repaired), Message: "Plan finalization failure cleared",
			}, "automatic", "finalization_recovery"))
		}
		return append(events, Event{
			Type: EventTypeFinalizationFailed, Timestamp: attempt.FailedAt, PlanID: detail.State.Plan.ID,
			FinalizationFailure: cloneFinalizationFailure(&attempt), Message: "Plan finalization failed",
		}), nil
	})
}

// RecordReviewProposalCorrection atomically replaces the safe exact-range
// review projection with its approval and corrected proposal only while the
// consumed-attempt marker remains current. This prevents a stale correction
// from clearing newer finalization evidence.
func (r *PlanRecord) RecordReviewProposalCorrection(expected FinalizationFailure, review PlanReview, agent string) error {
	expected.FailedAt = expected.FailedAt.UTC()
	if err := expected.Validate(); err != nil {
		return fmt.Errorf("expected proposal correction marker: %w", err)
	}
	if expected.Phase != FinalizationFailurePhaseProposalRepair {
		return fmt.Errorf("expected proposal correction marker must use proposal repair phase")
	}
	return r.recordReviewCompleted(review, agent, nil, &expected)
}

func (r *PlanRecord) recordReviewCompleted(review PlanReview, agent string, content *string, expectedFailure *FinalizationFailure) error {
	if err := RequireCurrentFinalVerification(r.detail); err != nil {
		return err
	}
	// Bind to the inspected snapshot, then compare again under the mutation lock.
	// Caller-provided digests cannot select a different durable revision.
	review.VerificationContractDigest = ""
	if c := r.detail.State.Plan.FinalVerificationContract; c != nil {
		review.VerificationContractDigest, _ = c.Digest()
	}
	if review.Status != ReviewStatusCompleted || review.Verdict != ReviewVerdictApprove {
		review.CommitMessage = nil
	}
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	mutate := func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		if err := automaticSliceCompletionError(detail); err != nil {
			return nil, fmt.Errorf("record plan review: %w", err)
		}
		if err := RequireSliceWorkSettled(detail); err != nil {
			return nil, fmt.Errorf("record plan review: %w", err)
		}
		if err := RequireCurrentFinalVerification(detail); err != nil {
			return nil, err
		}
		digest := ""
		if c := detail.State.Plan.FinalVerificationContract; c != nil {
			digest, _ = c.Digest()
			if review.Head != detail.State.Workspace.HeadSHA {
				return nil, fmt.Errorf("review head changed; reload and retry")
			}
		}
		if digest != review.VerificationContractDigest {
			return nil, fmt.Errorf("final verification contract changed during review; reload and retry")
		}
		reviewedAt := review.ReviewedAt
		mutationAt := reviewedAt
		if expectedFailure != nil && expectedFailure.FailedAt.After(mutationAt) {
			mutationAt = expectedFailure.FailedAt
		}
		if err := invalidateStaleSingleMergeIntent(detail, review); err != nil {
			return nil, err
		}
		if expectedFailure != nil {
			existing := detail.State.Plan.FinalizationFailure
			if existing == nil || *existing != *expectedFailure {
				return nil, fmt.Errorf("plan %s proposal correction marker changed; reload and retry", detail.State.Plan.ID)
			}
			currentReview := CurrentReview(detail)
			if currentReview == nil {
				return nil, fmt.Errorf("plan %s approved review changed; reload and retry", detail.State.Plan.ID)
			}
			base := strings.TrimSpace(currentReview.Base)
			if base == "" {
				base, _ = finalizationReviewRange(detail, currentReview)
			}
			if base != expectedFailure.ReviewBase || strings.TrimSpace(currentReview.Head) != expectedFailure.ReviewHead {
				return nil, fmt.Errorf("plan %s approved review range changed; reload and retry", detail.State.Plan.ID)
			}
		}
		if detail.State.Plan.FinalizationFailure != nil {
			changes.ClearPlanFinalizationFailure()
		}
		if err := changes.ReplacePlanReview(review); err != nil {
			return nil, err
		}
		persistedReview := clonePlanReview(detail.State.Plan.Review)
		eventReview := reviewEventSnapshot(persistedReview)
		event := Event{Type: EventTypePlanReviewed, Timestamp: reviewedAt, PlanID: detail.State.Plan.ID, Agent: agent, Review: eventReview, Message: "Plan reviewed"}
		if sliceWorkSettled(detail) && !PlanIsMerged(detail.Events) {
			detail.State.Status = reviewProjectedStatus(persistedReview)
			// The event returned below is part of this atomic mutation but has not
			// yet been appended to detail.Events. Include it in the read-side
			// projection so a fresh review after rework is current immediately.
			completionProjection := *detail
			completionProjection.Events = append(slices.Clone(detail.Events), event)
			if PlanIsPullRequestComplete(&completionProjection) {
				detail.State.Status = StatusCompleted
			}
		}
		detail.State.UpdatedAt = mutationAt
		detail.State.Plan.Timing.LastActivityAt = &mutationAt
		if expectedFailure != nil {
			cleared := WithInterventionAttribution(Event{
				Type: EventTypeFinalizationFailureCleared, Timestamp: expectedFailure.FailedAt, PlanID: detail.State.Plan.ID,
				FinalizationFailure: cloneFinalizationFailure(expectedFailure), Message: "Plan finalization failure cleared",
			}, "automatic", "finalization_recovery")
			return []Event{cleared, event}, nil
		}
		return []Event{event}, nil
	}
	if content != nil {
		err = applyStateEventMutationWithReview(store, r.dir, r.detail, true, content, mutate)
		if err == nil {
			r.advanceBaseline()
		}
		return err
	}
	return r.applyStateEvent(store, mutate)
}

func reviewEventSnapshot(review *PlanReview) *PlanReview {
	eventReview := clonePlanReview(review)
	if eventReview != nil && len(eventReview.Findings) == 0 {
		eventReview.Findings = nil
	}
	return eventReview
}

func invalidateStaleSingleMergeIntent(detail *PlanDetail, review PlanReview) error {
	intent := detail.State.Plan.MergeCommitIntent
	if intent == nil || (strings.TrimSpace(review.Head) == intent.SourceHead && review.IsApproved()) {
		return nil
	}
	if singleMergeResolutionHasCommittedAuthority(intent.Resolution) {
		return fmt.Errorf("plan %s source review changed while committed single-merge resolution authority is unsettled", detail.State.Plan.ID)
	}
	detail.State.Plan.MergeCommitIntent = nil
	return nil
}

// RecordMergedOptions carries caller-validated external integration authority.
// AncestryProven is supplied only for work-bearing ancestry proof or an explicit
// forced external record, never for no-changes completion. It replaces review
// approval, not current-contract verification, on intent-less records.
type RecordMergedOptions struct {
	AncestryProven bool
}

// RecordMerged marks actual default-branch integration after a verified merge
// and appends the plan_merged event. PR completion never emits this evidence.
func (r *PlanRecord) RecordMerged(branch string, mergedDefaultSHA string, mergedAt time.Time, options ...RecordMergedOptions) error {
	store, err := r.storeOrDefault()
	if err != nil {
		return err
	}
	branch = strings.TrimSpace(branch)
	mergedDefaultSHA = strings.TrimSpace(mergedDefaultSHA)
	mergedAt = mergedAt.UTC()
	return r.applyStateEvent(store, func(detail *PlanDetail, changes *artifactChangeSet) ([]Event, error) {
		if err := RequireNotAbandoned(detail); err != nil {
			return nil, err
		}
		for _, event := range slices.Backward(detail.Events) {
			if event.Type == EventTypePlanReopened {
				break
			}
			if event.Type != EventTypePlanMerged {
				continue
			}
			if strings.TrimSpace(event.Branch) == branch && strings.TrimSpace(event.MergedDefaultSHA) == mergedDefaultSHA {
				return nil, nil
			}
			return nil, fmt.Errorf("plan merge is already recorded with different evidence")
		}
		if detail.State.Plan.MergeCommitIntent == nil {
			head := ""
			if detail.State.Workspace != nil {
				head = detail.State.Workspace.HeadSHA
			}
			if len(options) > 0 && options[0].AncestryProven {
				if err := RequireCurrentFinalVerification(detail); err != nil {
					return nil, err
				}
				if strings.TrimSpace(head) == "" {
					return nil, fmt.Errorf("external merge record requires non-empty workspace head")
				}
			} else if err := requireCurrentFinalApproval(detail, head); err != nil {
				return nil, err
			}
		}
		var resolutionEvidence *SingleMergeResolution
		if intent := detail.State.Plan.MergeCommitIntent; intent != nil && intent.Resolution != nil {
			resolution := intent.Resolution
			if resolution.Phase != SingleMergeResolutionPhaseReviewed || resolution.Review == nil || !resolution.Review.IsApproved() || resolution.IntegrationHead != mergedDefaultSHA {
				return nil, fmt.Errorf("plan %s resolved merge lacks exact independent approval for integration head %s", detail.State.Plan.ID, mergedDefaultSHA)
			}
			// The active intent is cleared below, so retain a bounded projection
			// of the approved resolution and exact review identity on append-only
			// merge evidence.
			resolutionEvidence = cloneSingleMergeResolution(resolution)
		}
		detail.State.Status = StatusCompleted
		detail.State.Plan.MergeCommitIntent = nil
		if detail.State.Plan.FinalizationFailure != nil {
			changes.ClearPlanFinalizationFailure()
		}
		detail.State.UpdatedAt = mergedAt
		detail.State.Plan.Timing.LastActivityAt = &mergedAt
		// CompletedAt is stamped when the final slice completes; the merge may
		// happen days later and must not overwrite it, or elapsed durations
		// inflate by the review/merge gap. Legacy plans without the stamp record
		// the merge instant instead.
		if detail.State.Plan.Timing.CompletedAt == nil {
			detail.State.Plan.Timing.CompletedAt = &mergedAt
		}
		event := Event{
			Type: EventTypePlanMerged, Timestamp: mergedAt, PlanID: detail.State.Plan.ID,
			Branch: branch, MergedDefaultSHA: mergedDefaultSHA,
			SingleMergeResolution: projectSingleMergeResolutionEvent(resolutionEvidence),
			Message:               "Plan merged into default branch",
		}
		event = WithInterventionAttribution(event, "automatic", "merge_complete")
		if event.SingleMergeResolution != nil {
			if err := validateSingleMergeResolutionEventSize(event); err != nil {
				return nil, err
			}
		}
		return []Event{event}, nil
	})
}

func (r *PlanRecord) apply(mutate artifactMutationFunc) error {
	return r.applyWithRecoveredMatch(mutate, nil)
}

func (r *PlanRecord) applyWithRecoveredMatch(mutate artifactMutationFunc, recoveredMatch recoveredArtifactMutationMatch) error {
	if r == nil {
		return fmt.Errorf("plan record is nil")
	}
	if r.detail == nil {
		return fmt.Errorf("plan detail is nil")
	}
	if r.dir == "" {
		return fmt.Errorf("plan directory is required")
	}
	store := r.store
	if store == nil {
		store = fileArtifactStore{}
	}
	err := applyArtifactMutationWithRecoveredMatch(store, r.dir, r.detail, mutate, true, nil, nil, recoveredMatch)
	if err == nil {
		r.advanceBaseline()
	}
	return err
}

func (r *PlanRecord) applyStateEvent(store artifactMutationStore, mutate func(*PlanDetail, *artifactChangeSet) ([]Event, error)) error {
	err := applyStateEventMutationWithRefresh(store, r.dir, r.detail, true, mutate)
	if err == nil {
		r.advanceBaseline()
	}
	return err
}

func (r *PlanRecord) applyStateUpdate(store artifactMutationStore, baseline, intended State, changes *artifactChangeSet) error {
	recoveredBaseline, err := applyStateArtifactUpdate(store, r.dir, r.detail, baseline, intended, changes)
	if err == nil {
		r.advanceBaseline()
	} else if recoveredBaseline != nil {
		r.baseline = clonePlanDetail(recoveredBaseline)
		stateBaseline := cloneState(recoveredBaseline.State)
		slicesBaseline := cloneSlicesFile(recoveredBaseline.Slices)
		r.detail.loadedStateBaseline = &stateBaseline
		r.detail.loadedSlicesBaseline = &slicesBaseline
	}
	return err
}

func (r *PlanRecord) applySlicesUpdate(store artifactMutationStore, mutate func(*PlanDetail, *artifactChangeSet) error) error {
	err := applySlicesArtifactUpdate(store, r.dir, r.detail, mutate)
	if err == nil {
		r.advanceBaseline()
	}
	return err
}

func (r *PlanRecord) advanceBaseline() {
	stateBaseline := cloneState(r.detail.State)
	slicesBaseline := cloneSlicesFile(r.detail.Slices)
	r.detail.loadedStateBaseline = &stateBaseline
	r.detail.loadedSlicesBaseline = &slicesBaseline
	r.baseline = clonePlanDetail(r.detail)
}

func (r *PlanRecord) stateBaseline() State {
	if r.baseline != nil {
		return r.baseline.State
	}
	return r.detail.State
}

func samePlanDir(left string, right string) bool {
	return cleanPlanDir(left) == cleanPlanDir(right)
}

func cleanPlanDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return filepath.Clean(dir)
}
