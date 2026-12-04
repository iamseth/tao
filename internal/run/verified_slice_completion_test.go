package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/iamseth/tao/internal/commandrunner"
	"github.com/iamseth/tao/internal/configtypes"
	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/runtimeconfig"

	"github.com/iamseth/tao/internal/testenv"
)

func verifiedCompletionFixture(t *testing.T, policy CommitPolicy, commands ...string) SliceCompletionRequest {
	t.Helper()
	clearSliceCompletionOwnerEnv(t)
	repo := initSliceCompletionRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "binary.dat"), []byte{0, 0, 0}, 0o600); err != nil {
		t.Fatal(err)
	}
	runCommitTestGitCommand(t, repo, "add", "binary.dat")
	runCommitTestGitCommand(t, repo, "commit", "-m", "binary baseline")
	root := filepath.Join(t.TempDir(), "worktree")
	runCommitTestGitCommand(t, repo, "worktree", "add", "-b", "tao/verified", root)
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	detail, _ := sliceCompletionRecord(t, root, policy, &sliceCompletionStore{})
	detail.Dir = t.TempDir()
	detail.State.Repo.Root = repo
	detail.State.Workspace = &plan.Workspace{Strategy: plan.WorkspaceStrategyWorktree, Root: root, Path: root, Branch: "tao/verified", HeadSHA: detail.Slices.Slices[0].ExecutionStart.Head, LifecycleStatus: plan.WorkspaceStatusReady}
	detail.Slices.Slices[0].ExecutionStart.CommitPolicy = policy.String()
	detail.Slices.Slices[0].ExecutionStart.WorkspaceStrategy = plan.WorkspaceStrategyWorktree
	detail.Slices.Slices[0].Verification = plan.Verification{Commands: commands}
	record, err := plan.NewPlanRecord(detail.Dir, detail)
	if err != nil {
		t.Fatal(err)
	}
	if err := record.PersistArtifacts(); err != nil {
		t.Fatal(err)
	}
	return SliceCompletionRequest{Record: record, SliceID: "001-a", Notes: "verified completion", CommitProposal: sliceCompletionProposal(), Now: time.Now().UTC()}
}

func TestVerifiedCompletionRetainedInputBounds(t *testing.T) {
	testenv.SkipIfShort(t)
	for _, kind := range []string{"notes", "proposal"} {
		t.Run(kind, func(t *testing.T) {
			request := verifiedCompletionFixture(t, CommitPolicyNone, "true")
			if kind == "notes" {
				request.Notes = strings.Repeat("x", int(maxCompletionNotesBytes)+1)
			} else {
				request.CommitProposal.What = strings.Repeat("x", int(maxCompletionNotesBytes)+1)
			}
			if err := (SliceCompletionService{}).CompleteVerified(context.Background(), request); err == nil {
				t.Fatal("accepted oversized retained input")
			}
			if reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0].CommitIntent != nil {
				t.Fatal("oversized input authorized intent")
			}
		})
	}
}

func TestVerifiedCompletionFixtureOwnerEnvIsolation(t *testing.T) {
	for _, initial := range []struct {
		name    string
		present bool
		value   string
	}{
		{name: "absent"},
		{name: "empty", present: true},
		{name: "nonempty", present: true, value: "dummy"},
	} {
		t.Run(initial.name, func(t *testing.T) {
			t.Setenv(sliceCompletionOwnerEnv, initial.value)
			if !initial.present {
				if err := os.Unsetenv(sliceCompletionOwnerEnv); err != nil {
					t.Fatal(err)
				}
			}
			t.Run("isolated", func(t *testing.T) {
				verifiedCompletionFixture(t, CommitPolicySlice, "true")
				if value, present := os.LookupEnv(sliceCompletionOwnerEnv); present {
					t.Errorf("isolated owner environment present: %q", value)
				}
			})
			if value, present := os.LookupEnv(sliceCompletionOwnerEnv); present != initial.present || value != initial.value {
				t.Errorf("restored owner environment = (%q, %t), want (%q, %t)", value, present, initial.value, initial.present)
			}
		})
	}
}

