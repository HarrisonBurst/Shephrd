# GitHub pull requests

Repositories with `mode = "pull_request"` and `forge = "github"` land code through pull requests on GitHub.

- Use `shephrd task accept <task> [--title <text>] [--body <text|->] [--draft]` with a `land` grant for first publication on an untouched attempt branch. Omitted title and body default to the task reference/title and sealed result text; omitted draft opens ready for review. Accept does not update, retarget or adopt the current PR, and refuses if its head does not match the current sealed commit. Retry a read-only preflight refusal once its cause is fixed. If creation is unverified, inspect the reported PR instead of retrying publication. With `merge = "shephrd"`, accept can retry a pending merge only for a PR Shephrd created in that mode, with the same sealed head and expected base. Draft PRs stay pending.
- A task stacked on an unmerged dependency opens its pull request against the dependency's branch. When Shephrd proves the dependency's merge, it retargets the separate stacked child PR to the default branch.
- For an authorized external draft already open on the attempt branch, use `shephrd task register-pr <pr>` as the current worker or `shephrd task register-pr <task> <pr>` as its owner. Repeat after a separately authorized review push, then seal the final pushed result. Registration never writes to the forge.
- After someone merges a pull request on GitHub, `shephrd task verify <task>` proves the merge and closes the task.
- For review changes, send the worker a message with `shephrd task send`. After reviewing the new seal, the task owner with `land` runs `shephrd task update-pr <task>` for a confirmed Shephrd-created PR. It fast-forwards the branch without merging or retargeting. For managed merge, use a separate authorized accept after review. If confirmation fails after the branch advances, inspect the PR and branch manually; do not assume inclusion or retry. Legacy and external PRs do not gain update authority from registration.

The plugin uses the `gh` CLI, which must be authenticated on the home host. Set `merge_method` to `merge`, `squash` or `rebase` in the plugin's options; the default is `merge`.
