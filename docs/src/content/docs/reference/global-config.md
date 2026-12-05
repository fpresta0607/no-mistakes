---
title: Global Config Reference
description: All fields for ~/.no-mistakes/config.yaml.
---

Global configuration lives at `~/.no-mistakes/config.yaml`. Set `NM_HOME` to relocate the config directory.

```yaml
# ~/.no-mistakes/config.yaml

agent: auto

acpx_path: acpx

forgejo_axi_path: forgejo-axi

acp_registry_overrides:
  local-gemini: node /opt/mock-acp-agent.mjs

agent_path_override:
  claude: /Users/you/bin/claude
  codex: /opt/homebrew/bin/codex
  grok: /Users/you/.grok/bin/grok
  rovodev: /usr/local/bin/acli
  opencode: /usr/local/bin/opencode
  pi: /usr/local/bin/pi
  copilot: /usr/local/bin/copilot

agent_config:
  codex:
    model: gpt-5.4
    effort: low

agent_args_override:
  codex:
    - -c
    - service_tier="priority"

ci_timeout: "168h"

step_quiet_warning: "10m"

agent_timeout: "30m"

review_agent_timeout: "30m"

test_agent_timeout: "30m"

daemon_connect_timeout: "3s"

branch_sync_remote_timeout: "60s"

gate_reconcile_interval: "2m"

gate_reconcile_timeout: "30s"

log_level: info

session_reuse: true

worktree_roots:
  /Users/you/src/my-repo: /Users/you/work/my-repo-runs

forge_profiles:
  github-personal:
    gh_config_dir: ~/.config/gh-personal
  github-work:
    gh_config_dir: ~/.config/gh-work
  gitlab-work:
    glab_config_dir: ~/.config/glab-work

provider_plugins:
  ssm:
    command: ~/bin/nm-ssm-plugin
    hosts: ["*.sourcemanager.dev"]

auto_fix:
  rebase: 3
  review: 0
  test: 3
  document: 3
  lint: 3
  ci: 3

ci:
  rerun_transient: 0
  revalidate_repairs: false
  review_bot_comments: on_failure # or: always
  rebase_behind: false
  carry_review_on_replay: false
  release_after_checks_pass: false
  required_reviews: []

rebase:
  strategy: rebase # or: merge

review:
  path_instructions: []

commit:
  fix_message: "chore(no-mistakes-{{.Step}}): {{.Summary}}"
  # branch_pattern: '^PROJ/([0-9]+)$'
  # branch_replacement: 'PROJ-${1}'
  # To use the captured identifier in the subject:
  # fix_message: "{{.Branch}}: {{.Summary}}"
  # trailers:
  #   - "Assisted-by: no-mistakes:{{.Agent}}:{{.Model}}"

intent:
  enabled: true
  threshold: 0.2
  slack_days: 3
  disabled_readers: []
  # publish_intent: false # Keep the generated Intent section out of PR bodies by default
  # check:
  #   mode: warn # off (default) | warn | reject
  #   terms: ["internal project label"]
  #   patterns: ['(?i)run-[a-z0-9-]+']

test:
  evidence:
    store_in_repo: false
    attach_media: true
    compact: true
    dir: .no-mistakes/evidence
    branch: no-mistakes/evidence
    commit_message: "no-mistakes: evidence for {{.Branch}} (run {{.RunID}})"
    retention: 336h
    max_runs: 200

providers:
  github:
    draft_pull_requests: false
  gitlab:
    draft_pull_requests: false
  bitbucket:
    draft_pull_requests: false
  azuredevops:
    draft_pull_requests: false
  origin:
    draft_pull_requests: false
```

## Fields

### agent

Default agent for all repos and setup-wizard suggestions. Can be overridden per-repo.

|         |                                                                                             |
| ------- | ------------------------------------------------------------------------------------------- |
| Type    | `string` or `string[]`                                                                      |
| Values  | `auto`, `claude`, `codex`, `grok`, `rovodev`, `opencode`, `pi`, `copilot`, `antigravity`, `cursor`, `devin`, `acp:<target>` |
| Default | `auto`                                                                                      |

`auto` resolves to the first supported native agent or ACP alias in this order: `claude`, `codex`, `grok`, `opencode`, `acli` with `rovodev` support, `pi`, `copilot`, `antigravity`, `cursor`, then `devin`.
`cursor` is an ACP alias for the `cursor` target with default command `cursor-agent acp`, and `devin` is an ACP alias for the `devin` target with default command `devin acp`.
With default paths, `auto` only selects an alias when both its command binary (`cursor-agent` or `devin`) and `acpx` resolve; `acp_registry_overrides.<target>` and `acpx_path` replace those respective defaults during availability checks.
`acp:<target>` uses the user-installed `acpx` binary to run an ACP target, for example `acp:gemini`; `acp:cursor` and `acp:devin` use the same default commands as `cursor` and `devin`.
Arbitrary `acp:<target>` agents are opt-in and are not considered by `agent: auto`.
The effective agent configuration must resolve to a runnable runner before a new validation gate starts.
If an explicit agent is unavailable, `auto` finds no native agent or ACP alias, or no fallback-list entry is available, the gate fails before its first pipeline step rather than reporting a partial command-only validation as passed.
`no-mistakes doctor` checks the global configuration, while every run repeats resolution after applying any trusted repository-level `agent` override.

You can also set an ordered fallback list:

```yaml
agent: [codex, grok]
```

