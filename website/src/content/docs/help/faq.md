---
title: Frequently asked questions
description: Is flaketrap free, where is my data, does it rerun tests, which languages work, how big can it get, and more.
sidebar:
  label: FAQ
---

## What is a flaky test?

A test that sometimes passes and sometimes fails on the same code. Common causes are timing, test order, shared data and outside services.

## Is flaketrap free?

Yes. It is open source under the Apache 2.0 license. There is no paid version.

## Where does my data go?

Into a file on your own server. flaketrap contacts nobody except the Slack or webhook address that you set.

## Which languages work?

All of them, as long as the test runner can write JUnit XML. See the [list of runners](/flaketrap/runners/other/).

## Does it rerun my tests?

Only if you ask it to. With `-rerun` it [runs the failed tests again](/flaketrap/tasks/rerun/), and a test that passes then still counts as flaky. Retries by your test runner or CI work as [evidence](/flaketrap/tasks/retries/) too.

## Can quarantine hide a real bug?

It is built to avoid that. Only errors a test is [known for](/flaketrap/tasks/quarantine/#known-and-new-errors) are muted, so a new error breaks the build. The server never mutes a test that fails every time (BROKEN), a failed build without a failing test stays failed, and entries expire after 28 days unless you choose otherwise. Four cases remain:

- **A test that is flaky because of a real bug**, such as a race condition. That is why flaketrap shows [who owns a test](/flaketrap/tasks/owners/), and why quarantine should be short.
- **A build error next to quarantined failures.** flaketrap sees only what the reports contain. If one module does not compile and writes no report, while the only failing tests elsewhere are quarantined, the build passes. Compile in a separate step before the tests to rule this out.
- **Tests that never ran.** A quarantined Go test that panics ends the tests after it, and Playwright leaves out tests that depend on a failed one. With [reruns](/flaketrap/tasks/rerun/) turned on, flaketrap runs those tests before it lets the build pass.
- **An old quarantine file.** The committed file knows only which tests were BROKEN and which errors were known when you exported it. Refresh it from time to time.

## Do I need a server?

No. You can [score a folder of reports](/flaketrap/start/without-a-server/) or keep the history in a local file. A server gives you detection across all branches, a web UI and notifications.

## How big can it get?

One server handles 3 million test results a day, for example 5,000 tests in 600 runs. Up to about 1 million a day SQLite is enough; above that use [PostgreSQL](/flaketrap/server/postgres/), which also lets you run several servers. See [what we measured](/flaketrap/server/operate/#how-much-one-server-can-take).

## Can it choose which tests to run?

No. It does not do test selection.

## Is it ready for production?

It is young: version 0.0.x means that commands, the API and the database may still change between releases. If the server is down, tests wrapped with `flaketrap run` go on, using the quarantine file in your repository. A separate `flaketrap ingest` step fails, so let your CI ignore its result.

## How do I get rid of it?

Remove `flaketrap run ... --` from your test command. Your tests do not depend on it.
