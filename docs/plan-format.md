# Tao Plan Format

Tao plans are local execution artifacts for agent work. They preserve planning intent, divide work into serial slices, and record progress as slices run.

This document is the artifact contract for Tao contributors and advanced users. For command reference and day-to-day workflow judgment, use the project [`README.md`](../README.md) and [usage guide](usage-guide.md). Maintainers working on persistence and compatibility should follow the [mutation-journal protocol](plan-mutation-journal.md), [typed clear-vs-preserve design](design/typed-clear-seam.md), and [single-squash conflict resolution](design/single-squash-resolution.md); those documents explain implementation mechanics while this page defines observable artifact behavior.

```mermaid
flowchart LR
    Create["/tao-slice<br/>tao init"] --> Dir["Tao data home<br/>repos/&lt;repo-id&gt;/plans/&lt;plan-id&gt;/"]
    Dir --> State["state.json<br/>required"]
    Dir --> Slices["slices.json<br/>required"]
    Dir --> Events["events.jsonl<br/>optional append log"]
    Dir --> Context["Markdown context<br/>plan, brief, handoff"]
    Dir --> Review["review.md<br/>optional runtime review"]
    Dir --> Ops["runtime operations<br/>agent log, locks, journal"]
    Dir --> Sidecars["local sidecars<br/>legacy planning metadata"]

    Run["tao run"] --> State
    Run --> Slices
    Run --> Events
    Validate["tao validate"] --> State
    Validate --> Slices
```

Session wrap-up warnings are transient implementation/rework advice, not events or lifecycle evidence; they do not change the completion deadline or recovery contract. Resume notes are not plan artifacts: `slice-blocked --resume-note-file` may publish disposable, untrusted context to a private data-home cache outside worktrees. Only an ordinarily admitted same-slice continuation consumes fresh context; loaders, state/events, and share-safe reports never include note text. See [agent-input trust](agent-input-trust.md).

## Plan Directory

A plan directory is usually allocated by `/tao-slice` through:

```sh
tao init --slug <short-slug> --json
```

The command registers the current Git repository and returns `plan.dir` under Tao's data home. Tao uses the first non-empty location in this order:

1. `TAO_DATA_HOME`
2. `XDG_DATA_HOME/tao`
3. `HOME/.local/share/tao`

If none of those environment values is available, the final fallback is the relative path `./.local/share/tao`. The selected root contains repository-scoped plans:

```text
<data-home>/
└── repos/<repo-id>/
    ├── plans/<plan-id>/
    ├── planner-routes/<route-id>.json
    └── planning-refusals/<plan-id>.log
```

Normal CLI commands default to the current repository's plan scope. `tao repo list`, `tao repo show <repo-id>`, and `tao repo doctor` inspect the centralized repository registry without mutating repositories. Runtime commands can still read plans from `--plans-dir DIR` or from an explicit plan path when a caller intentionally opts out of the default scope.

Plan loaders validate plan-directory artifacts and must not depend on unrelated data-home sidecars for plan validity.

`planner-routes/` is a repository-scoped, local, bounded, non-plan sidecar ledger
(schema `tao.planner.route.v1`). It records planner assignments, observed treatment,
attempts, and exact plan links separately from plan artifacts. It is
non-authoritative: never lifecycle or recovery evidence, never copied into plan
state, plan events, or merge-batch telemetry. Plan loaders never read it.

`planning-refusals/<plan-id>.log` preserves a refused planning session's bounded (4 MiB), local-only diagnostic log outside the deleted allocation; it is never lifecycle or recovery evidence and plan loaders never read it.

## File Contract

### Plan artifacts and context

| File | Loader requirement | New `/tao-slice` expectation | Purpose |
| --- | --- | --- | --- |
| `state.json` | Required | Required | Mutable plan lifecycle and queue state. |
| `slices.json` | Required | Required | Executable slice definitions and verification commands. |
| `events.jsonl` | Optional | Created | Append-only lifecycle and telemetry events. Invalid lines warn, not fail. |
| `plan.md` | Optional | Created | Human-readable goal, constraints, decisions, assumptions, risks, and slice overview. |
| `planning-brief.md` | Optional, warning if missing/malformed | Created | Fixed-section compact planning summary for future build agents. |
| `handoff.md` | Optional | Created | Concise future-agent context without duplicating Tao-owned run protocol. |
| `review.md` | Optional | Absent | Latest persisted human-readable agent review output. When present, it belongs to the same recoverable artifact mutation as the matching state and event changes. |

