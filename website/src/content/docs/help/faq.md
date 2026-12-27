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

No. Your test runner or your CI does that. flaketrap uses the results of [retries](/flaketrap/tasks/retries/) as evidence.

## Can quarantine hide a real bug?

It is built to avoid that. A test that fails every time is BROKEN and is never muted. Build errors and crashes are never muted. Entries expire after 28 days. What remains is a test that is flaky **because of** a real bug, such as a race condition. That is why every entry can have an owner, and why quarantine should be short.

## Do I need a server?

No. You can [score a folder of reports](/flaketrap/start/without-a-server/) or keep the history in a local file. A server gives you detection across all branches, a web UI and notifications.

## How big can it get?

The design target for one SQLite server is about 1 million test results a day, for example 5,000 tests in 200 runs. Support for PostgreSQL and several servers is planned for v0.0.3.

## Can it choose which tests to run?

No. It does not do test selection.

## Is it ready for production?

It is young: version 0.0.x means that commands, the API and the database may still change between releases. If the server is down, your builds go on, using the quarantine file in your repository.

## How do I get rid of it?

Remove `flaketrap run ... --` from your test command. Your tests do not depend on it.
