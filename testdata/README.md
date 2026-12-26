# Test data

- `junit/<runner>/` holds JUnit XML reports, one directory per dialect.
- `golden/` holds the parser output for each report. Refresh it with `go test ./internal/junit -run TestGolden -update`, then review the diff.
- `e2e/` holds the reports used by the end-to-end CLI test in `cmd/flaketrap`.

Every report is real runner output, produced from the sample projects in `fixtures/<runner>/`. Each suite has a passing test, an assertion failure, a skipped test, a test that fails once and then passes on retry, a test that fails on every attempt, parametrised cases, nesting, and a non-ASCII name. A runner without retries skips the retry cases.

## Where each report comes from

| Runner | Files | Source |
|---|---|---|
| Go (gotestsum, go-junit-report) | `junit/go/*.xml`, `e2e/*.xml` | local run |
| pytest | `junit/pytest/*.xml` | local run |
| Jest (jest-junit) | `junit/jest/report.xml` | local run |
| Vitest | `junit/vitest/report.xml` | local run |
| Playwright | `junit/playwright/*.xml` | local run |
| Maven Surefire | `junit/surefire/*.xml` | local run |
| Gradle | `junit/gradle/**/*.xml` | fixtures workflow |
| RSpec (rspec_junit_formatter) | `junit/rspec/report.xml` | fixtures workflow |
| .NET (JunitXml.TestLogger, trx2junit) | `junit/dotnet/*.xml` | fixtures workflow |
| Cypress (mocha-junit-reporter) | `junit/cypress/*.xml` | fixtures workflow |

Gradle, RSpec, .NET and Cypress need toolchains that are not installed on the machine that made the other files, so the manual `fixtures` workflow (`.github/workflows/fixtures.yml`) runs those four sample projects on GitHub runners; download its artifacts with `gh run download` and copy them here.

Hostnames and absolute paths in real reports were replaced with neutral values: hostname `ci-host`, and `C:\workspace\flaketrap` (local runs) or `/workspace/flaketrap` (the fixtures workflow) for the checkout directory. Nothing else was edited.

## Go

- Versions: Go 1.25.0 windows/amd64, gotestsum v1.13.0, go-junit-report v2.1.0.
- Sample projects: `fixtures/go` (packages `calc` and `store`, plus `broken`, which fails to compile on purpose and has its own module) and `fixtures/go-e2e`. Both are separate modules, so the root `go test ./...` skips them. `TestFlaky` fails once by writing a counter file to the OS temp directory; delete that file before each run.
- Commands, run in `fixtures/go`:
  - `gotestsum --junitfile gotestsum.xml ./...`
  - `gotestsum --junitfile gotestsum-rerun.xml --rerun-fails=2 --rerun-fails-max-failures=10 --packages=./...`
  - `go test -v ./... 2>&1 | go-junit-report -set-exit-code=false > go-junit-report.xml`
  - in `fixtures/go/broken`: the same gotestsum and go-junit-report commands, writing `build-failure-gotestsum.xml` and `build-failure-go-junit-report.xml`.
- e2e, run in `fixtures/go-e2e`: `gotestsum --junitfile clean.xml --rerun-fails=2 --packages=./...`, then the same command with `FT_FLAKY_FAIL_ONCE=1` to write `flaky.xml`.
- Post-processing: go-junit-report writes the machine hostname, which was replaced with `ci-host`.
- What the XML shows:
  - `classname` is the package path. `name` is the test name with subtests joined by `/`.
  - Parents and subtests each get their own testcase.
  - gotestsum `--rerun-fails` repeats the whole testcase element for each rerun. The flaky test appears once as a failure and once as a pass.
  - Every gotestsum failure has `message="Failed"`; the useful text is in the element body.
  - A build failure is a package-level case. gotestsum names it `TestMain` with an empty `classname`; go-junit-report names it `[build failed]` and uses `<error>`.

## pytest

