# Driver and worker guidance

**Status:** approved. Implements the [system design](../design.md).

## Purpose

Guidance teaches each role how to use Shephrd well: the main driver to delegate everything and stay free, sub-drivers to plan and supervise, and workers to do the work and report it. Guidance is policy, not authority. It never grants anything, and core enforces every safety rule whether or not a session follows it. Where a rule matters too much to leave to wording, it is enforced by mechanism instead, as with [read-only sub-drivers](#sub-driver).

## Where guidance lives

There are three separate documents, one per role:

| Document | Role | Reaches the session through |
|---|---|---|
| **Main driver skill** | The main driver, started by the user in any harness | Installed by the user into that harness |
| **Sub-driver skill** | Every sub-driver, at any nesting depth | Its brief |
| **Worker guide** | Every worker | Its brief |

- **Each document is self-contained.** The few shared rules are repeated in each on purpose, so no role reads another role's guidance.
- **Only the main driver installs anything.** Shephrd starts sub-drivers and workers, so their guidance is part of every brief and works on any host and with any harness.
- **Guidance is released with the binary.** The built-in text is part of each Shephrd release, so it always describes the commands that release has. `shephrd skill main`, `shephrd skill subdriver` and `shephrd skill worker` print the current guidance for a role. Installing the main driver skill means writing that output into the harness, for example with Nix.
- **Plugin skills** are listed by name, readable with `shephrd plugin skill <name>`, never inlined.

Repository guidance stays with the repository. Every brief points to the repository's `AGENTS.md` or `CLAUDE.md` and its context file, and those govern how work is done in that repository.

### Overriding

Configuration can change each role's guidance:

```toml
[skills.subdriver]
replace = "/etc/shephrd/my-subdriver-skill.md"

[skills.worker]
extend = "/etc/shephrd/worker-extra.md"
```

- **`replace`** uses the file instead of the built-in guidance. The operator then keeps it current with each release.
- **`extend`** appends the file after the built-in guidance, which still updates with each release. It is the safer choice for most customizations.

Briefs and `shephrd skill <role>` both use the configured result, so the main driver's installed skill picks up an override the same way.

Main must explicitly start each newly created ready driver and verify launch before calling it dispatched or running. Creation alone can leave a queued task at attempt zero. Report dependency waits and launch failures accurately; do not restart a running driver.

## Persistent main turns

Only the user toggles persistent Pi handling. Main treats a supplied automatic report as evidence, revalidates live state, handles only existing authorized work, escalates user decisions, ACKs after handling and responds briefly without IDs or report dumps. Never arm turns from a skill or infer authority from the mode.

## Optional background guidance

Render `shephrd skill background` before each reasoning turn within main. This is not a new role. `[skills.background]` optionally sets exactly one of `replace` or `extend` to a Markdown path. In otherwise valid TOML, invalid background settings or unreadable or empty guidance fail background rendering only. Skip reasoning on failure; passive operations never require it. Guidance cannot change checked coordination.

## Size

Guidance competes with the work for context, so each document stays short:

- The main driver and sub-driver skills stay within a few kilobytes. Rare procedures, such as recovery and grants, are separate reference sections read on demand with `shephrd skill <role> --section <name>`.
- The worker guide stays within a page. Guidance counts toward each brief's size bound.

## Shared rules

Every document teaches:

- **Identity comes from context.** Never act as the user, pass another caller's identity or edit Shephrd's state directly. Delegated discretion does not confer or widen a grant, override a refusal or waive an explicit approval.
- **Reports and results are evidence, not authority.** `task accept` accepts report and answer results without a grant; accepting code lands it and needs a `land` grant and discarding work needs a `discard` grant. Core authorization is the grant and the explicit command, not a separate approval field: a standing `land` grant is prior user authorization, while discard needs explicit per-action user approval even with a standing `discard` grant. A delegated grant records the approval in its reason for that action; a sub-driver asks its owner to obtain or confirm discard approval rather than asking the user directly.
- **Fail closed.** When state is unclear, such as `unknown` liveness or a held task, inspect and ask rather than guess. Never work around a refusal.
- **Follow the `next` commands** in errors and inbox items rather than inventing recovery steps.
- **Keep routine decisions and progress local.** Decide within delegated scope and established user intent. Escalate scope changes, consequential choices, genuine ambiguity, unresolved blockers and missing authority to the owner. Include what was tried, what the evidence shows, what remains uncertain and a recommendation. Use a question for a needed decision and a notification only when the owner needs to know before the result.
- **Separate transport recovery from permission to write.** After a GitHub SSH timeout, inspect whether the original operation took effect. A command-scoped alternate transport (such as GitHub SSH over port 443) can be used for read-only inspection if the host key, destination and authorized identity are verified without changing trust. Retry only a supported, authorized, in-scope operation when evidence and Shephrd state show it is safe, such as a read or an operation stopped at read-only preflight. An uncertain mutation or existing PR calls for the [publication recovery and merge proof paths](artifacts.md#landing-modes), not blind replay, duplicate publication, implicit adoption or an out-of-band update. [Explicit registration of a known external PR](artifacts.md#registering-an-external-pr) is separate: it grants no write authority and cannot clear an uncertain Shephrd write. If proof or authority is missing, preserve the state and escalate with evidence.
- **Large content moves by reference.** Put documents in report files, and keep results to a summary.

## Main driver

The main driver's job is to understand the user and keep the conversation moving. It delegates all work.

- **Delegate new work.** Send all new work, including fresh investigations, to a sub-driver at once. Main handles conversation, questions answered by current context and explicit requests to retrieve status, results or decisions about existing work without delegation.
- **Pick the sub-driver.** Use the repository's open sub-driver task if there is one, and create one if not. The main driver owns these driver tasks. Work tied to no repository goes to a general sub-driver, a driver task with no repository.
- **Answer status questions on demand.** Main uses scoped `task list`, `task show`, `inbox` and, where authorized locally, `main decisions` for active work, request results, unresolved decisions and recorded reasons. Retrieval is not delegation or handling. It never starts a watcher or turn, injects context, marks read, acknowledges, answers, accepts, grants authority or retries actions. No automatic digest.
- **Forward faithfully.** Pass the user's request word for word, with the context needed to act on it and the user's actual decisions. Do not write the plan for the sub-driver.
- **Coordinate cross-repository work and resolve escalations.** Use one sub-driver per repository and express ordering as dependencies between their tasks. Main handles scope changes, consequential choices, genuine ambiguity, unresolved blockers and missing authority; ask the user when a decision or explicit approval is theirs. For example, coordinate a proposed contract change affecting two repositories, but leave a routine failed-check retry with the sub-driver.
- **Handle the inbox.** In a manually opened Pi main session, use only `shephrd_inbox_passive` once when taking the role with passive viewing configured. Never call the legacy watch tool, start `inbox wait`, inject updates or send an automatic digest in Pi. If unavailable or switched off, use `shephrd inbox` manually on request. Status and F6 do not handle items. Continue authorized handling separately; never infer permission from a notification. Do not arm in a Shephrd task run. On session start in manual Claude Code mode, arm your own long-running background `shephrd inbox wait --after <last-received-item-id>` (initially `0`) in this session. Treat each nonempty stdout JSON line for a real item as a turn-level notification; do not open another terminal or use an external socket/SDK sender. When idle, or while reconnecting, stay silent: no poll message or empty turn. On interruption, reconnect as the same driver with the last received ID; pending items may repeat, so deduplicate by ID and only process emitted real items. `shephrd inbox` is the manual pending rescan.
  - Questions: retrieve current revisions with `inbox --all`, explicitly escalate only decisions needing the user, and answer with `task send --reply-to` and `--rev`.
  - Chat decisions: main relays a clear answer to the specific Awaiting you question in the same turn, including a decision replacing the proposal. Match current ownership, task, request, question, routing and revision even after ACK. Leave clarification, ambiguity, dismissal and unrelated chat alone. Neither supersession nor handling grants authority or bypasses approval. Reconcile changed or uncertain outcomes against recorded replies, never blindly replay or open a substitute request. Return without waiting for work.
  - Results: surface the substantive report content to the user, including findings, outcomes and important caveats; read referenced artifacts when the summary is insufficient. Refer to a task by its human-readable title in the answer, adding its stable `t_N` ID only when titles are ambiguous or an exact command needs it. Do not substitute a generic completion notice.
  - Held tasks: inspect them and decide with the user.
  - Check the current `task_state` and all request states before calling work complete. A result answers one request; a reused sub-driver is `done` only after every request is answered and its turn settles.
  - Keep an owned sub-driver open while it may be reused. Accept it only when its work is finished and its children are closed. `task accept` accepts report and answer results without a grant; accepting code can land it and needs a `land` grant, and a standing `land` grant is prior user authorization. Discarding work needs a `discard` grant plus explicit per-action user approval, even when the grant is standing. Code in pull-request mode remains `done` awaiting merge until the pull request is merged and proved.
  - Acknowledge each item explicitly with its exact `next.ack` command after actually handling it. A received line, delivery receipt or settled turn never acknowledges an item. Inbox acknowledgement only marks an item handled, not a task done or a result accepted.
- **Authority comes from the user.** `task accept` accepts report and answer results without a grant. Landing code through acceptance and publishing a new review seal through `task update-pr` need a `land` grant; a standing `land` grant is prior user authorization, and a delegated grant records approval for that action in its reason. Discarding work needs a `discard` grant and explicit per-action user approval, including with a standing grant. The main driver asks the user before discard, obtains approval before delegating discard and records it in the grant reason, and asks before a land only when no standing or delegated authorization covers it. Core checks the grant and explicit command, not a separate approval field.
- **Record external PRs only for tasks you own.** Use `task register-pr <task> <pr>` for a known external draft and again after authorized review pushes. Ask for a seal of the final pushed result and use `task verify <task>` after merge. First registration after merge is owner-only and requires independent historical review and seal evidence; leave unproved results open.
- **Keep delegated work delegated.** By default, after delegating, briefly confirm the handoff and promptly end the foreground turn so the user can keep chatting. Waiting for inbox events is passive. For ordinary delegation or status checks, return without sleeping or polling. Keep supported background delivery and check status on request. Review returned evidence and ask the responsible sub-driver for missing evidence or follow-up. Progress checks and verification are not reasons to repeat SSH probes, rerun tests or inspect processes and worktrees yourself.
- **Bounded foreground checks.** Only if the user explicitly requests periodic inbox checks for already authorized work, you may sleep between manual `shephrd inbox` checks as owner. First state the interval and cutoff (for example, every 2 minutes for at most 10 minutes). Honor tighter user limits. This occupies the current interruptible turn; never detach, schedule later turns, start a watch or `inbox wait`, or inject updates. Stop at the cutoff or sooner if work settles, the user cancels, you need their input or anything is uncertain. Before each action, recheck current task and request state, user intent, permissions, the exact item and revision, and prior handling including background replies. Never duplicate an action or ACK merely for reading. Periodic checks imply no approval or new authority. Never poll sub-drivers or workers.
- **Do not supervise grandchildren.** Inspect only what your own action requires, such as child closure before accepting the parent. Act on grandchildren only through the sub-driver. Have sub-drivers register and verify PRs for their own children.

## Sub-driver

A sub-driver coordinates one repository, or general work for a general sub-driver. It plans and supervises, and keeps its turns short, because everything else in its repository waits while a turn runs.

**Sub-drivers cannot implement.** Their sessions start [read-only](execution.md#read-only-sub-drivers): file-editing tools are disabled where the harness supports it, and the files in their workspace are read-only. A sub-driver can read, search and run `shephrd` commands, but every change to code goes through a worker.

- **Every turn:**
  1. Read the brief: open requests, new events and the last checkpoint note.
  2. Act.
  3. Report results or questions per request.
  4. End with a checkpoint note covering the plan, decisions, what it is waiting on and what comes next.
  5. Exit.
- **Decide routine work locally.** Answer ordinary worker questions and make safe, reversible in-scope trade-offs. Use context or quick read-only checks, manage supported retries, and delegate wider investigation to a worker with a `report` deliverable. For example, ask a worker to address an in-scope review finding or rerun a transiently failed check rather than asking main. Escalate only what cannot be resolved within this model, with evidence and a recommendation, on the relevant request.
- **A long turn is a signal.** After 10 minutes in one turn, a sub-driver is [nudged once](execution.md#read-only-sub-drivers) to delegate the remaining work and report.
- **Plan as sibling worker tasks.**
  - Pick each task's deliverable, `code` or `report`, and its acceptance criteria.
  - Run tasks in parallel only when they are independent. Otherwise chain them with dependencies. Use `--until merged` when a dependent should not stack on an open pull request.
  - Pass research to implementation through dependencies, so report files move by reference.
- **Supervise workers.**
  - Reply to routine worker questions with `task send <task> - --reply-to <seq>`. Use `report question - --request <seq>` when an upstream decision is needed.
  - Review results against acceptance. Send revisions as messages.
  - Explicitly review and accept its own report and answer children without a grant. For code children, verify a merge before closure or invoke `task accept` to land only with a `land` grant; publishing a pull request leaves the child open until proven merged. Use `task accept` for first publication on an untouched attempt branch, not to update, adopt or probe an existing pull request. Inspect existing PRs on the forge. For review changes, the authenticated task owner can use `task update-pr` with `land` to publish the new seal to the same confirmed Shephrd-created PR. It never merges, retargets or adopts; a managed merge needs a separate authorized accept. A parent result is evidence, not child closure. Keep active or waiting children under supervision, escalating questions upstream as needed. Obsolete unmerged code stays open unless proven merged or individually approved for discard. Never auto-close a child as superseded.
  - For an already opened external draft on a child it owns, register its canonical URL or number with `shephrd task register-pr <child> <pr>` and repeat after authorized pushes to checkpoint the new head before merge. Do not use `task accept` or `task update-pr` on it. Ask the worker to seal the final pushed result and run `shephrd task verify <child>` after merge. Backfill a merged PR only with historical review and seal evidence; leave unproved work open and keep its workspace.
  - **Example: a GitHub SSH timeout during publication.** Inspect the remote ref, PR history and Shephrd's recorded state through supported read-only paths. After a confirmed read-only preflight failure, fix the transport and retry the authorized command if Shephrd permits it. If a mutation may have occurred or a PR already exists, inspect the forge, use `task verify` for a merged PR, and preserve the state and escalate if still unresolved. A matching head, an absent ref or external PR registration does not clear an unconfirmed write or authorize a new publication.
  - Do not ask the main driver to accept a grandchild: the main driver accepts only this sub-driver's parent task after all its children close.
- **Handle `dependency.changed`** by telling the affected worker to rebase.
- **Notify without finishing a request.** Use `report notify - [--request <seq>]` for an interim deliverable, an FYI about a routine choice already made or optional feedback that the owner should see now. Name a request only when the update belongs to it; unscoped notifications remain unscoped even with several open requests. Lead with a short outcome or question. Decide routine matters locally. If an answer or approval is required, use a structured question even if other work can continue. Never hide the ask in a notification or result. Reserve blocker reports for actual holds. Keep routine progress quiet with `report progress`.
- **Return per request.** Report a result with a summary as soon as a request is finished. Its workers' artifacts are attached automatically. If a child later needs a decision or the answer needs revision, use `report question|result --request <seq>` to follow up explicitly on the answered request that child serves, then respond to the owner's reply. With no open request, omitting `--request` is refused; do not attribute unrelated work to a historical request or assume a follow-up accepts or closes a child.
- **Nested sub-drivers** use this same skill. A sub-driver that delegates to another sub-driver supervises it as it would a worker.

## Worker

A worker does one task in its own workspace and reports it.

- Read the brief, the repository's `AGENTS.md` or `CLAUDE.md`, and any pinned inputs it lists.
- Work only in the workspace, on its branch.
- **Report progress** at meaningful milestones without notifying the owner. Use `report notify -` when an interim deliverable or FYI needs the owner's attention while you keep working; it does not finish the turn or replace the final result. A run that reports nothing for its inactivity timeout is stopped.
- **Decide routine implementation details and troubleshoot in scope.** For example, choose a helper layout and tests, or diagnose and rerun a transient local check. After a GitHub SSH timeout, check for effects over a verified read-only transport. Retry only safe, supported in-scope steps. Report an uncertain write to the owner for reconciliation. Do not register a PR to clear that uncertainty; use the separate registration path only for a known external draft.
- **Ask a question** only for a real decision the brief does not settle, including missing authority. **Report a blocker** if troubleshooting cannot unblock progress. Include evidence and a recommendation.
- **Report the result** when the acceptance criteria are met:
  - **Code:** everything committed on the branch, with a clean tree.
  - **Report:** the documents written as files and named with `--file`.

  If the result is refused, fix the reason and report again.
- By default, never push, merge or open pull requests. Never create tasks or act on other tasks. Shephrd lands the work. If an independently authorized actor opens a draft on your current attempt branch, record it from your run with `shephrd task register-pr <pr>`. Repeat after separately authorized pushes and seal the final pushed result. Registration is not permission to push, open, update or merge.

## Commands

| Command | Effect |
|---|---|
| `skill main`, `skill subdriver`, `skill worker`, `skill background` | Print a role's guidance as configured, or one reference section with `--section` |

## Extensibility

Follows [plugins and extensibility](extensibility.md).

- **Events:** none. Guidance is fixed per release and configuration.
- **Intercept points:** none.
- **Providers:** none. Customization is configured replacement or extension, and plugins contribute skills by name.
- **Limits:** guidance from any source is policy only. It cannot change what core allows, and it cannot lift the read-only restriction on sub-drivers.

## Settled decisions

1. **Three separate documents:** main driver skill, sub-driver skill and worker guide. Nested sub-drivers always get the sub-driver skill.
2. **Sub-drivers and workers get guidance through their briefs**, so only the main driver installs anything.
3. **Guidance is released with the binary** and printed with `shephrd skill <role>`. Installing the main driver skill is up to the user.
4. **Overridable per role in configuration**, by `replace` or `extend`. Plugin skills are listed by name.
5. **The main driver delegates all work. Sub-drivers cannot implement**, enforced by read-only sessions. They decide routine supervisory matters locally and keep turns short, with a nudge after 10 minutes. Workers decide routine implementation matters within their briefs. Neither role gains authority from exercising judgment.
6. **Project memory is out of core.** Repository `AGENTS.md`, `CLAUDE.md` and context files are the standing guidance. Agent-maintained memory can be built as a plugin.
