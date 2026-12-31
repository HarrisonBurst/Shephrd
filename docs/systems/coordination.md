# Durable coordination

**Status:** approved. Implements the [system design](../design.md).

## Purpose

Durable coordination is the single authority for delegated work: who asked for it, who owns it, what state it is in, which attempts ran it and what it reported. Every other system reads from it and reports evidence to it. It decides no workflow.

**Owns:** identity and ownership, repositories, tasks and the delegation tree, dependencies, attempts, runs, the task event log and idempotency records.

**Does not own:** how sessions start or how liveness is observed ([session execution](execution.md)), how events reach their owner and are acknowledged ([notification and result flow](notifications.md)), what makes a result valid or a landing proven, and authority grants ([artifacts and authority](artifacts.md)), command and transport conventions ([command surface](commands.md)), or the plugin mechanism itself ([plugins and extensibility](extensibility.md)).

## Model

```mermaid
erDiagram
    REPOSITORY ||--o{ TASK : scopes
    TASK ||--o{ TASK : delegates
    TASK ||--o{ DEPENDENCY : waits_on
    TASK ||--o{ ATTEMPT : runs_as
    ATTEMPT ||--o{ RUN : generations
    TASK ||--o{ EVENT : logs
```

### Callers and ownership

A caller is whoever invokes a command. Task authority has four kinds, plus a fifth, non-owner ingress identity:

