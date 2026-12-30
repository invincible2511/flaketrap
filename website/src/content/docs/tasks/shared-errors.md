---
title: Fix one error, help many tests
description: See which flaky tests fail with the same error, such as a timeout or a refused connection, and fix the shared cause once instead of test by test.
sidebar:
  label: Shared errors
---

Flaky tests often have a cause in common: a slow test database, a port that is already in use, a queue that nobody empties. The page **Errors** of the web UI shows these groups, the one with the most tests first:

```text
12 tests: dial tcp 10.0.0.5:5432: connect: connection refused
 4 tests: timed out waiting for the payment queue
```

Click a number to see the tests. There you can filter further, for example by [owner](/flaketrap/tasks/owners/). The page of a single test also tells how many other tests failed with the same error.

There is nothing to set up. After an update from an older version, the groups appear once the server has looked at the stored errors, usually within minutes.

## When are two errors the same?

- The messages must be equal. Numbers, times, IDs, directories and stack traces do not count.
- Problems of the environment, such as timeouts, lost connections, locks, or no memory left, are the same wherever they happen.
- Other errors must also happen in the same function or line, if the report says where.
- Errors that say too little are left out. `expected 3, got 4` can be a hundred different problems, and so can `Cannot read properties of undefined` if the report does not say where.

When in doubt, flaketrap shows two groups instead of one, or none.

## Which failures count?

Only failures of FLAKY and BROKEN tests that [the change was not to blame for](/flaketrap/tasks/costs/). If a mistake in a pull request breaks 50 tests, that is not a shared error.

flaketrap stores the last five errors of each test, so a test that fails in many ways can be missing from a group.

## API

`GET /api/v1/errors` returns the groups, and `GET /api/v1/tests?error=ID` the tests of one. See the [API](/flaketrap/reference/api/#shared-errors).
