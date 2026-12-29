---
title: Find flaky tests in .NET
description: Detect flaky xUnit, NUnit and MSTest tests from dotnet test with JunitXml.TestLogger and flaketrap.
sidebar:
  label: .NET
---

`dotnet test` needs the [JunitXml.TestLogger](https://www.nuget.org/packages/JunitXml.TestLogger) package:

```sh
dotnet add MyApp.Tests package JunitXml.TestLogger
```

```sh
flaketrap run -suite unit -junit 'reports/*.xml' -ingest -- \
  dotnet test --logger "junit;LogFilePath=$PWD/reports/{assembly}.xml;MethodFormat=Class"
```

`{assembly}` gives each test project its own file. Without it, projects overwrite each other's report.

## Keep the name format

`MethodFormat` changes how tests are named. Pick one and keep it, because a changed name looks like a new test with no history.

Reports converted from `.trx` files with [trx2junit](https://github.com/gfoidl/trx2junit) also work.

## Retries

`dotnet test` has no retries of its own. To find flaky tests, let flaketrap [run the failed tests again](/flaketrap/tasks/rerun/), or retry the CI job. Either way it sees both results. See [Make retries visible](/flaketrap/tasks/retries/).

## Skip a quarantined test

```sh
flaketrap quarantine export -suite unit -format dotnet
```

```text
--filter 'FullyQualifiedName!=Sample.Tests.CalculatorTests+WhenEmpty.IsEmpty'
```

To pass this on to `dotnet test`:

```sh
flaketrap quarantine export -suite unit -format dotnet | xargs dotnet test
```

Tests are exported only when they are quarantined with `-mode skip`. See [Skip tests](/flaketrap/tasks/skip-tests/).
