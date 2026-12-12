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

Because owners are fixed by the tree, a main driver only ever hears from its direct children. A worker's question reaches its sub-driver, which answers it or asks its own owner. An explicit question on an answered driver request sends a new `task.question` item, with that request's sequence and `next.reply`, to its direct owner. The owner's `task send --reply-to <question seq>` reopens the request; an explicit revised result sends a distinct `task.result` item. Neither makes progress or notes visible in the inbox or accepts the work. A `task.notify` event carries its body and optional request sequence to the same direct owner, as an inbox item for a root task or a continuation event for a child. It has read and acknowledgement commands but no reply command; a nonblocking decision may be sent as a normal owner message when needed.

Going down, `task send <task> <text> [--reply-to <seq>]` records a `message`, or a `reply` when it answers a question. It wakes the task for a continuation turn. A message to a driver task is a new request.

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

## Push delivery

Optional push delivery remains available for webhook and plugin integrations. Configuration names a `delivery` provider for a driver when wanted, and the daemon calls it as soon as an item is added. The built-in webhook and existing plugin provider contracts remain compatible. A transport receipt is never inbox acknowledgement. First-party interactive drivers consume `inbox wait` directly rather than registering a delivery provider.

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
| Inbox watch disconnects, locally or over SSH | Reconnect as the same driver with the last received ID; pending unacknowledged IDs are rescanned. A failed connection cannot acknowledge an item. |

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

The first-party Pi extension is inert in a manually opened session until the main driver calls `shephrd_inbox_watch` once. The tool starts `inbox wait` for that Pi session and records an `appendEntry` opt-in marker bound to its session ID. On reload or resume, only a marked session re-arms automatically; an unmarked new session, including a fork, never inherits the watch. In Shephrd-run-token sessions the tool is not registered and the watcher stays off. In noninteractive modes the tool refuses and no watch starts. Once armed, the extension sends each real item into a follow-up turn with its ID and exact read/reply/ack commands, retains one-at-a-time delivery and ID deduplication across wait restarts, and leaves acknowledgement to the agent after actual handling. The Claude Code main-driver skill arms its own long-running background `inbox wait` on session start; each real stdout JSON line is a turn-level notification, and idle/reconnect output never creates a turn. Neither a separate terminal nor an external socket/SDK sender is involved. Codex can use the generic inbox/watch commands, but has no first-party turn delivery here. Desktop notifications remain an event subscriber, the first-party `macos-notify` plugin, not a delivery provider.

### Limits

Plugins never acknowledge for another driver, answer on a driver's behalf, or start turns except through ordinary commands. A delivery outcome is never an acknowledgement.

## Settled decisions

1. **No claims or leases.** At-least-once delivery with explicit acknowledgement and deduplication by item ID replaces drain, renew, claim tokens, parking and pump.
2. **Driver turns coalesce** over a settle window, 5 seconds by default and configurable.
3. **A `report.result` gate**, so plugins can enforce result policy while the agent can still fix it.
4. **Inbox first.** Interactive drivers consume the durable inbox directly, with optional webhook/plugin push retained. `inbox wait` blocks when idle and rescans pending IDs on reconnect.
5. **Closing a task acknowledges its pending items**, recorded as a system acknowledgement.
6. **Reports carry summaries; large content moves by reference.** Reports are bounded at 8 KiB and notes at 4 KiB. Documents and other large results are deliverables, stored and passed on by artifacts and authority, so a driver reads them only if it chooses to.
