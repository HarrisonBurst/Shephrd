# Shephrd

Shephrd lets you talk to one main driver that hands repository work, as early as possible, to sub-drivers and isolated workers, and keeps a durable, trustworthy record of what happened. It runs on one machine or across several over SSH.

- **One main driver, recursive delegation.** The agent you talk to delegates each request to a sub-driver for its repository, which plans the work as worker tasks and supervises them. Results flow back up to whoever delegated them.
- **Isolated workspaces.** Every attempt gets its own git worktree. Sub-drivers are read-only; workers make every change.
- **Durable and fail closed.** Tasks, runs, reports and artifacts live in one SQLite store with an append-only event log. When ownership, liveness or lineage is unclear, Shephrd refuses and keeps recoverable state.
- **Explicit authority.** Landing or discarding work needs a grant you gave. Reports, results and acknowledgements are evidence, never approval.
- **SSH parity.** Every command behaves the same locally and over SSH. Sessions can run on worker hosts.
- **Plugins.** Events, intercept hooks, providers and commands, declared in configuration, in any language.

Licensed under the [MIT License](LICENSE).

## Install

Requirements: macOS or Linux, `git`, and at least one harness: Claude Code (`claude`), Codex (`codex`) or Pi (`pi`).

With Nix:

```sh
nix profile install github:HarrisonBurst/Shephrd
```

This installs `shephrd` and the first-party plugins under `~/.nix-profile/share/shephrd/plugins`. From source, with Go 1.26.5 or newer:

```sh
make build            # bin/shephrd
make plugins          # first-party plugins under plugins/*/bin
```

Put `shephrd` on your `PATH`. Every command prints one JSON object; help is the only text output (`shephrd --help`).

## Set up

[Getting started](docs/getting-started.md) has the details, and the three-machine setup with a home host, a client host for the main driver and a worker host. On one machine:

1. **Initialize.** `shephrd init` writes `~/.config/shephrd/config.toml` and the store, names your main driver `main` and grants it `land` and `discard`.
2. **Configure.** Add a default harness, a presentation and how each repository lands:

   ```toml
   presentation = "herdr"           # watch each task in its own Herdr tab; omit to run headless

   [defaults]
   harness = "claude-code"          # or "codex" or "pi"
   model = "claude-opus-5-5"

   [packages.firstparty]
   path = "~/.nix-profile/share/shephrd"   # or this checkout, after make plugins

   [plugins.herdr]
   package = "firstparty"

   [plugins.herdr.options]
   workspace = "Shephrd tasks"      # a Herdr workspace label or ID, created when missing

   [repos.my-tool.landing]
   mode = "direct"                  # or "pull_request" with the github plugin
   ```