func reloadVerifiedCompletion(t *testing.T, request SliceCompletionRequest) *plan.PlanRecord {
	t.Helper()
	record, err := unscopedFileRepository(t).ResolvePlanRecord(context.Background(), request.Record.Dir())
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestCompletionTimingLoss(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	for _, policy := range []CommitPolicy{CommitPolicySlice, CommitPolicyNone} {
		for _, point := range []string{"before gates", "during gates", "after commit", "frozen intent", "existing outcome"} {
			if policy == CommitPolicyNone && (point == "after commit" || point == "frozen intent") {
				continue
			}
			t.Run(policy.String()+"/"+point, func(t *testing.T) {
				request := verifiedCompletionFixture(t, policy, "true")
				rewriteVerifiedSliceFixture(t, request, func(slice *plan.Slice) { slice.ExpectedFiles = []string{"change.go"} })
				start := *request.Record.Detail().Slices.Slices[0].Timing.StartedAt
				if err := plan.AppendEvent(request.Record.Dir(), plan.Event{Type: plan.EventTypeSliceStarted, PlanID: request.Record.Detail().State.Plan.ID, SliceID: request.SliceID, Timestamp: start}); err != nil {
					t.Fatal(err)
				}
				clear := func() {
					rewriteVerifiedSliceFixture(t, request, func(slice *plan.Slice) { slice.Timing.StartedAt = nil })
				}
				root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
				if err := os.WriteFile(filepath.Join(root, "change.go"), []byte("package change\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if point == "before gates" {
					clear()
				}
				gates, commits := 0, 0
				service := SliceCompletionService{Output: timingErrorWriter{}, CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
					if name == "sh" {
						gates++
						if point == "during gates" {
							clear()
						}
					}
					err := commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
					if err == nil && name == "git" && len(args) > 2 && args[2] == "commit" {
						commits++
						if point == "after commit" || point == "frozen intent" {
							clear()
						}
						if point == "frozen intent" {
							return errors.New("interrupted after commit")
						}
					}
					return err
				}}
				err := service.Complete(context.Background(), request)
				if point == "frozen intent" {
					if err == nil {
						t.Fatal("expected interruption")
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if point == "existing outcome" {
					clear()
				}
				if err := service.Complete(context.Background(), request); err != nil {
					t.Fatal(err)
				}
				detail := reloadVerifiedCompletion(t, request).Detail()
				slice := detail.Slices.Slices[0]
				if slice.Timing.StartedAt == nil || !slice.Timing.StartedAt.Equal(start) || slice.Completion == nil {
					t.Fatalf("bad settlement: %+v", slice)
				}
				wantCommits := 0
				if policy == CommitPolicySlice {
					wantCommits = 1
				}
				if gates != 1 || commits != wantCommits {
					t.Fatalf("gates=%d commits=%d", gates, commits)
				}
				if countPlanEvents(detail.Events, plan.EventTypeSliceCompleted) != 1 || countPlanEvents(detail.Events, plan.EventTypeSliceStarted) != 1 {
					t.Fatal("duplicated lifecycle evidence")
				}
			})
		}
	}
}

type timingErrorWriter struct{}

func (timingErrorWriter) Write(p []byte) (int, error) { return 0, errors.New("output unavailable") }

func TestCompletionTimingPostGateRefusal(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	request := verifiedCompletionFixture(t, CommitPolicyNone, "true")
	service := SliceCompletionService{CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
		if name == "sh" {
			rewriteVerifiedSliceFixture(t, request, func(slice *plan.Slice) { slice.Timing.StartedAt = nil })
		}
		return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
	}}
	if err := service.Complete(context.Background(), request); err == nil || !strings.Contains(err.Error(), "started_at") {
		t.Fatalf("err=%v", err)
	}
	if slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]; slice.CommitIntent != nil || slice.Completion != nil {
		t.Fatal("unresolved timing granted intent")
	}
}

func TestCompletionTimingCancelled(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	request := verifiedCompletionFixture(t, CommitPolicyNone, "true")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	service := SliceCompletionService{CommandRunner: func(context.Context, string, string, []string, io.Writer, io.Writer) error {
		t.Fatal("cancelled request ran command")
		return nil
	}}
	if err := service.Complete(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
}

func TestCompletionTimingPreflight(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	for _, conflicting := range []bool{false, true} {
		t.Run(fmt.Sprint(conflicting), func(t *testing.T) {
			request := verifiedCompletionFixture(t, CommitPolicySlice, "true")
			if conflicting {
				for _, stamp := range []time.Time{request.Now, request.Now.Add(time.Second)} {
					if err := plan.AppendEvent(request.Record.Dir(), plan.Event{Type: plan.EventTypeSliceStarted, PlanID: request.Record.Detail().State.Plan.ID, SliceID: request.SliceID, Timestamp: stamp}); err != nil {
						t.Fatal(err)
					}
				}
			}
			rewriteVerifiedSliceFixture(t, request, func(slice *plan.Slice) { slice.Timing.StartedAt = nil })
			calls := 0
			service := SliceCompletionService{CommandRunner: func(context.Context, string, string, []string, io.Writer, io.Writer) error {
				calls++
				return errors.New("runner must not run")
			}}
			err := service.Complete(context.Background(), request)
			if err == nil || !strings.Contains(err.Error(), "started_at") || calls != 0 {
				t.Fatalf("err=%v calls=%d", err, calls)
			}
			if slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]; slice.CommitIntent != nil || slice.VerificationAttempt != nil {
				t.Fatal("preflight persisted authority")
			}
		})
	}
}

func TestHistoricalSettlementRefusesNewTransaction(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	request := verifiedCompletionFixture(t, CommitPolicySlice, "exit 1")
	if err := (SliceCompletionService{}).settleHistoricalCompletion(context.Background(), request); err == nil || !strings.Contains(err.Error(), "recorded historical intent") {
		t.Fatalf("claim-only historical bypass: %v", err)
	}
}

func TestCompleteRejectsClaimOnlySuccess(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	request := verifiedCompletionFixture(t, CommitPolicySlice, "exit 1")
	request.VerificationResults = []plan.VerificationRun{{Command: "exit 1", Result: "passed"}}
	request.VerificationClaims = []VerificationClaim{{Command: "exit 1", CWD: ".", Result: "passed"}}
	if err := (SliceCompletionService{}).Complete(context.Background(), request); err == nil {
		t.Fatal("accepted claim-only success despite a failing declared gate")
	}
	slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]
	if slice.CommitIntent != nil || slice.VerificationAttempt == nil {
		t.Fatal("expected observed failure without intent")
	}
}

func TestCompleteVerifiedRejectsProposalBeforeGates(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	request := verifiedCompletionFixture(t, CommitPolicySlice, "true")
	request.CommitProposal.Summary = ""
	calls := 0
	service := SliceCompletionService{CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
		if name == "sh" {
			calls++
		}
		return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
	}}
	if err := service.Complete(context.Background(), request); err == nil {
		t.Fatal("accepted invalid proposal")
	}
	if calls != 0 {
		t.Fatalf("ran %d gates", calls)
	}
	slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]
	if slice.CommitIntent != nil || slice.VerificationAttempt != nil {
		t.Fatalf("persisted evidence/intent: %+v", slice)
	}
}