- **Driver** (`driver:<name>`): a session Shephrd did not start, such as the main driver the user talks to. Its name comes from configuration locally or from its SSH key remotely.
- **Run**: one session Shephrd started for a task. It acts with its task's authority and proves itself with the run token Shephrd issued when it started.
- **Plugin** (`plugin:<name>`): an installed plugin acting on its own, such as when handling an event. It owns the root tasks it creates, as their driver. See [plugins as callers](extensibility.md#plugins-as-callers).
- **Operator**: the local OS user on the home host, outside any run. The operator can act as any driver. This is cooperative fencing, not a security boundary against the local account.
- **Surface** (`surface:<name>`): a separate SSH-pinned or explicit local ingress caller. It has no task, inbox, grant, plugin or driver permissions. It can only submit its own input and read replies scoped to its own threads through the [surface mailbox](commands.md#surface-mailbox-substrate). A surface is never an owner in the task tree.

Every task has exactly one owner, fixed by the tree: a driver for a root task, or the parent task for every other task. Ownership belongs to the task, not to whichever run is current, so a sub-driver that crashes and is resumed or retried still owns its children.

- An owner may act on the tasks it directly owns. A run acts as its task: it reports on that task and, for a driver task, acts on its children.
- Any caller may read its own subtree. A driver reads its roots and all their descendants.
- Ancestors above the owner can read but not act, except for a tree-wide stop. The main driver does not supervise grandchildren.
- Only a root task can change owner, by explicit adoption from one driver to another: its current owner hands it over with `task adopt --to`, or the operator moves it. Child tasks never change owner.
- A child stays in its parent's repository. A general sub-driver, with no repository, delegates only to general driver tasks.

### Repository

A registered Git root on one host: ID, host, canonical path, name and default branch. The same project cloned on two hosts is two registrations. Registration is explicit, and workspace details belong to session execution.

### Task

One delegated outcome. Fields:

| Field | Meaning |
|---|---|
| `id`, `key` | Opaque ID, and the creator's idempotency key, unique per owner. |
| `parent` or `driver` | The owner: parent task, or the driver for a root. |
| `request` | For a child of a driver task, the request on the parent that this child serves. |
| `role` | `worker` does the work itself. `driver` may also create and supervise child tasks. |
| `repo` | Required for a worker. Optional for a driver, which without one is a general sub-driver with no repository authority. |
| `title`, `objective`, `acceptance` | Display title (derived from the objective when omitted), full outcome and acceptance criteria. |
| `deliverable` | The result contract, `code`, `report` or `answer`, defined by [artifacts and authority](artifacts.md#deliverables). |
| `target` | Host, harness and model, resolved at creation by the router provider unless given explicitly, then recorded. Host is the repository's host when a repository is set. Retry may change it. |
| `data` | Namespaced, inert plugin data. See [extensibility](#extensibility). |
| `state`, `reason` | Lifecycle state below, with a reason for `held` and `closed`. |
| `attempt` | The current attempt. |
| `revision` | Increments on every change, for optimistic concurrency. |

A sub-driver is a `driver` task. There are no separate sub-driver records or commands.

- **Every `message` to a driver task is a request.** Creating a driver task makes its objective the first request, and the owner adds more by sending messages, which is how one sub-driver is reused for several pieces of work.
- **Children belong to a request.** A child created by a driver run records the request it serves: the only open one, or the one named with `--request` when several are open.
- **Interim reports do not answer requests.** A `notify` report is owner-visible evidence without a result artifact or request state change. A driver may optionally name one of its own requests, including an answered one; without `--request`, the update remains unscoped even when several requests are open. A worker's notify has no request target.
- **Results answer requests.** A driver run reports a `result` or `question` for one request, referencing it, whenever that request is ready. One request's result never waits on another's work. With a single open request it may omit `--request`; with no open request it must name an answered request on its own task explicitly with `--request <seq>` for a follow-up question or revised result. An unknown, foreign or closed task's request is never eligible.
- **Follow-ups keep history.** A follow-up question makes the named answered request `asked` and clears its current result; only a reply to the latest question on that request reopens it while `asked`. Across turns and retries, a first exact reply to an older question still records the reply and wakes the task, but does not change request state, answer any other question or imply approval. A revised result replaces only that request's current answer with a newly sealed artifact. Earlier result events and sealed artifacts remain historical evidence, not the current answer. Neither path accepts a task or its children, lands, discards or grants authority.
- **Questions are independent decisions.** In main's inbox each unanswered `task.question` is open and Waiting on main, even after read, ACK, another report, retry or closure. Only explicit escalation by the owning `driver:main` makes that question Awaiting you. Never infer escalation or approval from text. Retain unanswered history beyond recent-item limits and indicate closed tasks separately.
- **Route one question at a time.** `task escalate <task> <question> --rev <rev>` and `task withdraw <task> <question> <reason|-> --rev <rev>` require the question event sequence and current inbox revision. Verify identity, ownership, state and revision atomically. Withdrawal requires a recorded nonblank reason and returns the question to Waiting on main. A fresh escalation is possible. Neither operation sends, wakes, answers, grants permission or changes task or request state. On closed tasks allow only withdrawal of an existing escalation.
- **Only exact replies resolve.** `task send <task> <text|-> --reply-to <question>` requires `--rev <rev>` after any escalation, including withdrawal. Preserve ordinary exact replies without that flag. Snapshot questions expose `question`, `decision` (`waiting_main`, `awaiting_you`, `answered`) and `closed` when closed. Routing changes advance the item revision independently of read and ACK.
- **Results carry evidence of their children.** Coordination attaches the current state of the request's children to each result, so the owner sees anything still running or awaiting landing. That state is evidence; it requires nothing.

### Dependencies

A task may wait on sibling tasks under the same owner. Each dependency waits for one of two [milestones](artifacts.md#milestones):

- **Published**, the default: the dependency's work is finished and available. A report or answer has been accepted, code in a `direct` repository is merged, and code in a `pull_request` repository has an open pull request.
- **Merged**, with `--until merged`: the dependency is accepted. For code, it is on the default branch.

The graph is acyclic. A queued task is **ready** when every dependency has reached its milestone, and a dependency that closed any other way is reported as never satisfiable.

A task never starts before its dependencies' work is finished. Only tasks with no dependency between them run in parallel. A task that depends on published but unmerged code [stacks](artifacts.md#stacking) on it: it starts from the dependency's branch, and its owner is told with a `dependency.changed` event if that dependency later changes. A parent PR merging before its task reaches the merged milestone does not change the pinned child input; only [proved landing evidence](artifacts.md#stacking) permits a different effective PR base.

Dependencies never cross owners. Ordering between subtrees, such as work in two repositories, is expressed one level up, between the driver tasks that own them.

When a task starts, the results of its dependencies at their milestone are pinned into that attempt's inputs. Later retries of a dependency never change inputs already pinned. This replaces plans: decomposition is a set of sibling tasks with dependencies, created by whichever driver decomposes the work.

### Attempt

One execution lineage of a task: its workspace identity, harness and model. Only start and retry create attempts. Retry supersedes the previous attempt but never releases its workspace.

### Run

One session within an attempt, numbered by generation and holding a secret run token. Only the current run of the current attempt can change task state. Input from any other run is kept as a `stale` event and refused. Liveness is an observation made by session execution, `live`, `exited` or `unknown`, never a task state.

### Event log

An append-only, ordered log per task. Each event records sequence, task, attempt, run, kind, caller, bounded body, optional reference such as `reply_to`, and time.

| Direction | Kinds |
|---|---|
| Down, from the owner | `message`, `reply` |
| Up, from the run | `progress`, `notify`, `question`, `result`, `blocker` |
| Either | `note`: inert judgment kept across restarts, replacing annotations |
| System | `state` (transition, caller and reason), `stale` |

Delivery and acknowledgement of events belong to notification and result flow, keyed by event. The same log is the public event stream that plugins subscribe to.

### Idempotent mutations

Every mutation carries a key, generated by the CLI when the caller gives none. The store keeps caller, key, a digest of the mutation and its result. Repeating a mutation with the same key returns the stored result, and a different mutation under the same key fails with `key_conflict`. This makes any mutation safe to retry after a dropped connection.

## Task lifecycle

```mermaid
stateDiagram-v2
    [*] --> queued: create
    queued --> running: start
    running --> waiting: question
    waiting --> running: reply or message
    running --> done: valid worker result or all driver requests answered
    done --> running: message reopens
    running --> held: stop, failure, blocker, lost run
    waiting --> held: stop, lost run
    held --> running: resume, same attempt
    waiting --> running: retry, new attempt
    held --> running: retry, new attempt
    done --> running: retry, new attempt
    queued --> closed: cancel
    held --> closed: discard or cancel
    done --> closed: accepted or discarded
```

- `queued`: created, not started. Readiness is evidence; starting is always an explicit command.
- `running`: a current run exists or is being started.
- `waiting`: the run asked a question that its owner has not answered.
- `held`: stopped, failed, blocked or lost. The reason says which, and the attempt keeps its workspace.
- `done`: a valid result has been recorded. For a worker task, its result moves the task to `done`. For a driver task, each result answers its named request; the task becomes `done` only after every request it has received is answered and the reported turn settles. This is not owner acceptance, landing or release. A message to a done task reopens it, and an unread message sent while the prior run was active can also reopen it after that run exits. The earlier result stays in the log but no longer counts as current until the next valid result. A running driver continuation may explicitly follow up on an answered request without a new message; a question clears its current answer until a new result is reported.
- `closed`: nothing further will happen, with reason `accepted`, `discarded` or `cancelled`. Historical `delivered` reasons are also valid and remain readable without rewriting stored state or event history. Closing as accepted or discarded is decided by artifacts and authority.

When a run's host is unreachable, the task keeps its state and its liveness is `unknown`. Any transition that needs the run to be gone, such as resume or retry, is refused until liveness is known.

## Private coordination

No viewer credential, guidance, report, draft or model assertion is authority. Preserve the exact initial objective of each newly delegated root driver at creation. Do not reconstruct it from mutable task state or backfill older tasks. Require equality before binding and at decision time. Generic questions and approvals stay pending. The unverified input pipe `_pi_status` is disabled.

### Local Pi pinned report clarification

Set `model = "provider/id"` under `[main_pi]` with no configured Shephrd plugins for registered Pi only. At new local main registration this selects Pi instead of the default harness. Use the existing main start, surface mailbox and daemon. The tool-free headless profile serves foreground text and private clarifications for already delegated work only. Other inbox items remain pending. No command input or viewer data grants authority.

After a completed foreground turn, a live original root driver can use `report pin` (no arguments) once to identify its single already supplied dependency report. Core renders the request, records the original request, pin, run, registered session, foreground generation and submitted intent. The private turn uses a temporary copy of the completed Pi session and the current background skill. No coordinator token, tools, new request, generic reply, foreground output or delivery route. Return only the same artifact ID as a task.pin_answer event to the requesting driver, or pause. Only the matching lookup may be acknowledged. Reserve the single slot when recording the lookup. Refuse another lookup before recording any event while the reservation is pending. No change to approval or request state.

Alternatively, an investigating driver can ask `report partial` (no arguments) whether to send interim findings when an optional check is unavailable. Share the pin reservation, once per task, and its foreground, ownership, clean history and recovery checks. Require current-run progress and no previous notify. Bind its latest progress event and text, original deliverable and acceptance criteria. Treat progress as untrusted evidence, not authority. Record task.partial with a fixed question. Compare the findings and limitation against the original objective, required checks and submitted intent. Pause on uncertain optionality, insufficient evidence or conflict. Only task.partial_answer, a fixed direction to that driver for an interim notify with explicit limitations, is allowed. Never authorize new work, skip required checks, change the deliverable or mark complete. Ordinary questions including approvals bypass review. Retrieve the choice, rationale and action with main decisions.

Recheck the binding, ownership, prior effects and absence of ambiguity in the write transaction. Record the decision atomically. Invalidated, failed, paused or interrupted lookups stay pending without replay. After a supervisor crash, recovery removes only the private turn’s temporary session file after confirming process and group exit. Preserve the foreground snapshot. Reconcile via explicit local main decisions pull. A new submission invalidates pending advice. Generic questions never enter this path.

Manual surface replies invalidate Pi readiness in the same transaction, including during recovery. Neither idle nor interactive pins are eligible again until Pi completes a fresh foreground turn for the latest surface input. Keep private temporary history outside the interactive session directory, including during inference.

After main start, the local operator may run main interactive without a surface exchange. The supervisor holds one registered turn across many Pi submissions. Launch in the operator's directory with normal local Pi settings, extensions, tools and the registered model. Keep the registered token in core. The TUI, tools and extensions receive no driver credentials. Normal driver commands including delegation remain fenced while registered. For existing local manual delegation, run ordinary Pi without registering a coordinator; passive viewing is independent of registration. Block session replacement and fork. Keep a durable private TUI session across reload, exit and proven-exit recovery. Do not import tool-free surface sessions into the TUI or restore their tool loadout. Never export TUI history to a surface. Do not replay claimed items or enable idle pin handling from stale surface history.

Everyday local coordination uses main interactive --manual, not main start. Keep configured plugins, normal Pi resources and persistent history. Without an explicit initial model use Pi's own selection. For new ordinary questions from main-owned root drivers during this session, use Pi's current model, provider and thinking for a separate tool-free completion, never a chat turn. No foreground submission required. Review the exact request, objective, constraints, evidence and submitted conversation. Reason concurrently with a running foreground turn using submitted input and Pi's compacted context, never drafts. Preserve summaries and user constraints; surface incomplete context. Invalidate on input, model or thinking changes or failed settlement. Wait for successful foreground settlement before interception or reply. Treat a subsequent owner directive as a change even before dequeue. Claim the exact settled proposal before interception. Never repeat an attempted gate on invalidation or uncertain commit. If interactive input interrupts a definitively allowed send, reconsider with settled current intent in the same live session. Only the identical checked action can proceed after fresh validation. Surface changed advice or uncertainty. Ordinary punctuation and inline file names in a question do not require approval; advice must not contain commands. Unrelated discussion or a status question does not cancel work. Respect changes of direction, stops and global constraints. Never infer permission from prose. Send only bounded non-authorizing advice to the asking driver within existing scope, through normal task.send interception and revision checks. Do not act on children. Check ownership, session, request, question, task state and prior effects before invoking the send intercept and again in the serialized effect transaction. Route explicit approvals directly to Awaiting you; escalate uncertainty, conflicts and failed reviews the same way. Record reasons for main decisions. Do not scan old questions for work or retry interrupted sends. Surface interrupted pending reviews on recovery without resubmitting to Pi.

The same manual reviewer captures new main-owned root driver results transactionally. Review the current answer against requirements and settled intent in the same serialized queue. Wait for the reporting run to exit, not for unrelated open or asked requests on the driver to finish. Apply this to pending reviews too. Preserve interrupted-session owner routing and restrict automatic evidence requests to the original single-request done case. Record completion (not acceptance), supersession, owner attention or evidence request in main decisions. No viewer, read or ACK required. A result cannot become an approval question. For a consequential choice the driver must report a separate question on the same request, including after answering. Escalate that original question. Only a current, unambiguous housekeeping question about overlapping publication permissions or a transient check retry stays with main, without an answer, retry, change of checks or grant. Match the whole operation, not platform names or incidental words. Escalate mixed requests, alternatives, explicit approvals, ambiguous retry requests and interrupted reviews with the original identity. Never reclassify failed advice as housekeeping.

At initial delegation only, task create --verify-evidence with explicit acceptance criteria may opt a main-owned answer driver into one fixed request for missing verification evidence already available to that driver. Bind permission to the creating manual session and surface input boundary. Require unchanged original delegation, first attempt, clean history, settled done state, no grants, live children, pending input, other messages, prior result or earlier handling. Defer to main on later foreground instructions, interruption or uncertainty. Claim once before normal task.send interception; revalidate and send atomically with the decision. Never interpolate evidence or advice in the send. No retry, transfer, new checks, publication, acceptance, grant changes or hold recovery. Review subsequent results without chaining. No offline backfill.

With no home registration, the local unimpersonated operator may instead explicitly choose main interactive --manual. This is the existing local manual main, with its normal CLI authority, not a registration or a grant. Use separate persistent history. Reserve one private review session with process identity; only reclaim after proven supervisor and group exit. A competing opt-in is refused and invalidates private work until restart. Registration invalidates the manual session even if later removed. A new surface submission clears active manual review readiness in the same transaction. Replies in any order cannot restore it. Require a fresh manual foreground submission after all surface inputs are handled. A delayed agent start cannot publish readiness for input observed before or concurrently with a surface reply. Recheck exclusive session, process, model, absence of registration and all pin bindings in the effect transaction. Uncertain effects stay pending and claimed reviews are not retried. Ordinary unobserved local terminals are not private sessions and local account access is not evidence of user instruction.

In either interactive mode the Shephrd supervisor, not the viewer, launches an isolated tool-free Pi review with the same model, prior history and submitted text, including the final response if already settled. Render [background guidance](skill.md#optional-background-guidance) for each review: `extend` adds to the built-in instructions, `replace` substitutes for them. Skip review if rendering fails. Reviews run serially; finishing one never replenishes that task's shared pin/partial slot. Hold advice until normal settlement, then recheck the completed exchange and live ownership before committing. The observer reports lifecycle, not permission. Steering, another submission, context change, abort, observer loss or disconnect invalidate even ready advice; drafts do not. Cancellation is best effort, never user clearance. Manual submission ordering against surface replies compares same-host wall clocks at millisecond precision. Ties block readiness; clock jumps can undermine ordering. Unknown state stays pending.

## Invariants

- Exactly one owner per task, fixed by the tree. Only roots are adopted.
- Only start and retry create attempts. A new run starts only when no current run is live or unknown.
- Events from a non-current run never change state.
- A task cannot close while any direct child is open, including done code awaiting merge, so no work is ever orphaned. Results do not wait on children. Closing never automatically accepts, lands or discards children.
- Stop may apply to a whole subtree. Closing never cascades.
- Readiness, results and notes never start, close or authorize anything.
- Nothing deletes history. Retry supersedes; it never releases.
- Delegation depth below a root is bounded by configuration, and deeper creation is refused.

## Store

One SQLite database on the home host. Each command commits its coordination writes in one transaction. External effects record intent before acting, as specified by session execution. Callers on other hosts never open the database; they reach it through the [command surface](commands.md).

The schema starts at version 1 with forward-only migrations. Nothing is imported from the archived implementation.

## Failure behavior

| Situation | Behavior |
|---|---|
| Stale `revision` on a mutation | `revision_conflict` with the current revision; the caller rereads. |
| Input from a non-current run | Recorded as `stale`, refused with `stale_run`. |
| Caller is not the owner | `not_owner`; nothing changes. |
| Run's host unreachable | Liveness `unknown`; destructive and replacing transitions refused. |
| Sub-driver run lost | Task `held`; children keep running and stay owned by the task. Resume or retry continues supervision. |
| Main driver gone | Roots stay owned by its driver name until another driver adopts them. |

## Extensibility

Follows [plugins and extensibility](extensibility.md).

### Events

Every event log entry is published as a plugin event:

| Event | `data` |
|---|---|
| `repo.added` | Repository ID, host, path, name |
| `task.created` | Owner, parent, role, repository, title, deliverable, target, dependencies |
| `task.state` | From, to, reason |
| `task.message`, `task.reply` | Body, `reply_to` |
| `task.escalated`, `task.withdrawn` | Question sequence, previous decision revision and, for withdrawal, reason |
| `task.progress`, `task.notify`, `task.question`, `task.result`, `task.blocker` | Body; optional request sequence for a driver's notify, required request sequence for a driver's question or result; for results, the artifact reference defined by artifacts and authority and the state of the request's children |
| `task.note` | Body |
| `task.adopted` | From driver, to driver |
| `task.data` | Plugin namespace and changed keys |
| `attempt.created` | Attempt, base, target |
| `run.started` | Run generation, host |
| `task.ready` | A queued task whose dependencies all reached their milestones |
| `task.stale` | Input refused from a run that is no longer current |

### Intercept points

| Point | Gates |
|---|---|
| `task.create` | Creating a task, with its proposed fields and resolved target |
| `task.start` | Starting a run, including retry and resume |
| `task.send` | Sending a message or reply |
| `task.adopt` | Moving a root to another driver |
| `task.cancel` | Cancelling a task |

A typical `task.create` hook enforces policy, such as refusing work on a frozen repository. Linking a task to an external issue is enrichment, done by subscribing to `task.created` and calling `task data set`.

### Providers

| Type | Called | Request | Response | Built-in default |
|---|---|---|---|---|
| `router` | At `task.create`, when the target is not given explicitly | Proposed task: owner, parent, role, repository, title, objective | Host, harness and model | Configuration rules, then defaults |

Core validates the answer: the host must be configured, the repository must be on that host, and the harness must be installed there. An invalid answer fails creation.

### Plugin data

Each task holds one bounded namespace per plugin, 4 KiB by default, for values such as an issue ID or PR URL. Only that plugin, or the operator, writes its namespace, through `task data set`. Data is inert. Coordination stores and returns it but never acts on it.

### Limits

Plugins never change ownership, state, attempts or runs except through ordinary commands under their own identity. They cannot write another plugin's namespace, make a stale run's input count, or create tasks deeper than the depth limit.

## Settled decisions

1. **Sub-drivers are reused.** The default skill has the main driver reuse an open sub-driver for the same repository when one exists. A message reopens a done driver task, so this needs no extra mechanism.
2. **Depth limit** defaults to 3 levels below a root, enough for a nested sub-driver over workers.
3. **Dependencies wait for published work by default, or merged with `--until merged`.** Never before the dependency's work is finished, stacking on unmerged code in `pull_request` repositories, and only between siblings.
4. **Results are per request.** A reused sub-driver returns each request's result as soon as it is ready. Results do not require closed children; only closing the task does.
