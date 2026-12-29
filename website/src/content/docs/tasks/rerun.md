---
title: Rerun only the failed tests
description: Let flaketrap run failed tests again in the same CI job. A flaky test no longer breaks the build, and is still recorded as flaky.
sidebar:
  label: Rerun failed tests
---

flaketrap can run just the failed tests again, in the same job. If each of them passes, the build passes. Unlike most retries this hides nothing: the first failure is stored too, so the test counts as flaky.

Reruns are off until you give flaketrap a command for them:

```sh
flaketrap run -suite api -junit 'reports/*.xml' -ingest \
  -rerun 'pytest --junitxml=reports/unit.xml "$@"' -rerun-format pytest \
  -- pytest --junitxml=reports/unit.xml
```

flaketrap puts the failed tests in place of `"$@"`, in the form that `-rerun-format` names. Keep the double quotes, and write the report to a place that `-junit` matches. It may be the same file as before.

## The command for your test runner

| Runner | `-rerun-format` | `-rerun` |
|---|---|---|
| Go | `go` | `gotestsum --junitfile reports/unit.xml -- "$@"` |
| pytest | `pytest` | `pytest --junitxml=reports/unit.xml "$@"` |
| Jest | `jest` | `npx jest --ci --reporters=jest-junit "$@"` |
| Vitest | `vitest` | `npx vitest run --reporter=junit --outputFile=reports/unit.xml "$@"` |
| Playwright | `playwright` | `npx playwright test "$@"` |
| Cypress | `cypress` | `npx cypress run "$@"` |
| Maven | `surefire` | `mvn -B test "$@"` |
| Gradle | `gradle` | `./gradlew test "$@"` |
| RSpec | `rspec` | `bundle exec rspec --format RspecJunitFormatter --out reports/unit.xml "$@"` |
| .NET | `dotnet` | `dotnet test --logger "junit;LogFilePath=$PWD/reports/unit.xml" "$@"` |

Leave out the names of test files and folders, or the runner may run all of them again. Extra options such as `-race` belong in both commands.

Some runners cannot select every single test. flaketrap then runs a little more, such as the whole Go test around a subtest, a Java class whose tests have display names, or a Cypress file. Only the tests that failed before count.

## In GitHub Actions

```yaml
        with:
          command: pytest --junitxml=reports/unit.xml
          rerun-command: pytest --junitxml=reports/unit.xml "$@"
          rerun-format: pytest
```

## When the build stays red

- A test fails again. `-rerun-attempts 2` gives it a second chance; the default is one.
- More than 20 tests failed. That is rarely flakiness, so nothing runs again. Change the number with `-rerun-limit`.
- A test does not show up as passed in the new report, for example because it was skipped or its name changes on each run.
- The rerun command itself fails, or writes no report.
- Something failed that is not a test, such as a package that does not build.

[Quarantined](/flaketrap/tasks/quarantine/) failures that are muted anyway do not run again.

## Before you turn it on

**Run all tests the first time.** If your runner stops at the first failure, the rest never run, and a rerun would turn the build green without them. Do not use `pytest -x`, `jest --bail`, `go test -failfast` or the like. For builds with several modules, use `mvn --fail-at-end` and `gradle --continue`. The same goes for quarantine.

**Leave coverage limits out of the rerun command.** A few tests alone never reach them.

**Do not stop looking.** A rerun keeps people unblocked, but it can also let through a real bug that shows up only sometimes. The pull request report lists every test that passed on retry, and `flaketrap report` shows which ones do it often.

With several Maven or Gradle modules, those without a selected test may fail with "no tests found". Set `-Dsurefire.failIfNoSpecifiedTests=false` for Maven, or `filter.isFailOnNoMatchingTests = false` in the Gradle test task.