The `/tao-slice` expectation describes planning-agent output. `review.md` is not planning input: Tao owns the runtime-created copy of review output. Legacy planning-session sidecars are not part of the live contract. See [Legacy / backward-compatibility (read-only)](#legacy--backward-compatibility-read-only).

### Runtime operation files

These files are Tao-owned operational state, not agent-authored plan artifacts or extension points:

| File | Lifetime | Purpose |
| --- | --- | --- |
| `agent-run.log` | Created and appended by agent-backed runtime sessions | Captured session log read by `tao log`; it is diagnostic data, not lifecycle or recovery authority. |
| `ui-launch.log` | Created and truncated by each detached dashboard action for that plan | Stderr of the detached `tao` child (run, approve, single merge); best-effort, local-only, diagnostic data, never lifecycle or recovery authority, never read by plan loaders. Detached batch merge uses `<data-home>/repos/<repo-id>/merge-batches/ui-launch.log` instead, with the same semantics. |
| `prompts/` | Created by non-interactive agent sessions | One file per session with a header and raw rendered prompt; best-effort, local-only, never lifecycle or recovery authority, and never read by plan loaders. |
| `.run.lock` | Present while a plan driver owns the plan; normally removed on release | Cross-process run ownership and contention metadata. |
| `.mutation.lock` | Created by journal-capable persistence and retained | Stable-inode advisory lock shared by journal writers and recovering readers. |
| `.mutation.json` | Present only while a journaled mutation needs settlement | Tao-owned roll-forward intent; absent after successful settlement. |

Operational logs and locks are not validated as plan content and never replace `state.json`, `slices.json`, or lifecycle events as durable workflow evidence.

### Recoverable artifact mutations

Tao-owned persistence may use `.mutation.json` to make a non-empty combination
of `state.json`, `slices.json`, optional `review.md`, and lifecycle events settle
as one roll-forward mutation. A valid pending journal is authoritative and is
settled before mutable artifact state is exposed. A malformed, mismatched, or
unsupported journal makes the plan unreadable; Tao does not guess, roll back, or
delete the intent.

The journal does not change required-artifact schemas, except that
transaction-owned events may carry `mutation_id`. Plans without a journal retain
the tolerant legacy load path, including historical torn state/slices
combinations and events without `mutation_id`. The journal is Tao-owned recovery
metadata, not an agent or consumer extension point. See
[Plan Mutation Journal](plan-mutation-journal.md) for payload preparation,
settlement order, replay, validation, and limitations.

## Context Markdown

### `planning-brief.md`

New plans should include a concise planning brief with these fixed headings:

- `User Goal`
- `Constraints`
- `Non-goals`
- `Expected Files/Packages`
- `Validation Strategy`
- `Review Focus`
- `Open Questions`

Missing or malformed briefs are warning-only findings so existing plan directories remain compatible. `tao validate` does not check for the `Review Focus` heading.

## Explicit parking

Optional `state.plan.parking` is `{ "reason": "awaiting owner decision",
"parked_at": "2026-11-11T20:00:00Z" }`. Absent or null means unparked, including
historical plans. `tao park <id> --reason TEXT` records trimmed, nonblank UTF-8
text of at most 1000 bytes without control characters and a UTC timestamp.
`tao unpark <id>` explicitly clears the marker. Both serialize under the plan
run lock, reload, and journal state plus audit event atomically/recoverably.
Repeated same-state calls do not change the marker or append events; changing
a reason requires unpark then park.

Parking is not a lifecycle status. It excludes plans from Active/Runnable views
and refuses every run mode until explicit unpark, without changing slices,
blockers, approvals, intents, workspace metadata or merge eligibility. Parked
terminal plans appear under Parked on the dashboard Plans page; unpark restores
ordinary History routing without reviving them. Reasons are untrusted and
human-facing projections normalize unsafe terminal text.

`plan_parked` records the reason; `plan_unparked` records its removal. Both carry
plan ID, UTC timestamp, and a unique `parking_operation_id` that keeps separate
reversible operations distinct even at equal supplied timestamps. These events are audit-only: loaders never reconstruct
the marker from them, and they grant no lifecycle, recovery or merge authority.
They do not count as insights human interventions.

## State Lifecycle

Rework slices are refused before a session when any `expected_files` entry
matches no path in the union of every other slice's `expected_files`, regardless
of status or rework round. Matching uses path overlap, including directory
entries. Approval refusal takes precedence. A recorded amendment whose `fields`
contains `expected_files` exempts that slice; original (round-0) slices and
legacy plans with an empty other-slice union are not gated. This is a runnable
error, not a lifecycle status or rework stop event. `amend_scope` is the
progress-class next action: `tao edit amend PLAN SLICE --reason-file FILE`
with one `--allow-file PATH` per sorted conflicting path. Its recovery
alternative is `tao edit remove PLAN SLICE` to reject the scope expansion.

Plan status values:

| Status | Meaning |
| --- | --- |
| `planned` | Plan exists but no slice is currently running. |
| `in_progress` | At least one slice has started or work remains after a completed slice. |
| `in_review` | All slices are complete and the plan is awaiting a successful review. |
| `reviewed` | Review completed without requested changes; an approved review may be merged or paired with matching PR metadata. |
| `changes_requested` | Review completed with requested changes; an ordinary `tao run` reopens it through automatic rework by default, and `tao rework` is the manual form. |
| `completed` | Tao's lifecycle is terminal through recorded merge evidence or a qualifying reviewed PR handoff. |
| `abandoned` | The unfinished plan was intentionally made terminal with a durable reason; this does not assert completion, approval, PR success, or merge integration. |
| `blocked` | Work cannot continue without a fix, decision, approval, or dependency. |

There are two current completion paths:

- The no-PR path records integration into the default branch and appends a current `plan_merged` event. A plan whose slices all recorded `no_changes` at the live branch tip, with that tip ancestral to default and an approved review at that head, records `plan_merged` with the plan branch and the unchanged current default head without creating a commit.
- The PR path requires a current review with status `completed` and verdict `approve`, plus recorded pull-request metadata whose head SHA exactly matches the review's same non-empty head. This is local workflow completion only: Tao does not query or assert the remote PR's merge, review, CI, open/closed, or draft state. Lifecycle readers apply this predicate too, so existing matching artifacts project `completed` without requiring a rewrite first.

`tao abandon --reason TEXT PLAN` transitions any non-completed lifecycle state to `abandoned`. It trims and bounds the required reason, serializes through the ordinary per-plan run lock, reloads under that lock, and refuses unsettled automatic slice-completion, workspace-rebase, single-merge, or pull-request transactions. Repeating the command is idempotent: the first `plan_abandoned` event remains authoritative for reason and timestamp. Abandonment preserves slices, reviews, prior events, telemetry, Git and workspace evidence, branches, and worktrees; cleanup remains an explicit preview-first operation.

In `tao show --json` (`tao.show.v1`), `abandonment.reason` contains the complete reason with whitespace and control characters normalized to single spaces, or `No abandonment reason was recorded.` when empty. Human-readable views retain a 96-rune excerpt; neither projection changes durable evidence.

Only a current `plan_merged` event in `events.jsonl` proves integration into the default branch; `status: completed` alone does not. A later `plan_reopened` supersedes earlier review, PR-completion, and merge evidence until the reworked head is reviewed and recorded again. Plans written by releases predating merge-event tracking may carry `status: completed` without modern merge or qualifying PR evidence. Status projection trusts that persisted legacy status rather than demoting historical plans to `in_review` on upgrade, and report projection retains its legacy merged-outcome inference for those records.

`state.json` owns repository context and the queue. New plans should record `repo.base_commit` as the Git commit that was current when the plan was sliced; `tao staleness PLAN` uses it to detect likely stale pending slices after later commits.

- `plan.change_type` records the planning-time Conventional Commit type for the whole plan. New plans require exactly one of `feat`, `fix`, `docs`, `style`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`, or `revert`. Repository-facing category names map `feat` to `feature` and preserve every other supported type unchanged. Historical plans that omit the field remain readable and runnable; an invalid non-empty value produces a validation warning.
- `plan.decision` records the structured rationale for the planning recommendation. New plans require `problem`, `why_now`, `expected_benefit`, `readiness`, one or more `success_criteria`, `disposition`, `disposition_reason`, and the complete `priority` object. `readiness` is `ready`, `needs_refinement`, or `blocked`; `disposition` is `ready`, `conditional`, `deferred`, or `obsolete`. The prose fields and every criterion are non-empty and should state material uncertainty instead of inventing deadlines or business priority.
- `plan.decision.priority.level` is `must`, `should`, or `could`. The dimensional fields `impact` (benefit magnitude), `urgency` (time sensitivity), `risk` (downside), and `confidence` (confidence in the assessment) independently use `low`, `medium`, or `high`; `effort` (implementation size) is `small`, `medium`, or `large`. These values explain tradeoffs; Tao does not calculate an aggregate score.
- `plan.sequence` records a one-based `position` within a positive `total`. A standalone plan uses `1` of `1`. Optional relationships identify an exact plan in the same repository, use `before`, `after`, or `related`, and include a reason. Multi-plan slicing allocates every plan before writing positions and IDs; when one plan should run after another, it uses an `after` relationship to the already allocated ID.
- Decision and sequence metadata is advisory. It does not make work runnable, satisfy slice dependencies or approvals, bypass repository and lifecycle checks, authorize execution, or prove completion. Runtime commands continue to enforce their ordinary gates.
- Optional `plan.runtime_prerequisites` is a bounded list of strict execution dependencies. Each entry contains an exact `plan_id` from the same repository and a non-empty `reason`; self-references, duplicate targets, malformed entries, and resolvable cycles produce validation warnings. A prerequisite is satisfied only when the referenced plan has durable Tao merge evidence and that merge is an ancestor of the selected execution baseline. Sequence order and relationships never create or satisfy a runtime prerequisite.
- Historical plans may omit decision, sequence, and runtime-prerequisite metadata. They remain readable and valid, and overview projection may use bounded `planning-brief.md` or `plan.md` prose without inferring categorical priority or disposition; consumers must present that fallback as unranked. If an optional block is present but malformed, ordinary plan validation emits warnings rather than invalidating the plan. The new-plan generation path is stricter and rejects missing or malformed required decision metadata before accepting a newly allocated plan.
- `plan.current_slice` is the selected slice while work is active.
- `plan.pending_slices` is ordered and drives the next runnable slice.
- `plan.completed_slices` records completed slice IDs.
- `plan.last_run_commit_policy` records the effective commit policy (`slice` or `none`) from the latest run start. The historical value `plan` remains readable, but new run, prompt, and environment inputs reject it with migration guidance. Missing values and legacy `run_context` fallback remain supported.
- `plan.last_run_starting_dirty` records the Git paths dirty at the latest run start; automatic `slice` starts store an empty list because they require a clean execution tree, while legacy and manual-policy records remain readable.
- Optional `plan.final_verification_contract` declares a revisioned source gate: positive `revision`, exact nonempty shell `command`, repository-relative contained `cwd` (`.` allowed, no parent traversal), nonempty `purpose`, nonempty `coverage` list, `prerequisites`, `permitted_effects`, explicit `comparison_permitted`, and nonempty `provenance`. Text is bounded to 16 Ki runes per value, lists to 256 entries, and the encoded contract to 64 KiB. Prerequisites have `kind`, optional `path`, and optional `name`: `file` requires a path, `executable` requires a name. Unknown kinds remain representable but unobservable; they never authorize probe execution. Effects are declarations, not a sandbox. Identity is SHA-256 of `tao.final-verification-contract.v1` plus a newline and deterministic JSON of the validated declaration, retaining exact shell text, list order, and revision; no command normalization occurs.
- Explicit source-gate correction uses a pure preview and an exact confirmation token rechecked under the mutation lock. It binds the current recorded head, prior contract/evidence, full replacement request and revision, repair candidates, and approval/intent state; request timestamp and confirmation are excluded from semantic identity. A legacy correction requires failed command/cwd evidence and starts at revision 1; later corrections increment exactly once. The caller must hold run ownership and refuse a dirty live execution workspace before invoking the record API: persisted metadata and previews cannot establish cleanliness. Terminal/publication states, active work, ordinary pending work, and unsettled slice/PR/merge/rebase intents are refused.
- Corrected plans have no supported downgrade writer. Coverage rollback requires another audited revision, never direct JSON restoration. Every revision requires fresh verification and review. Contract declarations provide no command safety guarantee and introduce no automatic pre-implementation final-gate preflight. Comparisons remain bounded to one same-head retry and one recorded-base run; historical baseline recovery remains explicit. Show/recovery projections are diagnostic only; correction events neither add quality failures nor reset historical counts, and share-safe reports omit correction text.
- Optional `plan.final_verification_corrections` retains confirmation/request identities, old/new contracts, old verification/review evidence, owner ruling, explicitly removed coverage, deferred operator checks, superseded repair IDs, head and time. History is append-only, bounded to 64 corrections and 1 MiB encoded; overflow refuses rather than truncates. Reason/check text and list bounds match the contract bounds. Reduced coverage is permitted only with explicit acknowledgement and is not build-equivalent verification; empty commands or coverage are invalid. Owner prose never classifies a code regression.
- Correction atomically replaces the source contract, clears old verification/review/finalization-failure authority, and removes only obsolete pending/blocked repair obligations from the queue. Optional slice `verification_supersession` (`token`, `revision`) must match the durable audit and its superseded IDs; events alone never authorize it. The slice status, goal, commands, repair binding and completion remain unchanged, completed work is retained, and every original repair binding still counts toward the lifetime cap of two. Superseded work is not completed work. Ordinary skip/remove/amend restrictions remain unchanged. The new revision requires fresh passing verification and fresh review even at unchanged HEAD. Identical confirmed replay is idempotent across journal interruptions, with no duplicate audit or event.
- Additive evidence fields are `plan.final_verification.contract_digest`, optional `comparison` (`contract_digest`, `base_sha`, `head_sha`, `runs`), and `plan.review.verification_contract_digest`. Each comparison run retains `head_sha`, `cwd`, `result`, optional `observations`, `output_digest`, and nullable/optional `exit_code` independently. Observations contain only `kind`, `identity`, and `digest`, never raw file contents or environment secrets. These models alone grant no comparison, repair, review, or publication authority. Complete evidence/review replacement clears omitted digest/comparison fields while retaining unrelated unknown fields. Legacy plans omit all these fields without migration.
- Optional `plan.final_verification` records the repository-wide pre-review gate with `command`, absolute `cwd`, `result`, optional `details`, optional `failure_kind`, optional `exit_code`, and `verified_at`. `failure_kind`, when present, is `unknown`, `invalid_contract`, `prerequisite_missing`, `code`, `baseline`, `tool_missing`, `timeout`, `cancelled`, or `invalid_command`; `exit_code` is the observed process exit code when one is available. An optional `baseline` block records the resolved base `sha`, `source` (`live_merge_base`, `workspace.base_sha`, or `repo.base_commit`), base-run `result` (`failed`), and `signatures` (shared failing test or package identities). Omitting `failure_kind` or `exit_code` remains valid for historical and new artifacts, and each fresh evidence write clears either field it omits rather than preserving stale failure classification. Fresh unexplained failures record `unknown`, not `code`; output prose and process exits alone cannot prove a regression. When no repository-owned command is detected, Tao still records `result: skipped` without failure fields rather than inventing a command. A current failed result bound to the exact completed workspace head is projected to consumers as `verification_failed`; this projection never changes the persisted `state.json` status.
- `plan.review` findings may carry an optional `required_files` array of up to 16 safe repository-relative paths the fix must create or change besides `file`; it is untrusted reviewer data, ignored by the rework fingerprint, and absent on historical reviews.
- Optional `plan.review.via` is a bounded provenance label (at most 128 bytes, single line, valid UTF-8) naming who or what relayed the review request. It is provenance only, never approval or merge authority, absent on direct and historical reviews, and never backfilled.
- Optional `plan.review.commit_message` is the untrusted proposal produced by the reviewer of the exact recorded `base..head` diff. It has `subject` and `body` strings; the subject is `<type>(<lowercase-scope>): <lowercase-imperative-summary>`, and the body has non-empty canonical `What:` and `Why:` sections. It must not contain `Tao-*` trailers. New `approve` reviews require a valid proposal; a missing, malformed, oversized, or reserved-trailer proposal downgrades the parsed result to bounded `comment` rather than persisting approval. `changes_requested` and `comment` reviews store `commit_message: null`, explicitly clearing a stale approved proposal. Historical reviews without this field remain readable. Pull-request finalization may replace an unusable historical approval proposal after one proposal-only correction, while preserving its exact review base/head and substantive findings.
- Optional `plan.finalization_failure` records a bounded post-review failure. `phase` is `proposal_repair` with `review_base` and `review_head`, or `pull_request_finalization` with `branch` and `head_sha`; both forms also carry a machine `category`, UTC `failed_at`, and machine `recovery_action`. The two boundary shapes are mutually exclusive. This evidence drives recovery presentation but grants no authority: live Git plus current review, workspace, intent, and remote identity checks remain required. A matching successful review replacement, PR recording, merge, or reopen clears obsolete evidence; historical plans may omit it.
- Optional `plan.merge_commit_intent` contains `message`, `plan_id`, `source_head`, `default_branch`, `default_parent`, `created_at`, and optional `resolution`. Historical intents remain exact recovery authority and are not reformatted.
- Single-squash recovery has `requested`, `resolved`, `committed`, `reviewed`, and `rolled_back` phases. Each phase recovers only its exact recorded boundary. Drift is refusal, not a new baseline; see [single-squash conflict resolution](design/single-squash-resolution.md).
- A worktree is actively Tao-managed only when canonical repository identity, exact physical `workspace.path`, recorded `workspace.branch`, and non-cleaned workspace metadata all match. Standalone commit context and finalization use this durable ownership tuple rather than branch-name conventions; multiple exact active claims are ambiguous and fail closed. Their recovery hint recommends blocked restart only when the current blocked slice records a complete isolated automatic pre-intent `execution_start` and execution root. Ordinary blockers use continuation, while manual/current-checkout or post-intent boundaries use slice-completion recovery; live Git and baseline checks remain authoritative in the run path. Control checkouts, unrelated worktrees, stale paths, and workspaces with `cleanup_status: done` or lifecycle `cleaned` are not claimed.
- After Git removal, `tao workspace clean --force <plan>` settles `workspace.lifecycle_status` as `cleaned`, `workspace.cleanup_status` as `done`, and records UTC `workspace.timing.cleaned_at`. A `ready` record whose path is missing is re-prepared on the next run when cleanup status is absent, `pending`, or `held` and no `rebase_intent` exists. Cleaned records also admit re-preparation.
- `tao workspace adopt <plan>` advances `workspace.head_sha` through the same `AdvanceWorkspaceHead` compare-and-set used by the run path, only for a clean same-branch descendant in a ready isolated linked worktree with matching repository identity and no active Git operation or unsettled rebase/slice-completion intent. Equal HEAD is a no-op. This mirror update is never approval, recovery, or merge authority.
- Placement retains the JSON keys `workspace.strategy` in `state.json` and `execution_start.workspace_strategy` in `slices.json`. Canonical values are `isolated` and `current`. Historical `worktree` reads as `isolated` and produces an advisory validation warning for the raw legacy spelling, including after in-memory normalization. Missing fields retain existing inference rules; invalid non-empty values are not treated as missing or silently accepted. Reads never migrate artifact bytes.
- Ordinary merge-preserving artifact writes normalize these placement fields to canonical values while preserving unknown fields. Historical append-only events are not rewritten. Frozen intent/journal recovery replays exact historical bytes and messages rather than normalizing recovery authority; spelling compatibility does not relax immutable branch, root, HEAD, parent, or policy checks. New binaries read legacy placement, but older binaries are not guaranteed to understand newly written canonical values: downgrade compatibility is not promised.
- Optional `workspace.rebase_intent` is written before a workspace rebase mutates Git. It binds the workspace `branch`, `base_branch`, `old_head_sha`, `old_base_sha`, `new_base_sha`, ordered `commit_count`, versioned `commit_series_fingerprint`, and UTC `created_at`. The fingerprint proves the exact linear `old_base_sha..old_head_sha` feature series from rebase-stable commit metadata, messages, and content changes; ancestry alone is not proof. Current writers use `v5`, whose proof remains stable across a conflict-free upstream rename but rejects ambiguous or displaced edits. Historical `v1`–`v4` intents remain readable but cannot satisfy a newly computed `v5` recovery proof. Plans without this field remain readable.

An ordinary update that omits `workspace.rebase_intent` preserves an existing
intent. Exact clear or successful settlement writes `"rebase_intent": null`
while preserving unknown workspace fields; settlement records the new base,
HEAD, and workspace status in the same artifact mutation. Exact retries are
idempotent, while conflicting replacement, mismatched clearing or settlement,
and an intervening branch or HEAD change are refused. The
[typed clear-vs-preserve design](design/typed-clear-seam.md) describes the writer
seam, and the [mutation-journal protocol](plan-mutation-journal.md) describes
atomic settlement and replay.

```mermaid
stateDiagram-v2
    [*] --> planned
    planned --> in_progress: tao run starts first slice
    in_progress --> in_progress: slice completed, more pending
    in_progress --> in_review: final slice completed
    in_review --> reviewed: review approve/comment
    in_review --> changes_requested: review requested changes
    in_review --> completed: approve review matches recorded PR
    reviewed --> completed: matching PR recorded or merge completed
    changes_requested --> in_progress: rework opened
    reviewed --> in_progress: tao rework on a comment review with findings
    planned --> blocked: blocker recorded
    in_progress --> blocked: blocker recorded
    blocked --> in_progress: tao run --continue
    planned --> abandoned: tao abandon
    in_progress --> abandoned: tao abandon
    blocked --> abandoned: tao abandon
    in_review --> abandoned: tao abandon
    reviewed --> abandoned: tao abandon
    changes_requested --> abandoned: tao abandon
```

First-class plan edits mutate only pending work:

- `tao edit remove PLAN SLICE` removes a pending slice from `slices.json` and `plan.pending_slices`.
- `tao edit skip PLAN SLICE` removes a pending slice from `plan.pending_slices` and keeps its slice record with status `skipped`.
- `tao edit move PLAN SLICE --before ID` and `--after ID` reorder only `plan.pending_slices`.
- `tao edit amend PLAN SLICE --reason-file FILE [--goal-file FILE] [--add-task TEXT ...] [--allow-file PATH ...] [--add-manual-check TEXT ...] [--replace-verification-command OLD --with NEW ...]` replaces `goal`, replaces verification commands one-for-one, and appends to `tasks`, `expected_files`, and `verification.manual_checks` on a pending or blocked slice, recording the reason in `slice.amendments` and a `slice_amended` event. Amend never changes slice status, clears `blocker_note`, bypasses approval, or removes list entries.

- `tao edit amend PLAN SLICE --allow-file PATH [--allow-file PATH ...] --mechanical REASON` records a file-only mechanical scope extension with a bounded nonblank reason and at least one nonblank path. This form excludes `--reason-file` and all goal, task, manual-check, and verification-command edits, including explicitly empty flags. It emits paired `scope_extension` and `slice_amended` events and adds no Owner ruling task. Classification is diagnostic only; ordinary lifecycle, ownership, review, verification, approval, and merge checks remain unchanged.

Remove, skip, and move remain pending-only: they must reject completed, in-progress, blocked, missing, or dependency-invalid slices. Amend applies to pending or blocked slices, including generated repair slices for appends only, and rejects every other status. All edit mutations keep `state.json` and `slices.json` consistent. Generated final-verification repair slices are system-owned: a slice with a non-null `verification_repair` binding must refuse `tao edit skip` and `tao edit remove`; `tao edit amend` refuses goal replacement and `--replace-verification-command` and may append expected files, tasks, or manual checks with a recorded reason. The goal, verification commands, and repair binding stay frozen rather than weakening or deleting repair history.

File-scope amendments optionally carry `scope_classification` (`mechanical` or `judgement`) and `scope_paths` in `slice.amendments`. Paths name only newly added files or explicitly accepted rework-conflict paths, deduplicated in request order. The domain request's optional `MechanicalReason` supplies a nonblank reason of at most 16,384 runes, requires allowed files, and forbids goal, task, manual-check, or verification-command changes. Ordinary file extensions are `judgement`; historical metadata without these fields remains readable. Mechanical amendments render fixed run-packet guidance plus bounded, explicitly untrusted path/reason context, not an extra owner-ruling task. Classification is diagnostic and presentation only: ordinary lifecycle, approval, ownership, verification, and merge checks remain unchanged.

Operator amendments are structured evidence in `slice.amendments`, each entry carrying `amended_at`, the bounded `reason`, and the changed `fields` in fixed order `goal`, `tasks`, `expected_files`, `manual_checks`, `verification_commands`. Command replacements also carry per-amendment `replaced_verification_commands` old/new pairs. Repeatable `--replace-verification-command OLD --with NEW` flags are paired by index: OLD must match exactly one declared command after trimming surrounding whitespace, and NEW must be non-empty, different, and not already declared. Duplicate OLD values and unequal flag counts are refused; command count stays unchanged. Matching `verification.steps` commands are rewritten while preserving cwd, source, and reason. They are labeled "Operator Amendments" wherever rendered and are never stored as agent-authored `Ruling:` notes, which remain advisory.

### Final-verification repair evidence

Final-verification code repair has a fixed lifetime cap of two generated attempts per plan. Each generated repair slice has a non-null `verification_repair` binding containing the failed verification's `command`, `head_sha`, and `fingerprint`. An ordinary run's automatic driver may write `verification_repair_created` events as well as explicit `tao run --repair-verification`, with no schema change. The attempt count is the number of all such slices in `slices.json`, including completed attempts; it does not reset when failure evidence changes. Reaching two permanently disables further generated verification-repair slices for that plan. The cap is repository policy, not configuration.

Fresh final verification is conservative: generic errors, ordinary nonzero exits, signal exits, and output prose never establish `code`. Cancellation, timeout, and exit 126/127 retain their distinct classifications. `unknown`, `invalid_contract`, and `prerequisite_missing` require diagnosis of the gate and its prerequisites; they authorize neither code repair nor a passing result and consume no repair attempt. An explicit valid source contract selects the final command and maps its relative cwd beneath the execution root. Invalid contracts/cwd and missing prerequisites stop before invocation; unsupported or unstable prerequisite observations remain inconclusive. Absent contracts retain legacy command selection, without extra comparison execution or fresh automatic repair authority.

Within ordinary automatic slice-policy isolated execution, remaining invocation budget and lifetime cap, an explicitly permitted contract with declared effects and prerequisites may authorize one same-head retry and one detached recorded-base run after an unknown failure. Missing, equal or nonancestor `repo.base_commit` is inconclusive. Each invocation observes prerequisites before and after using a captured PATH; matching observations, unchanged contract digest, clean stable live head, two matching head-output digests and observed nonzero exits, and a base pass are required for `code`. This means observed operational regression, not proof against all external causes; effect declarations are not a sandbox. A passing retry may settle passed with diagnostic-only flake evidence. Shared existing failure signatures on a failing base may establish `baseline`, never automatic repair; disjoint or inconclusive results stay `unknown`. Recovery (`--reverify`/`--repair-verification`) does not authorize comparison. New fingerprints include contract and comparison identity; historical fingerprints and frozen intents are not rewritten. Repair admission rechecks current observations/head and the journaled append rechecks structural contract-bound evidence. Generated repair gates retain the source contract's cwd. The legacy baseline helper remains callable but does not grant automatic execution permission. Historical `code` and `baseline` evidence remains readable and eligible for explicit `tao run --repair-verification` under the lifetime cap; historical baseline recovery recommends `--reverify`. Frozen-intent recovery remains separate and never reruns gates. Ordinary slice-gate classification is unchanged.

When final verification fails after the cap is reached, Tao appends a `verification_repair_stopped` event. In addition to the ordinary event fields, it records the failed evidence's exact `command`, `head_sha`, and `fingerprint`, the lifetime generated-slice count in `attempts`, and an actionable manual-recovery `reason`. Stop evidence applies only when its command, head, and fingerprint match the current failed evidence. Historical plans without this event remain readable: absence means no stop event was recorded, while the generated-slice count still enforces the cap.

The terminal cap forbids only more generated attempts. After manually repairing and committing the source on the recorded workspace branch, explicit reverification may accept a clean live head equal to or descending from the failed head, provided all slice work is settled. A successful advanced-head reverification records the live head as the new verification boundary.

When an opt-in full run successfully creates or discovers a GitHub pull request, `state.json` may include `plan.pull_request` with the PR `number`, `url`, `created_at`, source `branch`, and exact `head_sha`. This metadata is durable so renderers can show a stable PR link after restart and compare the recorded head with the current approved review. Missing or mismatched heads remain readable but do not qualify for PR completion. If `gh pr create` emits an exact PR identity before required metadata application fails, `plan.pull_request_intent` stores that number, URL, branch, and exact head before Tao attempts repair, so later retries mutate only that identified PR; successful PR recording clears the intent. Legacy branch/head-only intents remain readable but are not ownership evidence and never authorize metadata repair on a discovered PR.

## Slice Lifecycle

Slice status values mirror plan status where useful:

| Status | Meaning |
| --- | --- |
| `pending` | Waiting to run. |
| `in_progress` | Selected and started by Tao. |
| `completed` | Finished and verified. |
| `blocked` | Cannot continue without outside action. |
| `skipped` | Intentionally removed from the pending queue while retained for audit. |

Each slice should include:

- A stable `id`, such as `001-short-name`.
- A short `title`, `goal`, and implementation `tasks`.
- `depends_on` for serial dependencies.
- Optional `tags`.
- `expected_files` to describe the intended scope for planning and commit warnings.
  Symbol-level and rename contracts are slicing guidance owned by [`prompts/slice.md`](../prompts/slice.md) and [`AGENTS.md`](../AGENTS.md); Tao validates only file-level contracts.
- Optional `required_inputs` for concrete repository artifacts that must exist before implementation begins; legacy slices and slices with no prerequisites omit it.
- Optional `execution_root`, recorded by `tao run` at slice start as the absolute checkout or worktree root used for that run; legacy slices may omit it.
- Optional `execution_start`, recording the immutable prepared boundary for an automatic slice. `branch` and `head` identify the original Git boundary; `commit_policy` and `workspace_strategy` preserve the effective execution choices (`slice` plus `isolated` for a resumable isolated run; historical `worktree` remains readable). Legacy records may omit the latter fields, which Tao infers only from durable plan/workspace metadata.
- Optional `commit_intent` written before Git mutation. It contains the completion-input `hash`, `policy`, optional `starting_branch`, `starting_head`, exact final `message`, and `created_at`. For new automatic intents, the hash binds the completion report and message together.
- Optional `completion` with `outcome` and optional `commit_sha`. Outcomes are `committed`, `no_changes`, and `manual_uncommitted`.
- `verification.commands`: every slice must include at least one deterministic verification command; select commands from repository-owned guidance where possible. When the repository declares a comprehensive build, test, and lint or static-analysis gate, each slice that changes source or test code must include the repository's lint or static-analysis command for its touched packages (when narrowing is supported), alongside applicable build and test checks. For fixture ownership, follow [AGENTS.md Editing Guidance](../AGENTS.md#editing-guidance). For docs/config/asset-only slices where no build/test command applies, use a deterministic fallback such as `grep -q`, `test -f`, or `git diff --stat`.

### Observed slice verification

Repository guidance selects safe commands and supplies `verification.source`
provenance only; it never relaxes boundary fingerprints, pre-intent checks, or
completion authority. Gates run inside `tao slice-complete`, so any handling of
known disposable side effects belongs inside the declared command. Boundary drift
after passing gates still refuses new intent; timing alone does not prove causation.
Per-path gate annotations record first observed appearance of drift, never proof
of causation. Per-gate observations are in-memory diagnostics only and are never
persisted in snapshots, intent, events, or telemetry.
See [repository-owned safe entrypoints](usage-guide.md#repository-owned-safe-verification-entrypoints)
for the wrapper contract. Operator amendments can replace commands one-for-one
through `tao edit amend --replace-verification-command OLD --with NEW` with a
recorded reason; Tao does not judge command equivalence. This guidance does not
automatically repair existing plans or permit hand-editing frozen artifacts. Frozen-intent recovery remains
exact recovery without rerunning gates. PLAN mode stays read-only and validation
stays passive, not a gate dry run. Passing tests do not authorize changes to the
worktree, index, identity, or verification declaration. Safe wrappers cannot
protect against every concurrent writer or bypass boundary checks; unconditional
resets and skipped tests are not remedies. Without a safe command, retain an
explicit prerequisite or unresolved planning task, and block execution when no
safe in-scope remedy exists. Tao adds no automatic restoration, allowlist,
language detection, `TAO.md`, or settings mechanism.

Tao-owned slice, final, baseline, and merge gates override inherited
`GOLANGCI_LINT_CACHE` with a private versioned namespace beneath
`.tao/cache/golangci-lint` in the actual execution worktree (the integration
worktree for batch merges). Bounded dispatch-time probes of `go env GOVERSION`
and `golangci-lint version` select a deterministic namespace: equal Go and linter
version/build identities reuse it; changed identities isolate entries. Unavailable
or invalid identities select a fresh private namespace per dispatch, never a
shared unknown cache. Legacy entries and other version directories are retained;
these caches disappear when their worktrees are removed. Probes reflect the
dispatch-time cwd and environment, not inline shell overrides, wrappers, or later
directory changes. Lint remains mandatory where declared. Standalone
Makefile/global lint caches, manual commands, and explicit cache overrides inside
commands or build scripts are outside this guarantee. The same gates default
`PYTHONDONTWRITEBYTECODE=1` to prevent Python test runs leaving `__pycache__`;
an explicit environment value or in-command override wins (for example,
`PYTHONDONTWRITEBYTECODE= python3 ...`, which Python treats as unset).
Manual commands are outside this bytecode guarantee too.

`verification_results` retains its historical `command`, `cwd`, `result`, and `details` fields. Optional additions are `source`, one-based `command_index`, `original_command`, nullable `exit_code` and `duration_milliseconds`, `output_digest`, `output_truncated`, and `failure_kind` (the final-verification classification). Absent source stays absent; unknown exits/durations stay absent, while measured zero values are emitted. Legacy result JSON, intent hashes, and exact messages are not upgraded or reformatted.

Optional slice `verification_attempt` records the latest Tao-observed attempt, including failures, without completing a slice or changing lifecycle queues or timing. Optional `commit_intent.verification` holds a frozen snapshot for later verified completion. Both use `SliceVerificationSnapshot` version 1 with keys `version`, `attempt_id`, `execution_root`, `starting_branch`, `starting_head`, `worktree_fingerprint`, `declaration_digest`, `runs`, and `recorded_at`. All keys inside a present snapshot are emitted. Digests are 64 lowercase, unprefixed SHA-256 hex characters; roots and run working directories are absolute.

New snapshot runs require `source: "tao"`, a positive command index, and a `passed` or `failed` result. A pass requires an observed zero exit and no failure kind. Producer bounds are 128 bytes for whitespace-free attempt IDs, 4096 bytes for each command/path/branch field, 16 KiB for per-run details, and 1024 runs. An empty run list can record an interrupted attempt, never prove successful coverage. Recording requires the selected in-progress slice, satisfied approval and dependencies, and no intent/completion; identical retries are accepted, conflicting identities and stale replacements are refused. The completion transaction remains responsible for declaration coverage and live Git checks.

`verification_claim_mismatch` is a diagnostic event with optional
`claimed_result` and `verification_attempt_id`, each bounded to 128 bytes without
whitespace/control characters. Source strings and events alone never authorize
completion, Git mutation, or recovery. Existing `verification_command_invalid`
fields and rendering are unchanged.

For new `slice` and `none` completions, Tao executes `verification.commands` in
order (including duplicates). `verification.steps` supplies cwd mappings only:
commands must match exactly, conflicting mappings and extra commands are rejected.
Unmapped commands run at the recorded canonical execution root; mapped directories
must exist and resolve inside that root, including through symlinks. Agent claims
never choose commands or cwd. An optional results input is a strict array of
`command`, `cwd`, `result`, and `details` only; provenance fields are rejected.

Each shell command, including a correction, keeps its fixed ten-minute timeout. A managed `tao slice-complete` live at the implementation session deadline may continue for at most ten minutes per declared gate command past it (a minimum one-command allowance). Agent turns are never extended, and grace grants no admission, intent, completion, or recovery authority. A slice completed inside that window settles normally from reloaded durable state, while `session_timeout` is still journaled best-effort. Session timeout `0` disables session timeout and grace but leaves the command bound active. Signals, owner exit/replacement, and cancellation prevent new intent and Git mutation. Completion writers serialize; admission and the execution boundary are reloaded and rechecked before mutation. Gates execute **locally, not in a sandbox**, and evidence is **not cryptographic attestation** against an agent able to edit local artifacts. Final repository verification and its repair cap are unchanged.

A failed invalid-command attempt may receive one Tao-validated mechanical correction: simple ASCII-space-tokenized `go test`, optionally prefixed by `cd PATH &&`, in a canonical in-root subdirectory. Exactly one missing target must redundantly include that cwd's repository-relative prefix and resolve after removing it to an existing in-root Go file or explicit `./` directory target (optionally `/...`). No quoting, expansion, shell operators beyond that prefix, traversal, ambiguous targets, unknown flags, or test-binary passthrough is accepted. Allowed boolean flags are `-race`, `-short`, `-v`, `-failfast`, `-cover`, `-fullpath`, `-json`, `-x`, `-work`; value flags are `-run`, `-skip`, `-bench`, `-benchtime`, `-count`, `-cpu`, `-parallel`, `-timeout`, `-shuffle`, `-tags`. Both original and corrected attempts are recorded, with a shared declaration index and `original_command` on the correction. Tool-missing and ordinary code failures are not mechanically corrected. Unresolved failures stay pre-intent for permitted same-session repair or `slice-blocked`; they grant no new repair budget.

Successful coverage is frozen in `commit_intent.verification`. The versioned `verified-v1:sha256:` hash binds notes, exact final message, and the entire snapshot. It includes the declaration/identity digest and content fingerprint; Tao checks branch, parent HEAD, worktree/index, declarations, and admission again after gates; a mismatch refuses without intent and names the paths that appeared, changed, or vanished, each annotated with the first gate after which the drift was observed (`first observed after gate N`, with gate index and command), `after gates`, or `unattributed` when an observation was unavailable. A post-intent retry uses only that frozen snapshot and exact parent/message, not mutable latest-attempt evidence or new claims, and never reruns gates. Historical intent hashes keep their original input decoding and exact messages; new transactions cannot enter historical claim-only settlement.

Output retains at most 8 KiB per stdout/stderr stream and 16 KiB of sanitized
local details per run. `output_digest` hashes the raw bounded tails, each prefixed
by its unsigned 64-bit big-endian byte length (stdout then stderr), not the entire
output. Do not publish raw output via reports. Trusted `Tao-Verify-Command`,
`Tao-Verify-Exit`, and `Tao-Verify-Digest` trailer triples use ordered attempt
indices, including corrections. Command values are single-line ASCII-escaped,
bounded to 1024 bytes including index and full-command SHA-256; cwd/output are
excluded. Unknown exits render `unknown`, never zero. Agent proposals cannot add
`Tao-*` trailers.

### Required inputs

`required_inputs` is an optional array of filesystem prerequisites. Each entry has:

```json
{
  "path": "generated/schema.json",
  "kind": "file",
  "reason": "The generator output defines the schema consumed by this slice."
}
```

`path` must be a concrete repository-relative path: absolute paths, parent traversal, wildcards, trailing-slash placeholders, and vague paths are invalid. `kind` is exactly `file` or `directory`, and `reason` must be non-blank. Omit the field when the slice needs no repository artifact before work begins; plans that predate this field remain readable and runnable without migration.

During whole-plan validation, a missing input is allowed as a warning only when a slice named directly in the consumer's `depends_on` declares the exact normalized path in its `expected_files`. Serial order, transitive dependencies, prefixes, wildcards, and near matches do not establish a producer contract. At selected-slice preflight, the artifact must actually exist with the declared kind in the prepared execution worktree. A producer declaration does not waive that runtime check. Existence and kind checks do not prove factual content: placeholder files and observation templates are not evidence. Human observations must not be assigned an invented agent producer; missing external files without the exact direct-producer contract still fail whole-plan validation.

These commit fields are optional for backward compatibility: plans completed
before transactional slice commits load without them. Under policy `slice`, a
new intent requires a bounded proposal from the active implementation agent.
Tao centrally validates the supported type, lowercase scope and imperative
summary (at most 72 characters), and non-empty `what`/`why`; it then formats
canonical `What:`/`Why:` sections and appends exact `Tao-Plan: <plan-id>` and
`Tao-Slice: <slice-id>` trailers. Proposal-supplied `Tao-*` lines are invalid.
Invalid content stops before intent, staging, or commit and may be repaired in
the same session; there is no deterministic or title fallback.

The exact final formatted message is stored in `commit_intent.message` and is
part of the new intent hash. A modifying completion records `committed` and its
SHA; no diff records `no_changes` without creating an empty commit (the boundary
HEAD may be retained as `commit_sha`). Policy `none` records
`manual_uncommitted` and does not mutate Git; the workspace HEAD mirror stays at
the execution-start boundary. On retry, Tao may recover an
already-created commit only when HEAD's parent is the intent's `starting_head`
and the full commit message, including trailers, matches the intent.

Legacy intents whose hash predates message binding retain their recorded message
verbatim and settle through the historical commit path; they are never
revalidated, rewritten, or upgraded in place. This compatibility is recovery,
not a fallback for a new proposal.

> **Upgrade warning:** if Tao is upgraded while an automatic commit transaction
> already has `commit_intent`, that active transaction keeps its historical
> message contract until it settles. The stronger proposal contract begins at
> the next pre-intent transaction; do not delete intent or restart an agent to
> force an in-flight transaction onto the new format.

```mermaid
sequenceDiagram
    participant User
    participant Tao
    participant Agent
    participant Plan as Plan Artifacts

    User->>Tao: tao run <plan>
    Tao->>Plan: validate selected slice preflight
    Tao->>Plan: mark slice in_progress + append slice_started
    Tao->>Agent: send compact run packet
    Agent->>Plan: submit notes + proposal through tao slice-complete (Tao runs gates)
    Tao->>Plan: mark slice completed + update queue
```

Approval-gated work uses an `approval` object. Approval is authorization-only, with no factual payload: `approval.reason` describes the decision, not a template for observations to be supplied by approving. Actual facts belong in the slice contract or a concrete `required_inputs` artifact available in the execution worktree. Otherwise defer executable work until an operator amendment supplies the facts in a contract change, not only its reason. `tao edit amend --goal-file` can replace a goal containing the sole offending assertion. Append-only amendments (`--add-task`) cannot remove contradictory text in existing context, tasks, or `approval.reason`; those contradictions must be corrected, not supplemented with facts. Approved choices and overwrites need no reconfirmation, but approval does not resolve missing information. A runner must stop before implementation when approval is required but not granted. `tao approve [--slice ID] [--by NAME] [--via LABEL] <plan>` sets `approval.approved`, `approval.approved_by`, and `approval.approved_at`, preserves existing approval metadata on repeated approval, and does not execute work. Optional `approval.via` is a bounded provenance label (at most 128 bytes, single line, valid UTF-8) naming who or what relayed the decision; it is written only when `--via` is given, is preserved unchanged on repeated approval, and is never authority. Absent `approval.via` means a direct approval.

Plan-wide validation reports `approval_factual_payload` errors only for `pending` slices with `approval.required: true`, including already-approved pending slices. It inspects `goal`, `context`, each task, and `approval.reason` for explicit approval-as-evidence assertions. This is deterministic, conservative, high-confidence detection, not exhaustive natural-language analysis or a ban on factual keywords; ambiguous wording and negated guidance are left alone. Declaring a concrete evidence input does not excuse contradictory handoff prose. Existing whole-plan consumers, including amendment previews and note promotion validation, inherit these errors. Historical plan loading and selected-slice runtime preflight remain unchanged; blocked and other non-pending slices are outside this check.

`tao run` owns deterministic start bookkeeping after selected-slice preflight passes and before invoking the agent: it sets the plan and selected slice to `in_progress`, updates start and last-activity timestamps, records `plan.current_slice`, and appends one `slice_started` event per slice attempt sequence. Agents should not duplicate this metadata during normal runs.

An interrupted in-progress automatic slice is classified from durable slice/workspace fields and live Git state before Tao prepares or mutates a workspace. An isolated pre-intent slice may resume in its recorded worktree only when the execution root, branch, HEAD, clean-start metadata, policy, and strategy still match and no conflict or Git operation is active. Tao preserves staged, tracked, and untracked paths; it never moves the recorded boundary. A clean start whose lifecycle write was torn before `execution_start` may be repaired from matching prepared workspace metadata. Dirt without that immutable boundary is not attributable and is refused. Current-checkout or policy-`none` work remains manually owned rather than being auto-resumed. Before the next automatic slice, Tao advances the workspace HEAD mirror only when the latest completed slice is a policy-`none` `manual_uncommitted` completion at the recorded boundary, the worktree is clean on the recorded branch, and the live HEAD is a proven same-branch descendant of the mirror; otherwise it refuses as before.

Slice lifecycle timing is Tao-owned after execution starts; planners must not regenerate timing defaults or rewrite executable artifacts after validated handoff. A present non-null slice `timing.started_at` is preserved. If it is missing or null, Tao can restore only that field through its journaled artifact mutation path from durable `slice_started` events with exact plan and slice IDs. Matching evidence must have nonzero, unambiguous timestamps; identical duplicates are accepted, while absent, zero, or conflicting evidence is rejected. Under the completion lock, Tao resolves and durably repairs missing timing after reload, before gates or frozen-intent settlement; unresolved timing refuses new gates, intent, staging, and commits. It rechecks timing after the post-gate reload and before new intent. Recovery diagnostics use best-effort output only, never new lifecycle events. Historical and verified frozen intents retain their existing exact recovery checks without fresh admission or gate reruns. Completion independently resolves timing again inside the durable mutation before calculating duration, including when timing disappears after Git commit. This bounded metadata-only repair neither synthesizes events nor grants execution, verification, Git, or completion authority.

Resume attempts do not append another `slice_started` event. Each agent handoff appends `slice_resume_attempted` with its numbered `attempts` value; a failed handoff best-effort appends `slice_resume_failed` with the same attempt number and failure reason. These events are audit history, not recovery evidence: provider errors, metrics, and event availability never authorize a retry or redefine the execution boundary.

Within one implementation-slice invocation, Tao may automatically attempt at most two resumes after explicitly structured retryable transport failures, using fixed context-cancellable delays of 1 second and 2 seconds. Each attempt reloads artifacts, repeats selected-slice verification preflight, and must satisfy the same durable execution-boundary checks described above before a fresh provider session starts. The budget is invocation-local and is independent of durable resume-attempt numbering. A durably completed slice is accepted after ordinary progress and completion-boundary validation without another handoff. This changes no event or artifact schema and adds no retry configuration.

The supported runtimes are `pi` and `claude`. Of those, only Pi currently exposes the retryable structured source, its `provider_transport_failure` diagnostic. Matching text and generic or authentication errors do not qualify for transport retry. Separately, only a typed `SessionTimeoutError` can trigger consideration of bounded implementation timeout continuation, as described below. Planning, review, pull-request, and merge sessions, and manual, policy-`none`, unsafe, or post-`commit_intent` states do not retry. In particular, neither a provider error nor an `agent_metrics`, `slice_resume_attempted`, or `slice_resume_failed` event is authorization; the durable execution facts and live Git boundary remain the sole recovery authority.

Timeout continuation permits at most one fresh implementation session per run invocation, shared across slices and coordinated execution calls (including rework), independent of transport retry counts and durable resume numbering. Before that handoff, Tao reloads durable state and rechecks selected-slice admission, approval evidence, verification declarations, and the live Git execution boundary. It requires automatic pre-intent ownership, unchanged verification and recorded execution-start declarations, and a stable recorded ownership base with successfully derived Plan-Owned Files. Every live changed path, including untracked paths, must be within the active slice's `expected_files` or those Plan-Owned Files; ambiguous status, including rename status, refuses continuation. Missing ownership evidence is not an empty ownership set.

Persisted blockers/stops, cancellation, budget exhaustion, manual ownership, policy `none`, unsafe boundaries, and commit intent refuse automatic timeout continuation; entry `--continue` authority does not carry into it. Partial work is preserved, never reset or restored automatically. Configured session duration and completion grace are unchanged. A durably completed timed-out slice settles through ordinary progress and completion-boundary validation without another session or consuming the allowance; `session_timeout` remains best-effort diagnostic journaling. Refusal or exhaustion leaves explicit recovery under the ordinary durable-boundary rules, not a new automatic attempt. Prose, blocker claims, timeout/resume events, and telemetry never authorize continuation. A bounded extra session guarantees neither progress nor completion and never permits skipping Tao-owned verification, intent, Git, or completion checks. There are no per-slice timeout hints, duration escalation, or new retry settings.

Before agent launch, Tao conservatively detects explicit approval-as-data wording in the selected slice's approval reason, goal, context, or tasks. Repeated approval cannot supply missing facts or lift this refusal. A recorded amendment changing `goal` or `tasks` lifts only the heuristic; reason-only, `expected_files`, and `manual_checks` changes do not. Concrete `required_inputs` declarations instead take the ordinary execution-worktree readiness path. Neither amendments nor file existence attest to factual completeness, and all authorization and ordinary run gates remain required. The refusal leaves pending, blocked, or interrupted in-progress lifecycle state unchanged. An interrupted `in_progress` slice cannot be amended directly: after confirming no run is active, use `tao slice-blocked --plan-dir DIR --slice-id ID --reason-file FILE` to record the missing-facts blocker, then amend its goal/tasks and use `tao run --continue`. This explicit transition preserves the recorded execution boundary and worktree changes; amendment locking and ordinary exact-boundary recovery checks remain authoritative.

Normal `tao run` rejects blocked plans and blocked selected slices. `tao run --continue` is only for cases where the blocker has already been cleared manually; it clears Tao's blocked lifecycle state and restarts `plan.current_slice`, or falls back to the first pending slice only when the plan or that slice is blocked. Continue mode must not bypass approval gates, dependencies, completed-plan checks, missing-slice checks, branch or commit safeguards, or selected-slice verification preflight.

`tao slice-complete --plan-dir DIR --slice-id ID --notes-file FILE [--verification-results-file FILE] [--commit-proposal-file FILE]` executes declared gates before new intent and owns deterministic completion bookkeeping. The results file is optional advisory input for new transactions, but required verbatim for historical intent recovery; failed attempts retain temporary inputs. A new automatic slice intent requires the structured proposal file; Tao validates it and persists the exact trusted final message before staging. Staging uses only the exact paths derived from the same invocation's porcelain status: it skips entries whose change is already staged, forces only tracked paths (ignore rules never apply to tracked files), and never forces untracked paths or directories. Paths whose every porcelain shape is a porcelain deletion skip only the secret-path heuristics; generated-artifact and ambiguous refusals still apply. A staging failure preserves the recorded intent and requires the worktree to change before a replay. Existing intents settle from durable state and do not require or authorize a fresh proposal session. Tao creates or recovers the commit, persists `completion`, then marks the slice completed and moves the queue. Policy `none` skips Git and records `manual_uncommitted`. State, timing, notes, verification results, and at most one `slice_completed` event are written only after the transaction outcome is known.

Completion notes may contain single lines beginning with the case-sensitive prefix `Ruling:` to record small decisions already settled by plan intent. Tao stores them verbatim in the slice `notes` field and derives rulings through `plan.SliceRulings`, a bounded parser extracting at most 20 rulings, each capped at 512 runes including the prefix. Only the single line is captured; continuation lines remain ordinary notes. Rulings never authorize scope expansion, new requirements, changing or skipping declared verification, commits, or bypassing approval gates; missing or contradictory contracts remain blockers.

Recovery is split at `commit_intent`. Before intent, only an exact isolated automatic boundary can return to the implementation agent. Once `commit_intent` or `completion` exists, Tao does not start an agent: explicit `tao slice-complete` must settle or recover that transaction. New verified transactions retain bounded normalized notes and any supplied validated proposal in private, local-only `completion-recovery/<transaction-key>/` storage in the plan directory, atomically installed under the completion lock before intent. The key binds the slice and exact intent hash. These untrusted files are not independently lifecycle, recovery, staging, or report authority; pre-intent orphans never authorize settlement. On a post-intent failure, the CLI prints a shell-quoted replay command only when retained notes match the frozen intent, message, and verification snapshot. Replay requires neither new claims nor a fresh proposal, reruns no gates or agent, and preserves retained files after success while cleaning caller-owned temporary inputs. Missing or conflicting storage requires original inputs; historical transactions without retained inputs still require their original notes and results, which Tao cannot reconstruct. `tao run --continue` does not automatically settle completion. Changed branch/HEAD boundaries, active Git operations, conflicts, ambiguous status, and unrelated dirt without a boundary are refusal states, not alternate baselines. Direct execution applies this classification under a cross-process plan lock.

## ID Resolution

New plan IDs are generated in UTC as `YYYYMMDD-HHMMSS-slug`. Plans allocated in the same second may share the timestamp and are distinguished by their slug; an identical timestamp and slug retains the numeric collision suffix. Legacy minute-level `YYYYMMDD-HHMM-slug` IDs remain supported without renaming or migration.

CLI commands accept exact plan IDs, unique ID prefixes, and unique slug or slug-prefix aliases for both shapes. Ambiguous prefixes are errors.

`tao run` also accepts a filesystem path to a plan directory or a file inside one.

## Validation

`slice_coupled_file_missing` is a warning-only finding from plan validation and
selected-slice preflight. A deterministic built-in table links CLI Go files to
completion fixtures, runtime-config Go files to configuration documentation,
insights Go files to the nine insights fixtures, lifecycle/artifact models to
clone maintenance, and artifact changesets to artifact-file lowering. Matches
are conservative path hints, not proof of semantic necessity. Only concrete safe
expected paths trigger proposals, and targets must be existing readable regular
files confined to the effective validation root (escaping symlinks are rejected).
Missing targets and repositories without those targets stay quiet. Current slice
scope and applicable future-file allowances suppress suggestions; dependencies
apply at both entrypoints, while serial-earlier allowances apply only to plan-wide
validation. Unrelated slices do not suppress suggestions.

Each affected slice receives one sorted, deduplicated proposal with one copyable
`tao edit amend PLAN SLICE --allow-file PATH ... --mechanical REASON` command.
Validation never executes it or changes artifacts. Explicit acceptance retains
the existing amendment lock and may be refused while a run owns the plan lock.
Warnings and their run-context counts are diagnostic only: they grant no scope,
lifecycle, recovery, approval, or merge authority.

Plan loading should validate consistency without making list views brittle:

- `state.json` and `slices.json` are required.
- `events.jsonl` is optional.
- Invalid plan directories are surfaced as warning summaries in list output.
- Malformed event lines are preserved as warnings while valid events still load.
- Completed plans should have no current slice and no pending slices.
- `plan.pending_slices` should contain each queued ID at most once and should otherwise reference pending slices only. The one narrow exception is the entry matching `plan.current_slice`, which remains queued while that slice is `in_progress` or `blocked`; a blocked current slice missing from a non-empty pending queue is inconsistent.
- `plan.completed_slices` should reference completed slices only; skipped slices stay out of both pending and completed queues.

`tao validate` (plan-wide `ValidatePlanVerification`) reports an error for each `in_progress` slice whose `timing.started_at` is missing or null, in slice order. Validation is read-only: even matching durable `slice_started` evidence does not make missing timing valid or trigger repair. Restore timing only through Tao's journaled metadata repair using exact plan/slice evidence as described above; investigate absent, zero, or conflicting evidence rather than guessing a timestamp. Pending creation defaults remain valid. This plan-wide check is not added to selected-slice verification or used as whole-plan run admission.

Plan-wide validation reports warning-only `slice_foreign_checkout_reference` findings for pending slices whose goal, context, or tasks name an owning, control, main, or another checkout. Detection is deterministic and conservative; negated guidance is skipped. Git refs are shared across worktrees, so ref operations belong in the plan workspace. This check is never part of selected-slice preflight or run admission.

Input-readiness errors are limited to malformed plan structure and explicit `required_inputs` facts. Whole-plan validation checks every declaration and permits only the exact direct-producer warning described above. Run preflight checks only the selected runnable slice against its prepared execution worktree; missing, unavailable, or wrong-kind declared inputs block before lifecycle mutation or agent handoff.

Verification-command semantic analysis is additive and advisory. A missing or entirely blank `verification.commands` list is malformed slice structure and blocks, but findings about command working directories, arguments, package context, or referenced files remain warnings. Tao does not execute verification commands during readiness and does not treat supported analyzer patterns as proof that it understands arbitrary command semantics. The advisory `gate_parity` warning identifies earlier slices declaring Go files without a lint command when a later slice declares a repository-wide gate; it neither blocks execution nor rewrites verification commands. The advisory `verification_negative_search_ambiguous` warning flags a pending slice's literal `! grep -q` / `! rg -q` gate that currently matches two or more lines in the repository root, lists up to five locations, is a snapshot that can go stale, never runs the command, and never blocks execution.

Direct runs must pass repository health checks against the plan's recorded `state.repo.root`. Missing roots, non-Git roots, and metadata errors block execution while remaining visible in CLI repository views.

Command analysis is intentionally conservative and covers common documented forms only, including:

- `cd DIR && COMMAND`
- `pnpm --dir DIR ...`
- `pnpm --filter PACKAGE ...`
- direct `go test`
- direct Vitest or Jest-style file arguments

Commands that execute from a package cwd should use package-relative test paths. For example, prefer:

```sh
pnpm --filter api exec vitest src/user.test.ts
```

over:

```sh
pnpm --filter api exec vitest services/api/src/user.test.ts
```

when `services/api` is the package cwd.

When a listed verification command is invalid but a mechanically equivalent corrected command succeeds, slice metadata should preserve both command results so invalid command setup is distinguishable from code or test failure.

## Clearable fields and the merge-write contract

Tao deep-merges state and slice updates over the stored JSON so unknown fields
survive. Intentional clears are serialized explicitly as `null`, `""`, or `[]`;
omitting a preserve-by-default field does not erase its stored value. Consumers
must therefore treat an explicit empty representation as a clear and must not
infer a clear from a field being absent in an update.

### Known clearable fields

| Field | JSON key | Stored clear and compatibility behavior |
| --- | --- | --- |
| `State.Plan.CurrentSlice` | `current_slice` | `null`; an ordinary omitted/nil value preserves the stored selection. |
| `PlanState.LastRunCommitPolicy` | `last_run_commit_policy` | `""`; review then uses legacy event fallback or `none`. |
| `PlanState.LastRunStartingDirty` | `last_run_starting_dirty` | `[]`; removes stale dirty-path tolerance after a clean run start. |
| `PlanState.Review` and known `PlanReview` fields | `review` | Replacing the object emits every known field, including `findings: []` and `commit_message: null`, while preserving unknown keys. Clearing the whole block stores `null`. An ordinary omitted value preserves the stored review. |
| `PlanState.PullRequestIntent` | `pull_request_intent` | `null`; removes partial PR-creation recovery evidence after successful recording. |
| `PlanState.MergeCommitIntent` | `merge_commit_intent` | `null`; guarded settlement or supersession removes single-merge recovery evidence. |
| `Workspace.DependencyFailure` | `dependency_preparation_failure` | `""`; an ordinary omitted/empty value preserves the stored failure. |
| `Workspace.DependencyFingerprint` | `dependency_fingerprint` | `""`; an ordinary omitted/empty value preserves stored evidence. |
| `Workspace.RebaseIntent` | `rebase_intent` | `null`; only exact clear or settlement removes the stored rebase boundary. |
| `Slice.BlockerNote` | `blocker_note` | `""`; an ordinary omitted/empty value preserves the stored blocker note. |
| `Slice.ExecutionRoot` and `Slice.ExecutionStart` | `execution_root`, `execution_start` | A blocked restart superseding an exact pre-intent boundary stores `""` and `null`, respectively. Ordinary omitted/empty or omitted/nil values preserve the stored boundary; directly zeroing the typed fields without the blocked-restart clear intent has that preserve-on-omission result rather than clearing them. |

Other preserve-by-default fields include the `State.Workspace` pointer and its
non-clearable sub-fields, `Repo.BaseCommit`, `PlanState.ChangeType`,
`PlanState.PullRequest`, and slice `Tags`, `Approval`, `Notes`,
`Slice.Amendments`, and `VerificationResults`. Their zero values do not clear
previously stored values.
Historical artifacts using the explicit representations above remain
schema-compatible and readable.

See [Typed clear-vs-preserve persistence seam](design/typed-clear-seam.md) for
the field-specific validation limits, Go lowering seam, preserve-on-omission
behavior, and typed-writer test coverage.

## Legacy / backward-compatibility (read-only)

New plans never create these; documented only so old plan directories still load.

Planning-session capture is no longer supported. If optional legacy planning-session sidecars are present in a local plan directory, loaders may display them as best-effort audit metadata, but missing sidecars must not warn, fail validation, or block execution. These files are local-only metadata, and the built-in `pi` and `claude` runtimes do not write transcript or session sidecars.

| File | Purpose |
| --- | --- |
| `planning-session.json` | Legacy local planning-session export. Tao tracks its presence and path but does not decode it into core plan models. |
| `planning-session-stats.json` | Legacy Tao-owned planning-session summary, including planning agent when known, session ID, repository root, timestamps, provider/model, usage, cost, and stale-metadata status. |
| `planning-prompt.md` | Legacy extracted planning prompt text used to create the plan. |

The legacy fields remain optional compatibility models in `internal/plan/artifact_models.go`, read tolerantly by `internal/plan/artifact_files.go` without making sidecars execution authority.

## Telemetry Warnings

Agent budget warnings are informational summaries derived from `agent_metrics` events. Slice and whole-plan totals have separate defaults:

| Metric | Slice threshold | Plan threshold |
| --- | ---: | ---: |
| Output tokens | `40000` | `150000` |
| Cost | `5` | `20` |
| Tool calls | `120` | `400` |
| Assistant messages | `80` | `300` |
| Errored messages | `0` (warn on any) | `0` (warn on any) |

These thresholds apply to output tokens, not total tokens. Corresponding `TAO_BUDGET_SLICE_<METRIC>_WARN` and `TAO_BUDGET_PLAN_<METRIC>_WARN` variables (for example `TAO_BUDGET_SLICE_OUTPUT_TOKENS_WARN`) can override each advisory value, where `<METRIC>` is `OUTPUT_TOKENS`, `COST`, `TOOL_CALLS`, `ASSISTANT_MESSAGES`, or `ERRORED_MESSAGES`. Invalid advisory overrides are rejected by commands that consume them; see the [budgets reference](configuration.md#budgets) for defaults, the deprecated alias names, and the [runtime configuration contract](configuration.md).

The opt-in hard caps `TAO_BUDGET_SLICE_OUTPUT_TOKENS_STOP` and `TAO_BUDGET_SLICE_COST_STOP` are separate, disabled by default, and may not be set below their `WARN` values. A crossed hard cap can stop a slice and emit `budget_exceeded`; advisory threshold warnings never change plan lifecycle state or block execution. Renderers should show the metric, threshold, observed value, and slice ID when applicable.

Run-context telemetry is recorded as `run_context` events before each agent slice attempt. It records whether a compact run packet was rendered and how many warning-level selected-slice guardrail findings were present. This supports prompt-efficiency analysis, but missing telemetry must not invalidate plans or block runs.

## Events

### Diagnostic intervention attribution

Events may carry optional `actor`, `trigger`, and `attribution_version` fields.
Version 1 recognizes only these exact pairs:

- `operator`: `run_resume`, `run_continue`, `run_restart`, `edit_amend`,
  `edit_remove`, `edit_skip`, `edit_move`, `approve`, `rework_manual`,
  `rework_force`, `rework_pr`, `rework_restart`, `verification_repair_requested`,
  `verification_reverify`, `merge_restart`, `merge_force`, `merge_resolution_resume`.
- `automatic`: `run_context`, `transport_retry`, `timeout_continue`, `rework`,
  `rework_stop`, `verification_repair`, `verification_repair_stop`,
  `finalization_recovery`, `merge_resolution`, `merge_rollback`, `merge_rearm`,
  `merge_complete`.

Absent, unsupported, mismatched, or unbounded pairs normalize to
`unknown`/`unknown` (incomplete attribution); unsupported versions are incomplete.
Ordinary run/merge invocation is not an operator intervention. These diagnostics
never identify a human, grant authority, or change lifecycle/next-action results.
Semantic operation retries ignore attribution, while frozen journal replay retains
exact historical fields and bytes. Historical events are never rewritten.

Events may also carry an optional `via` label: a free-form provenance string of
at most 128 bytes, single line, valid UTF-8, with no control characters, naming
who or what relayed an operator decision (for example an orchestrating
workflow). Absent `via` means a direct action. The label is never authority,
never read by lifecycle, recovery, approval, or merge decisions, and never
backfilled onto historical events; version 1 actor/trigger pairs are unchanged.

Future single-plan merges observe `operator`/`merge_force` only when read-only
evidence proves force overrides an applicable refusal (including record-only
completion without ancestry proof). Proven-unused force emits no intervention;
indeterminate inspection emits `unknown`/`unknown`, never proof of unattended
execution. Proposal generation alone is not an override. These best-effort checks
and observation writes do not change merge policy or outcomes. Historical
`operator`/`merge_force` observations retain their original interpretation, even
when they were recorded solely because the flag was present.

The optional `intervention-coverage.json` sidecar contains
`{"schema":"tao.intervention.coverage.v1","version":1,"plan_id":"<exact plan ID>"}`.
The codec accepts regular files only, at most 4096 bytes, with a nonempty UTF-8
plan ID of at most 512 bytes. It writes a private (0600), complete marker atomically
and exclusively inside an already allocated directory, never replacing a marker
or creating a plan directory. New plan allocation writes this marker best-effort
only after successfully creating the directory; existing allocations are untouched.
Absence means incomplete coverage without an error; malformed, unreadable,
unsupported, oversized, symlink, or wrong-identity markers mean incomplete
coverage with diagnostic errors. Neither markers nor attribution are interpreted
by lifecycle loaders or authorize recovery, approval, merge, or cleanup. Never
backfill history or infer coverage from timestamps or silence.

The scorecard's diagnostic projection requires a matching supported marker,
creation evidence, readable valid history, supported relevant operation boundaries,
and run context for observable execution. The marker alone does not prove coverage.
Unattended success requires a matured plan with current merge evidence, sufficient
coverage and no lifetime observed operator action; all matured plans, including
unknown coverage, remain in its denominator. Unknown counts/shares use all-plan
and matured populations separately, globally and by displayed cohort/stratum.
External-agent invocations of operator commands still count as operator actions;
Tao-owned automatic recovery alone does not disqualify success. Refusals and no-ops
do not invent successful interventions. Historical or observably incomplete evidence
stays unknown without migration. Undetectable manual edits, silent log loss and
unlogged old-binary operations prevent any claim of human-free or tamper-proof
execution. Attribution never changes recovery eligibility or lifecycle authority.

`events.jsonl` records append-only lifecycle and telemetry events. Event types are additive: the table describes current well-known entries, not a closed enum, and readers retain tolerance for historical or newer event types.

Current well-known event types include:

| Event type | Purpose |
| --- | --- |
| `plan_created` | Initial event written by `/tao-slice`; may include `agent` for the planning runtime. |
| `plan_abandoned` | First authoritative abandonment timestamp and bounded reason recorded by `tao abandon`; it does not prove completion or integration. |
| `slice_started` | Selected slice attempt started. |
| `slice_completed` | Slice completion transaction settled successfully; detailed intent, outcome, and SHA live in `slices.json`. |
| `slice_blocked` | The selected slice and plan were marked blocked with the persisted reason. Optional `command` and `paths` record the supplied gate command and failing paths; `blocker_classification` (`plan_owned`), `head_sha`, and `fingerprint` carry Tao-verified evidence. Ownership is Tao-derived from `state.repo.base_commit..HEAD` in the slice's recorded execution root, never agent prose. Optional `blocker_category` is an untrusted diagnostic label: `contract_conflict`, `invalid_verification_command`, `verification_environment`, or `out_of_scope_gate_failure`. It never grants lifecycle, ownership, recovery, approval, or verification authority. Empty fields are omitted; unavailable ownership evidence leaves the blocker unclassified. |
| `slice_resume_attempted` | Agent handoff for an interrupted automatic slice was attempted. |
| `slice_resume_failed` | Agent handoff for an interrupted automatic slice failed. |
| `slice_restarted` | A blocked pre-intent slice was reset to pending after its baseline advanced; records the slice ID, prior execution root/branch/head, fresh baseline branch/head, and restart reason. |
| `slice_removed` | Pending slice removed by `tao edit remove`. |
| `slice_skipped` | Pending slice skipped by `tao edit skip`. |
| `slices_reordered` | Pending queue reordered by `tao edit move`. |
| `scope_extension` | Diagnostic companion to a file-scope `slice_amended`, persisted in the same mutation journal; carries `scope_classification` (`mechanical` or `judgement`), accepted `paths`, and bounded `reason`, with `actor=operator`, `trigger=edit_amend`, and `attribution_version=1`. Refusals, no-ops, and non-file amendments emit none. Never lifecycle or recovery authority. |
| `slice_amended` | Pending or blocked slice contract amended by `tao edit amend`; carries `slice_id`, the bounded `reason`, and `amended_fields`, plus `replaced_verification_commands` old/new pairs for command replacements. Other amended content lives in `slices.json`. |
| `slice_approved` | Approval-gated slice was approved. |
| `pull_request_created` | Pull request created or discovered and its exact source head recorded after run finalization. |
| `finalization_failed` | Bounded proposal-repair or pull-request-finalization failure evidence was recorded for an exact boundary. |
| `final_verification_corrected` | Bounded diagnostic correction identity and old/new digests; durable correction audit/journal records, not event prose, authorize repair supersession. |
| `finalization_failure_cleared` | The exact previously recorded finalization failure was explicitly superseded. |
| `pr_feedback_triaged` | A validated classification snapshot for the current pull-request review-thread set was persisted. |
| `plan_reviewed` | Plan review result was persisted. |
| `plan_reopened` | Plan reopened for rework. |
| `plan_merged` | Plan merged into the default branch. |
| `verification_command_invalid` | Verification command failed before tests loaded. |
| `verification_claim_mismatch` | Reserved diagnostic comparison of an agent claim with a Tao-observed attempt; not completion authority. |
| `run_context` | Pre-attempt run-packet and guardrail telemetry. |
| `session_timeout` | Agent session exceeded its wall-clock timeout. |
| `run_aborted` | Best-effort diagnostic that a `tao run` invocation exited with an error after acquiring the plan run lock; carries `abort_kind` (`control_checkout_leak`, `canceled`, or `other`), a bounded `message` (first error line, at most 512 runes), and optional `slice_id` and `head_sha`. Never lifecycle, recovery, or merge authority; not emitted for cannot-start refusals or lock contention. |
| `control_checkout_changed` | Diagnostic that the control checkout changed during an agent session without touching plan-owned or slice-expected files while the execution worktree was clean; carries bounded `paths` (at most 64), optional `head_sha` when HEAD moved, and a neutral `message`. Never lifecycle, recovery, or merge authority; not read by plan loaders. |
| `budget_exceeded` | An opt-in hard slice output-token or cost cap was crossed; records the metric, threshold, and observed value. |
| `rework_round` | Authoritative evidence that an automatic rework round was atomically reopened. |
| `rework_stopped` | Authoritative evidence that automatic rework stopped at a persisted safety bound. |
| `final_verification_flake` | Diagnostic only: records the first failed run's command, head, fingerprint, exit code, and bounded reason (at most 1000 runes) when a permitted contract-bound same-head retry of an unknown failure passed. Never lifecycle or recovery authority and never read by loaders. |
| `final_verification` | Final repository verification result was recorded, including optional `failure_kind` and `exit_code`, plus the optional `baseline` block (`sha`, `source`, `result`, and `signatures`). For failed results, the bounded reason (at most 1000 runes) prefers failure-bearing output lines (`--- FAIL`, `FAIL`, `panic:`, `Error:`, `make: ***`) followed by trailing output, and falls back to the output head when none match. |
| `verification_repair_created` | A bounded repair slice was generated for the current failed final verification; records the generated slice ID, failed command and fingerprint, and the failed head in `reason`. |
| `verification_repair_stopped` | Authoritative stop evidence emitted when failed final verification exhausts the fixed cap of two generated attempts; records the failed `command`, `head_sha`, and `fingerprint`, the lifetime `attempts`, and an actionable manual-recovery `reason`. |
| `merge_verification` | Merge verification result was recorded. |
| `single_merge_resolution_rolled_back` | An exact committed or reviewed single-plan conflict resolution was restored to its durable default parent; retains the bounded rollback reason and resolution/review diagnostics after the inactive intent is superseded. |
| `single_merge_resolution_rearmed` | The exact provisional `requested` resolution was cleared after structured pre-acceptance proof and exact rollback; retains only bounded diagnostic startup capability, acceptance, request, and timestamp evidence and grants no retry authority by itself. |
| `plan_commit_fallback` | Historical/read-only signal that plan-level commit generation fell back to the selected agent; retained for compatible loading and insights, with no current producer. |
| `commit_secret_path_exempted` | Best-effort diagnostic observation of actual automatic secret-path exemptions: `plan_id`, `slice_id`, `head_sha`, grouped `paths`, canonical matched prefix in `reason`, and explanatory `message`. Repeated observations at the same slice/head/prefix/paths boundary are deduplicated. Safe paths generate no observation. Never lifecycle, completion, recovery, or merge authority; old events never grant permission. |
| `plan_commit_guard` | Historical/read-only signal recording the plan-level leftover commit guard result; retained for compatible loading and insights, with no current producer. |
| `agent_metrics` | Best-effort plan agent usage and measurement availability, attributed by operation role. |
| `intervention_observed` | Diagnostic-only accepted/successful intervention when no existing event describes it; never lifecycle or recovery authority. |

Legacy planning-session audit events may also appear in older local plans.

Location-only `rework_stopped` encodings are historical, with no current producer.
The `anchor_reversal` classification reads a `reason` beginning
`automatic rework stopped on repeated finding anchors across review rounds: `
followed by JSON objects with `anchor` and `rounds`. The `file_recurrence`
classification reads `automatic rework stalled on files recurring in three review rounds: `
followed by JSON objects with `file` and `rounds`. Both payloads are arrays sorted
by location. The superseded consecutive-file classification reads
`automatic rework stalled on files recurring across three consecutive reviews: `
followed by a sorted JSON string array of paths. These persisted stops remain
authoritative and require explicit `--rework-restart`; they are not migrated to
advisories.

New automatic decisions stop for the attempt cap, equivalent consecutive finding
fingerprints, then the plan resource budget, in that precedence order. `round`
and `attempts` describe rounds already created; a stop does not reopen the plan
or append slices, and leaves it `changes_requested` with its latest review intact.
Location recurrence is now presentation-only advisory evidence after successful
reopening, never a `rework_stopped` event or an artifact field.

A successful automatic round
atomically records `plan_reopened`, `rework_round`, state, and generated slices.
Once a stop is persisted, retries do not append another observation, and later
runs require explicit `--rework-restart` to establish a fresh baseline and
bounded window while retaining historical slices and ordinary gates.

Historical generated rework slices
without matching `rework_round` events remain readable round-count evidence and
are not migrated.
Legacy evidence that is missing, unsafe, associated-only, or incomplete never
authorizes a retroactive location stop; existing cap and
equivalent-finding records also remain readable. Reconstruction and interrupted
settlement mechanics live in [Plan Mutation Journal](plan-mutation-journal.md).

A `plan_abandoned` event records the required trimmed `reason` and UTC `timestamp`. The first such event is authoritative; retries do not append or replace it. The event and `status: abandoned` make the plan terminal and non-runnable while preserving unfinished slice state and all historical evidence.

A `slice_approved` event records the approved slice ID and timestamp. It is appended at most once per slice; repeated approvals are idempotent and preserve the original `approved_by` and `approved_at` metadata.

For automatic commits, `slice_started` precedes the durable `commit_intent` in
`slices.json`, and `slice_completed` is appended only after the Git outcome and
lifecycle mutation settle. There is no separate commit-intent event: retry state
must be read from the slice artifact, while the event remains the append-only
completion boundary.

Edit events record first-class `tao edit` mutations. Detailed historical slice content belongs in `slices.json`, not duplicated in event payloads. A `slice_amended` event names the changed fields plus `replaced_verification_commands` for old/new command pairs and optional `scope_classification` and `paths` matching its paired `scope_extension`. Both scope events are recovered together through the existing mutation journal; matching typed retries require the complete pair. The amended content and per-amendment audit entry live in `slices.json` and `slice.amendments`, respectively; the event never marks the slice unblocked.

A `pull_request_created` event includes the usual event fields plus `pull_request` with the same `number`, `url`, `created_at`, `branch`, and `head_sha` fields recorded in `state.json`.

A `finalization_failed` event includes `finalization_failure` with the same bounded phase, category, exact review or branch/head boundary, timestamp, and recovery action recorded in `state.json`. A `finalization_failure_cleared` event carries the exact superseded value. These events are audit evidence only and never authorize proposal correction, push, forge mutation, or lifecycle completion.

`tao slice-blocked --category CATEGORY` accepts only the four exact labels above; explicit empty, unsupported, oversized, or contradictory values are rejected before mutation. `--contract-conflict` derives `contract_conflict`; otherwise validated `--invalid-command` evidence derives `invalid_verification_command`. Contract conflict wins when both flags occur, while the separate invalid-command event is retained. An explicit category must agree with any derived category. Category-only metadata is not gate/path evidence and cannot bypass in-scope gate refusal: only the existing `--contract-conflict` policy flag does so. Missing ownership never implies environment or out-of-scope failure. Omitted categories remain compatible with old callers and JSON; repeated blocking does not rewrite historical event categories. Budget blocking is unchanged.

A `verification_command_invalid` event should include the original `command`, a concise `reason`, and, when a mechanically equivalent command is used successfully, `corrected_command`.

An `agent_metrics` event includes the usual event fields plus a top-level `agent` and a `metrics` object. The metrics object records the agent name, session ID, provider and model IDs when available, token counts, cost, assistant message count, tool call count, and run result/status so failed attempts can still be represented in telemetry totals. The metrics object also records the reasoning-effort level Tao requested when one was set (`reasoning_effort`); it is omitted when unset, even if the runtime infers effort from a model suffix or its own defaults. The metrics object may also record `prompt_template` (template name) and `prompt_hash` (SHA-256 of the full rendered prompt), each omitted when unavailable. Sessions hash the prompt even without file capture; the template is omitted when no capture was requested. These fields are never lifecycle or recovery authority. Metrics are generic across built-in runtimes; consumers should not assume runtime-specific fields.

The additive, optional metrics metadata is:

- `role`: `planning`, `execution`, `review`, `rework`, `pull_request`, `merge`, or `unknown`, assigned only from trusted operation context. Readers group absent or unrecognized values as `unknown` without rewriting the recorded value or inferring a role from messages or historical events.
- `availability`: `reported`, `partial`, or `unavailable`, describing measurement coverage independently of session `status`/`result`. Absent or future values project as `unknown`; a failed attempt can have reported usage, and a successful attempt can have unavailable usage. Availability never synthesizes individual measurements.
- Token fields (`input_tokens`, `output_tokens`, `reasoning_tokens`, `cache_read_tokens`, `cache_write_tokens`, `total_tokens`) and `cost` retain numeric presence: explicit zero is a recorded measurement and survives JSON round trips; omitted or `null` is not measured zero. Legacy omitted zeros cannot be reconstructed as measured zeros. Existing nonzero values remain readable without new metadata.

Telemetry summaries expose `by_role` groups in lexical key order, including `unknown` when applicable. Overall and grouped totals include `availability` event counts (`reported`, `partial`, `unavailable`, `unknown`), whose sum equals attempts, and token/cost `*_present` flags indicating at least one recorded value, not complete coverage. Totals remain sums of recorded usage, **not estimates of all agent work**: missing telemetry is not zero usage, coverage may be partial, and added collection can increase plan totals. Existing negative-value clamping, failure classification, and overall/by-slice/agent/model/provider numeric behavior are unchanged. Role counters and cost reconcile to overall totals; distinct session counts do not generally add across groups because a session ID can occur in multiple roles. Attempts count events, while non-empty session IDs are deduplicated independently within each group and overall. No lifecycle state, budget policy, historical event, or planning capture is added by this contract.

`tao show --json` adds a safe `telemetry` object to `tao.show.v1`: `totals`, lexical `by_role` entries (`role`, `totals`), and fixed `limitations`. It exposes only bounded roles, session/attempt/failure counts, availability counts, and nullable token/cost sums—not raw events, provider output, or session identities. Numeric zero means measured zero; `null` means no recorded measurement. `partial_recorded_totals` is true when any recorded attempt has partial, unavailable, or unknown availability. It does not claim coverage of unrecorded operations; with no events, attempts are zero and measurements are null. Unknown availability includes legacy coverage. The text view uses the same projection and labels missing measurements `unavailable/unknown`.

Current operation coverage (for both Pi and Claude):

| Tao-controlled operation | Plan role / storage |
| --- | --- |
| Direct `tao note run` generation | `planning`, only after a validated plan survives generation checks |
| Original implementation slices, including transport retry attempts | `execution` |
| Generated rework slices, including retry attempts | `rework` |
| Plan review, review-proposal repair/correction, independent single-merge integration review | `review` |
| PR-feedback classification | `rework` |
| PR creation and PR-body drafting | `pull_request` |
| Single-plan merge conflict resolution and exceptional commit-proposal generation | `merge` |
| Batch candidate resolution, aggregate review/rework, and proposal generation | Separate repository `agent-events.jsonl`, attributed by batch operation; never plan events |
| Interactive planning | Not collected |

Missing phase events do not prove that a phase did not run. Cached or uninvoked operations and approval-proposal reuse do not create fictitious sessions. Failed note-generation allocations retain normal cleanup; deleted allocations have no durable metrics guarantee. No historical backfill or planning-session capture is performed.

Metrics events are durable plan artifacts, but collection is best-effort. Resolver and independent-reviewer metrics from a single-plan squash conflict use this same generic plan event with operation-specific messages. They are never written as merge-batch events. Repository-scoped `merge --all` telemetry instead lives in the batch store's `agent-events.jsonl` and is never copied into plan events or batch state. Missing metrics or persistence failures in either channel may warn but must not change an operation's outcome; neither telemetry channel authorizes merge, completion, or recovery.

A `run_context` event includes the usual event fields plus `agent`, `run_packet_provided`, and `guardrail_warnings`. It should be emitted after selected-slice preflight and before invoking the agent.

## Local-Only Data

Captured prompts may contain repository text and must stay local.

Tao data-home contents and workspace-local `.tao/` metadata are always local-only. Never commit plan artifacts, notes, runtime operation files, or planning-session sidecars. A task may explicitly require Tao commands to update local plan state, but that does not make those files repository content.
