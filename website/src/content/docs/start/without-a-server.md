---
title: Find flaky tests without a server
description: Score a folder of JUnit XML reports from past CI runs with one command, or keep the history in a local file. No server needed.
sidebar:
  label: Without a server
---

You can try flaketrap on reports you already have, before you run anything. If they are in GitHub Actions, [one command imports them](/flaketrap/start/import/).

## Score a folder of old reports

Download the JUnit reports of several CI runs into one folder, with one subfolder per run. Add a small file to each that says which commit it tested:

```text
artifacts/
  run-1/unit.xml
  run-1/flaketrap-run.json
  run-2/unit.xml
  run-2/flaketrap-run.json
  ...
```

```json
{ "sha": "c0ffee1", "branch": "main", "time": "2026-12-21T10:00:00Z" }
```

**The commit matters most.** The best evidence for a flaky test is a commit that both failed and passed, so include reruns of the same commit. Without this file each run counts as its own commit on a protected branch, and a test is found only after at least 20 runs. `pr` and `variant` are also accepted.

Then run:

```sh
flaketrap analyze artifacts/
```

```text
STATE  SCORE  RUNS  RED  MIXED  FLIPS  SUITE    VARIANT  TEST                             LAST FAILURE
FLAKY  0.44   6     3    3      5      default  -        example.com/api/store::TestLock  lock_test.go:41: timed out waiting for lock
```

This example has six runs of three commits; the test failed once and passed once on each. `RED` is the number of failed runs, `MIXED` the commits that both failed and passed, and `FLIPS` the changes between pass and fail.

## Keep the history in a local file

```sh
flaketrap ingest -db flaketrap.db -suite api \
  -sha "$(git rev-parse HEAD)" -branch "$(git branch --show-current)" 'reports/*.xml'
flaketrap report -db flaketrap.db
```

`ingest` adds one run to the file and `report` lists the FLAKY and BROKEN tests, with [the builds they broke and the time they cost](/flaketrap/tasks/costs/). Storing the same run twice changes nothing. In GitHub Actions, GitLab CI, Buildkite and CircleCI the commit and branch are found automatically.

## Mute known flaky tests with a committed file

`flaketrap run` can also work from a file in your repository. The test must already be in the local history, so `ingest` a report that contains it first:

```sh
flaketrap quarantine add -suite api -key 'example.com/api/store::TestLock' -reason 'lock race' -owner @storage
flaketrap quarantine export -suite api -o .flaketrap/quarantine.yaml
```

Commit that file. From then on, this command exits 0 when only quarantined tests failed:

```sh
flaketrap run -suite api -junit 'reports/*.xml' -- make test
```

```text
flaketrap: all 1 failing tests are quarantined (.flaketrap/quarantine.yaml); exiting 0 instead of 1
  muted example.com/api/store::TestLock
```

A [server](/flaketrap/start/quick-start/) adds automatic detection across every branch, a web UI, notifications and pull request reports.
