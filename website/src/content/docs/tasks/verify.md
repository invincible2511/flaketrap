---
title: Check that a flaky test is fixed
description: Run one test many times with flaketrap verify, see how often it fails, and know how sure you can be that the fix works.
sidebar:
  label: Check a fix
---

First [make the test fail on your machine](/flaketrap/tasks/reproduce/). Then fix it.

One green run says little about a flaky test. `flaketrap verify` runs it many times and counts:

```sh
flaketrap verify -test 'example.com/api/store::TestLock' -format go \
  -junit 'reports/*.xml' -- gotestsum --junitfile reports/unit.xml --
```

```text
example.com/api/store::TestLock failed in 3 of 50 runs (6%).

3 x example.com/api/store::TestLock
    lock_test.go:41: timed out waiting for lock
```

Copy the key from a pull request report, from `flaketrap report` or from the web UI. flaketrap adds the arguments that select the test to the end of your command. It exits 0 only when every run passes.

It needs no server, and it stores and uploads nothing.

## The command for your test runner

| Runner | `-format` | Command |
|---|---|---|
| Go | `go` | `gotestsum --junitfile reports/unit.xml --` |
| pytest | `pytest` | `pytest --junitxml=reports/unit.xml` |
| Jest | `jest` | `npx jest --ci --reporters=jest-junit` |
| Vitest | `vitest` | `npx vitest run --reporter=junit --outputFile=reports/unit.xml` |
| Playwright | `playwright` | `npx playwright test` |
| Cypress | `cypress` | `npx cypress run` |
| Maven | `surefire` | `mvn -B test` |
| Gradle | `gradle` | `./gradlew test` |
| RSpec | `rspec` | `bundle exec rspec --format RspecJunitFormatter --out reports/unit.xml` |
| .NET | `dotnet` | `dotnet test --logger "junit;LogFilePath=$PWD/reports/{assembly}.xml;MethodFormat=Class"` |

The Go command ends in `--`, because gotestsum passes on what comes after it.

## How many runs are enough?

That depends on how often the test failed before. Its page in the web UI shows the recent results.

| The test failed about | Runs needed to be 95% sure |
|---|---|
| 1 time in 5 | 14 |
| 1 time in 10 | 29 |
| 1 time in 20 | 59 |
| 1 time in 100 | 299 |

The default is 50. Set another number with `-times`, and stop at the first failure with `-fail-fast`.

**Try it on the old code first.** If the test does not fail there either, it needs something that your machine or this command does not provide, and passing after the fix proves nothing.

## When the test fails only together with others

Some tests are flaky because of the tests around them: shared data, order, or a busy machine. Alone they always pass. Leave out `-test` and `-format`, and let the command run the whole package or file:

```sh
flaketrap verify -times 20 -junit 'reports/*.xml' -- \
  gotestsum --junitfile reports/unit.xml -- -count=1 -shuffle=on ./store/...
```

Then every test in the reports counts. Make sure that the runner does not answer from its cache: `-count=1` for Go, `--rerun` for Gradle.

## After the fix

Take the test [out of quarantine](/flaketrap/tasks/quarantine/), so that its failures count again.