func TestCompleteVerifiedFailedAttemptDoesNotMutateGit(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	for _, failure := range []string{"exit", "unknown", "cache setup", "unsafe correction", "cancelled", "content drift", "binary drift", "index drift", "head drift", "declaration drift", "snapshot write"} {
		t.Run(failure, func(t *testing.T) {
			request := verifiedCompletionFixture(t, CommitPolicySlice, "true")
			root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
			if err := os.WriteFile(filepath.Join(root, "change.go"), []byte("package change\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if failure == "unsafe correction" {
				request.Record.Detail().Slices.Slices[0].Verification.Commands = []string{"go test pkg/example_test.go && true"}
				if err := request.Record.PersistArtifacts(); err != nil {
					t.Fatal(err)
				}
			}
			if failure == "binary drift" {
				if err := os.WriteFile(filepath.Join(root, "binary.dat"), []byte{0, 1, 0}, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if failure == "cache setup" {
				if err := os.WriteFile(filepath.Join(root, ".tao"), []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			parent := runCommitTestGitOutput(t, root, "rev-parse", "HEAD")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			service := SliceCompletionService{CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
				if name != "sh" {
					return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
				}
				calls++
				switch failure {
				case "cache setup":
					return commandrunner.DefaultLocal(ctx, cwd, name, []string{"-c", "touch executed"}, stdout, stderr)
				case "exit":
					return commandrunner.DefaultLocal(ctx, cwd, "sh", []string{"-c", "exit 1"}, stdout, stderr)
				case "unknown":
					return errors.New("unknown launch failure")
				case "unsafe correction":
					_, _ = io.WriteString(stderr, "No test files found\n")
					return errors.New("invalid command")
				case "cancelled":
					cancel()
					return nil
				case "content drift":
					return os.WriteFile(filepath.Join(root, "change.go"), []byte("package drift\n"), 0o600)
				case "binary drift":
					return os.WriteFile(filepath.Join(root, "binary.dat"), []byte{0, 2, 0}, 0o600)
				case "index drift":
					runCommitTestGitCommand(t, root, "add", "change.go")
					return nil
				case "head drift":
					runCommitTestGitCommand(t, root, "commit", "--allow-empty", "-m", "external")
					return nil
				case "declaration drift":
					record := reloadVerifiedCompletion(t, request)
					record.Detail().Slices.Slices[0].Verification.Commands = []string{"echo changed"}
					return record.PersistArtifacts()
				case "snapshot write":
					return os.Mkdir(filepath.Join(request.Record.Dir(), ".mutation.json"), 0o700)
				}
				return nil
			}}
			err := service.Complete(ctx, request)
			if err == nil {
				t.Fatal("accepted unsafe completion")
			}
			if calls != 1 {
				t.Fatalf("gate calls = %d; error %v", calls, err)
			}
			if failure == "snapshot write" {
				_ = os.Remove(filepath.Join(request.Record.Dir(), ".mutation.json"))
			}
			slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]
			if slice.CommitIntent != nil || slice.Completion != nil || slice.Status != plan.StatusInProgress {
				t.Fatalf("advanced failed slice: %+v", slice)
			}
			if got := runCommitTestGitOutput(t, root, "rev-parse", "HEAD"); got != parent && failure != "head drift" {
				t.Fatal("advanced HEAD")
			}
			if staged := runCommitTestGitOutput(t, root, "diff", "--cached", "--name-only"); strings.TrimSpace(staged) != "" && failure != "index drift" {
				t.Fatalf("staged %s", staged)
			}
			if failure == "cache setup" {
				if _, err := os.Stat(filepath.Join(root, "executed")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("gate ran despite setup failure: %v", err)
				}
				if slice.VerificationAttempt == nil || len(slice.VerificationAttempt.Runs) != 1 || slice.VerificationAttempt.Runs[0].Result != "failed" {
					t.Fatalf("setup failure evidence: %+v", slice.VerificationAttempt)
				}
			}
			if failure == "exit" || failure == "unknown" || failure == "cancelled" {
				if slice.VerificationAttempt == nil {
					t.Fatal("lost failed attempt")
				}
			}
		})
	}
}

func TestCompleteVerifiedMovedFile(t *testing.T) {
	testenv.SkipIfShort(t)
	request := verifiedCompletionFixture(t, CommitPolicySlice, "true")
	root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
	if err := os.WriteFile(filepath.Join(root, "old.txt"), []byte("move these identical bytes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runCommitTestGitCommand(t, root, "add", "old.txt")
	runCommitTestGitCommand(t, root, "commit", "-m", "move baseline")
	parent := strings.TrimSpace(runCommitTestGitOutput(t, root, "rev-parse", "HEAD"))
	rewriteVerifiedSliceFixture(t, request, func(slice *plan.Slice) { slice.ExecutionStart.Head = parent })
	runCommitTestGitCommand(t, root, "config", "status.renames", "true")
	if err := os.Mkdir(filepath.Join(root, "nested"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "old.txt"), filepath.Join(root, "nested/new.txt")); err != nil {
		t.Fatal(err)
	}
	service := SliceCompletionService{}
	if err := service.Complete(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]
	if slice.Completion == nil || slice.Completion.Outcome != plan.SliceCompletionCommitted {
		t.Fatalf("completion = %+v", slice.Completion)
	}
	output := runCommitTestGitOutput(t, root, "show", "--format=", "--name-status", "--no-renames", "HEAD")
	if got := strings.TrimSpace(output); got != "A\tnested/new.txt\nD\told.txt" {
		t.Fatalf("committed paths = %q", got)
	}
}

func TestCompleteVerifiedSecretPathPolicy(t *testing.T) {
	testenv.SkipIfShort(t)
	for _, name := range []string{"packages/secrets/source.go", "packages/secrets/.env", "outside/secrets.go", "ordinary.go", "deleted secret"} {
		t.Run(name, func(t *testing.T) {
			removed := name == "deleted secret"
			path := name
			if removed {
				path = "packages/secrets/.env"
			}
			request, root := sliceStagingFixture(t, map[string]string{path: "baseline\n"})
			if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, path), []byte("package example\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			snapshot := runtimeconfig.ResolveSettings(nil, configtypes.SettingsValues{"commit_secret_path_allow_prefixes": []byte(`["packages/secrets/"]`)}, runtimeconfig.LoadEnv(nil))
			if removed {
				if err := os.Remove(filepath.Join(root, path)); err != nil {
					t.Fatal(err)
				}
				snapshot = runtimeconfig.LoadEnv(nil)
			}
			service := SliceCompletionService{RuntimeEnv: &snapshot}
			err := service.Complete(context.Background(), request)
			allowed := removed || path == "packages/secrets/source.go" || path == "ordinary.go"
			if (err == nil) != allowed {
				t.Fatalf("completion: %v", err)
			}
			if !allowed {
				if got := runCommitTestGitOutput(t, root, "diff", "--cached"); got != "" {
					t.Fatal("refusal staged changes")
				}
				if got := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]; got.CommitIntent != nil || got.VerificationAttempt != nil {
					t.Fatal("refusal ran gates or persisted intent")
				}
				return
			}
			if err := service.Complete(context.Background(), request); err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, event := range reloadVerifiedCompletion(t, request).Detail().Events {
				if event.Type == "commit_secret_path_exempted" {
					count++
					if event.Reason != "packages/secrets/" || strings.Join(event.Paths, ",") != path || event.HeadSHA == "" || event.SliceID != request.SliceID {
						t.Fatalf("event: %+v", event)
					}
				}
			}
			want := 0
			if path == "packages/secrets/source.go" {
				want = 1
			}
			if count != want {
				t.Fatalf("exemption events = %d, want %d", count, want)
			}
		})
	}
}

func TestCompleteVerifiedInvalidPinsBeforeExecution(t *testing.T) {
	testenv.SkipIfShort(t)
	request := verifiedCompletionFixture(t, CommitPolicySlice, "true")
	service := SliceCompletionService{RuntimeEnv: gateEnvSnapshot(`{"PATH":"bad"}`), CommandRunner: func(context.Context, string, string, []string, io.Writer, io.Writer) error {
		t.Fatal("executed with invalid pins")
		return nil
	}}
	if err := service.Complete(context.Background(), request); err == nil || !strings.Contains(err.Error(), "gate_env") {
		t.Fatalf("got %v", err)
	}
}

func TestCompleteVerifiedSuccessAndRecovery(t *testing.T) {
	testenv.SkipIfShort(t)
	for _, outcome := range []string{plan.SliceCompletionCommitted, plan.SliceCompletionNoChanges, plan.SliceCompletionManualUncommitted} {
		t.Run(outcome, func(t *testing.T) {
			policy := CommitPolicySlice
			if outcome == plan.SliceCompletionManualUncommitted {
				policy = CommitPolicyNone
			}
			request := verifiedCompletionFixture(t, policy, `test "$CI" = tao-pinned`, "true")
			root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
			if outcome != plan.SliceCompletionNoChanges {
				if err := os.WriteFile(filepath.Join(root, "change.go"), []byte("package change\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			service := SliceCompletionService{RuntimeEnv: gateEnvSnapshot(`{"CI":"tao-pinned"}`), CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
				if name == "sh" {
					calls++
				}
				return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
			}}
			if err := service.Complete(context.Background(), request); err != nil {
				t.Fatal(err)
			}
			slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]
			if slice.Completion == nil || slice.Completion.Outcome != outcome || slice.CommitIntent.Verification == nil {
				t.Fatalf("completion = %+v", slice)
			}
			if calls != 2 {
				t.Fatalf("gate count = %d", calls)
			}
			if policy == CommitPolicySlice && (!strings.Contains(slice.CommitIntent.Message, "Tao-Verify-Exit: 1: 0") || !strings.Contains(slice.CommitIntent.Message, "Tao-Verify-Exit: 2: 0")) {
				t.Fatalf("missing ordered trailers: %s", slice.CommitIntent.Message)
			}
			service.RuntimeEnv = gateEnvSnapshot(`{"PATH":"invalid"}`)
			// Claims and the mutable latest attempt must not become recovery authority.
			request.VerificationResults = []plan.VerificationRun{{Command: "forged", Result: "passed"}}
			request.VerificationClaims = []VerificationClaim{{Command: "true", CWD: root, Result: "failed"}}
			request.CommitProposal = nil
			t.Setenv(sliceCompletionOwnerEnv, "dead-session")
			if err := service.Complete(context.Background(), request); err != nil {
				t.Fatalf("recover: %v", err)
			}
			if calls != 2 {
				t.Fatal("reran verification during recovery")
			}
		})
	}
}

func TestCompleteVerifiedInterruptedIntentRecovery(t *testing.T) {
	testenv.SkipIfShort(t)
	setupVerificationIdentityTools(t)
	for _, point := range []string{"before stage", "after stage", "after commit", "staged move"} {
		t.Run(point, func(t *testing.T) {
			request := verifiedCompletionFixture(t, CommitPolicySlice, `printf cache > "$GOLANGCI_LINT_CACHE/entry"`)
			root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
			runCommitTestGitCommand(t, root, "config", "status.showUntrackedFiles", "all")
			writeSliceStagingFile(t, root, "packages/secrets/change.go", "package change\n")
			snapshot := runtimeconfig.ResolveSettings(nil, configtypes.SettingsValues{"commit_secret_path_allow_prefixes": []byte(`["packages/secrets/"]`)}, runtimeconfig.LoadEnv(nil))
			if point == "staged move" {
				runCommitTestGitCommand(t, root, "config", "status.renames", "true")
				if err := os.Rename(filepath.Join(root, "binary.dat"), filepath.Join(root, "moved.dat")); err != nil {
					t.Fatal(err)
				}
			}
			gates := 0
			interrupted := false
			service := SliceCompletionService{RuntimeEnv: &snapshot, CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
				if name == "sh" {
					gates++
				}
				operation := ""
				if name == "git" && len(args) > 2 {
					operation = args[2]
				}
				if !interrupted && ((point != "after commit" && point != "staged move" && operation == "add") || ((point == "after commit" || point == "staged move") && operation == "commit")) {
					interrupted = true
					if point != "before stage" && point != "staged move" {
						if err := commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr); err != nil {
							return err
						}
					}
					return errors.New("interrupted transaction")
				}
				return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
			}}
			if err := service.Complete(context.Background(), request); err == nil {
				t.Fatal("expected interruption")
			}
			record := reloadVerifiedCompletion(t, request)
			intent := record.Detail().Slices.Slices[0].CommitIntent
			if intent == nil || intent.Verification == nil {
				t.Fatal("no frozen intent")
			}
			if point == "staged move" {
				staged := runCommitTestGitOutput(t, root, "diff", "--cached", "--name-status", "--no-renames")
				if !strings.Contains(staged, "D\tbinary.dat\n") || !strings.Contains(staged, "A\tmoved.dat\n") {
					t.Fatalf("move not fully staged: %q", staged)
				}
			}
			exactMessage, exactHash := intent.Message, intent.Hash
			// Cache changes cannot invalidate the frozen worktree fingerprint, and
			// even broken cache setup must not rerun gates during intent recovery.
			cache := filepath.Join(root, ".tao", "cache", "golangci-lint")
			if err := os.WriteFile(filepath.Join(verificationTestCache(t, root), "entry"), []byte("changed cache"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cache, ".gitignore"), []byte("*\n# changed metadata\n"), 0600); err != nil {
				t.Fatal(err)
			}
			// Latest diagnostic evidence may disappear without changing recovery authority.
			rewriteVerifiedSliceFixture(t, request, func(slice *plan.Slice) { slice.VerificationAttempt = nil })
			if reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0].VerificationAttempt != nil {
				t.Fatal("fixture retained latest attempt")
			}
			request.CommitProposal = nil
			request.VerificationResults = []plan.VerificationRun{{Result: "forged"}}
			t.Setenv(sliceCompletionOwnerEnv, "expired-owner")
			if err := service.Complete(context.Background(), request); err != nil {
				t.Fatalf("recover: %v", err)
			}
			if gates != 1 {
				t.Fatalf("reran gates: %d", gates)
			}
			settled := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]
			if settled.CommitIntent.Message != exactMessage || settled.CommitIntent.Hash != exactHash || settled.Completion == nil {
				t.Fatalf("changed frozen intent: %+v", settled)
			}
			if message := strings.TrimRight(runCommitTestGitOutput(t, root, "log", "-1", "--format=%B"), "\n"); message != exactMessage {
				t.Fatal("commit message differs from intent")
			}
			if point == "staged move" {
				changes := runCommitTestGitOutput(t, root, "show", "--format=", "--name-status", "--no-renames", "HEAD")
				if !strings.Contains(changes, "D\tbinary.dat\n") || !strings.Contains(changes, "A\tmoved.dat\n") {
					t.Fatalf("committed move = %q", changes)
				}
			}
			request.Notes = "different notes"
			if err := service.Complete(context.Background(), request); err == nil {
				t.Fatal("accepted conflicting notes")
			}
		})
	}
}

