---
title: See what flaky tests cost
description: flaketrap counts the builds that failed only because of flaky tests and the time they cost, for each test, so you know which one to fix first.
sidebar:
  label: Cost of flaky tests
---

Which flaky test should you fix first? The one that costs the most. For each test, flaketrap shows two numbers for the last 14 days:

- **Builds broken:** builds that failed although the change was not to blame.
- **Time lost:** the time of failed attempts and of runs that had to be repeated.

The list in the web UI, `flaketrap report` and the [API](/flaketrap/reference/api/) starts with the tests that broke the most builds. Above the list, the web UI shows the sum for all tests or for one suite.

There is nothing to set up. The server must be version 0.0.5 or newer. After the upgrade it works out the numbers for the last 14 days from the results it already has. For that time, no failure of a test that was ever in quarantine counts as a broken build.

## When a build counts as broken

A build is one attempt of a CI run, with all its suites. It counts when at least one test failed and none of the failures can come from the change. That is the case when:

- **the failure is flaky:** the test also passed on the same code, or it failed with an error that is [known as flaky](/flaketrap/tasks/quarantine/), or
- **the test was broken before:** it is BROKEN and had already failed on a protected branch, with an earlier commit.

If one other test failed for a reason that may be real, the build does not count. The change was perhaps to blame, and flaketrap does not guess. The same goes for later attempts, as long as that test has not passed.

These do not count either:

- Failures that [quarantine](/flaketrap/tasks/quarantine/) mutes. They no longer break the build.
- Tests that passed on a retry or [when run again](/flaketrap/tasks/rerun/). They cost time, but no build.
- Builds with a cancelled run, or with a run in which nearly everything failed.

If a build breaks because of three flaky tests, it counts for each of them, but only once in the sum.

flaketrap sees only test reports. A build that also failed for another reason, such as a compile error or a linter, still counts here. And an attempt that failed counts even if the CI service tries again by itself and passes.

## How the time is counted

| What | Time |
|---|---|
| A flaky test failed an attempt | The time of the failed attempts, from the report |
| Somebody ran the CI job again because of it | The time of the whole repeated run, shared by the tests that caused it |

`flaketrap run` measures how long your test command takes. With `flaketrap ingest`, flaketrap only has the report, so it adds up the times of the tests. That is an estimate, marked with `~`: it is too high when tests run in parallel, and it leaves out the setup.

A repeated run is recognised by the attempt number of the CI run, which GitHub Actions, Buildkite and GitLab 19.3 or newer provide. On other CI services, pass both `-run-id` and `-attempt`. Without an attempt number, only failed attempts are counted. Without a run ID, all uploads of one commit count as one build.

If a Go test has subtests, only the time of the subtests counts, because the time of the test includes it.

The time that people wait or look into a failure is not included, so the real cost is higher.
