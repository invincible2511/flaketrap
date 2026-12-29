---
title: Pull request comments and check runs
description: Show flaky and failing tests on GitHub pull requests with a comment, a job summary and annotations in the diff.
---

The [GitHub Action](/flaketrap/ci/github-actions/) reports each run in three places. All of them need a server.

| Report | Turn it on | Permission |
|---|---|---|
| Job summary | always on | none |
| Pull request comment | on by default, `comment: false` turns it off | `pull-requests: write` |
| Check run with annotations | `check-run: true` | `checks: write` |

## The comment

There is one comment per suite and variant, and each push updates it. It lists every test that failed at least once, its [owner](/flaketrap/tasks/owners/), its state, and whether it is quarantined. Owners are not mentioned, so they get no message from GitHub. This is where a reviewer sees that a red test is an old flake and not caused by the change.

## The check run

The check run marks the failing tests in the diff:

- **failure** for a test that is not quarantined,
- **warning** for a quarantined test,
- **notice** for a test that passed on retry.

A test can be marked only when its report names a file that is in your repository. If you get no annotations:

- **Jest:** set `addFileAttribute` to `"true"`. See [Jest](/flaketrap/runners/jest/).
- **pytest:** set `junit_family = xunit1`. See [pytest](/flaketrap/runners/pytest/).

At most 100 tests are marked. The check's summary lists the rest.

:::note
Annotations contain up to 4 KB of each failure message. Everyone who can read the repository can read them.
:::

## Pull requests from forks

GitHub gives these no secrets and a read-only token, so there is no report for them.

## The same report anywhere

```sh
flaketrap report -run 42 -format markdown
```

The number is the run ID that `flaketrap run -ingest` prints. `-run-id-file` writes it to a file for a later step.