- Versions: Python 3.12.10, pytest 8.4.2, pytest-rerunfailures 16.1 (`fixtures/pytest/requirements.txt`).
- Commands, run in `fixtures/pytest` with the packages installed in a virtual environment:
  - `pytest -p no:cacheprovider --reruns 2 --junitxml=report.xml -o junit_family=xunit2 tests`
  - the same command with `-o junit_family=xunit1`, writing `report-xunit1.xml`
- Post-processing: hostname, and the absolute path in the skip message.
- What the XML shows:
  - xunit2 has no `file` attribute; xunit1 adds `file` and `line`.
  - Reruns from pytest-rerunfailures are not in the XML. The flaky test looks like a plain pass, and the always-failing test has a single `<failure>`.
  - A fixture error is an `<error>`. `xfail` is a `<skipped>`.
  - pytest escapes non-ASCII parameter ids, so `café` becomes `test_param[caf\xe9]`.

## Jest

- Versions: Node 22.19.0, jest 30.5.2 (jest-circus), jest-junit 17.0.0.
- Config: `jest.retryTimes(2)`. jest-junit is set up in `package.json` with `addFileAttribute: "true"` and the default templates.
- Command, run in `fixtures/jest`: `npm install`, then `npm run report`, which runs `jest --ci --reporters=default --reporters=jest-junit`.
- Post-processing: the checkout path in stack traces.
- What the XML shows:
  - Retries are invisible. The flaky test is a plain pass, and the always-failing test has one `<failure>` holding the last error.
  - `classname` and `name` are both the full title, which is why the parser drops a classname that equals the name.
  - `file` is relative but uses backslashes on Windows. There is no `hostname`, and `<failure>` has no `message` attribute.

## Vitest

- Versions: Node 22.19.0, vitest 5.1.2 with the built-in junit reporter.
- Config: `retry: 2` in `vitest.config.js`.
- Command, run in `fixtures/vitest`: `npm install`, then `npm run report`, which runs `vitest run --reporter=junit --outputFile=reports/report.xml`.
- Post-processing: hostname.
- What the XML shows:
  - A test that fails every attempt has one `<failure>` element per attempt.
  - A test that passes on retry shows no failure.
  - `classname` is the file path. `name` is the describe path joined with ` > `.

## Playwright

- Versions: Node 22.19.0, @playwright/test 1.65.2 with the built-in junit reporter.
- Config: `retries: 2`, `workers: 1`. There are two projects, `chromium` and `firefox`, used as labels only; no test opens a browser. Two junit reporters write in the same run: the defaults to `report.xml`, and `includeRetries: true` to `report-include-retries.xml`.
- Command, run in `fixtures/playwright`: `npm install`, then `npx playwright test`.
- Post-processing: the checkout path in stack traces.
- What the XML shows:
  - The root `<testsuites>` has `id=""`, which no other runner writes. The parser uses it to read the project name from the testsuite `hostname` attribute as the variant.
  - `classname` is the spec file. `name` is the describe path joined with ` › `.
  - Default report: a retried test appears once. Failed attempts are concatenated into one `<failure>`, separated by `Retry #1` and `Retry #2`, and a flaky test looks like a plain pass.
  - With `includeRetries`, flaky tests have `<flakyFailure>` children and tests that always fail have `<rerunFailure>` children, as Surefire does.
  - Attachments are listed in `<system-out>`, which flaketrap never stores.

## Maven Surefire

