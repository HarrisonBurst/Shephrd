# Artifacts and authority

**Status:** approved. Implements the [system design](../design.md).

## Purpose

Artifacts and authority decides what a task produces, captures it, proves when it has been accepted, and gates irreversible actions on authority the user granted. Finishing work never implies permission to land, discard or release it.

**Owns:** deliverable types, sealing and storing artifacts, passing artifacts to dependent tasks, acceptance and its proof, landing code, discard, when workspaces are released, and grants.

**Does not own:** task state ([coordination](coordination.md)), creating and removing workspaces ([session execution](execution.md)), or how results reach owners ([notification and result flow](notifications.md)).

## Deliverables

A task's deliverable is fixed when it is created.

| Deliverable | The result carries | Accepted when |
|---|---|---|
| `code` | The attempt branch, sealed at a commit | The sealed commit is proven on the repository's default branch |
| `report` | One or more files from the workspace, sealed as snapshots | The owner accepts it |
| `answer` | The result text itself | The owner accepts it |

Workers deliver `code` or `report`. Driver tasks deliver `answer` by default, or `report`.

**Results carry summaries; large content moves by reference.** A result's text is a bounded summary. Files and code travel as artifacts, which an owner reads only if it chooses to.

## Sealing

When a session reports a result, the artifact is checked and sealed in the same step, after the `report.result` gate:

- **Code:** the workspace must be clean, with everything committed, `HEAD` on the attempt branch, and at least one commit beyond the base. Shephrd records the exact commit. A code result with uncommitted changes or no commits is refused, and the session can fix that and report again.
- **Report:** each named file must be a regular file inside the workspace. Shephrd copies it to the home host's content-addressed artifact store, records its digest and size, and makes the copy read-only. Snapshots have a configurable size limit.
- **Answer:** the result text is the artifact.

A sealed artifact never changes. If the task is reopened by a message, including one sent during the prior run, its continuation must report an ordinary validated result even when no more work is needed. The new result seals a new artifact (which may name the same code commit), and only the latest counts as current. A note alone does not complete the worker turn or preserve the previous artifact as current.

A driver task's result automatically lists the current artifacts of the request's children, alongside their states, so the owner sees what was produced without the driver restating it.

## Passing artifacts on

