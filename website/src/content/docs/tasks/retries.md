---
title: Make retries visible
description: A test that fails and then passes on retry is the best evidence of a flake. See which test runners record retries and what to do about the others.
---

A test that fails and then passes on the same commit is flaky. There is no better evidence. But flaketrap can only use it when the first failure is recorded somewhere, and many runners throw it away.

| Runner | Are retries in the report? | What to do |
|---|---|---|
| Go, gotestsum `--rerun-fails` | Yes | Nothing |
| Maven Surefire `rerunFailingTestsCount` | Yes | Nothing |
| Gradle test-retry plugin | Yes | Nothing |
| Playwright `retries` | Only with a setting | Set `includeRetries: true` |
| Vitest `retry` | No | Let flaketrap rerun, or retry the CI job |
| Jest `retryTimes` | No | Let flaketrap rerun, or retry the CI job |
| pytest-rerunfailures | No | Let flaketrap rerun, or retry the CI job |
| rspec-retry | No | Let flaketrap rerun, or retry the CI job |
| Cypress `retries` | No | Let flaketrap rerun, or retry the CI job |

## Let flaketrap rerun failed tests

With `-rerun`, flaketrap runs only the failed tests again in the same job and records both results. This works for every runner in the table. See [Rerun only the failed tests](/flaketrap/tasks/rerun/).

## Or retry the CI job

When a job fails, run it again on the same commit and let both attempts upload their results. flaketrap sees one commit that failed and passed.

- **GitHub Actions:** Re-run failed jobs
- **GitLab CI:** `retry: 1` on the job, or the Retry button
- **Buildkite:** `retry.automatic` on the step
- **CircleCI:** Rerun workflow from failed

This works only when the failed attempt also uploads its results. `flaketrap run -ingest` always does.

## Should I turn runner retries off?

For Jest, Vitest, pytest, RSpec and Cypress, yes, if you want to find the flaky tests: their retries hide the problem. Reruns by flaketrap and quarantine then do the job that retries did before, keeping the build green, but with a list of what needs fixing.
