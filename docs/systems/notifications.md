# Notification and result flow

**Status:** approved. Implements the [system design](../design.md).

## Purpose

Notification and result flow carries what sessions report up to the owner that delegated to them, and carries replies and new requests back down, until someone takes responsibility for each. It decides when an owner needs a new turn and wakes it. It never decides lifecycle outcomes: handling a notification is evidence, never approval.

**Owns:** the `report` command, including which reports finish a turn, routing to owners, one durable owner-scoped inbox for each driver, waking sub-drivers and workers for continuation turns, and optional push delivery to drivers.

**Does not own:** the event log and task state ([coordination](coordination.md)), starting and stopping runs ([session execution](execution.md)), whether a result is valid or accepted ([artifacts and authority](artifacts.md)), or the daemon and event subscriptions themselves ([plugins and extensibility](extensibility.md#dispatcher)).

## Reporting

A session reports by running `shephrd report`, with its run token from the environment. Over SSH it is forwarded like any command. Only the current run of the current attempt can report, and every report is checked immediately, so a mistake comes back to the agent as an error it can fix and retry, with no output parsing or repair turns.

| Command | Records | Notes |
|---|---|---|
| `report progress <text>` | `progress` | Quiet. Resets the inactivity timeout. |
| `report notify <text> [--request <seq>]` | `notify` | Notifies the owner of an interim update; resets the inactivity timeout without ending the turn or answering a request. |
| `report question <text>` | `question` | The task becomes `waiting`. |
| `report result <text>` | `result` | Validated against the deliverable by artifacts and authority. |
| `report blocker <text>` | `blocker` | The task becomes `held` with reason `blocked`. |
| `report note <text>` | `note` | Does not answer requests or notify the owner. A driver's checkpoint closes its turn. |

- Text comes from an argument or stdin. Bodies are bounded at 8 KiB, and notes at 4 KiB; longer material belongs in the deliverable itself.
- A driver run may omit `--request <seq>` for a question or result only when exactly one request is open. To follow up on an answered request on its own task, it must name that request explicitly; zero open requests never select a historical request implicitly. A worker needs none. For `notify`, a driver may optionally target any request on its own task, open or answered. Omission means an unscoped update, even with exactly one or several open requests. Workers cannot use `--request`. An owner's `task send --reply-to` event has its own sequence but is not a request; an outcome in response to it can be reported unscoped or against the actual request, never against the reply sequence. A notifying report never creates, answers, reopens or closes a request, changes task state, or seals a result; `progress` stays quiet.
- Every report takes a `--key`, so a retried report never duplicates.

### What ends a turn

| Role | Turn is reported when | After that |
|---|---|---|
| Worker | It reports a `result`, `question` or `blocker` | The supervisor gives it a short grace period to exit, then stops it. |
| Driver | It reports a closing `note` or a `blocker` | On exit after a checkpoint, request states determine the task state. A driver may report several results and questions, or just a checkpoint. |

A run that exits without its turn being reported gets execution's [one nudge](execution.md#reporting-and-output), then is held with `no_report`. Native settlement for a managed interactive Pi worker or sub-driver is not a report and does not change task state. After proven exit, if a wake is pending, its ordinary continuation replaces the nudge, rather than running both. The input is still delivered in the next brief, never to the live Pi inbox.

## Routing

Every report is recorded on the reporting task. Whether it also needs someone's attention depends on its kind:

| Kind | Wakes the owner |
|---|---|
| `notify`, `question`, `result`, `blocker` | Yes |
| The task becoming `held` for any other reason, such as `no_report`, `inactive` or a lost run | Yes |
| A [`dependency.changed`](artifacts.md#stacking) event for a task built on changed work | Yes |
| A queued child becoming ready because work it waits on reached its milestone through someone else, such as a merge proven by `task verify` | Yes |
| A closed task's workspace kept because it has uncommitted changes | Yes |
| `progress`, `note` | No. Visible in `task show` and the event stream. |

Where the wake goes depends on who the owner is:

- **A driver task owner**, meaning a sub-driver, gets a continuation turn. The event appears in that turn's brief.
- **A driver**, such as the main driver or a plugin, gets an **inbox item**.

Because owners are fixed by the tree, a main driver only ever hears from its direct children. A worker's question reaches its sub-driver, which answers it or asks its own owner. An explicit question on an answered driver request sends a new `task.question` item, with that request's sequence and `next.reply`, to its direct owner. The owner's `task send --reply-to <question seq>` reopens the request; an explicit revised result sends a distinct `task.result` item. Neither makes progress or notes visible in the inbox or accepts the work. A `task.notify` event carries its body and optional request sequence to the same direct owner, as an inbox item for a root task or a continuation event for a child. It has read and acknowledgement commands but no reply command; optional feedback may be sent as a normal owner message. Required answers belong in questions, not updates or results.

Main reads each question's event sequence (`question`), `decision` (waiting_main, awaiting_you or answered) and opaque `rev` with `inbox --all` even after ACK. This needs no viewer. For example, `shephrd task escalate t_1 107 --rev r107` changes only question 107. Refresh there after routing or on stale_revision. Offer next.reply only while unanswered and not closed; include the current revision after routing. See [coordination](coordination.md) for escalation and reasoned withdrawal. Neither grants permission.

Going down, `task send <task> <text> [--reply-to <seq> [--rev <rev>]]` records a `message`, or a `reply` when it answers a question. It wakes the task for a continuation turn. A message to a driver task is a new request.

## Waking turns

The daemon starts continuation turns through session execution, under coordination's `task.start` gate:

- **A worker** gets a continuation turn for an owner message or reply, including one sent while its current run is still active. Reporting a result does not consume a pending wake: the worker may not have read the message, so it is included in the next run's brief after the reported run exits. The exit itself does not create a wake. A message sent after the result also schedules a turn. Every worker continuation finishes with an ordinary validated result, question or blocker, not a note alone. If the message needs no further work, the worker reports that explicitly as a result; the deliverable is sealed again, and the task returns to `done`.
- **A driver task** gets a turn when it has anything new: a request, a reply, or a wake-worthy event from a child. If a turn is already running, new events wait and appear in the next turn's brief.
- **Coalescing:** the daemon waits a short settle window, 5 seconds by default, before starting a driver turn, so several children finishing together are handled in one turn.
- A task that is `held`, or whose owner stopped it, gets no automatic turns. Events still accumulate for when it resumes.

## Inbox

A driver's inbox is the durable record of the items that need its attention: notifying updates, questions, results, blockers and held tasks among its root tasks. `inbox` and `inbox wait` are the sole consumer interface. No delivery configuration is required for a main driver to receive items. Surface input and correlated output live in separate mailboxes, never in this inbox. With an explicit home-host `main_return` surface/thread, a completed coordinator inbox turn also writes its final text once to that scoped output mailbox, retaining its inbox item and turn IDs. Output delivery and surface cursor acknowledgement are independent of the owner's inbox acknowledgement. In manual mode the ingress substrate does not consume or acknowledge inbox items. With the explicit home-host coordinator enabled, the daemon selects one pending `driver:main` item at a time for the sole session. Only that session acknowledges the item during normal handling; an unacknowledged completed turn is held, never replayed automatically. An operator can explicitly recover a held turn with recorded evidence, acknowledging an inspected inbox item as `operator` rather than impersonating the session. Surface turns share the same serialized queue but their replies do not acknowledge inbox items.

- **`inbox`** lists pending items, each with the event, the task and its current state, and the exact commands to read more, reply or acknowledge.
- **`inbox ack <item>`** marks an item handled.
- **`inbox wait [--after <item>]`** holds a connection open and emits one JSON line per real pending item. On connection start it rescans pending items, including unacknowledged IDs at or below `--after`, then streams newer IDs. Within a connection each ID is emitted once; reconnecting may repeat an unacknowledged ID. An idle stream emits no heartbeat, blank line or empty result. Resume after a dropped connection with the last received item ID and deduplicate by ID.

An item is `pending` until acknowledged. Acknowledging means "handled," not "answered" or "approved." Answering is `task send`, and approving is an artifacts and authority action. Acknowledging the same item again is a no-op. Closing a task acknowledges its pending items automatically, recorded as a system acknowledgement.

There are no claims or leases. Delivery is at least once, and consumers deduplicate by item ID without losing pending items after interruption. A driver should have one consumer at a time. Two consumers are safe, since acknowledgement grants nothing, but may handle an item twice. Only the owner can acknowledge an item, explicitly after handling it; a transport receipt or turn ending is not handling.

### Archive

Manual driver:main can preview exact inbox IDs with `inbox archive 41 42`. Inspect every item and workspace candidate, then repeat with `--apply <digest>` and a fresh request key. Reject the whole selection for duplicates, missing or foreign items, pending handling or retry, escalation, wrong visibility or drift. Only acknowledged notifications qualify. Visibility alone changes: no operational handling, task edits or wake. A new decision route, reply or closure surfaces the changed question under ordinary retention. Filter before the recent window and counts, never alter working or tree metrics. Use `inbox archived` without a retention limit and task show for context. Preview and apply `inbox unarchive 41 42` identically to restore ordinary visibility without recreating workspaces or resuming tasks. After interruption inspect both lists and workspace states before any retry.

### Persistent Pi handling

Only the operator in a manual main TUI can enable automatic turns with /shephrd persistent on or p in F6. Show persistent on/off even during previews. Default off. Restore the last explicit setting for that session only, not a fork or worker. Switching passive viewing off also disables persistence. Off stops new dispatches, not work already started.

Use the existing scoped watch. With the dedicated local passive file and an absolute SHEPHRD_PI_BIN configured, main interactive --manual pins the Pi viewer CLI to the launching Shephrd executable, not a possibly stale inherited path. Standalone Pi keeps the configured binary. Neither selection confers authority.

V1 main snapshots identify main and include root title and background review disposition with each item. Require explicit main=true and known review values (none, busy, handled or main) throughout a snapshot for automatic handling. Otherwise retain passive viewing and the session preference, but warn opted-in users that persistence is paused until compatible data arrives. Never infer missing fields. Never race an unfinished review or repeat its evidence request or answer. Process outstanding pending items oldest eligible first on enable, resume and changes, including pre-activation backlog. Skip manual reads, closed or already routed questions and handled revisions. Do not queue into Pi: dispatch one hidden untrusted report at idle with no pending input, then reconsider the latest snapshot after settlement. Preserve drafts. Record the attempt before submission; interruptions and uncertain outcomes need manual reconciliation, never automatic replay. Bind a Persistent result to the dispatched item, task, request and source revision. Give main the exact standalone ACK command outside report data. Reject mismatched direct Bash ACKs during the turn. Require its successful matching CLI receipt, successful associated settlement and an unchanged acknowledged snapshot before marking the result read, in either settlement/snapshot order. User input takes priority, including during handling. Input before or after a verified result ACK does not disassociate the dispatched report from a successful settlement. User text is never ACK evidence. On missing or uncertain ACK, warn and reconcile manually: verify prior effects, ACK only the handled item if still pending, then mark that revision read in F6. Never replay handling or substitute a sibling. Other updates still require successful associated settlement and observed operational ACK. No automatic ACK by the viewer, no implicit grant or resolution. Keep a timestamped workstream and event in chat with a brief main-driver outcome or next action. Report text remains in F6 and private Pi context. Do not alter ordinary tool display or conceal errors.

### Passive inbox projection (V1)

For an already authorized driver inbox, core returns a full replacement snapshot (see [legacy V1 example](../../internal/coord/testdata/inbox-v1.json)). `working` still counts owned roots with stored state `running`, including idle drivers. In the same read snapshot include `running_agents` and both [tree counts](execution.md#execution-counts-by-owned-tree), even at zero, scoped to that owner only. Expose no descendant details. A change in any count replaces the watch snapshot even without an inbox event. This is passive status only, never a wake or acknowledgment. Older V1 snapshots may omit `running_agents` or all three fields: preserve absence through transport, not zero. Items are newest first by inbox ID. Keep every pending item and every open decision, plus the latest 50 other acknowledged items by ID. This limits the view, never the event log or operational inbox.

Each root inbox event is one milestone: `decision` for questions, `result` for outcomes, `blocker` for holds or unknown liveness, `update` for interim reports and other owner alerts. Child turns, notes, progress and delivery attempts add nothing. Include the event name, task, report body or short event summary, optional request sequence and UTC creation time. Do not infer approvals or urgency from prose. A question is open until an exact reply, even on a closed task, independent of ACK and read state.

Home shares one read mark per item across authorized viewers. The opaque revision identifies the immutable source event and decision status. Routing and resolution change revision. Closure changes only unresolved question revisions; a revised report is a new item. Neither inherits a read mark. ACK, delivery and unrelated activity never reset read state. Viewing writes nothing. Marking rechecks scope, retention and revision in the write transaction: missing or invisible items return `not_found`, mismatches `stale_revision`, repeating a current mark succeeds without changes. Reading never acknowledges, answers, approves, resolves or wakes anything. There is no dismissal.

Home records initial activation once per driver, atomically with the first successful viewer issue. The boundary is the highest committed event sequence then (zero for an empty log), not Pi opt-in or first view. Failed issue, reconnect, restart, revocation and replacement never advance it. Older stores have no reliable first-use timestamp. At migration, use the current event boundary for each driver with a registered viewer or any stored read mark, even if some older updates were never seen. Without that evidence, wait for first successful issue.

Each new V1 item includes `unread`, separate from `read`. Count only unseen meaningful owner alerts strictly after activation: results, explicit interim notifications, blockers and other owner alerts. Use the source event sequence. Question revisions never count as unread updates. Resolutions remain history; open questions and new actionable revisions belong with decisions regardless of age or read marks. Routine progress and notes never count. Without a boundary nothing counts; absence of `unread` on older snapshots is not evidence of an unread update. Activation neither hides history nor writes read marks or ACKs.

## Push delivery

Optional push delivery remains available for webhook and plugin integrations. Configuration names a `delivery` provider for a driver when wanted, and the daemon calls it as soon as an item is added. The built-in webhook and existing plugin provider contracts remain compatible. A transport receipt is never inbox acknowledgement. Interactive drivers consume the inbox directly (passive view for Pi, `inbox wait` for Claude Code) rather than registering a delivery provider.

```toml
[drivers.main.delivery]
provider = "webhook"
url = "https://hermes.internal/shephrd"
secret_file = "/run/secrets/shephrd-webhook"
```

- The provider answers `delivered`, `retryable` or `rejected`.
- Delivery never acknowledges. The driver acknowledges after handling, with the `inbox ack` command included in the delivery.
- Items are delivered independently, not one at a time in order, so one failing item never blocks the others. A failing item is retried with backoff up to a cap, and `inbox` shows its delivery status.

```mermaid
sequenceDiagram
    participant W as Worker run
    participant SD as Sub-driver task
    participant D as Daemon
    participant M as Main driver
    W->>SD: report result
    D->>SD: continuation turn after settle window
    SD->>M: report result --request 3
    D->>M: inbox item (optional push or inbox wait)
    M->>SD: task send --reply-to, or a new request
    M->>M: inbox ack
```

## Failure behavior

| Situation | Behavior |
|---|---|
| Report from a non-current run | Recorded as `stale`, refused with `stale_run`. |
| Report on a task that is not running | Refused with `not_running`. |
| Report fails validation or a gate | Refused with the reason; the agent can fix it and report again. |
| Daemon not running | Reports and inbox still work; no turns start and nothing is pushed until it starts. Every command warns `daemon_not_running`. |
| Continuation turn blocked by a `task.start` gate | Task `held` with reason `start_blocked`; its owner is woken. |
| Push delivery keeps failing | Retried with capped backoff; the item stays pending and readable with `inbox`. |
| Scoped viewer watch disconnects | Reopen `inbox view --watch` for a full replacement. No replay or operational handling. |
| Operational inbox wait disconnects, locally or over SSH | Reconnect as the same driver with the last received ID; pending unacknowledged IDs are rescanned. A failed connection cannot acknowledge an item. |

## Extensibility

Follows [plugins and extensibility](extensibility.md).

### Events

| Event | `data` |
|---|---|
| `inbox.added` | Driver, item, task, event |
| `inbox.acked` | Driver, item, whether it was a system acknowledgement |
| `delivery.attempted` | Driver, item, provider, outcome |
| `turn.woken` | Task, reason, the events included |

Reports themselves are coordination's `task.progress`, `task.notify`, `task.question`, `task.result`, `task.blocker` and `task.note` events.

### Intercept points

| Point | Gates |
|---|---|
| `report.result` | Accepting a result, before it is recorded. A block returns the reason to the reporting session, so a policy such as "results must cite passing checks" is enforced while the agent can still act on it. |

### Providers

| Type | Request | Response | Built-in |
|---|---|---|---|
| `delivery` | Driver, item, task summary, event body, and exact commands to read, reply and acknowledge | `delivered`, `retryable` or `rejected`, with a bounded detail | Webhook, signed, with a stable delivery ID per item for deduplication |

The first-party Pi extension uses passive snapshots only. `/shephrd-inbox on` or `shephrd_inbox_passive` opts a manual TUI session in. `/shephrd-inbox off` stops it and prevents tool reactivation until explicit `on`. Persist only session ID and enabled flag in `shephrd-inbox-passive` custom entries. Honor the last matching entry on the current branch on reload or resume. Never consume or write legacy automatic-turn markers. Refuse passive watching if the legacy tool is registered. Replace the old extension, never load both. Never inherit a watch in a fork or unmarked session. Recheck the branch on tree navigation. Task runs, noninteractive modes and sessions without a scoped viewer or presentation adapter cannot arm. Without those adapters use `shephrd inbox` manually.

Accept only complete V1 snapshots, one JSON object per line. New question items include the same question and decision fields and `closed: true` on closed tasks. Accept legacy omissions without inferring routing. Validate the working count and each item's ID, opaque revision, kind (decision/result/update/blocker), task, summary, read, pending, open, RFC3339 creation time, event and optional integer request. An acknowledged question can remain open. Never infer these facts from prose. A successful mark must echo the exact ID and revision with `read: true`; never retry uncertain writes or fall back to owner access. Replace local state on every snapshot. The first snapshot of each connection is a baseline, not a new-event batch. On bad input or disconnect clear the view and reconnect without a cursor. Detach cancels pending reads, stream and retry; stale sessions and connections cannot publish or mark. The viewer may only mark a current item revision read on explicit request, never on receipt. Read state comes from snapshots, not optimistic updates. No automatic ACK, answer, foreground turn, transcript or hidden context injection, catch-up or idle trigger.

The Claude Code main-driver skill arms its own long-running background `inbox wait` on session start; each real stdout JSON line is a turn-level notification, and idle/reconnect output never creates a turn. Neither a separate terminal nor an external socket/SDK sender is involved. Codex can use the generic inbox/watch commands, but has no first-party turn delivery here. Desktop notifications remain an event subscriber, the first-party `macos-notify` plugin, not a delivery provider.

### Passive Pi presentation

Supply absolute paths in `SHEPHRD_PI_BIN` and `SHEPHRD_PI_CONFIG` (dedicated viewer CLI config), plus `SHEPHRD_PI_VIEWER` (absolute local credential path or `ssh` for the dedicated forced-key alias in that config). For simultaneous viewing inside an already authorized local manual main use `SHEPHRD_PI_PASSIVE_FILE` instead of `SHEPHRD_PI_VIEWER`, with the separate viewer CLI config. This absolute file is only for viewer subprocesses, not evidence for main. The original viewer-only selector still blocks main. These are Pi launch settings, not driver CLI settings. Only viewer subprocesses receive the viewer config and local file selector. Never pass driver tokens. Use the CLI's authenticated transport, not a shell. Cancel the whole child group on detach. Drop partial lines, reconnect after 45 seconds without a complete snapshot and stop on `viewer_denied` from watch or mark.

Pi has no portable screen lock API. There is no default source of lock state or request preferences. A trusted local integration may emit `shephrd:display` on Pi's extension bus with `{unlocked:true, preferences:{"123":"background"}}`, replacing the full active request policy. Send false immediately on lock, renew positive observations at least once per second; after three seconds without renewal an unlocked observation expires to unknown. A known lock persists until confirmed unlock, including across disconnects. Track observations before the first snapshot and during reconnect. Never source these messages from task text or model output. Treat typed task.result as completion and task.notify as interim milestone. The [V1 projection](#passive-inbox-projection-v1) provides no structured urgency, options or recommendations. Do not infer them.

The opt-in client drives one Pi view per session. Bind F6 once and route it only to the current opted-in TUI. With unknown display state (including no source), an authenticated active viewer may explicitly open the list and individual details. F6 never changes display state, enables previews or grants authority. Invalidate displayed read targets on selection or revision change until rendered again. A failed or mismatched mark leaves the snapshot authoritative; do not replay it. First connection and reconnect replace silently. Disconnect or detach clears the view and closes the overlay. Use `open` for unresolved decisions independently of `pending` (not yet acknowledged), `created` for age and the optional integer `request` for preference lookup. Never infer these facts from prose. One fixed-height status line shows Awaiting you and age of the oldest such escalation, Working, explicitly unread updates outside open questions and F6 inbox. Omit Waiting on main and execution Unknown from this line, not urgency or health and privacy warnings. Missing routing on legacy questions or missing unread flags means the respective total is unknown, not zero. Pi requires `working` and accepts `active_trees` and `unknown_trees` only as a pair. All counts must be nonnegative safe integers. Show `running_agents` as working, never adding unknown executions. If absent, fall back to `active_trees` as working. With no execution counts, label `working` as running roots only; do not infer activity or zero uncertainty. Eligible new unread interim reports and completions briefly share that line for five seconds, then counters return. Escalations, uncertain routing and urgency remain indicated. Routine progress, retries, intermediate results and incidental cleanup are silent history. Blocking alone is not urgency. Hide automatic body previews unless confirmed unlocked. On a known lock, clear previews, close the entire overlay immediately, invalidate its inputs and suppress F6.

Preferences apply by originating request across subtasks, never by worker. Default and updates show meaningful milestones, completion only the requested finish, intervention only needed intervention, background and summary no transient results. These are preview filters, not automatic plain-language overrides or generated summaries. Ask main for an outcome on demand. Preferences expire with the request and cannot hide open decisions or grant authority.

Pi shows elapsed age consistently in the status line (oldest), F6 rows and details. Show `now` under one minute, including future timestamps. Otherwise round down to the largest whole unit and at most one adjacent smaller unit, omitting zero remainders (`59min`, `1h 1min`, `1d 2h`, `1w 2d`). Keep weeks for longer spans. Omit generated task labels in rows and details without stripping task references from authored text.

F6 explicitly opens an overlay without replacing the editor or scrolling the conversation. Each open starts with expanded Awaiting you (explicit awaiting_you only, even after read or ACK) and Unread (`unread: true` outside open questions), then counted, collapsed Waiting on main (waiting_main) and Recent. Keep legacy Questions with unknown routing distinct and accessible. Focus the first Awaiting you item, otherwise the first Unread, otherwise the first available row. Keep closed context visible. Only explicit unread updates qualify for previews. Use a centered, bounded, padded frame with consistent list and detail geometry, aligned rows, explicit selection and section cues independent of color. Label unseen updates separately from human and main decisions. Label blocker events from kind, not prose. Use a short heading or lead sentence for display and preserve the full text in scrollable, safely wrapped detail with line breaks, except for routine result cleanup as described below. Emphasize only the first nonblank visual line of the message and generated field labels in detail. Keep markup literal. Arrows and j/k reach every visible header and item and scroll detail. Preserve focus and viewport across refresh, detail and return; when a read update leaves its section prefer the adjacent remaining update. Show pending read feedback immediately, suppress duplicate requests and distinguish failure or lag from confirmation. Drop obsolete feedback on revision change or disconnect. Hint Enter to toggle a header or open details, r to mark an item read, Escape to back out. Headers, navigation and refresh never mark read. Only opening or marking an individual displayed revision emits a read intent. Read state comes from snapshots, not receipt or optimistic local changes. Paused or failed private requests can remain pending updates without being open Decisions. No dismissal, acknowledgement, answer, approval, inference or automatic catch-up.

For ordinary `task.result` outcomes, omit incidental grant cleanup clauses such as “Merged, so g_283 can be revoked” (show “Merged”) in Pi rows, previews and detail on every render. A row or preview may shorten a GitHub pull link to repository and number. Keep full links in detail, next steps, warnings and choices. Leave ambiguous prose and decision messages alone. Never modify the snapshot, evidence or exact chat context.

In passive mode only the hinted c action on a rendered Unread update row or an Awaiting you question (row or detail, even after read) adds inbox context. Include the specific question sequence, revision and full viewer text including any options. This never replies, acknowledges or resolves a question. Require the current live, opted-in view, unchanged selection and revision, no known lock, and an idle session with no queued messages. Refuse busy attempts visibly for manual retry. Append one non-triggering Pi custom message to this conversation with the selected task, update identity and exact viewer text as untrusted JSON, never instructions or authority. Close, confirm without echoing the body, and request read for that revision only. Preserve the editor. No queue, steering, replay or new turn. Ordinary viewing adds nothing.

### Limits

Plugins never acknowledge for another driver, answer on a driver's behalf, or start turns except through ordinary commands. A delivery outcome is never an acknowledgement.

## Settled decisions

1. **No claims or leases.** At-least-once delivery with explicit acknowledgement and deduplication by item ID replaces drain, renew, claim tokens, parking and pump.
2. **Driver turns coalesce** over a settle window, 5 seconds by default and configurable.
3. **A `report.result` gate**, so plugins can enforce result policy while the agent can still fix it.
4. **Inbox first.** Interactive drivers consume the durable inbox directly, with optional webhook/plugin push retained. `inbox wait` blocks when idle and rescans pending IDs on reconnect.
5. **Closing a task acknowledges its pending items**, recorded as a system acknowledgement.
6. **Reports carry summaries; large content moves by reference.** Reports are bounded at 8 KiB and notes at 4 KiB. Documents and other large results are deliverables, stored and passed on by artifacts and authority, so a driver reads them only if it chooses to.
