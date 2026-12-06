---
title: CLI Commands
description: Complete reference for all no-mistakes commands and flags.
---

## no-mistakes

Attach to the active pipeline run for the current branch when one exists. If none exists, bare `no-mistakes` can start the setup wizard to create a branch, commit changes, push through the gate, wait for the daemon to register the new run, and then attach. If the push succeeds but no run is registered, that wizard path now exits with an explicit error instead of silently falling through. By default this wizard path is interactive and only runs in a TTY session. In non-interactive contexts, bare `no-mistakes` falls back to showing the last 5 runs inline unless you pass `-y` or `--yes` to run the wizard and accept defaults automatically. When a TTY is available, `-y` keeps the wizard visible, shows a brief `waiting for run…` state after push, and auto-advances the default path; without a TTY it falls back to the headless path.

```sh
no-mistakes
no-mistakes --skip test,lint
```

| Flag          | Type     | Default | Description                                          |
| ------------- | -------- | ------- | ---------------------------------------------------- |
| `-y`, `--yes` | `bool`   | `false` | Run setup wizard and accept defaults automatically   |
| `--skip`      | `string` | (none)  | Comma-separated pipeline steps to skip for a new run |

Unlike `no-mistakes attach`, bare `no-mistakes` only auto-attaches to an active run on the current branch.
`--skip` only applies when bare `no-mistakes` starts a new pipeline run through the wizard; it does not skip a step on an already-active run.
The only valid `--skip` step names are `intent`, `rebase`, `review`, `test`, `document`, `lint`, `push`, `pr`, and `ci`. Repository gate names are refused.

## no-mistakes init

Initialize or refresh the gate for the current repository.

`init` requires an `origin` remote to identify the upstream repository: later pipeline steps push validated branches to the configured target and open pull requests against that upstream. If `origin` is missing, add it with `git remote add origin <url>`, replacing `<url>` with the upstream repository's URL, then re-run `init`.

```sh
no-mistakes init
no-mistakes init --fork-url git@github.com:you/my-repo.git
no-mistakes init --worktree-root ~/work/my-repo-runs
no-mistakes init --skip-user-skill
```

| Flag                | Type     | Default | Description                                                                                      |
| ------------------- | -------- | ------- | ------------------------------------------------------------------------------------------------ |
| `--fork-url`        | `string` | (none)  | GitHub fork remote URL to push branches to while opening PRs against `origin`                  |
| `--worktree-root`   | `string` | (none)  | Directory to create this repository's run worktrees in; prints the `worktree_roots` entry to add |
| `--skip-user-skill` | `bool`   | `false` | Do not install or refresh the `/no-mistakes` agent skill at user level                           |

Creates or refreshes a local bare repo, installs the managed pre-receive admission and post-receive notification hooks, best-effort isolates the gate repo's hook path from shared git config changes when Git supports `config --worktree`, adds or repairs the `no-mistakes` git remote, detects the default branch, records or updates the repo in SQLite, installs the `/no-mistakes` agent skill at user level into `~/.claude/skills/no-mistakes/SKILL.md` and `~/.agents/skills/no-mistakes/SKILL.md` (unless you pass `--skip-user-skill`), and ensures the daemon is running, installing the managed service when available and falling back to a detached daemon otherwise.
`init` writes no skill files into the repo; the user-level copies serve Claude Code (`~/.claude/skills`) and agents that use the vendor-neutral `~/.agents/skills` convention (Codex, OpenCode, Rovo Dev, and Pi) across all repos. Grok Build is a pipeline runner and does not consume this installed skill.
If the home `.claude` links to `.agents`, `.claude/skills` links to `.agents/skills`, or the reverse, `init` follows that layout and still makes the skill readable from both logical paths.
If the repo still contains a vendored skill copy written by an older no-mistakes version, `init` leaves it untouched and prints a notice that it is no longer needed and can be removed.
With `--skip-user-skill`, `init` does not run the skill installer at all: neither user-level `SKILL.md` is created, refreshed, or otherwise touched (including through the symlink layouts above), and a missing skills directory is not created.
Everything else about `init` is unchanged, and it reports `skipped: --skip-user-skill` on its skill line.
The flag applies to that run only and is not remembered, so a later `init` without it installs or refreshes the skill again.
The gate advertises Git push-option support, so you can skip steps for one push with `git push -o no-mistakes.skip=test,lint no-mistakes <branch>`.

