# flaketrap

Self-hosted flaky-test detection and quarantine for any CI system and any test runner.

flaketrap reads the JUnit XML your tests already produce. It keeps per-test history in a database you run yourself, and classifies each test as FLAKY, BROKEN, HEALTHY, NEW or INACTIVE (no recent runs). A flake is a commit where the same test both failed and passed, or a test that keeps flipping on a protected branch. A test that fails every time is BROKEN, not flaky. Quarantined flaky tests keep running, but their failures stop breaking the build. The design is in [docs/DESIGN.md](docs/DESIGN.md).

## Status

The current release is v0.0.1. Commands, the API and the database schema may still change before 1.0.

- JUnit parsing for Go (gotestsum, go-junit-report), pytest, Jest, Vitest, Maven Surefire, Gradle, RSpec, .NET and Playwright, and for Cypress through mocha-junit-reporter. Retries are folded into one result per test.
- A single binary with a SQLite store: `serve` (HTTP API, web UI, background scoring), `run` (quarantine wrapper), `ingest`, `report`, `quarantine`, `token`, `migrate`, `analyze` and `version`. Every command takes `-h`, and so does every subcommand (`flaketrap quarantine add -h`).
- A GitHub Action that runs your tests through `flaketrap run`, uploads the results, comments on the pull request, and can annotate the failing tests in a check run.

## Quick start

Install one of these ways:

```sh
docker pull ghcr.io/invincible2511/flaketrap:0.0.1          # container image
go install github.com/invincible2511/flaketrap/cmd/flaketrap@v0.0.1   # Go 1.25+, no C compiler
```