- Versions: Apache Maven 3.9.9, maven-surefire-plugin 3.6.1, junit-jupiter 5.14.5, OpenJDK 21.0.2.
- Command, run in `fixtures/surefire`: `mvn -q -B test -Dsurefire.rerunFailingTestsCount=2`. The build fails, as expected. Then copy `target/surefire-reports/TEST-*.xml`.
- Post-processing: the `<properties>` element lists every JVM system property, including local paths and the user name, and was deleted. `enablePropertiesElement=false` in the pom drops it only for suites where every test passed.
- What the XML shows:
  - Each test has exactly one `<testcase>`.
  - A test that passes on rerun has `<flakyFailure>` or `<flakyError>` children, each with `<stackTrace>`.
  - A test that always fails has a `<failure>` or `<error>` for the first attempt, then a `<rerunFailure>` or `<rerunError>` for each rerun.
  - A nested class has `classname="sample.BasicsTest$WhenEmpty"`. `@DisplayName` is ignored by default.

## Gradle

- Versions: Gradle 9.9.4, JUnit 5.14.5, org.gradle.test-retry 1.6.6 with `maxRetries = 2`, Temurin 21 (fixtures workflow).
- Commands, run in `fixtures/gradle`: `gradle test --continue` for `gradle/default/`, then `gradle test --rerun --continue -PmergeReruns=true` for `gradle/merge-reruns/`, which sets `reports.junitXml.mergeReruns = true`.
- What the XML shows:
  - One file per class; the nested class gets its own `TEST-sample.BasicsTest$WhenEmpty.xml`.
  - The test case name is the JUnit 5 display name: `@DisplayName` text, `[1] 1, 2, 3` for parametrised cases, and `name()` with parentheses otherwise. Display names cannot be used in a Gradle test filter, so `quarantine export -format gradle` lists such tests as comments.
  - Default report: each retry is another `<testcase>` with the same name, so the flaky test appears once as a failure and once as a pass.
  - `mergeReruns`: one `<testcase>` per test with `<flakyFailure>` and `<rerunFailure>` children, as in Surefire. The suite counts still include the failed attempts.

## RSpec

- Versions: Ruby 3.4.13, rspec-core 3.13.7, rspec_junit_formatter 0.6.2, rspec-retry 0.6.2 (exact pins in `fixtures/rspec/Gemfile`).
- Command, run in `fixtures/rspec`: `bundle exec rspec --seed 4242 --format progress --format RspecJunitFormatter --out report.xml`.
- What the XML shows:
  - One `<testsuite name="rspec">` with a `seed` property.
  - `classname` is the spec path with dots (`spec.calculator_spec`); `name` is the full description; every case has a `file` attribute.
  - rspec-retry retries inside one example, so retries are invisible: the flaky example is a plain pass and the always-failing one has a single `<failure>`.

## .NET

- Versions: .NET SDK 8.0.428, xunit 2.9.3, JunitXml.TestLogger 6.1.0, trx2junit 2.1.0.
- Commands, run in `fixtures/dotnet`: one `dotnet test` with the junit logger (`MethodFormat=Class`) and a trx logger, a second run with the junit logger's default format, then `dotnet trx2junit` on the trx file. The junit logger loads once per run, hence two runs.
- What the XML shows:
  - `junitxml.xml` (`MethodFormat=Class`): names start with the class, including nesting: `CalculatorTests+WhenEmpty.IsEmpty`.
  - `junitxml-default.xml`: bare method names (`Adds`, `Sums(a: 1, b: 2, expected: 3)`). The two formats give different identities, so pick one and keep it.
  - JunitXml.TestLogger ignores `DisplayName`; trx2junit uses it (`handles café naïve input`).
  - Plain xUnit has no runner-level retries, so there is no retry case.

## Cypress

- Versions: Cypress 13.17.0, mocha-junit-reporter 2.2.1, Node 22.24.0, `retries: { runMode: 2 }`.
- Command, run in `fixtures/cypress`: `npx cypress run`; each `results/[hash].xml` is renamed after the spec in its Root Suite `file` attribute.
- What the XML shows:
  - Each file starts with an empty `Root Suite` testsuite that carries the spec `file`. The parser uses it as the file for every case in the document.
  - `classname` is the test title and `name` is the full title. The parser drops the classname when the name ends with it.
  - The reporter sees only the final attempt, so retries are invisible.
