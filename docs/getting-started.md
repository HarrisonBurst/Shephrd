# Getting started

This guide sets Shephrd up on one machine, then across three. The [system design](design.md) and [specs](systems/) explain why it works this way.

## One machine

### Initialize

```sh
shephrd init
```

This writes `~/.config/shephrd/config.toml`, creates the store, and makes this machine the home host. Set `cli_path` in that file to an absolute, stable installed Shephrd executable before starting runs or plugins. For example, on m4 use `cli_path = "/etc/profiles/per-user/harrison/bin/shephrd"`; on Fedora workhorse use `cli_path = "/home/harhsieh/.nix-profile/bin/shephrd"`. Do not use a Nix store path or copy the other host's value. The path must exist, be executable and initially match the host binary's release. The configuration names your main driver `main` and grants it `land` and `discard`, so it can accept and land code in its own trees; discarding still needs explicit per-action user approval.

Choose a default harness and model:

```toml
[defaults]
harness = "claude-code"
model = "claude-opus-5-5"
```

Route roles or repositories to other harnesses with `[[routes]]`:

```toml
[[routes]]
role = "worker"
harness = "codex"
```

### Register repositories

```sh
shephrd repo add ~/src/my-tool
shephrd repo add ~/src/api --setup "make deps"
```

Code lands through each repository's landing mode, and there is no default, so nothing is pushed by accident:

```toml
[repos.my-tool.landing]
mode = "direct"            # merge into the default branch and push it

[repos.api.landing]
mode = "pull_request"
forge = "github"
merge = "external"         # someone merges on GitHub; shephrd task verify proves it
```

