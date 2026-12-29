---
title: What is flaketrap?
description: What a flaky test is, how flaketrap detects one from JUnit XML, and how quarantine keeps your build green without hiding real bugs.
---

flaketrap finds **flaky tests**: tests that pass and fail on the same code. It works from the JUnit XML reports your tests already write, so there is nothing to install in your code base.

## How it works

1. **Your tests run as usual** and write a JUnit XML report.
2. **flaketrap stores the results** in a database that you run, with the commit, branch and CI run they came from.
3. **It gives each test a state** based on the last 14 days.
4. **You quarantine flaky tests**, by hand or automatically. Their failures stop breaking the build, but they still run.

## Test states

| State | Meaning |
|---|---|
| **FLAKY** | It both failed and passed on the same commit, and that happened on at least 2 commits. Or it keeps flipping between pass and fail on your main branch. |
| **BROKEN** | It fails every time. This is a real bug, so the server never mutes it, even when it is quarantined. |
| **HEALTHY** | No recent sign of flakiness. |
| **NEW** | Fewer than 5 runs, so it is too early to say. |
| **INACTIVE** | No runs in the last 14 days. It was deleted, renamed or skipped. |

The exact rules are in [How scoring works](/flaketrap/reference/how-scoring-works/).

## What is in the box

- **A command-line tool**, `flaketrap`, that wraps your test command, uploads reports and prints results.
- **A server**, which is the same program started with `flaketrap serve`. It has a web UI, an API and a SQLite database in one file.
- **A GitHub Action** that does all of this for you and comments on pull requests.

You can also [use it without a server](/flaketrap/start/without-a-server/).

## What it does not do

flaketrap does not replace your test runner, measure coverage, or explain why a test is flaky. It tells you which tests are flaky, shows the evidence, and keeps them from blocking your team.
