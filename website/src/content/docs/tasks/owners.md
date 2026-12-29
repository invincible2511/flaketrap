---
title: Show who owns a flaky test
description: flaketrap reads your CODEOWNERS file and shows the owner of each flaky test in the web UI, pull requests, Slack and the API.
sidebar:
  label: Test owners
---

A flaky test gets fixed sooner when it is clear whose it is. If your repository has a `CODEOWNERS` file, there is nothing to set up: flaketrap shows the owner of a test in the web UI, in pull request comments, in [Slack and webhook messages](/flaketrap/tasks/notifications/) and in the [API](/flaketrap/reference/api/).

## What it needs

- The server and the command must be version 0.0.5 or newer.
- `flaketrap run` or `flaketrap ingest` must run inside the checkout, with the `git` command installed. A later job that only downloads the reports has no `CODEOWNERS` file to read.

The command sends the owners of the tests that failed. A test gets its owner the next time it fails, and the same goes for a change in `CODEOWNERS`. The server itself needs no access to your repository.

## Where the file can be

| Host | Places, first match wins |
|---|---|
| GitHub | `.github/CODEOWNERS`, `CODEOWNERS`, `docs/CODEOWNERS` |
| GitLab | `CODEOWNERS`, `docs/CODEOWNERS`, `.gitlab/CODEOWNERS` |

The rules are those of the host. On GitLab, a test can have owners from several sections, and flaketrap shows them all.

## How the file of a test is found

Some reports name the file of each test. For the others, flaketrap looks for it in your repository:

| Runner | Found by |
|---|---|
| Cypress, RSpec | The file in the report |
| Jest | The file in the report, with [`addFileAttribute`](/flaketrap/runners/jest/) set to `"true"` |
| Playwright, Vitest | The path in the report |
| pytest | The module, such as `tests.test_orders` |
| Go | The package and the name of the test function |
| Maven, Gradle | The class and its package |
| .NET | The class. The file must have the same name, such as `OrderTests.cs` |

If several files fit and they have different owners, the owner stays empty. flaketrap does not guess.

## Set the owner yourself

Give an owner when you [quarantine a test](/flaketrap/tasks/quarantine/), in the web UI or with `-owner`. It goes before the one from `CODEOWNERS` as long as the test is in quarantine.

## The owner is missing

1. **Has the test failed since you updated flaketrap?** Only then is the owner sent.
2. **Does `CODEOWNERS` cover the file?** The last line that matches decides. A line without an owner means that nobody owns the file.
3. **Can the file be found?** See the table above.
4. **Does the command run inside the checkout?** Run `git ls-files` in the same step; it must list your tests.
