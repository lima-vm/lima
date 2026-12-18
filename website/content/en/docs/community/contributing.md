---
title: Contributing
weight: 20
---

## Reporting issues

Bugs and feature requests can be submitted via <https://github.com/lima-vm/lima/issues>.

For asking questions, use [GitHub Discussions](https://github.com/lima-vm/lima/discussions) or [Slack (`#lima`)](https://slack.cncf.io).

Security vulnerabilities must not be reported as public issues; follow the process in <https://github.com/lima-vm/.github/blob/main/SECURITY.md> instead.

## Contributing code

### Getting Involved

We welcome new contributors and we’re glad to have you here, your contributions make Lima better!

- Say hello in our [community channels](https://lima-vm.io/docs/community/#communication-channels), and share how your [organization](https://github.com/lima-vm/lima/discussions/2390) uses Lima.
- See the [roadmap](https://lima-vm.io/docs/community/roadmap/), [issues](https://github.com/lima-vm/lima/issues), and [discussions](https://github.com/lima-vm/lima/discussions) for ongoing and planned work.
- Start with issues labeled [`good first issue`](https://github.com/lima-vm/lima/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22) and ask to be assigned, or ask in the community channels if you're unsure where to start.

### Sending pull requests

Pull requests can be submitted to <https://github.com/lima-vm/lima/pulls>. Please ensure that you are familiar with the below policies before submitting pull requests.

#### Talk first, code later
AI tools make code fast to write, but not to review. To keep review sustainable, Lima follows an "issue first" policy.

Before opening a pull request, please open an issue to explain your idea, and wait for a maintainer to assign it to you. If nobody has assigned it within a week, feel free to open a pull request linked to it.

Pull requests that are not linked to an issue assigned to you may be closed without review.

**Exceptions (issue is not required first):**
- Pull requests from maintainers.
- Very small fixes _(for example typos, or a pull request touching fewer than 2 files with about 10 lines of change.)_
- Simple tool, dependency (for example when Dependabot fails) or template updates.
- Fixing dead links.

If an assignee of an existing issue seems inactive, ask them first; if they don't reply, you may take over.

#### One fix per pull request
Each pull request should fix one thing; do not mix unrelated changes. For large work that needs many changes to test CI or integration, start with a draft pull request, then split it into smaller dependent pull requests.

Please add [tests]({{< ref "/docs/dev/testing" >}}) for non-trivial pull requests, preferring unit tests over integration tests where possible to keep the integration CI fast.

Commits usually need to be squashed into one before merging. Rebase on the latest `master` if GitHub reports merge conflicts. See [Git Tips]({{< ref "/docs/dev/git" >}}) for help with squashing and rebasing.

#### Test your changes before submitting
Please test every code change on a running Lima VM instance; a passing build or unit tests alone are not enough. New contributors, please also include logs or screenshots from the VM instance under a "How I tested this" section of the pull request description, showing that the issue is fixed or the feature works.

💡 **Tip:** When pasting logs directly, use the `/details` command in the pull request description (which inserts a collapsible `<details>` block) under "How I tested this" to keep the description tidy.

Without evidence of testing, we may have to close the pull request without review. This helps keep review time useful and fair for maintainers.

#### Humans are responsible for all content

Please review everything in your pull request carefully, whether you wrote it or an AI tool did. If AI helped write any part of it, run a separate AI review before opening the pull request, and address the findings or explain in the description why you did not.

💡 **Tip:** The review may use the same model or tool, but must start in a fresh session without the implementation conversation. A session that wrote the code tends to defend its own approach; a fresh one is better at spotting flaws.

You are responsible for a clear and accurate description. Avoid long AI-generated descriptions; reviewers want explanations from you directly. Reply to review comments yourself, without relying on AI tools.

#### Legal sign-off (DCO)

AI tools cannot legally sign off code. Only the human submitting the code can add a `Signed-off-by` line. See [Developer Certificate of Origin](#developer-certificate-of-origin-dco) below.
If you use AI-generated code, you must:

- Read and check all generated code before submitting.
- Add your own `Signed-off-by` tag.
- Take full responsibility for the submitted code.

#### Mention AI usage

If you used an AI coding assistant while preparing a change, disclose it with an `Assisted-by:` tag:

- `Assisted-by: LLM` is the standard form; any free-form variant naming the assistant and/or model
  (e.g. `Assisted-by: Claude Opus`) is equally acceptable. The tag is a free-form, self-asserted
  disclosure - it just needs to make visible to reviewers that an LLM helped.
- Put it where it is most visible for the change: in the squashed commit message (the durable place,
  as in the Linux kernel) or in the pull request "AI Usage" section - both are accepted.
- If your assistant added a `Co-Authored-By` trailer, that is also accepted as a disclosure, even
  though an assistant cannot be an author in the legal or copyright sense.
- The exception is `Signed-off-by`: that must always be you. See
  [Developer Certificate of Origin](#developer-certificate-of-origin-dco) above.

(For context, this policy is modeled on the [Linux kernel's AI coding assistants
policy](https://docs.kernel.org/process/coding-assistants.html), without the
optional analysis-tool entries, which do not apply to Lima's Go and shell
tooling.)

#### Enforcement

Maintainers may close pull requests that do not follow these rules.
You can leave a comment in the pull request when you think it was closed inappropriately.

### Licensing

Lima is licensed under the terms of [Apache License, Version 2.0](https://github.com/lima-vm/lima/blob/master/LICENSE).

See also <https://github.com/cncf/foundation/blob/main/policies-guidance/allowed-third-party-license-policy.md> for third-party dependencies.

### Developer Certificate of Origin (DCO)

> Version 1.1
>
> Copyright (C) 2004, 2006 The Linux Foundation and its contributors.
>
> Everyone is permitted to copy and distribute verbatim copies of this
> license document, but changing it is not allowed.
>
>
> Developer's Certificate of Origin 1.1
>
> By making a contribution to this project, I certify that:
>
> (a) The contribution was created in whole or in part by me and I
>     have the right to submit it under the open source license
>     indicated in the file; or
>
> (b) The contribution is based upon previous work that, to the best
>     of my knowledge, is covered under an appropriate open source
>     license and I have the right under that license to submit that
>     work with modifications, whether created in whole or in part
>     by me, under the same open source license (unless I am
>     permitted to submit under a different license), as indicated
>     in the file; or
>
> (c) The contribution was provided directly to me by some other
>     person who certified (a), (b) or (c) and I have not modified
>     it.
>
> (d) I understand and agree that this project and the contribution
>     are public and that a record of the contribution (including all
>     personal information I submit with it, including my sign-off) is
>     maintained indefinitely and may be redistributed consistent with
>     this project or the open source license(s) involved.

Every commit must be signed off with the `Signed-off-by: REAL NAME <email@example.com>` line.

Use the `git commit -s` command to add the Signed-off-by line.

See also <https://github.com/cncf/foundation/blob/main/policies-guidance/dco-guidelines.md>.

### Merging pull requests

[Committers]({{< ref "/docs/community/governance" >}}) can merge pull requests.
[Reviewers]({{< ref "/docs/community/governance" >}}) can approve, but cannot merge, pull requests.

A Committer shouldn't merge their own pull requests without approval by at least one other Maintainer (Committer or Reviewer).

This rule does not apply to trivial pull requests such as fixing typos, CI failures,
and updating image references in templates (e.g., <https://github.com/lima-vm/lima/pull/2318>).
