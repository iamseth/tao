package plan

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRecordWorkspaceCleaned(t *testing.T) {
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	prepared := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	detail.State.Workspace = &Workspace{
		Strategy: WorkspaceStrategyWorktree, Path: "/worktrees/plan-a", Branch: "fix/plan-a", HeadSHA: "abc1234",
		BaseSHA: "def1234", LifecycleStatus: WorkspaceStatusReady, CleanupStatus: WorkspaceCleanupStatusPending,
		DependencyFingerprint: "lockfile", Timing: WorkspaceTiming{PreparedAt: &prepared},
	}
	want := *detail.State.Workspace
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.FixedZone("test", 7200))
	utc := at.UTC()
	want.LifecycleStatus = WorkspaceStatusCleaned
	want.CleanupStatus = WorkspaceCleanupStatusDone
	want.Timing.CleanedAt = &utc
	want.Timing.LastActivityAt = &utc
	writeStartSliceArtifacts(t, dir, detail)
	record := testRecord(dir, detail)
	request := WorkspaceCleanedRequest{CleanedAt: at}
	if err := record.RecordWorkspaceCleaned(request); err != nil {
		t.Fatal(err)
	}
	if got := readStateFile(t, dir).Workspace; !reflect.DeepEqual(got, &want) {
		t.Fatalf("workspace = %#v, want %#v", got, &want)
	}
	before, err := os.ReadFile(filepath.Join(dir, "state.json")) //nolint:gosec // G304: test-owned temporary directory
	if err != nil {
		t.Fatal(err)
	}
	if err := record.RecordWorkspaceCleaned(request); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(dir, "state.json")) //nolint:gosec // G304: test-owned temporary directory
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("repeat changed persisted state")
	}
}

func TestRecordWorkspaceCleanedRequiresWorkspace(t *testing.T) {
	dir := t.TempDir()
	detail := startSliceDetail(dir)
	detail.State.Workspace = nil
	writeStartSliceArtifacts(t, dir, detail)
	if err := testRecord(dir, detail).RecordWorkspaceCleaned(WorkspaceCleanedRequest{CleanedAt: time.Now()}); err == nil || !strings.Contains(err.Error(), "workspace") {
		t.Fatalf("expected missing workspace error, got %v", err)
	}
	if readStateFile(t, dir).Workspace != nil {
		t.Fatal("refusal created workspace")
	}
}