`pull_request` mode needs the GitHub plugin; see [plugins](#plugins).

Use `task accept` with a `land` grant to publish a new PR before pushing or opening one yourself on the reserved attempt branch. If the branch or a PR already exists, accept will not update or adopt it. Inspect it on the forge. Register an authorized external draft with `shephrd task register-pr <task> <url-or-number>` as owner, or `shephrd task register-pr <url-or-number>` from the current worker run. Repeat after each authorized pushed review checkpoint, seal the final pushed result, and use `shephrd task verify <task>` after merge. Registration alone does not publish, enable stacking, or authorize any GitHub changes. On an already merged, never-registered PR, the owner can backfill only if an exact pre-merge attempt seal, a historical PR review of that SHA, and the carrier proof survive. If proof is missing, keep the task and workspace open; do not probe with accept. For review fixes, send the worker a message and review the new seal. The task owner can then run `shephrd task update-pr <task>` with a `land` grant to fast-forward the same Shephrd-created PR. This does not merge or retarget it. For `merge = "shephrd"`, a separate `task accept` can request the managed merge after review. If the push advances the branch but Shephrd cannot confirm the updated PR, inspect the PR and branch manually before deciding how to proceed. Do not assume the seal merged or retry to bind it. If a read-only preflight fails, fix the cause before retrying accept. An interruption after publication starts may need manual recovery instead. Inspect the branch and forge before taking further action. If Shephrd reports an unverified PR number and URL, use them to find the PR, not as proof that publication succeeded. Retrying does not recreate a PR or branch after publication has started.

A successful `task verify` or final `task accept` can close the task while keeping one or more workspaces. Check `retained` in the result and the `workspace.retained` reason in your inbox or task events. Uncommitted files, including ignored ones, and commits beyond the proved result are not automatically discarded. Inspect and save any local work before addressing the reported reason, then run `shephrd workspace reconcile` to retry release. The daemon retries initial cleanup that was interrupted before Shephrd recorded an outcome. It also retries when a run that blocked cleanup is confirmed exited. It does not keep probing workspaces already known to be dirty or on an unreachable host. After remediation, run `workspace reconcile` rather than accepting or verifying the closed task again. Intentional discard still needs its own approval and grant. If an attempt discard on an open task is unconfirmed, do not resume that attempt. Retry the authorized discard or start a fresh attempt.

Before upgrading, inventory open PRs and unpushed review seals. Install the complete squash-proof series together on the home and repository hosts, with matching CLI and forge plugin. Do not install the accept guard (#44) alone: it removes implicit review pushes, and older binaries must not be used to bypass that protection. Legacy landing rows without Shephrd origination evidence do not qualify for `update-pr` or managed merge, even if they still support status and verification. Plan separately authorized handling on the forge for those PRs and retain local seals. After a merge, run `task verify` rather than treating a PR or branch tip as proof. Workers do not push during the transition.

### Run the daemon

```sh
shephrd daemon
```

The daemon wakes sub-drivers when their workers report, starts continuation turns, stops inactive runs, pushes inbox items and delivers plugin events. Run it whenever Shephrd is in use, as a launchd agent on macOS or a systemd user service on Linux with lingering enabled, so it outlives your login. Give the service a `PATH` that reaches `git` and your harnesses. Without it every command warns `daemon_not_running`. On upgrade, install the matching release on home, client and worker hosts, restart the daemon from the activated installed path (on workhorse, use `systemctl --user restart shephrd-daemon.service`), and update any pinned SSH forced commands. Only then allow the new binary to migrate the store. Existing supervisors stay on their original binaries; their briefs, harness commands, private turn lookups and plugin callbacks use the installed path for new execs. Keep the old binaries available until those runs finish: do not garbage collect their store paths. A baseline release with this configuration must be installed before a later schema-changing upgrade; it cannot repair a brief or `run.json` created by an earlier release.

### Install the main driver's skill

The main driver is any agent session you talk to. Give it Shephrd's skill:

```sh
mkdir -p ~/.claude/skills/shephrd
shephrd skill main | jq -r .text > ~/.claude/skills/shephrd/SKILL.md
```

Sub-drivers and workers get their guidance in every brief, so nothing else is installed. Reference sections, such as recovery, are read on demand with `shephrd skill main --section recovery`. Adjust any role's guidance in configuration:

```toml
[skills.worker]
extend = "/path/to/house-rules.md"
```

### Receive results

Results, questions and held tasks reach the main driver's durable inbox without delivery configuration. The owner uses `shephrd inbox` or `shephrd inbox wait --after <last-received-item-id>` (start at `0`), reads each real item and any referenced artifacts, shares the findings with the user, then explicitly runs the item's `next.ack` command after handling it. A delivery receipt or a completed turn does not acknowledge an item. A restarted watch rescans pending unacknowledged IDs, including IDs at or below its cursor; deduplicate repeated IDs. Idle watches print nothing. Check `shephrd task show` before calling work complete: a reused sub-driver is done only after all requests are answered. Accept report or answer tasks with `shephrd task accept <task>` without a grant; `task deliver` remains a compatibility alias. A sub-driver accepts its own children, and the main driver accepts only the parent once every child is closed, including done code awaiting merge. Accepting code can land it and needs `land`, and a standing `land` grant is prior authorization. Discarding needs `discard` plus explicit per-action user approval, even with a standing grant. Code in pull-request mode stays done until the pull request merges. In Claude Code, install the main-driver skill above and have that session arm its own long-running background `inbox wait` at session start: each actual stdout item is a turn-level notification, while idle and reconnect are silent. No second terminal, external sender, driver registry or incoming connection on the client host is needed. For optional webhook/plugin delivery, configure a provider:

```toml
[drivers.main.delivery]
provider = "webhook"
url = "https://example.internal/shephrd"
secret_file = "/run/secrets/shephrd-webhook"   # mode 0600
```

Webhook deliveries are signed in the Standard Webhooks style and remain compatible with plugins; they never ack.

### Local Pi main

Choose one mode. There is no automatic fallback:

- **Ordinary local Pi:** without registration, delegate normally. Viewing alone never enables private review.
- **Delegation with private review:** run `shephrd main interactive --manual` as the local main operator without registration. Keep one persistent supervised session. Use normal plugins and Pi defaults, no main_pi or main start required. New driver questions get scoped advice or appear under Awaiting you. Pull reasons with `shephrd main decisions`. A competing launch invalidates review until restart. Existing authority and approvals still apply.
- **Registered Pi:** after explicit Pi registration, `shephrd main interactive` requires an idle coordinator. Its TUI receives no coordinator credentials. Normal driver commands including delegation stay fenced.

Both supervised modes require a foreground terminal on home, Pi on PATH. Only registered Pi needs a [configured model and no Shephrd plugins](systems/coordination.md#local-pi-pinned-report-clarification). Pi extensions can still load in the foreground. Ask authorized main for status via `shephrd task list`, `shephrd task show <task>` and `shephrd inbox`. For recorded choices use [main decisions](systems/commands.md#surface-mailbox-substrate).

Configure a [scoped viewer](systems/commands.md#identity-and-authorization) separately. A main driver in Pi can install the [Pi inbox extension](#plugins) and call `shephrd_inbox_passive` once from the main-driver skill to request passive viewing, not follow-up turns. Keep the four inbox helper modules alongside the entry outside auto-discovery; load only `shephrd-inbox.ts`. Configure [viewer and display inputs](systems/notifications.md#passive-pi-presentation) separately. Use `SHEPHRD_PI_PASSIVE_FILE` alongside local main authority. Without trusted display input, counters and explicit F6 still work but automatic previews do not. A new unmarked session remains unwatched.

For unattended handling in one trusted Pi main session, use /shephrd persistent on or press p in F6. Use a matching current viewer and CLI against the same main inbox. Leave Pi running. Check Persistent on in the status line. The session resumes this choice and processes pending, not manually read items, including older backlog. Pending user decisions remain in Awaiting you. Turn it off with p or /shephrd persistent off. This stops new turns, not a running one. Inspect interrupted or uncertain attempts manually in F6 and the operational inbox. Full reports enter private session history and model context. Collapsed supported tools show just their name; errors, expanded tools and tools without renderers retain their usual output. Keep the terminal private.

Offline tests with installed Pi exercise the extension loader and TUI, not live model behavior, personal extension combinations, real screen locking or cross-machine synchronization. Rollout requires separate approval and a rollback plan.

To discuss one update, press F6, highlight it under Unread and press `c` **before** opening details. This adds the update to Pi session history as quoted context and marks that revision read, not acknowledged. Your draft stays in place. Send your own follow-up when ready. If busy, retry when Pi and its queue are idle. Enter still just opens details and marks read.

For cutover, quit the previous Pi process and stop any separate inbox wait first. Replace the entry and main skill together, never stack extensions. Legacy markers do not opt in. Use `/shephrd-inbox on` to enable the status line and F6 without a model turn. Use `/shephrd-inbox off` to return to manual handling on this branch, including after reload. Only explicit `on` restores viewing. Turning viewing off does not stop private review. To roll back versions, quit Pi first and restore only the prior entry and matching skill. Old marked sessions can resume automatic turns under that version. Check pending items before handling; never blindly repeat an answer or acknowledgement. Codex can use the generic inbox/watch commands; first-party turn delivery for Codex is not included.

## Three machines

The [command spec's example](systems/commands.md#example-three-machines):

| Machine | Role |
|---|---|
| `workhorse` | Home host: store, daemon, repositories, sub-drivers and workers |
| `hermes` | Client host: the main driver |
| `laptop` | Worker host: extra sessions for `workhorse` |

On **workhorse**, initialize as above and set its own `cli_path`, then declare the worker host:

```toml
[hosts.laptop]
ssh = "me@laptop"
```

In `~/.ssh/authorized_keys` on workhorse, pin each caller's key to its identity:

```text
command="shephrd serve --as driver:main",restrict ssh-ed25519 AAAA... hermes
command="shephrd serve --host laptop",restrict ssh-ed25519 AAAA... laptop
```

On **hermes**:

```sh
shephrd init --home me@workhorse
```

Every command on hermes, including `inbox wait`, is forwarded outbound to workhorse over SSH as the key's driver identity, with the same inputs and outputs. A dropped connection is retried with the same key for mutations; if every attempt fails the command exits 3, meaning the outcome is unknown and is safe to retry with the same `--key`. Restart a dropped inbox watch with the last received ID; pending items will be rescanned.

On **laptop**:

```sh
shephrd init --host laptop --home me@workhorse
```

Set laptop's own `cli_path` to its installed binary before running sessions, and in laptop's `authorized_keys`, pin workhorse's key to the agent:

```text
command="/absolute/path/to/laptop/installed/bin/shephrd agent",restrict ssh-ed25519 AAAA... workhorse
```

Register a repository that lives on the laptop from workhorse with `shephrd repo add --host laptop /path/on/laptop`. Its sessions run on the laptop and report back through workhorse. If the laptop sleeps, its runs become `unknown` and nothing that needs them gone proceeds until it returns. All three machines must run the same Shephrd release.

## Plugins

Plugins are declared only in the home host's configuration. A package is a git repository pinned to a commit, or a local path:

```toml
[packages.firstparty]
path = "~/.nix-profile/share/shephrd"   # the Nix package, or this repository after make plugins

[plugins.github]
package = "firstparty"

[plugins.github.options]
merge_method = "squash"
```

| Plugin | Provides |
|---|---|
| `github` | The forge for `pull_request` landing, through an authenticated `gh` CLI. |
| `herdr`, `cmux`, `rex` | Presentation: each task gets a terminal tab, labelled with its human-readable title, where the harness runs its own interface for every turn. An empty title falls back to the stable task ID; duplicate titles may produce identical labels, while Shephrd keeps task identity in its metadata. A reported turn exits its own terminal process, closing the tab; continuation opens a fresh tab and resumes the same native harness session. A turn without a report or a harness that failed to start shows a task-log hint and holds the terminal until Enter or supersession. Execution never closes a tab by endpoint ID. Set `presentation = "herdr"` (or `"cmux"` or `"rex"`) in the host's configuration. Herdr's options are `workspace`, a workspace label or ID that is created when missing (default `Shephrd tasks`), and `socket` when Herdr is not on its default socket. cmux needs `socket` and `window`, and its socket must accept outside processes: set its socket control to password mode and give the plugin `password`. Rex opens each tab in the session named by `session`, a session label or ID that is created when missing (default `Shephrd tasks`), on the local Rex server, which must already be running. |
| `macos-notify` | A notification for each new inbox item. |

The Pi extension `plugins/pi/shephrd-inbox.ts` (`share/shephrd/pi/` in the Nix package) is not a Shephrd plugin; install it into Pi for a main driver that runs in Pi. Shephrd's own sessions ignore it.

In a terminal presentation, Claude Code and Codex ask once per repository whether you trust it, and the task's tab waits for the answer. Trust a repository beforehand by opening the harness in it once.

`shephrd plugin list`, `plugin status` and `plugin skill <name>` inspect what is declared. Git packages are fetched with `shephrd plugin sync`.
