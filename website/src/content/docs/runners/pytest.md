---
title: Find and quarantine flaky tests in pytest
description: Detect flaky pytest tests from the built-in JUnit XML report, quarantine them, and see why pytest-rerunfailures hides flakes.
sidebar:
  label: pytest
---

pytest writes JUnit XML out of the box:

```sh
flaketrap run -suite api -junit 'reports/*.xml' -ingest -- \
  pytest --junitxml=reports/unit.xml
```

## pytest-rerunfailures hides flakes

With `--reruns`, a test that fails and then passes looks like a plain pass in the report. flaketrap cannot see that it was flaky.

To find flaky tests, let flaketrap [run the failed tests again](/flaketrap/tasks/rerun/) instead, or retry the CI job. Either way it sees both results. See [Make retries visible](/flaketrap/tasks/retries/).

## Get file names for annotations

The default report format has no file names. Turn on the older format if you want failing tests annotated in the pull request diff:

```ini
# pytest.ini
[pytest]
junit_family = xunit1
```

## Test names

```text
tests.test_sample.TestMath::test_add[1-2]
```

Give parametrised tests stable ids. An id made from a timestamp or an object address changes on each run, and each new name looks like a new test.

## Skip a quarantined test

```sh
flaketrap quarantine export -suite api -format pytest
```

```text
--deselect 'tests/test_sample.py::test_flaky_once'
```

To pass this on to pytest:

```sh
flaketrap quarantine export -suite api -format pytest | xargs pytest --junitxml=reports/unit.xml
```

Tests are exported only when they are quarantined with `-mode skip`. See [Skip tests](/flaketrap/tasks/skip-tests/).