func TestCompleteVerifiedNoneInterruptedBoundaryRecovery(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	for _, drift := range []string{"unchanged", "branch", "head"} {
		t.Run(drift, func(t *testing.T) {
			request := verifiedCompletionFixture(t, CommitPolicyNone, "true")
			root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
			gates := 0
			interrupt := true
			service := SliceCompletionService{CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
				if name == "sh" {
					gates++
				}
				if interrupt && name == "git" && reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0].CommitIntent != nil {
					return errors.New("interrupted after intent")
				}
				return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
			}}
			if err := service.Complete(context.Background(), request); err == nil {
				t.Fatal("expected interruption")
			}
			before := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]
			if before.CommitIntent == nil || before.CommitIntent.Verification == nil || before.Completion != nil {
				t.Fatalf("expected incomplete verified intent: %+v", before)
			}
			switch drift {
			case "branch":
				runCommitTestGitCommand(t, root, "checkout", "-b", "tao/other")
			case "head":
				if err := os.WriteFile(filepath.Join(root, "new.txt"), []byte("unverified tree\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				runCommitTestGitCommand(t, root, "add", "new.txt")
				runCommitTestGitCommand(t, root, "commit", "-m", "external change")
			}
			if status := runCommitTestGitOutput(t, root, "status", "--porcelain"); strings.TrimSpace(status) != "" {
				t.Fatalf("expected clean worktree: %s", status)
			}
			interrupt = false
			err := service.Complete(context.Background(), request)
			after := reloadVerifiedCompletion(t, request).Detail()
			slice := after.Slices.Slices[0]
			if gates != 1 {
				t.Fatalf("reran gates: %d", gates)
			}
			if drift == "unchanged" {
				if err != nil || slice.Completion == nil || slice.Completion.Outcome != plan.SliceCompletionManualUncommitted {
					t.Fatalf("unchanged boundary did not recover: %v; %+v", err, slice)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "changed") {
					t.Fatalf("expected boundary drift refusal: %v", err)
				}
				if slice.Completion != nil || slice.Status != plan.StatusInProgress || len(slice.VerificationResults) != 0 {
					t.Fatalf("settled drifted intent: %+v", slice)
				}
				for _, event := range after.Events {
					if event.Type == plan.EventTypeSliceCompleted {
						t.Fatal("published completion for drifted intent")
					}
				}
			}
		})
	}
}