When a task starts, the artifacts of its [dependencies](coordination.md#dependencies) are pinned into its inputs:

- **Report** files are placed in a read-only inputs directory beside the workspace, outside the repository. The brief lists their paths, never their contents, so a session reads only what it needs.
- **Code** needs no copy. A merged dependency is already in the default branch the workspace starts from. A dependency that is published but not merged becomes the workspace's base instead, as described in [stacking](#stacking). The brief names the commit.
- **Answer** text is included in the brief, since it is already bounded.

Pinned inputs never change. If a dependency changes afterwards, the dependent task's owner is told, as described in [stacking](#stacking).

`artifact show <id>` prints an artifact's metadata, and `artifact read <id>` streams its bytes. Both work over SSH like any command.

## Acceptance

`task accept <task>` is the canonical verb for accepting a done task; `task deliver <task>` remains a CLI compatibility alias with identical gates and effects:

- **Report or answer:** the direct owner reviews and accepts the current result. The task closes as `accepted`. No grant is needed, because nothing irreversible happens: the snapshot already exists.
- **Code:** `task accept` lands the sealed commit using the repository's landing mode and proves it. This needs the `land` grant in every mode, because every mode publishes code. A standing `land` grant is prior user authorization; a delegated grant records approval in its reason. Core checks the grant, not a separate approval field. Code already merged outside Shephrd can instead close as `accepted` through `task verify` after core proves it is on the default branch; verification does not publish code or require a `land` grant. In pull-request mode, publishing alone does not accept the task.

A sub-driver reviews and accepts its own report/answer children and verified merged code children; the main driver accepts only the sub-driver parent. Neither reporting a parent result nor accepting it accepts, lands or discards a child. A driver task can close only after every direct child is closed, including done unmerged code. Active, waiting or questioned children must be resolved by their owner or escalated upstream, never closed automatically. Obsolete unmerged code stays open until proven merged or individually approved for discard; there is no superseded auto-close.

### Milestones

Every deliverable passes two milestones. [Dependencies](coordination.md#dependencies) wait for one of them.

| Deliverable | Published | Merged, with accepted closure on proof |
|---|---|---|
| Report or answer | The owner accepted it | Same moment |
| Code, `direct` mode | Merged into the default branch | Same moment |
| Code, `pull_request` mode | Branch pushed and pull request open | The pull request merged into the default branch |

The task closes as `accepted` at the merged milestone. Between the two, a code task stays `done` and shows that it is awaiting merge, with its pull request. Historical `delivered` task closure reasons remain valid and readable; no stored rows or events are rewritten. The milestone `merged` remains distinct from task acceptance and webhook transport `delivered`.

### Landing modes

Each repository's configuration chooses how its code lands. There is no default: a repository without a landing mode refuses to deliver code with `landing_not_configured`, so code is never pushed somewhere by accident.

```toml
[repos.my-tool.landing]
mode = "direct"
method = "fast-forward"

[repos.side-project.landing]
mode = "pull_request"
forge = "github"
merge = "shephrd"

[repos.work-api.landing]
mode = "pull_request"
forge = "github"
merge = "external"
```

| Mode | `task accept` does | Merged when |
|---|---|---|
| `direct` | Merges the sealed commit into the default branch in a temporary worktree, fast-forward-only or with a merge commit, and pushes it. Without a remote, it updates the local default branch. | Immediately |
| `pull_request`, `merge = "shephrd"` | Creates a fresh attempt branch and PR, then requests merge when the same Shephrd-created PR is mergeable. A new accept can retry the authorized merge of the same sealed head and expected base. | Shephrd merges it |
| `pull_request`, `merge = "external"` | Creates a fresh attempt branch and PR; subsequent accepts do not update it. | Someone merges it on the forge |

- Landing never touches the registered checkout.
- A conflict, rejected push or failed merge leaves the task `done`. The owner can send the worker a message to fix it, which reopens the task.
- In pull-request mode, `task accept` with a `land` grant requests Shephrd-managed first publication on the reserved attempt branch. Do not push or open a PR on that branch concurrently with first publication. The grant authorizes landing, not an inference of freshness. Publication requires an absent Git ref and a successful all-state forge lookup finding no PR for the head branch, without filtering by base or requiring the head ref still to exist. Unknown or incomplete results refuse. A create-only Git lease protects against a competing ref creation. Only a push result confirming that it created the ref permits PR creation; an up-to-date result, including a competing creation at the same SHA, does not. The forge checks again before PR creation. Git and the forge do not share a transaction, so a competing external push, PR open, merge and branch deletion during first publication cannot be made atomic by these checks.
- Before recording publication start, Shephrd requires a read-only check on the repository host that supports create-only publication, confirms a single push destination matching the inspected origin, and confirms the ref is absent. The mutation checks those conditions again. Read-only preflight refusals allow retry after the cause is resolved; there is no fallback to legacy push. Legacy failed landing rows without a PR identity do not establish prior publication. Prior publication or an interrupted publication start still blocks another push or automatic adoption.
- If PR creation returns an identity but inspection cannot confirm the open PR, sealed head and expected base, Shephrd reports the number and URL as diagnostic evidence only. It does not set a published milestone or authorize managed merge. The known PR identity blocks fresh publication for the same task even after `task retry` allocates a new attempt branch. Inspect the branch and forge before deciding how to recover.
- A recorded or discovered PR never leads to a push, PR creation or retarget of that PR by accept. Known open PRs can be reported read-only, including their observed base, when the provider confirms their identity, head matching the current sealed commit, and any explicitly supplied metadata. Merged PRs are handled with `task verify`, not `task accept`. Unrecorded PRs remain unrecorded.
- `task accept` may supply a PR title, body and `--draft` on first publication. Omitted fields default to the task-reference/title, sealed-result text and ready for review. Use `task update-pr` for eligible review updates, not accept. Resealing alone does not rebind earlier publication proof to a new artifact.
- Configured Shephrd merge can act only on a PR created and recorded for that merge mode through the first-publication path, with the current sealed head and expected base. Missing ownership evidence, including legacy publication records or PRs created in external mode, is not merge authority. Draft PRs are not merged by Shephrd while draft.
- Run `task verify` to ask the forge plugin for external merge evidence. There is no built-in webhook or poller.

### Registering an external PR

- `task register-pr <pr>` uses the authenticated current worker's own attempt. `task register-pr <task> <pr>` is for that task's authenticated owner. Supply the canonical GitHub PR URL or its positive repository-local number. Registration does not authorize opening or updating a PR. Workers do not push unless separately authorized. Register an externally opened draft while it is open, and repeat after each authorized pushed review checkpoint. Seal the final pushed result with `report result`.
- Registration confirms one PR for the exact attempt branch, the canonical base and head repository identity, the expected target (default or the proved stack target), and agreement between the open PR head, freshly read origin head and current workspace lineage. A later checkpoint must descend from the previous one. The association survives reseals within the attempt, but cannot be transferred to a retry or another PR. Repeating the same observation does not create another checkpoint. Registration does not publish, set a readiness milestone, merge, close, discard, retarget or grant update authority. Accept refuses to publish or merge a registered PR.
- A first registration after merge is owner-only. Backfill requires a historical forge review submitted on the candidate SHA before merge and a durable seal of that SHA in this attempt before merge, as well as matching PR identity and complete carrier proof for the current seal. The review corroborates a historical pushed checkpoint, not an attestation of the merge-time head. A deleted branch can be handled if those independent records and the Git objects survive. If evidence is missing, leave the task open for inspection. Today's branch tip, title, labels and branch names alone are never historical evidence.

### Updating a review PR

- `task update-pr <task>` is an explicit action by the authenticated task owner with a current `land` grant. It requires the current done code seal, and a confirmed Shephrd-created PR for the same task, attempt, branch, forge, origin identity and effective base. A legacy landing row, externally opened PR or external registration is not origination. Changing the configured merge mode does not transfer authority. A different base, including a stacked PR already retargeted to the default branch, requires separate handling.
- Read-only preflight requires the identified PR to be open on the expected base and the full recorded old head, the same head on origin, a live base ref, a single matching push destination and a strict fast-forward to the new seal. Missing, moved or unreadable evidence refuses, as do incompatible hosts or providers. There is no legacy fallback. The exact old-head Git lease protects the one updated ref. Only positive fast-forward evidence counts; an up-to-date push does not. Local commits beyond the seal are not pushed. The command never creates or resurrects a branch, adopts, creates, edits or retargets a PR, or requests a merge.
- Shephrd checks ownership, grant, the current result and the prior publication again when it records update intent before the push. An unresolved intent blocks another update even if the old head later reappears; fix a read-only preflight failure and retry, but manually inspect after a push attempt whose outcome was not confirmed. Shephrd does not turn an observed new head into publication after a failed or interrupted push.
- Git and the forge do not share a transaction. A PR can merge at the old head between inspection and the leased fast-forward. After a confirmed push, Shephrd reinspects the same PR and records the new artifact and head only if it is still open on the same base and exact new head and the task, attempt and seal are still current. Otherwise it reports that the branch advanced but the seal is not confirmed included. It says the update was not in the merge only if there is positive evidence of that. Inspect the branch and PR manually, and use proof, not the live branch, to establish what landed. Shephrd does not roll back the branch, remove the seal, or mark it published or merged in that case.
- A confirmed update leaves the task done and open. For `merge = "external"`, merge through the forge and use `task verify`. For a PR originally created with `merge = "shephrd"`, a separate authorized `task accept` can request the managed merge of the newly published seal.

### Stacking

In a `pull_request` repository, a task that depends on published but unmerged code **stacks** on it:

- Its workspace starts from the dependency's published seal on the dependency's branch, not the default branch. A new seal invalidates that readiness until the current artifact is published or proved merged; existing pinned inputs do not change.
- Its pull request targets the dependency's branch, so it is reviewed on top of the dependency's.
- When Shephrd proves the dependency's pull-request merge, via `task verify` or after a configured Shephrd merge, the forge provider retargets the separate stacked child PR to the default branch. This does not retarget the PR being accepted.
- While the parent PR is open, its live remote branch must still resolve to the sealed parent commit before a child publishes against it. If the parent branch has gone away before its task is verified, child publication may target the parent's own base (the registered default branch) only after independently proving the current parent artifact's recorded PR merge against that branch with the same forge identity, reachable carrier and sealed-content proof used by `task verify`. This does not close the parent or change the child's sealed artifact, pinned input or recorded PR identity. It applies only to a child stacked directly on a parent whose own attempt was based on the default branch; a parent stacked on another dependency, changed parent artifact, absent publication, unmerged or unreadable PR, or missing/mismatched content fails closed. An already recorded child PR may report its current base, including after a manual retarget; accept does not retarget it or adopt an unrecorded PR. Each first publication records its effective base separately from the sealed base.

A dependency that waits with `--until merged` never stacks: the task starts from the default branch once the dependency has merged.

Stacked work can go stale. A **`dependency.changed`** event goes to the owner of every task built on a dependency when that dependency:

- seals a new commit, for example after review changes
- is discarded
- merges in a way that rewrites history, such as a squash merge

The owner decides what to do, typically telling the worker to rebase. Shephrd never rebases on its own.

### Proof

Code is accepted only when core proves it is on the default branch:

- **Ancestry:** the sealed commit is reachable from the default branch, on the remote when there is one. Core checks this itself.
- **Recorded merge:** only a durable pull-request publication for the *current* sealed artifact in this repository can identify the candidate PR. Core requires a readable, merged forge record and a merge carrier reachable from the remote default branch. Forge state and reachability establish lineage, not landed content. A live PR head may have moved or been deleted after merge; it is not a historical merged-head attestation. If the forge supplies a reliable historical merged head, it must match the sealed commit. Without one, the artifact-bound publication and exact content proof below are both required. Missing, unreadable, closed-unmerged or mismatched evidence cannot close the task; `task verify` never adopts an unrecorded PR.
- **Rewritten history content:** for a squash or provable single-commit rebase, core takes the immutable sealed artifact's task-only `Base -> Commit` delta, applies it to the carrier's first parent (the premerge tree) in an isolated index, and requires the resulting **full Git tree ID** to equal the carrier's tree ID. Conflicts, missing objects, changed file modes, extra or omitted landed changes fail proof. An unrelated commit already in the premerge parent is allowed; later unrelated commits on the default branch do not affect proof. For stacked work the sealed Base is the parent's sealed commit: only the child's delta is replayed, never the parent's changes. A carrier not reachable from default is not proof. Multi-commit rebase needs a forge-attested, unambiguous premerge boundary and complete landed commit range; the last rewritten commit's first parent alone is insufficient. Without that range evidence, ambiguous multi-commit rebase fails closed rather than guessing a boundary. Proof records the sealed base and commit, PR, carrier, premerge parent, compared tree IDs, kind and source.

- **Registered PR:** verification uses the current attempt's latest validated pushed checkpoint and re-observes the same canonical PR, ref and repository. It must be merged into default, and its carrier must be reachable from the freshly fetched default branch. For a squash, replay the checkpoint's exact binary delta from the unique merge base on the carrier's single parent in an isolated index and compare the full tree with the carrier. A merge commit instead requires the checkpoint as its second parent and a matching clean merge tree. For either carrier, the merge base between its first parent and the checkpoint must be unique and must contain the attempt's pinned base in its ancestry. Retargeting a registered child after its parent was squash-merged does not establish this lineage. Even a clean whole-head integration can import parent-only changes and is not proof outside that lineage. A current seal different from the checkpoint is allowed only when it is a two-parent merge with the checkpoint as first parent and a second parent on the fetched default history. Its full tree must match a clean integration of those exact parents. Private commits, conflicts, stale checkpoints or inconclusive evidence refuse without falling back to other proof. Verification of a registered PR does not retarget other PRs. Legacy recorded PRs retain their existing separate stacking behavior.
- After proof I/O, the closure transaction rechecks the task, current attempt, done state and exact artifact ID on every path. Registered proof also rechecks the checkpoint and records its identity, SHA, default tip, carrier, parent and compared trees in that transaction.

`task verify <task>` re-checks proof for code merged outside Shephrd. Verification never publishes code, changes repository history or requires a `land` grant. The proof is for the current sealed artifact, not necessarily for the live worktree. Closing on proof records the accepted artifact durably; only that exact commit is release evidence for its matching attempt, even when the accepted content landed under a different commit. It does not prove extra commits, a different attempt's result, or the files currently on disk.

## Discard and release

Inbox archive may retry normal release after the visibility commit, never discard. Only a local, exclusively owned closed leaf with one answered request and one known attempt can qualify. Recheck under the store write lock. Require idle execution by task status, complete ready and exit receipts for every run, and no pending wake or active review. Skip uncertain identity, shared or pending work and require ordinary exit and content proof. Report skips separately without sending retention notifications. An interrupted release can leave a held record for an absent directory; inspect before normal recovery. Keep the host quiescent during cleanup, including independent filesystem writers.

- **Discard:** `task discard <task>` closes a task as `discarded` and removes its workspaces even if they hold uncommitted changes. Committed work survives on its branches. This needs the `discard` grant and explicit per-action user approval, even with a standing `discard` grant. A delegated grant records that approval in its reason for the specific action; it does not blanket-approve later discards in its subtree. Cancelling a task that never started needs no grant.
- **Release:** closing a task and removing its workspaces are separate decisions. Automatic release checks each attempt, including older ones, and requires a held workspace, no live or uncertain run, and exact workspace identity. A linked worktree must still be on its recorded branch and at its recorded base or the exact accepted seal for that attempt. Unproved commits keep the worktree even if its tree matches the seal. Tracked, untracked and ignored changes all prevent release. An ignore rule is not permission to dispose of a file. Nested Git metadata and special files also prevent release, even if Git status omits them. The exception is an untracked or ignored regular report file whose current bytes match a durable snapshot from that attempt. A changed report or a tracked edit stays held. A repository-less scratch directory is only removed automatically when empty.
- If release cannot proceed, `workspace.retained` records the reason and notifies the owner. After inspecting the workspace and preserving the local work, the owner can move the files out or restore the safe state and run `workspace reconcile`. The daemon uses the same guard in bounded batches for closed attempts without a recorded outcome and for attempts held for run exit once exit is confirmed. It does not keep probing known retention reasons such as dirty files or an unreachable host. After resolving those reasons, use `workspace reconcile`; acceptance need not run again. The same retention notification is not repeated. Automatic release never resets, cleans, checks out, forces worktree removal or deletes a branch. Intentional removal of work not proved safe uses the separately authorized `task discard --attempt <n>` path.
- Branches are never deleted, and every artifact, proof and event survives.

## Grants

Irreversible actions need a grant: `land` or `discard`. Owning a task is not enough.

**Standing grants are declared in configuration**. A standing `land` grant is prior user authorization; a standing `discard` grant supplies capability but never replaces explicit per-action approval:

```toml
[[grants]]
to = "driver:main"
actions = ["land", "discard"]

[[grants]]
to = "subdriver"
repo = "api"
actions = ["land"]
```

The first lets the main driver land and discard in its own trees. The second lets every sub-driver for repository `api` land its own workers' code.

**Grants can be delegated down the tree at runtime.** A caller holding a grant can pass it to one of its child tasks, never wider than its own:

```sh
shephrd grant land --to t_42 --reason "User approved landing for the auth refactor"
shephrd grant revoke g_7
```

- A grant to a task covers that task's subtree.
- Every grant records who granted it, when, why and its scope. Each use of a grant is recorded with the action it allowed.
- Revoking a grant stops future uses only.
- **By default, nothing passes down.** `shephrd init` writes a configuration granting the main driver `land` and `discard`, and sub-drivers get nothing until configuration or a runtime grant gives it to them. Core uses the grant as runtime authorization; the land prior authorization and discard approval rules are policy, not separate core checks.

## Failure behavior

| Situation | Behavior |
|---|---|
| Code result with uncommitted changes, no commits or the wrong branch | Result refused; the session fixes it and reports again. |
| Report file missing, outside the workspace or over the size limit | Result refused with the reason. |
| `task accept` on code without a `land` grant | Refused with `not_granted`, naming the action. |
| `task accept` on code in a repository without a landing mode | Refused with `landing_not_configured`. |
| Landing conflict or rejected push | Landing fails; the task stays `done`. |
| Landing provider fails or times out | Nothing is recorded as landed; the task stays `done`. |
| Proof cannot be established | The task stays `done`; `task verify` can be run again. |
| Workspace dirty at close | It stays held and its owner is told; removal needs `task discard --attempt`. |

## Extensibility

Follows [plugins and extensibility](extensibility.md).

### Events

| Event | `data` |
|---|---|
| `artifact.sealed` | Task, attempt, run, deliverable, commit or file digests and sizes |
| `land.attempted` | Task, sealed commit, landing mode, outcome: `published`, `merged` or `failed` |
| `task.published` | Task, artifact and branch. First PR publication additionally records `pull_request`, `url`, `target`, `merge_mode`, `forge` and `remote_fingerprint` (SHA-256 of the inspected origin URL), binding the publication to its artifact and forge. Older events do not acquire these fields. |
| `pull_request.publication_started` | Artifact, branch and target, with task and attempt in the event envelope. Written after preflight and before requesting the push; not proof of publication. |
| `pull_request.update_started` | Prior publication event, old and new heads, artifact, branch, and PR identity. Written after preflight, before the push; not proof of publication. |
| `pull_request.registered` | External PR identity, repository, attempt, target and validated pushed head, plus historical review and seal evidence for owner backfill. It is not a publication event. |
| `pull_request.proven` | The registration event referenced by a successful verify, with the exact checkpoint, seal, carrier, default tip and compared trees. |
| `pull_request.updated` | Prior update intent, new artifact and head, branch, target, merge mode and forge/remote identity. Written with the new published landing only after positive Git and open-PR confirmation. |
| `pull_request.creation_unverified` | Artifact, branch, target, pull request number (`pull_request`) and URL (`url`), with task and attempt in the event envelope. Diagnostic identity from creation when subsequent inspection failed; not a landing record or merge proof. |
| `dependency.changed` | Dependent task, dependency, what changed: new commit, discarded, or merged with rewritten history |
| `task.delivered` | Task, artifact, proof kind and its source. Retained as the stable event name for acceptance, including new `accepted` closures; old events and IDs remain unchanged. |
| `grant.added`, `grant.revoked` | Grant, grantor, grantee, actions, scope, reason |
| `grant.used` | Grant, action, task |
| `pull_request.retargeted` | Stacked task, pull request, new target branch |
| `workspace.retained` | Task, attempt, path, why it was kept |

### Intercept points

| Point | Gates |
|---|---|
| `task.deliver` | Accepting any task, including landing code, or updating a review PR. Retained as the stable gate name for existing plugins. Review updates pass `operation: "update-pr"`. A typical gate requires passing CI before landing. |
| `task.discard` | Discarding a task or attempt |
| `grant.add` | Delegating a grant at runtime |

The `report.result` gate in [notification and result flow](notifications.md#intercept-points) runs before sealing.

### Providers

| Type | Request | Response | Built-in |
|---|---|---|---|
| `forge` | Operation `check_fresh` (read-only all-state lookup), `create_pr` (recheck and create only), `inspect_pr` (read-only identity, state, base, head and metadata checks), `identify_pr` (read-only explicit PR identification, exact origin repository and head ref, all-state uniqueness, and optional historical review evidence), `merge_created_pr` (merge the explicitly managed PR using a sealed-head precondition), `observe` (merge proof), or `retarget` (separate stacking flow). Requests include repository and its remote, branch, sealed commit and task summary. Creation and inspection can carry title, body, draft and their explicitness flags. | Outcome `ok`, `pending` or `failed` with a reason; freshness is explicitly `ok` with state `fresh`; PR operations return identity and the requested state, base, head or merge commit. A failed `create_pr` with state `unverified` can return the newly assigned number and URL for diagnosis | `direct` mode needs no provider. Providers without the new operations fail closed. The first-party `github` plugin uses the `gh` CLI |

### Limits

Plugins never mark a task accepted, create or widen grants except through `grant` under their own identity, or change sealed artifacts. Core establishes every proof itself, and a provider's answer is evidence for it.

## Settled decisions

1. **Three deliverables:** `code`, `report` and `answer`.
2. **Canonical `task accept` verb, with `task deliver` compatibility.** It accepts reports and answers without a grant, and lands code with the `land` grant in every landing mode. Existing artifact IDs, proofs, events and gate names remain stable across upgrades and rollbacks; new closures use `accepted`, old `delivered` closures remain readable without migration.
3. **Shephrd lands code itself**, using each repository's landing mode: `direct`, or `pull_request` merged by Shephrd or externally. There is no default mode. `task verify` proves merges done outside Shephrd.
4. **Authority:** standing grants are declared in configuration, runtime grants delegate down the tree, and by default only the main driver can land and discard.
5. **Reports are sealed when the result is reported**, and passed on as files beside the dependent's workspace rather than inside its brief.
6. **Code is proven by ancestry or by a merged pull request recorded on a forge with exact task-only content proof** for rewritten history. Unattested multi-commit rebase ranges are not proven.
7. **Closing a task only releases workspaces proved safe**; unproved work is retained with a durable reason.
8. **Published and merged milestones.** In `pull_request` repositories, dependent tasks stack on published work by default, and `--until merged` waits for the merge instead.
