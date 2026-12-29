---
title: Find flaky tests in Gradle builds
description: Detect flaky JVM tests from Gradle's JUnit XML, use the test-retry plugin so retries are visible, and quarantine them with flaketrap.
sidebar:
  label: Gradle
---

Gradle writes JUnit XML by default:

```sh
flaketrap run -suite unit -junit '**/build/test-results/test/TEST-*.xml' -ingest -- \
  ./gradlew test --continue
```

`--continue` runs the tests of every module even when one of them fails, so flaketrap gets the full picture.

If nothing changed, Gradle takes the test results from its cache and the tests do not run. In a CI job that retries tests, add `--rerun` after the task name to run them again.

## Find flakes faster with retries

The [test-retry plugin](https://github.com/gradle/test-retry-gradle-plugin) records every attempt in the report:

```kotlin
plugins {
    id("org.gradle.test-retry") version "1.6.6"
}

tasks.test {
    retry {
        maxRetries.set(2)
    }
}
```

A test that fails and then passes is evidence of a flake, even though the build stays green. `reports.junitXml.mergeReruns` can be on or off; flaketrap reads both.

## Skip a quarantined test

```sh
flaketrap quarantine export -suite unit -format gradle
```

```kotlin
tasks.test {
    filter {
        excludeTestsMatching("sample.RetryTest.failsOnceThenPasses")
    }
}
```

Paste this into your build file. Gradle reports JUnit 5 tests by display name, and Gradle cannot filter by it. Tests with a custom display name are therefore listed as comments; keep those in the mode `mute-known` or `mute`.
