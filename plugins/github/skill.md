# GitHub pull requests

Repositories with `mode = "pull_request"` and `forge = "github"` land code through pull requests on GitHub.

- Use `shephrd task accept <task> [--title <text>] [--body <text|->] [--draft]` with a `land` grant for first publication on an untouched attempt branch. Omitted title and body default to the task reference/title and sealed result text; omitted draft opens ready for review. Accept does not update, retarget or adopt the current PR, and refuses if its head does not match the current sealed commit. Retry a read-only preflight refusal once its cause is fixed. If creation is unverified, inspect the reported PR instead of retrying publication. With `merge = "shephrd"`, accept can retry a pending merge only for a PR Shephrd created in that mode, with the same sealed head and expected base. Draft PRs stay pending.
- A task stacked on an unmerged dependency opens its pull request against the dependency's branch. When Shephrd proves the dependency's merge, it retargets the separate stacked child PR to the default branch.
- After someone merges a pull request on GitHub, `shephrd task verify <task>` proves the merge and closes the task.
- For review changes, send the worker a message with `shephrd task send`. Push the reviewed changes through a separately authorized workflow, not `task accept`. Resealing does not transfer existing merge proof to the new result.

The plugin uses the `gh` CLI, which must be authenticated on the home host. Set `merge_method` to `merge`, `squash` or `rebase` in the plugin's options; the default is `merge`.