For GitHub fork contributions, keep `origin` pointed at the parent repository and pass `--fork-url` with your fork remote URL.
The Push step, rebase branch-sync, and CI repair publication use the fork, including when [`ci.revalidate_repairs`](/no-mistakes/reference/repo-config/#cirevalidate_repairs) sends a repair back through Push, while GitHub PR and CI commands stay scoped to the parent repository and create PRs with `--head <fork-owner>:<branch>`.
Fork routing currently requires both `origin` and `--fork-url` to be GitHub remotes with owner/repo paths.

Without `--fork-url`, `init` best-effort detects the opposite (and common) fork layout `gh repo fork --clone` leaves behind - `origin` is your own fork and a separate `upstream` remote names the parent - and refuses with guidance instead of silently treating your fork as the parent, which would open PRs and bind attestations inside your fork rather than the project you're contributing to. Detection only fires with positive proof (a GitHub API answer confirming `origin` is a fork of exactly what `upstream` names) and fails open whenever it cannot get that proof - no `upstream` remote, either remote off GitHub, or `gh` unavailable/unauthenticated/offline - so it never blocks a repo that merely happens to have an unrelated `upstream` remote. Fix a refusal by pointing `origin` back at the parent and passing your fork as `--fork-url`, per [CONTRIBUTING.md](https://github.com/kunchenguid/no-mistakes/blob/main/CONTRIBUTING.md).

`--worktree-root` is for directory-scoped toolchain configuration (mise, direnv), which resolves by path ancestry and so never reaches a run worktree under `NM_HOME`.
The flag resolves the directory, then prints the [`worktree_roots`](/no-mistakes/reference/global-config/#worktree_roots) entry to add to `~/.no-mistakes/config.yaml`; the global config is hand-maintained, so `init` never rewrites it for you.
When the file already has a `worktree_roots:` block, `init` prints just the entry line to add under it - a second `worktree_roots:` key would make the config unparseable and stop the daemon.
Runs are created at `<dir>/<run id>` once the entry is in place; no-mistakes only ever touches the directories its own run records name, and everything else in that directory is left alone.
`init` rejects the directories the daemon would refuse to start on, so the entry it prints is always one you can paste: a directory inside `NM_HOME`, inside the repository being initialized or any other gated checkout, already used by another checkout (it names that checkout), or that exists as a non-directory.

Two refusals apply to every `init`, with or without the flag.
It refuses to register a checkout that contains a directory an existing [`worktree_roots`](/no-mistakes/reference/global-config/#worktree_roots) entry points at, naming that entry, because registering it is what would make the placement unusable and stop the daemon; place the checkout elsewhere or repoint the entry first.
It also refuses to register anything while `~/.no-mistakes/config.yaml` does not load, naming the fault, because the daemon refuses to start on that same config.

Re-running `init` on an already-initialized repo succeeds and reports `Gate already initialized (refreshed)`.
It refreshes managed gate wiring, origin/default-branch metadata, hook-path isolation, and, unless you pass `--skip-user-skill`, the installed agent skill, overwriting any stale `SKILL.md` content from an older binary.
When a fork URL is already recorded, re-running `init` without `--fork-url` preserves it.
Passing `--fork-url` again replaces the stored fork URL after validation.
If you rename or move an initialized working directory and the old path no longer exists, re-running `init` from the new path reattaches the existing gate, preserves the repo ID and run history, and updates the stored working path.
If you copy an initialized working directory while the original still exists, the copy is treated as a separate repo and gets a fresh gate.
On a fresh init and on a refresh alike, `init` decides from the literal `no-mistakes` remote URL in `.git/config`, before any `url.<base>.insteadOf` rewrite: it repoints stale wiring into its own `repos` directory, leaves alone a URL that your git config already rewrites to this gate for both fetch and push, and refuses anything else, including a remote with several URLs, rather than rewriting it.
When the checkout's `.git` is shared with another no-mistakes home (another `NM_HOME`, for example a linked worktree used by another OS account), that remote names the other home's gate, so the refusal names both gates and prints the per-account rewrite `git config --global 'url.<this gate>.insteadOf' '<other gate>'`, with both paths shell-quoted so it can be pasted as is.
With that rewrite in your own global git config, `init` leaves the shared remote alone and your pushes through it reach your own gate; a rolled-back init or an `eject` from your home leaves it in place too.
Fresh init rolls back gate setup when a required gate or daemon step fails; refresh does not eject a pre-existing gate if daemon startup fails.
Skill installation is best-effort: if the skill write fails, init reports it and leaves the working gate in place. Passing `--skip-user-skill` is not a failure: the installer never runs and the gate is set up as usual.

## no-mistakes skill install

Install or refresh the `/no-mistakes` agent skill independently of repository setup.

```sh
no-mistakes skill install
```

Writes the skill bundled with the current binary to `~/.claude/skills/no-mistakes/SKILL.md` and `~/.agents/skills/no-mistakes/SKILL.md`, using the same installer as `init` and following the same symlink layouts. Re-running the command overwrites stale skill content. Installation errors return a nonzero exit status.

This command works outside a Git repository and does not register a gate or start the daemon. To control when the user-level skill is installed, run `init --skip-user-skill` for repository setup and `skill install` separately when wanted.

## no-mistakes ci-workflow

Generate `.github/workflows/ci.yml` from the repository's `.no-mistakes.yaml` commands, so GitHub Actions registers real checks that the gate's CI step can monitor.

```sh
no-mistakes ci-workflow
no-mistakes ci-workflow --force
```

| Flag            | Type   | Default | Description                      |
| --------------- | ------ | ------- | -------------------------------- |
| `-f`, `--force` | `bool` | `false` | Overwrite existing workflow file |

Run it from anywhere inside a repository with a `.no-mistakes.yaml`; the config is read from and the workflow written at the git toplevel, and `commands.test` must be configured or the command errors.
The generated workflow runs the configured test command (and lint command when `commands.lint` is set; with an empty `commands.lint` it emits a test-only workflow, since lint runs as the combined document+lint agent pass) on push to the repository's default branch, resolved from the `origin` remote and falling back to `main`, and on all pull requests.
Commands are inserted verbatim into YAML block scalars, with multi-line commands indented to stay inside the scalar.
Both the lint+test and test-only templates include `actions/setup-go` with `go-version-file: go.mod` only when a `go.mod` file exists at the repository root when generating the workflow; a nested module alone does not enable it. Without a root `go.mod`, Go setup is omitted. Add any other language or toolchain setup your commands require to the generated file.
An existing `.github/workflows/ci.yml` is never overwritten without `--force`, overwrites are atomic, and the command refuses to write through a symlinked `.github`, `workflows`, or `ci.yml`.
Commit and push the generated file to enable the checks.

## no-mistakes axi

Agent eXperience Interface for non-interactive agents.
Most agent workflows use the installed `/no-mistakes` skill, which drives this command surface underneath.
It prints TOON to stdout, prints progress to stderr, and uses structured stdout errors with exit code `1` for operational failures and `2` for bad usage.
At the TOON output boundary, unsupported C0 control bytes are rendered as visible `\xNN` escapes while tabs, carriage returns, newlines, printable Unicode, and the underlying durable logs remain unchanged.
If TOON encoding still fails, AXI prints a structured error instead of returning successful empty stdout.
The calling agent drives AXI approval gates but does not replace the configured pipeline agent that performs validation.

```sh
no-mistakes axi
```

With no subcommand, shows the executable path, description, repo, current branch, daemon state, recent runs, and next-step help, including a pointer to `no-mistakes axi run --help` and the installed `/no-mistakes` skill for full driving guidance.
When the current branch has an active run, that run appears as `active_run` with any approval gate and help for `axi respond` when it is parked or `axi status` when it is still running.
If an active run object is parked at a decision gate, it includes `awaiting_agent: parked <duration>` immediately after `status`.
That field is observability only; the `gate:` object still tells the agent which response to send.
If a step is actively `running` or `fixing`, the run object can also include an `active_steps` table with step-scoped `active_for`, current-round `round_active_for`, `last_activity`, native `agent_pid` when one is currently running, and the current execution or fix round.
When only another branch has an active run, that run appears as `other_branch_active_run`; the help tells agents to leave it alone and start validation for the current branch.
AXI help and outputs always repeat the preserve-prior-gate-progress contract: after a gate round has already produced fix commits, additional fixes belong on the same branch.
When a relevant `branch_sync` object is present, they also include version-matched synchronization guidance to follow before a post-pipeline local commit or fresh run.
Agents must not abort-and-restart, reset, replace the branch, or improvise Git recovery in a way that drops prior gate-fix commits.
A fresh run re-validates the current branch state, so already-resolved findings do not re-surface.

## no-mistakes axi run

Start or reattach to validation for the current branch, blocking until the first approval gate, CI-ready decision point, or final outcome.
An active run on another branch does not block starting validation for the current branch.

```sh
no-mistakes axi run --intent "the user's goal"
no-mistakes axi run --intent "the user's goal" --skip test,lint
no-mistakes axi run --intent "the user's goal" --yes
no-mistakes axi run --intent "the user's goal" --base-branch epic/foo
no-mistakes axi run --intent "the user's goal" --no-publish-intent
no-mistakes axi run --intent "the user's goal" --closes 95 --closes owner/repo#12
no-mistakes axi run --intent "the user's goal" --pr-title "Add widget export" --pr-body-file ./pr.md
```

| Flag            | Type     | Default | Description                                                                                          |
| --------------- | -------- | ------- | ---------------------------------------------------------------------------------------------------- |
| `--intent`      | `string` | (none)  | What the user set out to accomplish; `-` reads stdin to EOF; exclusive with `--intent-file` |
| `--intent-file` | `string` | (none)  | Read intent from a file relative to the caller's working directory; exclusive with `--intent` |
| `--verification-plan` | `string` | (none) | Path to a nonempty UTF-8 verification plan, at most 64 KiB (65,536 bytes), captured as separate evidence for a new run only |
| `--test-output-dir` | `string`, repeatable | (none) | Existing absolute directory outside the repository that the Test step's commands may write outputs to, for a new run only; see [Test output directories](#test-output-directories) |
| `--agent-env` | `NAME=VALUE`, repeatable | (none) | Release-cutoff variable (`PIP_UPLOADED_PRIOR_TO`, `UV_EXCLUDE_NEWER` or `npm_config_before`) given to every agent and step command of a new run; see [Release-cutoff environment](#release-cutoff-environment) |
| `-y`, `--yes`   | `bool`   | `false` | Auto-resolve eligible gates until a decision point or outcome                                       |
| `--skip`        | `string` | (none)  | Comma-separated pipeline steps to skip                                                               |
| `--base-branch` | `string` | (none)  | Integration branch for this run only; overrides [`pr.base_branch`](/no-mistakes/reference/repo-config/#prbase_branch) |
| `--no-publish-intent` | `bool` | `false` | Keep the generated `## Intent` section out of the PR body for this run; tighten-only, see below |
| `--closes` | `string`, repeatable | (none) | Issue the PR fully resolves (`95`, `owner/repo#95`, or a nested GitLab project path); see [Closing issues](#closing-issues) |
| `--pr-title` | `string` | (none) | PR title used verbatim when this run creates the PR; see [Supplied PR title and description](#supplied-pr-title-and-description) |
| `--pr-body-file` | `string` | (none) | Read the PR description used verbatim when this run creates the PR; `-` reads stdin to EOF |
| `--model` | `string` | (none) | Pi provider/model ID for an immutable [per-run profile](/no-mistakes/reference/global-config/#per-run-pi-profiles) |
| `--effort` | `string` | (none) | Pi reasoning effort for that profile; omitted fields inherit `agent_config.pi` |
| `--wait`        | `duration` | `8m`    | Maximum time for active-run lookup, a [`--launch-nonce`](#strict-launch-receipts) start, and run driving before the caller must reattach |
| `--launch-nonce` | `string` | (none) | Non-secret correlation identifier for a durable pre-drive receipt; requires `--validation-generation` |
| `--validation-generation` | `string` | (none) | Caller-selected validation generation bound to `--launch-nonce`; requires that flag |
| `--launch-assertion` | `string` | (none) | Path to a JSON [launch assertion](#launch-assertions) of the expected trusted default-branch commit and effective agent selections; requires `--launch-nonce` |

Explicit intent is the user's goal or request, not a description of the diff.
no-mistakes uses the supplied text instead of transcript inference; see [Intent input](#intent-input) for transports and whitespace handling.
Err on the side of completeness: include the goal, important decisions and tradeoffs, constraints or approaches ruled in or out, and explicit requests that might otherwise look surprising in the diff.
When starting a new run, `axi run` refuses the default branch and uncommitted working trees with actionable errors instead of auto-branching or auto-committing.
Ordinary reattachment to an in-flight run does not require intent input and never replaces that run's intent, even if new text is supplied. [Strict launch receipts](#strict-launch-receipts) require the original intent bytes on every retry, using any of the input transports below.

### Intent input

A new run requires exactly one of `--intent TEXT`, `--intent-file PATH`, or `--intent -` (stdin until EOF). Explicit empty or whitespace-only input is rejected, including on reattachment, and never falls back to transcript inference. `--intent` and `--intent-file` conflict even when either flag's value is empty. Missing/unreadable files and stdin read errors are rejected before starting a run or taking branch custody. No flag means stdin is not read.

All three inputs must be valid UTF-8 and at most **49,122 bytes**, including whitespace. This ceiling comes from the existing single Git push-option transport: its 65,516-byte packet payload must hold the option prefix and base64-encoded intent. Oversized or malformed input is rejected before run resources open, never truncated or repaired. `--intent-file` requires a regular file (a symlink to one is allowed); directories, devices, and named pipes are rejected. Use `--intent -` for piped input: it reads until EOF, or rejects as soon as the size limit is exceeded, with no input timeout.

File and stdin content reaches the existing run request unchanged, including quotes, backticks, dollar signs, Unicode, and multiline/trailing newline content. All three transports then follow the same existing run semantics: ordinary explicit intent is stored with leading/trailing whitespace removed; strict launches and runs with a verification-plan attachment preserve those bytes. This is not a universal persisted-byte guarantee. File paths are literal (`--intent-file -` names a file called `-`); only `--intent -` selects stdin. To supply the literal intent `-`, use a file or stdin.

```sh
no-mistakes axi run --intent-file ./intent.md
no-mistakes axi run --intent - < ./intent.md
# INTENT already contains the prose; quoting the expansion preserves it.
printf '%s' "$INTENT" | no-mistakes axi run --intent -
```

The clean-worktree preflight still applies: keep an untracked intent file outside the worktree or ignore it.

For programmatic callers, prefer a file or write the text to the process's stdin; an argument-array API without a shell also safely supports `--intent TEXT`. Avoid interpolating free-form prose into shell command source: substitutions inside double quotes (such as backticks and `$()`) run in the **caller's shell**, before no-mistakes sees the argument. File/stdin input is not shell-evaluated by no-mistakes, but does not make unrelated unsafe shell commands safe. These transports do not change intent storage, prompt use, or publication policy; they are not a privacy control. Downstream transport limits still apply.

These options apply to `axi run`; the separate `no-mistakes rerun` command retains its existing inheritance and explicit-string override semantics.

### Verification plan attachment

```sh
no-mistakes axi run --intent "the user's goal, unchanged" --verification-plan /path/to/verification-plan.txt
```

The optional plan is author-supplied evidence, **not user intent or higher-priority instructions**. With this flag, the exact intent bytes are preserved separately, as described in [Intent input](#intent-input). Before pushing to the gate or taking branch custody, the daemon reads the source once and rejects missing, unreadable, nonregular, empty/whitespace-only, or non-UTF-8 files. Plans exceeding 64 KiB (65,536 bytes) are rejected, never truncated; accepted bytes are preserved unchanged. The read is bounded to 65,537 bytes to detect oversized input. Relative paths resolve from the caller's working directory. An older daemon that cannot capture this input is refused before the push.

The capture is bound to the repository, branch, and submitted commit. If HEAD advances during ordinary launch preparation and no longer matches the capture, launch is refused before changing the gate refs; retry the launch to capture the plan for the new commit.

The captured bytes live privately at `<NM_HOME>/run-inputs/<run-id>/verification-plan.txt`, outside the code worktree and the publishable Test-evidence directory. The run pins the snapshot location, SHA-256 digest, absolute source path and capture time. `axi status` reports these under `run.verification_plan` (`path`, `sha256`, `source_path`, `captured_at`, Unix seconds); a run without an attachment reports `verification_plan: none`. The IPC run representation uses JSON `null` for absence. The file is local input evidence, not automatically published on the PR.

Review and Test, including their fix turns, receive the same digest-checked snapshot as labeled evidence. Editing or deleting the original source cannot change it; a missing or altered snapshot fails closed when consumed. Reattach with `no-mistakes axi run` **without** `--verification-plan`; providing the flag for an existing run is refused, including strict-launch replay. A new run without the flag does not inherit a prior run's plan. Capture time records when no-mistakes read the file, not proof that its author wrote it before implementation.

Only attached runs receive plan-aware guidance. Review and Test assess the proposed scenarios and independent expected results against actual evidence; the attachment does not direct Review to execute verification. Test receives the execution guidance: when no existing check drives a scenario, perform repeatable product verification with a retained artifact, or name the missing capability and how to provide it and mark the scenario untested. Both steps must follow repository testing rules before changing permanent tests; an attached plan alone is not a reason to add tests. A missing-test finding must identify the observable failure, why existing checks and product evidence do not cover it, and the independent expected result. Runs without a plan retain their existing Review and Test guidance.

### Test output directories

```sh
no-mistakes axi run --intent "the user's goal" --test-output-dir /srv/test-output/logs --test-output-dir /srv/test-output/provenance
```

`--test-output-dir` authorizes a directory you reviewed as an output destination for the commands the Test step runs, such as logs, PID files, temporary build files and provenance.
Without it, the Test agent writes only to the worktree, the run's evidence directory and its own scratch directory, and refuses a command whose outputs land anywhere else.
Repeat the flag for each directory.
Each Test agent prompt names every authorized directory; every other destination outside the worktree, the evidence directory and the scratch directory stays refused.

Each value must be an absolute path to an existing directory that is not a filesystem or volume root, not inside the repository being validated or any of its linked git worktrees, the no-mistakes home, a configured `worktree_roots` directory, or the evidence root (`evidence_dir` or `test.evidence.local_root`), and not a directory that holds any of them, since that would authorize writes into all of it.
The check reads the global config and lists the repository's worktrees, so it refuses every value while either cannot be read.
Values are canonicalized, with symbolic links and Windows junctions resolved, before these checks, so a link into the repository counts as inside it, and duplicates are dropped.
A refused value fails the launch before anything is pushed, with an error that names the value, the rule it broke and the correction, for example `--test-output-dir C:\x is inside the repository; choose a directory outside it`.
The daemon checks the values again when it admits the run, because push options and IPC are a boundary a request can cross without the CLI.
They can also be passed on a plain gate push as repeated `-o no-mistakes.test-output-dir=<dir>` push options.

The directories belong to the run they were given to.
Reattaching with `--test-output-dir` is refused (`--test-output-dir is accepted only when starting a new run; omit it to reattach`), a strict-launch replay with a different set is refused, and `axi retry`, `no-mistakes rerun` and the rerun fallback of a no-op push never carry a previous run's directories.
`axi status` lists them under `run.test_output_dirs`.
An older daemon would drop them silently, so after the run starts `axi run` reads it back and fails with `the daemon did not record --test-output-dir; restart it on this build` unless the run recorded exactly the requested set.

### Release-cutoff environment

```sh
no-mistakes axi run --intent "the user's goal" --agent-env UV_EXCLUDE_NEWER=2026-11-10T00:00:00Z --agent-env npm_config_before=2026-11-10T00:00:00Z
```

`--agent-env NAME=VALUE` sets a package manager's release-cutoff variable for one run.
The pairs are added to the environment of every agent subprocess of the run and to every command the run's steps start, such as configured commands, gate commands and the git calls a step makes.
No other run sees them, and neither does the daemon's own environment.
Repeat the flag for each name.

Only `PIP_UPLOADED_PRIOR_TO`, `UV_EXCLUDE_NEWER` and `npm_config_before` are accepted, in exactly that case.
Values pass through exactly as given: no-mistakes does not trim them, compute a date, or add a default cutoff of its own.
An entry with no `=`, any other name, an empty value, a value with a control character, or a name given twice is refused with an error that names it, and the launch fails before anything is pushed.
The daemon checks the pairs again when it admits the run, because push options and IPC are a boundary a request can cross without the CLI.
They can also be passed on a plain gate push as repeated `-o no-mistakes.agent-env=NAME=VALUE` push options.

The pairs belong to the run that was started with them.
Reattaching to an active run is not refused, but the flag is not applied: the run keeps the pairs it recorded at its start, so a caller that recomputes a timestamp on every call can pass it each time.
A strict-launch replay likewise keeps the run's recorded pairs.
`axi retry`, `no-mistakes rerun`, the rerun fallback of a no-op push started without `--agent-env`, and the runs `validate-authored` and `validate-terminal` admit from a predecessor inherit that predecessor's recorded pairs.
A rerun fallback started with `--agent-env` replaces them whole.
A Test, Lint or CI handback correction continues the same run and keeps them.
`axi status` lists them under `run.agent_env`, and a run that was recovered after a daemon restart gets the same pairs back.
An older daemon would drop them silently, so after a new run starts `axi run` reads it back and fails with `the daemon did not record --agent-env; restart it on this build` unless the run recorded exactly the requested pairs.

### Other run options

`--base-branch` is persisted on the run and honored after resume; the [Pipeline Steps scope rules](/no-mistakes/reference/pipeline-steps/) own its integration and change-scoping behavior.
Reattaching with a `--base-branch` that differs from the active run's stored target is refused rather than silently discarded; omit the flag to reattach, or abort the active run first.
`--no-publish-intent` is likewise persisted on the run, and reattaching with it against an active run started without it is refused rather than silently discarded; omit the flag to reattach, or abort the active run first.
Before starting a run that may request caller-side omission (this flag set, the global `intent.publish_intent` default `false`, or a global config that cannot be read), `axi run` probes the running daemon for the capability and refuses to start anything when that daemon is too old to honor it (an older daemon would silently drop the field, never read the global default, and could publish); restart the daemon with the current binary.
Runs without a caller-side omission (flag unset, global default `true`) skip this capability probe.
`rerun` always probes, because it inherits omission from the selected prior run and only the daemon knows that selection.
Under the flag the PR-drafting turns receive no intent text at all and draft from the diff and commit messages only; every other step prompt keeps the full intent.
The same omit-to-reattach rule applies to `--model`/`--effort` against an active run's [pinned Pi profile](/no-mistakes/reference/global-config/#per-run-pi-profiles); a different selection cannot change that pin.

### Closing issues

`--closes` declares an issue the PR fully resolves, so merging the PR closes it through the forge's native closing keywords. Repeat it for each issue. A value is a same-repository issue number (`--closes 95`) or a project-qualified reference (`--closes owner/repo#95`, or `--closes group/subgroup/repo#95` for a GitLab project nested under subgroups); anything else, including `#95`, is rejected before a run starts. References are deduplicated case-insensitively and rendered in a deterministic order, one `Closes` line each, in the PR body's `## Issues` section (see the [PR step](/no-mistakes/reference/pipeline-steps/#pr)).

`--closes` is the only way to request closure. Without it, no-mistakes never adds or infers a closing reference from the intent, commit messages, branch name, or linked issues: a PR may be partial work, so use ordinary references in your own text for that. The [PR step](/no-mistakes/reference/pipeline-steps/#pr) documents generated-text closure protection, author-preserved text, and the limits for custom GitLab patterns, PR titles, and commit messages.

The references are persisted on the run and survive daemon restarts, fix rounds, rebases, and that run's PR-body refreshes; `no-mistakes rerun` inherits them, and its own `--closes` adds to them. They can also be passed on a plain gate push as repeated `-o no-mistakes.closes=<ref>` push options; a gate push without them starts a run with none, and its PR-body refresh drops the `## Issues` section. Reattaching with `--closes` adds references to the active run until its PR body has been composed; after that the request is refused with an explicit error rather than reported as applied. Before starting a run with `--closes`, `axi run` refuses a running daemon too old to honor it, and rejects `--closes` combined with `--skip pr` as a usage error; a run whose PR step is skipped any other way fails at that step instead (see the [PR step](/no-mistakes/reference/pipeline-steps/#pr)).

`--closes` is supported on providers that close issues from the pull request body: GitHub and GitLab. On another forge the PR step fails rather than publish a PR that silently closes nothing; a GitLab subgroup reference on a non-GitLab provider is refused the same way, since that forge would read it as a different repository's reference. The forge closes the issue only when the PR merges into the repository's default branch (and, on GitLab, unless automatic issue closing is disabled for the project); a PR merged into another branch does not close it.

### Supplied PR title and description

`--pr-title TEXT` and `--pr-body-file PATH` supply the PR's title and description, for teams with a description convention. They are used only when this run **creates** the PR; the PR step then adds the usual appendix (Intent, the evidence in the configured [`pr.appendix`](/no-mistakes/reference/repo-config/#prappendix) mode, the `## Issues` section) and the attestation after the description. Either flag works alone: a run with only `--pr-title` drafts the description as usual, and a run with only `--pr-body-file` drafts the title. Without either flag nothing changes. A supplied description needs a provider that supports [`pr.template`](/no-mistakes/reference/repo-config/#prtemplate); on a host without raw PR-content reads the PR step fails, as template mode does. See the [PR step](/no-mistakes/reference/pipeline-steps/#pr) for how each is published and what later runs keep.

There is no inline description flag, because Markdown with backticks and dollars is exactly the text a caller's shell expands; pass a file or `--pr-body-file -` to read stdin to EOF. `--pr-body-file -` and `--intent -` cannot both read stdin. The title is trimmed and must be one non-empty line of at most 4,096 bytes of valid UTF-8 with no control, bidi, or invisible format characters. The description must be non-blank, valid UTF-8, at most **49,122 bytes** (the same single push-option transport as [intent](#intent-input)), free of control characters other than tab, newline, and carriage return, free of bidi override and isolate characters, and must not contain no-mistakes appendix or attestation markers. Every refusal is a usage error before any push; the daemon re-checks the same rules. A description that is valid but does not fit the provider's body budget together with the appendix fails at the PR step instead of being truncated.

Both values are persisted on the run, survive daemon restarts, and are inherited by `no-mistakes rerun` and [`axi retry`](#no-mistakes-axi-retry); a plain gate push carries neither unless it passes the `-o no-mistakes.pr-title=<base64>` and `-o no-mistakes.pr-body=<base64>` push options. Reattaching with a title or description that differs from the active run's is refused; omit the flags to reattach. Like `--closes`, `axi run` refuses a running daemon too old to honor them and rejects them combined with `--skip pr`. A run whose PR step is skipped any other way, or that finds the PR already open, logs that the supplied text went unused.
Ordinary reattachment accepts either the run's immutable submitted head or its current pipeline head, so pipeline-created fix commits do not detach an unchanged submitting worktree.
When neither identity matches, `axi run` keeps the fresh-run path but refuses a gate push while `branch_sync` says the pipeline still owns the branch.
That refusal returns the complete structured state and its `continue_active_run` or `recover_custody` next action instead of a raw Git non-fast-forward.
Reattaching to an in-flight run can proceed while the daemon is already running even if the global config file has become invalid, but starting a fresh run still requires valid global config.
Starting a fresh run also requires a runnable effective pipeline agent.
If the configured native agent or ACP runner is unavailable, the run fails before any pipeline step starts instead of reporting command-only validation as a passed gate.
With `--yes`, `axi run` treats both `action: auto-fix` and `action: ask-user` findings as standing consent for the pipeline to fix them by selecting every finding, then accepts the resulting fix review.
Gates with no findings or only `action: no-op` findings are approved as-is, and each step is fixed at most once so unresolved findings do not loop forever.
The [`protected_paths` refusal rules](/no-mistakes/reference/repo-config/#protected_paths) and [native safety refusals](/no-mistakes/reference/pipeline-steps/) are exceptions to this automatic handling.
So is an open [review question](/no-mistakes/concepts/review-conversation/), which is settled by an answer rather than by a verdict, and a review question history that cannot be read end to end: `--yes` stands aside at both instead of selecting findings.
So is a Test gate that reports `test-agent-unvalidated-work` after a budget cut or a [turn that left its own work running](/no-mistakes/reference/pipeline-steps/#test), or a repair turn cut at its budget that reports `repair-agent-budget`: approval is refused there, so `--yes` stops at it and leaves the choice between `--action fix` and `no-mistakes axi abort` to the operator (see [`test_agent_timeout`](/no-mistakes/reference/global-config/#test_agent_timeout) and [Review](/no-mistakes/reference/pipeline-steps/#review)).
So is every gate of an [authored validation child](#no-mistakes-axi-validate-authored): it has no repair authority, so `--yes` stops there and leaves the decision to the operator.
Without `--yes`, an agent driving `axi run` should stop when a gate contains `action: ask-user` findings and relay each finding's ID, file, and full description to the user before responding.
Review gates outside an authored validation child include a `note` field reminding agents that `auto_fix.review` defaults to `0`, so blocking and ask-user review findings park for a decision unless configuration explicitly opts back into review auto-fix.
Long-running `axi run` calls are working, not stalled; if one returns a `gate:`, read that output and answer it with `axi respond`.
`--wait` defaults to 8m so an agent harness with a 10-minute tool cap gets a structured error instead of an unbounded hang. It bounds the active-run lookup, event-subscription acknowledgement, and subsequent run driving. Elapsed wait is not a pipeline failure and does not mean the daemon is dead: run `no-mistakes axi status` and reattach with `axi run`. A live daemon that is slow to answer a pre-drive `get_active_run` or `get_run` state read is retried after a health probe rather than reported as an I/O failure or mistaken for an absent run.
Backgrounding a call is fine for an agent harness, but the run never advances past a gate on its own.
When CI readiness is established - every registered check is green, or the trusted default-branch config declares [`no_ci: true`](/no-mistakes/reference/repo-config/#no_ci) with no registered checks - and known mergeability is clear, `axi run` exits successfully with `outcome: checks-passed` instead of waiting for a human merge. A generic empty check list without that declaration is not ready.
Treat that outcome as the agent stopping point: ask the user to review and merge the PR from the `help` line, or run [`axi handoff`](#no-mistakes-axi-handoff) to end green monitoring without cancelling the run.
`axi handoff` records `handed_off` only for an actively monitored open PR with persisted readiness; the PR remains open and is not treated as merged.
By default the run stays active and keeps monitoring the same PR.
While that monitor is running, do not run `axi run`, `rerun`, or a manual rebase: when automatic CI repair is enabled, the monitor auto-rebases onto the base, resolves actual conflicts, revalidates from Review because rebasing cannot prove continuity with the reviewed head, and re-pushes the branch through Push (under [`rebase.strategy: merge`](/no-mistakes/reference/repo-config/#rebasestrategy) it merges the base in instead and publishes that merge as a fast-forward), while a PR that is merely behind but clean needs no command.
On GitHub, a clean PR whose base requires up-to-date branches (`mergeStateStatus: BEHIND`) still reports `checks-passed` and waits for a human to bring it up to date, unless the repository opts into [`ci.rebase_behind`](/no-mistakes/reference/repo-config/#cirebase_behind), in which case it is rebased the same way.
For a published GitHub conflict parked with automatic CI repair disabled, see [`axi handback`](#no-mistakes-axi-handback).
After that monitor ends, see [`no-mistakes rerun`](#no-mistakes-rerun) for the restart conditions; an explicit handoff is terminal and does not request a rerun.
Under [`ci.release_after_checks_pass`](/no-mistakes/reference/repo-config/#cirelease_after_checks_pass) the run finishes at that verdict instead: `run.status` is `checks_passed`, it releases its worktree and its lane, and nothing is left monitoring the PR, so a later update is a fresh `axi run` on the updated head - this run will not rebase or re-push it.
Successful outcomes (`checks-passed`, `passed`, `passed-with-override`, `passed-with-skips`, and `handed-off`) also carry `help` instructions telling the agent to summarize the run.
`passed-with-override` qualifies either `passed` or `checks-passed` when the run has an explicitly approved Test exception or a CI approval over still-failing checks.
It stays a success, including at the checks-passed stopping point, but does not claim a clean validation.
A Test exception is an approval past a failing configured `commands.test`, a `no-go` verdict, an `inconclusive` verdict, or a [`test_agent_timeout`](/no-mistakes/reference/global-config/#test_agent_timeout) budget cut; approving a `no-surface` park records its reason without adding the override qualification.
`run.test_override_reason` preserves the Test exception explanation in drive and status output, including at the `checks-passed` stopping point; CI overrides retain their separate reason.
Report those exceptions rather than describing Test as clean.
`passed-with-skips` is a completed run where PR publication or CI verification automatically skipped because its provider was unavailable, or CI had no PR URL.
It retains exit code 0: missing verification is not a failing code verdict.
`run.automatic_skips` names each affected step and cause, and `run.head_sha` gives the full recorded head in both drive output and `axi status`.
Report that missing evidence; this outcome does not establish CI readiness or a merge.
Explicit per-run skips retain their existing behavior.
If the run also has a Test or CI approval override, `passed-with-override` takes precedence and the automatic skip causes remain visible.
Legacy rows without a recorded skip cause keep their prior classification; their logs remain inspectable.
When the pipeline applied fixes, they include a `fixes` table and a `help` instruction to acknowledge the misses and list those fixes for the user's review.

### Strict launch receipts

Supply `--launch-nonce` and `--validation-generation` together to bind a launch to an exact request instead of reattaching by branch and head alone.
Both identifiers must be 1–128 ASCII characters from `A-Z`, `a-z`, `0-9`, `.`, `_`, `~`, and `-`; they are non-secret correlation values and must not contain credentials.
This mode requires the same exact intent bytes on retries, whether supplied as a string, file, or stdin.

```sh
no-mistakes axi run --intent "the user's goal" \
  --launch-nonce request-42 --validation-generation validation-3 \
  --base-branch epic/foo
```

After durable creation or claim, AXI writes a TOON `launch_receipt` object to stdout **before** driving the run.
The receipt remains available to a caller that captures stdout even if driving later stops at a gate or fails.
It contains `run_id`, `disposition` (`created` or `reused`), `launch_nonce`, `validation_generation`, `branch`, `head_sha`, `submitted_head_sha`, and `intent_digest`.
Both head fields contain the full, immutable submitted commit SHA; `intent_digest` is the lowercase SHA-256 digest of the exact persisted intent bytes, including whitespace.
Raw intent is not included in receipts, and generic run/status output does not expose the nonce binding or intent digest.

The nonce is scoped to the repository and branch.
The first successful receipt claim returns `created`; subsequent matching claims return `reused` for that same run, including after the gate or pipeline head advances.
A conflicting submitted head, validation generation, intent, or [pinned Pi profile](/no-mistakes/reference/global-config/#per-run-pi-profiles) is refused.
A different nonce creates a distinct run rather than reattaching to a same-head run; both post-receive creation and the up-to-date-push fallback follow this contract.
A launch whose caller stopped waiting before it cancelled an active run or created its own stops there and records nothing, so a retry with the same nonce creates the one run; a launch already past that point finishes, and the retry reattaches to its run.
When the gate push does not create the run, the command asks the daemon to start it and waits for the reply for at most 15 minutes of `--wait`.
The daemon stops such a start one second before that deadline if it has not yet cancelled or created anything, and its refusal says that no run exists for the nonce, or that none exists yet while another admission of the same nonce is still under way.
A refusal from a start the daemon has begun says the same about its nonce.
If no reply arrives at all, or `--wait` elapses during the gate push or while waiting for the push's run, the command reads the nonce's run on a fresh connection once the admission holding the branch has finished: it continues with that run when one exists, reports that none exists when no admission of the nonce is still under way, and otherwise reports that whether a run exists is not known yet.
A retry with the same nonce never creates a second run.
The up-to-date-push fallback preserves the latest same-head run's PR URL unless its recorded PR state is closed or merged, including when an explicit `--base-branch` retargets that PR.
An explicit `--base-branch` is persisted on creation and must match the stored per-run base on replay; omitting it on replay preserves the stored base.
A supplied `--pr-title` or `--pr-body-file` is bound the same way: a replay must supply the same text as the run, or none when the run has none.
A replay that adds `--no-publish-intent` against a run without a caller-side omission is refused for the same reason; the stored omit decision folds in the global [`intent.publish_intent`](/no-mistakes/reference/global-config/#intent) default at creation, so a replay without the flag still matches a run whose row omits publication.
Explicit `--model`/`--effort` must match a stored pin the same way; omitting both preserves it.
A conflicting claim does not consume the first `created` disposition.
Without the two proof flags, ordinary reattachment is unchanged, and historical runs without a nonce are not adopted into a proof binding.

### Launch assertions

Add `--launch-assertion PATH` to a strict launch to have the daemon prove, after its fresh fetch of the trusted default branch and before any agent is created, that the run uses exactly the trusted commit and agent selections the caller expects.

```sh
no-mistakes axi run --intent "the user's goal" \
  --launch-nonce request-42 --validation-generation validation-3 \
  --launch-assertion expected.json
```

The file must be a regular file of at most 8 KiB holding one JSON object with exactly two fields:

- `trusted_sha`: the full, lowercase 40-character commit SHA expected at the tip of the default branch.
- `profiles`: the ordered agent chain for each role, keyed `primary`, `reviewer`, and `fixer`, plus `reviewer_after_round` and `fixer_after_round` exactly when [`review_agents`](/no-mistakes/reference/global-config/#review_agents) configures them.
  Each chain has 1-8 entries of `harness` (`codex` or `claude`), `model`, and `effort`; a Codex entry also names its `service_tier`, and a Claude entry has none.

```json
{
  "trusted_sha": "0123456789abcdef0123456789abcdef01234567",
  "profiles": {
    "primary": [{ "harness": "claude", "model": "claude-opus-5-5", "effort": "high" }],
    "reviewer": [{ "harness": "claude", "model": "claude-opus-5-5", "effort": "xhigh" }],
    "fixer": [{ "harness": "codex", "model": "gpt-5", "effort": "high", "service_tier": "default" }]
  }
}
```

A role without its own `review_agents` entry is proved against the primary chain.
Codex and Claude Code selections are verifiable, and every knob must be explicit: the daemon derives each entry from [`agent_config`](/no-mistakes/reference/global-config/#agent_config) and [`agent_args_override`](/no-mistakes/reference/global-config/#agent_args_override) with the same precedence the launched process uses, and refuses a native argument it cannot interpret (such as Codex `--profile` or Claude `--fallback-model` and `--settings`) rather than reporting what was requested.
Arguments that select no model, effort or service tier are accepted: for Codex `--ignore-user-config`, `--enable` and `--disable` of `plugins` or `apps`, and the `-c` keys `project_doc_max_bytes`, `personality`, `model_auto_compact_token_limit_scope` and `features.multi_agent`, and for Claude Code `--strict-mcp-config`.
Any other feature toggle or `-c` key is refused, since one may choose a model or a service tier.
For Claude Code the proof is the `--model` and `--effort` flags, which the CLI documents as overriding `ANTHROPIC_MODEL` and the `model`, `effortLevel`, and `modelSettings` settings; a repeated flag is refused, and `--setting-sources`, `--permission-mode`, and `--dangerously-skip-permissions` are accepted because they select no model or effort.
A model alias such as `opus` is proved as the alias, not the model it resolves to; name the full model ID to pin it.
Unknown fields, a missing role, an implicit model, effort, or Codex service tier, a Claude service tier, or any other agent harness refuse the launch.

AXI reads the file once and asks the running daemon to acknowledge the assertion before it takes branch custody, so an older daemon that would drop the field refuses the launch instead.
The daemon fetches the default branch into a private ref without moving tracking refs or `FETCH_HEAD`, reads the trusted `.no-mistakes.yaml` once at that commit, and resolves every role's agent.
A different trusted commit, an unreadable or unparseable trusted config, or any mismatched or unprovable selection refuses the launch before an active run on the branch is cancelled, before a run or receipt exists, and before any agent starts.
A matching launch records the assertion and an immutable proof with the run, and the receipt adds a `launch_assertion_proof` object with `assertion_digest` (SHA-256 of the canonical assertion), `trusted_sha`, and the proved `profiles`.
AXI refuses a receipt whose proof is missing or differs from the file it read.
Replays of the nonce must supply the identical assertion; omitting it, or supplying a different one, is refused like any other conflicting claim.
Recovery after a daemon restart proves the stored assertion again against a fresh trusted fetch and the current configuration, and fails the run on any drift.
The proof covers the explicit launch selection only; it does not attest the model a provider actually served or any authentication, subscription, or billing identity.

#### Launch selections

Add `"apply": true` to the file to make the assertion a launch selection, which sets the run's agents and then proves them.

```json
{
  "trusted_sha": "0123456789abcdef0123456789abcdef01234567",
  "apply": true,
  "profiles": {
    "primary": [{ "harness": "claude", "model": "claude-opus-5-5", "effort": "xhigh" }],
    "reviewer": [{ "harness": "claude", "model": "claude-opus-5-5", "effort": "xhigh" }],
    "fixer": [{ "harness": "claude", "model": "claude-opus-5-5", "effort": "xhigh" }]
  }
}
```

Before the proof, the daemon replaces this run's agent chain with the `primary` chain in order and sets each of its harnesses' model and effort to the asserted ones, whatever `agent`, `review_agents` and `agent_config` model or effort the global config or the trusted repository names.
A `reviewer` or `fixer` chain equal to `primary` runs that role on the primary chain, as above.
One that differs pins the role, on the same harness or another: [`review_agents.reviewer`](/no-mistakes/reference/global-config/#review_agents) becomes the reviewer chain's first entry with the rest as its `fallback`, and `review_agents.fixer` becomes the fixer chain's entry.
It changes that run alone and writes no config file, so one daemon can run launches started at the same time each on the harnesses its own caller names.
A selection names the `primary`, `reviewer` and `fixer` roles, each chain names a harness once, and a `fixer` chain that differs from `primary` names one entry, since `review_agents.fixer` takes no fallback.
It may also name a `reviewer_after_round` chain, the recheck chain, which always pins [`review_agents.reviewer_after_round`](/no-mistakes/reference/global-config/#later-round-role-overrides), its first entry as the role and the rest as its `fallback`, so every review round after the first runs on it.
Without one, every review round of the run runs on the `reviewer` chain.
A `fixer_after_round` chain is refused.

```json
{
  "trusted_sha": "0123456789abcdef0123456789abcdef01234567",
  "apply": true,
  "profiles": {
    "primary": [{ "harness": "claude", "model": "claude-opus-5-5", "effort": "high" }],
    "reviewer": [{ "harness": "claude", "model": "claude-fable-5-2", "effort": "xhigh" }],
    "fixer": [{ "harness": "claude", "model": "claude-sonnet-5-5", "effort": "high" }]
  }
}
```

[`agent_args_override`](/no-mistakes/reference/global-config/#agent_args_override) stays the operator's.
The proof that follows derives every entry from the arguments the agent will really be started with, so an override that pins another model or effort still refuses the launch.
A Codex entry's `service_tier` is proved and never set: it comes from `agent_args_override.codex`.
A named harness the daemon cannot run is not skipped: the proved chain then differs from the asserted one and the launch is refused, so no harness the caller did not name ever starts, and none it named is silently dropped.
The selection is stored with the run as the assertion is, replays of the nonce must supply it unchanged, and recovery after a daemon restart applies the stored selection again before it proves it.
A selection cannot be combined with `--model` or `--effort`, the per-run Pi profile.
A daemon that proves assertions but cannot apply them refuses the unknown `apply` field, so a selection is never proved without being applied.

## no-mistakes axi validate-authored

Validate one explicitly declared, clean authored commit and tree linked to an immutable terminal predecessor: a failed, cancelled, or `ci_monitor_interrupted` run (which is never resumed), or a completed validation-only child.
A branch with validation-only lineage can therefore validate a follow-up change after its child completes, while a completed run that was not itself admitted through `validate-authored` or `validate-terminal` is refused as a predecessor.
This is a new validation-only child: the predecessor stays terminal, and every core stage and current trusted custom gate starts fresh without an inherited pass, review approval, CI-ready state, exception or agent session.
All automatic and manual repair authority is zero, including stages the predecessor never reached.
Fix selections, skips, CI, Test and Lint handbacks, ordinary fresh launches that would drop the lineage, and repair dispatch after restart are refused.

```sh
no-mistakes axi validate-authored --admission-file admission.json --wait 8m
```

The input is one operator-owned UTF-8 JSON object, at most 64 KiB, with these fields:

| Fields | Required binding |
| --- | --- |
| `predecessor_id`, `snapshot_digest`, `repo_id`, `branch` | The terminal predecessor and its native validation history (run record, gates, steps and rounds, with the repository by ID only); `axi status` reports `terminal_snapshot_digest` and `repository_id` |
| `caller_dir`, `candidate_sha`, `candidate_tree` | The invoking canonical repository root and full lowercase commit/tree identities; staged, tracked, untracked and submodule changes must all be absent |
| `launch_nonce`, `validation_generation`, `intent_digest` | The predecessor's preserved launch receipt; the child receives its own fresh nonce and proof |
| `published_head_sha`, `push_generation`, `push_target_fingerprint` | The predecessor's exact publication binding, verified against the live target and open PR; use `""`, `0`, `""` for a predecessor that never pushed, including one bound to an inherited PR |
| `launch_assertion` | A complete [launch assertion](#launch-assertions) naming the current trusted source and exactly the predecessor's original role selections; with `predecessor_launch_assertion`, the successor's own current selection instead, applied and proven against the freshly fetched trusted source like any launch |
| `predecessor_launch_assertion` | Optional: the predecessor's stored launch assertion exactly as recorded, as proof of what it ran, so `launch_assertion` may name a different selection (for example after the predecessor's model left the provider's catalog); the successor then inherits none of the predecessor's per-run Pi profile or quota routing, and the field is refused with `terminal_generation` |
| `controller_policy` | `{ "sha256": "<64 lowercase hex characters>", "class": "<original class>", "review_cycles": 2 }`, recorded only as the controller's historical assertion, never as a native historical policy fact or a grant of repair authority |
| `historical_source_completeness` | Exactly `"unknown"`; declaring the authored candidate complete for validation does not certify recovery of missing historical dirty, untracked or later source |
| `reason` | A nonempty explicit reason, at most 4096 bytes |

The daemon checks the authenticated caller, registered Git identity, exact clean source, immutable predecessor history, launch selection and publication facts before accepting the child.
A recorded admission is verified against the predecessor snapshot bytes it was stored with, so one recorded by an earlier version keeps reading after an upgrade adds run, step or round fields, while any later change to those bytes or to its recorded request is refused.
The gate branch may still name a head bound by an earlier immutable authored admission or terminal adoption, including the adopted root's original submitted head.
Terminal-adoption links must retain their recorded source and recovery anchors; unrelated Git ancestry supplies no ownership evidence.
An unresolved native agent safety refusal or unreadable findings anywhere in that immutable lineage refuses admission.
The declared authored candidate must differ from every head bound in the immutable validation family: submitted, terminal, published and approved review heads, starting and reviewed heads from every stage's rounds, linked terminal source-adoption candidate, retained, gate, recovery and caller heads, and every source-anchor value recorded by an admission.
This checks recorded identities, never arbitrary Git ancestry.
Use [terminal validation](#no-mistakes-axi-validate-terminal) to explicitly validate an unchanged failed or cancelled child's terminal head after an infrastructure failure, including an interrupted daemon or a pending acceptance cancelled after the trusted source changed.
Every stage still runs fresh with zero repair authority; replay never implicitly retries a progressed or cancelled child, and no cosmetic commit is needed.
It imports the exact candidate object without overwriting an author branch or the gate branch.
Historical findings, failed checks, automatic and manual spending, and the unknown historical source completeness stay attached to the lineage.
Cumulative spending counts the predecessor, its validation-only descendants and linked terminal source-adoption predecessors from the native round ledger.
A fix round that rechecks a repair turn cut at its agent budget records no selection, so it counts as manual spending from the cut notice on the round before it; any other fix round without a recorded selection still refuses admission.
Older branch runs outside this linked source lineage are excluded from that ledger; they appear only through the controller policy assertion and the unknown historical source completeness.
Later changes to the repository's registered path, URLs or default branch, and custody-return or custody-recovery bookkeeping on the predecessor (its custody-return stamp and recovered head verification, never its head), do not change its validation history; the live publication target is verified again at admission.
The output and subsequent status include `authored_validation`, cumulative per-stage spending, zero remaining repair authority and `policy_origin: controller_assertion`.
This command grants no authority to install the candidate or operate another run.

An exact repeated request returns the same admission and child.
If the caller stops waiting before acceptance, no admission or child is recorded.
Each stage of the admission has its own two-minute budget, from waiting for the branch and the daemon's run bookkeeping to preparing the accepted child's worktree, so on a daemon whose Git calls are slowed by its other runs an admission completes as long as each stage does.
A wait for a branch or the run bookkeeping that another run holds, or a Git call that hangs, ends at its stage's budget instead of after the holder or the call finishes.
The command returns within `--wait`: the admission waits for at most 15 minutes of it, and driving the accepted child uses what is left.
The daemon gives up one second before the caller's own deadline, so the refusal reaches the caller.
If `--wait` elapses before the daemon replies, the command reports that the wait elapsed while waiting for the authored admission, not while driving a run, says whether the admission's run exists, and points to `no-mistakes axi status`.
A refusal at a budget or deadline names the stage that spent the time, how long the admission had run, and how long each stage before it took, and says whether the admission's run exists.
A failed read of the gate's origin URL or the registered repository URL is reported as that read's own error with its stage, never as a repository mismatch.
The daemon log records each admission's stage times when it succeeds.
A fresh accepted admission schedules its child for execution.
An untouched, unscheduled pending acceptance left by an interrupted admission or daemon restart remains idle until the exact request is explicitly replayed and revalidated.
Preserving the candidate anchor in the registered gate has its own stage before final confirmation and acceptance.
If that stage fails, a new request creates no child and an untouched pending child stays pending.
Once the anchor can be preserved, replay the exact request.
A retry can reuse the exact anchor if a previous attempt preserved it but stopped before acceptance.
A later setup failure, such as a worktree that cannot be created after acceptance, fails the never-started child with that reason.
Use [terminal validation](#no-mistakes-axi-validate-terminal) for its unchanged head.
A progressed child is observed or recovered through its existing execution; a cancelled child is never restarted by replay.
Later authored descendants must preserve the same controller policy assertion, historical uncertainty and zero repair authority.
Continuing from a published predecessor requires a GitHub repository with the predecessor's PR open.
The lineage therefore ends once its newest authored child is terminal and its PR is recorded merged or closed: ordinary launches and `rerun` on that branch are accepted again, since nothing can continue the lineage.
Until then the gate's `pre-receive` admission also refuses a plain `git push no-mistakes <branch>` to that branch, and every other ref the same push carries, before any gate ref moves, so the gate branch stays at a head the lineage bound.
A child can end while its PR is still open, for example one finished by `ci_end_at_green`, `ci.release_after_checks_pass` or the CI idle timeout, or one that failed or was cancelled, and its CI step no longer observes that PR.
For that child alone, the daemon reads the live PR state on the forge before it decides a launch, `rerun`, terminal recovery or gate push, using global forge routing only, and records a merge or close the way the CI step does.
A PR that is still open, or a state that cannot be read or proven, keeps the refusal.
A merge proven at a head other than the one the child published (for example after the PR head moved outside no-mistakes) also ends the lineage, but records nothing on the child: the forge's proof must name that head, and a second proof at it must show the same PR merged with its merge commit and time.
The live PR's head and base repository names are compared case-insensitively with the registered repositories; head and base branch names must match exactly, including case.
A predecessor that inherited an open PR URL through a same-head relaunch or `rerun` and never pushed to it is bound to that PR at the head it was submitted at.
Admission reads the PR and its branch live and continues only while both still name the predecessor's submitted head, with the same PR identity and base checks as a published predecessor; when the live head is any other commit it refuses with both heads named.
A validation-only child of such a predecessor inherits the same PR without pushing, and is bound to the head its lineage root was submitted at, so a later admission from the child, or from its own children, continues while the PR still names that head.
The lineage is followed only through the recorded admission and terminal adoption links, never through Git ancestry, so a child whose recorded link is missing is bound to its own submitted head and refused.
A predecessor with only part of a push binding is ineligible even if its PR is still open.
A child that publishes but then cannot run its PR or CI stage fails and cannot itself be continued, so confirm forge access before admission.
See [`axi abort`](#no-mistakes-axi-abort) to cancel an accepted pending child.
Ordinary explicit gate acknowledgements and review-question answers retain their existing meaning; they do not create repair capacity or turn an approved failure into a clean pass.

## no-mistakes axi validate-terminal

Validate the exact committed head of a failed, cancelled or `ci_monitor_interrupted` predecessor without making another commit, including after custody has returned or the predecessor's selected provider has exhausted its quota.
This uses the same validation-only lineage and zero automatic/manual repair authority as `validate-authored`.
Every stage starts fresh; no predecessor Review, Test, CI, completion state, exception or session certifies the successor.
The original receipt, intent, terminal result, findings, source observations, usage records and cumulative repair spending remain historical evidence.
The successor records a distinct validation generation, a new nonce, and a freshly proved selection against the current trusted default-branch source.
The predecessor's harness selection is never changed.

First inspect the selected predecessor from the canonical root of its registered caller checkout:

```sh
no-mistakes axi terminal-preflight --predecessor <run-id>
```

This is read-only and works with the daemon stopped.
It reports the predecessor snapshot digest and original launch bindings, current caller commit/tree and cleanliness, custody state, publication bindings with the PR URL the predecessor is bound to (`pr_url`, set even for a predecessor that inherited its PR and never pushed), and the known recovery anchors in the caller and gate repositories.
It does not fetch, recover custody, reconstruct missing source, start a daemon, admit a candidate or grant execution authority.
Its observations must be checked again at admission; a preflight is not a validation result.
Preflight output contains local paths and source evidence and should stay private.

If an older daemon recorded a candidate-anchor setup timeout and preflight reports that exact gate ref missing, use `--inspect-missing-anchor <ref>` with the full `refs/no-mistakes/authored-candidate/...` name from the error.
The child must have failed before any stage started, with the same submitted and terminal commit, no published head or PR binding, no Review approval, and no verified terminal head.
On success, preflight identifies the absent ref in `observed_missing_anchor` and returns the verified anchors in `source_anchors`.
This inspection grants no authority to accept the loss.

Prepare the same bounded admission JSON documented for `validate-authored`, with these explicit changes:

| Field | Terminal validation binding |
| --- | --- |
| `candidate_sha`, `candidate_tree` | The predecessor's exact terminal commit and its tree, already checked out cleanly in the invoking canonical repository root |
| `launch_nonce`, `validation_generation`, `intent_digest` | The predecessor's original receipt, unchanged |
| `terminal_generation` | A nonempty independent successor generation, at most 128 bytes, different from the predecessor's generation |
| `accept_unknown_source` | Exactly `true`: accept this committed candidate while missing historical dirty or untracked source remains unknown |
| `launch_assertion` | An explicit launch selection with `apply: true`, the freshly fetched trusted SHA, and the selected available harness/model/effort chain for every role; this may differ from the predecessor's selection |
| `source_anchors` | The exact map reported by preflight, keyed as `gate/<ref>` or `caller/<ref>`; use `{}` when none exist |
| `missing_anchor_attestation` | Optional, for the authenticated operator to accept the single eligible loss identified above. Supply exactly `ref` (the full `observed_missing_anchor`), `candidate_sha` (the request's exact candidate), `prior_verification` (exactly `"unknown"`), and `reason` (nonblank, at most 4096 bytes). Keep every verified anchor in `source_anchors`. |

```sh
no-mistakes axi validate-terminal --admission-file admission.json --wait 8m
```

The command requires an authenticated local caller and refuses active competing work, stale or changed identity, a different candidate, unreadable findings, native safety-refusal ancestry, and moved, symbolic, unreadable or contradictory recovery anchors.
A missing anchor is allowed only under an eligible new or recorded attestation, and every ref bound in `source_anchors` remains required.
Acceptance preserves verified anchors and retained review findings and creates no replacement for the missing historical ref.
The attestation appears in `authored_validation.missing_anchor_attestations` in the command output and subsequent status.
A missing historical managed checkout is never inferred to have been clean.
Current staged, tracked, untracked and submodule changes still refuse admission.
The successor uses only its explicit selection, without inheriting an old per-run profile or quota-routing order or changing shared configuration.
An identical admission observes the same child, including after restart; changing any bound input refuses.
The same [setup and replay rules as for authored admission](#no-mistakes-axi-validate-authored) apply.
If the exact direct commit ref covered by a recorded loss reappears, an accepted request that did not bind it can still be replayed unchanged.
Preflight includes that restored anchor for a fresh terminal admission, which must bind it.
Use `validate-authored` for a later authored commit and `validate-terminal` for the next unchanged terminal child; both retain the same historical controller assertion, uncertainty and zero repair authority.
These commands grant no authority to install a binary, upgrade a daemon, edit a database, cancel another run or adopt a live fleet candidate.

## no-mistakes axi respond

Answer the current approval gate and continue until the next gate, CI-ready decision point, or final outcome.

```sh
no-mistakes axi respond --action approve
no-mistakes axi respond --action fix --findings F1,F2 --instructions "optional guidance"
no-mistakes axi respond --action fix --findings F1,F2 --ignore F3
no-mistakes axi respond --action fix --add-finding '{"description":"...","action":"auto-fix"}'
no-mistakes axi respond --action fix --findings F1 --instructions-file ./guidance.md
no-mistakes axi respond --run <id> --step review --action fix --findings F1 --scope-decision-file ./decision.json
no-mistakes axi respond --action fix --add-finding-file ./finding.json
no-mistakes axi respond --action skip
no-mistakes axi respond --step review --action complete-coverage
no-mistakes axi respond --action abort --reason "why the gate is rejected"
no-mistakes axi respond --run <id> --action approve
```

| Flag             | Type     | Default       | Description                                                          |
| ---------------- | -------- | ------------- | -------------------------------------------------------------------- |
| `--action`       | `string` | (none)        | `approve`, `fix`, `skip`, `complete-coverage`, `abort`, or `revalidate`; required. A reviewer's open question is answered with [`axi answer`](#no-mistakes-axi-answer), not here |
| `--run`          | `string` | current-branch active run | Answer the gate of this run ID from any directory, without resolving the current branch or worktree |
| `--step`         | `string` | awaiting step | Step to respond to                                                   |
| `--findings`     | `string` | (none)        | Comma-separated finding IDs to fix with `--action fix`               |
| `--ignore`       | `string` | (none)        | Comma-separated finding IDs to decline with `--action fix`; see the accounting rules below |
| `--instructions` | `string` | (none)        | Driver fix guidance applied to selected findings with `--action fix`; recorded as `driver_instructions`, never as the user's decision; `-` reads stdin until EOF, cancellation, or `--wait`; exclusive with `--instructions-file` |
| `--instructions-file` | `string` | (none) | Read driver fix guidance from a file; exclusive with `--instructions` |
| `--reason`       | `string` | (none)        | Operator's reason: optional exception explanation for a Test approval, required with `--action abort`, and the required adoption reason with `--action revalidate` |
| `--candidate` | `string` | (none) | Full retained commit SHA for `--action revalidate` |
| `--publication-gh-config-dir` | `string` | (none) | Absolute existing GitHub CLI config directory for this publication attempt |
| `--publication-login` | `string` | (none) | Expected existing account, independently verified for GitHub API and Git credentials |
| `--reselect-publication` | `bool` | `false` | Restore a lost publication selection for an accepted adoption without resetting fresh validation |
| `--add-finding`  | `string` | (none)        | JSON finding object to add and fix; a `driver_instructions` key is refused, since driver guidance comes only from `--instructions`; `-` reads stdin until EOF, cancellation, or `--wait`; exclusive with `--add-finding-file` |
| `--add-finding-file` | `string` | (none) | Read JSON finding object from a file; exclusive with `--add-finding` |
| `-y`, `--yes`    | `bool`   | `false`       | Auto-resolve subsequent eligible gates until a decision point or outcome |
| `--wait`         | `duration` | `8m`        | Maximum time for pre-drive reads and post-response driving before the caller must reattach |

Prefer the file flags for text containing backticks, quotes, or newlines: they bypass shell expansion and preserve the input bytes through the response, including trailing newlines. File paths are relative to the caller's working directory and literal (a file named `-` is not stdin). Only the inline form with value `-` reads stdin; at most one input can read stdin per response, and the command stops waiting for it on EOF, cancellation, or `--wait` expiry. Each file/stdin input must be nonempty, not whitespace-only, and valid UTF-8; files must be regular and readable. The file/stdin readers reuse the bounded intent transport (49,122 bytes). The complete encoded request, including JSON escaping, guidance repeated for selected findings, and the newline delimiter, must fit the 1 MiB IPC frame limit; larger requests are refused before sending with their encoded size and limit. Inline text other than `-` retains its existing behavior. Both file flags require `--action fix`.

Declines are explicit. With `--action fix`, every finding the gate shows must appear in `--findings` or `--ignore`; a response that leaves one out is refused with the unaccounted IDs named and the gate stays parked, so a partial selection can never silently decline the findings it omitted. An ID in both lists, or an ID the gate does not show, is refused the same way. A finding a previous response for the same step already decided may be omitted to keep that decision, including when recovery parks the same round again. Naming a finding previously chosen to fix in `--ignore` is refused too, because reverting an applied fix is out of scope for a gate response. The validation fails closed on the state it reads: if the gate's findings or this step's earlier decisions cannot be read, the response is refused, the gate stays parked, and the refusal names what could not be read. See [Finding decision history](/no-mistakes/reference/pipeline-steps/#finding-decision-history) for how these decisions are stored and carried into later rounds.

Finding IDs are trimmed before validation. Missing or repeated gate finding IDs receive fresh IDs before the gate is shown, so each ID selects only one finding. An added finding with no ID, or an ID that collides with any gate finding, receives a fresh ID. Ignored findings and selections already recorded for a recovered round also reserve their IDs. See [Finding decision history](/no-mistakes/reference/pipeline-steps/#finding-decision-history) for how a fix response restores acknowledged work after recovery.

A user-authored addition that collides with existing finding content is retained instead of being silently dropped. A matching non-user `no-op` can be replaced by the user record; collisions with blocking or other user-authored records keep both records. Its normalized ID, action, and instructions stay attached to the record sent to the fixer.

Every successful fix response echoes what it recorded in a `recorded:` object: `fixed` (the findings selected, including `--add-finding` items under their normalized IDs), `ignored` (the findings explicitly declined), and `kept` (the gate findings omitted that a previous response for this step had already decided). A finding the restored decision dispatched is reported under `fixed`, not also under `kept`. Approve, skip, and abort emit no disposition echo. They are not decision-free: a nonempty gate they resolve is recorded as a decline round, which is what later rounds read as `user_chose_to_ignore`. `--yes` resolution is unchanged: it selects every current finding.

`--action complete-coverage` continues a Review gate under the [coverage continuation rules](/no-mistakes/reference/pipeline-steps/#coverage-continuation).
It refuses `--yes`, `--findings`, `--ignore`, `--instructions`, `--instructions-file`, `--add-finding`, `--add-finding-file`, and `--reason`.
The CLI supplies the observed head, step result, and latest round binding automatically.

For an explicitly authorized Test exception, use `no-mistakes axi respond --step test --action approve --reason "the operator's explanation"`.
The reason is optional: approval without one remains effective, and a qualifying exception is reported with no operator reason supplied.
The step retains its findings and exit code, and the reason is durable local evidence in `step_results.approval_reason`.
Revalidation, a new fix round, or skipping the step clears that current-step approval so a later result cannot inherit it.
This is separate from the configured-command waiver and trusted repository opt-in used by [PR enforcement](/no-mistakes/reference/pipeline-steps/#pipeline-step-attestation); neither that policy nor approval authority changes.
`--instructions` remains fix guidance, not an approval-reason input.
It is recorded as the driving agent's `driver_instructions`, apart from the TUI's per-finding user instructions: the step's own round history names it as driver guidance that scoped that fix round only, and the decision history carried to other steps and later runs never repeats it as the user's choice.
The selection it accompanies is still the operator's decision: selecting a reviewer's `ask-user` finding authorizes that finding's own remedy, which `--instructions` may narrow but never widen, as the [Review step reference](/no-mistakes/reference/pipeline-steps/#review) describes.

`--scope-decision-file` carries an explicit accepted scope correction on a Review fix response, separately from `--instructions-file` guidance.
It requires a single JSON object of at most 32 KiB and refuses `--yes`.
The managed controller must authenticate its decision maker before submission; native authority is honestly recorded as `controller_assertion`, not proof of a registered primary role.
Caller-supplied origin or actor text supplies no authentication, and old fixer instructions are never promoted.
For example:

```json
{
  "version": 1,
  "decision_id": "controller-stable-decision-id",
  "authority": "controller_assertion",
  "run_id": "observed-run-id",
  "step_result_id": "observed-review-step-id",
  "round_id": "observed-round-id",
  "source_head_sha": "observed-reviewed-head",
  "source_base_sha": "observed-run-base",
  "trusted_config_sha": "observed-trusted-config",
  "finding": {
    "id": "F1",
    "severity": "error",
    "description": "Original finding text",
    "action": "ask-user"
  },
  "accepted_scope": "Scale command/startup/run-wait budgets; retain fixed cleanup/reaper/fallback bounds."
}
```

Copy the original finding's complete typed content, including its file, line, source and category when present, rather than reconstructing it from terminal prose.
Read the bound round and its provenance with `axi rounds --step review --run <id> --json`, and the current head and base with `axi status --run <id>`.
Acceptance requires that reviewed head in a readable, clean run worktree and the executor's current trusted configuration identity.
The named finding must be selected in the same response; all other fix-response accounting rules still apply.
Acceptance atomically stores the scope assertion and selection before dispatch and returns `accepted_scope` with the bound record.
The native IPC method is `respond_review_scope`, using ordinary respond parameters plus a required, non-null `scope_decision`; its success includes the matching `scope_decision_id`.
An older daemon refuses the unknown method without receiving an ordinary response; there is no fallback.
Identical retries on the same still-parked round retain one record; changed identities, source, finding content or scope are refused.
Only one scope decision may be accepted per round, and total scope history is bounded to 64 KiB without silently dropping accepted decisions.
The read-only [`axi rounds`](#no-mistakes-axi-rounds) export exposes the stored decision and source identities.
Original intent, findings, failed evidence and cumulative spending remain historical records; a scope decision grants no pass or extra repair allowance and never transfers to another run.
Managed-driver role enforcement and forwarding are required before claiming end-to-end activation.

`--action abort` rejects the parked gate and is the same gate-level abort the executor already has, now reachable from the agent surface.
It requires `--reason`, so a rejection is never recorded without the operator's explanation.
The gate's round is recorded as declined, the step fails with `aborted by user: <reason>`, and the run ends `failed` with that text in its error, so the reason is durable in the run and step records and shown by `axi status`.
No fix round starts, and nothing is approved, skipped, pushed, or merged. Saved commits, findings, and evidence stay available, but the failed run removes its run worktree, so uncommitted edits in it (for example a refused protected-path edit) are lost: save anything you need before aborting.
The output leads with a `rejected:` object naming the `run`, `step`, and `reason`, followed by the terminal run object and its `branch_sync` object; follow that object's `next_action` to return branch custody through the supported recovery path.
It is refused, with nothing recorded, when the ID names no run, when the run is not parked at a gate, or when `--step` names a step other than the parked one.
This is a human decision, not a way around a finding.
It is not [`axi abort`](#no-mistakes-axi-abort), which cancels the active run wherever it is and records the run as `cancelled`.
A running daemon older than this CLI only ever accepted a reason for a Test approval, so it refuses the abort reason and nothing is recorded; the CLI reports that the daemon is too old, and tells you to run `no-mistakes daemon restart` first and read its refusal, which lists every active run in every repository that a restart would interrupt (`daemon status` only reports whether the daemon is running, and `no-mistakes runs` lists only the current repository). The parked gate's own run is one of those active runs, so once you accept interrupting them, restart with `no-mistakes daemon restart --force` and send the abort again.

Without `--run`, the response goes to the active run on the current branch, and `no active run to respond to` is the error when it has none. With `--run <id>`, the response goes to exactly that run, from any directory and without resolving a repository, branch, or worktree; every other flag behaves as it does in context. The call is refused with a nonzero exit when the ID names no run (`no run with id <id>`) or the run is not parked at a gate (`run <id> is not parked at a gate`), and it never answers a different run. [`axi status --run`](#no-mistakes-axi-status) stays inspection-only for bare commands and names `axi respond --run <id>` as the response command. An empty or whitespace-only `--run` value is refused with a nonzero exit and never selects the current branch's run. Every follow-up command a `--run` call prints carries `--run <id>`; a command with no `--run` form (`axi answer`, `axi run`, `axi sync`, `rerun`) is named as one that must run in the clone of that run.

A committed CI repair whose publication failed can remain in the managed worktree while the run and public branch still record the preceding head.
The run must still be parked on its unpublished CI repair round with complete original step and round history; required preceding steps must have completed (Intent may have been skipped).
From the clean original contributor worktree, still at its submitted or preceding public head, explicitly adopt that exact retained commit as unvalidated contents:

```sh
no-mistakes axi respond --action revalidate --candidate <full-sha> --reason "validate these retained contents" --publication-gh-config-dir <absolute-existing-directory> --publication-login <existing-login>
```

This keeps the same run and PR, revokes current approvals, and starts fresh required validation at Review.
Original findings, rounds, spent automatic repair selections, and original per-step limits remain recorded.
The adopted Review rounds still count toward Review's fix-round limits, but the fresh Review neither shows its reviewer their decisions nor carries their selections or fix and ignore choices into its own gate responses.
Adoption itself launches no CI fixer and renews no repair budget.
It revokes the run's stored agent sessions in the same transaction, so fresh validation never resumes a session that saw the retained contents.
An immutable local audit records the authenticated operator process, reason, candidate, caller, and original state in the same transaction that revokes approval and resets validation.
Adoption grants no review or publication authority.
It refuses moved or dirty worktrees, changed publication bindings, competing writers of the retained source or branch, and unreadable identities.
Ordinary approve and fix cannot consume the retained-candidate hold.
Publication requires the exact adopted candidate: a later Document, Lint, fixer, or formatter commit holds publication even when it descends from that candidate.
Credential reselection cannot authorize that changed head or reset validation.
That hold takes no response: approve, fix, skip, abort through `axi respond`, and `--reselect-publication` are all refused.
[`axi abort`](#no-mistakes-axi-abort) is its only exit, and it preserves the source and completed results.

Publication selection supports credential-free HTTPS GitHub remotes and an existing single-account GitHub CLI directory.
It changes neither sign-in nor shared Git, daemon, or credential configuration, and retains no token or selection in the run database.
The selection ends when that publication is durably recorded; PR updates, CI monitoring, and later operations use the run's original forge context.
If the selection is lost or publication fails, repeat the command with `--reselect-publication`, the same candidate, and the same original caller worktree and head, even if the new publication has already been recorded.
This restores publication credentials without resetting completed fresh validation; [daemon recovery](/no-mistakes/concepts/daemon/#crash-recovery) owns which interrupted steps can resume and when a preserved Push can settle an already updated remote.
The ordinary Push baseline guard still runs after a daemon restart; if it requires fresh validation, publication stays held without dispatching a fixer or resetting completed steps.
Revalidation cannot be combined with `--yes` or finding actions.

After the explicit response, `--yes` uses the same [auto-resolution behavior and exceptions as `axi run --yes`](#no-mistakes-axi-run).
Each `axi respond` blocks until the next gate, CI-ready decision point, or final outcome, subject to the same default `--wait 8m` boundary as `axi run`. That boundary also covers its initial active-run and run-state reads plus event-subscription acknowledgement, so a caller can interrupt establishment as well as the later event wait.
If it returns another `gate:`, answer that gate; do not idle-wait for the run to move forward by itself.
When the daemon is already running, ordinary approve, fix, and skip responses can continue an active run even if the global config file has become invalid, because they are not starting a fresh run.
CI adoption or credential reselection that must rebuild an executor still requires readable current configuration.
A first adoption that cannot build its executor refuses before it changes anything, so the run keeps its approvals.
The same successful-output reporting instructions apply to `axi respond` results.

## no-mistakes axi answer

Answer one question the run's reviewer asked while it was reviewing. See [The Review Conversation](/no-mistakes/concepts/review-conversation/) for the protocol and state machine.

Requires trusted [`review.conversation: true`](/no-mistakes/reference/repo-config/#reviewconversation), which is off by default: without it the reviewer was never told to ask, so this command refuses and names the setting. A question the reviewer already asked stays answerable if the setting is turned off mid-run - see [The Review Conversation](/no-mistakes/concepts/review-conversation/).

```sh
no-mistakes axi answer --question q1 --answer "Keep it behind a flag" --by captain
```

| Flag         | Type     | Default            | Description                                                              |
| ------------ | -------- | ------------------ | ------------------------------------------------------------------------ |
| `--question` | `string` | (none)             | Question ID, as carried by the review gate's `question-<id>` findings, or named by the gate's omission notice when more questions are open than the gate renders as rows; required |
| `--answer`   | `string` | (none)             | The answer, ideally one of the question's stated options; required       |
| `--by`       | `string` | (none)             | Who answered; recorded on the PR and in the branch's settled questions   |
| `--wait`     | `duration` | `8m`             | Maximum time the answer that closes the last open question blocks following the run, as for `axi respond`; any other answer returns at once |

The run is always the current branch's active run, and there is deliberately no `--run`: `axi`'s run resolution is branch-scoped, and this command mutates, so a second selection path could land an answer meant for one branch's reviewer on another's. Run it from a clone of the repository whose run it answers - the repository is resolved from the working directory, so a directory outside any initialized repository reports `repo not initialized` rather than answering.

This is not a gate response, and `axi respond` does not accept an answer. The answer is appended to the run's review conversation immediately, so a reviewer that is still working reads it at its next checkpoint and can redirect the rest of its pass. The output reports `open_questions` and `reviewer_resumed`: once no question is open, the daemon resumes that same reviewer session with the answers so it can finish its pass, rather than the caller approving or fixing to get past the gate.

The answer that closes the last open question sets the run moving again, so it then behaves exactly like `axi respond` after its response: it blocks until the next `gate:`, `checks-passed`, or final `outcome:`, bounded by `--wait`, and returns that document led by the answer's own fields. That holds whether the reviewer was already parked (`reviewer_resumed: true`) or still finishing its turn, in which case the gate resumes the reviewer itself as soon as it parks. A review gate that still carries questions right after the answer is given one [`gate_reconcile_timeout`](/no-mistakes/reference/global-config/) to leave, because a park registered just after the answer landed briefly still lists the question it closed until the daemon releases it; one still there after that asks something new and is returned. Two cases end that grace differently: a park restored by a daemon restart is not re-checked until one [`gate_reconcile_interval`](/no-mistakes/reference/global-config/) has passed, so the grace can expire before it is released and the park you just answered comes back; and a `--wait` at or below the grace elapses before the grace does, so even a genuine new question is reported as an elapsed wait rather than a `gate:`. If it returns another `gate:`, answer that gate. An answer that leaves questions open, or closes none, returns at once. An elapsed wait, and a park that came back already answered, both reattach with `axi run`, never by answering again.

Every answered question is recorded per branch, so a later cold reviewer receives it as settled and does not re-raise it.
For public rendering, see the [review conversation's PR-body contract](/no-mistakes/concepts/review-conversation/#the-pr-body).

Answering requires an active run, because only its executor can resume the reviewer.

## no-mistakes axi status

Without `--run` or `--branch`, show the current branch's run: its active run, else its most recent one.
Resolution is scoped to the current branch and never falls back to another branch's run, because one clone commonly has several worktrees on different branches.
On a successful status response, when the current branch has no run of its own - including a detached `HEAD`, which owns no branch and so reports `current_branch: unknown` - the output carries no run object at all.
It reports `current_branch`, `runs_on_current_branch: 0` where a branch is known, and the recent-runs listing, so an unrelated run can never be read as this worktree's.
If the implicit current-branch lookup itself fails, status returns that error instead of presenting the failure as a detached or no-run result.
Detached-`HEAD` help offers deliberate `--run <id>` inspection or checking out a branch; it does not offer `axi run`, which requires a branch.
With `--run <id>`, inspect exactly that run regardless of branch; when its branch differs from a known current branch, it is rendered under `other_branch_run:` instead of `run:`, alongside a top-level `current_branch`, so a parser keyed on `run:` never picks up a run proven to be on another branch.
An explicit `--run <id>` rendered under `run:` while the current branch is unknown (detached `HEAD` or a branch-lookup failure) encodes no branch relationship.

```sh
no-mistakes axi status
no-mistakes axi status --run <id>
no-mistakes axi status --branch feature/example
```

| Flag    | Type     | Default            | Description               |
| ------- | -------- | ------------------ | ------------------------- |
| `--run` | `string` | current-branch run | Inspect a specific run ID |
| `--branch` | `string` | (none) | Read a publication snapshot for this exact branch in the invoking registered repository; mutually exclusive with `--run` |

When the resolved run is parked at an `awaiting_approval` or `fix_review` gate, its top-level `run:` or `other_branch_run:` object includes `awaiting_agent: parked <duration>` immediately after `status`.
The field disappears after that run's gate is answered, on cancel, and on terminal outcomes; use it to distinguish a run waiting for the driving agent from one actively running, fixing, or watching CI.
A pinned run also includes `pi_profile` with `model` and `effort`; see [per-run Pi profiles](/no-mistakes/reference/global-config/#per-run-pi-profiles).
Status offers branch-scoped `axi respond` commands only for the current branch's implicitly resolved run. An explicitly selected gate stays inspection-only even when its branch matches, because a newer active run on that branch could receive the bare response command instead; the gate remains visible, its log commands retain `--run <id>`, and it names `axi respond --run <id>` as the response command.
When a repository has no configured lint command and Document performs the combined Document/Lint housekeeping invocation, the run object includes `shared_work` evidence naming its `document+lint housekeeping` scope and the duration attributed to Document; Lint's own duration remains the cached-result handoff time.
When the resolved run has a `running` or `fixing` step, the run object includes `active_steps`.
Each row reports the whole step's elapsed time as `active_for`, the displayed execution or fix round's elapsed time as `round_active_for`, the latest meaningful log or native-agent lifecycle activity, the native agent PID if one is currently running, and the current round such as `round 1`, `auto-fix 1/3`, or `fix 2`.
`round_active_for` resets when a fix round starts; older active runs created before this timing was recorded show it as empty.
If no activity arrives for longer than `step_quiet_warning`, `last_activity` is prefixed with `quiet`; this is only a liveness signal and does not cancel the step.
For older active runs with no recorded activity timestamp, AXI falls back to the step log file modification time.
Finding descriptions are always rendered in full, so an `ask-user` finding can be relayed verbatim. Gate summaries are bounded in this default status view because a command gate's summary carries its command output; a truncated summary discloses its original length, and the gate help points to `no-mistakes axi logs --step <step> --full` for an implicitly resolved run or `no-mistakes axi logs --run <id> --step <step> --full` for an explicitly selected run.
Relevant current-branch states also include a cached `branch_sync` object with full SHAs, the run's status, the persisted pipeline push binding, target kind and ref, relation, safety result, PR lifecycle, and a structured next action.
Cached home and status rendering performs no network read and labels the remote observation `pipeline_push`; only explicit sync check or apply reports `live` freshness.

### Branch publication snapshot

`axi status --branch <name>` is a separate, read-only TOON surface (`schema: branch-publication.v1`) for a user or an automation that merges pull requests. It selects the **newest-created** run, not the active-run-preferred selection used by ordinary status. The exact branch need not be checked out or even exist as a local ref. Linked worktrees resolve to their registered repository. This mode reads existing storage without creating or migrating it, contacting the daemon or forge, fetching, updating refs, or advancing the pipeline. It emits no telemetry and successful snapshots offer no mutation commands. An unregistered-repository error may suggest `no-mistakes init`; the query itself never initializes it.

The complete branch inventory, selected run, pinned plan and step states come from **one database read transaction**. Gate pins are read with the inventory, and step records are read in one batch for the entire inventory. The snapshot proves recorded state at query time, not live forge state, and is not a lock against a new run or publication after the read. It does not decide whether to merge or whether a published descendant of the reviewed head is acceptable.

| Field | Meaning |
| --- | --- |
| `scope.repository_id`, `scope.branch` | Registered local repository identity and exact branch shared by every inventory row. The selected run repeats both. |
| `inventory_complete` | Always `true` on success; `runs` is uncapped and contains every stored run on that repository and branch. |
| `creation_order` | `created_at DESC, id DESC`: newest timestamp first, then lexicographically greatest full ID on a timestamp tie. This is a total order, not inferred chronology from the ID. |
| `newest_run_id` | Full ID of the first inventory row, also selected under `run`; `null` for an empty branch. |
| `run.created_at`, `runs[].created_at` | Exact stored creation timestamp in Unix seconds, with no display rounding. Together with each full `id`, this is the authoritative creation-order key. |
| `run.status`, `runs[].status` | Recorded run lifecycle state, including `pending`, `running`, and terminal states. |
| `run.current_step`, `runs[].current_step` | Active or parked step, otherwise the first recorded pending step for a nonterminal run; `null` for terminal runs or when no phase is recorded. Step states distinguish Review from CI monitoring. |
| `run.outcome` | Existing terminal outcome vocabulary (including `passed`, qualified passes, failure and cancellation); `null` while nonterminal. |
| `run.head_sha` | Full mutable run head, **not** publication or Review authority. |
| `run.reviewed_head_sha` | Full durable Review-approved head, distinct from `head_sha` and `last_pushed_sha`; `null` when approval is unavailable or revoked. |
| `run.last_pushed_sha`, `run.last_pushed_at`, `run.push_generation` | Exact last durable publication head, publication time in Unix seconds, and monotonically increasing publication generation; never inferred from Git refs or the mutable head. |
| `run.push_target_kind`, `run.push_target_fingerprint`, `run.push_ref` | Durable target kind (`upstream` or `fork`), credential-free target fingerprint, and full published `refs/heads/<branch>` ref. |
| `run.push_active` | Durable marker that a pipeline phase currently owns a possible branch-head update. A recorded last publication is not evidence that an active publication has settled. |
| `run.pr` | Recorded PR URL, or `null`; no live PR lookup is performed. |
| `run.steps` | Ordered plan through CI, including every pinned repository command gate. Rows have one-based `position`, exact `step`, `recorded`, and `status`. An absent required record is `recorded: false, status: null`, never silently counted as pending or completed. A step not in this plan was not configured for the run. An absent gate pin means the core plan for legacy runs. |
| `runs` | Complete same-branch inventory with full `id`, `created_at`, `status`, and `current_step`, in creation order. |
| `other_running_run_ids` | IDs of **all other** same-branch `pending` or `running` runs, including older ones; excludes the selected run. |

Publication fields are unconditional: each appears even when its recorded value is `null`. Legacy or incomplete provenance remains unavailable, never synthesized. If the stored schema predates Review approval or publication columns, their values remain `null` without migrating storage; an absent `push_active` marker reports `false`. Malformed scope, stored identities, SHAs, statuses, timestamps, gate pins or step records, and unreadable or incompatible storage exit nonzero with `error`, not an empty success. A genuinely empty branch succeeds with `newest_run_id: null`, `run: null`, empty `runs` and `other_running_run_ids`, and `inventory_complete: true`.

The target fingerprint uses the existing `branchsync.TargetFingerprint` algorithm: lowercase hexadecimal SHA-256 of the UTF-8 canonical target string. Canonicalization trims surrounding whitespace; for a parseable URL with a nonempty scheme it removes the fragment, and for HTTP(S) also removes user information and lowercases scheme and host; it then removes one trailing `/`. A non-URL target only has whitespace and one trailing `/` removed. SSH and HTTPS spellings are not interchangeable fingerprints. Compare using the exact configured push-target spelling with this normalization, not an unrelated transport URL. The query deliberately does not substitute today's registered target URL for a run's historical publication target.

For example, a merge automation can compare its live PR head with `run.last_pushed_sha`, inspect every required pre-CI step and the CI phase, and check the complete inventory for competing runs. It must handle `null` provenance explicitly; a mutable head, green forge checks, or an older passing run is not a substitute for the newest run's publication record.

## no-mistakes axi handback

Returns eligible failed published GitHub CI, or a failed Test or Lint step, to its author for a correction in the same run.

```bash
no-mistakes axi sync
no-mistakes axi handback
# Preserve the released source, make the correction, and commit.
no-mistakes axi handback --resume --receipt <id>
```

Release requires the latest branch run's CI `awaiting_approval` gate, automatic CI repair disabled (`auto_fix.ci: 0`), and every preceding required step completed.
A published GitHub CI merge conflict requires an unresolved merge-conflict finding and a clean, synchronized caller.
By default, an ordinary handback requires genuine provider-structured failed checks, exact completed Review and Test evidence for the published head, and no review-bot, transient, safety or protected-path refusal.
A finding names the provider job it came from, and a rerun of the failed jobs replaces that job with a new attempt under a new id.
When the recorded attempt is no longer on the head, the finding matches the latest attempt only if exactly one non-review-bot check carries its name and that check still fails.
A latest attempt that passed, was skipped or is pending, several same-name checks, and a recorded attempt that is still on the head but no longer fails all refuse.
The release output's `matched_checks` names the attempt each finding matched, and the recorded one when they differ.
When Document committed after Test, explicitly use `axi handback --revalidate-publication` instead.
That route requires completed steps and durable phase rounds numbered consecutively from 1, with verified reviewed, tested and published ancestry.
If native Rebase rewrote the submitted commits, the completed Rebase record and the head recorded in Review round 1 must prove an exact, conflict-free replay of the preserved submitted source before that ancestry chain begins.
Each rewritten commit must be the conflict-free replay of its submitted commit to exactly its recorded tree, with the same changed lines; a base edit that only moved the diff context around those lines still proves, because Review read the rewritten commit itself.
Missing phase boundaries, unrelated source and rewrites that cannot be proved as an exact replay refuse.
It pins those historical rounds, evidence, repair limits and spending in the native receipt without certifying the published descendant or changing the old evidence heads.
Changed historical evidence refuses release, acceptance and recovery.
Resume uses the same `--resume --receipt <id>` command and requires fresh Review and Test before publication; it cannot renew repair authority or replace the run.
For this route, a Document, Lint or formatting commit the resumed run makes after its fresh Test publishes on top of it, the same reviewed, tested and published ancestry release accepts.
Publication refuses before attestation or remote mutation unless the accepted correction, the fresh Review head, the fresh Test head and the final head form that ancestry chain.
An ordinary caller may be clean and genuinely divergent; release anchors its original head and the exact published head in both repositories without moving its branch.
Follow `branch_sync.next_action.command` to integrate that preserved published output additively before committing the correction.
Behind callers use the existing guarded synchronization first; dirty callers retain their work and refuse release.
The daemon verifies the managed worktree, gate lane, live PR identity and head, live push target, branch ref and push generation before recording the receipt.
Dirty callers, moved heads, active writers, ambiguous ownership and mismatched publication evidence refuse without moving the caller or resolving the gate.

The run stays active and CI stays `awaiting_approval` with its failed findings intact.
Release invokes no fixer and records no approve, skip or declined-finding decision.
It reserves the gate against ordinary responses and automatic reconciliation while the caller works.
The receipt retains the run, PR, released head, base head and push provenance; previous validation rounds and repair selections remain unchanged.
`axi status` exposes `ci_handback.state: released` alongside the original findings.
Release returns `handback: released`, the run ID, PR URL, full `released_head`, and a native `receipt` containing its ID, run/repository/branch, original caller directory/head, current/published heads, publication generation, CI round and state.

`--resume --receipt <id>` accepts a changed, clean head from that same caller worktree only after proving that it preserves the released published head and original author history.
Conflict receipts additionally require the recorded and freshly resolved live PR base heads through an additive merge.
It imports the head without a receive-hook push, revokes the previous review approval and readiness, and restarts Review, Test, Document, Lint, Push, PR and CI in the same run.
The original intent, submitted head, PR identity, round history and spent automatic repair budget remain intact.
The integration proof replaces another rebase; publication preserves the accepted follow-up, including the released head, as an ancestor and refuses any update requiring force.
Fresh required validation and live checks must establish readiness for the resulting concrete head.
Resubmission returns the full `accepted_head` and follows the next decision point, bounded by `--wait` (default `8m`).
After acceptance, `axi status` reports `ci_handback.state: accepted` and the full `accepted_head`.
Acceptance records the exact candidate checkpoint before moving the managed head; if acceptance fails, it restores the released managed head only while that checkpoint still matches.
[Crash recovery](/no-mistakes/concepts/daemon/#crash-recovery) owns interrupted resubmissions and reservations whose recovery evidence cannot be verified.
Ordinary handback parks survive orderly daemon restart without turning failed CI into success or recreating cancelled work.
Storage failures retain the source and durable reservation; exact accepted retries return the same receipt without restarting validation.
The IPC method remains `ci_handback`; the daemon binds the source, native receipt, CI round, exact publication and authenticated operator.
The CLI selects only the current branch's active run and accepts no `--run` override.

Wrappers can require an exact identity with `--expect binding.json` on release and resume.
The file must contain exactly `repo_id`, `run_id`, `branch`, `caller_dir`, `caller_head`, `current_head`, `published_head` and `push_generation`.
Use the canonical absolute invoking worktree root, full lowercase commit IDs and a positive publication generation.
These fields are comparisons, never a selector that adopts another or newer run.
On resume, `caller_head` is the authored correction; `current_head`, `published_head` and `push_generation` remain the original released binding.
Unknown or missing fields, changed identities and a wrong receipt refuse before custody changes.
If the bounded resume wait ends, its structured output still includes the accepted native receipt; inspect progress with `axi status` or reattach with `axi run`.

### Test and Lint handback

With automatic repair disabled (`auto_fix.test: 0` or `auto_fix.lint: 0`), a failed Test or Lint step parks at `awaiting_approval` with nothing to repair it.
When the latest branch run is parked there, `axi handback` returns that failure to its author instead of to the gate's repair agent.

```bash
no-mistakes axi handback
# Make the correction as one commit on the released head.
no-mistakes axi handback --resume --receipt <id>
```

Release requires at least one auto-fixable finding on the parked step, with no `ask-user` finding and no safety or protected-path refusal; informational `no-op` findings do not block it.
Release refuses a validation-only run.
The caller must be a worktree of the repository on the run's branch whose head is the run's head or one of its ancestors, and the managed worktree must be clean on that head.
Release fetches the run's head into the caller as `refs/no-mistakes/step-handback/<run>/<round>` and records one native receipt for the parked round.
The run stays active and the step stays `awaiting_approval` with its findings intact; release invokes no fixer and records no decision.
It returns `handback: released`, the run, the step, the full `released_head`, and a `receipt` with its ID, round, caller directory, `released_head`, `released_ref` and state.
When the caller is behind the released head, `next_action` names `git merge --ff-only <released_ref>` before the correction; otherwise it names the resume command.
Releasing the same round again from the same caller and head returns the same receipt.

`--resume --receipt <id>` accepts the correction only from the recorded caller worktree, and only while the parked round, its findings and the run head are unchanged.
The correction must be exactly one non-merge commit whose parent is the released head; no commit, several commits, a rewritten head and a merge commit refuse.
A receipt from another run refuses before it reaches the daemon.
The daemon fast-forwards the managed worktree to the correction, moves the run head, and runs the failed step again in the same run as a `handback` round, then continues with the steps after it.
The earlier round, the intent and the spent automatic repair allowances stay as they were; a handback grants no repair allowance.
Like the gate's own Test repair commits, the correction descends from the review-approved head and is validated from the failed step without another Review.
If acceptance fails after the managed worktree moved, it is restored to the released head.
A daemon that stops after accepting the correction validates it on restart, as [Crash recovery](/no-mistakes/concepts/daemon/#crash-recovery) describes.
Resume returns the full `accepted_head` and follows the next decision point, bounded by `--wait` (default `8m`).
An `approve`, `fix` or `skip` delivered after release moves the gate on, and a later resume of that receipt refuses.
`--expect` and `--revalidate-publication` apply only to a CI handback.
The IPC method is `step_handback`.

## no-mistakes axi sync

Freshly check or apply guarded synchronization, return branch custody, or explicitly continue terminal validation.

```sh
no-mistakes axi sync --check
no-mistakes axi sync
no-mistakes axi sync --recover
no-mistakes axi sync --recover --keep-local
no-mistakes axi sync --recover --continue --reason "validate preserved source"
no-mistakes axi sync --bind-archive-ref refs/heads/archive/<name>
no-mistakes axi sync --adopt-published
```

| Flag                 | Type     | Default | Description                                                                  |
| -------------------- | -------- | ------- | ---------------------------------------------------------------------------- |
| `--check`            | `bool`   | `false` | Verify the live target and exact plan without changing `HEAD`                |
| `--recover`          | `bool`   | `false` | Return custody of a branch stranded by a terminal run with unpublished pipeline commits (a no-op when cancellation already released the branch), or perform `recover_remote_rewritten` |
| `--keep-local`       | `bool`   | `false` | With `--recover`: keep the current local head; never touches the worktree   |
| `--continue`         | `bool`   | `false` | With `--recover --reason`: adopt bound terminal source as an unvalidated successor |
| `--reason`           | `string` | (none)  | Explicit operator reason required by terminal continuation |
| `--bind-archive-ref` | `string` | (none)  | Bind one existing `refs/heads/archive/*` commit as exact evidence for a keep-local recovery; never creates or moves a Git ref |
| `--adopt-published`  | `bool`   | `false` | Adopt a clean diverged local head into its stale gate lane only when the configured push target has that exact head |

The default command is an explicit non-interactive apply request and never prompts.
Ordinary synchronization modes return the complete `branch_sync` object as TOON.
Exit code `0` means an eligible check, applied synchronization or recovery, already-synchronized, a live-verified custody-returned no-op, a user-owned no-op, or an expected merged-and-removed no-op; blocked operational states return `1`.
The ordinary worktree mutation is either a strict fast-forward of the invoking clean checked-out branch to the freshly verified pipeline-owned pushed SHA, or an equivalent-diverged advance.
When a clean local branch and the pipeline-pushed head are diverged but the local unique work is content-equivalent to work already represented in the live pipeline head, `sync` reports `safety: safe_equivalent_advance`, anchors the pre-sync head under `refs/no-mistakes/sync-anchor/<run>`, and moves to the pipeline head with reset semantics.
Genuine divergence still reports `safety: blocked_diverged` and changes nothing during ordinary synchronization.
Its `next_action.command` is `git checkout --detach <pushed-sha>`, which needs no approval, moves no branch ref, and loses no work; the local branch stays where it was.
Without `--continue`, `--recover` can fast-forward to the preserved pipeline head or adopt a preserved head proven to carry every local change, both after relation-specific preservation checks.
The bound-archive exception described below never changes the worktree at all.
A terminal run whose recorded head was never verified (for example a Review fix and a Test fix followed by a Document fetch failure) is verified by recovery itself only from fresh gate state: either the live gate branch is an equal-tree rewrite of the exact reviewed result, or the recorded head extends the live gate branch as the reviewed result plus the pipeline's own later commits while the clean local checkout already sits exactly at it. A run that recorded its head with dirty source in its managed worktree (for example a Rebase that moved the head, then a Review fix agent killed mid-edit) is the third shape: when the run's own `refs/no-mistakes/recover/<run>` in the gate names exactly that recorded head and the managed worktree still sits there with that dirty source, recovery first commits the managed source on top of the head and anchors it under `refs/no-mistakes/recover-source/<run>`, then takes the head like any verified one, so the rebased commits land on the branch and the partial edit stays reachable. That source anchor is written only to the gate repository and is not fetched into the local checkout; read it with `git fetch no-mistakes refs/no-mistakes/recover-source/<run>` followed by `git show FETCH_HEAD`. A run whose terminalization could not observe its managed worktree at all (for example its head read timed out on a loaded host after Test failed on infrastructure) is the fourth shape: when that managed worktree is still retained exactly at the recorded head and clean, recovery makes the observation itself, anchors the head under `refs/no-mistakes/recover/<run>`, and then takes it like any verified one, whether the local checkout is still at the submitted head or already at that exact head. Whichever shape proves the head, a run that recorded dirty source in its managed worktree, including one whose head never moved (for example a Review fix agent killed mid-edit with no Rebase before it), first has that source committed on top of its recorded head and anchored under `refs/no-mistakes/recover-source/<run>` before custody returns; when the managed worktree no longer holds that source at the recorded head, no shape proves it. A run whose terminalization recorded its source as unreadable, or recorded none, has its managed worktree read by recovery itself: a dirty managed worktree at the recorded head is preserved the same way, a managed worktree that no longer exists holds no edit and does not block recovery, and a managed worktree that still exists but cannot be read at the recorded head refuses until it is made readable there or removed once anything it holds is saved. Status offers `recover_custody` for an unverified head only when one of these shapes proves it. Otherwise recovery never moves a worktree onto an unverified head; a behind or dirty worktree, a rebased head without that anchor and dirty-source record or a clean retained managed worktree, a missing review authority, or a moved gate branch stays `blocked_recover_unverified_head`.
When the local gate branch is exactly at a newer same-branch pushed binding and Git proves that an older terminal run's unpublished preserved head is its ancestor, branch synchronization selects the newer binding, including when the older run ended before it ever pushed with its head still at its submitted head and so recorded no target provenance; an older run that moved its head or recorded dirty source without target provenance, missing gate evidence, non-ancestor heads, or different or ambiguous target provenance remain blocked.
Fork configurations verify the configured fork URL and exact feature ref rather than assuming `origin`.
Dirty, in-progress, ahead, genuinely diverged, detached, wrong-branch, offline, changed-target, rewritten, deleted, legacy, or retired states fail closed without destructive recovery.
For ordinary synchronization, run `axi sync` only when structured output offers `next_action.code: sync`; process any blocked state instead of substituting reset, stash, merge, rebase, force, or branch replacement.

### Rewritten push target recovery

When a fresh check finds the configured push target no longer equals the persisted push binding and the bound head is not its ancestor (the branch was force-rewritten outside the pipeline), it reports `state: remote_rewritten` and `safety: blocked_remote_rewritten` and never adopts the rewrite on its own. Unless the PR is merged or closed, the next action is `continue_active_run` while the owning run is active, or `next_action.code: recover_remote_rewritten` with the exact command `no-mistakes axi sync --recover` once that run is terminal. A merged or closed PR gets no recovery action for a rewritten remote.

That recovery re-reads the live target, anchors the superseded pipeline head under `refs/no-mistakes/recover-rewritten/<run>/<push_generation>` in the worktree or, when only the gate has it, the local gate, confirms the live head did not change again, and then compare-and-swaps the persisted push binding (`pushed_head`, the run head, and `push_generation`) to the verified live head. It reports `recovered: true` with `recovery.source: remote_rewritten`, never changes the worktree, a branch, the gate branch, or the remote, and does not return custody. `--keep-local`, a merged or closed PR with a rewritten remote (no action is offered there), a dirty or changed invoking worktree, an unanchorable superseded head, a live head that moved again, or a binding, run, or configured push target that changed during recovery refuse without rebinding. For any terminal run with a push binding (published or custody-returned), `--recover` reports `recovered: true` only when this rebind commits for the run that still owns the branch, or when a fresh live check proves the binding already equals the live head. The latter remains an idempotent no-op for a custody-returned run even if its PR is merged or closed. An offline, deleted, advanced, changed, or otherwise unverified target refuses with `recovered: false`. A successful rebind exits `0` without a top-level `error`; any relation to the new binding, such as divergence, is reported in `branch_sync.note` and `next_action`. Afterwards, follow the ordinary `next_action` reported against the new binding.

### Published-rebase gate recovery

A custody-returned branch can later be rebased and force-with-lease pushed to its configured target. Its local head then diverges from the preserved gate lane, so an ordinary gate push correctly rejects it as non-fast-forward. Status reports `state: custody_returned`, `relation: diverged`, and `next_action.code: adopt_published` instead of directing another rejected `axi run`.

`axi sync --adopt-published` is the explicit recovery. It requires a clean exact checked-out branch, the same recovered lane at its recorded preserved head, and a live configured push target whose branch exactly equals local `HEAD`. It fetches that verified object into the local gate, preserves the old gate head under the run's recovery ref, then compare-and-swaps only the current lane. It never pushes to the configured target or changes the worktree. A missing, changed, or different target head, a changed gate lane, or changed local assumptions refuses without replacing the lane.

### Custody recovery

A run that goes terminal (cancelled, failed, handed off, or completed without a push stage) after moving the pipeline head leaves the branch `pipeline_owned`. Status offers `next_action.code: recover_custody` only when recovery can establish the same eligibility it will enforce: an equal or ahead local head proves the source locally and can create the local anchor when the gate is unavailable, but any existing gate recovery ref must still match the recorded head; importing a missing preserved head requires an exact run-specific gate anchor (or legacy commit evidence that can be anchored), a clean worktree, and either local ancestry or the content-preservation proof described below. The archive-backed keep-local exception has its own stricter proof below. An eligible state reports `safety: blocked_pipeline_owned_recoverable`, the run's terminal `pipeline.status`, and the exact `submitted_head`/`current_head`/`relation` ownership facts.
A run whose terminalization verifies that the managed worktree head never changed from the submitted head releases the branch instead: the terminal outcome, including cancellation, ends ownership; status reports `state: user_owned` with the same exact ownership facts and no `next_action`; the branch and head are immediately usable for any separately authorized delivery; and nothing blocks a direct push or PR.
Without positive evidence that the submitted head stayed unchanged, custody is not guessed away. Conflicting evidence, import cases with a dirty worktree, and genuinely divergent history retain manual-reconciliation guidance instead of being labeled as a missing preserved head. When a verified recorded head is absent from both the invoking worktree and an accessible local gate, with compatible recovery refs, status reports `safety: blocked_recover_preserved_head_missing` with `next_action.code: recover_custody` and `no-mistakes axi sync --recover --keep-local`: that flag is the operator's explicit choice to keep the current local head and discard the missing preserved commits. An unavailable gate remains blocked because absence cannot be established there. The archive-backed keep-local exception has its own stricter proof below.
While a run is still active, it reports `state: pipeline_owned`, the exact submitted/current heads and their relation, and `next_action.code: continue_active_run` with `no-mistakes axi status`, even when its head has not moved yet.
`--recover` verifies the run is terminal, anchors the preserved head under `refs/no-mistakes/recover/<run>` in the invoking repository, and stamps custody returned so a fresh run can start.
For equal or ahead worktrees where the preserved head is already locally reachable, recovery writes that anchor locally without requiring gate access. If the gate is available, an existing symbolic, non-commit, or mismatched recovery ref is conflicting evidence and recovery refuses without overwriting it.
For behind or diverged worktrees, recovery verifies the preserved head at the run-specific recovery ref in the local gate and fetches it into the anchor before moving or refusing. Legacy recorded heads that remain available as unreferenced gate objects are anchored before recovery continues.
A clean behind worktree fast-forwards.
A diverged worktree is adopted only when the preserved head provably carries every local change, proven by an executable three-way merge whose result is exactly the preserved head's tree.
When the local head exists only in the worktree and the preserved head only in the gate, status proves the relationship without importing anything (the objects are read through a throwaway union of the two object stores) and offers plain `--recover` only when recovery will succeed. If instead the local head already carries every change the preserved head made (the same three-way merge with the roles swapped), recovery anchors the preserved head, leaves the branch and worktree where they are, and returns custody at the local head; the preserved commits stay reachable at `refs/no-mistakes/recover/<run>`. A genuinely divergent pair, unrelated histories, a dirty worktree, or a conflicting recovery ref still refuse and keep both copies.
This covers a pipeline rebase onto a newer base without requiring the gate branch to advance to the preserved head.
Terminalization pins a verified unpublished pipeline head under a run-specific recovery ref, so recovery does not require the gate branch itself to have advanced. If the verified recorded head is absent from both the worktree and an accessible gate and the recovery refs are compatible, status still offers `recover_custody`, but the command is `--recover --keep-local` rather than taking that head. Plain `--recover` without `--keep-local` still refuses.
That adoption anchors the pre-recovery local head under `refs/no-mistakes/recover-local/<run>`, then moves the branch with Git operations that refuse on their own rather than after a preceding check: an atomic compare-and-swap on the branch ref, and a working-tree update that aborts instead of overwriting a modified or untracked file.
The proof is deliberately narrow and never uses patch identity, which discards hunk locations and whitespace and so cannot tell a genuine replay from a same-shaped edit elsewhere.
Anything it cannot decide - unlanded local commits, or a rebase whose fix rounds also rewrote your own lines - still refuses plain `--recover` with the anchor named, because only escalation can tell a deliberate pipeline fix apart from a dropped change. When the worktree is clean and that verified head is already pinned at `refs/no-mistakes/recover/<run>` in an accessible gate, status offers `no-mistakes axi sync --recover --keep-local`. The branch stays where it is. The pipeline commits stay at that ref and are not on the branch. An unverified terminal head is not offered that keep-local command.
A dirty worktree refuses with explicit choices.
When you explicitly keep a behind or diverged local head instead of taking the preserved head, `--keep-local` returns custody at the current head without touching the worktree and atomically points the gate branch at it. `--keep-local` is also the recovery when an accessible gate confirms that the verified recorded head is missing and the recovery refs are compatible: the operator is keeping the current local head and discarding those unpublished commits, so that missing object does not block the path. One `--keep-local` call releases the full stranded stack: genuinely missing heads are explicitly discarded, while still-available heads are anchored under their run-specific recovery refs first. Unverified or conflicting evidence on any run blocks the release before any custody stamp. If the gate branch moved independently, recovery first preserves that head under `refs/no-mistakes/recover-gate/<run>`; a conflicting pre-existing anchor makes recovery refuse, and a concurrent gate push wins the compare-and-swap and also makes recovery refuse.

A narrower archive-backed path handles a divergent later validation head that must be preserved but must not become the working result. First create the archive ref through a trusted preservation workflow, then explicitly bind that already-existing ref with `--bind-archive-ref`. Binding writes only an append-only recovery-archive record; it never creates, moves, fetches, or deletes a Git ref. The record snapshots the repository ID, lookup and evidence run IDs, branch, exact required working head, exact preserved later head, archive ref, and creation time.

Status uses the same `recoverySourceAvailable` classification as recovery and accepts this path only when exactly one record matches the selected terminal run, the clean checked-out branch remains at an exact submitted, reviewed, or successfully pushed required head, the later recorded head genuinely diverges, the raw archive ref is a non-symbolic commit at that exact later head, and the gate's run-specific recovery ref independently still pins it. The gate branch itself must be at either the required head or the preserved head. It revalidates the repository, run, branch, both full SHAs, archive ref, gate branch, and every existing recovery anchor before each action. Missing, moved, replaced, symbolic, malformed, cross-repository, wrong-run, wrong-branch, stale, hash-mismatched, or multiple records fail closed with `next_action.code: inspect_and_reconcile_manually`; similarly named branches, reflogs, loose objects, remote-tracking refs, and tags are never scanned or inferred as proof.

A verified archive plan reports its evidence in `branch_sync.recovery`, keeps `next_action.code: recover_custody`, and sets the command to exactly `no-mistakes axi sync --recover --keep-local`. That action leaves the worktree and local branch at `recovery.required_head`, leaves the divergent archive at `recovery.preserved_head`, and never merges, replays, fast-forwards, resets to, or otherwise selects the archived history. Running plain `--recover` against this plan refuses without adding an anchor or moving a ref.

For the alternative validation path and its refusal conditions, see [`no-mistakes rerun`](#no-mistakes-rerun); it is not offered for the archive-backed keep-local plan.
A recovered never-pushed run reports `state: custody_returned`; a recovered pushed run reports its ordinary classification against the last push binding, typically `local_ahead`.
On a `user_owned` branch, `--recover` is an idempotent no-op success: nothing pipeline-created exists to recover, and no file, ref, or database row changes.

### Continue validation of preserved terminal source

`axi sync --recover --continue --reason "validate preserved source"` explicitly accepts committed source into one fresh-validation successor of the current branch's terminal run.
The predecessor's status, source, steps, findings, rounds, decisions and launch receipt remain immutable while the repository stays registered; [`eject`](#no-mistakes-eject) removes that history with the repository record.
Initial acceptance requires the latest run on the current repository and branch to be terminal, neither completed nor custody-returned.
It requires the complete recorded pipeline with completed Intent and Rebase, no deliberately skipped required step, and the original bound launch selection and frozen policy.
A branch whose validation-only [authored lineage](#no-mistakes-axi-validate-authored) has not ended refuses, so that lineage never regains repair authority.
The lineage ends only when its newest authored child is terminal with its PR recorded merged or closed.
When that child ended with its PR still open, the daemon first reads the live PR state on the forge and records a merge or close, and a state it cannot read keeps the refusal.
Active parked CI adoption and conflict handback use their own operations.
This command accepts no caller-selected run or candidate SHA: the daemon resolves the run from the repository and branch itself.
A continuation successor is never adopted as a predecessor, so repair spending is counted across exactly one predecessor and its successor.
Use it without `--check`, `--keep-local`, `--adopt-published`, or `--bind-archive-ref`.

The source must be the run's clean managed checkout at the recorded head or a descendant, or the exact verified recovery anchor when the managed checkout is missing.
Initial acceptance of a missing checkout also requires a recorded clean-source observation bound to that commit.
A clean caller correction may be selected when it descends from the retained reviewed or published output and contains the complete retained terminal history.
Dirty, unreadable, contradictory, symbolic, or unbound source refuses; unavailable uncommitted files are never reconstructed from a commit.
When the caller remains at an original recorded head, its tracked and untracked edits remain untouched and are not adopted.
The exact candidate and tree, fresh clean retained-source observation, gate head and source anchor are bound in the appended adoption record.
An accepted clean observation is source provenance, not Review or terminal verification.

For a published predecessor, the current target/ref, publication generation, open PR identity, branch and public head must still match its binding.
Published terminal continuation currently requires GitHub PR identity verification.
Its live base must equal the freshly resolved validation base; a mismatch refuses rather than reviewing a different change range.
The successor explicitly inherits the public binding and generation, and a future authorized push advances that generation normally.
Acceptance performs no push, attestation update or check approval.

Acceptance atomically appends the source binding and creates a pending successor with its own fresh launch nonce and proof.
The successor's checkout is created and configured before acceptance, so a checkout that cannot be set up records no successor and leaves the predecessor to a repeated continuation.
The same model, effort and agent chain are freshly proved against the current trusted default-branch source under the frozen policy.
No Review, Test, CI-ready or terminal-verification authority is copied.
Intent, Rebase, full Review, Test and the remaining required gates execute afresh through the normal pipeline.
The successor pins the current trusted repository gates at acceptance; the predecessor keeps its original pin.
The predecessor-linked phase ledger includes actual manual and automatic fixes and dispatched attempts interrupted before a round was recorded.
Automatic repair capacity cannot exceed the original remaining allowance; an exhausted phase receives no renewed capacity.
A newly required phase without a recorded predecessor allowance receives zero automatic repairs.
A phase the predecessor never started spent nothing and keeps its configured allowance.
Further manual repairs require explicit gate decisions and remain recorded as additional spending.

The result reports `adopted_unvalidated`, the successor `run`, `predecessor`, exact `candidate` and `candidate_tree`, adoption ID, cumulative `phase_budgets` and whether validation started.
Use `axi status` and ordinary gate responses to inspect and drive the successor.
Branch synchronization and `--recover` then follow the successor; the adopted predecessor no longer holds the branch.
Unless the caller stood at the candidate, its commits stay pipeline-owned until the successor publishes them or `--recover` fast-forwards the branch to them, and [`no-mistakes rerun`](#no-mistakes-rerun) selects the candidate as the successor's unpublished head.
When a run's custody record cannot be read, branch synchronization holds the branch as `pipeline_owned` with `safety: blocked_custody_unreadable`, and recovery and rerun refuse.
An exact repeat returns the same durable child only while its identity and pending acceptance remain untouched.
It may start that pending child's first execution after rechecking source and launch provenance.
Changed, progressed, failed or cancelled successors refuse; the command never reopens the predecessor or silently reruns a terminal executor.
A later trusted-source change refuses reuse of the appended proof.

## no-mistakes axi logs

Show one pipeline step's recorded findings and log output.

```sh
no-mistakes axi logs --step review
no-mistakes axi logs --step review --full
no-mistakes axi logs --step review --run <id>
no-mistakes axi logs --step gate.test.mutation-budget
```

| Flag     | Type     | Default            | Description                                                                          |
| -------- | -------- | ------------------ | ------------------------------------------------------------------------------------ |
| `--step` | `string` | (none)             | Step name; required                                                                  |
| `--run`  | `string` | current-branch run | Run ID to inspect                                                                    |
| `--full` | `bool`   | `false`            | Show the complete summary and the entire log instead of the bounded summary and tail |

When `--run` is omitted, the run is resolved the same way as [`axi status`](#no-mistakes-axi-status): this branch's run, never another branch's.
With `--run <id>`, logs are read from exactly that run regardless of branch.
An unknown explicit run ID exits nonzero with `error: run "<id>" not found` instead of reporting that the current branch has no run.
When the step recorded findings, the output leads with its `summary` and a `findings` table whose descriptions are always complete, including after the step's gate was resolved.
If the recorded findings cannot be parsed, a `findings_error` field reports the parse error in their place and the step log still renders.
For `--step review`, a `follow_ups` table lists the non-blocking findings every review round of the run recorded as follow-ups, each once, with complete descriptions.
If the recorded follow-ups cannot be read, a `follow_ups_error` field reports the error in place of that table.
Without `--full`, the summary is bounded like the gate's and long logs show the last 40 lines; when either is cut, a help hint names the `--full` command, retaining the run ID when `--run <id>` selected the log.
Step logs include native subprocess agent lifecycle lines such as `codex started pid=4242`, `codex exited pid=4242 status=success`, and transient retry messages when the selected agent supports lifecycle events.
They also include fix-loop markers such as `auto-fix round 1/3 starting after round 1` and `user-fix round starting after round 2`.
`--step` accepts the nine core step names and valid repository gate names such as `gate.test.mutation-budget`. Use the exact gate name shown by `axi status`.

## no-mistakes axi rounds

Read the stored findings and decisions for every execution round of one step, in ascending round order.
This is a read-only export for local tools that need round history without depending on the SQLite schema.
It does not start or contact the daemon, run migrations, change a gate, or emit telemetry.

```sh
no-mistakes axi rounds --step review
no-mistakes axi rounds --step review --run <id> --json
no-mistakes axi rounds --step gate.test.mutation-budget --json
```

| Flag | Type | Default | Description |
| --- | --- | --- | --- |
| `--step` | `string` | (none) | Required core step or repository gate name |
| `--run` | `string` | current-branch run | Inspect exactly this run, including from outside a checkout |
| `--json` | `bool` | `false` | Emit JSON instead of TOON |

Implicit run selection follows [`axi status`](#no-mistakes-axi-status): this branch's active run, then its most recent run, never another branch's.
A detached HEAD requires `--run`.
An unknown run, an unrecorded step, an unreadable database, or malformed stored findings or decisions exits 1 rather than reporting a clean history.
A missing or invalid `--step` exits 2.
Errors produced by the query use `error` in the selected encoding; JSON errors also carry `schema_version`.
An existing step without recorded rounds succeeds with `rounds: []`.
There is no fallback to the step's latest findings and no pagination or truncation.
An active run's export is a snapshot; a subsequent call may include more rounds or a newly recorded decision.

### JSON contract (version 1)

The top-level keys are `schema_version` (currently `1`), `run_id`, `step`, and `rounds` (an ordered array).
Review exports also include `scope_decisions` when accepted decisions exist, using the [`--scope-decision-file`](#no-mistakes-axi-respond) record shape.
Each round has these fields:

- `id` and `step_result_id`: the stored round and owning step identities.
- `reviewed_head_sha` and `trusted_config_sha`: the recorded reviewed head and trusted configuration identity, or `null` when unavailable.
- `round`: the step-local round number; identify a round by `(run_id, step, round)`, not by finding ID alone.
- `trigger`: the recorded execution trigger, such as `initial`, `auto_fix`, legacy `user_fix`, `coverage`, `answer`, `handback`, or `retry`; consumers must allow new trigger values.
- `summary` and `findings`: the round's complete summary and array of finding objects, or `null` when absent.
  Finding fields are preserved, including optional fields and instructions; consumers must ignore unknown fields.
  TOON prints an integer outside ±(2^53−1) as a quoted decimal string to keep it exact; `--json` keeps it a number.
  An explicit empty findings array stays `[]` and does not mean that earlier findings were resolved.
- `selected_finding_ids`: IDs selected for fixing **after this round**, or `null` when no selection was recorded.
  `[]` is an explicit selection of nothing, distinct from no decision.
- `selection_source`: the recorded source (`user`, `auto_fix`, or `user_declined`), or `null`.
  An automatic selection does not mean the user declined the remaining findings.
  `user_declined` does not distinguish approve, skip, and abort; this export does not infer a verdict or whether a fix succeeded.
- `response_origin`: the recorded caller classification (`interactive`, `auto_yes`, or `unknown`).
- `user_findings`: the merged finding array dispatched after user edits or additions, or `null` when absent.
- `fix_summary`: the recorded fix result, or `null` when absent.
- `duration_ms` and `created_at`: recorded duration in milliseconds and creation time in Unix seconds.

Consumers should tolerate additive fields and new source/origin values; incompatible changes require a new `schema_version`.
The export excludes internal configuration snapshots and does not publish anything remotely, but finding descriptions, instructions and accepted scope can still contain private repository information.

## no-mistakes axi handoff

End the current branch's green CI monitor when handing its open PR to human reviewers:

```bash
no-mistakes axi handoff
```

The daemon accepts this only while the CI step is actively monitoring an open PR and has persisted `checks-passed` readiness (including trusted declared-no-CI readiness). Pending or failed checks, approval gates, and runs without an open PR are refused with guidance to continue with `axi run`. Successful handoff waits for the run to stop and records terminal `handed_off`, rendered as the `handed-off` drive outcome. It neither merges nor closes the PR, and it does not claim a merge occurred. The open/green check is a snapshot at the monitor evaluation. Like other branch-scoped mutations, it must be run from the repository's current branch.

Use `axi abort` to discard a run instead; its cancellation behavior is unchanged. Handoff is explicit and opt-in, not an automatic finish-on-green policy. If the run has already completed, no active monitor remains to hand off.

## no-mistakes axi refresh-pr

Publish a settled run's recorded Test approval exception in its existing open PR:

```sh
no-mistakes axi refresh-pr --run <id>
```

The explicit run ID is required and works from outside the repository.
The run must be the latest on its branch, settled as `completed`, `checks_passed` or `handed_off`, and have no active executor.
Its recorded push target, generation and head must still match the live PR and its existing native attestation.
A changed or closed PR, missing or ambiguous attestation, edited exception block, or concurrent body edit is refused.

The command publishes only `steps[].test_exception` and the human Test approval exception text.
It preserves author text, original scenario and failure history, and the configured-command waiver fields.
It starts no agent, validation, push or daemon, and changes no run state, evidence, spending or repair budget.
An unchanged repeat reports `updated: false`.
A write error or failed readback returns an uncertain outcome without automatically replaying the write; inspect the PR before deciding whether another call is appropriate.
The running daemon must support this command.

## no-mistakes axi abort

Cancel the active run for the current branch.
Active runs on other branches are left alone.

```sh
no-mistakes axi abort
```

If there is no active run, this succeeds as a no-op.

Pass `--run <id>` to cancel a specific run by its id instead of resolving the current branch:

```sh
no-mistakes axi abort --run <id>
```

`--run` does not need a repo, branch, or worktree, so it works from anywhere.
Use it to reap an orphaned CI monitor whose worktree was torn down before the PR merged - the run id is shown in `axi run` output and in the `axi` home view.
A `--run` id that is not currently active is resolved against the exact run's durable record rather than trusted blindly: a known already-terminal run returns an idempotent success carrying its terminal `run_status` with no fabricated new cancellation, a positively proven unknown id keeps the documented successful no-op with no fabricated state, and a run that is recorded as still nonterminal or cannot be read returns the nonzero terminal-unconfirmed contract.
When the daemon is not running, nothing can be cancelled and abort never starts one: the durable record alone decides the same three outcomes, and a recorded nonterminal run reports that cancellation could not be requested.
When the daemon is already running, `axi abort` can cancel an active run even if the global config file has become invalid, because it is not starting a fresh run.
Before cancelling an untouched pending [authored validation child](#no-mistakes-axi-validate-authored), the daemon verifies or preserves its exact candidate anchor in the registered gate, even if the original launch proof is now stale.
The child stays pending if the anchor cannot be proven, the request expires, or the caller disconnects before the cancellation is recorded.
A held CI repair ends the same way, and its evidence cleanup waits for a later finished run.
Abort also ends a held CI repair whose managed worktree cannot be read: the run is cancelled with no verified head, and anything left in that directory is preserved.
A head that can be read but not preserved still refuses, because cancelling would lose the source.
An abort that anchors a held CI repair's head but cannot record the cancellation leaves the run held with no writer, across a daemon restart too: CI adoption and `--reselect-publication` are refused, and repeating `axi abort` settles that same head.
The run's head is recorded only together with its cancellation, so until the abort settles the run keeps the head it last recorded and stays held, whether a live executor or the daemon ran the abort.
If restart retained a released CI handback but could not restore its executor, abort can still terminate that reservation after verifying its unchanged recorded publication binding and unresolved CI round, completed preceding steps, and absence of an executor, active writers, candidate or accepted follow-up.
That cancellation preserves source, receipts, findings, validation and decision history, actual execution spend and repair limits; it does not approve failed CI or allow the cancelled handback to resume.
Both abort surfaces report a completed cancellation only after the exact run positively confirms a terminal state within the bounded wait; success then includes the terminal `run_status`, and branch-scoped abort renders the refreshed `branch_sync` object and its exact next action, if any.
When terminal quiescence cannot be confirmed - the bounded wait expires, the wait is cancelled, or a status read fails - abort exits nonzero, states explicitly that cancellation was requested but terminal quiescence is unconfirmed, includes the last structured run state when one is available, and never claims `aborted: true` or presents user-owned or recoverable ownership guidance as authoritative; re-run the abort or watch `axi status --run <id>` until a terminal status is confirmed.
Pipeline-created commits remain preserved in the gate and a recoverable cancellation points directly to `no-mistakes axi sync --recover`; when the submitted head never moved, cancellation instead reports `state: user_owned` with no sync action.
While a run is active, do not use `axi abort` or `no-mistakes rerun` to go fix a finding yourself.
That cancels the pipeline's in-flight work and forces a full re-validation; use `axi respond --action fix` at the gate so the pipeline applies and re-checks the fix.

## no-mistakes axi retry

Continue a run that failed because an agent invocation itself failed, or because Test's dependency preparation failed for its environment, instead of starting the whole pipeline again.

```sh
no-mistakes axi retry --run <id>
```

An agent invocation failure is an error the agent call returned while its context was still live: a provider processing error, a usage or quota limit, a transport failure, or the agent process exiting.
The executor records that cause (`agent_invocation`) on the failed step when the step fails with that error.
A preparation environment failure (`preparation_environment`) is a [`commands.prepare`](/no-mistakes/reference/repo-config/#commandsprepare) run whose every failing part is the environment's: the engine's own cleanup of preparation changes hit its deadline, or the prepare command exited with its reserved code 75, and the restoration of earlier pending changes succeeded.
A prepare command that exits with any other code is a failure about the change, such as an invalid lock file, and records no cause.
That cause continues only a failed Test, and only when a carried Review approved exactly the run's head, so the continuation never tests a head Review did not approve.
A timeout, a cancellation, and every failure about the change itself - a review finding, a failing test or lint, a refused policy, a human decision at a gate - record no cause and are never retried; use [`no-mistakes rerun`](#no-mistakes-rerun) or address them first.

The retry starts a new run at the failed run's preserved head, so every correction the pipeline already committed is kept:

- The steps before the failed step are carried from the failed run, with their outcome and, for a carried Review, the head that Review approved. Their findings and fixes appear in the new run's output and PR body as recorded in the failed run.
- The failed step restarts from the beginning, with round trigger `retry`. A failed agent turn is never replayed, so a Review that failed during a fix round reviews the resulting head again in full before Test runs. Fixer commits the failed run never re-reviewed are flagged to that review together with the failed run's rounds, exactly as for a rerun.
- Every later step runs normally. Per-run skips of steps that never ran are kept.

The failed step must be Test or an earlier step, because Test's evidence and every later step's work are not kept after a run ends.
The new run inherits the failed run's intent byte for byte with its provenance, PR base branch, intent omission, closing references, open PR URL, Pi profile, and [release-cutoff pairs](#release-cutoff-environment); retry takes none of the flags that would change them.

`--run` names the failed run, as `axi status` shows it.
It does not select a run: the retried run is always the current branch's latest run, and a `--run` that names any other run is refused.
The retry refuses, changing nothing, unless every proof holds:

| Proof | Holds when |
| ----- | ---------- |
| `run identity` | `--run` names a run of the current repository and branch |
| `latest run` | no newer run exists on the branch |
| `no active run` | no run is active on the branch |
| `failed run` | the run's status is `failed`, not `cancelled` or `completed` |
| `unpublished run` | the run never pushed |
| `durable checkpoint` | the run's record holds one row per step of its pinned pipeline: completed or skipped steps, exactly one failed step, then steps that never ran |
| `eligible failure` | the failed step's recorded cause is an agent invocation failure, or a preparation environment failure in Test at exactly the head a carried Review approved; the refusal names the recorded cause |
| `reusable evidence` | the failed step is Test or an earlier step |
| `preserved head` | the run verified its final head when it failed, and the gate still keeps exactly that commit: its recovery ref when the pipeline moved the head, the submitted commit otherwise |
| `clean branch` | the working tree has no uncommitted changes |
| `matching head` | the local `HEAD` is exactly the preserved head; adopt it first with `no-mistakes axi sync --recover` |
| `compatible configuration` | the run has no verification plan, its Pi profile still resolves to the same model and effort, and the repository's gates, read from the freshly fetched trusted default branch, are the gates the run pinned. A carried Review also needs the same effective repository configuration as the trusted commit its rounds recorded, the same global configuration when its rounds recorded one, and the same agent and model that served each carried step (an `auto` agent is resolved first). The configuration is checked twice: once before the launch, and again against the configuration the new run actually loads, so a change between the two refuses the retry. The refusal names the changed setting |
| `review conversation` | a carried Review that recorded a question still has its question records on disk. They are copied into the new run for the reviewer and [publication under the conversation's PR-body contract](/no-mistakes/concepts/review-conversation/#the-pr-body); if they are gone, the retry is refused |

For the agent and model proof, configured reviewer fallbacks are eligible under
the base or later-round role that served the invocation, including coverage turns.
When an invocation recorded a configured model, that value must still match an
eligible candidate, including its provider prefix. Removing or changing that
candidate can therefore refuse the retry even when the reported model name is
unchanged.

Each refusal names the failed proof and points to `no-mistakes rerun`.
The new run records which run, step, and round it continues, the failed step's error, and the preserved head it started from.
Its run object shows that link as `retry_of`, and the failed run's run object names its continuation as `retried_by`; the new run's own outcome completes the trail.
A failed run is continued at most once.
Retry is never offered as an automatic next action: it runs only when you ask for it.
Like `axi run`, it then blocks until the next gate, CI-ready decision point, or final outcome, bounded by `--wait` (default `8m`).

| Flag | Type | Default | Description |
| ---- | ---- | ------- | ----------- |
| `--run` | `string` | (none) | ID of the failed run, which must be the current branch's latest run (required) |
| `--wait` | `duration` | `8m` | Maximum time to block before returning a structured reattach hint |

## no-mistakes eject

Remove the gate from the current repository.

```sh
no-mistakes eject
```

Removes the `no-mistakes` remote only when it has exactly one literal URL (as written in `.git/config`, before any `url.<base>.insteadOf` rewrite) inside this home's `repos` directory; any other remote, such as another no-mistakes home's gate in a shared `.git`, a remote you pointed elsewhere, or one with several URLs, is left in place.
It deletes the bare repo directory, cleans up worktrees, and deletes the database record (cascades to runs and steps).
It does not remove any legacy repo-local agent skill files left by older versions; current `init` installs the skill at user level instead.

## no-mistakes attach

Attach to the active pipeline run.

```sh
no-mistakes attach [--run <id>]
```

| Flag    | Type     | Default | Description                                           |
| ------- | -------- | ------- | ----------------------------------------------------- |
| `--run` | `string` | (none)  | Attach to a specific run ID instead of the active run |

Opens the TUI for the active run anywhere in the current repo. If `--run` is specified, attaches to that specific run regardless of branch. Unlike bare `no-mistakes`, this does not stay branch-scoped before falling back.

## no-mistakes rerun

Rerun the pipeline for the current branch.

```sh
no-mistakes rerun
no-mistakes rerun --intent "the revised user goal"
no-mistakes rerun --model openai-codex/gpt-5.4 --effort high
no-mistakes rerun --no-publish-intent
no-mistakes rerun --closes 95
no-mistakes rerun --pr-body-file ./pr.md
```

`--model` and `--effort` opt this new run into a [pinned Pi profile](/no-mistakes/reference/global-config/#per-run-pi-profiles), with the same precedence and validation as `axi run`. Omitting both retains current global-config behavior; a prior run's model pin is not inherited.

Starts a new pipeline run from the current gate branch, except when the latest
terminal run has a verified unpublished head whose custody has not been
returned: rerun then uses that preserved terminal head even if the gate branch
is stale. The command refuses instead of falling back to the gate branch when
the run-specific recovery ref is conflicting, invalid, or the recorded head is
unavailable. Use `no-mistakes axi status` and reconcile custody first in that
case.
When invoked from a clean worktree, `rerun` also refuses if that worktree's HEAD
differs from the selected gate or preserved head, before starting or superseding
any run. The error names both full commit SHAs;
inspect `no-mistakes axi status` and follow its custody guidance, then use
`no-mistakes axi run` to submit local commits. The refusal leaves both branches
unchanged; rerun never replaces its selected head with the caller's head.
The same check applies to `axi run`'s rerun fallback after an up-to-date push.
Dirty worktrees and callers without clean-head evidence, including TUI reruns,
retain the existing selection behavior.
If the selected prior run has explicit intent, rerun inherits it exactly by default;
otherwise it performs fresh intent inference. `--intent` supplies a new canonical
explicit intent in either case. Inherited intent keeps distinct rerun provenance;
an override is recorded as newly supplied explicit intent, while fresh inference
records the transcript source. Omission of the generated Intent section is always
inherited from the selected prior run; `--no-publish-intent` and the global
[`intent.publish_intent`](/no-mistakes/reference/global-config/#intent)
default can only add omission, never remove it. If another run is active on that branch, rerun
cancels it before starting over. Treat rerun as a between-runs action after a
failed or cancelled outcome; use `axi run` for separate local fixes, and do not
use rerun to bypass a gate. When the run failed only for a cause
[`no-mistakes axi retry`](#no-mistakes-axi-retry) accepts, retry continues it from
the failed step instead of repeating every completed step.

| Flag | Type | Default | Description |
| ---- | ---- | ------- | ----------- |
| `--intent` | `string` | (none) | Explicit intent overriding inherited intent or fresh inference |
| `--no-publish-intent` | `bool` | `false` | Keep the generated `## Intent` section out of the PR body for this rerun (adds to the inherited decision; tighten-only) |
| `--closes` | `string`, repeatable | (none) | Issue the PR fully resolves; adds to the [closing references](#closing-issues) inherited from the selected prior run |
| `--pr-title` | `string` | (none) | Replace the inherited [supplied PR title](#supplied-pr-title-and-description); used only if this rerun creates the PR |
| `--pr-body-file` | `string` | (none) | Replace the inherited supplied PR description from a file, or `-` for stdin |
| `--model` | `string` | (none) | Pi provider/model ID for an immutable [per-run profile](/no-mistakes/reference/global-config/#per-run-pi-profiles) |
| `--effort` | `string` | (none) | Pi reasoning effort for that profile; omitted fields inherit `agent_config.pi` |

## no-mistakes sync

Freshly verify and, with confirmation, safely move the invoking branch to an exact pipeline-owned push binding.

```sh
no-mistakes sync
no-mistakes sync --check
no-mistakes sync --yes
no-mistakes sync --recover
no-mistakes sync --recover --keep-local
no-mistakes sync --bind-archive-ref refs/heads/archive/<name>
no-mistakes sync --adopt-published
```

| Flag                 | Type     | Default | Description                                                     |
| -------------------- | -------- | ------- | --------------------------------------------------------------- |
| `--check`            | `bool`   | `false` | Verify and print the fresh plan without changing `HEAD`         |
| `-y`, `--yes`        | `bool`   | `false` | Apply an eligible guarded synchronization without an interactive prompt |
| `--recover`          | `bool`   | `false` | Return custody of a branch stranded by a terminal run with unpublished pipeline commits (a no-op when cancellation already released the branch), or perform `recover_remote_rewritten` |
| `--keep-local`       | `bool`   | `false` | With `--recover`: keep the current local head; never touches the worktree |
| `--bind-archive-ref` | `string` | (none)  | Bind one existing `refs/heads/archive/*` commit as exact keep-local recovery evidence without changing Git refs |
| `--adopt-published`  | `bool`   | `false` | Adopt a clean diverged local head into its stale gate lane only when the configured push target has that exact head |

Without `--yes`, apply prints the exact full-SHA plan and requires TTY confirmation; `--recover` and `--adopt-published` also prompt before their guarded changes. Rewritten-remote recovery confirms that it will anchor the superseded head and rebind the recorded push binding without moving the worktree. Archive binding is itself explicit, does not prompt, and cannot be combined with synchronization, recovery, or `--yes`.
A non-TTY apply or recovery refuses with a direct `--yes` hint.
The command uses the same service and safety contract as `no-mistakes axi sync`, including the guarded equivalent advance and custody recovery documented there; it never stashes, rebases, creates a merge commit, switches branches, deletes a branch, or updates an external remote.

## no-mistakes status

Show repo, daemon, active run, and relevant cached local-branch synchronization status.

```sh
no-mistakes status
```

Displays:

- Repo path, upstream URL, and fork URL when configured
- Gate path
- Daemon status (running, slow to answer, or stopped, and PID)
- Active run details: ID, branch, status, head SHA, start time

## no-mistakes runs

List recorded pipeline runs for the current repo.

```sh
no-mistakes runs [--limit <n>]
```

| Flag      | Type  | Default | Description                       |
| --------- | ----- | ------- | --------------------------------- |
| `--limit` | `int` | `10`    | Maximum number of runs to display |

Shows runs newest-first with branch, status (styled), short SHA, timestamp, and PR URL if set.

## no-mistakes eval

Inspect the locally collected review-case corpus before spending tokens, replay an explicit agent and model with isolated no-mistakes state and a throwaway worktree, and report finding-level scores, token cost, wall time, and the recall-versus-cost frontier. Eligible cases are collected automatically as runs finish; `eval capture <run-id>` collects one on demand; `eval miss ingest <run-id> --finding '<json>'` labels a confirmed post-PR miss (review passed green, later caught) as false-negative gold.

See [Evaluation toolkit](/no-mistakes/reference/eval/) for the local-only boundary, collection and retention, command flags, label policy, and reporting semantics.

## no-mistakes stats

Show historical usage stats across all repos.

```sh
no-mistakes stats
```

Displays total changes, rescued changes, rescue rate, reported and fixed mistakes, fixes by pipeline step, and the top repos by rescue activity.

Runs with [quota-aware routing](/no-mistakes/reference/global-config/#quota_routing) records also show the chosen agent order, candidate evidence, routing reason, and recorded mid-run switches. `--run <id>` limits that output to one run.

Use `--agents` for local, per-purpose agent performance aggregates: duration and the subprocess-vs-model time split, session mode, errors, the token totals (input, output, cache-read, cache-creation, fresh input, reasoning), and the model round-trip and tool-category activity histogram, with a `METRICS` coverage count that tells a real zero apart from missing instrumentation.
Use `--run <id>` to inspect the individual agent invocations for one run - including each invocation's per-round token deltas next to the adapter counters, tool-category breakdown, workload size, finding count, and fallback reason - plus the total time parked at approval gates; it implies `--agents`.
Pinned runs also print the requested [Pi profile](/no-mistakes/reference/global-config/#per-run-pi-profiles) above that table; `MODEL` there is served evidence, not the pin.
The combined Document/Lint invocation is labeled `housekeeping (document+lint)` and attributed to `document+lint`, making its shared duration and tokens explicit without adding a second agent call.
See [local telemetry](/no-mistakes/reference/environment/#what-stays-local-and-what-leaves-the-machine) for token definitions and missing-value semantics.
A `--agents` token total is all-or-nothing: it reads `-` for the whole purpose unless every invocation in it reported that field, so one failed round that reported no usage leaves the group's total unknown instead of silently under-counted.

```sh
no-mistakes stats --agents
no-mistakes stats --run <id>
```

This detailed performance evidence stays local in `state.sqlite`; it is not sent to telemetry.
The field definitions and their local/remote split are owned by [the environment reference](/reference/environment/#what-stays-local-and-what-leaves-the-machine).

## no-mistakes doctor

Check system health and dependencies.

```sh
no-mistakes doctor
```

Checks:

- `git` binary
- `gh` CLI (optional, needed for GitHub PR and CI steps)
- `az` CLI (optional, needed for Azure DevOps PR and CI steps)
- Data directory (`~/.no-mistakes/`)
- SQLite database
- Daemon status
- Agent runners: native binaries `claude`, `codex`, `grok`, `acli`, `opencode`, `pi`, `copilot`, and `agy` (Antigravity), plus the optional ACP bridge `acpx`
- ACP alias default binaries: `cursor-agent` plus `acpx` for `cursor`, and `devin` plus `acpx` for `devin`
- Effective global agent configuration, reported as `gate validation`; an unavailable configured runner is a failed check because the gate cannot validate without it
- Every configured [`forge_profiles`](/no-mistakes/reference/global-config/#forge_profiles) entry, reported as `forge <key>` (for example `forge github.com` or `forge github.com/owner`): the profile resolves and validates, its provider CLI is installed, and that CLI is authenticated for the profile's host
- Every configured [`provider_plugins`](/no-mistakes/reference/global-config/#provider_plugins) entry, reported as `plugin <name>`: that its command executable resolves

Uses indicators: `✓` (available), `–` (not found, optional), `✗` (problem detected).

The standalone runner rows inspect default binary names; each ACP alias row (`cursor`, `devin`) reports whichever of its command binary and `acpx` are missing.
The [Global Config Reference](/no-mistakes/reference/global-config/) owns ACP gate-validation availability and probing semantics.
Each validation run performs the authoritative agent resolution again after applying any trusted repository-level override.

`doctor` checks `gh`, `az`, and `origin` (Cursor Origin) availability, and that each configured [provider plugin](/no-mistakes/reference/global-config/#provider_plugins) command resolves (it does not run the plugin's handshake). [Provider Integration](/no-mistakes/guides/provider-integration/) owns the separate setup checks for GitLab, Forgejo, Bitbucket Cloud, Gitea, and the Azure DevOps extension and PAT.

`tea` stays docs-only like `glab`, `forgejo-axi`, and Bitbucket's env vars, rather than an active `doctor` check like `gh`/`az`: Gitea is almost always self-hosted, so a bare "`tea` not found" row would be a near-universal, low-value warning for the vast majority of users who have no Gitea instance at all.

## no-mistakes update

Update the installed binary and reset the daemon.

```sh
no-mistakes update
no-mistakes update --beta
no-mistakes update -y
no-mistakes update --force
no-mistakes update --when-idle
```

Downloads the latest release, verifies the SHA-256 checksum, atomically replaces the running binary, and resets the daemon when it is running or stale daemon artifacts exist so the new executable is picked up, preferring the managed service path (on macOS and Linux the newly installed binary's `daemon start` rewrites the service definition) and falling back to a detached daemon if service startup is unavailable or fails.
By default this installs the latest stable release.
Pass `--beta` to include prereleases and install the latest beta when one is newer than the current stable release.
Version discovery reads a `channels.json` manifest from the GitHub release-asset CDN (`releases/download/channels/channels.json`) so it does not consume the unauthenticated REST API rate limit. If the manifest is unavailable or invalid, the update fails without falling back to the REST API.
If the daemon is running from a different executable path, update still prompts before replacing it; pass `-y`/`--yes` to answer that prompt non-interactively.
If the daemon executable path cannot be determined, the update aborts before replacement.
If the daemon does not come back cleanly after a successful replacement, the command reports that failure.
With `--when-idle`, update installs the new binary and schedules the daemon restart for when no run is executing, instead of resetting it now.
When the running binary resolves into `/nix/store`, update prints that self-update is unavailable for Nix installs and exits without a version check; upgrade through Nix instead (see [Installation](/no-mistakes/start-here/installation/#nix)).
On macOS, removes the quarantine extended attribute.
[Daemon & Worktrees](/no-mistakes/concepts/daemon/#starting-and-stopping)
owns the active-run guard, the scope of `--force` and `--yes`, and recursive
validation-step containment.

Because `update` installs the latest official release binary, the replacement binary includes the default self-hosted telemetry host and website ID. Disable telemetry with `NO_MISTAKES_TELEMETRY=0`, or override the host and website ID with `NO_MISTAKES_UMAMI_HOST` and `NO_MISTAKES_UMAMI_WEBSITE_ID`.

Background update checks run automatically on each CLI invocation (except `update` itself and version queries `--version` / `-v`, which stay side-effect-free). If a newer version is available, a notification is printed to stderr. Suppressed for dev builds, for Nix-store installs, or when `NO_MISTAKES_NO_UPDATE_CHECK=1` is set.

## no-mistakes daemon start

Start the daemon, installing or refreshing the managed service when possible.

```sh
no-mistakes daemon start
no-mistakes daemon start --force
```

Prefers the managed service path and falls back to a detached daemon if service install or startup is unavailable or fails. If the daemon is already running, the command refreshes a stale macOS `launchd` or Linux `systemd` service definition and restarts through the managed service; if the definition is unchanged, it reports that the daemon is already running. That restart passes the same active-run guard as `daemon restart`, so `--force` is needed to refresh a definition while pipeline runs are active. [Daemon & Worktrees](/no-mistakes/concepts/daemon/#starting-and-stopping) owns the active-run guard, the scope of `--force`, and the startup readiness, timeout, fallback cleanup, and singleton lifecycle details.

## no-mistakes daemon stop

Stop the running daemon process.

```sh
no-mistakes daemon stop
no-mistakes daemon stop --force
```

[Daemon & Worktrees](/no-mistakes/concepts/daemon/#starting-and-stopping)
owns the active-run guard, the scope of `--force`, and recursive
validation-step containment.

This does not remove the managed service. A later `no-mistakes`, `no-mistakes daemon start`, `init`, `attach`, `rerun`, or `update` can start the daemon again through the same service manager when available, or as a detached daemon otherwise.
The retained managed service starts the daemon again at the next login; the stop output names it and points to `daemon uninstall`.

## no-mistakes daemon uninstall

Stop and remove the managed daemon service for the current `NM_HOME` instance: the macOS LaunchAgent, the Linux systemd user unit, or the Windows scheduled task.

```sh
no-mistakes daemon uninstall
no-mistakes daemon uninstall --force
```

Removes the LaunchAgent plist, the systemd unit file, or the scheduled task, and names it in the output. If no managed service is installed, it succeeds with a message saying so. It preserves application data and does not stop a detached daemon when no managed service exists. A later `daemon start` or a command that ensures the daemon is running can install the service again.

[Daemon & Worktrees](/no-mistakes/concepts/daemon/#starting-and-stopping) owns the active-run guard, the scope of `--force`, and recursive validation-step containment.

## no-mistakes daemon restart

Restart the daemon.

```sh
no-mistakes daemon restart
no-mistakes daemon restart --force
no-mistakes daemon restart --when-idle
```

Stops the current daemon and starts it again. This works whether the daemon is currently running or not.
With `--when-idle` and a running daemon, schedules the restart for when no run is executing instead, holding new gate pushes until then.
[Daemon & Worktrees](/no-mistakes/concepts/daemon/#starting-and-stopping)
owns the active-run guard, the scope of `--force`, and recursive
validation-step containment.

## no-mistakes daemon status

Check whether the daemon is running.

```sh
no-mistakes daemon status
```

Shows the PID if the daemon is running.
