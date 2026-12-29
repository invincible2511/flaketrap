---
title: How scoring works
description: The exact rules flaketrap uses to call a test flaky, broken, healthy or new, and how the flakiness score is computed.
---

flaketrap looks at the last 14 days of each test. Newer results count more: the weight of a result halves every 7 days.

## Evidence

**Mixed commit.** One commit on which the test both failed and passed, in one run or in several. The code was the same, so the test is unreliable. This counts on every branch, pull requests included.

Commits with exactly the same files are the same code. So if a test failed in a pull request and passes after you squash or rebase it, that is a mixed commit too. This works when nothing else was merged in between, because otherwise the files differ. `flaketrap run` and `flaketrap ingest` read this from git (the tree of the commit). They need the `git` command and must run inside the checkout. Without that, flaketrap compares commits by their SHA alone.

A test that checks the commit itself, such as its message, can look flaky because of this: a new message does not change the files. Keep such checks out of the uploaded reports.

**Flip.** The result changed between two runs in a row on a protected branch (`main` and `master`, or what you set with `-protected`). Flips on pull requests do not count, because there a change of result usually comes from a change of code.

## States

The first rule that fits wins:

| State | Rule |
|---|---|
| **INACTIVE** | No runs in the last 14 days. |
| **NEW** | Fewer than 5 runs. |
| **BROKEN** | The last 3 runs on protected branches failed on every attempt. Or, over at least 10 runs there, it failed so often that the lower bound of its failure rate is at least 90%. |
| **FLAKY** | At least 2 mixed commits. Or at least 3 flips over at least 20 runs on protected branches, with a lower bound of the flip rate of at least 5%. |
| **HEALTHY** | None of the above. |

A FLAKY test becomes HEALTHY again after 7 days and 20 runs without new evidence. This stops a test from jumping back and forth.

## Score

The score answers: how sure are we that this test is flaky, and how much? It is the share of commits with evidence, reduced when there are few runs. (It is the lower end of the 95% Wilson confidence interval.) One flake in 3 commits scores lower than 10 flakes in 30.

Lists start with the tests that [broke the most builds](/flaketrap/tasks/costs/). Tests that broke equally many are sorted by the time they cost, and then by score multiplied by the number of failed runs.

## What is left out

- **Infrastructure failures.** When 80% or more of a run fails, with at least 10 tests, the cause is usually not the tests. The run is stored but does not count.
- **Cancelled runs**, when you pass `-cancelled`.
- **Skipped tests.**

## Variants

A test is scored on its own for each variant, such as `linux` and `windows`, or `chromium` and `firefox`. So a test can be FLAKY on one and HEALTHY on the other. Quarantine applies to the test in all variants.

## How fast is it?

- The server scores new uploads every minute, and right away when a report asks for them.
- With retries in the reports, a flaky test can be found after 2 mixed commits, once it has 5 runs.
- Without any retries, flips count only after 20 runs on the main branch. This is why [visible retries](/flaketrap/tasks/retries/) help so much.
