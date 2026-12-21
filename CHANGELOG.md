# Changelog

All notable changes to Tao are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project intends to follow [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
Weeks begin on Monday. Beta releases may change before Tao reaches its first
stable release.

## [Unreleased]

### Week of 2026-12-14

#### Added
- You can ask your coding agent whether Tao fits your repository and workflow with a copy-paste prompt in the README. It guides the agent to assess prerequisites, ask questions, and recommend adopting, trialing, partially using, or skipping Tao before installation.

#### Changed
- Blocked runs now show consistent recovery guidance based on the recorded gate and path evidence. `tao run` returns exit code 3 when a run is blocked.
- You can use `tao run --json` to send progress to stderr and get a single final status, plan ID, and blocker object on stdout. `tao show --json` also includes blocker details for the current blocked slice.

### Week of 2026-11-30

#### Documentation
- Slicers can catch worktree changes before completion by checking `git status --porcelain` before and after dry runs; prompts also clarify that ignored outputs are not drift and direct users to non-writing commands or the repository wrapper, with the choice recorded in `verification.source`.

### Week of 2026-11-23

#### Changed
- `tao show` now omits empty final-verification failure details, making passed and legacy records easier to read.

#### Fixed
- Automatic slice completion and standalone commits no longer reject a path solely because it looks secret-related when the path is only being deleted. Other safety checks still apply.
- After a qualifying manual commit, Tao now advances its saved workspace boundary when it can verify the live HEAD is on the same branch and descends from that boundary, preventing an unnecessary refusal on the next run.

#### Reliability
- TUI background results from abandoned detail or inspection requests are now ignored, so stale data cannot overwrite a newly opened detail or trigger an extra redraw.

### Week of 2026-11-16

#### Added
- You can define a revisioned final-verification contract so automatic repair is based on reproducible comparison evidence, not unexplained failures. Use `tao edit final-verification` to preview or confirm a correction; corrections invalidate stale verification and review authority.
- You can configure repository-scoped `commit_secret_path_allow_prefixes` to let legitimate paths pass specific secret-path heuristics during commits. Credential checks and other commit safety rules still apply.

#### Changed
- Unattended note-run drivers can distinguish an ordinary merge handoff with exit code `7`. It is advisory only; normal merge safeguards still apply.

#### Fixed
- Validation now suggests coupled-file amendments only for pending or blocked slices, so proposed fixes are actionable.

### Week of 2026-11-09

#### Added
- You can explore monthly repository trends from the dashboard’s **Trends** tab, including cohort comparisons and clear indicators when evidence is incomplete or immature.
- Trend reports can now show an unattended rate when intervention records provide sufficient coverage, and can estimate escaped defects attributed to merged plans with explicit maturity and coverage indicators.
- You can get machine-readable arrays from `tao list --json` and `tao note list --json`; `tao note show --json` also includes repository-scoped predecessor plan and reference context.
- You can pin `GOTOOLCHAIN`, `GOFLAGS`, and `CI` per repository with `gate_env` so supported agents and verification gates use consistent values across launch paths.
- You can park owner-blocked plans with `tao park <id> --reason TEXT` and restore them with `tao unpark <id>`; parked plans are excluded from runnable and active work views.
- You can pass bounded supplemental context to fresh note planning with `tao note run --hints-file FILE`, and check note readiness before promotion without gating execution.
- You can add mechanical file scope with `tao edit amend --allow-file PATH... --mechanical REASON`; validation can also suggest a mechanical amendment when a known coupled file is missing from a slice.

#### Changed
- `tao merge --all` skips plans already integrated into the default branch and reports them with a hint for recording the merge. Dashboard-launched batch merge errors are now retained in a repository log.
- You can rerun `tao note run` on an archived or promoted note to resume its linked plan. Its documented exit codes distinguish completion, blockers, decisions, refusals, and no work.
- Insights now distinguishes direct, relayed, and mixed operator interventions. Using `--force` no longer counts as an intervention when no safeguard was overridden.

#### Fixed
- Invalid saved `workspace.setup` values now stop `tao run`, `tao note run`, and `tao rework --run` before execution instead of silently omitting the setup hook.
- Compact `tao doctor` output no longer shows Claude’s policy-closed local-login status when the installation is otherwise healthy; other unknown readiness reasons remain visible.
- Git status handling now preserves exact filenames, including names with arrows or significant whitespace, so affected-file reporting and safety checks retain the correct paths.

#### Reliability
- Pi runs now wait for the actual settled event rather than treating intermediate endings as final, and recoverable session failures can be retried once. Refused note-planning attempts retain diagnostic logs and report clearer outcomes and possible recovery candidates.

### Week of 2026-11-02

#### Added
- See advisory overlap with open plans touching the same expected files in slice handoffs, substantive reviews, plan-bound runs, and `tao validate`. The context highlights overlap without granting ownership or changing approval and validation rules.
- Explore monthly plan outcomes with `tao insights --trend` or `tao insights --trend --json`, including cohort coverage and explicit limits on what the comparisons show.
- See observed operator-intervention rates and unknown-attribution coverage in insights scorecards, without treating missing history as evidence of unattended work.
- Check Claude setup with `tao doctor`: it reports executable, version, and launch-option readiness without network calls or model usage; local login status remains unknown.
- Validate a source note before allocating a plan with `tao init --slug ... --note ID`, avoiding an unlinked plan when the note is ineligible. Legacy planning-session-only promoted notes remain supported.
- Record recognized blocker categories with `tao slice-blocked` so insights can report structured diagnostics rather than relying only on inference.
- Get a non-blocking warning when a literal negative-search gate may also match preserved text, with the relevant line locations.

#### Changed
- Correct slice verification gates through recorded, one-for-one replacements in amendments; preview the changes and show the old/new commands with their audit context.
- Give dependent slices the full notes from their completed prerequisite slices in the run packet, and allow read-only fallback reads of packet-listed files in the plan directory.
- Get planning and slicing guidance that calls for evidence-backed scope, early risk discovery, concrete slice outcomes, and focused integration checks across runtime boundaries.
- Get reviewer guidance that lays out scope-expansion alternatives and tradeoffs, and permits a narrowly bounded ruling when an inspected identifier’s declaration path was misstated.
- Treat staged file moves as a deletion and addition, so slices that move files can complete without Git’s rename pairing obscuring the changed paths.

#### Fixed
- Avoid losing an active pre-landing merge batch: single merges, including restart and applicable record-only operations, are refused until the batch is safely landed or recovered.
- Continue PR finalization and metadata repair when GitHub returns a successful but blank label search; Tao now treats it as no matching labels.
- Accept ordinary commit prose beginning with “Tao-” while still rejecting proposal-supplied evidence trailers

### Week of 2026-10-26

#### Added
- You can recover from one safely interrupted implementation timeout per run: Tao starts one fresh implementation session after checking that saved state, live changes, and execution declarations still meet its safety conditions.
- When `tao slice-blocked` finds failures entirely within a slice’s declared scope, it now refuses before changing the plan unless you pass `--contract-conflict`. For out-of-scope failures, Tao can suggest one amendment command covering all remaining paths.
- Planning guidance now calls out constructor and test sites that must be included when adding a fail-closed dependency, helping avoid repeated scope blockers.

#### Changed
- You can use `tao config set` and `tao config unset` in place of deprecated repository-config flag examples; settings guidance now points to the reference for precedence and configuration details.
- Verification drift guidance now distinguishes tracked, untracked, and mixed worktree changes from identity, index, and declaration changes, and points to documented safe repository verification commands when available.

#### Fixed
- Dry-run restart previews no longer remove recovery resources or change durable state; real restarts announce removals before executing them.
- Blocked-continue guidance now suggests amendments only for blocker paths not already covered by the slice’s `expected_files`, avoiding no-op recovery advice.

#### Reliability
- Runs and mutating merges in the same repository now coordinate through repository-wide admission. Conflicting operations are refused before mutation with guidance to wait or finish the sibling operation, while independent runs and repositories can proceed separately.

### Week of 2026-10-19

#### Added
- Keep detected Pi and Claude prompts up to date automatically when Tao starts, without overwriting custom files. Use `tao install-prompts` for explicit inspection or recovery.
- Prepare isolated workspaces before an agent starts with the repository-only `workspace.setup` setting. The command receives `TAO_PLAN_ID`, `TAO_WORKSPACE_PATH`, and `TAO_REPO_ROOT`; a nonzero exit stops preparation.

#### Changed
- Get more accurate dashboard guidance from `tao ui --help`; use the in-app `?` overlay to discover shortcuts. `tao monitor --once` remains available when a terminal UI is not suitable.
- Run related Git checks with fewer process launches, improving efficiency while keeping ref checks on a consistent snapshot.
- Get faster contributor feedback with `make test`’s short suite; use `make test-full` for the complete suite. `make verify` and CI continue to run all tests, while verification overlaps tests with lint and cross-target builds.

#### Reliability
- Avoid intermittent command failures under load: Tao now allows more time for command output pipes to drain after a process exits.
- Keep plan snapshots independent, so editing a copied or recovered snapshot cannot unintentionally change another snapshot.

### Week of 2026-10-12

#### Added
- Sort WIP, History, and Backlog by column with `s`; each page remembers its sort, and the status bar indicates non-default sorting.

#### Changed
- WIP, History, and Backlog now use flat tables instead of grouped sections. The Settings shortcut is now `S`.
- Fix planning now distinguishes verified causes from hypotheses and carries reproduction steps into first-slice regression tests.

#### Reliability
- Lint checks are less likely to reuse stale results after Go or golangci-lint upgrades; when tool versions can’t be identified, Tao uses a fresh private cache.
- Git change checks now recognize nested untracked files consistently across Git display settings, reducing false unattributed-change errors.
- Batch cleanup no longer mistakes standalone scratch repositories for submodules. If cleanup of a landed batch fails, the error includes the batch and commit details with safe retry guidance.

### Week of 2026-10-05

#### Documentation
- Slice plans that add, remove, or reorder Git or subprocess calls now check verified packages for affected process fakes, including argument-keyed doubles, and explicitly assign any needed updates.

### Week of 2026-09-28

#### Added
- Amend pending or blocked slice contracts with `tao edit amend`; changes are validated and recorded, and their provenance appears in plan details and review context.
- Inspect a plan’s committed and in-progress changes in the read-only Changes tab, with file diffs and refresh; browse completed and abandoned plans in the separate History tab.
- Edit shared settings in the Settings screen and configure global or repository preferences with invocation overrides. Choose independent Pi or Claude plan-review runtimes, per-role reasoning effort, and numeric rework-attempt policies.
- Inspect locally saved rendered session prompts without treating them as lifecycle evidence.

#### Changed
- Keep review verdicts aligned with finding severity: minor findings can remain advisory, while blocking findings still require action.
- See Tao run declared verification gates before recording slice completion intent, with bounded evidence of the results. Approval authorizes work but does not supply missing facts; unresolved approval-as-evidence contracts are rejected before agent launch.
- Correct unsatisfiable rework scope through an owner-approved amendment, and avoid automatic repair when failures are already present at baseline.
- Prepare pinned recursive submodules before dependent work begins, so missing or divergent prerequisites stop execution before consumers run.
- Configure agent budgets with `TAO_BUDGET_<SCOPE>_<METRIC>_WARN` and `_STOP`; existing deprecated aliases remain supported during the deprecation window.
- Navigate between adjacent plan details, open plan details from Overview, and run the displayed plan from its detail tabs.
- Find earlier non-approving reviews of the same committed range called out before an explicit review, while retaining the option to retry.

#### Fixed
- Avoid stranded completion when staging tracked deletions or tracked changes in newly ignored directories; staging now distinguishes tracked changes from untracked files.
- Rebase stale workspaces containing binary changes onto unrelated upstream updates without losing exact commit-series checks.
- Use the existing registered repository identity from a linked worktree without redirecting execution or creating a duplicate identity.
- Complete approved no-changes plans without a synthetic commit, while requiring approval of the current live head; empty squashes now receive distinct recovery guidance.
- See actionable reasons when detached dashboard actions or final verification fail, including a safe first-failing-test or package hint.

#### Reliability
- Keep verification lint caches isolated by execution worktree to reduce stale findings between workspaces.
- Receive advisory session-wrap warnings and private resume notes for explicit continuation, without extending deadlines or weakening approval checks.
- Recover missing slice timing only from validated journal evidence, protecting completion and recovery if a planner rewrites an artifact late.

#### Documentation
- Find setup and workflow guidance more easily: the README is shorter, `docs/configuration.md` is a complete settings reference, `tao ui` help is corrected, and the usage guide and plan-format reference are consolidated.

### Week of 2026-09-21

#### Added
- Capture repository-owned backlog notes from the dashboard, using the focused repository or a repository picker.
- Filter dashboard plans and notes by repository, status, and tag; filters persist across refreshes.
- Catch up on recent local changes with `/tao-catch-me-up`, or use the new read-only note-grooming prompt to review a backlog.
- Scout a remote repository with `tao steal fetch` and a read-only prompt, without executing repository contents or automatically creating notes.
- Run reproducible note-planning experiments with shadow or randomized routing, then inspect routing cohorts and planner scorecards.
- Choose separate models for implementation, review, and resolution; configure late automatic rework attempts to escalate to a stronger model.
- Inspect recorded agent usage by operation role, with missing measurements distinguished from recorded zero usage.
- Follow active or named batch merges with `tao log --batch`; batch progress and best-effort agent transcripts are also retained for inspection.
- See live progress during single-plan merges in the monitor, plan details, and dashboard.

#### Changed
- CLI and TUI colors now share one palette; select `tokyonight` (default) or `gruvbox` with `TAO_THEME`. Unknown names fall back to the default with a status warning.
- Publish a standalone commit with `tao commit --push` when you choose: Tao validates the configured upstream and pushes the exact commit without force. A failed push leaves the local commit intact and does not trigger an automatic retry.
- Eligible runs now attempt bounded repair of code-classified final-verification failures automatically.
- Clean batch integrations defer verification to the aggregate gate, reducing repeated checks while retaining failure attribution and bounded repair.
- Repeated findings at the same file or location are now advisories rather than automatic stops; existing attempt, budget, and equivalent-finding safeguards remain. Comment reviews with findings also offer a manual rework path.
- Planning and review guidance now makes interface contracts, validation plans, review focus, and evidence for fixes and completed work more explicit.

#### Fixed
- Batch conflict resolution no longer fails when a candidate deletes a tracked file.
- Confined macOS merge sessions can use common pseudo-devices such as `/dev/null`, allowing Git and shell checks to run.
- Repository model defaults now apply during note planning as well as execution.
- Oversized repository trees are rejected before checkout, protecting disk space during remote scouting.

#### Reliability
- Unchanged verification blockers now include ownership and worktree evidence, helping prevent repeated blocked sessions while guiding repair.
- Workspace and integration cleanup rechecks safeguards before removal and warns about orphaned resources; active work remains protected.
- Recovery modes are used only for the initial execution round, so subsequent automatic rework rounds can proceed with ordinary run behavior.

### Week of 2026-08-24

#### Added
- You can now manage runtime behavior directly in the TUI with a new **Settings** tab, including controls for repository default inheritance.
- You can now troubleshoot runs from the TUI with a new read-only **Debug** tab, including richer diagnostics and timestamped agent log records.
- You can now review plan intent and context in dedicated TUI views with new **Overview**, **Slices**, and **Activity** tabs, plus expanded decision details for the selected plan.
- You can now identify likely next planned work more easily: the dashboard now prioritizes planned rows using advisory decision/sequence context and shows **NEXT** indicators without overriding operational urgency.
- You now have safer recovery paths after interrupted work: Tao adds bounded restart/repair flows for blocked slices and final verification recovery, with stricter runtime prerequisite checks.

#### Changed
- You now get more consistent pull-request formatting when creating PRs manually, with prompts and guidance aligned to Tao’s title/body/label/assignment conventions.
- You now get a more consistent TUI visual hierarchy across terminal types, with centralized semantic colors that degrade cleanly and respect no-color settings.

#### Fixed
- You now get actionable restart guidance when a stale pre-landing merge batch cannot resume, including the safe restart preview command; merge documentation also clarifies that `--dry-run` resume-validates active durable batch state before snapshotting fresh candidates.
- You’re now protected from misaligned or overflowing TUI layouts when using CJK, emoji, or combining characters; sizing, truncation, wrapping, and alignment now use terminal cell widths.
- You now get predictable log-pane alignment in the TUI when logs contain tab characters, because tabs are expanded before width truncation.
- You’re now protected from dropped findings when review JSON contains ``` sequences inside text; fenced review contracts are parsed line-by-line to avoid premature truncation.
- You now get correct relationship resolution in plan views even when related plans are outside the visible completed window, reducing misleading missing-target warnings.
- You’re now protected from Git status path parsing errors for valid quoted porcelain paths (including spaces and escapes), while malformed quoting is treated as ambiguous instead of misread.

#### Reliability
- You now get more consistent review outcomes across run/rework/merge flows because review output parsing and normalization are unified behind one contract.
- You now get stronger execution-boundary safety during Tao-managed work: standalone commits are prevented in active managed worktrees to reduce unsafe state drift.
- TUI changes are now easier for maintainers to verify deterministically via fixture-driven preview tooling, improving release confidence for navigation and rendering behavior.

#### Documentation
- Plan artifact documentation now more clearly defines the contract (including clear-vs-preserve semantics, event inventory, and blocked-restart behavior), making advanced integrations and maintenance expectations easier to follow.

### Week of 2026-08-17

#### Added
- You can now see *why* a plan is blocked directly in `tao show` and recent events, with guidance focused on resolving the blocker before continuing.
- You can now get a single, recovery-first “best next action” recommendation (with reason) in `tao show`, including structured JSON output for automation.
- You can now plan directly from repository notes, keeping notes editable during planning and archiving source notes only after a valid same-repository plan is created.
- You can now use a more focused `tao ui` with separate **Plans** and **Notes** tabs, independent selection state, shared repository focus, and read-only note detail views.

#### Changed
- You now get a compact seven-row live run header that is easier to scan for run identity, active work, progress, nearby slices, and agent metrics.
- You now work in a single-plan execution model: queue-oriented workflows and run-all style scheduling were removed in favor of explicit per-plan runs.
- You now see a safer, more focused default TUI plan view (completed plans hidden initially), deterministic quit behavior, repository-focused navigation, and queue-ordered read-only slice drilldown.
- You now have insights digests that better surface meaningful outliers by ranking output-token and cost outliers independently and showing when plans were omitted.
- You now select from a supported agent roster limited to **Pi** and **Claude**, matching current runtime and docs expectations.

#### Fixed
- You are now protected from agent branch drift during runs by enforcing Tao-prepared branch verification and carrying durable branch identity through run packets.
- You now get correct recovery guidance for unsettled slice completion, including rerunning the original full command invocation instead of an incomplete command that only errors.
- You now avoid unwanted historical note artifacts because `plan-preview.md` is no longer generated during note-slice promotion.

#### Reliability
- You now get more deterministic recovery after interruptions because automatic rework rounds/stops are persisted atomically as authoritative lifecycle evidence.

#### Documentation
- You now have a copy-paste-safe source-build quickstart (including absolute `PATH` usage and repository registration steps).
- You now have updated docs that match current artifact, lifecycle, telemetry, and mutation-journal behavior, plus clearer local-first product positioning and workflow boundaries.

### Week of 2026-08-10

#### Added
- You can now use an interactive terminal dashboard with `tao ui` to monitor plans across repositories, inspect plan details and logs, and take actions (including queue, approval, and detached run flows) without leaving the terminal.
- You can now rely on richer, registry-driven Zsh completion that stays aligned with Tao commands, subcommands, aliases, flags, and positional argument sources.
- You can now set repository-specific pull-request defaults once and have runs pick them up automatically, while still overriding behavior per run when needed.
- You can now keep active run context visible with a pinned live run header during `tao run`, with environment controls for when it appears.
- You can now have Tao create repository-native GitHub pull requests with structured titles/bodies plus labels and assignees, while using collision-safe typed branches and safer ownership-scoped cleanup.
- You can now turn GitHub pull-request review feedback into Tao-managed rework slices, with CLI controls to triage actionable threads and report non-actionable feedback.
- Pi users can now compose context-aware replies with a safer editor workflow, including private two-buffer Vim composition and external-editor fallback behavior.

#### Changed
- You now get more predictable automatic rework behavior because direct and queue-backed rework runs follow the same shared orchestration rules for restart guards, bounded decisions, and reruns.
- You now get consistent table alignment (including Unicode-heavy output) across plan, monitor, and queue-style listings, making CLI status views easier to scan.
- You now get more consistent merge-batch behavior across providers, with unified bounded session handling and persisted repository-scoped merge telemetry.
- You can now access first beta release packaging/channel behavior designed for prerelease use (including beta-tag handling and prerelease artifact channels).

#### Fixed
- You are now protected from pinned run-header redraw issues where log output could overwrite the header after terminal resize/regrow events.
- You are now warned more reliably about compact shell separator hazards in verification checks (including tightly packed run-flag forms), reducing risk of shell misinterpretation.
- You are now protected from merge-batch failures caused by mismatched Git client capabilities, with stricter contract enforcement in batch workflows.

#### Reliability
- You now get more dependable insights output ordering and formatting across repository and all-repository views, reducing report-to-report drift.
- You are better protected against crash-recovery regressions in durable-intent paths through expanded real-Git crash-point coverage for merge and run recovery predicates.

#### Documentation
- You can now find updated usage guidance for new workflows, including the interactive `tao ui`, run-header behavior, repository PR defaults, native PR creation, and PR-feedback-driven rework.

## [0.1.0-beta.1] - 2026-08-13

Tao's first public beta introduces the complete local-first planning, execution,
review, rework, and integration workflow. Beta binaries are available for macOS
and Linux on AMD64 and ARM64.

### Week of 2026-08-10

#### Added

- Users can turn actionable GitHub review threads into deduplicated rework slices with `tao rework --from-pr`, preview the result first, and avoid repeating feedback Tao has already consumed.
- Teams can create Tao-managed pull requests that follow repository conventions for branch names, titles, descriptions, labels, and assignees.
- Users can keep the active plan, slice, phase, elapsed time, and agent usage visible in a pinned terminal header while a run is in progress.
- Teams that routinely use pull requests can set that preference once per repository while still overriding it for an individual run.
- Pi users can compose replies in a private Vim workspace with the latest assistant response available as context, without mixing that context into the outgoing draft.
- Users can manage plans across repositories from `tao ui`, including reading details and logs, approving work, queueing plans, and launching detached runs without leaving the terminal.
- Zsh users get command, alias, flag, and context-aware argument completion that stays synchronized with Tao's command registry.
- Operators can inspect merge-batch agent usage and timeout records when diagnosing expensive or interrupted integrations.

#### Changed

- Direct runs and queued runs now follow the same automatic-rework rules, so budgets, restart behavior, and reruns remain predictable in either workflow.
- Run and merge agents now share the same timeout, permission, progress, and safety behavior, making provider behavior more consistent across workflows.
- Repository and cross-repository insights now present sections in a stable order, making reports easier to scan and compare over time.
- Plan lists, monitor views, and queue tables now align Unicode names and identifiers correctly.

#### Fixed

- Resizing a terminal from too small to usable no longer lets new log output overwrite the restored pinned run header.

#### Reliability

- Slice commits and single or batch merges have broader crash-and-drift coverage, reducing the chance that an interrupted operation resumes against the wrong Git state.

### Week of 2026-08-03

#### Added

- Users can export a sanitized Markdown snapshot of a plan for coworkers without sharing raw local artifacts or untrusted captured content.
- Users can choose a planning-only report that excludes execution and review data, while full reports provide safe effort totals and abbreviated commit evidence.
- Insights reports now explain when Tao stopped an automatic-rework loop, helping users distinguish a safety stop from uncontrolled repetition.
- `tao monitor` now shows when a standalone review is preparing, verifying, or waiting on the review agent, so long reviews no longer appear idle.

#### Changed

- Pull-request users can finish Tao's local workflow once an approved review and recorded PR point to the same head; Tao still clearly distinguishes this handoff from proof that the PR was merged.
- Monitor output is narrower and easier to scan, with combined slice progress, shortened active-slice identifiers, and readable runtimes.
- Agent prompts now ask for broader verification, clearer inputs, and more stable review findings, helping plans converge with fewer avoidable rework cycles.
- CLI commands now delegate shared lifecycle and validation rules to common domain services, reducing inconsistent behavior between commands that perform similar work.
- Plan updates now clear obsolete lifecycle fields explicitly while preserving unfamiliar fields, making older and forward-compatible plan data safer to edit.
- Contributors now have CI documentation that matches the checks actually run by the project.

#### Fixed

- Concurrent reviews, runs, and rework commands now recheck authoritative plan state before changing it, preventing stale operations from overwriting newer results.
- Interrupted workspace rebases can resume only when the exact expected commit series is present, with clearer guidance when manual recovery is required.
- Rebase checks now work for users who have not configured a global Git name and email.
- Rebase safety checks now handle insertions surrounded by repeated formatting lines without moving the edit to the wrong location.

### Week of 2026-07-27

#### Added

- Users now see preparation, verification, and agent-review progress during standalone reviews instead of waiting without feedback.
- Users can inspect bounded agent usage, run failures, review outcomes, and repository trends through `tao insights` and compact planning digests.
- Users can review sanitized trends across every registered repository, including recent agent-log signals, without requiring all source checkouts to be available.
- Users with multiple supported agents installed can manage all Tao prompts in one operation and receive a warning when managed prompts are stale.
- Agent users can capture useful context from an active session directly into a repository note with `/tao-note`.
- Users can watch active and incomplete plans across registered repositories with `tao monitor`, either as a live display or a one-shot report.
- Standalone installations can update with `tao update` using verified release checksums and atomic replacement, while configurable startup checks can warn or update automatically.
- Users are protected from automatic-rework loops that keep producing different findings in the same files; Tao stops with an explanation and requires an explicit restart.
- macOS users and contributors now receive the same automated build and test coverage as Linux users.
- Maintainers have a repeatable release procedure that verifies the exact commit, publishes immutable SemVer tags, and checks GitHub and Homebrew artifacts.

#### Changed

- Installed agent commands now use the `/tao-` prefix, avoiding collisions with similarly named commands from other tools.
- `tao doctor` now highlights actionable setup problems by default, while `--verbose` retains the complete environment report.
- `tao monitor` now hides damaged plans during normal monitoring while `--show-invalid` keeps them available for diagnosis.
- Automatic rework now remembers recurring-finding stops across direct runs, queues, recovery, and restarts, so changing entry points cannot silently bypass the safety limit.

#### Fixed

- Cancelled or completed verification commands no longer leave child processes running or cause Tao to hang.
- Valid plans no longer receive a warning merely because the currently active slice is still present in the pending queue.

#### Reliability

- CLI tests now use an isolated Tao data home, so contributors can run the suite without creating phantom repositories or locks in their personal Tao data.

### Week of 2026-07-20

#### Added

- Users can plan LLM-assisted work as small slices, approve sensitive steps, run them one at a time, and inspect durable progress before integration.
- Users can validate plans, review lifecycle events, detect base-branch drift, and retain recovery evidence in repository-scoped local storage.
- Users can execute slices in isolated Git workspaces, resume interrupted work safely, review completed diffs, request bounded rework, and merge one plan or a compatible batch.
- Teams can place plans in a durable per-repository queue, run independent work in parallel, recover interrupted drains, and receive best-effort completion notifications.
- Users can choose Pi or Claude Code while keeping the same Tao workflow, permission controls, timeouts, structured results, and usage reporting.
- Users can keep repository ideas in a local note backlog, refine them over time, and promote ready notes through Tao's normal guarded planning and execution workflow.
- Agent users can install ready-made prompts for planning, slicing, reviewing, merging, checking repository health, capturing notes, and improving a codebase.
- Contributors can verify changes with CI on Linux and macOS, while maintainers can publish checksum-protected GitHub and Homebrew release artifacts without adding runtime Go dependencies.
- Users can let Tao create scoped Conventional Commits from agent proposals while Tao protects trusted trailers, records intent before Git changes, and recovers interrupted commits safely.

#### Changed

- Verification now works consistently across supported agents and repository layouts instead of depending on Pi-specific execution behavior.
- Equivalent review findings now share a stable identity, preventing superficial wording changes from resetting the automatic-rework budget.
- Temporary Pi transport failures can recover through at most two fresh sessions, while unsafe, timed-out, authentication, and post-mutation failures still stop for user attention.
- Plan authors can mark required implementation inputs explicitly, allowing validation to stop incomplete slices before an agent starts work.
- Implementation agents now propose commit messages, but Tao alone validates and creates automatic slice commits, giving users better messages without surrendering Git safety.
- Contributors get a reproducible `golangci-lint` installation in CI instead of relying on a prebuilt installer action.

#### Fixed

- Users can commit `.env.example` templates without weakening protection for real environment files that may contain secrets.
- `make install` now replaces an existing Tao binary correctly, making local upgrades reliable.
