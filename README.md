# Tao

**Local-first AI coding workflow orchestration for planning, verified slices, isolated Git worktrees, exact-diff review, recovery, and safe merges.**

[![CI](https://github.com/iamseth/tao/actions/workflows/ci.yml/badge.svg)](https://github.com/iamseth/tao/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.27.2-00ADD8.svg)](go.mod)
[![Latest release](https://img.shields.io/github/v/release/iamseth/tao?display_name=tag&sort=semver)](https://github.com/iamseth/tao/releases)
<div align="center">
  <picture>
    <img src=".github/assets/logo.svg" width="250" alt="Tao logo">
  </picture>
</div>


Tao augments supported coding agents with a durable local workflow for turning a request into small, reviewable changes:

1. **Plan** the outcome with `/tao-plan`.
2. **Slice** the plan into bounded steps with `/tao-slice`.
3. **Validate** its artifacts and checks with `tao validate`.
4. **Run** each slice in an isolated Git worktree with `tao run`.
5. **Review** the exact plan diff; inspect or refresh the result with `tao review`.
6. **Merge or hand off a PR** with `tao merge` or the pull-request run path.

Tao keeps plans, execution evidence, and recovery state locally. It validates agent-proposed commits, verifies completed work, and binds review to an exact base and head before integration. On the PR path, `completed` means handoff, not integration; only current `plan_merged` evidence proves default-branch integration.

For workflow guidance, see the [usage guide](docs/usage-guide.md). For the artifact and lifecycle contract, see the [plan format](docs/plan-format.md).

### Where Tao fits

| Category | Primary role | Tao's relationship |
| --- | --- | --- |
| Coding agents | Generate and change code | Tao augments supported agents with planning, execution, evidence, and integration controls. |
| Spec-only frameworks | Structure requirements or plans | Tao carries a sliced plan through verified implementation, review, and integration. |
| Worktree session managers | Isolate or organize coding sessions | Tao creates managed execution worktrees as part of a durable plan lifecycle. |
| Autonomous PR agents | Independently produce pull requests | Tao orchestrates user-invoked local runs and can hand off a reviewed head to a PR workflow. |

> [!IMPORTANT]
> Tao is not a replacement for your coding agent, a generic parallel-agent dashboard, or a cloud platform. Today it supports Pi and Claude.

### Ask your agent whether Tao fits

Not sure Tao suits your repository? Start your coding agent in that repository
and paste the prompt below. It checks the requirements, looks at how you work,
asks you a few questions, and gives a verdict before anything is installed.

<details>
<summary>Fit-assessment prompt</summary>

```text
Assess whether Tao (https://github.com/iamseth/tao) fits how I work in this
repository. Tao is a local-first CLI that wraps a coding agent in a durable
workflow: plan -> slice into small steps -> run each slice in an isolated Git
worktree -> verify with the repository's own checks -> exact-diff review ->
merge locally or hand off a PR. I want an honest assessment, and if it fits,
how to adopt it. "Not a good fit" is an acceptable answer; do not sell me on it.

Do not install anything, change any files, or run Tao during this assessment.

1. Learn what Tao is from its own docs, not from this summary. Read the README,
   docs/usage-guide.md (at least "Choose your workflow" and "Operational
   safeguards"), and docs/configuration.md. Note what Tao says it is not.

2. Check the README's prerequisites against my setup (operating system,
   supported coding agent, Git, Linux sandbox requirement) and stop early if
   one fails. Check which releases are currently published and which install
   route would work for me: release binary, Homebrew, or building from source.

3. Look at this repository and how I work in it:
   - Is there a reliable, non-interactive verification command (tests, lint,
     build), and how long does it take? Tao depends on checks it can run
     unattended in a fresh worktree.
   - Does a fresh worktree need setup (dependency install, env files,
     generated code, submodules) before those checks pass?
   - How do changes land today: direct commits, local merges, or pull requests
     with CI and human review?
   - What agent instructions, commands, hooks, or other workflow tooling
     already exist that Tao would overlap or conflict with?

4. Then ask me these questions, all at once, and wait for my answers:
   - What usually goes wrong with agent work for you today: scope drift,
     broken tests, unreviewable diffs, losing track of half-finished work,
     something else, or nothing much?
   - Is your typical task a quick edit, or multi-step work that takes an agent
     more than one session?
   - Do you want to watch the agent work, or hand it a plan and come back to a
     reviewed result?
   - Do you work solo, or on a team with required pull-request review?
   - How much process will you accept per change? Tao adds planning, slicing,
     and review steps before anything merges.
   - Are you comfortable with the maturity of the release you would install?

5. Give me a verdict: one of "adopt", "try on one small task", "use only part
   of it", or "skip". Lead with the verdict, then the three or four facts that
   decided it, including anything from steps 2-3 that would make it painful.
   If I mostly do quick interactive edits, say so plainly and recommend
   skipping.

6. If the verdict is not "skip", propose the smallest trial: the install
   route, the setup commands, whether I would finish with a local merge or a
   pull request, any worktree setup Tao would need here, and one real, small
   task from this repository to run through it first. List what you would run
   and wait for my go-ahead.
```

</details>

---

## Quickstart

### Prerequisites

- macOS or Linux on AMD64 or ARM64. Windows is not currently supported.
- Git and either [Pi](https://github.com/badlogic/pi-mono) or
  [Claude Code](https://docs.anthropic.com/en/docs/claude-code), installed and
  authenticated. Pi is the default; set `TAO_AGENT=claude` to select Claude.
- On Linux, `bubblewrap` (`bwrap`) is required for the OS-confined resolver and
  reviewer sessions used by automatic squash-conflict resolution. `tao doctor`
  reports whether Tao can find it at a supported system path.
- Go 1.27.2 and `make` only if you install from source.

### Install Tao

**Release binary (macOS or Linux):** Download the archive for your OS and
architecture, plus `checksums.txt`, from [GitHub Releases](https://github.com/iamseth/tao/releases).
Verify the archive before extracting it, then move `tao` to a directory on your
`PATH`:

```sh
shasum -a 256 -c checksums.txt --ignore-missing  # macOS
# sha256sum -c checksums.txt --ignore-missing    # Linux

tar -xzf tao_<version>_<os>_<arch>.tar.gz
mkdir -p "$HOME/.local/bin"
install -m 0755 tao "$HOME/.local/bin/tao"
```

Ensure `$HOME/.local/bin` is on `PATH`. Beta and stable releases both publish
checksum-verifiable GitHub assets. Beta releases are GitHub prereleases and do
not enter the stable Homebrew or `tao update` channels.

**Homebrew (stable channel):** When a stable release is available, install its
cask with:

```sh
brew install --cask iamseth/tap/tao
```

**From source:**

```sh
git clone https://github.com/iamseth/tao.git
cd tao
make build
export PATH="$(pwd)/bin:$PATH"
```

Ordinary Tao commands quietly install missing prompts and refresh managed prompts
for detected Pi and Claude runtimes before dispatch. For immediate setup and diagnostics:

```sh
tao install-prompts
tao doctor
```

`tao doctor` provides diagnostic guidance rather than a guaranteed success
check. Follow any actionable setup guidance. Startup maintenance skips help,
version, doctor, explicit installation/checks, and unknown/non-command paths.
Custom unmanaged files and unrecognized extension targets are preserved; failures
warn on stderr without stopping your command. Inspect with `tao install-prompts
--check` and retry with `tao install-prompts`; use `--force` only to intentionally
replace custom targets. Pi extension source requirements are unchanged (no
automatic build/download). Running agent sessions may need a normal reload or
restart. See [installation guidance](docs/configuration.md#prompt-installation).

Build prompts (`/tao-note`, `/tao-slice`, `/tao-run`, `/tao-fix-plan`, `/tao-commit`,
`/tao-pr`) write artifacts, code, or Git state; planning prompts are read-only.
See the [usage guide](docs/usage-guide.md#choose-your-workflow) for the workflow split.

### Complete a first plan

Change to the Git repository you want Tao to manage and register it:

```sh
cd /absolute/path/to/your/repository
tao init
```

Start Pi or Claude in that repository, then enter:

```text
/tao-plan add a --hello flag to the CLI
/tao-slice
```

`/tao-slice` prints the new plan ID. Back in your shell, substitute that exact ID
and run the plan:

```sh
PLAN_ID=20260827-175616-add-hello-flag # replace with the printed plan ID
tao validate "$PLAN_ID"
tao run "$PLAN_ID"
tao review "$PLAN_ID"
```

If `tao run` reports that a slice needs approval, inspect the request, approve
that slice, and rerun the plan:

```sh
SLICE_ID=001-add-hello-flag # replace with the requested slice ID
tao approve --slice "$SLICE_ID" --by you "$PLAN_ID"
tao run "$PLAN_ID"
```

An orchestrator relaying an owner's decision may add `--via LABEL` to record
provenance; the label never changes who may approve or what the gate requires.

For a solo local workflow, integrate an approved exact-base/head review with:

```sh
tao merge "$PLAN_ID"
```

Tao creates isolated execution worktrees, runs repository verification, and
keeps plans, reviews, execution evidence, and recovery state under its local
data home. That data and workspace-local `.tao/` metadata are local-only; do not
commit them. Tao changes source and Git history only through the workflow steps
you invoke.

For workflow choices, interruption recovery, and rework guidance, see the
[usage guide](docs/usage-guide.md). For artifact and lifecycle details, see the
[plan format](docs/plan-format.md).

Returning to a repository? Use `/tao-catch-me-up` in Pi or Claude for a read-only,
plain-language highlights list of the last two weeks of local history reachable
from HEAD, grouped by features and fixes with commit references. See the
[usage guide](docs/usage-guide.md#tao-catch-me-up-period-or-focus--catch-up-on-local-changes)
for period and focus examples.

---

## Command reference

`tao help` is the canonical command index, and `tao <command> --help` shows the
current flags, examples, aliases, and recovery guidance for that command. Public
commands also accept the short unambiguous prefixes shown by help.

| Command group | Commands | Use |
| --- | --- | --- |
| Plan | `list`, `show`, `report`, `note`, `validate`, `staleness`, `edit`, `park`, `unpark`, `abandon`, `delete` | Capture backlog items and inspect, validate, share, or maintain local plans. |
| Planner routing | `tao route show <route-id>`, `tao route list`, `tao route link <route-id> <plan-id>` | Inspect the local routing ledger or repair a same-repository plan link; all accept `--repo REPO` and `--json`. |
| Execution | `run`, `commit`, `approve`, `review`, `rework` | Execute slices, satisfy gates, inspect exact-diff reviews, and address findings. |
| Workspace and cleanup | `workspace`, `cleanup`, `merge` | Inspect managed worktrees, adopt a clean descendant HEAD, clean eligible Git state, and integrate approved plans. |
| Repository | `init`, `repo`, `steal` | Register checkouts, inspect repository configuration and health, and fetch a read-only scouting snapshot. |
| Monitoring | `ui`, `monitor`, `status`, `insights`, `log` | See cross-repository work, resolved settings, telemetry, and run logs; `insights` offers `--digest`, `--scorecard`, or monthly `--trend` (also `--trend --json`), optionally with `--all-repos`. See [interpretation](docs/usage-guide.md#monthly-trends--compare-creation-cohorts). |
| Prompts and agents | `prompt`, `draft-prompt`, `install-prompts` | Render, save, and install Tao's agent prompts. |
| Settings | `config`, `completion`, `doctor`, `update` | Manage scoped preferences, configure shell support, diagnose setup, and update release binaries. |
| Other | `version`, `slice-complete`, `slice-blocked` | Inspect the build or support Tao-managed agent lifecycle handoffs and compatibility. |

Preview a final gate correction with `tao edit final-verification <plan> --proposal-file FILE`; apply that exact preview with `--confirm TOKEN`. No gate runs; fresh verification and review remain required. See the [source-contract correction workflow](docs/usage-guide.md#correct-a-final-source-contract).

### Repeatable note execution

`tao note run <id>` generates and links a plan for an open note, or resumes its
existing archived/promoted plan link without changing provenance. Missing,
malformed, mismatched, or foreign-repository destinations are refused; Tao never
searches another repository or generates a replacement. Ordinary run admission,
approval, recovery, review, and merge safeguards remain unchanged.

These exit codes apply **only to `tao note run`** (including `tao n r`):

| Code | Outcome |
| --- | --- |
| 0 | Durable plan completion reached by this invocation |
| 1 | Infrastructure, empty planner session, or unclassified error |
| 2 | Usage error |
| 3 | Slice blocked |
| 4 | Approval, review, recovery, or scope decision required (not ordinary merge pending) |
| 5 | Planning refused: failed acceptance checks or possible sibling candidate |
| 6 | Nothing further to do; not a completion signal |
| 7 | Ordinary merge pending; advisory, not completion or authorization |

Code 7 observes that the primary next action is an ordinary merge. Drivers must
invoke `tao merge` through its normal safeguards; this code grants no permission
to merge, approve, execute, or recover.

If the planner wrote nothing, retry planning; an operator or orchestrator may
choose the other agent once. Tao does not automatically switch agents. If the
planner wrote elsewhere, manually inspect the reported possible recovery
candidates: timestamp-prefix matching is not session provenance. Tao never
automatically adopts, links, runs, or deletes those siblings.

Code 6 includes already-completed plans, unlinked archives, historical
planning-session-only notes, and nonterminal stops such as `--max-slices`. It can
follow partial progress. Finishing slices or using `--no-review` does not by itself
mean completion. Exit reporting never authorizes recovery or marks completion.

```sh
rc=0
tao note run "$note_id" --max-slices 1 || rc=$?
case "$rc" in
  0) echo 'Plan completed' ;;
  3|4|5) echo 'Needs human attention' ;;
  6) echo 'Inspect plan state; do not assume completion' ;;
  *) echo "Invocation failed ($rc)" >&2 ;;
esac
```

See the [note workflow](docs/usage-guide.md#decide-whether-to-capture-or-plan) for guidance.

### JSON discovery

Use `tao list --active --json` or `tao note list --all --json` for read-only CLI
arrays (empty results are `[]`). Existing repository selection, filters, ordering,
and limits apply; `--limit 0` includes all matches. `tao note --json` and
`tao note l --json` are equivalent to the explicit note list command.

Plan rows contain full `id`, `slug` (title/ID fallback for malformed IDs), `status`,
`progress` (`completed`, `total`), `updated_at` (null when absent), and `warnings`
(always an array, including invalid-plan rows). Optional `abandonment` contains a
normalized `reason` and `abandoned_at` when known. Optional `next_action` uses the
same `primary`/`alternatives` shape as `show --json`; progress and abandonment use
compatible shared fields. Actions come only from loaded summaries, never extra
per-plan loads; warning-only rows have no invented action.

Note rows contain `id`, `status`, `tags` (always an array), `destination`,
`created_at`, `updated_at`, `first_line` (untruncated), and `text` (full original
multiline text). Destination is a bare plan ID, preferring the archive link over
the promotion link, or null; legacy planning-session links are not plan IDs.
Timestamps are machine-readable RFC3339 strings, text is JSON-escaped, and note
warnings go to stderr. No new API routes or dashboard views are introduced.

Park owner-blocked work with `tao park <id> --reason "awaiting owner decision"`;
resume admission with `tao unpark <id>`. Parked plans stay visible but leave
`list --active` and dashboard WIP for the Parked group. Parking does not change
lifecycle or merge eligibility; unpark does not resolve blockers.

### Everyday command paths

Open the terminal dashboard for **WIP**, **Backlog**, **History**,
**Settings**, and **Debug**. It opens on WIP and supports common actions across
registered repositories. Press `s` on the list pages to open the sort menu and
`S` to open Settings. Press `c` on WIP or History to open plan-detail **Changes**,
a read-only view of the live review-base delta. Press `x` to open a stuck plan in a
foreground fix agent. Use `tao status` for diagnostics
and `tao config` for saved global/repository preferences:

```sh
tao ui
tao monitor --once # non-interactive snapshot
```

For automation, `tao run --json <plan>` writes one final outcome to stdout and
sends progress to stderr. With or without JSON, a blocked slice now exits **3**
(formerly 1); success exits 0 and other failures exit 1. For a currently blocked
slice, `tao show --json <plan>` returns the same optional `blocker` object
without starting a run. See
[run outcomes](docs/usage-guide.md#run-outcomes).

A typical execution path uses `tao run <plan>`, `tao review <plan>`, and then
`tao merge <plan>`. Participating Tao binaries allow concurrent different-plan
runs but exclude mutating merges from runs and other merges in the same repository,
including linked worktrees. On contention, wait for or finish the active operation
and retry; `--force` does not bypass admission. Older binaries and manual Git are
outside this guarantee; see [Workspaces](docs/usage-guide.md#workspaces).

If a review requests changes, `tao rework <plan>` creates
bounded follow-up slices; `tao rework --run <plan>` immediately hands them back
to the ordinary run path. Use `tao show <plan>` whenever you need Tao's
recommended next action.

Select a plan reviewer independently with `tao run --review-agent claude <plan>`,
`tao review --run --review-agent pi <plan>`, or
`tao rework --run --review-agent claude <plan>`. The default inherits `TAO_AGENT`;
`TAO_REVIEW_AGENT` and `tao config set review_agent pi|claude` supply
inherited defaults; `tao config unset review_agent` restores inheritance. Review models are configured separately; rejection never
falls back to another runtime. Merge sessions are unchanged. See
[review runtime configuration](docs/configuration.md#review-runtime-selection).

For an approved set of independent plans, preview batch integration before
running it:

```sh
tao merge --all --dry-run
tao merge --all
tao merge --all --auto-eject
tao log --batch --follow # follow active batch transitions from another terminal
tao log --prompts <plan> # list captured prompts for a plan
```

Batch merge keeps the default branch unchanged until the combined result passes
full verification and aggregate review.
For stale pre-landing recovery, `tao merge --all --restart --dry-run` only lists
proposed removals and stops, preserving recovery, branches, and worktrees without
discovering fresh candidates. Without `--dry-run`, restart reports removals,
rechecks safety, removes eligible batch recovery, and starts again.
Non-interactive session prompts are captured locally on a best-effort basis;
they may contain repository text and must stay local.

`tao report --output PATH <plan>` writes a share-safe Markdown projection for
coworkers with repository access; review it before sharing. See the
[plan report format](docs/plan-report.md) for its safety contract.

The [usage guide](docs/usage-guide.md) covers workflow judgment and the detailed
run/retry, review/rework, pull-request, standalone-commit, and merge recovery
paths. Use command help for exact flags and for operational details such as
update checks:

```sh
tao run --help
tao merge --help
tao update --help
```

For plan artifact and lifecycle semantics, see the
[plan format](docs/plan-format.md).

## Configuration

```sh
TAO_AGENT=pi                     # default; or claude
TAO_DATA_HOME=/path/to/tao-data   # optional local data location
TAO_MODEL=provider/model         # optional shared base model
TAO_MAX_REWORK_ATTEMPTS=5         # automatic rework; 0 disables
```

Precedence is **built-in → global → repository → environment → flags**,
including explicit `false` values. Save durable preferences with `tao config`:

```sh
tao config set models.model provider/model --global
tao config set pull_request true # current registered repository
tao config unset pull_request    # restore inheritance
tao status                      # effective values, sources, and saved values
```

Environment now overrides repository defaults; `tao repo config` remains a
compatibility adapter for one release. See the
[configuration reference](docs/configuration.md) for scopes, migration,
all settings, budgets, model selection, and planner routing.

See [wrap-up and continuation](docs/usage-guide.md#session-wrap-up-and-continuation)
for advisory session warnings and private resume notes.

---

## Development

See the [contributing guide](CONTRIBUTING.md) for repository conventions and
local development guidance. Run the canonical `make verify` gate before opening
a pull request. Agent contributors should also follow [`AGENTS.md`](AGENTS.md).

The repo-local Pi extension hosts `/tao-commit`, `/tao-compose-reply`, and the
Ctrl+G reply composer. Its [extension guide](extensions/pi/README.md) covers
behavior, compatibility, testing, and deployment.

### Releasing (maintainers)

GitHub Actions and GoReleaser publish checksum-verifiable beta and stable
releases. Follow the [maintainer releasing guide](docs/releasing.md) for the
authoritative preparation, tagging, verification, channel, and failure
procedures.
