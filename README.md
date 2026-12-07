# flaketrap

Self-hosted flaky-test detection and quarantine for any CI system and any test runner.

flaketrap reads the JUnit XML your tests already produce. It keeps per-test history in a database you run yourself, and classifies each test as FLAKY, BROKEN, HEALTHY or NEW. A flake is a commit where the same test both failed and passed, or a test that keeps flipping on a protected branch. A test that fails every time is BROKEN, not flaky. The design is in [docs/DESIGN.md](docs/DESIGN.md).

## Status

Early development. Nothing is released yet, and the commands and database schema may change.

Working today:

- JUnit parsing for Go (gotestsum, go-junit-report), pytest, Jest, Vitest, Maven Surefire, Gradle, RSpec, .NET and Playwright, and for Cypress through mocha-junit-reporter. Retries are folded into one result per test.
- A SQLite store, the scoring engine, and three commands: `ingest`, `report` and `analyze`.

Planned for v0.1: a server with an HTTP API and a small web UI, a `run` wrapper that mutes quarantined tests, quarantine export for each runner, a GitHub Action, and release builds.

## Usage

Build from source (Go 1.25 or later; no C compiler needed):

```sh
go build -o flaketrap ./cmd/flaketrap
```

Store the reports of each CI run. On GitHub Actions the SHA, branch, pull request and run are read from the environment.

```sh
flaketrap ingest -db flaketrap.db -suite api -variant linux 'reports/**/*.xml'
```

List flaky and broken tests with their evidence:

```sh
flaketrap report -db flaketrap.db
flaketrap report -db flaketrap.db -format json -state all
```

Score a folder of downloaded reports without a database. Each subfolder is one run:

```sh
flaketrap analyze artifacts/
```

Run `flaketrap <command> -h` for every flag.

## Development

```sh
go vet ./...
go test ./...
go test ./internal/junit -run TestGolden -update   # refresh parser golden files
```

`testdata/README.md` explains how each JUnit fixture was produced.

## License

Apache-2.0. See [LICENSE](LICENSE).
