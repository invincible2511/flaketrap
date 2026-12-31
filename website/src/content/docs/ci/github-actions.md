---
title: Detect flaky tests in GitHub Actions
description: Add flaketrap to a GitHub Actions workflow to detect flaky tests, mute quarantined ones and get a report on every pull request.
sidebar:
  label: GitHub Actions
---

The flaketrap action runs your test command, uploads the results, and keeps a report in a comment on the pull request.

## Before you start

- A [flaketrap server](/flaketrap/start/quick-start/) that GitHub's runners can reach.
- An ingest token for the repository, saved as the secret `FLAKETRAP_TOKEN` under **Settings > Secrets and variables > Actions**.

## Let flaketrap change your workflow

```sh
cd your-repository
flaketrap init -server https://flaketrap.example.com
```

`init` finds the steps that run your tests, lets each command write a JUnit report, and puts the action around it. It shows the change first:

```text
.github/workflows/ci.yml
  line 14, job test: go, suite ci

        - uses: actions/checkout@v4
        - name: Test
-         run: go test ./...
+         uses: invincible2511/flaketrap@v0.0.6
+         with:
+           suite: ci
+           junit: reports/*.xml
+           command: |
+             set -e
+             GOBIN="$RUNNER_TEMP" GOTOOLCHAIN=auto GOFLAGS= GOOS= GOARCH= go install gotest.tools/gotestsum@v1.13.0
+             "$RUNNER_TEMP/gotestsum" --junitfile reports/unit.xml -- ./...
+           server-url: https://flaketrap.example.com
+           token: ${{ secrets.FLAKETRAP_TOKEN }}
```

Then it lists what is left for you, such as a package that Jest needs. Run it again with `-write` to change the file.

It knows Go, pytest, Jest, Vitest, Playwright, Cypress, RSpec and .NET, also behind a script in `package.json`. Maven and Gradle do more than run tests, so their step stays as it is, and another step after it [uploads the reports](#upload-reports-from-an-earlier-step).

A step that it cannot change safely stays as it is and you see why, for example one with a pipe, with commands after the tests, or with an option such as `pytest -x` that stops at the first failure. For those, and for `make test`, follow the next section.

## Add the action yourself

```yaml
name: test
on:
  push:
    branches: [main]
  pull_request:

jobs:
  test:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      pull-requests: write   # for the comment
      checks: write          # for the check run
    steps:
      - uses: actions/checkout@v4
      - uses: invincible2511/flaketrap@v0.0.6
        with:
          suite: api
          junit: reports/*.xml
          command: go run gotest.tools/gotestsum@v1.13.0 --junitfile reports/unit.xml ./...
          server-url: https://flaketrap.example.com
          token: ${{ secrets.FLAKETRAP_TOKEN }}
          check-run: true
```

Run it on pushes to `main` as well as on pull requests. Runs on `main` show flaketrap how a test behaves over time.

For better supply-chain safety, pin the action to a commit SHA instead of a tag.

## What you get

- **The step passes** when the tests pass, or when every failing test is quarantined.
- **A pull request comment**, one per suite and variant, that is updated on every push.
- **A summary** on the job page.
- **Annotations** on the failing lines of the diff, with `check-run: true`. See [Pull request reports](/flaketrap/tasks/pull-requests/).

## Upload reports from an earlier step

Leave `command` out to keep your own test step:

```yaml
      - run: npm test
      - uses: invincible2511/flaketrap@v0.0.6
        if: always()
        with:
          suite: web
          junit: reports/*.xml
          server-url: https://flaketrap.example.com
          token: ${{ secrets.FLAKETRAP_TOKEN }}
```

`if: always()` matters: without it, failed runs are never uploaded, and those are the interesting ones. In this mode quarantine cannot turn a failed test step green, because the tests ran before flaketrap.

## Matrix builds

Set `variant` so that each leg is scored and reported on its own:

```yaml
    strategy:
      matrix:
        os: [ubuntu-latest, windows-latest]
    runs-on: ${{ matrix.os }}
    steps:
      - uses: actions/checkout@v4
      - uses: invincible2511/flaketrap@v0.0.6
        with:
          suite: api
          variant: ${{ matrix.os }}
          junit: reports/*.xml
          command: make test
          server-url: https://flaketrap.example.com
          token: ${{ secrets.FLAKETRAP_TOKEN }}
```

## Without a server

Leave `server-url` and `token` out. The action then mutes the tests listed in `.flaketrap/quarantine.yaml` and posts no report. See [how to create that file](/flaketrap/start/without-a-server/).

## Pull requests from forks

GitHub gives these a read-only token and no secrets. The tests still run and the committed quarantine file still works, but there is no upload, comment or check run.

This holds when the action has a `command`. An upload-only step fails without the token, so skip it for forks:

```yaml
        if: always() && github.event.pull_request.head.repo.fork != true
```

## Rerun only the failed tests

With `rerun-command` and `rerun-format` the action runs failed tests again in the same step. See [Rerun only the failed tests](/flaketrap/tasks/rerun/).

## Re-run failed jobs

When you click **Re-run failed jobs**, flaketrap sees a second attempt on the same commit. If a test failed first and passes now, that is evidence of a flake.

Every input is listed in the [action reference](/flaketrap/reference/action/).
