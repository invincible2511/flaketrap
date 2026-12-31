---
title: HTTP API
description: Read flaky tests, runs and quarantine from the flaketrap server, and upload JUnit reports, with a simple JSON API.
---

The API lives under `/api/v1`. Send a [token](/flaketrap/server/tokens/) with every request:

```sh
curl -H "Authorization: Bearer $FLAKETRAP_TOKEN" \
  'https://flaketrap.example.com/api/v1/tests?state=flaky'
```

Before version 1.0 the API may still change. The release notes say when it does.

| Request | Scopes | What it does |
|---|---|---|
| `GET /tests` | read, admin | List tests with their state |
| `GET /tests/{id}` | read, admin | One test with its history |
| `GET /errors` | read, admin | Errors that several flaky tests share |
| `GET /trends` | read, admin | What flaky tests cost on each day |
| `GET /runs` | read, admin | List recent runs |
| `GET /runs/{id}/summary` | ingest, read, admin | Failing tests of one run |
| `GET /quarantine` | ingest, read, admin | List quarantined tests |
| `POST /quarantine` | admin | Quarantine a test |
| `DELETE /quarantine` | admin | Take a test out |
| `POST /uploads` | ingest, admin | Upload reports |

An ingest token sees only its own repository.

## List tests

`GET /api/v1/tests?repo=acme/api&suite=api&state=flaky,broken&limit=100`

All parameters are optional:

