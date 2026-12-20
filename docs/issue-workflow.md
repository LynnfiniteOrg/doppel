# Working a roadmap issue

The [task board](https://github.com/orgs/LynnfiniteOrg/projects/1/views/1) is
private. The [GitHub issues](https://github.com/LynnfiniteOrg/doppel/issues)
are public. Keep private planning links, machine paths, credentials, customer
data and raw recordings out of issues, PRs and CI output.

## Take one task

1. Run `python scripts/agent_task.py ready` with the authenticated GitHub CLI.
   Pick an authorised **Now** task first. **Next** is queued work. An issue
   with open blockers, an owner, a reservation or children is unavailable.
2. Read the issue, its parent, dependencies and existing PRs. Confirm the
   prerequisites actually shipped, especially if one was closed as a duplicate
   or dropped. If a dependency is missing, flag it for the maintainer.
3. From a clean assigned checkout, run `python scripts/agent_task.py claim 30`
   with the chosen issue number. This is a **write** for maintainers. It
   creates a unique remote branch from main before assigning the authenticated
   user. Only one of two sessions sharing an account can create that branch.
   Follow the printed fetch and switch commands in the assigned checkout.
   If the claim fails, inspect the branch and issue. Never overwrite someone
   else's reservation or start a second implementation.
4. Move the card to **In Progress**. Preserve the Now or Next label. GitHub
   assignment signals work in progress to the private roadmap sync.

## Submit evidence

Use one focused PR per issue. Link the parent for context. Use `Closes #N`
only for a fully satisfied task. Use `Refs #N` for partial work and leave
the unverified criteria visible. Include the exact commands, fixture, versions,
observed results, gaps and any reproduction steps. Verify both the failing and
fixed cases for a regression. Follow [the contribution checks](../CONTRIBUTING.md).

Wait for required CI and maintainer review. Fix failures on the same branch.
Record handoffs on the issue. If work stops, preserve commits, agree on
ownership and release the assignment. A maintainer should remove a stale
reservation only after verifying there is no outstanding work or open PR.

## Completion

After merge, verify the issue closed and its card reached **Done**. Review
the parent separately against its own criteria. Reopen the task if evidence
is invalidated. The private tracker reconciles linked issues by canonical
GitHub URL. Completed issues use the UTC close date. Cancelled issues are
archived. An open issue with no assignee is **Not started**. Scheduled dates
are independent of actual completion.