or download an archive for Linux, macOS or Windows from the [releases page](https://github.com/invincible2511/flaketrap/releases).

### Run the server

```sh
flaketrap token create -db /data/flaketrap.db -scope admin            # for you
flaketrap token create -db /data/flaketrap.db -scope read             # for the web UI
flaketrap token create -db /data/flaketrap.db -scope ingest -repo acme/api   # for CI
flaketrap serve -db /data/flaketrap.db -addr :8080
```

Each token is printed once and stored only as a SHA-256 hash; `flaketrap token list` shows them and `flaketrap token revoke ID` disables one and signs out every browser that used it. Ingest tokens upload runs and read the quarantine list of one repository; read tokens see everything; admin tokens can also change quarantine. Sign in to the UI at `/` with a read or admin token, or start the server with `-open-ui` when it sits behind an SSO proxy. Admins can quarantine a test, or take it out, on the test's page; with `-open-ui` they sign in first, so the audit trail has a name. Put TLS in front of the server; tokens travel in headers and cookies.

The server scores new uploads every minute and every test once an hour, deletes raw results after 30 days, and exposes `/healthz` and Prometheus `/metrics`. `-auto-quarantine` quarantines FLAKY tests for 28 days, at most 2% of a suite or 50 tests; above that it logs a warning instead, because so many flakes point to a systemic problem. Run `flaketrap serve -h` for every flag.

The container image `ghcr.io/invincible2511/flaketrap` runs `serve` as a nonroot user and keeps the database in `/home/nonroot`, so mount a volume there: `docker run -v flaketrap:/home/nonroot -p 8080:8080 ghcr.io/invincible2511/flaketrap:0.0.1`. Create tokens with `docker exec <container> /flaketrap token create ...`.

### Notifications

```sh
export FLAKETRAP_SLACK_WEBHOOK=https://hooks.slack.com/services/...   # Slack incoming webhook
export FLAKETRAP_WEBHOOK_URL=https://hooks.example.com/flaketrap FLAKETRAP_WEBHOOK_SECRET=...
flaketrap serve -db /data/flaketrap.db -public-url https://flaketrap.example.com
```

Set either or both. The server checks for new events every minute and sends each one once to each receiver; if a delivery fails, it retries on the next pass. State changes older than three days are not sent, so turning notifications on does not announce old flakes. A test that was quarantined before it turned FLAKY is not announced unless its quarantine ends in that time. Slack gets one message per pass that lists the 20 most important events and counts the rest; the webhook gets all of them.

| Event | Sent when |
|---|---|
| `test.flaky`, `test.broken` | A test becomes FLAKY or BROKEN. |
| `quarantine.broken` | A quarantined test is BROKEN, so its failures break the build again. |
| `quarantine.expiring` | A quarantine ends within `-remind-before` (default `72h`, `0` turns it off). |
| `autoquarantine.over_limit` | A suite has more FLAKY tests than `-auto-quarantine` may quarantine. Repeated once per calendar week (UTC) while it lasts. |

The webhook receives `{"events": [...]}`, at most 100 events per request, each with an `id`, `type`, `suite` and, where they apply, `repo`, `test`, `test_id`, `variant`, `state`, `since`, `owner`, `reason`, `expires_at` and `url`. Any 2xx answer counts as delivered. A delivery can repeat if the server stops at the wrong moment, so use `id` to drop duplicates. If you refuse a request with 400, 413 or 422, flaketrap sends its events again in smaller requests so that one bad event does not hold back the rest. Text fields are cut to 1000 characters. To check a request, compute the HMAC-SHA256 of `<X-Flaketrap-Timestamp>.<raw body>` with your secret, compare `sha256=<hex>` with `X-Flaketrap-Signature` in constant time, and refuse old timestamps. To open GitHub or Jira issues, do it from your webhook receiver; the server holds no credentials for them.

### Use it from GitHub Actions

```yaml
jobs:
  test:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      pull-requests: write   # for the comment
      checks: write          # for check-run
    steps:
      - uses: actions/checkout@v4
      - uses: invincible2511/flaketrap/action@v0.0.1   # pin to a commit SHA in practice
        with:
          suite: api
          junit: reports/*.xml
          command: go run gotest.tools/gotestsum@latest --junitfile reports/unit.xml ./...
          server-url: https://flaketrap.example.com
          token: ${{ secrets.FLAKETRAP_TOKEN }}
          check-run: true
```

The action downloads the release binary, checks it against the release's `checksums.txt` and its GitHub build attestation, runs the command, uploads the reports, writes a summary to the job page and keeps one comment per suite and variant up to date on the pull request. Without `server-url` it still mutes failures listed in the committed `.flaketrap/quarantine.yaml`, but posts no report.

With `check-run: true` it also creates a check run on the commit, named after the suite and variant, that annotates the failing tests in the diff: `failure` for a test that is not quarantined, `warning` for a muted one, `notice` for a pass on retry. The check passes when the step does; without a `command`, it passes when every failure is quarantined. A test is annotated when its report names a file that git tracks in the checkout, up to 100 tests, and the check's summary lists the rest. Pull requests from forks get a read-only token, so there the action prints a warning instead of posting the comment and the check run. Annotations contain up to 4 KB of each failure message, visible to everyone who can read the repository.

| Input | Default | Meaning |
|---|---|---|
| `suite` | required | Test suite name. |
| `junit` | required | Glob of the JUnit reports the tests write. |
| `command` | empty | Test command, run through `flaketrap run`. Leave empty to upload reports from an earlier step; that needs `server-url`. |
| `server-url`, `token` | empty | Your server and an ingest token for this repository, from a secret. |
| `variant` | empty | Matrix axis such as `linux`; scored and reported separately. |
| `quarantine-file` | `.flaketrap/quarantine.yaml` | Used when the server cannot be reached. |
| `public-url` | `server-url` | UI address for links in the report. |
| `comment` | `true` | Comment on the pull request. |
| `check-run` | `false` | Create a check run with annotations. Needs `checks: write`. |
| `github-token` | `github.token` | Used for the comment, the check run and the attestation check. |
| `version` | `0.0.1` | Release to download. |
| `verify-provenance` | `true` | Check the build attestation of the download. |
| `binary` | empty | Use this binary instead of downloading one. |
| `working-directory` | `.` | Where to run. |

Outputs: `exit-code` (the status after quarantine) and `run-id` (the stored run). The step fails when `exit-code` is not 0.

### Any other CI

Wrap the test command:

```sh
export FLAKETRAP_SERVER=https://flaketrap.example.com FLAKETRAP_TOKEN=ft_...
flaketrap run -suite api -junit 'reports/*.xml' -ingest -sha "$SHA" -branch "$BRANCH" -- make test
```

`run` keeps the command's exit status. It exits 0 instead only when the command failed, the JUnit reports written by this run all parsed, and every failing test is quarantined. A BROKEN test, a build error or a crash with no failing test case always keeps the failure. If the server cannot be reached, `run` uses the committed `.flaketrap/quarantine.yaml`; with neither, the failure stands.

On GitHub Actions, GitLab CI, Buildkite and CircleCI the repository, SHA, branch, pull or merge request, run and job are read from the environment, plus the attempt where the CI has a counter (GitHub, Buildkite, GitLab 19.3 and later) and the commit time on GitLab. A Buildkite build started without a commit reports `HEAD`, which is ignored; pass `-sha "$(git rev-parse HEAD)"` there. Elsewhere, or to override, pass `-repo`, `-sha`, `-branch`, `-pr`, `-run-id`, `-job`, `-attempt` and `-commit-time`. Always pass `-repo` when one server holds several repositories with the same suite name.

## Quarantine

```sh
flaketrap quarantine add -suite api -key 'example.com/api/store::TestLock/slow_path' -reason 'lock race' -owner @storage
flaketrap quarantine list
flaketrap quarantine rm -suite api -key 'example.com/api/store::TestLock/slow_path'
flaketrap quarantine export -suite api -o .flaketrap/quarantine.yaml
```

These commands work on the local `flaketrap.db` (or `-db PATH`). Add `-server URL` and `-token` (or set `FLAKETRAP_SERVER` and `FLAKETRAP_TOKEN`) to work against a server; `add` and `rm` then need an admin token. Keys are what `report` prints. An admin can do the same on a test's page in the web UI. Entries expire after 28 days unless you pass `-days`.

Quarantine mutes by default: the test still runs, so flaketrap sees when it recovers. For tests too slow or costly to run, quarantine them with `-mode skip` and export skip arguments for your runner:

```sh
flaketrap quarantine export -suite api -format go-skip      # go test -skip '...' ./pkg
flaketrap quarantine export -suite api -format pytest       # --deselect lines
flaketrap quarantine export -suite api -format jest         # -t with a negative lookahead (also vitest)
flaketrap quarantine export -suite api -format playwright   # --grep-invert
flaketrap quarantine export -suite api -format surefire     # -Dsurefire.excludesFile contents
flaketrap quarantine export -suite api -format gradle       # filter { excludeTestsMatching(...) }
flaketrap quarantine export -suite api -format dotnet       # --filter "FullyQualifiedName!=..."
flaketrap quarantine export -suite api -format rspec        # filter_run_excluding snippet
```

Add `-all` to include tests quarantined in mute mode. BROKEN tests are never muted or exported.

## Reports

```sh
flaketrap report                                   # FLAKY and BROKEN tests with their evidence
flaketrap report -state all -format json
flaketrap report -run 42 -format markdown          # one run, as posted on pull requests
```

`report` reads a local database, or a server with `-server`. While the server is busy with a longer rescore, `report -run` waits up to `-wait` (default `1m`) for the run to be scored; after that it prints the last known states and says so. In the API such a summary has `"pending": true`.

Without a server, store each run locally with `flaketrap ingest -db flaketrap.db -suite api 'reports/*.xml'`, or score a folder of downloaded reports with `flaketrap analyze artifacts/`. Each subfolder (or loose XML file) is one run; a `flaketrap-run.json` in a subfolder gives that run's `sha`, `branch`, `pr`, `time` and `variant`, which flaketrap needs to see a commit that both failed and passed.

Runs on `main` and `master` count as protected; change that with `-protected 'main,release/*'`. Pull request runs never are.

### Make retries visible

A test that fails and then passes on retry is the strongest sign of a flake. flaketrap can only see it if the retry is in the XML:

- Playwright: set `includeRetries: true` on the junit reporter, or `PLAYWRIGHT_JUNIT_INCLUDE_RETRIES=1`. The default report hides passed-after-retry tests.
- Gradle: test-retry works as is; `reports.junitXml.mergeReruns = true` works too.
- Maven Surefire (`rerunFailingTestsCount`), gotestsum (`--rerun-fails`) and Vitest (`retry`) need no change.
- Jest (`jest.retryTimes`), pytest-rerunfailures, rspec-retry and Cypress retries leave no trace in the XML. Rerun the failed CI job instead, which tests the same commit again, and ingest each attempt; flaketrap counts a pass and a failure on one SHA as a mixed commit.

## Security model

- Tokens are random 256-bit secrets, stored as SHA-256 hashes and sent as `Authorization: Bearer` headers. Signing in to the UI starts a 30-day session with a secret of its own, also stored hashed, in an `HttpOnly`, `SameSite=Lax` cookie; the browser does not keep the token. Signing out or revoking the token ends it, and `flaketrap token signout ID` ends every session of a token without revoking it. Serve the UI over HTTPS; behind a proxy that ends TLS, have it send `X-Forwarded-Proto: https` so that the cookie is marked `Secure`.
- Quarantine changes in the UI need a session of an admin token and a same-origin request, and each change is recorded in the `audit_events` table with the token's name.
- An ingest token can write history for its own repository, and that history decides what is FLAKY. Treat it like a deploy key: keep it in a CI secret. `flaketrap run` removes `FLAKETRAP_TOKEN`, `GH_TOKEN` and `GITHUB_TOKEN` from the test command's environment. That prevents accidental leaks; it does not stop hostile test code on the same machine. With `-auto-quarantine` on, someone holding an ingest token could make a test look flaky and get it muted, so leave it off if you do not trust every holder.
- Uploads are limited to 50 MB compressed, 500 MB decompressed and 200,000 test cases. Failure messages are cut to 4 KB and common secrets (GitHub, AWS, JWT, bearer tokens) are redacted before storage; add patterns with `-redact`. Standard output is never stored. The server parses two uploads at a time; when it stays busy for a minute it answers 503, and the CLI tries again twice.

## Verify a release

Release checksums are signed with keyless cosign:

```sh
cosign verify-blob --certificate checksums.txt.pem --signature checksums.txt.sig \
  --certificate-identity-regexp '^https://github.com/invincible2511/flaketrap/.github/workflows/release.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
sha256sum --ignore-missing -c checksums.txt
```

Each archive also carries a GitHub build attestation: `gh attestation verify flaketrap_0.0.1_linux_amd64.tar.gz --repo invincible2511/flaketrap`.

Container images are signed too. Their signatures live in a separate package so the image page stays tidy; only v0.0.1 keeps its signature next to the image, so drop `COSIGN_REPOSITORY` for that version:

```sh
COSIGN_REPOSITORY=ghcr.io/invincible2511/flaketrap-signatures cosign verify ghcr.io/invincible2511/flaketrap:<version> \
  --certificate-identity-regexp '^https://github.com/invincible2511/flaketrap/.github/workflows/release.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Development

```sh
go vet ./...
go test ./...
go test ./internal/junit -run TestGolden -update   # refresh parser golden files
```

`testdata/README.md` explains how each JUnit fixture was produced. The `fixtures` workflow regenerates the reports of the sample projects in `fixtures/`.

To release, write the upgrade notes to a file and run `scripts/release.sh X.Y.Z notes.md` on an up-to-date `main` whose CI has passed. It moves every version reference, commits, tags and pushes; the `release` workflow then publishes the binaries, the image and the release page, which opens with your notes. `-n` shows the changes without making them.

## License

Apache-2.0. See [LICENSE](LICENSE).