func TestCompleteVerifiedRecoversBothHistoricalHashesVerbatim(t *testing.T) {
	testenv.SkipIfShort(t)
	for _, legacy := range []bool{true, false} {
		t.Run(map[bool]string{true: "legacy", false: "message-bound"}[legacy], func(t *testing.T) {
			request := verifiedCompletionFixture(t, CommitPolicySlice, "must never run")
			root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
			runCommitTestGitCommand(t, root, "config", "status.showUntrackedFiles", "all")
			writeSliceStagingFile(t, root, "packages/secrets/old.go", "package old\n")
			message := "old unvalidated message"
			if !legacy {
				var err error
				message, err = formatSliceCommitMessage("plan-a", request.SliceID, *request.CommitProposal)
				if err != nil {
					t.Fatal(err)
				}
			}
			request.VerificationResults = []plan.VerificationRun{{Command: "historical command", CWD: root, Result: "passed", Details: "historical prose"}}
			hash, err := sliceCompletionHash("plan-a", request.SliceID, "slice", request.Notes, request.VerificationResults, message)
			if legacy {
				hash, err = legacySliceCompletionHash("plan-a", request.SliceID, "slice", request.Notes, request.VerificationResults)
			}
			if err != nil {
				t.Fatal(err)
			}
			start := request.Record.Detail().Slices.Slices[0].ExecutionStart
			if err := request.Record.RecordSliceCommitIntent(request.SliceID, plan.SliceCommitIntent{Hash: hash, Policy: "slice", StartingBranch: start.Branch, StartingHead: start.Head, Message: message, CreatedAt: request.Now}); err != nil {
				t.Fatal(err)
			}
			startedAt := *request.Record.Detail().Slices.Slices[0].Timing.StartedAt
			if err := plan.AppendEvent(request.Record.Dir(), plan.Event{Type: plan.EventTypeSliceStarted, PlanID: request.Record.Detail().State.Plan.ID, SliceID: request.SliceID, Timestamp: startedAt}); err != nil {
				t.Fatal(err)
			}
			rewriteVerifiedSliceFixture(t, request, func(slice *plan.Slice) { slice.Timing.StartedAt = nil })
			request.CommitProposal = nil
			t.Setenv(sliceCompletionOwnerEnv, "ended")
			service := SliceCompletionService{CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
				if name != "git" {
					t.Fatalf("unexpected command/provider fallback: %s", name)
				}
				return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
			}}
			snapshot := runtimeconfig.ResolveSettings(nil, configtypes.SettingsValues{"commit_secret_path_allow_prefixes": []byte(`["packages/secrets/"]`)}, runtimeconfig.LoadEnv(nil))
			service.RuntimeEnv = &snapshot
			wrong := request
			wrong.VerificationResults = nil
			if err := service.Complete(context.Background(), wrong); err == nil {
				t.Fatal("historical recovery dropped required inputs")
			}
			if err := service.Complete(context.Background(), request); err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimRight(runCommitTestGitOutput(t, root, "log", "-1", "--format=%B"), "\n"); got != message {
				t.Fatalf("rewrote historical message: %q", got)
			}
			settled := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]
			if settled.Timing.StartedAt == nil || !settled.Timing.StartedAt.Equal(startedAt) {
				t.Fatal("historical recovery lost original start")
			}
		})
	}
}

