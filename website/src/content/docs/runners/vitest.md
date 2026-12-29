---
title: Find and quarantine flaky tests in Vitest
description: Detect flaky Vitest tests from its built-in JUnit reporter with flaketrap, and quarantine them until they are fixed.
sidebar:
  label: Vitest
---

Vitest has a JUnit reporter built in:

```sh
flaketrap run -suite web -junit 'reports/*.xml' -ingest -- \
  npx vitest run --reporter=default --reporter=junit --outputFile.junit=reports/unit.xml
```

## Retries hide flakes

With `retry` set in the Vitest config, a test that fails and then passes looks like a plain pass in the report. To find flaky tests, let flaketrap [run the failed tests again](/flaketrap/tasks/rerun/) instead, or retry the CI job. Either way it sees both results. See [Make retries visible](/flaketrap/tasks/retries/).

## Test names

A key is the file and the test title, with `describe` blocks joined by ` > `:

```text
tests/math.test.js::math > passes on the second attempt
```

## Skip a quarantined test

```sh
flaketrap quarantine export -suite web -format vitest
```

```text
-t '^(?!math(?: > | )passes on the second attempt$)'
```

To pass this on to Vitest:

```sh
flaketrap quarantine export -suite web -format vitest | xargs npx vitest run
```

Tests are exported only when they are quarantined with `-mode skip`. See [Skip tests](/flaketrap/tasks/skip-tests/).
