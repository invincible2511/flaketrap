---
title: Find flaky JUnit tests with Maven Surefire
description: Detect flaky Java tests from Surefire reports, let Maven rerun failures, and quarantine flaky tests with flaketrap.
sidebar:
  label: Maven Surefire
---

Surefire writes JUnit XML by default, so there is nothing to configure:

```sh
flaketrap run -suite unit -junit 'target/surefire-reports/TEST-*.xml' -ingest -- mvn -B test
```

For a multi-module build use `-junit '**/target/surefire-reports/TEST-*.xml'`. For Failsafe integration tests run `mvn -B verify`, and use `target/failsafe-reports/TEST-*.xml` and another suite name.

**Several modules, or `verify` and later phases:** Maven stops when a test fails, also when flaketrap then mutes the failure. The other modules, the packaging and the integration tests did not run, but the build is green. So [upload the reports after the build](/flaketrap/ci/github-actions/#upload-reports-from-an-earlier-step) instead, which is what `flaketrap init` sets up.

## Find flakes faster with reruns

```sh
mvn -B test -Dsurefire.rerunFailingTestsCount=2
```

Surefire records every attempt in the report. A test that fails and then passes is evidence of a flake, even though the build stays green.

## Skip a quarantined test

```sh
flaketrap quarantine export -suite unit -format surefire -o .flaketrap/surefire-excludes.txt
mvn -B test -Dsurefire.excludesFile=.flaketrap/surefire-excludes.txt
```

This needs Surefire 3.0.0-M6 or later. Parametrised tests are left out as a whole method. Tests are exported only when they are quarantined with `-mode skip`. See [Skip tests](/flaketrap/tasks/skip-tests/).