func TestCompleteVerifiedRetryAndDiagnostics(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	request := verifiedCompletionFixture(t, CommitPolicySlice, "first", "go test pkg/example_test.go", "last")
	root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
	if err := os.Mkdir(filepath.Join(root, "pkg"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "example_test.go"), []byte("package example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	request.Record.Detail().Slices.Slices[0].Verification.Steps = []plan.VerificationStep{{Command: "go test pkg/example_test.go", CWD: "pkg"}}
	if err := request.Record.PersistArtifacts(); err != nil {
		t.Fatal(err)
	}
	request.VerificationClaims = []VerificationClaim{{Command: "go test pkg/example_test.go", CWD: filepath.Join(root, "pkg"), Result: "passed", Details: "must not become evidence"}}
	failLast := true
	var commands []string
	service := SliceCompletionService{CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
		if name != "sh" {
			return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
		}
		commands = append(commands, args[1])
		if args[1] == "go test pkg/example_test.go" {
			_, _ = io.WriteString(stderr, "No test files found")
			return commandrunner.DefaultLocal(ctx, cwd, "sh", []string{"-c", "exit 1"}, stdout, stderr)
		}
		if args[1] == "last" && failLast {
			return errors.New("failed last gate")
		}
		return nil
	}}
	if err := service.Complete(context.Background(), request); err == nil {
		t.Fatal("accepted failed last gate")
	}
	record := reloadVerifiedCompletion(t, request)
	snapshot := record.Detail().Slices.Slices[0].VerificationAttempt
	if snapshot == nil || len(snapshot.Runs) != 4 || snapshot.Runs[2].OriginalCommand == "" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	request.Record = record
	if err := recordVerificationDiagnostics(request, *snapshot); err != nil {
		t.Fatal(err)
	}
	if err := recordVerificationDiagnostics(request, *snapshot); err != nil {
		t.Fatal(err)
	}
	events := reloadVerifiedCompletion(t, request).Detail().Events
	for _, kind := range []string{plan.EventTypeVerificationCommandInvalid, plan.EventTypeVerificationClaimMismatch} {
		found := 0
		for _, event := range events {
			if event.Type == kind {
				found++
				if event.VerificationAttemptID != snapshot.AttemptID || event.SliceID != request.SliceID || event.PlanID != "plan-a" {
					t.Fatalf("missing diagnostic identity: %+v", event)
				}
				if kind == plan.EventTypeVerificationCommandInvalid && (event.Command != "go test pkg/example_test.go" || event.CorrectedCommand != "go test example_test.go" || event.Result != "passed" || event.ExitCode == nil || *event.ExitCode != 1) {
					t.Fatalf("successful correction lost original failure: %+v", event)
				}
			}
		}
		if found != 1 {
			t.Fatalf("%s count = %d", kind, found)
		}
	}
	failLast = false
	if err := service.Complete(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	settled := reloadVerifiedCompletion(t, request).Detail()
	if len(commands) != 8 || commands[0] != "first" || commands[4] != "first" {
		t.Fatalf("retry skipped gates: %v", commands)
	}
	if settled.Slices.Slices[0].CommitIntent.Verification.AttemptID == snapshot.AttemptID {
		t.Fatal("conflated distinct attempts")
	}
	if countPlanEvents(settled.Events, plan.EventTypeVerificationCommandInvalid) != 2 || countPlanEvents(settled.Events, plan.EventTypeVerificationClaimMismatch) != 2 {
		t.Fatal("lost distinct diagnostics")
	}
	message := settled.Slices.Slices[0].CommitIntent.Message
	if !strings.Contains(message, "Tao-Verify-Exit: 2: 1") || !strings.Contains(message, "Tao-Verify-Exit: 3: 0") {
		t.Fatalf("lost correction trailers: %s", message)
	}
}

func TestCompleteVerifiedOptionalClaimsNeverAuthorizeOrLeak(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	for _, mode := range []string{"absent", "matched", "mismatched", "unmatched"} {
		t.Run(mode, func(t *testing.T) {
			request := verifiedCompletionFixture(t, CommitPolicyNone, "true")
			root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
			if mode != "absent" {
				claim := VerificationClaim{Command: "true", CWD: root, Result: "passed", Details: strings.Repeat("claim-secret", 1000)}
				if mode == "mismatched" {
					claim.Result = "failed"
				}
				if mode == "unmatched" {
					claim.Command = "never executed"
				}
				request.VerificationClaims = []VerificationClaim{claim}
			}
			service := SliceCompletionService{CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
				if name == "sh" {
					_, err := io.WriteString(stdout, "password=output-secret")
					return err
				}
				return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
			}}
			if err := service.Complete(context.Background(), request); err != nil {
				t.Fatal(err)
			}
			detail := reloadVerifiedCompletion(t, request).Detail()
			results := detail.Slices.Slices[0].VerificationResults
			if len(results) != 1 || results[0].Source != plan.VerificationSourceTao || results[0].Result != "passed" || !strings.Contains(results[0].Details, "output-secret") {
				t.Fatalf("lost local observed evidence: %+v", results)
			}
			mismatches := 0
			for _, event := range detail.Events {
				if event.Type != plan.EventTypeVerificationClaimMismatch {
					continue
				}
				mismatches++
				if event.Command != "true" || event.Result != "passed" || event.ClaimedResult != "failed" || event.VerificationAttemptID != detail.Slices.Slices[0].VerificationAttempt.AttemptID {
					t.Fatalf("incorrect bounded mismatch: %+v", event)
				}
				encoded, _ := json.Marshal(event)
				if strings.Contains(string(encoded), "secret") || len(encoded) > 1024 {
					t.Fatalf("unbounded/private mismatch event: %s", encoded)
				}
			}
			want := 0
			if mode == "mismatched" {
				want = 1
			}
			if mismatches != want {
				t.Fatalf("mismatches = %d, want %d", mismatches, want)
			}
		})
	}
}

func TestCompleteVerifiedReloadedAdmissionAndLock(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	for _, reason := range []string{"approval", "dependency", "policy", "selected", "boundary", "branch", "lock"} {
		t.Run(reason, func(t *testing.T) {
			request := verifiedCompletionFixture(t, CommitPolicySlice, "true")
			record := reloadVerifiedCompletion(t, request)
			detail := record.Detail()
			switch reason {
			case "approval":
				detail.Slices.Slices[0].Approval = &plan.Approval{Required: true}
			case "dependency":
				detail.Slices.Slices[0].DependsOn = []string{"missing"}
			case "policy":
				detail.State.Plan.LastRunCommitPolicy = "plan"
			case "selected":
				detail.State.Plan.CurrentSlice = new("another")
			case "boundary":
				detail.Slices.Slices[0].ExecutionStart = nil
			case "branch":
				runCommitTestGitCommand(t, detail.Slices.Slices[0].ExecutionRoot, "checkout", "-b", "changed")
			case "lock":
				release, err := acquireSliceCompletionLock(record.Dir())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = release() }()
			}
			if err := record.PersistArtifacts(); err != nil {
				t.Fatal(err)
			}
			if reason == "boundary" {
				rewriteVerifiedSliceFixture(t, request, func(slice *plan.Slice) { slice.ExecutionStart = nil })
			}
			service := SliceCompletionService{CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
				if name != "git" {
					t.Fatalf("gate/provider ran before admission: %s", name)
				}
				return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
			}}
			if err := service.Complete(context.Background(), request); err == nil {
				t.Fatal("accepted unsafe admission")
			}
			if slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]; slice.CommitIntent != nil || slice.VerificationAttempt != nil {
				t.Fatal("persisted before admission")
			}
		})
	}
}

func rewriteVerifiedSliceFixture(t *testing.T, request SliceCompletionRequest, change func(*plan.Slice)) {
	t.Helper()
	record := reloadVerifiedCompletion(t, request)
	artifact := record.Detail().Slices
	change(&artifact.Slices[0])
	payload, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(record.Dir(), "slices.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteVerifiedOwnerEndsDuringGate(t *testing.T) {
	request := verifiedCompletionFixture(t, CommitPolicySlice, "true")
	_, closeOwner, err := startSliceCompletionLifetime(context.Background(), request.Record.Dir(), request.SliceID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeOwner() }()
	owner, err := readCompletionOwner(request.Record.Dir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(sliceCompletionOwnerEnv, owner.Token)
	service := SliceCompletionService{CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
		if name == "sh" {
			return closeOwner()
		}
		return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
	}}
	if err := service.Complete(context.Background(), request); err == nil {
		t.Fatal("completed after owner exit")
	}
	if slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]; slice.CommitIntent != nil || slice.VerificationAttempt == nil {
		t.Fatalf("owner death snapshot/intent = %+v", slice)
	}
}

