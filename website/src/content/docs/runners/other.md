---
title: Any other test runner
description: flaketrap reads JUnit XML from any test runner. See how to produce it and check that your reports are understood.
sidebar:
  label: Any other runner
---

flaketrap reads JUnit XML, the format most CI systems accept. It is tested with real reports from the runners below, and most others work too.

| Runner | How to get JUnit XML |
|---|---|
| [Go](/flaketrap/runners/go/) | gotestsum or go-junit-report |
| [pytest](/flaketrap/runners/pytest/) | built in: `--junitxml` |
| [Jest](/flaketrap/runners/jest/) | jest-junit |
| [Vitest](/flaketrap/runners/vitest/) | built in: `--reporter=junit` |
| [Playwright](/flaketrap/runners/playwright/) | built in: `junit` reporter |
| [Cypress](/flaketrap/runners/cypress/) | mocha-junit-reporter |
| [Maven](/flaketrap/runners/maven/), [Gradle](/flaketrap/runners/gradle/) | built in, on by default |
| [RSpec](/flaketrap/runners/rspec/) | rspec_junit_formatter |
| [.NET](/flaketrap/runners/dotnet/) | JunitXml.TestLogger |

For anything else, look for "JUnit" in the runner's documentation.

## Check that a report is understood

```sh
flaketrap analyze -state all reports/unit.xml
```

This lists every test in the file and needs no server. Check three things:

- **Every test is there**, with a name you recognise.
- **Names do not change** between runs. Remove random parts with `-strip`.
- **A failing test shows its failure message.**

If a report is not read correctly, please [open an issue](https://github.com/invincible2511/flaketrap/issues) and attach a small example without private data.
