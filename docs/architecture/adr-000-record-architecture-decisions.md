<!--
SPDX-FileCopyrightText: 2026 k0s authors
SPDX-License-Identifier: CC-BY-SA-4.0
-->

# ADR 0: Record Architecture Decisions

## Status

Proposed

## Context

Decisions about the configuration API, bundled components, and upgrades can
affect k0s for a long time. When the reasoning is spread across issues, pull
requests, and meeting notes, it can be hard to see why k0s works the way it
does.

## Decision

k0s records significant technical decisions as Architecture Decision Records
(ADRs) in `docs/architecture/`, following the process below. An ADR is a short
Markdown document that states the context, the decision, the alternatives
considered, and the consequences.

### When an ADR is needed

Write an ADR when a change has lasting effects on how users run or upgrade k0s
or what maintainers need to support. Examples include changing how existing
`ClusterConfig` files migrate, replacing the default network provider, removing
a supported CLI flag, or changing how k0s stores cluster data or grants access.

Adding an optional setting that preserves defaults and compatibility usually
goes through normal pull request review. The same applies to routine fixes and
component updates. If a fix or update changes what users can rely on, such as
whether k0s can read data written by an earlier release, write an ADR. If the
scope is unclear, ask the maintainers in the issue or pull request.

### Process

1. **Seek early feedback.** You can open an issue or raise the change in a
   community channel before writing the ADR.
2. **Open a pull request.** Anyone can open a draft. Use the
   [template](#template) to add `docs/architecture/adr-NNN-short-title.md` with
   status `Proposed`. Use the next free number, prefix the pull request title
   with `ADR NNN:`, and add the `adr` label, which the stale bot skips. If two
   proposals use the same number, renumber the second one before it merges.
3. **Get a sponsor.** A maintainer of the k0s subproject volunteers as sponsor
   and requests review when the proposal is ready. A maintainer can sponsor
   their own proposal. If the proposal has no sponsor, including when one steps
   away, maintainers raise it at a k0s community meeting to find a sponsor or
   explain what the proposal needs before review.
4. **Review the proposal.** Discuss it in the pull request and summarize any
   feedback from calls or other channels there. Invite feedback from affected
   users and contributors. At least seven calendar days must pass after the
   sponsor requests review. If a revision changes the decision, its scope, or
   a trade-off that reviewers considered, the sponsor requests fresh approvals
   and restarts the review period.
5. **Decide.** Accept the ADR once the review period ends, at least two current
   k0s subproject maintainers other than the author have approved the decision,
   and all substantive objections from k0s maintainers are resolved. The sponsor
   can count as one of the two approvers if someone else authored the proposal.
   If maintainers cannot resolve an objection, follow the
   [k0s conflict resolution process][conflict resolution]. When maintainers
   accept the ADR, the sponsor records the decision in the pull request, sets
   the status to `Accepted`, and merges it through the
   [usual pull request workflow][github workflow].
6. **Record other outcomes.** If maintainers reject or defer the proposal, the
   sponsor records the outcome and the reason in the pull request. For a
   deferral, state what would prompt another review. If future contributors are
   likely to need the rationale, merge the ADR with status `Rejected` or
   `Deferred`. Otherwise, close the pull request with the written outcome.

[conflict resolution]: https://github.com/k0sproject/community/blob/866c54bb555e7649f881c010786edc2bb7c73404/GOVERNANCE.md#conflict-resolutions
[github workflow]: ../contributors/github_workflow.md

### Statuses

| Status | Meaning |
| --- | --- |
| `Proposed` | Awaiting a maintainer decision. |
| `Accepted` | Maintainers approved the decision. |
| `Rejected` | Maintainers declined the proposal and recorded why. |
| `Deferred` | Maintainers recorded what would bring the proposal back for review. |
| `Superseded by ADR NNN` | Replaced by a later ADR. |

### After acceptance

- Implementation PRs link to the ADR. When the change ships, the ADR's
  `Implementation` section lists the PRs and the first k0s release that
  contains it.
- Clarifications and corrections to an accepted ADR go through a normal pull
  request. A change to the decision itself needs a new ADR that supersedes the
  old one; the old ADR's status is updated to `Superseded by ADR NNN`.
- If implementation shows that an accepted decision does not work, the ADR is
  updated with the reason and moved to `Rejected` or superseded.

### Template

```markdown
# ADR NNN: Title

## Status

Proposed | Accepted | Rejected | Deferred | Superseded by ADR NNN

## Context

What problem are we solving, and why now? What constraints apply?

## Decision

What we will do, in a few sentences.

## Solution

How it works: API and configuration changes, examples, upgrade and
compatibility behavior. Keep it as short as the decision allows.

## Alternatives Considered

Other options and why they were not chosen, one short paragraph each.

## Consequences

What changes for users, contributors and maintainers, good and bad.

## Implementation

PRs and the first k0s release that contains the change. Filled in after
acceptance.
```

## Alternatives Considered

- **Record decisions in issues and pull requests.** This uses the existing
  workflow, but readers have to piece together the reasoning from each thread.
- **Use a full enhancement proposal process.** A dedicated repository, stages,
  and milestones would add steps to proposing and reviewing a change.
- **Record decisions in GitHub Discussions.** The records would live outside
  the repository and its review workflow.

## Consequences

- Contributors spend time writing down the design before implementation.
- Users and contributors can find past decisions and the reasons for them in
  the documentation.
- Anyone can propose a design change and follow the decision in the pull
  request.

## Implementation

This proposal uses the review process described above.
