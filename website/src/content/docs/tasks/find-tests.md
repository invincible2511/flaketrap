---
title: Find a flaky test
description: Search flaky tests by name, file or error message, and filter them by repository, suite, owner, state and quarantine in the flaketrap web UI or API.
sidebar:
  label: Find tests
---

The start page of the web UI lists the tests that are FLAKY or BROKEN. The ones that broke the most builds come first. The fields above the list narrow it down.

## Search

Type a part of the test name, the file or the error message. Upper and lower case make no difference. With several words, all of them must match, but not in the same place: `refused checkout` finds the checkout tests that failed with "connection refused".

flaketrap searches the last five errors of each test. The list shows only the newest one, so it can differ from the one you searched for. The page of the test has all five.

The list starts with FLAKY and BROKEN tests, also when you search. Choose the state **all** to find healthy tests too.

## Filter and sort

| Field | What it does |
|---|---|
| Repository, Suite | Only tests from there. The repository is only shown if the server has more than one. |
| State | See [what the states mean](/flaketrap/reference/how-scoring-works/). The numbers above the fields count the matches in each state. Click one to see them. |
| Owner | One [owner](/flaketrap/tasks/owners/), such as `@acme/storage`. Write `none` for tests without an owner. Clicking an owner in the list does the same. |
| Quarantine | Only tests that are [in quarantine](/flaketrap/tasks/quarantine/), or only the others. |
| Sort by | [Builds broken or time lost](/flaketrap/tasks/costs/), score, last change of state, or name. |

The address of the page contains the filter, so you can bookmark it or send it to your team. For example, `/?owner=@acme/storage&sort=time` is what one team should fix first.

To see which tests fail with the same error, open [Errors](/flaketrap/tasks/shared-errors/).

The [API](/flaketrap/reference/api/#list-tests) has the same filters.