| Parameter | Meaning |
|---|---|
| `repo`, `suite` | Only this repository or suite |
| `state` | One or more states, such as `flaky,broken`. All by default. |
| `q` | Words that must all be in the name, the file or a stored error of the test, in any case. At most 10 words and 200 characters. |
| `owner` | Only tests of this owner, such as `@acme/storage`. `none` finds tests without an owner. |
| `quarantined` | `true` or `false` |
| `error` | Only tests that fail with this [shared error](#shared-errors), given by its `id` |
| `sort` | `builds` (default): broke the most builds first. `time`: cost the most time. `score`: highest score. `since`: latest change of state. `name`: by suite and name. |
| `limit`, `offset` | `limit` is 500 by default and 5,000 at most. `offset` skips tests, to read the next page. |

`total` in the answer counts the matches on all pages. A test with several variants counts once for each.

```json
{
  "tests": [
    {
      "test_id": 17,
      "repo": "acme/api",
      "suite": "api",
      "key": "example.com/api/store::TestLock/slow_path",
      "classname": "example.com/api/store",
      "name": "TestLock/slow_path",
      "file": "store/lock_test.go",
      "owner": "@acme/storage",
      "last_failure": "lock_test.go:41: timed out",
      "builds_broken": 3,
      "lost_ms": 604000,
      "state": "FLAKY",
      "score": 0.42,
      "rank": 1.26,
      "runs": 6,
      "red_runs": 3,
      "commits": 3,
      "mixed_commits": 3,
      "flips": 5,
      "last_evidence": "2026-12-23T10:05:00Z",
      "since": "2026-12-23T10:06:00Z"
    }
  ],
  "total": 1
}
```

`builds_broken` and `lost_ms` are [what the test cost](/flaketrap/tasks/costs/) in the last 14 days. `"lost_estimated": true` means that a part of the time is an estimate. A test in quarantine also has `quarantine` with the mode, such as `"mute-known"`.

## One test

`GET /api/v1/tests/17` returns the test with `statuses` (one per variant), `history` (up to 200 results), `samples` (recent failure messages, with `error_id` and `other_tests_with_error` if other tests share the error) and `quarantine`, if it is quarantined.

If the test failed recently and flaketrap knows its test runner, `reproduce` has the [commands that make it fail again](/flaketrap/tasks/reproduce/):

```json
{
  "sha": "0123456789abcdef0123456789abcdef01234567",
  "checkout": "git fetch origin 0123456789abcdef0123456789abcdef01234567 && git switch --detach 0123456789abcdef0123456789abcdef01234567",
  "failed_attempts": 10,
  "attempts": 100,
  "runs": 29,
  "certainty_percent": 95,
  "commands": [
    { "runner": "go", "command": "go test -failfast -count=29 -run '^TestLock$' example.com/api/store" }
  ]
}
```

AI assistants do not need this API: they can use the [MCP server](/flaketrap/tasks/ai-assistants/).

## Shared errors

`GET /api/v1/errors?repo=acme/api&suite=api&limit=100` returns the [errors that several flaky tests share](/flaketrap/tasks/shared-errors/), those of the most tests first. All parameters are optional; `limit` is at most 500.

```json
{
  "errors": [
    {
      "id": "58b3c9b778a664ea",
      "title": "dial tcp 10.0.0.5:5432: connect: connection refused",
      "message": "store_test.go:41: dial tcp 10.0.0.5:5432: connect: connection refused",
      "tests": 12,
      "last_seen": "2026-12-30T10:05:00Z",
      "examples": [
        { "test_id": 17, "suite": "api", "key": "example.com/api/store::TestLock" }
      ]
    }
  ]
}
```

`message` is the newest failure, and `examples` has up to three tests. `GET /api/v1/tests?error=58b3c9b778a664ea` lists them all.

## Trends

`GET /api/v1/trends?repo=acme/api&suite=api&days=30` returns [what flaky tests cost](/flaketrap/tasks/costs/) on each day (UTC), oldest first. All parameters are optional. `days` includes today and can be 1 to 366.

```json
{
  "days": [
    {
      "date": "2026-12-29",
      "flaky_tests": 7,
      "builds": 58,
      "builds_broken": 4,
      "lost_ms": 2250000
    }
  ]
}
```

`flaky_tests` is the number of FLAKY tests at the end of the day, or `null` if nobody counted them. `"lost_estimated": true` means that a part of the time is an estimate. Days without data are left out.

## Runs

`GET /api/v1/runs?repo=acme/api&suite=api&limit=50` lists the newest runs first, at most 500.

`GET /api/v1/runs/42/summary` returns the `run` and its `tests` that failed at least one attempt. `"pending": true` means that the run is not scored yet; ask again in a few seconds.

`GET /api/v1/setup?repo=acme/api` returns the version and time of the server, the scope of your token, and for each suite how many uploads of the last 14 days have a commit or come from a protected branch. [`flaketrap doctor`](/flaketrap/help/troubleshooting/) explains these numbers.

`GET /api/v1/ci-runs?repo=acme/api` lists the `run_id`, `attempt` and `job` of everything that CI sent for a repository. [`flaketrap import`](/flaketrap/start/import/) uses it to leave out what the server already has. An ingest token may ask about its own repository.

## Quarantine

`GET /api/v1/quarantine?repo=acme/api&suite=api` lists the entries. Add `format=yaml` for the committed file, or a [skip format](/flaketrap/tasks/skip-tests/) such as `format=pytest`.

```sh
curl -X POST -H "Authorization: Bearer $FLAKETRAP_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"repo":"acme/api","suite":"api","key":"example.com/api/store::TestLock","mode":"mute-known","reason":"lock race","owner":"@storage","expires_at":"2027-01-31T00:00:00Z"}' \
  https://flaketrap.example.com/api/v1/quarantine
```

Only `suite` and `key` are required. The [mode](/flaketrap/tasks/quarantine/#modes) is `mute-known` unless you set it. Without `expires_at` the entry does not expire. To take a test out:

```sh
curl -X DELETE -G -H "Authorization: Bearer $FLAKETRAP_TOKEN" \
  --data-urlencode 'repo=acme/api' --data-urlencode 'suite=api' \
  --data-urlencode 'key=example.com/api/store::TestLock' \
  https://flaketrap.example.com/api/v1/quarantine
```

Both answer 204 when they worked.

## Upload

Use `flaketrap ingest` if you can. Otherwise send `multipart/form-data` with one `meta` field and one or more `report` files, plain or compressed with gzip:

```sh
curl -H "Authorization: Bearer $FLAKETRAP_TOKEN" \
  -F 'meta={"repo":"acme/api","suite":"api","sha":"c0ffee1","branch":"main","run_id":"5012"}' \
  -F 'report=@reports/unit.xml' \
  https://flaketrap.example.com/api/v1/uploads
```

If you ran the failed tests again, send those reports as `rerun-1`, the ones of a second rerun as `rerun-2`, up to `rerun-10`. A test that failed before and passes then is stored as passed on retry, and a new failure counts as a failure.

To send [the owners](/flaketrap/tasks/owners/) of tests, add one field `owners` with JSON, plain or compressed with gzip, such as `{"example.com/api/store::TestLock": "@acme/storage"}`. An empty text means that a test has no owner. Tests that you leave out keep the owner they had.

`suite` is required. `meta` can also have `tree` (the output of `git rev-parse --verify --quiet "$SHA^{tree}"`, so that commits with the same files [are compared](/flaketrap/reference/how-scoring-works/#evidence)), `variant`, `pr`, `job`, `attempt`, `started_at`, `commit_time`, `cancelled` and `duration_ms` (how long the tests took). The answer is 202:

```json
{ "run_id": 42, "duplicate": false, "files": 1, "total": 128, "failed": 1 }
```

Sending the same upload twice changes nothing; the second answer has `"duplicate": true`.

## Errors

Errors are JSON, such as `{"error": "run not found"}`.

| Status | Meaning |
|---|---|
| 400 | Something in the request is wrong. The message says what. |
| 401 | The token is missing, wrong or revoked. |
| 403 | The token may not do this. |
| 404 | Not found, or in a repository this token cannot see. |
| 413 | The upload is too large. |
| 415 | An upload must be `multipart/form-data`. |
| 429 | Too many requests. Wait and try again. |
| 503 | The server is busy. Wait for `Retry-After` seconds and try again. |