3. **Register repositories.** `shephrd repo add ~/src/my-tool`.
4. **Run the daemon** as a login service, so sub-drivers are woken and results reach you. On macOS, a launchd agent running `shephrd daemon` with `KeepAlive`; on Linux, a systemd user service with `Restart=always` and lingering enabled (`loginctl enable-linger`). Every command warns `daemon_not_running` while it is down.
5. **Give your main driver the skill.** For Claude Code: `mkdir -p ~/.claude/skills/shephrd && shephrd skill main | jq -r .text > ~/.claude/skills/shephrd/SKILL.md`. For Pi: `mkdir -p ~/.pi/agent/skills/shephrd && shephrd skill main | jq -r .text > ~/.pi/agent/skills/shephrd/SKILL.md`; also install `share/shephrd/pi/shephrd-inbox.ts` as a Pi extension. The skill requests passive viewing with `shephrd_inbox_passive`. Keep the three inbox helper modules alongside the entry outside auto-discovery; load only `shephrd-inbox.ts`. Configure [viewer and display inputs](docs/systems/notifications.md#passive-pi-presentation) separately. Without them use `shephrd inbox` manually.
6. **Trust each repository once.** In a terminal presentation the harness runs its own interface, and Claude Code and Codex ask once per repository whether you trust it. Answer in the task's tab (Herdr marks it blocked), or open the harness in the repository once beforehand.

Then ask your main driver for work in `my-tool`. It creates a sub-driver with `shephrd task create --role driver --repo my-tool`, which delegates to workers and reports back. With Herdr, each task appears as a tab labelled with its ID, role and title, showing the harness at work; a reported turn ends its own terminal process (closing its tab), and a continuation opens a fresh tab while resuming the same harness session.

## Optional home-host coordinator

Manual mode above remains the default. To run a single headless Claude Code main driver on the home host instead, first install/authenticate `claude` there, ensure `shephrd` and `claude` are on the daemon's `PATH`, and revoke any remote `driver:main` SSH key before activation. Run `shephrd main start` locally, then keep `shephrd daemon` running. This creates one durable Claude session under the Shephrd data directory, outside every task tree. The daemon serializes surface inputs and `driver:main` inbox items through that session. Check `shephrd main status` for its state, session ID and turn log; use `shephrd main pending` and surface-scoped `surface replies` to inspect queued input and correlated output. The coordinator does not add or infer any grant.

A held turn never restarts automatically. Inspect its log, verify the recorded process is gone (including after a host reboot), resolve any pending surface input with `shephrd main reply <id> <text>` and use `shephrd main recover --evidence '<what you verified>'` to continue. For a held inbox turn, recovery explicitly records an operator acknowledgement after independent inspection; it does not pretend the session acknowledged it. Do not recover if side effects or liveness are uncertain. Replies to surface inputs stay in their authenticated surface/thread mailbox. Unsolicited inbox results remain in the local turn log by default. To opt into one return destination, add `[main_return]` with `surface = "<authenticated-surface>"` and `thread = "<thread>"` to the home-host config before a turn is selected. Only results of subsequently selected inbox turns route there, with their source inbox item and turn IDs; a route change cannot redirect an active turn. A route is not an inbox acknowledgement, result acceptance or grant. Correlated surface replies and routed results share one scoped output cursor. An authenticated bridge reads `surface replies --thread <thread> --after <last-acknowledged-cursor>` (up to 100 outputs per page), handles each output in order, then calls `surface ack --thread <thread> <last-handled-output-id>`. Reads replay until acknowledged; acknowledgement durably prunes only this surface/thread's handled outputs. On reconnect, resume from the last acknowledged cursor, never assume a read or delivery receipt is an acknowledgement. The global cap is 1024 unacknowledged outputs: non-consuming surfaces block new outputs without eviction. Inspect and resolve held turns after freeing capacity; do not recover an uncertain turn. Matrix/Larry, phone and laptop adapters, sender authentication, outbound delivery, key revocation and deployment/cutover remain external decisions, not performed by `main start`. No bridge is configured automatically and no cross-surface transcript sharing is implicit.

Before deployment, decide which external adapter authenticates the sender and maps the external conversation to that one pinned surface/thread; how it deduplicates downstream sends when a read replays; when it persists and acknowledges its cursor; and how it monitors a non-consuming surface/full mailbox. Separately decide host installation, remote `driver:main` key revocation, adapter credentials and pilot/cutover timing. Shephrd does not provision or choose these.

An opt-in native Claude start/resume smoke test is available with `SHEPHRD_TEST_CLAUDE=1 SHEPHRD_TEST_CLAUDE_AUTH_HOME=/path/to/disposable-auth-home go test ./internal/cli -run TestNativeClaudeHeadlessCoordinatorCompatibility -v`. Authenticate Claude in a **separate disposable HOME** first. The test refuses your live HOME, reads only `.claude.json` and `.claude/.credentials.json` from that disposable profile, copies regular files into a private temporary test HOME, and never modifies the supplied source. It then runs two real headless turns and verifies both replies; copied credentials are removed with the test HOME. A Keychain-only login may not be portable to the temporary HOME: use an independently authenticated disposable account or isolated test host instead. Pointing the test at your live HOME is unsafe because Claude writes session/configuration state there. Without a disposable authenticated profile, the native CLI flag and stream-json handshake can be checked, but authenticated start and resume remain unverified. Ordinary tests use the fake harness and do not call Claude services.

## Documentation

- [System design](docs/design.md): goal, principles and boundaries.
- [System specs](docs/systems/): coordination, commands and SSH, plugins, session execution, notifications, artifacts and authority, guidance.
- [Implementation plan](docs/implementation.md): how the core was built, and what remains.
- [First-party plugins](plugins/): the GitHub forge, Herdr, cmux and Rex presentations, macOS notifications, and the Pi inbox extension.
- The previous implementation is documented in [`docs/archive/`](docs/archive/) and remains in git history.

## Development

CI runs on Ubuntu only. Before every push, run the full test suite locally on macOS against the exact commit to be pushed. Do not push unless it passes.

```sh
GOFLAGS=-p=1 GO_TEST_FLAGS='-count=1 -timeout=25m' make test
```

See [AGENTS.md](AGENTS.md) for the repository contract and the checks to run before delivery.