The list is filtered to entries available to the daemon at run startup. By default, the first available entry becomes the primary agent; opt-in [quota-aware routing](#quota_routing) can reorder that resolved list.
After resolving `auto`, entries that resolve to the same ACP target are deduplicated in list order, so `cursor` and `acp:cursor` (or `devin` and `acp:devin`) provide one fallback and preserve whichever spelling appears first.
If no entry is available, the gate fails before its first pipeline step.
If a pipeline invocation fails because that agent process cannot start or exits with an error, no-mistakes retries that invocation with the next available fallback, except for an explicit [native safety refusal](/no-mistakes/reference/pipeline-steps/).
Fallback candidates share the invocation's existing bounded context and use only its remaining time; once that context expires or is cancelled, no further candidate is announced or started.
Structured findings and validation failures in an agent's returned output do not trigger fallback. A recognized Codex provider rejection of the requested structured-output schema does trigger fallback.

### acpx_path

Path to the user-installed `acpx` binary used for `agent: acp:<target>` and ACP aliases such as `agent: cursor` and `agent: devin`.

|         |          |
| ------- | -------- |
| Type    | `string` |
| Default | `acpx`   |

### forgejo_axi_path

Executable used for Forgejo PR and CI operations.

|         |               |
| ------- | ------------- |
| Type    | `string`      |
| Default | `forgejo-axi` |

A bare name is resolved from the daemon's effective `PATH`; an explicit path is executed directly. See [Provider Integration](/no-mistakes/guides/provider-integration/#forgejo) for setup and the [environment reference](/no-mistakes/reference/environment/#forgejo_base_url) for host and token configuration.

### acp_registry_overrides

Map an ACP target name to a raw ACP agent command.
When `agent: acp:<target>` matches an override key, no-mistakes runs `acpx --agent <command>` instead of `acpx <target>`.
ACP aliases use the same target keys. For example, `agent: cursor` and `agent: acp:cursor` resolve to the `cursor` target, so set `cursor` to override the default `cursor-agent acp` command; `devin` likewise overrides the default `devin acp` command.
Values are trimmed; a blank or whitespace-only value behaves as no override, so an alias keeps its default command.
Availability checks always resolve `acpx_path`. They also probe the executable named first in the effective non-blank raw command when it is a bare command name or clean absolute path. Relative, quoted, or escaped raw commands are not pre-probed; `acpx` executes them from the worktree. These checks do not invoke the ACP target or test its credentials.

|         |                     |
| ------- | ------------------- |
| Type    | `map[string]string` |
| Default | Empty               |

Example:

```yaml
agent: acp:local-gemini
acp_registry_overrides:
  local-gemini: node /opt/mock-acp-agent.mjs
```

For `devin`, an override is also the way to select a model slug from `devin models list` that Devin does not advertise over ACP, since [`agent_config.devin.model`](#agent_config) accepts only ACP-advertised ids:

```yaml
agent: devin
acp_registry_overrides:
  devin: devin acp --model <slug>
```

### agent_path_override

Custom binary paths for native agents.
When set, `no-mistakes` uses this path instead of looking up the binary on `PATH`.
ACP agents and aliases use `acpx_path` for the bridge; use `acp_registry_overrides` to replace a raw target command such as `cursor-agent acp`.

|         |                                   |
| ------- | --------------------------------- |
| Type    | `map[string]string`               |
| Default | Empty (uses default binary names) |

Default native binary names when no override is set:

| Agent      | Binary     |
| ---------- | ---------- |
| `claude`   | `claude`   |
| `codex`    | `codex`    |
| `grok`     | `grok`     |
| `rovodev`  | `acli`     |
| `opencode` | `opencode` |
| `pi`       | `pi`       |
| `copilot`  | `copilot`  |
| `antigravity` | `agy`      |

### agent_config

Model and reasoning effort per agent, in one common spelling. no-mistakes maps each field down to whatever mechanism that harness actually uses, so you no longer have to know each CLI's own flag.

|         |                                                                                     |
| ------- | ----------------------------------------------------------------------------------- |
| Type    | `map[string]{model, effort, quota_provider, lean_start}`                             |
| Keys    | `claude`, `codex`, `grok`, `rovodev`, `opencode`, `pi`, `copilot`, `antigravity`, `cursor`, `devin`, `acp:<target>` |
| Default | Empty (every harness keeps its own defaults)                                        |

```yaml
agent_config:
  codex:
    model: gpt-5.4
    effort: low
  claude:
    model: sonnet
    effort: high
  opencode:
    model: openai/gpt-5
  cursor:
    model: gpt-5
```

`effort` is one of `minimal`, `low`, `medium`, `high`, `xhigh`, `max`. The value is passed to the harness as written, so a level that harness does not implement is rejected by the harness itself rather than silently downgraded.

How each field maps:

| Agent             | `model`                                       | `effort`                          | Accepted effort levels                              |
| ----------------- | --------------------------------------------- | --------------------------------- | --------------------------------------------------- |
| `claude`          | `--model`                                     | `--effort`                        | `low`, `medium`, `high`, `xhigh`, `max`             |
| `codex`           | `-m`                                          | `-c model_reasoning_effort="…"`   | `minimal`, `low`, `medium`, `high`                  |
| `grok`            | `--model`                                     | `--reasoning-effort`              | whatever the selected reasoning model accepts       |
| `copilot`         | `--model`                                     | `--effort`                        | `minimal`, `low`, `medium`, `high`, `xhigh`, `max`  |
| `pi`              | `--model`                                     | `--thinking`                      | `minimal`, `low`, `medium`, `high`, `xhigh`, `max`  |
| `opencode`        | session `model` (needs `provider/model`)         | session model `variant`        | provider-specific                                   |
| `cursor`, `devin`, `acp:*` | `acpx --model`                       | not expressible                   | -                                                   |
| `rovodev`         | not expressible                               | not expressible                   | -                                                   |
| `antigravity`     | not expressible                               | not expressible                   | -                                                   |

`opencode` needs the `provider/model` form (for example `openai/gpt-5`) because its session API takes the provider and the model as separate fields; a bare model name is refused at config load rather than dropped.
OpenCode 2 receives both knobs in the model reference when the session is created; an effort-only profile resolves the location's default model first.
OpenCode 1 receives them in the session message.
Neither version receives model flags in the launch command, because `opencode serve` rejects them.

An entry may also declare `quota_provider`, the quota-axi provider ID used as routing input when `quota_routing.enabled` is on. It does not set a harness option. See [quota-aware routing](#quota_routing) for provider defaults, Pi's explicit-provider requirement, and account selection.

`rovodev` and `antigravity` have no mechanism no-mistakes can set - `acli rovodev serve` plus its REST session API take no model parameter, and the `agy` CLI parses flags strictly - so setting `model` or `effort` for them is a config error. An entry containing only `quota_provider` is valid. Reach for [`agent_args_override`](#agent_args_override) there if your build of the CLI accepts a flag. Reasoning effort is likewise unavailable for ACP targets: no-mistakes drives them through `acpx`, which exposes `--model` but no effort surface. acpx also accepts only the model ids a target advertises over ACP; for `devin` that is a subset of `devin models list`, and [`acp_registry_overrides`](#acp_registry_overrides) is the escape hatch for the rest.

`agent_config` is global-only. Like `agent_args_override`, it decides which model runs with your credentials, so an `agent_config` block in a repository's `.no-mistakes.yaml` is ignored. For first-class ACP aliases, `cursor` and `acp:cursor` share a profile, as do `devin` and `acp:devin`: the selected spelling's entry wins when both are configured; otherwise the other spelling's entry applies. This also applies to review-agent profiles.

**Precedence for unpinned runs.** `agent_args_override` wins. Opt-in [per-run Pi profiles](#per-run-pi-profiles) have a separate, immutable selection contract. If a raw flag already pins a knob natively - for example, `-m`, `--model`, or a `-c`/`--config` assignment whose exact key is `model` or `model_reasoning_effort` for Codex, plus the other harnesses' `--effort`, `--reasoning-effort`, or `--thinking` forms - then `agent_config` does not emit its value for that knob. Text such as `model=` nested inside an unrelated option's value is not a pin. Any knob the raw flags leave alone still comes from `agent_config`, so adding `agent_config` to an existing configuration never changes the arguments that configuration already supplied:

```yaml
agent_config:
  codex:
    model: gpt-5.4   # ignored: the raw -m below pins it
    effort: low      # applied: nothing raw pins reasoning depth
agent_args_override:
  codex:
    - -m
    - o3
```

#### lean_start

A `claude` entry may set `lean_start: true` to start each gate turn without your skill list and without the text that start hooks add, since the step's prompt already says what to do.
It is off by default, global-only like the rest of `agent_config`, and refused at config load for every other agent.

```yaml
agent_config:
  claude:
    lean_start: true
```

Each turn then gets `--disable-slash-commands`, which drops every skill and command, the repository's own included.
Claude Code has no switch for start hooks alone, so no-mistakes reads `claude plugin list --json` and `claude plugin marketplace list --json` before the turn and turns off, for that turn only, each enabled plugin that brings nothing but skills, commands and `SessionStart` hooks, through a `--settings` overlay that sets its `enabledPlugins` entry to false.
A plugin stays on when its manifest or its marketplace entry brings anything else: hooks for another event, hooks declared inline in its manifest, an MCP or LSP server, agents, or any key no-mistakes does not know.
Its folder is checked only at the default places Claude Code loads plugin parts from: a hook for any other event in `hooks/hooks.json`, or anything at `agents/`, `output-styles/`, `themes/`, `monitors/`, `bin/`, `workflows/`, `settings.json`, `.mcp.json` or `.lsp.json` keeps it on.
A part that a later Claude Code release loads from a new default folder is not seen until no-mistakes adds that folder to this list.
A plugin also stays on when any of these cannot be read, when its marketplace or its entry in that marketplace is missing or listed more than once, and when its id is installed more than once and any install brings more.
The step log names the plugins it turned off.
Every hook that guards tool use still runs: nothing stops hooks as a whole (`--bare`, `--safe-mode` or `disableAllHooks`), and a plugin with any hook but a start hook stays on.
A plugin turned off is off whole for the turn, so its start hook does nothing else either, such as writing environment for later shell commands through `CLAUDE_ENV_FILE`.

`claude plugin list` reads the project settings of the folder it runs in, so when the turn leaves those out, through [`disable_project_settings`](/no-mistakes/reference/repo-config/#disable_project_settings) or a `--setting-sources` in `agent_args_override.claude` without `project`, both reads run from an empty folder.
They run once per turn, whatever its retries, and take about a second each.

Two kinds of start text stay:

- A plugin that hooks session start and anything else keeps its start text, because turning it off would stop its other hooks too.
- A `SessionStart` hook in a settings file (user, project or local) keeps its text, because Claude Code merges the hooks of every settings file and no overlay can take one out.

When `agent_args_override.claude` passes its own `--settings`, no plugin is turned off, since a second `--settings` would replace yours, and when the plugins or their marketplaces cannot be listed the turn starts with them all.
The skill list goes in both cases.

### Per-run Pi profiles

Select a profile when creating a validation run, without editing global config:

```sh
no-mistakes axi run --intent "the user's goal" \
  --model openai-codex/gpt-5.4 --effort high
```

`--model` and/or `--effort` opt in. Each explicit field overrides
`agent_config.pi`; an omitted field inherits that global default. Both must
resolve to nonempty values before a run starts. Use a provider-qualified model
ID from Pi's catalog, not a bare name, URL, glob, or `:thinking` suffix.
Supported effort spellings are `minimal`, `low`, `medium`, `high`, `xhigh`, `max`.
Availability, authentication, and model-specific reasoning support remain Pi's
responsibility. For optional quota evidence at run start, see
[quota-aware routing](#quota_routing).

A pin applies to **every pipeline duty**, including reviewer and fixer roles.
The effective agent selection must be Pi-only (no `auto`, non-Pi fallbacks, or
non-Pi `review_agents`). Under the default trust policy, a nonempty `agent` in
the freshly fetched, trusted default-branch `.no-mistakes.yaml` replaces the
global scalar or fallback list for this check, just as it does for an ordinary
run. This lets one project opt into Pi profiles with trusted `agent: pi` while
other projects keep a global `agent: auto` or another global selection. When the
trusted project config does not select an agent, the global selection must itself
be Pi-only. If the trusted default branch enables `allow_repo_commands: true`,
the submitted branch instead becomes the source of any repository `agent`
override. Without that opt-in, an `agent: pi` that exists only on the submitted
feature branch cannot authorize the profile. Unreadable or malformed
submitted/trusted config refuses the profile. These checks run before any active
validation is cancelled. Pi role-specific model/effort values are superseded by
the run pin. Native `--model`, `--provider`, `--models`,
`--thinking` (including `--flag=value`), or `--` in
`agent_args_override.pi` conflict at launch: move defaults to `agent_config.pi`
rather than combining two selection mechanisms.

The daemon resolves the values once and stores `runs.pi_profile` atomically
with run creation. That field cannot be changed or cleared. Each invocation,
retry, fresh review, resumed fixer, and daemon recovery uses that pin; later
global model, effort, agent-chain, role, or raw selection-flag changes cannot
replace it. Recovery still enforces trusted repository policies and refuses
unusable configuration or a missing Pi binary rather than switching harnesses.
The pin fixes selection parameters, not provider credentials, model-catalog
contents, or other agent settings; credentials are never stored in it.

Reattaching with omitted flags preserves the existing pin. Explicit fields must
match it; a different profile requires a new run. The same rule binds nonce
replays and receipt claims. `rerun --model ... --effort ...` selects a profile
for a **new** run; without those flags a rerun uses current global configuration,
not its predecessor's pin. Existing runs and all callers omitting both flags
remain unpinned and keep the previous global-config behavior. Concurrent runs
hold independent pins without modifying shared configuration.

Structured AXI status and daemon run/receipt responses expose `pi_profile:
{model, effort}` only for pinned runs. `no-mistakes stats --run <id>` shows that
requested profile alongside per-invocation served-model and usage evidence;
a pin is not a claim that a provider reported usage. These values stay local,
not in remote analytics. The CLI checks daemon support before a fresh pinned
submission, so an older daemon cannot silently launch it without a pin.

### review_agents

Optional, **global-only** harness and model/effort overrides for the review loop.
Repository `.no-mistakes.yaml` cannot set these profiles; a matching
[`repository_overrides`](#machine-local-review-agents) entry in this file can
replace individual roles for one repository. Omitted roles keep the
normal `agent` selection and fallback chain; other pipeline steps are unchanged.

```yaml
review_agents:
  reviewer:
    agent: pi
    model: anthropic-vertex/claude-opus-4-8
    effort: max
  fixer:
    agent: pi
    model: google-vertex/gemini-3.8-flash
    effort: max
```

The role keys are `reviewer`, `fixer`, and their optional later-round overlays
`reviewer_after_round` and `fixer_after_round`. Each configured role requires one
explicit `agent` (the same harness names as `agent_config`; no `auto` or lists).
Model and effort are optional and inherit `agent_config` for that harness when
empty. Nonempty role values override that profile, but native
`agent_args_override` flags still win. Model availability, credentials, and
supported effort levels remain the harness/provider's responsibility.

Reviewer roles (`reviewer` and `reviewer_after_round`) also accept an ordered,
explicit `fallback` list. Each entry requires `agent` and accepts `model` and
`effort` with the same inheritance and native-argument precedence as the role:

```yaml
review_agents:
  reviewer:
    agent: codex
    fallback:
      - {agent: pi, model: openai-codex/gpt-5.4, effort: high}
```

Only recognized invocation-time provider quota exhaustion advances this list.
Launch errors, transient failures, invalid review output, timeouts and cancellation
do not. Each replacement receives the complete review prompt without a session,
inside the invocation's existing timeout. Subsequent review and coverage turns
using that role stay on its selected reviewer rather than retrying exhausted
candidates. The base and later-round reviewer roles have separate fallback chains.
If all configured reviewers exhaust their quota, review fails without approval.
The fallback log names both configured candidates, including same-harness profiles.
See [local invocation evidence](/no-mistakes/reference/environment/#what-stays-local-and-what-leaves-the-machine)
for the recorded identities.
An OpenCode turn that ran tools, or whose tool activity is unknown, cannot fall
back to a fresh reviewer session.
These candidates are independent reviewer instances and never fall back to the
writer or fixer implicitly. `fallback` is operator-only, does not use quota routing,
and accepts neither nested fallback lists nor `after_round`; fixer roles reject it.

#### Later-round role overrides

`reviewer_after_round` and `fixer_after_round` are opt-in overlays for long
review loops, where the first pass is worth a stronger tier and later rounds are
mostly re-checking a fix the stronger model already prescribed. Each takes the
same `agent` / `model` / `effort` fields plus `after_round`: the number of
leading rounds that stay on the base role. `after_round` defaults to `1`, so the
overlay takes over from round 2.

`reviewer_after_round` is the review step's recheck model.
The first review round runs on `reviewer`, and with the default `after_round` every later round runs on `reviewer_after_round`.
The rereview of a repair only checks the earlier findings against the repair and judges the lines the repair changed (see the [Review step](/no-mistakes/reference/pipeline-steps/#review)), so a faster tier fits it.
The role follows the round number, and round numbers carry on through a restart, so some later rounds review in full on `reviewer_after_round` too, such as the answer round of a [review conversation](/no-mistakes/concepts/review-conversation/) and the first round after a CI repair restarts Review.
The [Review step](/no-mistakes/reference/pipeline-steps/#review) lists every later round that reviews the whole branch.
Pick a tier that can carry those full reviews.
When `reviewer_after_round` is unset, every round runs on `reviewer`.
A [launch selection](/no-mistakes/reference/cli/#launch-selections) can name a recheck chain for one run.

```yaml
review_agents:
  fixer:
    agent: pi
    model: anthropic-vertex/claude-opus-4-8
  fixer_after_round:
    agent: pi
    model: google-vertex/gemini-3.8-flash
    after_round: 2
```

Rounds 1 and 2 above run on the `fixer` profile; round 3 and every later round
run on `fixer_after_round`. The direction is yours: point the overlay at a
cheaper tier to stop long loops from spending at the top tier, or at a stronger
one to escalate a loop that is not converging.

Without these keys nothing changes - every round runs on the role it runs on
today. They only select the harness for a round; they never change how many
rounds happen, and `auto_fix` plus the gate remain the only things that bound
the loop. The overlay applies to a round the pipeline numbered; an invocation
outside a numbered round keeps the base role. Only the base roles accept plain
`agent` / `model` / `effort` - setting `after_round` on `reviewer` or `fixer`, or
a value below 1, is a configuration error. Because a later-round fixer may be a
harness that cannot resume sessions, fixer session reuse is reported for every
fixer a run can use: configuring a non-resumable `fixer_after_round` turns fix
turns cold for the whole run rather than handing round 3 a session it cannot
resume. `no-mistakes stats --run <id>` shows the agent and served model per
invocation alongside its round, so which tier served which round is visible
after the fact.

Both roles can use the same harness with different models. Reviews and rereviews
always run fresh; only review fixes reuse the fixer's session when
`session_reuse` is enabled and the fixer supports it. These settings do not
select the agents repairing tests, documentation, or CI. An opt-in
[per-run Pi profile](#per-run-pi-profiles) supersedes these role values for
that run. Eval capture strips these profiles so replay candidates remain
authoritative.

### agent_args_override

Extra CLI flags to pass to each native agent.
Use this for anything [`agent_config`](#agent_config) does not cover - service tier, permission mode, profiles, or any other flag the underlying agent supports - and as the escape hatch for a harness whose model or effort flag no-mistakes cannot map. For model and reasoning effort on a mapped harness, prefer `agent_config`: one spelling instead of seven.

|         |                                                           |
| ------- | --------------------------------------------------------- |
| Type    | `map[string][]string`                                     |
| Keys    | `claude`, `codex`, `grok`, `rovodev`, `opencode`, `pi`, `copilot`, `antigravity` |
| Default | Empty (no extra flags)                                    |

User-supplied flags are normally inserted ahead of no-mistakes' managed flags, so your choices usually take precedence. Security suppression selected by trusted [`disable_project_settings`](/no-mistakes/reference/repo-config/#disable_project_settings) may be placed first while preserving a compatible operator pin. A few flags are reserved because no-mistakes depends on them to communicate with the agent - setting any of these returns a config error on load:

| Agent      | Reserved flags                                                                                              |
| ---------- | ----------------------------------------------------------------------------------------------------------- |
| `claude`   | `-p`, `--print`, `--verbose`, `--output-format`, `--json-schema`, `-r`, `--resume`, `--session-id`, `-c`, `--continue`, `--fork-session` |
| `codex`    | `exec`, `resume`, `--resume`, `--session`, `--session-id`, `--thread`, `--thread-id`, `--last`, `--json`, `--color` |
| `grok`     | `-p`, `--single`, `--prompt-file`, `--prompt-json`, `--output-format`, `--json-schema`, `-r`, `--resume`, `-c`, `--continue`, `--fork-session`, `--session-id`, `--system-prompt-override`, `--system-prompt`, `--rules`, `--append-system-prompt`, `--agent`, `--agents`, `--verbatim`, `--no-subagents`, `--no-auto-update`, `--cwd`, `--restore-code`, `--worktree`, `--worktree-ref` |
| `rovodev`  | `rovodev`, `serve`, `--disable-session-token`                                                               |
| `opencode` | `serve`, `--hostname`, `--port`, `--print-logs`                                                             |
| `pi`       | `--mode`, `--no-session`, `-c`, `--continue`, `-r`, `--resume`, `--session`, `--session-id`, `--fork`     |
| `copilot`  | `-p`, `--prompt`, `--output-format`, `--no-color`                                                          |
| `antigravity` | `--dangerously-skip-permissions`, `--print`, `--json-schema`, `--output-format`, `--conversation`, `-c`, `--continue` |

For structured `codex` runs, no-mistakes also appends its own `--output-schema <tempfile>` after your overrides. Treat that flag as managed even though config validation does not currently reject it.

The selected Codex profile/model's provider must accept that schema. A recognized provider schema rejection lets the next eligible configured fallback agent take over. Without one, the run stops with `codex structured-output incompatibility` and preserves the provider diagnostic. The Codex schema incompatibility is not retried by the adapter or by automatic crash retries. A Review or Test analyzer rerun restarts the agent chain, so Codex may be called again and fail fast before the fallback runs. Review is neither skipped nor retried without the schema. Select a compatible Codex profile/model or configure a different agent route, then rerun the pipeline so review can complete. A profile that works for plain prompts, such as Rebase, can still reject structured review requests.

The Claude, Codex, Grok, Pi, and Antigravity session-control forms are reserved so no-mistakes can keep review-loop conversations deterministic: review turns stay session-free while the fixer keeps its own isolated durable session.

Smart defaults:

- For `claude`, supplying `--permission-mode` (or `--dangerously-skip-permissions`) suppresses the default `--dangerously-skip-permissions`.
- For `codex`, supplying `--ask-for-approval`, `--sandbox`, or `--dangerously-bypass-approvals-and-sandbox` suppresses the default `--dangerously-bypass-approvals-and-sandbox`.
- For `grok`, supplying `--permission-mode` or `--always-approve` suppresses the default `--permission-mode bypassPermissions`. No model flag is added: Grok uses its current configured default unless you explicitly set `-m` or `--model`.
- For `antigravity`, supplying `-t` or `--print-timeout` suppresses the default `--print-timeout 24h`.

Permission and sandbox flags affect the underlying agent, but they do not disable no-mistakes' pipeline prompt steering.
Pipeline agents are still told to keep intentional writes inside the worktree and avoid mutating system state outside it.

Example:

```yaml
agent_args_override:
  claude:
    - --model
    - sonnet
    - --permission-mode
    - acceptEdits
  codex:
    - -m
    - gpt-5.4
    - -c
    - service_tier="priority"
    - -c
    - model_reasoning_effort="low"
  grok:
    - --reasoning-effort
    - high
  rovodev:
    - --profile
    - work
  pi:
    - --provider
    - google
```

Do not put a model flag under `opencode` here: these flags go to `opencode serve`, which exits with usage on an unknown option. Use `agent_config.opencode.model` instead.

For Codex, `service_tier` and reasoning effort tune different things: `service_tier` selects the speed or priority lane, while reasoning depth is what [`agent_config`](#agent_config)'s `effort` sets (as `-c model_reasoning_effort`). no-mistakes reloads global config while setting up each run, so edits made before `no-mistakes axi run` apply to that run. An opt-in [per-run Pi profile](#per-run-pi-profiles) still keeps its pinned model and effort for that run's lifetime. For repeatable profiles, use separately initialized `NM_HOME` directories; each has its own `config.yaml` and no-mistakes state.

### forge_profiles

Optional machine-local routing for repositories that use different GitHub or GitLab identities. Keys are the raw host tokens recorded in the repository remote, including SSH aliases such as `github-personal`. A `gh_user` profile key may also name one repository owner as `host/owner`. Each entry must set exactly one provider config directory, or select a signed-in GitHub login with `gh_user`:

```yaml
forge_profiles:
  github-personal:
    gh_config_dir: ~/.config/gh-personal
  github-work:
    gh_config_dir: /Users/you/.config/gh-work
  gitlab-work:
    glab_config_dir: ~/.config/glab-work
    expected_login: team-bot
  github.com/remicaesar:
    gh_user: remicaesar
```

Paths must be absolute or begin with `~/`; environment variables and other shell expansion are not supported. Host keys are case-insensitive.

`forge_profiles` is read from the global config only. Repository config, including the pushed branch's `.no-mistakes.yaml`, can never add, select, or change a profile, because a profile decides whose credentials the run executes with.

When a repository matches a profile, no-mistakes validates it before starting the pipeline and applies an immutable environment to every subprocess in that run: built-in provider commands, custom shell commands, agents, managed agent servers, and the run's Git commands together with any hooks or credential helpers they spawn. A GitHub profile sets `GH_CONFIG_DIR` (or, for a `gh_user` profile, the selected login's token, described below) and removes higher-precedence GitHub token, host, and repository variables; a GitLab profile does the equivalent for `GLAB_CONFIG_DIR` and GitLab variables. The explicit [CI adoption publication selection](/no-mistakes/reference/cli/#no-mistakes-axi-respond) is a temporary exception to that environment, not a change to `forge_profiles`. The daemon process environment is never changed.

Each selected GitHub config directory (`gh_config_dir`) must contain the target host and exactly one account for it, with that account active. A selected GitLab config must contain the target host. An optional `expected_login` pins the account name the profile must be signed in as; resolution fails closed when the config's active login differs or is missing, so a swapped or re-authenticated config directory can never route a run through the wrong account. It carries an account name only, never credentials. `no-mistakes doctor` validates every configured profile and its online authentication.

#### Choosing one of several gh accounts with `gh_user`

When one gh configuration holds several accounts for the same host, `gh_user` selects one of them by login without a separate config directory or SSH alias. Key the profile by `host/owner` so it applies only to repositories that owner holds:

```yaml
forge_profiles:
  github.com/remicaesar:
    gh_user: remicaesar
```

At run setup, no-mistakes runs `gh auth token --hostname <host> --user <gh_user>` once, against the ambient gh configuration, and gives that token to every subprocess in the run as `GH_TOKEN` (`GH_ENTERPRISE_TOKEN` on a GitHub Enterprise Server host). The other GitHub token, host, and repository variables are removed as for any GitHub profile. gh prefers that variable over its active account, and `gh auth git-credential` returns it, so HTTPS pushes through the gh credential helper authenticate as the same login. The token is held in memory for the run only: it never appears in arguments, logs, files, or the run record, and a recovered run reads it again. A profile never stores a token itself.

If gh has no token for that login on the host (the login is unknown or signed out), the run fails at setup with the gh error; it never falls back to the active account. `gh_user` cannot be combined with `gh_config_dir`, `glab_config_dir`, or `expected_login` (the login it names is already the pin).

An owner-scoped key is looked up before its plain host key, and a repository whose owner has no scoped key falls back to the plain host key, so existing host-keyed profiles keep working unchanged. An owner-scoped key never activates routing for other owners: with only `github.com/remicaesar` configured, repositories other owners hold on `github.com` keep ambient authentication. Owner-scoped keys are supported for `gh_user` profiles only.

Profile activation is provider-specific and fail-closed: after at least one plain host-keyed GitHub profile is configured, a GitHub repository must match a GitHub profile; GitLab remains ambient unless a GitLab profile is also configured, and vice versa. With no `forge_profiles`, provider detection and ambient CLI authentication behave exactly as before.

For a GitHub fork, no-mistakes considers both the parent and fork remotes. A match on either side is sufficient. If one side matches an owner-scoped key and the other only a plain host key, the owner-scoped profile wins, so a contributor's fork owner selects the account that pushes to the fork and opens the PR. Otherwise, if both match, they must select the same account: the same effective provider config directory, the same `expected_login` pin, *and* the same `gh_user`. Otherwise startup fails as ambiguous, so two host tokens sharing a config directory while pinning different logins can never silently resolve to one of them. Fork PR topology itself is unchanged.

Deliberate scope boundaries, so profiles never duplicate what other layers own:

- **Commit identity stays with Git.** Author and committer for pipeline fix commits come from the effective Git configuration (for example remote-keyed `includeIf` sections), which resolves naturally inside run worktrees. Profiles carry no name/email fields.
- **Two accounts on the same host are distinguished by remote host token or repository owner.** Either give each account its own SSH alias (`github-personal`, `github-work`) and key a profile per alias, or key GitHub profiles by `host/owner` with `gh_user`; a profile cannot disambiguate two accounts behind one identical remote URL.
- **Executable selection stays with the machine.** Which `gh`, `glab`, or `git` runs is owned by `PATH` and the existing command resolution, not by profile configuration.
- **Credential-helper context stays with Git configuration.** Profiles point at provider CLI config directories or name a login, and never model or store credential material; credentials remain in the CLI's own store, and a `gh_user` token is only read from it for the run.

### provider_plugins

Optional machine-local PR and CI support for hosts no-mistakes does not ship a provider for, such as a company-internal forge or Google Cloud Secure Source Manager. Each entry names an AXI-shaped CLI that implements the [provider plugin protocol](/no-mistakes/reference/provider-plugin-protocol/) and the hosts it serves:

```yaml
provider_plugins:
  ssm:
    command: ~/bin/nm-ssm-plugin
    args: ["--location", "us-central1"]
    hosts: ["*.sourcemanager.dev"]
    timeout: 2m
    draft_pull_requests: false
```

| Key | Required | Meaning |
| --- | --- | --- |
| `command` | yes | Executable to run. A bare name is resolved from the run's `PATH`; a path must be absolute or begin with `~/`. Relative paths are refused because plugins run with the run worktree as their working directory. |
| `args` | no | Arguments passed verbatim on every invocation, before the subcommand words (`<command> <args...> pr view 7 ... --json`). PR bodies travel in a private `--body-file`, never in argv, so they never appear in a process listing. |
| `hosts` | yes | Host patterns the plugin claims: an exact host name or SSH alias as it appears in the remote, or `*.<domain>` for any subdomain (not the apex). No scheme, port, path, or user. |
| `timeout` | no | Bound for one plugin invocation (Go duration). Defaults to `2m`. |
| `draft_pull_requests` | no | Passes `--draft` to `pr create`. Defaults to `false`. |

Names are 1-63 lowercase letters, digits, `-`, or `_` and must not reuse a built-in provider name. A run's provider shows up as `plugin:<name>`.

Selection happens per run, before built-in detection and forge profiles: the remote's literal host token is matched first, then its SSH `HostName` resolution. An exact pattern beats a wildcard, and a longer wildcard beats a shorter one. Two plugins (or one plugin twice) may not list the same pattern, and a host that a [`forge_profiles`](#forge_profiles) entry claims may not also be claimed by a plugin; both are configuration errors. Because a forge profile matches the remote's literal host while a plugin also matches its SSH `HostName`, an overlap that only appears after alias resolution (a profile keyed by an SSH alias whose `HostName` a plugin claims) is refused when the run starts, with an error naming both.

`provider_plugins` is global-only. A plugin runs with your credentials for every repository on its hosts, so a repository `.no-mistakes.yaml` can never add, change, or redirect one; a `provider_plugins` block there is ignored.

Plugins run through the same environment as built-in provider CLIs (the daemon's login-shell environment plus any forge-profile overlay) with the run worktree as the working directory. A plugin whose `status` exits non-zero (for example, not authenticated) makes the PR and CI steps skip with its message, reported under `run.automatic_skips`; a plugin that breaks the protocol (unreadable output, wrong protocol version, timeout) fails the step instead, in its `status` handshake or in any later call (a timeout during the CI step's repeated polls or log retrieval is handled like any failed read instead). `no-mistakes doctor` lists configured plugins and checks that each command resolves; it does not run the plugin, because the handshake is per repository.

### ci_timeout

How long the CI step waits for provider CI status to settle before giving up, and how long it keeps monitoring an open PR after every check is green.

|         |                                                 |
| ------- | ----------------------------------------------- |
| Type    | `string` (Go duration, or an unlimited keyword) |
| Default | `168h` (7 days)                                 |

Accepts any Go `time.ParseDuration` string: `30m`, `2h`, `4h30m`, etc.

This is an idle timeout, not an absolute deadline: every time the base branch advances, the monitor re-arms it.
So an actively-updated green PR keeps its monitor no matter how long it stays open; under [`ci.release_after_checks_pass`](#cirelease_after_checks_pass) that watch ends at the checks verdict instead.
If it later develops an actual merge conflict (on GitHub, GitLab, Forgejo, Azure DevOps, Cursor Origin, or a provider plugin declaring `mergeable_state`), the CI auto-fix path rebases it, revalidates from Review because rebasing cannot prove continuity with the reviewed head, and publishes it through Push.
A clean behind PR needs no command, except on GitHub when the base requires up-to-date branches (`mergeStateStatus: BEHIND`): that PR waits for a human to bring it up to date, unless [`ci.rebase_behind`](#cirebase_behind) is on.
A genuinely idle/abandoned PR still parks at an approval gate after the timeout elapses.
[Daemon & Worktrees](/no-mistakes/concepts/daemon/#crash-recovery) owns automatic parked-gate reconciliation and its refusal and handback exceptions.

Set it to `unlimited` (`none`, `off`, and `never` are accepted aliases), `0`, or any non-positive duration to disable this timeout. A run still ends when the PR is merged, closed, or declined, when green monitoring is explicitly handed off, or at readiness under `ci.release_after_checks_pass`. You can end it explicitly with `no-mistakes axi handoff` or cancel it with `no-mistakes axi abort --run <id>`.

Legacy alias: `babysit_timeout`.

### step_quiet_warning

How long a running or fixing step can go without recorded step-log or native-agent lifecycle activity before AXI status marks the step as quiet.

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | `10m`                  |

Accepts any positive Go `time.ParseDuration` string: `30s`, `5m`, `1h`, etc.
Non-positive values are ignored and keep the default.

This is observability only.
It does not cancel the step, change auto-fix behavior, or mark the run failed.
AXI renders the quiet signal in the `active_steps` table as part of `last_activity`, for example `quiet 12m3s ago: codex started pid=4242`.
For older active runs that do not yet have activity rows, AXI falls back to the step log file's modification time.

### agent_crash_retries

Opt-in automatic retries of an agent-crashed Review, Test, Document or Lint step in the **same live run**. Completed steps stay completed. Set `agent_crash_retries: 1` to allow one additional attempt; the default `0` preserves the existing failure behavior.

|         |                  |
| ------- | ---------------- |
| Type    | integer          |
| Range   | `0`–`3`          |
| Default | `0` (disabled)   |

Agent process exits and agent invocation timeout cuts qualify, never a real finding, test verdict, configured-command failure, Git error, or cancellation. Typed terminal provider signals, including authentication/access-denial errors and quota exhaustion, stay terminal. Adapters that give no typed terminal signal (Pi, Grok) can have an auth or quota failure retried up to `agent_crash_retries` times before failing with the original diagnostic. Existing adapter and analyzer formatting retries run first; exhausted adapter-transient failures and Claude's native structured-output retry exhaustion stay terminal. Each additional attempt must still produce a valid result; a crash is never a pass.

Eligible validation steps also pin their freshly resolved diff base across the live run: a later fetch that changes that base fails before invoking another agent, even if the run's recorded previous-push SHA did not change. A full restart at Review establishes a new base pin.

Before retrying, the executor proves that the run and worktree head SHA, recorded base SHA, effective configuration, completed-step records/rounds and evidence-file hashes still match their pre-attempt snapshot. The worktree must be clean before and after the attempt, including untracked and ignored files. Missing or changed proof refuses the retry and fails normally: no in-run restart is attempted; start a fresh run for full validation from step 1. Partial edits, commits or evidence from a crashed attempt are never silently discarded or certified. The log records the `agent_invocation` retry or proof refusal; an exhausted retry still fails with its agent diagnostic.

A hang cut by the default invocation budget can qualify. A non-default agent timeout, or any configured still-working cap, disables timeout-based crash retries; the shipped timeout values and Document's default still-working cap count as unconfigured even when the generated config writes them explicitly. Process exits can still qualify. Test budget cuts that already park for an operator decision remain parked, not automatically retried.

Fix rounds, review-answer/coverage continuations, conflict resolution, custom gates, Intent and Push/PR/CI delivery are not replayed or retried. This budget is separate from `auto_fix`, is not replenished by approval rounds, and is disabled for the remainder of a run resumed after daemon recovery; a later agent crash fails that step normally. It does not continue a terminal run: [`axi retry`](/reference/cli/#axi-retry) is the separate manual continuation, using the shared `agent_invocation` cause and its own checkpoint proofs. Timeout cuts do not acquire that cause, and parser rejections remain terminal. It is global-only: repository config and environment variables cannot enable it.

### max_concurrent_runs

Opt-in cap on how many pipeline runs execute at once on this machine. When the cap is reached, newly submitted runs wait in the queue in submission order with their run row pending, and start as running runs finish, fail, are cancelled, or give their slot up while they wait, instead of all starting at once and competing for host memory and CPU.

|         |                        |
| ------- | ---------------------- |
| Type    | integer                |
| Range   | `0` or greater         |
| Default | `0` (unlimited)        |

`0` or unset means unlimited.
The cap counts runs that are working.
A run parked at an approval gate, or whose CI step only waits on the forge's checks with no fix agent running, gives its slot up, so the next queued run can start, and more runs than the cap can then be active at once.
Whatever the cap, a waiting run holds no agent process: an agent that keeps a server between turns stops it, and the next turn starts a new one.
Work started beside the review under [`side_by_side`](#side_by_side) keeps the slot until it ends.
A gate that already has its answer, or that its first re-check settles, keeps the slot.
When a waiting run works again, whether its gate was answered or settled on its own, its checks need a fix round, or a handback resumed it, it takes the next free slot ahead of every queued run that has not started.
Recovered parked runs are admitted in queue order and give their slot up again once they are back at their gate.
Cancelling a queued run removes it from the queue without starting or resuming it.

Fresh queued runs do not survive a daemon restart and must be resubmitted. Recovered parked runs waiting for a slot remain recoverable across a clean shutdown. If the global configuration cannot be read, the daemon keeps the last successfully loaded cap. It is global-only: repository config cannot set it.

### agent_timeout

Stall budget for one pipeline agent invocation that does not already have a more specific deadline.
This is the default-by-construction budget: Document, Lint, Rebase conflict repair, PR drafting, CI auto-fix, and any future agent-spawning step are bounded even if they forget to install their own timer.
Review still uses [`review_agent_timeout`](#review_agent_timeout) for each review or fix invocation, Test still uses [`test_agent_timeout`](#test_agent_timeout) per invocation, and Intent keeps its five-minute extraction cap; any existing deadline is honored rather than capped.
A silent invocation is cancelled when this budget expires.
An invocation that is still producing output at expiry, or whose agent subprocess is still running a child process it started after its last output, such as a test suite a tool call launched, continues only up to [`agent_working_timeout`](#agent_working_timeout), which is unset except for Document.
It may then continue until it goes quiet with no live child process for 10 minutes (the shipped [`step_quiet_warning`](#step_quiet_warning) default, fixed regardless of that setting; this budget itself when it is shorter) or until that cap, whichever comes first.
With the cap unset, the turn stops at this budget.
There is no hidden multiple of this budget.
When the invocation is cancelled, it returns a timeout diagnostic instead of remaining active indefinitely.
Most agent-driven mutation steps fail the run, a configured-lint or gate repair turn and CI auto-fix park for a user decision, and PR drafting follows its existing agent-error fallback and continues with deterministic content.
The [CI step reference](/no-mistakes/reference/pipeline-steps/#ci) owns the approval behavior.
A late successful return after cancellation is rejected, so post-agent commits and PR content cannot use work from a timed-out turn.
Work a parked repair turn left uncommitted enters a commit only on the operator's `fix`, and a round then checks it.

The diagnostic names which bound cut the invocation and how long it ran, and separately reports what activity was actually measured.
With no still-working cap set it reads `after 30m0s (absolute deadline; no still-working cap is set; ran 30m0s)`, even if the agent was producing output when time ran out.
With a cap set it reads `after 30m0s (stall budget, then no recent output or live child process; ran 42m0s)` for a turn that went idle, or `at its 1h0m0s still-working cap (silent budget 30m0s; ran 1h0m0s)` for a turn that reached the cap.
Evidence resets whenever a retry or fallback starts a replacement attempt, including provider fallback, failed session resume, and OpenCode's prompt-only structured-output fallback, so the diagnostic describes only the attempt that reached the deadline:

- `agent produced no output at all in 30m0s after its subprocess started (pid=1234)` - the current attempt launched and then emitted nothing. Check that the agent CLI is authenticated and responsive.
- `agent last produced output 4s ago (312 observed)` - the current attempt was working right up to cancellation. Set the still-working cap, raise it if it is already set, or split a request that is too large for one turn.
- `agent produced no output at all in 30m0s and never reported a subprocess start` - the current attempt never reached a running agent process.

For a Pi subprocess, the timeout diagnostic counts tool starts, updates, and ends in the current attempt without including event contents.
`output tool=observed` means Pi reported a successful terminating `no_mistakes_output` result, and `agent_end=observed` means the adapter saw the end-of-turn event.
Each field reads `absent` if the adapter saw no such event.
Review still rejects a timed-out turn even if both signals arrived.
When a Pi exit error reaches Review before the deadline, it reports the process status and any captured stderr.

Output means anything observable: streamed assistant text, or raw bytes on the agent subprocess's stdout or stderr.
Subprocess bytes matter because an agent spends most of a long turn running tools rather than writing prose, so prose alone cannot tell a working agent from a wedged one.
A live child process of the agent subprocess extends the budget too, because a long tool call writes nothing until it returns, but it is liveness rather than output and is never reported as the agent having produced anything.
A Claude invocation holding its retry until the model API answers again (see [Agent interface](/no-mistakes/guides/agents/#agent-interface)) is liveness in the same way: with the cap set, that wait continues past this budget until the cap, and the adapter ends it before the cap with an error naming the provider outage.
The agent's child processes are sampled about once a second, and each output freezes a sample taken before it as the baseline; only a child missing from that baseline counts.
A tool the agent launches right after announcing it, even in its very first output, therefore still extends the budget.
Helpers it keeps alive for the whole turn, such as the ACP agent under `acpx` or stdio MCP servers, are in the baseline once a sample taken after they started precedes an output, so they cannot keep a hung turn alive past the stall budget.
A helper started less than about a second before the agent's first output, with no output after it, cannot be told apart from a tool that output announced, so it counts as work and can hold a hung turn open until the still-working cap.
Agents that report no subprocess, and hosts where the process table cannot be read, get no such extension.
[`step_quiet_warning`](#step_quiet_warning) remains a separate status-only signal; configuring it does not change the 10-minute quiet window that cancels a previously-working turn after the stall budget.
Any substantive report from the agent adapter - for a native agent, its exit status and captured stderr - is appended to the diagnostic as `agent reported: ...`; credential-bearing URLs are redacted and the report is length-bounded before it can reach logs or findings.
A bare context cancellation is omitted because it adds no evidence.

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | `30m`                  |

Accepts any positive Go `time.ParseDuration` string: `5m`, `30m`, `1h`, etc.
Non-positive values are rejected when loading the global config.
Raise it when those turns routinely stay quiet longer than this budget.
With [`agent_working_timeout`](#agent_working_timeout) unset, this budget also stops a turn that is still working, in Document too once this budget is `1h` or more, so set that cap when busy turns are cut here.
It is global-only: repository config and environment variables cannot override it.

### agent_working_timeout

Optional cap for one invocation that is still producing output, or waiting on a live child, after [`agent_timeout`](#agent_timeout) expires.
Unset means no extension: the turn stops at `agent_timeout`, including when it is still working.
The [Document step](/no-mistakes/reference/pipeline-steps/#document) is the one exception: unset, its turn uses a `1h` cap while `agent_timeout` is shorter than that, because that pass also carries the agent-driven lint duty and its work grows with the change.
Set, it is the absolute deadline for that still-working turn, not a multiple of the silent budget.
The 10-minute quiet stop still cancels a turn that goes idle before the cap.
The value must be at least `agent_timeout`.
[`review_agent_working_timeout`](#review_agent_working_timeout) and [`test_agent_working_timeout`](#test_agent_working_timeout) are the same cap for Review and Test.

|         |                                                        |
| ------- | ------------------------------------------------------ |
| Type    | `string` (Go duration)                                 |
| Default | unset (`1h` for Document while `agent_timeout` < `1h`) |

Accepts any positive Go `time.ParseDuration` string.
Non-positive values are rejected when loading the global config.
It is global-only.

### review_agent_timeout

Stall budget for **one** Review-step agent invocation.
The optional fixer gets the full configured budget, and its fresh, session-free independent rereviewer gets a new full budget of its own.
Every later fixer and rereviewer does the same; no invocation inherits time spent by an earlier turn.
A silent invocation is cancelled when this budget expires.
A still-working invocation continues only when [`review_agent_working_timeout`](#review_agent_working_timeout) is set, under the same idle rule as [`agent_working_timeout`](#agent_working_timeout).
When the invocation is cancelled, a reading turn fails the run with a diagnostic naming the bound that cut it instead of remaining active indefinitely, and a repair turn [parks for a decision](/no-mistakes/reference/pipeline-steps/#review) with its work kept.
That diagnostic carries the same measured evidence and adapter report described under [`agent_timeout`](#agent_timeout).
A repository can tighten this value for itself with the trusted [`review.agent_timeout`](/no-mistakes/reference/repo-config/#reviewagent_timeout) key; the smaller of the two applies, and a repository can never raise it.

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | `30m`                  |

Accepts any positive Go `time.ParseDuration` string: `5m`, `30m`, `1h`, etc.
Non-positive values are rejected when loading the global config.
Raise it when reviews routinely stay quiet longer than this budget.
With [`review_agent_working_timeout`](#review_agent_working_timeout) unset, this budget also stops a review that is still working, so set that cap when busy reviews are cut here.
It bounds only the Review step, and no other step or environment variable overrides it.

### review_agent_working_timeout

Optional still-working cap for one Review invocation.
Unset means the turn stops at [`review_agent_timeout`](#review_agent_timeout).
Set, it is that turn's absolute deadline, and it must be at least `review_agent_timeout`.
The 10-minute quiet stop still applies.

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | unset                  |

It is global-only.

### test_agent_timeout

Stall budget for one Test-step agent invocation.
The budget covers the post-test evidence-gathering turn, and a Test-repair turn gets its own budget of the same length.
A silent invocation is cancelled when this budget expires.
A still-working invocation continues only when [`test_agent_working_timeout`](#test_agent_working_timeout) is set, so a targeted run that already needs most of this budget is not failed solely because the provider was slow.
When the invocation is cancelled, the test agent parks for a decision with an ask-user finding rather than failing the run as a code defect.
That finding carries the same measured evidence and adapter report described under [`agent_timeout`](#agent_timeout).
A late structured result from the expired turn is still not used as a successful Test pass.
The park keeps the configured `commands.test` result from the same execution, so approving over a failing command is still recorded as a configured-command override.
A cut fix round also keeps the findings of the gate it was answering, selected or not, and the last completed evidence turn's verdict, so approving it is recorded against that verdict.
A commit the timed-out agent already made is recorded locally for custody and is not pushed, unless an unfinished rebase or merge leaves only a partial HEAD.
While the run worktree holds uncommitted changes or commits past the head the last completed evidence turn saw (before one completes, past the head the first cut measured from, which each later park carries forward and measures again), the park names them with the commands to inspect them and approval is refused, because the steps after Test would commit and publish them.
Otherwise approving the park is a Test exception (`passed-with-override`), not a silent green pass.
A fix response spends another budget: a repair turn runs only for selected findings other than the budget cut itself, then validation re-runs over whatever the cut left.
Guidance you attach to the budget-cut finding itself (`axi respond --instructions`, or `e` in the TUI) is given to that re-run validation.
You can also abort, raise this value, and retry.

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | `30m`                  |

Accepts any positive Go `time.ParseDuration` string: `5m`, `30m`, `1h`, etc.
Non-positive values are rejected when loading the global config.
Raise it when targeted tests or evidence gathering routinely stay quiet longer than this budget.
With [`test_agent_working_timeout`](#test_agent_working_timeout) unset, this budget also stops a Test turn that is still working, so set that cap when busy turns are cut here.
The shipped default stays a silent bound and is not raised automatically.
It bounds only the Test step, and no other step or environment variable overrides it.

### test_agent_working_timeout

Optional still-working cap for one Test invocation.
Unset means the turn stops at [`test_agent_timeout`](#test_agent_timeout).
Set, it is that turn's absolute deadline, and it must be at least `test_agent_timeout`.
The 10-minute quiet stop still applies.

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | unset                  |

It is global-only.

### test_live_check_budget

Optional cap on the Test step's live check, its evidence-gathering turn.
Unset, the turn's only bound is [`test_agent_timeout`](#test_agent_timeout), and a turn that reaches it parks the run.

With a budget set:

- The evidence agent is told the budget at the start of its turn.
- It is told to append one line per scenario to a ledger file, when it plans the scenario and again when it settles it. The ledger is `live-check/progress.ndjson` in the run's evidence directory.
- A turn that reaches the budget is stopped, and the Test step completes with what the ledger holds instead of parking. A recorded live pass counts. A recorded failure is a `no-go`, which parks as an auto-fixable error exactly as a finished live check's failure does. A scenario that was planned and not reached is listed on the pull request as `untested`, with the budget as its reason.
- The ledger is held to the live-validation contract: a pass or fail counts only when it is recorded as live with evidence, and anything else is listed as `untested`.
- The record carries no verdict unless a failure was recorded, so the pull request's attestation omits `live_validation` for a live check that did not finish.
- The pull request body names the cut with the budget and the passed, failed, and untested counts, also when [`pr.publish_intent`](/no-mistakes/reference/repo-config/#prpublish_intent) withholds validation text.
- Files the stopped turn left in the worktree are moved to `live-check/set-aside` in the run's evidence directory, changes to tracked files as one patch, and the worktree is put back at its head. They are neither pushed nor deleted, and that folder is never published as evidence.

The stop still parks, exactly as an expired `test_agent_timeout` does, when completing could publish or clear something nobody validated:

- the stopped turn made a commit, or left a rebase or merge unfinished
- the worktree already held changes before the turn, or could not be put back
- the turn ran in a fix round whose gate held a failed or inconclusive live check, or any blocking finding

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | unset                  |

It must be positive and must not exceed `test_agent_timeout`: a config that sets it higher is refused when the global config loads.
The baseline [`commands.test`](/no-mistakes/reference/repo-config/#commandstest) and a Test-repair turn are not bounded by it.
What still catches a defect in a scenario the budget cut off: the baseline command, the review, CI, and the pull request's own list of what was left untested.
It is global-only.

### test_command_wrapper

Optional wrapper program in front of every run's baseline test command, including a repository's [`commands.test_focused`](/no-mistakes/reference/repo-config/#commandstest_focused) on its re-run after a repair, so one program can make the test runs on this machine take turns without any repository naming it.
Unset, the command starts exactly as it always has.

```yaml
test_command_wrapper:
  command: ["cfo", "gate", "turn", "--as", "{repo} {branch}, run {run_short}", "--"]
  refusal_prefix: "cfo gate turn: "
```

|         |                                              |
| ------- | -------------------------------------------- |
| Type    | mapping: `command` (list of `string`), `refusal_prefix` (`string`) |
| Default | unset                                        |

`command` is a list of words, never one string.
The words are started with no shell in front of them, followed by exactly the program and arguments the command would have been started with: `sh -c <command>`, or `cmd.exe /c <command>` on Windows, with the shell as its resolved path.
The command string therefore stays one argument, so `a && b` stands behind the wrapper whole.
The working directory and the environment are those the command has without a wrapper.
A word may name a run fact, filled in once: `{repo}` (the last element of the upstream URL), `{branch}`, `{run}` (the run id), `{run_short}` (its first 8 characters), and `{test_comparison_sha}` (the exact comparison already resolved by Test).
`{test_comparison_sha}` is the full nonzero Git object ID (40 or 64 lowercase hexadecimal characters) used for Test's comparison, usually the merge-base with the fetched effective PR base branch, rather than the previous published ref stored in `runs.base_sha`.
Head baseline commands, additional checks, and the base attribution invocation receive the same value, even though the attribution command runs in the base checkout.
See [`side_by_side`](#side_by_side) for comparison reuse and pre-push proof requirements.
A wrapper requesting this value never starts with an empty, zero, abbreviated, or unresolved comparison.
Use the full path of the wrapper program unless it is on the daemon's own `PATH`.

The wrapper is trusted to start what follows its words and to pass that program's output and exit code through.
Its own lines, such as what it prints while it waits, are captured with the command's and appear in the step log.
The step logs one line of its own saying the wrapper was applied, so a result produced behind it is never shown as a plain run.

What stands behind it:

- [`commands.test`](/no-mistakes/reference/repo-config/#commandstest) of every run
- each machine-local [`repository_overrides.commands.test.additional`](#machine-local-commands) check, as its own start
- the re-run of `commands.test` on the base commit under [`test.base_attribution`](/no-mistakes/reference/repo-config/#testbase_attribution)

`commands.prepare`, `commands.lint`, `commands.format`, and repository `gates` start as they always have.

The Test agent's prompts name the same words, filled in the same way, as a JSON list.
The agent is told to start every command of its own that installs dependencies, builds, compiles or runs tests behind them, so the heavy work it chooses by itself takes a turn too, most of all in a repository that names no `commands.test`.
It is told to start every command that runs or inspects the project's interpreter, package manager or test tools behind them as well, such as `uv run` or an import check.
A wrapper may bind an environment for what it starts, such as a project's `UV_PROJECT_ENVIRONMENT`, which the step never sees, so a command started without the words can resolve a different interpreter than the baseline ran on.
The agent is told never to report a tool or dependency missing from a command started without them.
With a `refusal_prefix`, it is told that a refusal means the command never ran, to report each scenario that needed it as untested with the wrapper's line, and never to run the command another way.
A wrapper that cannot be filled for the run, such as one naming `{test_comparison_sha}` with no resolved comparison, gives the agent no words, and the agent is told to start no build or test run and no command that runs or inspects the project's interpreter, package manager or test tools at all, and to report every scenario that needs one as untested.
The step logs one line saying the agent was given the wrapper.
These are instructions in the agent's prompt, not starts the step makes, so they hold as far as the agent follows them.

`refusal_prefix` is optional and tells the wrapper's own refusal from a test result.
The convention is the one `env`, `nice`, and `timeout` share: a wrapper exits 125 when it gave up before starting the command and 126 when the command could not be started.
A test command can exit with those codes too, so the step reads them as a refusal only when the last non-empty line of output starts with `refusal_prefix`.
With no `refusal_prefix`, every exit code is the command's own.

A refusal is not a test result:

- The Test step parks with one `ask-user` warning, `test-command-no-turn`, that quotes the wrapper's last line. It is never auto-fixed, and no live check runs.
- A fix response runs the test command again with no repair turn, since there is nothing to repair.
- An approval goes on without the baseline and is recorded as an approval over a configured test command that did not pass, exactly as approving a failing `commands.test` is.
- A wrapper that cannot be started at all parks the same way, so a missing wrapper never fails a whole run and never lets a command start outside it.
- On the base commit re-run, a refusal reports attribution as unavailable.

No time limit bounds `commands.test`, so a wait inside the wrapper costs the run nothing but time.
The base commit re-run is bounded by [`test_agent_timeout`](#test_agent_timeout), and that bound includes the wait.

It is global-only: it decides how a command starts on this machine, so no repository file, trusted or pushed, can set it.

### side_by_side

Starts the documentation pass beside Review when a deterministic lint command is configured.
Test always starts after Review and its accepted scope have settled.
Unset, the steps run one after another, as they always have.

```yaml
side_by_side: true
```

|         |          |
| ------- | -------- |
| Type    | `bool`   |
| Default | `false`  |

When Review starts, the documentation pass starts with it in a throwaway clone of the run's worktree at the commit Review reads, when the repository names [`commands.lint`](/no-mistakes/reference/repo-config/#commandslint).
Without that command the pass also fixes lint and may change code, so it keeps its place after Test.

The run still runs one step at a time and holds one approval gate at a time.
Work started early changes nothing of the run: it has its own clone, its own copy of the run record, and no approval.
Document takes that work at its own turn only when it is still what the step would do now:

- The run's head is still the commit the work ran on. A review fix moves the head, and work on the old head is stopped at once and removed unless it refused.
- The work finished without an error.
- Its commit changes no path the run's worktree holds uncommitted changes to. The commit is brought over as a fast-forward of the unchanged head.

Anything else discards the work, the step log says why, and the step runs as it does without the setting.
Work that ended in a native agent safety refusal is the exception: it is not run again, even after the head moved or the daemon restarted, and the step stops on that refusal at its turn.
Its copy of the worktree, with its edits, is kept and the step log says where; its evidence folder is still removed, since the run's evidence is published and refused work never is.
When the run stops on a native agent safety refusal, all work still going beside the review is stopped and work that did not itself refuse is removed.
The stopped step's log includes up to the last 1 MiB of each lane's log and marks any earlier output that was truncated.
The step's record notes the work before it starts and keeps a refusal until the step stops on it, so a daemon that restarts in between stops the step the same way, without the refusal's log or the location of the kept copy.
Work that never recorded how it ended, because the daemon stopped while it ran or its refusal could not be recorded, may have been refused, so its step stops on it too.
Nothing starts beside the review when the work cannot be recorded, or while earlier work is still recorded and not yet reported.
A fix round never takes work started early.
Nothing starts beside the review when a harness other than `claude` or `codex` is configured, since those are the harnesses known to serve two calls at once, or when the repository has submodules or Git LFS files, which a plain clone would not hold.
The review's log says which.

An accepted Review scope decision discards speculative documentation, which is reassessed at its own turn.
The canonical Test turn records its resolved comparison, and a pre-push baseline re-run keeps that comparison even if the default branch tip has moved.

What is pushed is the hard part.
The baseline runs after Review settles, and the documentation pass, the Lint step and the formatter can each add a commit after it.
So before anything is pushed, the Push step compares the head to push with the commit the baseline last ran on:

- With a baseline configured, missing or malformed in-memory Test comparison proof refuses push until normal Test runs again.
  This applies even to the tested commit itself or documentation-only changes, and after a daemon restart.
  The one exception is publishing the exact candidate of an adopted CI repair after a daemon restart: normal Test cannot run again there, so the baseline runs again on that candidate with the comparison its recorded Test result names.
- The tested commit itself is pushed as it is.
- Otherwise every commit after the tested one is named in an informational note on the Push step.
- When those commits change only paths the repository counts as documentation, by [`test.documentation_paths`](/no-mistakes/reference/repo-config/#testdocumentation_paths), the head is pushed without the baseline running again.
- When they change anything else, the baseline runs again on the head to push.
  A pass permits publication subject to the other Push guards.
  On an ordinary run, a failure pushes nothing and sends the run back to the Test step, which owns failing tests and their fix rounds.
  A second such failure in one ordinary run fails the run with nothing pushed.
  An adopted CI repair instead follows its [publication hold restrictions](/no-mistakes/reference/cli/#no-mistakes-axi-respond).
- With no baseline configured, or a failing baseline a person approved the Test step over, the commits are named and nothing runs again.
- A head where [`commands.test_focused`](/no-mistakes/reference/repo-config/#commandstest_focused) stood in for the baseline has had no full baseline, so it counts as untested and the baseline runs on the head to push.

This holds whether or not early work was taken.
With the setting on, a commit made after the Test step is pushed without the baseline running on it only when it is documentation.

What it costs: the machine can run the documentation pass alongside Review and Test.
Each clone runs [`commands.prepare`](/no-mistakes/reference/repo-config/#commandsprepare) for itself.
The baseline runs twice when the commits after the tested one change more than documentation, and the test files a live check writes are such a change.

What still catches each kind of defect with it on:

- a defect a review fix brings in: Test, which starts after Review settles on the new head
- a defect a later commit brings in, from the documentation pass, the Lint step or the formatter: the baseline on the head to push, or for documentation only, the review and CI
- a difference between a clone and the run's worktree: work starts only where a clone holds what the worktree holds, and the baseline before the push runs in the run's own worktree

It is global-only: how many agents and test runs work at once is this machine's decision, so no repository file can set it.

### ci_end_at_green

Ends a run when CI is first green on the head it pushed, instead of watching the pull request until it is merged or closed.
Unset, the run keeps watching, as it always has.
The green must still hold on a read at least 30 seconds after the first green read, so a check that registers or fails in that window ends the step with its finding instead of a pass.

```yaml
ci_end_at_green: true

repository_overrides:
  https://github.com/acme/widget:
    ci:
      end_at_green: false
```

|         |          |
| ------- | -------- |
| Type    | `bool`   |
| Default | `false`  |

A [`repository_overrides`](#repository_overrides) entry sets it for one repository: `ci: {end_at_green: true}` switches it on there only, and `false` keeps one repository watched under a global `true`.

The CI step ends the run at the first poll where all of these hold:

- every registered check has passed, or the repository declares [`no_ci: true`](/no-mistakes/reference/repo-config/#no_ci) and none is registered, on every read of that head since one at least 30 seconds earlier
- the pull request is open, and its mergeability, where the forge reports it, is known and clear
- the pull request head the forge read the checks for, where the forge reports it, is the head the run pushed
- the push target's branch still points at the head the run pushed

The step then records CI readiness, logs one line naming the head, and completes, so the run completes.
A green it cannot tie to the pushed head is logged once, and monitoring goes on as it does without the setting.

What a run does after green today, and no longer does with the setting on:

- It keeps polling the checks, so a check that turns red later, such as a re-run or a newly required check, is repaired within [`auto_fix.ci`](/no-mistakes/reference/repo-config/#auto_fix) or parked for a decision.
- When the base branch moves, it re-arms its idle timeout, and when the forge then reports a merge conflict, a repair agent rebases onto the base. That repair cannot prove continuity with what was reviewed, so the run goes back through Review before the rebased head is pushed.
- It re-runs a check the provider cancelled, under [`ci.rerun_transient`](/no-mistakes/reference/repo-config/#cirerun_transient).
- It parks a supported review bot's comments for a decision.
- It records that the pull request was merged or closed, checks the merge proof against the pushed head, and calls the merge hook that relabels evaluation runs.
- It parks for a decision when [`ci_timeout`](#ci_timeout) passes with the pull request still open.
- It reports `checks-passed` in `axi` and the TUI while it waits. A run that ended at green reports `passed`.

What still catches each kind of defect with it on: a check that fails after green, and a conflict from a base that moved, show on the pull request, where the forge's required checks and branch protection decide whether it can merge.
A new push to the branch starts a new gate run.

It is global-only: whether the gate keeps watching a pull request is this machine's decision, so no repository file can set it.

### daemon_connect_timeout

Maximum time a CLI client waits for an existing daemon socket to accept a connection, and then for that daemon to answer its health check, before failing instead of hanging. Guards against a daemon process that is alive but stuck or unresponsive, while a busy daemon that answers within the budget still counts as running.

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | `3s`                   |

Accepts any positive Go `time.ParseDuration` string. Overridable per-invocation with the `NM_DAEMON_CONNECT_TIMEOUT` environment variable; see [Environment Variables](/no-mistakes/reference/environment/#nm_daemon_connect_timeout).

### branch_sync_remote_timeout

Maximum time guarded branch synchronization (`sync`, `axi sync`, and the TUI's sync action) waits for each remote Git operation - `ls-remote` or `fetch` - before remote verification fails closed and synchronization is refused.

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | `60s`                  |

Accepts any positive Go `time.ParseDuration` string.

Raise this if your environment's Git credential helper (for example `gh auth git-credential`, invoked by Git as a child process against a private remote) legitimately takes longer than the default - this is a real, non-outage latency characteristic that has been observed taking 19-22s in some environments, not a hang. It is a machine/environment setting, not a per-repository one: it is read only from global config and has no matching field in a repository's `.no-mistakes.yaml`, so a pushed branch cannot widen or narrow how long the local service waits before failing closed. It never changes the fail-closed guarantee itself - a timeout or unknown remote state still always refuses synchronization without changing files or refs, whatever this value is set to.

### gate_reconcile_interval

How often the daemon rechecks a parked approval gate while waiting for user approval. Today this applies to the CI step's parked gate, which re-probes provider availability (including `gh auth status`) and clears the gate when the PR was merged or closed, and to a [review gate parked on its reviewer's own questions](/no-mistakes/concepts/review-conversation/), which resumes the reviewer once none are open.

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | `2m`                   |

Accepts any positive Go `time.ParseDuration` string. Global-only: there is no matching field in a repository's `.no-mistakes.yaml`.

### gate_reconcile_timeout

Maximum wall time one parked approval-gate reconcile attempt may spend before the attempt stops, the gate stays parked, and the next interval wait begins. Covers host probes such as `gh auth status` that can hang without returning. The same bound applies to the live verification an approve response runs at a parked CI gate; a verification that times out counts as unverifiable, so it is refused while a [`ci.required_reviews`](/no-mistakes/reference/repo-config/#cirequired_reviews) requirement applies and otherwise recorded as an explicit override.

|         |                        |
| ------- | ---------------------- |
| Type    | `string` (Go duration) |
| Default | `30s`                  |

Accepts any positive Go `time.ParseDuration` string. Global-only: there is no matching field in a repository's `.no-mistakes.yaml`. Raise this if a legitimate credential helper or network path routinely needs longer than the default for auth probes during reconcile. Timeout and interruption are reported distinctly from authentication failure; that distinction does not require raising this value.

### log_level

Daemon log verbosity.

|         |                                  |
| ------- | -------------------------------- |
| Type    | `string`                         |
| Values  | `debug`, `info`, `warn`, `error` |
| Default | `info`                           |

### session_reuse

Per-run agent session reuse for the review loop's fixer role.

|         |        |
| ------- | ------ |
| Type    | `bool` |
| Default | `true` |

When enabled and every fixer that can serve the run supports native session resume (Claude or Grok via `--resume`, Codex via `exec resume`, Pi via `--session <UUID>`, Antigravity via `--conversation <id>`), each run keeps one durable fixer session across its review-fix turns. A configured later-round fixer that cannot resume therefore makes all fixer turns cold for that run; see [later-round role overrides](#later-round-role-overrides).
Review turns - the initial full review and every full rereview - always run as fresh invocations regardless of this setting. They are also session-free, unless the run has a [review conversation](/no-mistakes/reference/repo-config/#reviewconversation) AND this setting is on, in which case one reviewer session spans exactly one review pass - the asking turn and the finalize turn that receives its answers - and never a code change; with `session_reuse: false` that finalize turn runs cold, which costs a re-read rather than the answers, because the finalize prompt is the complete review prompt plus the answers. Either way a rereview certifies fixes that implement the previous review turn's findings, so it must never resume the session that prescribed them; cross-round review context travels only in the explicit sanitized round history.
The fixer session is never lent to review turns, other pipeline steps stay session-isolated in their own cold invocations, and different runs never reuse identities.
When resume is unavailable or fails recoverably, the fix turn falls back to a cold run or a fresh fixer session and the fallback is recorded in the local `agent_invocations` performance record.
An explicit [native safety refusal](/no-mistakes/reference/pipeline-steps/) stops instead of starting a fresh session.
Pi emits per-invocation usage after a resume, unlike Codex's cumulative session counters.
Session identities are persisted only as minimum local resume metadata, never as prompts or transcripts; Pi's own session directory retains its native transcript. Keep Pi's session directory private, and keep any `--session-dir` or `PI_CODING_AGENT_SESSION_DIR` setting stable while a run is active so a daemon restart can find the fixer session.
The [daemon crash-recovery reference](/no-mistakes/concepts/daemon/#crash-recovery) owns which parked gates can resume or reconcile after a restart.
Set `false` to force every agent invocation cold.

### quota_routing

Opt-in, quota-aware agent ordering at run start.

|         |                                          |
| ------- | ---------------------------------------- |
| Type    | `map[string]{enabled, expected_run_length, read_timeout, quota_axi_path}` |
| Default | `enabled: false` (the feature is opt-in) |

When `enabled: true`, no-mistakes reads **one** snapshot with the locally installed `quota-axi --full --json` at the start of each run and reorders the resolved agent list by quota evidence before the run picks its head agent. Explicit [`review_agents`](#review_agents) overrides do not use quota routing. Ordering follows these rules:

- An agent with concrete proof of exhaustion - runway `exhausted_now`, or a known `0%` remaining - is moved to the back of the list (it stays in the list, so the existing launch-failure fallback still has somewhere to go).
- An agent whose runway is `projected_exhaustion` must have a reported usable runway greater than `expected_run_length`; otherwise it is treated like an exhausted one.
- Runway `through_reset` passes.
- Surviving agents with known applicable scopes and a `spendPriority` for each scope rank by the minimum of those priorities, highest first; ties keep your configured order.
- An agent without proof of exhaustion whose applicable quota or `spendPriority` is unknown stays eligible but ranks below every ranked agent. Unknown candidates keep their configured order relative to each other.

Native `claude` and `codex` retain account, profile, and model-scope matching. All other agents, including Pi, use only provider-level `all_models` or `all_products` scopes for their declared provider. Vendor-specific and named-model scopes do not affect their routing. Without provider-wide evidence, quota is unknown: the agent stays eligible and retains its configured order among unknown candidates.

Each agent keeps its own [`agent_config`](#agent_config) model and effort: only the order changes. A missing, slow, or unreadable `quota-axi` keeps your configured order, logs the reason, and never blocks a run. The mid-run quota switch remains enabled in this case. Inspect the recorded outcome with `no-mistakes axi status` or [`no-mistakes stats`](/no-mistakes/reference/cli/#no-mistakes-stats). See [local telemetry](/no-mistakes/reference/environment/#what-stays-local-and-what-leaves-the-machine) for storage and privacy.

A run with a [launch selection or assertion](/no-mistakes/reference/cli/#launch-selections) is never reordered and takes no quota switch: its proof names the chain in order, so the run starts that chain.

Mid-run, a recognised quota-exhaustion error advances to the next agent in the chosen order with a fresh session, dropping any resumed session. This can happen once per agent, and later invocations do not return to earlier agents. If no successor remains, the error is returned. The existing agent-unavailable fallback is unchanged. Daemon recovery reuses the recorded order and last recorded switch without reading another snapshot, even if the global opt-in setting has since changed.

Subkeys:

- `enabled` (bool, default `false`): the opt-in switch.
- `expected_run_length` (positive duration, default `90m`): the runway floor. A projected exhaustion that outlasts this window does not demote the agent; the value is an expectation for ordering, never a run cancel.
- `read_timeout` (positive duration, default `15s`): bound on the single quota-axi read at run start. Quota-axi may delegate an expired session's renewal to the vendor CLI that owns it, so a slow read waits up to this long before the run proceeds on the configured order.
- `quota_axi_path` (string, default `quota-axi` on `PATH`): the executable to run.

`quota_routing` is global-only: it decides which of this machine's credential-bearing agents a run spends, so a `quota_routing` block in a repository's `.no-mistakes.yaml` is a config error rather than an ignored key.

Provider mapping: `claude` and `codex` map to their same-named quota-axi providers by default. Any agent can declare [`quota_provider`](#agent_config) under `agent_config` to select a provider explicitly. An unmapped non-Pi agent ranks as unknown quota. A `pi` without an explicit provider disables reordering for the whole run with one warning: the configured order stands, the mid-run switch stays off, and the run record says why. Model names never infer a provider. For Pi with `quota_provider: codex`, the model prefix selects the published credential key (`codex-native/…` reads `codex-home`; `openai-codex-work/…` reads that Pi credential). For `quota_provider: claude`, explicit `profile:…` and `claude-swap:…` prefixes select that published profile. Other providers use their default account; a Pi provider prefix such as `kimi-coding` is not an account key. Routing checks published `accountKeys` membership in both quota schemas. A named credential missing from the report stays unknown rather than borrowing another account’s evidence.

### worktree_roots

Where a repository's pipeline run worktrees are created.

|         |                                                 |
| ------- | ----------------------------------------------- |
| Type    | `map[string]string`                             |
| Keys    | Absolute registered checkout paths (what you ran `no-mistakes init` in) |
| Values  | Absolute directory paths                        |
| Default | Empty (`<NM_HOME>/worktrees/<repo id>/<run id>`) |

By default a run worktree is created under `NM_HOME`, outside every checkout, so directory-scoped toolchain configuration (mise, direnv) never reaches it: those tools resolve their settings by path ancestry.
Point a checkout at a directory of your own and its runs are created at `<value>/<run id>` instead, inheriting whatever that directory configures.
A relative value is rejected at load time, because the daemon that reads it has an unrelated working directory.

The directory stays yours. no-mistakes never enumerates it: the only directories it touches there are the exact ones its own run records name, which is what startup cleanup, orphan-process reaping, and `no-mistakes eject` all go by. Anything else in it - your files, your scratch checkouts, and a directory that merely looks like a run worktree but no run created - is never read, never swept, never signalled, and never removed.

Each checkout needs its own root: two entries pointing at the same directory, two spellings of one checkout, or a root equal to its checkout are rejected at load time, and `init --worktree-root` refuses a directory another checkout already claims.

Two more values are refused at daemon startup, because they cannot work:

- **Inside `NM_HOME`.** It collides with no-mistakes' own state - under `worktrees` a run worktree is indistinguishable from the per-repository directories the default placement owns, and under `logs` a run's worktree *is* its log directory, so removing the worktree at run end would take the run's logs with it.
- **Inside any checkout.** The run worktree is then an untracked directory in that checkout while the run executes, so the checkout is dirty and [branch synchronization](/no-mistakes/reference/cli/#no-mistakes-sync) refuses to move it until the run finishes. That holds whether the victim is the checkout whose own runs land there or an unrelated gated one, so the daemon refuses a root inside any repository it has registered. Registering a repository *around* an already configured root is refused by `no-mistakes init` itself, so you can still place that checkout elsewhere or repoint the entry; anything that reaches the configuration another way is caught at the next daemon start.

Changing an entry affects new runs only.
Each run records the directory it was created in, so editing, adding, or removing an entry never retargets a run that already exists - resuming it after a restart, reading its diff, cleaning it up, reaping processes left standing in it, and ejecting its repository all keep using the directory that run actually has, including after you point the checkout somewhere else.

The key is matched against the checkout path recorded at `init`. After moving a checkout, re-run `no-mistakes init` from the new path and update the key; a key that matches no registered repository is reported in the daemon log at startup and otherwise does nothing.

`no-mistakes init --worktree-root <dir>` prints the exact entry to add for the checkout you are initializing. The global config is hand-maintained, so init never rewrites it for you.

### worktree

Retention for leftover run-worktree directories under the default `<NM_HOME>/worktrees/<repo id>/<run id>` tree.

|      |          |
| ---- | -------- |
| Type | `object` |

| Field                | Type     | Default          | Description                                                                    |
| -------------------- | -------- | ---------------- | ------------------------------------------------------------------------------ |
| `worktree.retention` | `string` | `24h`            | How long an eligible leftover run worktree survives; `unlimited`/`none`/`off`/`never` or a non-positive duration disables the bound |
| `worktree.max_runs`  | `int`    | `20`             | How many eligible leftover worktree directories survive regardless of age; `0` disables the bound |

This budget is a safety net for eligible leftovers after run-finish cleanup; the daemon's [source and refusal retention rules](/no-mistakes/concepts/daemon/#what-it-does) determine which worktrees may be removed.

This reap runs after every finished run and again at daemon startup, the same cadence `test.evidence.retention` uses. Only the default `<NM_HOME>/worktrees` tree is bounded; a checkout you placed with [`worktree_roots`](#worktree_roots) is your own directory, and only the directories no-mistakes' own run records name there are ever touched, per that section's rules.
A `<repo id>` folder in that tree that is a junction or symbolic link to another place is bounded too, but there only the directories that repository's own run records name are removed, and the link stays.

Global-only, for the same reason `test.evidence`'s local storage fields are: it governs this machine's local disk, so a repository does not get to set the retention budget for a directory every repository on the machine shares.

### auto_fix

Maximum follow-up auto-fix attempts per step. Set a step to `0` to disable the follow-up auto-fix loop, so findings require manual approval.
The document step attempts documentation fixes during its initial pass, so unresolved documentation findings pause for approval instead of using an automatic follow-up loop.
For empty `commands.lint`, the document step's combined housekeeping pass also attempts safe lint fixes, and the lint step consumes its result; unresolved blocking lint findings then pause for approval instead of starting another automatic fix loop.

|      |          |
| ---- | -------- |
| Type | `object` |

| Field               | Type  | Default | Description                                                                                 |
| ------------------- | ----- | ------- | ------------------------------------------------------------------------------------------- |
| `auto_fix.rebase`   | `int` | `3`     | Rebase conflict auto-fix attempts                                                           |
| `auto_fix.review`   | `int` | `0`     | Review finding auto-fix attempts                                                            |
| `auto_fix.test`     | `int` | `3`     | Test failure auto-fix attempts                                                              |
| `auto_fix.document` | `int` | `3`     | Not used by the automatic document pass                                                     |
| `auto_fix.lint`     | `int` | `3`     | Lint issue auto-fix attempts                                                                |
| `auto_fix.ci`       | `int` | `3`     | CI auto-fix attempts for CI failures, plus merge conflicts on GitHub, GitLab, Forgejo, Azure DevOps, Cursor Origin, and provider plugins declaring `mergeable_state` |

Legacy alias: `auto_fix.babysit`.

These are global defaults. Per-repo config can override individual steps.

### ci.rerun_transient

How many times the CI step may re-run a single provider-attributed check before that check reaches an approval gate.
This covers cancellations on supported providers and, when the value is positive, opts GitHub into detecting jobs that failed before any repository step ran.

| | |
|---|---|
| Type | `int` |
| Default | `0` |
| Range | `0` to `5`; values outside it are clamped |

```yaml
ci:
  rerun_transient: 0
```

Each rerun is another provider-side workflow run billed to the repository being contributed to.
Set `0` here to never spend someone else's CI minutes; this is the only place to make that choice for a repository whose default branch you do not control.

The per-repo [`ci.rerun_transient`](/no-mistakes/reference/repo-config/#cirerun_transient) overrides this value and owns the classification, the trust boundary, and every case that skips the rerun.

### ci.required_reviews

The operator-level fallback for [`ci.required_reviews`](/no-mistakes/reference/repo-config/#cirequired_reviews).
That reference owns supported reviewer profiles, completion evidence, and the trust boundary.
Defaults to `[]`; the trusted repository list overrides it, including an explicit empty list. `ci.required_review_app_id` may pin the GHES CodeRabbit App ID; `ci.required_review_bot_id` may pin the GitLab CodeRabbit account ID. These are identifiers, not credentials, and must match the configured forge.

### ci.revalidate_repairs

The operator-level fallback for [`ci.revalidate_repairs`](/no-mistakes/reference/repo-config/#cirevalidate_repairs), whose per-repository reference owns the repair-delivery semantics, safety rationale, and trust boundary.

| | |
|---|---|
| Type | `bool` |
| Default | `false` |

```yaml
ci:
  revalidate_repairs: false
```

A value in the trusted repository config overrides this global value in both directions: an explicit repository `true` enables revalidation when this is `false`, and an explicit repository `false` disables opt-in revalidation when this is `true`. When the trusted repository config omits the key, this global value applies.

### ci.review_bot_comments

The operator-level fallback for [`ci.review_bot_comments`](/no-mistakes/reference/repo-config/#cireview_bot_comments), whose per-repository reference owns the semantics and the trust boundary.

| | |
|---|---|
| Type | `string` (`on_failure` or `always`) |
| Default | `on_failure` |

```yaml
ci:
  review_bot_comments: always
```

A value in the trusted repository config overrides this global value. An unrecognized value fails the config rather than falling back to the default.

### ci.rebase_behind

The operator-level fallback for [`ci.rebase_behind`](/no-mistakes/reference/repo-config/#cirebase_behind), whose per-repository reference owns the semantics, the cost, and the trust boundary.

| | |
|---|---|
| Type | `bool` |
| Default | `false` |

```yaml
ci:
  rebase_behind: true
```

A value in the trusted repository config overrides this global value in both directions. When the trusted repository config omits the key, this global value applies.

### ci.carry_review_on_replay

The operator-level fallback for [`ci.carry_review_on_replay`](/no-mistakes/reference/repo-config/#cicarry_review_on_replay), whose per-repository reference owns the pure-replay proof, its limits, and the trust boundary.

| | |
|---|---|
| Type | `bool` |
| Default | `false` |

```yaml
ci:
  carry_review_on_replay: true
```

A value in the trusted repository config overrides this global value in both directions. When the trusted repository config omits the key, this global value applies.

### ci.release_after_checks_pass

The operator-level fallback for [`ci.release_after_checks_pass`](/no-mistakes/reference/repo-config/#cirelease_after_checks_pass), whose per-repository reference owns the semantics, the cost, and the trust boundary.

| | |
|---|---|
| Type | `bool` |
| Default | `false` |

```yaml
ci:
  release_after_checks_pass: true
```

A value in the trusted repository config overrides this global value in both directions. When the trusted repository config omits the key, this global value applies.

### rebase.strategy

The operator-level default for [`rebase.strategy`](/no-mistakes/reference/repo-config/#rebasestrategy), whose per-repository reference owns the semantics, the trade-off, and the trust boundary.

| | |
|---|---|
| Type | `string` (`rebase` or `merge`) |
| Default | `rebase` |

```yaml
rebase:
  strategy: merge
```

A value in the trusted repository config overrides this global value in both directions. When the trusted repository config omits the key, this global value applies. An unrecognized value fails the config closed rather than falling back to the default, so a typo cannot quietly keep rewriting history a maintainer asked to stop rewriting.

### review.path_instructions

Machine-local review guidance that applies to every repository this machine gates.
Use it for house rules you hold in every repository, including ones you do not control and so cannot commit a [`review.path_instructions`](/no-mistakes/reference/repo-config/#reviewpath_instructions) to.
For a rule that holds in one repository only, use a matching [`repository_overrides`](#repository_overrides) entry instead.

| | |
|---|---|
| Type | `object[]` with `path` (`string`) and `instructions` (`string`, multiline) |
| Default | Empty |

```yaml
review:
  path_instructions:
    - path: "**/*.vue"
      instructions: |
        Repeated instances of a component are driven from a computed, not stacked v-ifs.
```

Entries match, render, and validate exactly like the repository field, whose reference owns those rules.
They only add guidance: the repository's own trusted rules always apply alongside them, and nothing here can remove or replace one.
The reviewer receives each source as its own section, in this order: this global list, then the matching `repository_overrides` entry's list, then the repository's trusted list.
The two machine-local headings say the rules come from the operator's global config and not from the repository, so a machine-local rule never reads as the repository's own.
The step log names the source of every rule it applied or skipped.

The entry and byte limits apply to the combined set from all three sources, because they share one review prompt.
This global list together with each `repository_overrides` list is checked when the config loads.
The repository's trusted list changes independently, so the combined set is checked again when each run starts and when a run is recovered after a daemon restart: a run whose combined rules exceed a limit fails before any step runs or resumes, with an error naming each source's entry count, rather than silently dropping a rule.
Shorten or remove your machine-local entries to fix it.

Only `path_instructions` is accepted under this block. `review.conversation` stays a repository decision, because an open question parks the gate.
Changes apply to the next run, and to a run recovered after a daemon restart, which re-reads this file.

### commit.fix_message

Template for the subject of commits created by the Review, Test, Document, Lint, and CI repair paths, plus operator-authorized repository gate repairs.
When set to anything other than the default, it also renders the Push step's catch-all commit for remaining uncommitted changes, with `{{.Step}}` as `push` and `{{.Summary}}` as `apply agent fixes`; at the default, that commit keeps its `no-mistakes: apply agent fixes` subject.

| | |
| --- | --- |
| Type | `string` |
| Default | `no-mistakes({{.Step}}): {{.Summary}}` |

The template supports literal text and three Go-style placeholders:

| Variable | Value |
| --- | --- |
| `{{.Step}}` | Pipeline step name, such as `review`, `test`, `document`, `lint`, `ci`, `push`, or `gate.test.mutation-budget` |
| `{{.Summary}}` | Sanitized one-line summary returned by the fix agent, or the step's deterministic fallback summary |
| `{{.Branch}}` | Normalized branch name, or the identifier captured and optionally transformed by [`commit.branch_pattern`](#commitbranch_pattern) and [`commit.branch_replacement`](#commitbranch_replacement) |

The value must be a valid UTF-8 template that renders to a non-empty, single-line commit subject.
The template source is limited to 1,024 bytes and 16 placeholders.
The raw fix-agent summary and final rendered subject are each limited to 4,096 bytes.
An accepted summary is normalized to one line, trimmed, and shortened to its first 72 Unicode characters before template rendering.
Shortening never hides invalid UTF-8, an over-limit raw summary, or an unsafe character later in the summary; those inputs are refused.
Before rendering, no-mistakes predicts the subject size from the validated literal text and placeholders, then rejects oversized output without allocating the expanded message.
Template functions, control actions, named templates, unknown placeholders, malformed syntax, control characters, unsafe Unicode format characters, and Unicode line or paragraph separators cause configuration loading to fail.
The blocked format set includes every Unicode `Bidi_Control` code point plus `U+00AD`, `U+180E`, `U+200B`, `U+2060` through `U+2064`, the deprecated bidi controls `U+206A` through `U+206F`, `U+FEFF`, `U+FFF9` through `U+FFFB`, and Unicode tag characters in `U+E0000` through `U+E007F`.
Legitimate `U+200C` zero-width non-joiner and `U+200D` zero-width joiner text shaping remains allowed.
The final rendered subject is validated again, so unsafe characters in an agent-provided summary are also rejected.
Each fix prompt, including CI repair, tells the agent how many characters the summary may use so the subject stays within 72: 72 minus the rendered text around the summary, divided by the number of times the template uses `{{.Summary}}`, with a floor of 20.
That template-specific budget remains guidance; the enforced 72-character cap applies to the summary alone, so a rendered subject may be longer.
Custom template expansion must still fit the 4,096-byte rendered-subject limit after shortening.
CI repair prompts direct the agent to keep detailed diagnosis and verification evidence in its explanatory output, recorded in the run log, rather than in the summary.
The setting does not change commit subjects created by the Rebase step or the evidence-branch commit; see [`test.evidence`](#testevidence) for the latter.
A per-repo [`commit.fix_message`](/no-mistakes/reference/repo-config/#commitfix_message) value overrides this global setting.

### commit.branch_pattern

Optional regular expression for extracting the value exposed as `{{.Branch}}` to commit and PR title templates.

| | |
| --- | --- |
| Type | `string` regular expression |
| Default | Unset, so `{{.Branch}}` is the normalized full branch name |

The expression is limited to 1,024 bytes, must be valid UTF-8, must exclude the same control and unsafe Unicode format characters as `commit.fix_message`, and must compile with exactly one capture group.
Without [`commit.branch_replacement`](#commitbranch_replacement), that capture group becomes `{{.Branch}}`, so `([A-Z]+-[0-9]+)` extracts `PROJ-123` from `feature/PROJ-123-add-widget`.
For example, this global configuration renders `PROJ-123: preserve legacy drafts` from branch `PROJ/123`:

```yaml
commit:
  branch_pattern: '^PROJ/([0-9]+)$'
  branch_replacement: 'PROJ-${1}'
  fix_message: "{{.Branch}}: {{.Summary}}"
```

When a template uses `{{.Branch}}` and the pattern does not find a non-empty identifier, rendering fails safely instead of producing an empty prefix.
A per-repo [`commit.branch_pattern`](/no-mistakes/reference/repo-config/#commitbranch_pattern) value overrides this global setting.

### commit.branch_replacement

Optional expression that adds literal text around the branch pattern's capture group before exposing it as `{{.Branch}}`. Set it under global `commit` for the machine-wide default, or under a matching [`repository_overrides`](#repository_overrides) entry for one remote. It is not available in a repository's `.no-mistakes.yaml`.

| | |
| --- | --- |
| Type | `string` replacement expression |
| Default | Unset, so the capture group is used unchanged |

Use exactly one `${1}` reference to insert the capture group; other dollar syntax is rejected.
Under global `commit`, the replacement must be configured with `commit.branch_pattern` in that block. Under `repository_overrides`, pair it with `commit.branch_pattern` in the same remote entry.
It is limited to 1,024 bytes, must be valid UTF-8, and must exclude the same control and unsafe Unicode format characters as `commit.fix_message`.
Malformed replacement syntax fails configuration loading with an actionable error.
The expanded identifier is subject to the existing UTF-8, control-character, unsafe-Unicode, and rendered-subject validation.
A `commit.branch_pattern` in `.no-mistakes.yaml` takes precedence and clears any inherited machine-wide replacement, including one from a matching repository override, so a replacement cannot be applied to a different pattern.

### commit.trailers

Git trailers appended to each commit made from a single agent invocation's changes, naming the agent and model that produced them.

| | |
| --- | --- |
| Type | `list` of `string` templates |
| Default | Unset, so commits carry no trailers |

Each entry renders to one trailer line. It supports literal text and two Go-style placeholders:

| Variable | Value |
| --- | --- |
| `{{.Agent}}` | The agent that actually ran the invocation; with an `agent` fallback list, the one that answered, not the first configured |
| `{{.Model}}` | The model the agent reported serving the invocation, or `unknown` when it reports none |

For example, this renders `Assisted-by: no-mistakes:codex:gpt-5.5` on a fix made by Codex after a fallback from Claude:

```yaml
commit:
  trailers:
    - "Co-Authored-By: no-mistakes {{.Agent}} <noreply@example.com>"
    - "Assisted-by: no-mistakes:{{.Agent}}:{{.Model}}"
```

`{{.Agent}}` and `{{.Model}}` come from agent output, so each is cut to its first whitespace-separated token, reduced to letters, digits, and `-_.:/`, and limited to 64 bytes; a value with nothing left renders as `unknown`.
Claude, Codex, Grok, and Pi report the model they served; other agents render `unknown`.
Every entry must render to a `Key: value` line that git recognizes as a trailer.
The key must be literal: an entry starts with its full `Key: ` prefix as plain text, and placeholders are allowed only in the value after it, so `{{.Agent}}-assisted: yes` is rejected.
Entries are limited to 1,024 bytes and 16 placeholders, the list to 16 entries, and the same template restrictions and unsafe-character rules as `commit.fix_message` apply.
The 1,024-byte limit also applies to the rendered line, checked when configuration loads with every placeholder at its 64-byte maximum, so an entry that loads cannot overflow at commit time.
An invalid entry fails configuration loading, and a render failure at commit time leaves the changes unstaged.

Trailers are added to Review, Test, Document, and Lint fix commits, operator-authorized repository gate repairs, and CI repair commits. Commits that no single invocation produced get none rather than a guessed agent: the Push step's catch-all commit, a CI repair retried after a protected-path refusal, and rebase or merge commits that an agent writes itself.
A per-repo [`commit.trailers`](/no-mistakes/reference/repo-config/#committrailers) list or a matching [`repository_overrides`](#repository_overrides) entry replaces this list rather than extending it; an empty list clears it.

### pr.appendix

Machine-wide default for the generated PR evidence appendix:

```yaml
pr:
  appendix: collapsed # full | collapsed | minimal
```

Precedence: a non-empty trusted repository `pr.appendix`, then a matching
[`repository_overrides`](#machine-local-pr-publication-defaults) value, then this
global value, then built-in `full`. An unset or empty value inherits the next
layer. The pushed branch cannot choose the appendix mode, even with
`allow_repo_commands: true`.

All modes retain the pipeline attestation. See the repository
[`pr.appendix`](/no-mistakes/reference/repo-config/#prappendix) reference for
rendering behavior and provider caveats. Invalid modes fail config loading.
`pr.template`, `pr.publish_intent`, and `pr.intent` are not machine-wide settings.

### repository_overrides

Machine-local settings scoped to one repository by remote host and full repository path.
This lets one machine add checks, lower command scheduling priority, add review, documentation, and live-validation guidance, choose review-loop agents, or apply ticket conventions without adding settings to that repository.
Remote hosts are matched case-insensitively.
HTTP, HTTPS, SSH, and Git-protocol URLs, plus scp-style remotes, are accepted; the transport scheme is not part of the match.
A URL's scheme-default port (80, 443, 22, or 9418 for HTTP, HTTPS, SSH, or Git) matches an omitted port; non-default ports remain distinct.
IPv6 addresses are canonicalized, with bracket boundaries preserved so a port cannot be confused with address text.
For `github.com`, `gitlab.com`, and `bitbucket.org`, repository paths are also matched case-insensitively and without a trailing `.git`, across equivalent HTTPS, SSH URL, and scp-style remotes.
On every other host, repository path case and a trailing `.git` are significant.
GitLab subgroup paths are preserved.
On other SSH hosts, rooted paths (`host:/...` or `ssh://host/...`) remain distinct from home-relative scp paths (`host:...`).

```yaml
repository_overrides:
  https://github.com/acme/widget.git:
    commit:
      branch_pattern: '([A-Z]+-[0-9]+)'
      fix_message: '{{.Branch}}: {{.Summary}}'
    pr:
      title_format: '{{.Branch}}: {{.Title}}'
```

Formatting fields are `commit.branch_pattern`, `commit.branch_replacement`, `commit.fix_message`, `commit.trailers`, and `pr.title_format`; each retains the same fail-closed validation as its global or repository-config equivalent.
`ci.end_at_green` sets [`ci_end_at_green`](#ci_end_at_green) for the matching repository only.
A `commit.branch_replacement` must be paired with `commit.branch_pattern` in the same override.
Precedence for these formatting fields is explicit: `.no-mistakes.yaml` wins for every field it sets, then a matching machine-local override, then the plain global value, then the built-in default.
As with the global replacement, a repository `commit.branch_pattern` replaces the matching machine-local pattern and clears its replacement.
Repositories matching no block keep existing global and built-in behavior.

#### Machine-local PR publication defaults

A matching entry can select a repository's existing PR template without committing `.no-mistakes.yaml`:

```yaml
repository_overrides:
  https://github.com/acme/widget.git:
    pr:
      template: .github/pull_request_template.md
      appendix: collapsed
      update_text: keep # keep | regenerate (default)
```

`pr.template` selects a repository-relative file, never local template contents. It uses the same [path and file validation](/no-mistakes/reference/repo-config/#prtemplate) as the repository setting, and its bytes are read only from the pinned trusted default-branch tree, never from the pushed branch or worktree.
`pr.appendix` accepts `full`, `collapsed`, or `minimal` and can be set with or without `pr.template`; it uses the same [appendix and attestation behavior](/no-mistakes/reference/repo-config/#prappendix) as the repository setting. When template mode is active, author-edited narrative is preserved on later updates.
`pr.update_text` accepts `keep` or `regenerate`. The default is `regenerate`, also used when the key is absent. `regenerate` replaces the title and body on update, as today, but only while the live body carries no owned appendix markers. Once `keep` has created or updated a PR, that PR keeps its title and narrative even after the key changes back to `regenerate` or is removed, the same rule that stops removing `pr.template` from switching an owned body back. `keep` leaves the live title unchanged and keeps the narrative above the appendix byte for byte, the same preservation [`pr.template`](/no-mistakes/reference/repo-config/#prtemplate) already uses, including when that repository has no template file. The step still creates the pull request when none exists: the ordinary drafter supplies the title and narrative, and the evidence is stored as that owned appendix. Every later update refreshes the appendix, or the `minimal` risk line, and the attestation, so they match the current head. If that narrative and the evidence cannot fit the publication budget, the step fails instead of truncating them. A configured `pr.title_format` still redrafts the bare title. A description supplied with [`axi run --pr-body-file`](/no-mistakes/reference/cli/#supplied-pr-title-and-description) is published as that same owned narrative whatever this key says, so `regenerate` keeps it too. An existing body that already carries an unowned attestation is refused until that generated evidence is separated from the narrative, the same adoption rule as template mode. To prepare an already open PR that an earlier `regenerate` run published, move its generated evidence out of the body by hand once before enabling `keep`. Any other value fails config loading. A repository `.no-mistakes.yaml` cannot set this key, and it is not a machine-wide `pr` setting.
For `pr.template`, a non-empty trusted repository value wins over the matching machine-local value. For appendix inheritance, see [`pr.appendix` precedence](#prappendix).
`pr.template` is available only under `repository_overrides`, not as a machine-wide PR setting. `pr.publish_intent` and `pr.intent` remain trusted-repository-only.

#### Machine-local review, documentation, and test guidance

A matching entry can add review rules, documentation policy, and a live-validation runbook for that one repository, without committing anything to it:

```yaml
repository_overrides:
  https://gitlab.example.com/group/app-one.git:
    review:
      path_instructions:
        - path: "**/*.cs"
          instructions: |
            Sync wording is always "sync from <upstream>": it is a one-way overwrite, never a merge.
    document:
      instructions: |
        Configuration keys are owned by docs/reference/config.md.
    test:
      instructions: |
        Never install, launch, or test on a physical device; drive the emulator only.
```

`review.path_instructions` behaves like the [global list](#reviewpath_instructions): its rules render in their own labeled section after the global rules and before the repository's trusted rules, and they count toward the same combined limits.
`document.instructions` is added to the document step's prompt in a labeled section before the repository's trusted [`document.instructions`](/no-mistakes/reference/repo-config/#documentinstructions), and like that field it augments the built-in placement policy and cannot weaken it.
`test.instructions` is added to the Test step's repair and evidence prompts in a labeled section before the repository's trusted [`test.instructions`](/no-mistakes/reference/repo-config/#testinstructions) runbook.
All three are additive only: the repository's trusted values still apply in full, and a pushed branch can supply none of them.
Under `review` only `path_instructions` is accepted, under `document` only `instructions`, and under `test` only `instructions`; settings that could weaken a gate, such as `no_ci`, `allow_repo_commands`, or `pr.base_branch`, are not accepted here.
Changes apply to the next run, and to a run recovered after a daemon restart, which re-reads this file.

Eval replay cases store no remote URL, so a replay does not apply a matching entry's review, documentation, or test guidance.

#### Machine-local review agents

A matching entry can choose the review loop's harnesses for that one repository, with the same roles and fields as the global [`review_agents`](#review_agents) block:

```yaml
review_agents:
  reviewer: {agent: claude}
  fixer: {agent: codex}
repository_overrides:
  https://github.com/acme/widget.git:
    review_agents:
      reviewer:
        agent: opencode
        model: openrouter/z-ai/glm-4.6
```

Each role the entry names replaces the global entry for that role whole, including its `fallback` and `after_round`; roles it omits keep the global value. Above, `acme/widget` reviews on OpenCode and still fixes on Codex, and every other repository keeps both global roles. An entry without `review_agents` changes nothing.
Entries are validated at load with the same rules and messages as the global block, prefixed with the override's normalized remote.
The entry is matched against the registered repository's remote, so a pushed branch can never select it, and the repository's own `.no-mistakes.yaml` still cannot set `review_agents`.
Like the global block, a [per-run Pi profile](#per-run-pi-profiles) pin replaces every role and refuses a non-Pi one.

#### Machine-local commands

A matching `commands` block supplements the repository's trusted commands; it never changes their strings or removes them.
Repository command selection still comes from the trusted default branch, or the pushed branch only with trusted `allow_repo_commands: true`.
Only the operator's global config can supply these local settings, never a repository's `.no-mistakes.yaml`.
With no matching command override, execution remains unchanged.

```yaml
repository_overrides:
  https://github.com/acme/widget.git:
    commands:
      test:
        additional:
          - /opt/local-checks/widget-smoke
        nice: 10
      lint:
        additional:
          - /opt/local-checks/widget-policy
      prepare:
        nice: 10
```

| Field | Supported commands | Meaning |
| --- | --- | --- |
| `additional` | `test`, `lint` | Ordered list of separate shell checks added after the repository check; every check must succeed |
| `nice` | `prepare`, `test`, `lint`, `format` | POSIX niceness adjustment from `0` to `19`; `0` leaves scheduling unchanged |

Test runs the committed command first, then each added command in a separate shell, retaining a failure from either source even when another check succeeds.
Test still performs its unconditional agent-driven end-user scenarios afterwards.
`commands.test.additional` is the admitted binding for a required check the repository's `commands.test` does not cover: the Test baseline owns it and runs it before the evidence turn, outside the evidence agent's write boundary.
Run intent, a verification plan, or an approval of a script by path or digest never admits a check, and the evidence agent reports such a request as an `ask-user` warning instead of running it.
The evidence agent does not report linters, formatters, or static analysis as unadmitted; Lint and `commands.lint.additional` own those.
Lint runs additional checks after the existing lint duty, including agent-driven lint when `commands.lint` is empty.
An added check's failure parks the step rather than silently passing; existing explicit approval rules still apply.
Its finding names that machine-local check and its exit code, and never attributes the failure to the committed command, including when the committed command is empty.
`additional` is refused for preparation and formatting, because those commands are not independent check gates.
Replacement command strings, `command`, `replace`, `skip`, per-command `env`, unknown command names, empty additional checks, and niceness outside `0` through `19` are configuration errors.

Overrides are always declared, never silent: whenever a command runs under any of these settings, its step log states `machine-local overrides applied to commands.<name>:` followed by the niceness and the added checks, once per step rather than per check, and Test passes the same declaration to its agent for the testing summary.
These settings are scoped to configured shell commands and their local checks, not agents, built-in Git operations, forge commands, or repository-declared extra gates.

There is no per-command environment override.
Toolchain paths (such as `PATH`) and parallelism settings (such as `GOMAXPROCS`) come from the operator's own environment, which the daemon captures at startup and passes to every configured command; [Environment the daemon sees](/no-mistakes/reference/environment/#environment-the-daemon-sees) owns where to set them.

`nice: 10` invokes the POSIX `nice -n 10` utility around the command shell, adding ten to its inherited niceness, not setting an absolute priority.
Positive niceness is refused on Windows; set resource limits in the operator's own environment there.
A missing `nice` utility fails the command rather than silently ignoring the request.

Before executing an opted-in run, no-mistakes records the full resolved configuration in `<NM_HOME>/logs/<run-id>/command-config.ndjson`, including the unchanged team command strings, added checks, niceness, trusted-config SHA, and tool build.
It also records the values configured commands inherit from the daemon's environment for `PATH`, `GOMAXPROCS`, `MAKEFLAGS`, `CARGO_BUILD_JOBS`, and `CMAKE_BUILD_PARALLEL_LEVEL`, omitting any that are unset; these values appear only in this file, never in step logs, agent prompts, findings, or the PR.
This record is independent of optional eval capture.
Recovery appends a new snapshot of the configuration it resolves, including removal of a previously active local override.
A snapshot write failure stops execution before checks run.
The file is private local evidence, restricted to owner-only permissions on POSIX on every write (including a file left from an earlier snapshot) and excluded from PR and test-evidence publication.

### intent

Transcript-based user-intent extraction settings.
When enabled and no intent was supplied directly for the run, no-mistakes can read recent local agent transcripts, match the session that produced the change, summarize the author's intent, and pass that summary to rebase, review, test, document, lint, CI auto-fix, and repository gate repair prompts.
For PR-drafting context and publication, see [`pr.publish_intent`](/no-mistakes/reference/repo-config/#prpublish_intent).

|      |          |
| ---- | -------- |
| Type | `object` |

| Field                     | Type       | Default | Description                                                |
| ------------------------- | ---------- | ------- | ---------------------------------------------------------- |
| `intent.enabled`          | `bool`     | `true`  | Enable transcript-based intent extraction                  |
| `intent.threshold`        | `float`    | `0.2`   | Minimum raw match score for selecting a transcript session |
| `intent.slack_days`       | `int`      | `3`     | Extra days to look back before the change window           |
| `intent.disabled_readers` | `string[]` | Empty   | Transcript readers to disable                              |
| `intent.publish_intent`   | `bool`     | `true`  | Permit intent publication when the trusted repository opts in |
| `intent.check`            | `object`   | `off`    | Add deterministic term and pattern checks for run intent       |

Valid `disabled_readers` values are `claude`, `codex`, `opencode`, `rovodev`, `pi`, and `copilot`.

`intent.publish_intent: false` records a caller-side omission under the repository's [intent and validation publication policy](/no-mistakes/reference/repo-config/#prpublish_intent).
The default `true` leaves publication to the repository's trusted [`pr.publish_intent`](/no-mistakes/reference/repo-config/#prpublish_intent).
A run records the folded decision (the `axi run --no-publish-intent` flag OR this global default) at start; reruns inherit it, and a mid-run config change never re-publishes.
This field is global-only: a pushed branch's `.no-mistakes.yaml` cannot express it.

#### intent.check

Configure deterministic rules that warn about or reject run intent before pipeline agents act on it. The same `intent.check` block is available in global config and the repository's trusted default-branch config. Global and trusted repository rules combine additively; the stronger mode wins. A pushed branch cannot add, remove, or weaken rules, even when `allow_repo_commands: true`.

```yaml
intent:
  check:
    mode: reject # off (default) | warn | reject
    terms:
      - "internal project label"
    patterns:
      - '(?i)run-[a-z0-9-]+'
```

`terms` match case-insensitive literal substrings. `patterns` use Go RE2 regular expressions and are case-sensitive unless the expression enables `(?i)`. Explicit, inherited, proof, push, rerun, retry, and other supplied intent is checked before it can supersede an active run or start a pipeline agent. Transcript-inferred intent is checked after extraction and before no-mistakes stores or forwards the summary. `--skip intent` does not bypass the policy.

`off` performs no checks. `warn` writes a private local warning and continues. `reject` stops the run. Warning, error, and log messages list matching rule indexes only; they never echo matched text. Warnings are not findings and are never published.

Each config layer accepts at most 32 terms and patterns combined, at most 256 bytes per rule, and at most 8 KiB of rule text. Invalid modes, empty or oversized rules, over-limit policies, and invalid RE2 expressions fail config loading. The default is `off`; leaving `intent.check` unset preserves existing behavior.

The match score is the share of matching files mentioned in a transcript session; deleted files are ignored when the diff also contains non-deleted changes.
All-deletion diffs still match against the deleted changed files.
Mentioning extra files does not reduce the score.
For multi-file diffs, no-mistakes still requires at least two overlapping files and an effective minimum score of `0.5`.
Partial matches older than 24 hours are rejected unless their raw score is at least `0.8`.
If exactly one accepted candidate has a raw score of at least `0.85`, that decisive candidate wins before recency ranking.
Otherwise, accepted candidates are ranked by confidence, which combines the raw score with a small recency boost, with ties going to the most recent matching session, and ambiguous accepted candidates may be disambiguated by the configured pipeline agent.

### evidence_dir

Parent directory for new run evidence. Global-only. A repository cannot set it.

| | |
| ---- | -------- |
| Type | `string` |
| Default | `<NM_HOME>/evidence` |

Set `evidence_dir` to an absolute path, `~`, or a path starting with `~/` (or `~\` on Windows). New runs write `<evidence_dir>/<run-id>`. When the key is absent or empty, `test.evidence.local_root` still selects the parent, with `<NM_HOME>/evidence` as its default. A nonempty `evidence_dir` takes precedence over `local_root`.

If the directory is missing, not writable, not absolute after `~` expansion, or overlaps a default, configured, or recorded worktree placement, no-mistakes logs a warning and uses `<NM_HOME>/evidence`. It does not use `test.evidence.local_root` as that fallback. It does not create a missing directory, and it does not move a directory that already exists.

If the default evidence directory also overlaps a worktree placement, run creation fails rather than writing evidence into a checkout.

A run records its evidence directory at creation. A later change to `evidence_dir` does not retarget that run. A run recorded before this setting existed keeps resolving through `test.evidence.local_root`.

For GitLab image uploads from that run directory, see [Pull request](/no-mistakes/reference/pipeline-steps/#pull-request).

### test.evidence

Test-step evidence storage settings.
By default, evidence artifacts are written to `<NM_HOME>/evidence/<run-id>`.
[`evidence_dir`](#evidence_dir) moves that parent for new runs.
PR artifact rendering, uploads, and evidence-branch publication described below follow [`pr.publish_intent`](/no-mistakes/reference/repo-config/#prpublish_intent).

|      |          |
| ---- | -------- |
| Type | `object` |

| Field                         | Type     | Default                  | Description                                                                |
| ----------------------------- | -------- | ------------------------ | -------------------------------------------------------------------------- |
| `test.evidence.store_in_repo` | `bool`   | `false`                  | Publish test evidence artifacts to the repository's orphan evidence branch |
| `test.evidence.attach_media`  | `bool`   | GitHub: `true`; GitLab: `false` | Upload evidence when the PR is rendered: images/videos to GitHub user-attachments, images to GitLab project uploads |
| `test.evidence.compact`       | `bool`   | `true`                   | Keep the PR Testing section compact; set `false` for inline previews and expanded details |
| `test.evidence.dir`           | `string` | `.no-mistakes/evidence`  | Directory prefix inside the evidence branch                                |
| `test.evidence.branch`        | `string` | `no-mistakes/evidence`   | Name of the orphan evidence branch                                         |
| `test.evidence.commit_message` | `string` | `no-mistakes: evidence for {{.Branch}} (run {{.RunID}})` | Subject template for evidence-branch commits |
| `test.evidence.local_root`    | `string` | `<NM_HOME>/evidence`     | Absolute parent for run evidence when `evidence_dir` is unset             |
| `test.evidence.retention`     | `string` | `336h` (14 days)         | How long a run's evidence survives; `unlimited`/`none`/`off`/`never` or a non-positive duration disables the bound |
| `test.evidence.max_runs`      | `int`    | `200`                    | How many run directories survive regardless of age; `0` disables the bound |

`compact: true` preserves the compact PR Testing section. Set `compact: false` to opt into inline screenshot/GIF previews, video embeds, visible artifact `content` blocks, individual test-command bullets, and a summary bullet. Both modes retain inspectable artifact links alongside previews when published links are available. This presentation setting does not enable uploads or evidence publication; for commit-pinned inline images, also enable `store_in_repo`.

Neither mode inlines an evidence file or names its local path, because a raw capture can hold agent prompts and local execution context.
A file that is neither published nor uploaded renders as its label and SHA-256 digest, so a reviewer with access to the run can match the exact file.

Non-compact sections are taller and can approach GitHub's PR body size limit sooner, especially with many screenshots. Repository weight is unchanged: with `store_in_repo` enabled, the same artifacts are committed to the evidence branch in either mode. Pipeline steps and their order are unchanged.

The test step always collects evidence outside the worktree, so artifacts never enter the branch under validation.
On GitHub.com and GitHub Enterprise Cloud, image and video artifacts that pass GitHub's attach rules (png, jpg, jpeg, gif, webp, svg, mp4, mov, webm; images at most 10 MiB and videos at most 100 MiB) are uploaded to GitHub user-attachments when the PR body is rendered, unless `attach_media` is false. Setting `attach_media: false` disables uploads even when `store_in_repo: true`; evidence-branch publication and its commit-pinned links remain enabled.
The same setting gates GitLab evidence uploads, which require explicit `attach_media: true` in global or repository config. With missing or empty configuration, or when it is false, the PR step does not upload images to the GitLab project and does not add an Evidence section for them.
GitHub uploads need the raw GitHub token, which the PR step reads once per PR render with `gh auth token`; when that read fails, the step logs one line and skips every remaining upload in that render instead of asking again per file. If your `gh` sits behind a credential vault or disclosure gate that prompts before it releases the token, set `attach_media: false` so the PR step never asks for it.
For GitHub attachments, the testing section embeds the returned image markdown or bare video URL so remote reviewers can open the media. Upload is fail-closed: any error, unsupported type, oversize file, GitHub Enterprise Server, non-GitHub forge, or GitHub App/Actions token falls back to the configured evidence presentation rather than a dead attachment URL. Published evidence retains commit-pinned links, with previews when `compact: false`; unpublished evidence files render as their label and digest. Artifact `content` remains inline or collapsible according to `compact`.
When `store_in_repo` is true for a GitHub repository, the PR step copies that directory onto `branch` under `<dir>/<branch-slug>` in the code branch's push-target repository (the fork when fork routing is configured), pushes it, and links the artifacts from the pull request body.
Published text files get the same path redaction as the PR title and body, so a path under the operator's home is committed with that part rewritten to `~`. Before that, the run's evidence directory is rewritten to `{run-evidence}`, so neither its run ID nor its location is committed, and the run's worktree root, and any path into another run worktree under `<NM_HOME>/worktrees/<repo-id>/<run-id>`, is rewritten to `{run-worktree}` (a bare `<NM_HOME>/worktrees` or `<NM_HOME>/worktrees/<repo-id>` to `{worktrees}`), because the repo id is a hash of the local checkout path and `NM_HOME` may sit outside the home directory. A file is not judged to be text or binary by its bytes: UTF-16 with a byte-order mark (what Windows PowerShell 5.1 redirection writes) and UTF-8 that holds a NUL byte are redacted the same way, and a file in any other encoding, such as an OEM code page, a log cut in the middle of a character or UTF-16 without a byte-order mark, is withheld when it names one of these paths. Every other published file, binary and visual artifacts among them, names none and is published as written, and the local evidence files are never changed.
A file that carries the fixed wording of a pipeline prompt is withheld from the branch whole: redaction only trims path prefixes, and a captured agent prompt is not evidence to publish. Every file is checked on its own bytes, not only clean UTF-8 text, so a capture saved as UTF-16 (the default of Windows PowerShell 5.1 redirection) or holding a stray NUL or invalid byte is withheld too, and so is a binary artifact that carries the wording uncompressed. The check does not look inside a compressed archive. The PR body cites a withheld file by its label and SHA-256 digest, the PR step logs how many files it withheld, and the rest of the run's evidence still publishes. A run whose only evidence is withheld pushes nothing.
When both `attach_media` and `store_in_repo` apply, the testing section carries the user-attachments embed in addition to the commit-pinned git link.
The branch is an orphan: it shares no history with your code branches, so evidence never reaches the default branch. Links use the evidence commit rather than the branch, so they keep resolving after later runs.
Branch slashes become nested directories, unsafe branch characters are replaced, and an empty branch slug falls back to the run ID.
`branch` must be a valid Git branch name; an invalid value fails the config with the offending key and value.
`commit_message` supports literal text and two placeholders: `{{.Branch}}` (the code branch name) and `{{.RunID}}` (the run ID). It follows the same template restrictions, size limits, and unsafe-character rules as [`commit.fix_message`](#commitfix_message); an invalid template fails configuration loading, and a subject that fails validation at publish time leaves the evidence unpublished.
The publisher never force-pushes. It appends to the fetched evidence-branch tip with a fast-forward push, retries one lost race, and refuses to use the run branch, default branch, or an existing branch whose tip lacks the `.no-mistakes-evidence` marker.
Publication is also refused when the remote cannot be read or pushed, an artifact exceeds 64 MiB, a run exceeds 500 files or 256 MiB, or another writer wins the retry. The PR body then renders those files as unpublished instead of adding links that would not resolve.
Evidence-branch publication currently supports GitHub links only. On other providers, no evidence branch is pushed. GitLab image uploads are independent of these publication settings; see [Pull request](/no-mistakes/reference/pipeline-steps/#pull-request).
Enabling this pushes a branch to your remote, so pick a `branch` name your CI workflows do not build.

#### Local storage and cleanup

The default evidence location is under the app root rather than the system temp directory; [`evidence_dir`](#evidence_dir) and `local_root` can select a different parent. On Linux the daemon runs from a service unit that does not export `TMPDIR`, so the old temp-directory default resolved to the shared `/tmp`, which current Ubuntu mounts as a RAM-backed `tmpfs`. The app root is disk backed on macOS, Linux, and Windows alike.

no-mistakes reaps its recorded run directories itself rather than relying on an operating-system temp cleaner. Unrecognized directories under an evidence root are left untouched.
The daemon's [source retention rules](/no-mistakes/concepts/daemon/#what-it-does) keep worktrees, not evidence: a dirty or unreadable retained checkout does not hold its run's evidence back.

- A finished run that produced no artifacts leaves nothing behind.
- Recorded run directories older than `retention` are removed.
- Whatever recorded run evidence survives across the current, historical, and legacy roots is trimmed to one shared `max_runs` budget, oldest first.
- A run that is still pending or running is never touched.
- A `ci_monitor_interrupted` run keeps its evidence while its checkout's head is unreadable or differs from the run's recorded head, since that checkout may still hold an unpushed CI auto-fix commit.
- A run held at an unresolved [native agent safety refusal](/no-mistakes/reference/pipeline-steps/) keeps its evidence until that refusal is resolved, as described in [Daemon & Worktrees](/no-mistakes/concepts/daemon/#what-it-does).

Reaping runs after each finished run and again at daemon startup. An upgraded daemon also drains the pre-relocation directory in the system temp directory under the same rules; nothing is migrated, because absolute paths recorded in older pull request bodies name the old location.

`local_root` must be an absolute path outside `<NM_HOME>/worktrees`; a relative or managed-worktree path fails daemon startup and prevents new or recovered runs from starting. Because `retention` bounds how long the local copy of a file a PR body cites by digest stays available, raise it rather than lowering it if your reviews run long.

The publication fields are global defaults. Repo config can override `store_in_repo`, `attach_media`, `compact`, `dir`, and `commit_message`; it can override `branch` only through the trusted default-branch copy. `local_root`, `retention`, and `max_runs` are global-only: a repository does not get to name a filesystem path this machine's daemon writes to, or set the retention budget for a directory every repository on the machine shares.

`test.evidence.retention` and `test.evidence.max_runs` also bound `<NM_HOME>/logs/<run-id>` directories (per-run step logs), reaped on the same cadence under the same active-run, interrupted-CI and safety-refusal guards rather than through a second config surface for the same kind of per-run diagnostic artifact.

### eval

Local review-evaluation corpus settings for [`no-mistakes eval`](/no-mistakes/reference/eval/).

|      |          |
| ---- | -------- |
| Type | `object` |

| Field                     | Type   | Default | Description                                                            |
| ------------------------- | ------ | ------- | ---------------------------------------------------------------------- |
| `eval.capture_provenance` | `bool` | `true`  | Record the exact commit and configuration inputs a replay needs        |
| `eval.auto_capture`       | `bool` | `true`  | Collect eligible review cases and fixed CI false negatives automatically |
| `eval.max_cases`          | `int`  | `200`   | Retention target for automatic collection; `0` keeps every case        |
| `eval.diversified_size`   | `int`  | `32`    | Cap on the official gold-only `diversified` set; `0` is one gold case per stratum |

`capture_provenance` is what makes a review pass replayable at all. It is recorded when the round is written and cannot be added afterwards, because the pinned configuration is a point-in-time snapshot, so a run reviewed with it off can never be captured later.
New Review rounds retain their trusted configuration SHA even with this setting off, so [explicit scope decisions](/no-mistakes/reference/cli/#no-mistakes-axi-respond) remain source-bound without storing eval configuration snapshots.

`auto_capture` collects without any command: when an eligible run finishes, its decided review rounds become cases and fixed `ci-check` and `ci-review-bot` findings become Review false negatives. It does nothing while `capture_provenance` is off. Collection runs after the pipeline has already reported its outcome and can never change it; a failure is logged and nothing else. The [Evaluation toolkit](/no-mistakes/reference/eval/#how-cases-are-collected) owns eligibility and labeling details.

`max_cases` sets the retention target enforced after automatic collection. When it is exceeded the oldest unprotected cases are dropped first. A case with a replay in progress or recorded candidate replays is protected, so the corpus can remain above the target rather than invalidate a comparison you have spent tokens on. Cases from the same repository share one local object pool, so a case costs its own records plus the objects its commits introduced rather than a copy of the repository.

`diversified_size` caps the official gold-only eval set used by `eval run --cases diversified`. Selection is stratified and pinned; unlabeled cases never fill it. `0` keeps one gold case per stratum with no Hamilton bound. Corpus retention (`max_cases`) and this official-set cap are different knobs.

These are operator settings for this machine's local disk, so they are global-only: an `eval` block in a repository's `.no-mistakes.yaml` is ignored. Corpus storage stays under `<NM_HOME>/eval` and no-mistakes never uploads it; replay still sends code to the selected agent's configured model provider as described in the [Evaluation toolkit](/no-mistakes/reference/eval/).

### providers.github.draft_pull_requests

Open pull requests created on GitHub as drafts (`gh pr create --draft`).

| | |
|---|---|
| Type | `bool` |
| Default | `false` |

Only affects PR creation; existing PRs are not toggled between draft and ready. GitHub only — ignored for other providers.
This is a global default. Per-repo config can override it via `providers.github.draft_pull_requests`.

### providers.gitlab.draft_pull_requests

Open merge requests created on GitLab as drafts (`glab mr create --draft`).

| | |
|---|---|
| Type | `bool` |
| Default | `false` |

Only affects MR creation; existing MRs are not toggled between draft and ready. GitLab only — ignored for other providers.
This is a global default. Per-repo config can override it via `providers.gitlab.draft_pull_requests`.

### providers.bitbucket.draft_pull_requests

Open pull requests created on Bitbucket Cloud as drafts (`"draft": true` in the create-PR API request).

| | |
|---|---|
| Type | `bool` |
| Default | `false` |

Only affects PR creation; existing PRs are not toggled between draft and ready. Bitbucket only — ignored for other providers.
This is a global default. Per-repo config can override it via `providers.bitbucket.draft_pull_requests`.

### providers.azuredevops.draft_pull_requests

Open pull requests created on Azure DevOps as drafts (`az repos pr create --draft true`).

| | |
|---|---|
| Type | `bool` |
| Default | `false` |

Only affects PR creation; existing PRs are not toggled between draft and ready. Azure DevOps only — ignored for other providers.
This is a global default. Per-repo config can override it via `providers.azuredevops.draft_pull_requests`.

### providers.origin.draft_pull_requests

Open pull requests created on Cursor Origin as drafts (`origin pr create --status draft`).
When false (the default), no-mistakes passes `--status open` because the Origin CLI otherwise defaults to draft.

| | |
|---|---|
| Type | `bool` |
| Default | `false` |

Only affects PR creation; existing PRs are not toggled between draft and ready. Cursor Origin only — ignored for other providers.
This is a global default. Per-repo config can override it via `providers.origin.draft_pull_requests`.

## Environment variables

See [Environment Variables](/no-mistakes/reference/environment/) for `NM_HOME`, `NM_DAEMON_CONNECT_TIMEOUT`, Forgejo host and token settings, Bitbucket Cloud credentials, and update-check suppression.