func TestCompleteVerifiedCacheExclusion(t *testing.T) {
	testenv.SkipIfShort(t)
	setupVerificationIdentityTools(t)
	t.Setenv("GOLANGCI_LINT_CACHE", t.TempDir())
	for _, mode := range []string{"no ignore rule", "ignored tao", "unrelated file", "nested untracked", "tracked changed", "tracked vanished", "second gate"} {
		t.Run(mode, func(t *testing.T) {
			command := `printf 'cache contents' > "$GOLANGCI_LINT_CACHE/entry"`
			dirt := ""
			if mode == "unrelated file" {
				dirt = "unrelated.txt"
			}
			wantDrift := "appeared:\n  unrelated.txt (untracked)"
			switch mode {
			case "second gate":
				dirt = "unrelated.txt"
				command += "; touch " + dirt
			case "unrelated file":
				command += "; touch " + dirt
			case "nested untracked":
				dirt = "gate-output/nested.txt"
				command += "; mkdir gate-output; touch " + dirt
				wantDrift = "appeared:\n  gate-output/nested.txt (untracked)"
			case "tracked changed":
				dirt = "binary.dat"
				command += "; printf changed > binary.dat"
				wantDrift = "changed:\n  binary.dat"
			case "tracked vanished":
				dirt = "binary.dat"
				command += "; rm binary.dat"
				wantDrift = "vanished:\n  binary.dat"
			}
			commands := []string{command}
			gateIndex := 1
			if mode == "second gate" {
				commands = []string{"true", command}
				gateIndex = 2
			}
			request := verifiedCompletionFixture(t, CommitPolicySlice, commands...)
			root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
			if mode == "ignored tao" {
				if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".tao/\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, "change.go"), []byte("package change\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(mode, "tracked ") {
				if err := os.WriteFile(filepath.Join(root, "binary.dat"), []byte("slice work"), 0600); err != nil {
					t.Fatal(err)
				}
				runCommitTestGitCommand(t, root, "add", "binary.dat")
			}
			parent := runCommitTestGitOutput(t, root, "rev-parse", "HEAD")
			index := runCommitTestGitOutput(t, root, "write-tree")
			service := SliceCompletionService{CommandRunner: commandrunner.DefaultLocal}
			err := service.Complete(context.Background(), request)
			slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]
			if dirt != "" {
				if err == nil || slice.CommitIntent != nil || slice.Completion != nil {
					t.Fatalf("unrelated gate dirt bypassed safeguards: %+v, %v", slice, err)
				}
				if !strings.Contains(err.Error(), wantDrift) || !strings.Contains(err.Error(), "no intent recorded") {
					t.Fatalf("missing drift diagnostic %q: %v", wantDrift, err)
				}
				annotation := fmt.Sprintf(" — first observed after gate %d: printf", gateIndex)
				if strings.Count(err.Error(), annotation) != 1 {
					t.Fatalf("missing or duplicate gate annotation %q: %v", annotation, err)
				}
				t.Log(err)
				status := runCommitTestGitOutput(t, root, "status", "--porcelain", "--untracked-files=all")
				if !strings.Contains(status, dirt) || strings.Contains(status, "golangci-lint") {
					t.Fatalf("unexpected visible dirt: %s", status)
				}
				if runCommitTestGitOutput(t, root, "rev-parse", "HEAD") != parent || strings.TrimSpace(runCommitTestGitOutput(t, root, "write-tree")) != strings.TrimSpace(index) {
					t.Fatal("mutated Git after gate drift")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if slice.Completion == nil || slice.Completion.Outcome != plan.SliceCompletionCommitted || slice.CommitIntent.Verification == nil {
				t.Fatalf("completion=%+v", slice)
			}
			cacheFile := filepath.Join(verificationTestCache(t, root), "entry")
			if data, err := os.ReadFile(cacheFile); err != nil || string(data) != "cache contents" { //nolint:gosec // G304: fixed file in a test-owned temporary worktree.
				t.Fatalf("cache contents=%q err=%v", data, err)
			}
			tracked := runCommitTestGitOutput(t, root, "ls-tree", "-r", "--name-only", "HEAD")
			if strings.Contains(tracked, ".tao/") || !strings.Contains(tracked, "change.go") {
				t.Fatalf("committed files=%s", tracked)
			}
			if status := runCommitTestGitOutput(t, root, "status", "--porcelain", "--untracked-files=all"); strings.TrimSpace(status) != "" {
				t.Fatalf("cache escaped Git ignore: %s", status)
			}
		})
	}
}

func TestCompleteVerifiedRepositoryGate(t *testing.T) {
	testenv.SkipIfShort(t)
	for _, mode := range []string{"mutating", "safe", "existing edit", "failure"} {
		t.Run(mode, func(t *testing.T) {
			request := verifiedCompletionFixture(t, CommitPolicySlice, "sh verify.sh")
			root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
			put := func(name, content string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// A repository-owned fixture, not a Tao restoration mechanism. On success
			// it restores the exact entry bytes; on failure it retains diagnostic dirt.
			put("metadata", "version=1\n")
			put("check.sh", "printf 'bump\\n' >> metadata\n[ ! -f fail-check ]\n")
			wrapper := "sh check.sh\n"
			if mode != "mutating" {
				wrapper = "set -eu\nsaved=$(mktemp)\ntrap 'rm -f \"$saved\"' EXIT\ncp metadata \"$saved\"\nsh check.sh\ncp \"$saved\" metadata\n"
			}
			put("verify.sh", wrapper)
			runCommitTestGitCommand(t, root, "add", "metadata", "check.sh", "verify.sh")
			runCommitTestGitCommand(t, root, "commit", "-m", "repository verification fixture")
			parent := strings.TrimSpace(runCommitTestGitOutput(t, root, "rev-parse", "HEAD"))
			rewriteVerifiedSliceFixture(t, request, func(slice *plan.Slice) { slice.ExecutionStart.Head = parent })
			wantMetadata := "version=1\n"
			if mode == "existing edit" {
				wantMetadata += "intentional edit\n"
				put("metadata", wantMetadata)
			}
			put("change.go", "package change\n")
			if mode == "failure" {
				put("fail-check", "fail\n")
			}
			if mode == "safe" || mode == "existing edit" {
				for range 2 {
					if err := commandrunner.DefaultLocal(context.Background(), root, "sh", []string{"verify.sh"}, io.Discard, io.Discard); err != nil {
						t.Fatal(err)
					}
					if data, err := os.ReadFile(filepath.Join(root, "metadata")); err != nil || string(data) != wantMetadata { //nolint:gosec // G304: fixed metadata file in the test-owned temporary worktree.
						t.Fatalf("repeatable wrapper lost entry bytes: %q, %v", data, err)
					}
				}
			}
			index := runCommitTestGitOutput(t, root, "write-tree")
			service := SliceCompletionService{CommandRunner: commandrunner.DefaultLocal}
			err := service.Complete(context.Background(), request)
			slice := reloadVerifiedCompletion(t, request).Detail().Slices.Slices[0]
			if mode == "mutating" || mode == "failure" {
				if err == nil || slice.CommitIntent != nil || slice.Completion != nil {
					t.Fatalf("unsafe completion: %+v, %v", slice, err)
				}
				if strings.TrimSpace(runCommitTestGitOutput(t, root, "rev-parse", "HEAD")) != parent || runCommitTestGitOutput(t, root, "write-tree") != index {
					t.Fatal("refusal mutated HEAD or index")
				}
				if mode == "mutating" {
					for _, want := range []string{"metadata", "tracked files changed during verification", "repository-owned", "inside the declared command", "pre-call cleanup"} {
						if !strings.Contains(err.Error(), want) {
							t.Errorf("missing %q: %v", want, err)
						}
					}
				} else if slice.VerificationAttempt == nil || len(slice.VerificationAttempt.Runs) != 1 || slice.VerificationAttempt.Runs[0].Result != "failed" {
					t.Fatalf("missing failed-gate diagnostic state: %+v", slice.VerificationAttempt)
				}
				wantMetadata += "bump\n"
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if slice.Completion == nil || slice.Completion.Outcome != plan.SliceCompletionCommitted {
					t.Fatalf("missing committed completion: %+v", slice)
				}
				if got := runCommitTestGitOutput(t, root, "show", "HEAD:metadata"); strings.TrimSpace(got) != strings.TrimSpace(wantMetadata) {
					t.Fatalf("committed metadata = %q", got)
				}
				if got := runCommitTestGitOutput(t, root, "show", "HEAD:change.go"); !strings.Contains(got, "package change") {
					t.Fatalf("lost intentional source edit: %q", got)
				}
			}
			if data, err := os.ReadFile(filepath.Join(root, "metadata")); err != nil || string(data) != wantMetadata { //nolint:gosec // G304: fixed metadata file in the test-owned temporary worktree.
				t.Fatalf("metadata = %q, %v; want %q", data, err, wantMetadata)
			}
		})
	}
}

func TestDescribeVerificationBoundaryDriftGuidance(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"tracked", "untracked", "mixed", "identity/index/declaration"} {
		t.Run(mode, func(t *testing.T) {
			before := verifiedCompletionInspection{}
			after := verifiedCompletionInspection{paths: map[string]string{}, untracked: map[string]bool{}}
			if mode == "identity/index/declaration" {
				after.branch, after.indexFingerprint, after.declaration = "new", "new", "new"
			} else {
				after.fingerprint = "changed"
				if mode != "untracked" {
					after.paths["metadata"] = "changed"
				}
				if mode != "tracked" {
					after.paths["output"] = "new"
					after.untracked["output"] = true
				}
			}
			got := describeVerificationBoundaryDrift(before, after, nil)
			for text, want := range map[string]bool{
				"tracked files changed during verification":     mode == "tracked" || mode == "mixed",
				"Untracked paths changed during verification":   mode == "untracked" || mode == "mixed",
				"repository-owned safe verification entrypoint": mode != "identity/index/declaration",
				"branch changed":                  mode == "identity/index/declaration",
				"index fingerprint changed":       mode == "identity/index/declaration",
				"declaration digest changed":      mode == "identity/index/declaration",
				"timing alone does not identify":  true,
				"does not bypass boundary checks": true,
				"tao slice-blocked":               true,
				"Next: remove":                    false,
			} {
				if strings.Contains(got, text) != want {
					t.Errorf("contains %q = %t, want %t: %s", text, !want, want, got)
				}
			}
		})
	}
}

func TestDescribeVerificationBoundaryDrift(t *testing.T) {
	t.Parallel()
	before := verifiedCompletionInspection{
		verifiedCompletionBoundary: verifiedCompletionBoundary{fingerprint: "before", branch: "old"},
		paths:                      make(map[string]string), untracked: make(map[string]bool),
	}
	after := verifiedCompletionInspection{
		verifiedCompletionBoundary: verifiedCompletionBoundary{fingerprint: "after", branch: "new"},
		paths:                      make(map[string]string), untracked: make(map[string]bool),
	}
	for i := range 23 {
		suffix := fmt.Sprintf("%02d", i)
		after.paths["appeared/"+suffix] = "new"
		after.untracked["appeared/"+suffix] = true
		before.paths["changed/"+suffix] = "old"
		after.paths["changed/"+suffix] = "new"
		before.paths["vanished/"+suffix] = "old"
	}
	after.paths["vanished/00"] = "deleted"
	after.paths["appeared/00\n\x1b\t"] = "new"
	before.paths["unchanged"] = "same"
	after.paths["unchanged"] = "same"
	got := describeVerificationBoundaryDrift(before, after, nil)
	for _, want := range []string{
		"branch changed\n", "appeared:\n", "changed:\n", "vanished:\n",
		"  appeared/00 (untracked) — unattributed\n", "  ... and 4 more\n",
		`appeared/00\n�\t`, "Next:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Count(got, "  ... and 3 more\n") != 2 || strings.Count(got, "\n  ") != 63 {
		t.Fatalf("per-category caps not enforced: %s", got)
	}
	for _, unwanted := range []string{"\x1b", "\t", "00\n\x1b", "unchanged", "/22"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unexpected %q in %s", unwanted, got)
		}
	}
	for _, prefix := range []string{"appeared/", "changed/", "vanished/"} {
		if strings.Index(got, prefix+"01") > strings.Index(got, prefix+"02") {
			t.Errorf("unsorted category %s", prefix)
		}
	}
}

func TestDescribeVerificationBoundaryDriftAttribution(t *testing.T) {
	t.Parallel()
	before := verifiedCompletionInspection{paths: map[string]string{"path": "old"}}
	after := verifiedCompletionInspection{
		verifiedCompletionBoundary: verifiedCompletionBoundary{fingerprint: "new"},
		paths:                      map[string]string{"path": "new"},
	}
	for _, tc := range []struct {
		name         string
		observations []gateWorktreeObservation
		want         string
	}{
		{"first", []gateWorktreeObservation{{Index: 1, Command: "first\n\tcommand", Available: true, Paths: after.paths}}, `first observed after gate 1: first\n\tcommand`},
		{"second", []gateWorktreeObservation{{Index: 1, Available: true, Paths: before.paths}, {Index: 2, Command: "second", Available: true, Paths: after.paths}}, "first observed after gate 2: second"},
		{"after", []gateWorktreeObservation{{Index: 1, Available: true, Paths: before.paths}}, "after gates"},
		{"unavailable", []gateWorktreeObservation{{Index: 1}, {Index: 2, Available: true, Paths: after.paths}}, "unattributed"},
		{"missing", []gateWorktreeObservation{{Index: 2, Available: true, Paths: after.paths}}, "unattributed"},
		{"none", nil, "unattributed"},
		{"deleted then recreated", []gateWorktreeObservation{{Index: 1, Command: "delete", Available: true, Paths: map[string]string{"path": "deleted"}}, {Index: 2, Available: true, Paths: after.paths}}, "first observed after gate 1: delete"},
		{"absent", []gateWorktreeObservation{{Index: 1, Command: "remove", Available: true}}, "first observed after gate 1: remove"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := describeVerificationBoundaryDrift(before, after, tc.observations)
			for _, want := range []string{
				"  path — " + tc.want + "\n",
				"timing alone does not identify which command or process changed the boundary. A gate annotation records the first gate after which the change was observed; it is not proof that the gate caused it.",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q: %s", want, got)
				}
			}
		})
	}
}

func TestCompleteVerifiedIgnoresBuildArtifacts(t *testing.T) {
	testenv.SkipIfShort(t)
	t.Parallel()
	request := verifiedCompletionFixture(t, CommitPolicyNone, "true")
	root := request.Record.Detail().Slices.Slices[0].ExecutionRoot
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("build-output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := SliceCompletionService{CommandRunner: func(ctx context.Context, cwd, name string, args []string, stdout, stderr io.Writer) error {
		if name == "sh" {
			return os.WriteFile(filepath.Join(root, "build-output"), []byte("ignored artifact"), 0o600)
		}
		return commandrunner.DefaultLocal(ctx, cwd, name, args, stdout, stderr)
	}}
	if err := service.Complete(context.Background(), request); err != nil {
		t.Fatal(err)
	}
}
