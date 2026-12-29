---
title: Skip quarantined tests completely
description: Export quarantined tests as skip arguments for go test, pytest, Jest, Vitest, Playwright, Maven, Gradle, .NET or RSpec.
sidebar:
  label: Skip quarantined tests
---

By default a quarantined test still runs. Some tests are too slow or too costly for that. Quarantine those with `-mode skip`:

```sh
flaketrap quarantine add -suite api -mode skip -key 'example.com/api/store::TestLock/slow_path' -reason 'takes 10 minutes'
```

flaketrap does not start your tests, so it cannot skip them by itself. It prints the right arguments for your runner:

```sh
flaketrap quarantine export -suite api -format go-skip
```

| Format | What it prints |
|---|---|
| `go-skip` | `go test -skip '...'` commands, one per package |
| `pytest` | `--deselect` arguments |
| `jest`, `vitest` | a `-t` pattern |
| `playwright` | a `--grep-invert` pattern |
| `surefire` | an excludes file for Maven |
| `gradle` | a `filter` block for the build file |
| `dotnet` | a `--filter` expression |
| `rspec` | a Ruby file for `spec_helper.rb` |

The page of each [test runner](/flaketrap/runners/other/) shows how to use the output.

Add `-all` to include tests that are quarantined in the other modes. BROKEN tests are never exported.

:::caution
A skipped test produces no results, so flaketrap cannot see that it recovered. After 14 days it becomes INACTIVE. Prefer the default mode when you can.
:::
