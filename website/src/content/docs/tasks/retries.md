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
| Vitest `retry` | No | Retry the CI job |
| Jest `retryTimes` | No | Retry the CI job |
| pytest-rerunfailures | No | Retry the CI job |
| rspec-retry | No | Retry the CI job |
| Cypress `retries` | No | Retry the CI job |

## Retry the CI job instead

When a job fails, run it again on the same commit and let both attempts upload their results. flaketrap sees one commit that failed and passed.

- **GitHub Actions:** Re-run failed jobs
- **GitLab CI:** `retry: 1` on the job, or the Retry button
- **Buildkite:** `retry.automatic` on the step
- **CircleCI:** Rerun workflow from failed

This works only when the failed attempt also uploads its results. `flaketrap run -ingest` always does.

## Should I turn runner retries off?

For Jest, Vitest, pytest, RSpec and Cypress, yes, if you want to find the flaky tests: their retries hide the problem. Quarantine then does the job that retries did before, keeping the build green, but with a list of what needs fixing.
