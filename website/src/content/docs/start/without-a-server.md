---
title: Find flaky tests without a server
description: Score a folder of JUnit XML reports from past CI runs with one command, or keep the history in a local file. No server needed.
sidebar:
  label: Without a server
---

You can try flaketrap on reports you already have, before you run anything.

## Score a folder of old reports

Download the JUnit reports of several CI runs into one folder, with one subfolder per run:

```text
artifacts/
  run-1/unit.xml
  run-2/unit.xml
  run-3/unit.xml
```

Then run:

```sh
flaketrap analyze artifacts/
```

```text
STATE  SCORE  RUNS  RED  MIXED  FLIPS  SUITE    VARIANT  TEST                             LAST FAILURE
FLAKY  0.42   6     3    3      5      default  -        example.com/api/store::TestLock  lock_test.go:41: timed out waiting for lock
```

`RED` is the number of failed runs, `MIXED` the commits that both failed and passed, and `FLIPS` the changes between pass and fail.

### Tell it which runs share a commit

The best evidence for a flaky test is one commit that both failed and passed. Put a `flaketrap-run.json` file in a run's folder so that flaketrap can see this:

```json
{ "sha": "c0ffee1", "branch": "main", "time": "2026-12-21T10:00:00Z" }
```

`pr` and `variant` are also accepted. Without this file, each run counts as its own commit on a protected branch.

## Keep the history in a local file

```sh
flaketrap ingest -db flaketrap.db -suite api 'reports/*.xml'
flaketrap report -db flaketrap.db
```

`ingest` adds one run to the file and `report` lists the FLAKY and BROKEN tests. Storing the same run twice changes nothing.

## Mute known flaky tests with a committed file

`flaketrap run` can also work from a file in your repository:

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
