# flaketrap: self-hosted flaky-test detection and quarantine

Status: proposed 2026-12-07. Owner: invincible2511.

## 1. Problem, users, non-goals

CI volume is exploding: Anthropic saw CI jobs grow 25x in six months, and its per-test history service broke because one in-memory writer held all state [1]. At Google, 1.5% of test runs were flaky and 84% of pass-to-fail transitions involved a flaky test [2]. golang/go#62244 (open, 88 upvotes) still asks for flaky-test support [3]. Automatic detection plus quarantine exists only as paid SaaS.

**Users:** teams of 5 to 200 engineers who already emit JUnit XML and want test data kept in-house. GitHub Actions is first-class; other CI systems work through flags.

**Non-goals:** replacing test runners, test management, coverage reports, root-cause analysis, ML.

## 2. Landscape

| Tool | What it does | Gap |
|---|---|---|
| Trunk Flaky Tests [4] | Detects pass-on-retry on the same commit, failure-rate and failure-count monitors, filters infrastructure failures (80%); quarantine reruns the test and overrides the exit code | Paid SaaS |
| Datadog Test Optimization [5] | Retries new tests up to 10x; quarantine (runs, ignored) or disable (skipped) | Paid, needs agent |
| Buildkite Test Engine [6] | Monitors; muted or skipped test states | Paid, Buildkite-only |
| Develocity [7] | Fail then pass within one build | Paid, JVM-centric |
| BuildPulse [8], Launchable/CloudBees [9] | History-based detection; ML test selection | Paid |
| rwx-research/captain (102 stars, MIT, Go) [10] | Retries, partitions; OSS mode edits `quarantines.yml` by hand | Detection needs their Cloud |
| ReportPortal (2,041), Allure (5,596) | Reporting, per-launch flaky marks | Heavy stack, no CI gating |
| dorny/test-reporter (1,188), publish-unit-test-result-action (757), ctrf github-test-reporter (384) | PR reporting | No durable store, no quarantine |
| pytest-testmon (1,053), testtrim, rspec-tracer (177), flexport/quarantine (64) | Selection or quarantine | One language each |

Dozens of 2026 "flaky JUnit" scripts have under 10 stars. Buggy (last 5 runs, per the brief) could not be located; unverified.

**Gap:** a polyglot, self-hosted single binary with durable history, automatic detection, and quarantine that works with any runner.

## 3. Scope

**v0.1 (3 weeks), released as v0.0.1:**
- JUnit parsing for 9 dialects and a SQLite store.
- Commands: `ingest`, `serve`, `run` (quarantine wrapper), `quarantine`, `report`.
- Scoring, a 3-page HTML UI, a GitHub Action with a PR comment and step summary, and GoReleaser.

**v0.2**, split in two releases:
- **v0.0.2:** CI env detection for GitLab, Buildkite and CircleCI; notifications to Slack and to a generic HMAC-signed webhook (new FLAKY or BROKEN test, quarantine expiring soon, quarantined test now BROKEN, auto-quarantine cap hit), each sent once; GitHub check runs with annotations, posted by the Action; revocable UI sessions; summaries that never wait behind a full rescore; quarantine buttons in the UI for admins. Issues are opened by the user's own automation from the webhook, so the server still holds no GitHub credentials.
- **Documentation (before v0.0.3):** a website built from `website/` and published to GitHub Pages, with a guide for each CI and test runner. The command and action references are generated from the program, and CI fails when they are out of date.
- **v0.0.3:** Postgres and multiple replicas, in four chunks:
  1. Postgres storage: `pgx`, its own migrations behind a lock, uploads inserted in batches, and the store and server tests run on both databases in CI. The database password never reaches logs or errors.
  2. Replicas: which runs wait for scoring, when the last full rescore and cleanup ran, and which suites hit the auto-quarantine cap are in the database instead of memory. Advisory locks let one replica at a time score, notify and clean up. They need a direct connection or a pooler in session mode.
  3. `migrate -from flaketrap.db -db postgres://...` copies everything from SQLite into an empty database and compares row counts.
  4. Load and failure tests with published limits, a check of the published action after each release, and an `action.yml` at the repository root, which the GitHub Marketplace requires.

  Splitting `results` by day is not needed up to the 3M rows a day of the load test; it only matters far above that.
- **v0.0.4, trust the result:** quarantine mutes known errors only, failed tests can run again, `verify` checks a fix, quarantine ends once a test is stable, and the git tree identifies the same code after a squash or rebase.
- **v0.0.5, see what matters**, in four chunks:
  1. Owners from CODEOWNERS.
  2. What each flaky test costs: builds that failed only because of flaky tests, and time lost.
  3. Trends: daily totals kept for one year, drawn as charts by the server.
  4. Search, filters, sorting and pages in the UI and the API. The list starts with the tests that broke the most builds.
- **v0.0.6, help fix it:** tests that fail with the same error as one group, a ready command that makes a test fail again (the runner is recognized from its report, the number of runs follows from the failure rate), and a read-only MCP server for AI assistants.
- **v0.0.7, useful in five minutes:** an import of past GitHub Actions runs, a command that writes the CI steps, and one that finds what is wrong with a setup.

**v0.3:** `select`, history-based, plus Go change-based selection via `go list -deps -test`.

**v0.4:** change-based selection for other languages (path conventions, learned file-to-test co-failure, optional per-test coverage), and rerunning new tests N times to catch flakes early.

**Selection sketch:** PRs only (main and merge queue run everything). Pick new or modified tests, recent failures on the branch, and tests linked to changed files; fill a time budget ranked by decayed failure probability per second; run everything if build files changed. Output reuses the quarantine export formats.

## 4. Architecture

**A (chosen): one binary, server plus CLI.** Ingest only appends raw rows; an in-process rescorer re-scores the tests touched by new uploads every 60 s.

**B (rejected as primary): no server, history in CI artifacts or a git branch.** No infrastructure, but artifacts expire (90 days on GitHub), writers race, no UI, GitHub-only. Kept as `flaketrap analyze <dir>`, nearly free since scoring is a pure library.

**C (rejected):** Postgres plus a worker plus an SPA. It breaks the single-binary, one-engineer constraint.

**Capacity:**
- Reference load: 5k tests x 200 runs/day = 1M rows/day, about 60 MB/day (1.8 GB at 30-day retention).
- One upload is one 5k-row transaction. With two weeks of history SQLite takes about 0.3 to 0.5 s for it, so one writer tops out between about 130 and 270 uploads/min. Postgres takes 400 to 600. The website's page on operating a server has the measurements.
- At 25x (25M rows/day): Postgres, day partitions, 7-day raw retention, about 10 GB.
- No per-test state in memory, avoiding the failure in [1].

**Flow:** `flaketrap run -- <cmd>` uploads the JUnit files and fetches the quarantine list to decide the exit code. The server process holds the API, the UI (`html/template` plus `embed.FS`, no JS build) and the rescorer.

**Dependencies:** the stdlib (`net/http`, `slog`, `encoding/xml`, `flag`), `modernc.org/sqlite` (pure Go, so CGO stays off), `pgx/v5` and `yaml.v3`.
- SQL is written once, with `?` placeholders that are numbered for Postgres. Only uploads and status writes have a Postgres version of their own, because a round trip per row is too slow over a network. On Postgres, text is cleaned of NUL and invalid UTF-8, and names sort by byte value as in SQLite.
- A Postgres upload only adds rows until its last step, so uploads of one suite do not wait for each other. Transactions that end in a deadlock run again.
- An upload and its row in `pending_runs` commit together, so a restart or another replica never loses track of what to score.
- On Postgres, replicas share the background work through session advisory locks: one each for scoring, notifying and cleaning up. The keys include the installation's tables, so two installations in one database do not block each other.
- A pass writes over the connection that holds its lock. A replica that loses the connection therefore cannot overwrite what the next holder writes.
- Each start of a server causes one full rescore, because its settings may have changed. Rate and upload limits stay per replica.

## 5. Data model

**Tables:**
- `runs(id, suite_id, sha, tree, branch, pr, ci_run_id, ci_job, ci_attempt, variant, total, failed, infra_excluded, duration_ms, tests_ms, idem_key UNIQUE)`
- `tests(id, suite_id, key_hash UNIQUE, classname, name, file, owner, first_seen, last_seen)`
- `results(run_id, test_id, outcome, attempts, failed_attempts, duration_ms, failure_fp)`
- `failures(run_id, test_id, variant, red, muted, cause, lost_ms, failure_fp)`: a copy of the results with a failed attempt, for the costs
- `test_status(test_id, variant, state, score, mixed_commits, flips, since, builds_broken, lost_ms, lost_estimated)`
- `cost_days(repo_id, suite_id, day, builds, builds_broken, lost_ms, lost_estimated, flaky_tests)`; `suite_id` 0 is the whole repository, `flaky_tests` is NULL when nobody counted
- `quarantine(test_id, mode, source, reason, owner, expires_at)`
- Plus `repos`, `suites`, `failure_samples` (last 5 per test, 4 KB, redacted), `audit_events`, `tokens`, `sessions` (one per UI sign-in), `known_failures`, `notifications_sent`, `pending_runs`, `background_jobs` and `over_limit_suites`.

**Retries are attempts on one result.** Surefire `flakyFailure`/`flakyError` means passed after failing; `rerunFailure`/`rerunError` means failed every attempt [11]. Gradle `mergeReruns` [12] and Playwright `includeRetries` [13] emit the same. Vitest, Jest, pytest-rerunfailures, rspec-retry, Cypress and Playwright's default reporter leave retries out of the XML, so the docs recommend `includeRetries` for Playwright and CI job reruns on the same SHA for the others. Repeated `<testcase>` elements with one identity (Gradle test-retry, `gotestsum --rerun-fails` [14]) are grouped in order. A new `ci_attempt` on the same SHA adds evidence for that commit.

**Identity:**
- Key: `suite + norm(classname) + "::" + norm(name)`. The test row is unique per suite (and so per repo); the parts are hashed with a separator that cannot occur in a normalised name.
- When the classname collapses (Jest, Cypress), the file joins the key, so one title in two files stays two tests. Occurrences of one key from different files are never merged as retries.
- Matrix axes (OS, Playwright project) are stored as `variant`, not as part of the key.
- Normalisation trims and strips ANSI, collapses the name when classname equals name, and applies configurable `identity.strip` regexes to remove durations, addresses and UUIDs.

| Runner | classname / name | Quirk |
|---|---|---|
| Go (gotestsum, go-junit-report) | package path / `TestX/sub` | Build failures show up as package-level cases; reruns repeat cases |
| pytest | `pkg.mod.Class` / `test_x[p]` | xunit2 is the default since 6.1 and has no `file` [16]; reruns are not in the XML |
| Jest (jest-junit) | `{classname} {title}` for both [15] | Enable `addFileAttribute` |
| Vitest | file / `a > b > t` | Templates are configurable [17] |
| Surefire, Gradle | FQCN / method | Rerun elements |
| RSpec | dotted path / description | Has a `file` attribute |
| .NET (JunitXml logger, trx2junit) | class / `Method(args)` | `MethodFormat` changes names |
| Playwright | file / `describe › title` | Project is in `hostname` |
| Cypress (mocha-junit-reporter) | title / full title | One file per spec, "Root Suite" wrapper |

**Retention:** raw results are kept 30 days and deleted nightly in batches. Status, quarantine and audit rows are kept forever. `system-out` is never stored.

## 6. Flakiness algorithm

Scores are computed per test and variant over a 14-day window. Each observation is weighted by `w = 2^(-age/7d)`.

- **Mixed commit:** a SHA, or SHAs with the same git tree, with at least one failed and one passed attempt, within or across runs (Google's definition [2], Trunk's pass-on-retry [4]); counts on all branches.
- **Flip:** on protected branches only, a pass/fail change between consecutive runs ordered by commit time, or by run time when any run on that branch has no commit time. This follows Apple's flipRate [18]. Protected branches default to `main` and `master` and are set with `-protected`.
- **Score:** take `p = k/n`, where `k` is the weighted count of mixed commits plus flips and `n` is the weighted count of commits observed. The score is the Wilson lower bound, `(p + z²/2n - z*sqrt(p(1-p)/n + z²/4n²)) / (1 + z²/n)` with `z = 1.96`. Lists are ordered by builds broken, then time lost, then score x runs it turned red.

**States:**

| State | Rule |
|---|---|
| FLAKY | At least 2 mixed commits, or at least 3 flips with a flip-rate Wilson lower bound of at least 0.05 and n at least 20 |
| BROKEN | The last 3 protected runs failed on every attempt, or the failure-rate lower bound is at least 0.9 over 10 or more runs. Overrides FLAKY. Never auto-quarantined; a quarantined test that becomes BROKEN is unmuted and flagged in the PR comment |
| HEALTHY again | 7 days and 20 or more runs with no evidence (hysteresis) |
| NEW | Fewer than 5 runs. Reported, not classified |
| INACTIVE | No runs in the 14-day window: the test was deleted, renamed or always skipped. Overrides every other state, so a FLAKY or BROKEN test that stops running ages out instead of staying flagged forever |

**Keeping broken tests out of FLAKY:** PR branches count only same-code evidence (same SHA or same git tree) (fix-across-commits is not a flake); uploads with 80%+ failures among 10+ tests are `infra_excluded` [4], also when the tests passed on a retry; cancelled runs are ignored; single-variant flakes get a variant-scoped status.

**Reruns:** off by default. With `run -rerun`, the failed tests that quarantine does not mute run again through the runner's own selection arguments.
- The run is green only when each of them is in a new report as passed. A crash, a missing report or a package that does not build keeps the first status. Above 20 failures nothing runs again.
- Every failure in a rerun counts, also of a test that was not asked for.
- Tests that the first run did not get to have to pass too: the whole package after a Go test that ended the process, and Playwright tests skipped without a skip annotation. Other gaps, such as modules that Maven leaves out, are invisible in the reports and only documented.
- Attempts merge into one result, so a pass after a failure is a mixed commit. The upload sends each attempt as its own form field (`rerun-1`, ...), and the server merges them with the same function as the command.
- `fixtures/rerun` checks the selection arguments with all ten runners in the `fixtures` workflow.

**Auto-quarantine:** opt-in, FLAKY only, 28 days, capped at 2% of the suite or 50 tests; above the cap it alerts instead, since that signals a systemic failure.

**End of quarantine:** on by default (`-end-quarantine`), checked in the hourly full rescore, for manual entries too, because a stable test in quarantine only hides the next bug.
- Stable means HEALTHY in at least one variant and FLAKY or BROKEN in none, 7 days since the last failed attempt and since the quarantine began, and 20 clean runs in a row. A variant that failed at rate p needs ln(0.05)/ln(1-p) clean runs of its own, so a rare flake is not declared fixed after a lucky streak. The rate comes from stored results, so retention limits this rule; keeping the counts longer is not worth a second set of books, because a wrong end costs one red build.
- Any failed attempt starts the count again, also one on a pull request: that costs a longer quarantine, the opposite costs red builds.
- `skip` entries stay, since the test may not run.
- The audit event is the record: the notification and the notice on the test page are read from it.

**Quarantine modes:**
- **`mute-known` (default).** Like `mute`, but only for known errors; a failure with a new error keeps the build red, because a flaky test can also catch a real bug.
  - An error is its fingerprint: a hash of the message without numbers, times, ids, directories, stack frames and source excerpts, plus the failing source line or function where the report has it. It ignores configured redaction, because the CLI and the server compare theirs. When in doubt two errors differ: that costs one red build, the opposite hides a bug. A retried test has one fingerprint per distinct error, and all must be known.
  - Known are the recorded failures at the time a person quarantines the test, and every error proven flaky: the test also passed on that commit. For a test that is FLAKY by flips alone, an error counts once it came back on a protected branch after a pass; a single red period can be a bug that was fixed. An error seen only on a pull request that never passed stays new, however often it is pushed.
  - Automatic quarantine accepts proven errors only. Editing an entry accepts nothing.
  - `known_failures` keeps the errors beyond the retention of results, at most 200 learned ones per test. `flaketrap run` fetches the list before it uploads, and a run keeps the verdict it had when it was uploaded, so no run makes its own error known.
- **`mute`.** Every failure. The test still runs; `flaketrap run` exits 0 only if the command failed, JUnit parsed, every failing case is quarantined, and no suite or build error occurred; otherwise the original exit code stands. Runner-agnostic and keeps evidence for recovery, as Trunk and Datadog do [4][5]. Server unreachable: use the committed file, else fail closed.
- **`skip`.** For expensive tests; uses the exports below.

**File format** (`.flaketrap/quarantine.yaml`, written by `quarantine export`):

```yaml
version: 1
suite: api
tests:
  - key: "github.com/acme/api/store::TestLock/slow_path"
    file: store/lock_test.go
    mode: mute-known
    reason: "4 mixed commits/14d, score 0.31"
    owner: "@acme/storage"
    expires: 2026-12-29
    known: [9683d81d20c784b8]
```

**Skip exports** (`--format`):

| Format | Output |
|---|---|
| `go-skip` | `go test -skip '^TestLock$/^slow_path$' ./store/...`, one call per package (needs Go 1.20+ [19]) |
| `pytest` | `--deselect tests/test_x.py::C::test_y[1]` lines [20], or a 10-line `conftest.py` hook |
| `jest`, `vitest` | `-t '^(?!(?:A\|B)$)'` |
| `playwright` | `--grep-invert` |
| `surefire` | `-Dsurefire.excludesFile=.flaketrap/surefire-excludes.txt` with `pkg.Class#method` (Surefire 3.0.0-M6+) [21] |
| `gradle` | `filter { excludeTestsMatching(...) }` snippet [22] |
| `dotnet` | `--filter "FullyQualifiedName!=A&FullyQualifiedName!=B"` |
| `rspec` | `filter_run_excluding` lambda |

## 7. Interfaces and security

**CLI:**
- `serve --db sqlite:///data/ft.db`
- `ingest --suite api --variant linux 'reports/**/*.xml'` (SHA, branch, PR and run are detected automatically)
- `run --suite api --junit 'r/*.xml' --ingest -- go test ./...`
- `verify --test KEY --format go --junit 'r/*.xml' -- gotestsum --junitfile r/u.xml --` (runs one test many times; stores nothing, because many runs on one machine would distort the history)
- `report --run ID --format markdown|json`
- `quarantine list|add|rm|export`
- `analyze <dir>`
- `token create --scope ingest`
- `migrate`
- `mcp` (the MCP server on standard input and output, in front of a server or a local database)

**API (`/api/v1`):**
- `POST uploads`: gzip multipart, returns 202. Idempotent on `ci_run_id/job/attempt`.
- `GET runs/{id}/summary`: `pending` is true while a longer rescore keeps the run from being scored; the server answers within about 2 seconds instead of waiting for it.
- `GET|POST|DELETE quarantine`
- `GET tests?state=flaky`
- `POST /mcp` (outside `/api/v1`): the MCP endpoint for AI assistants, with a read token. A request with a foreign `Origin` is refused.
- `/healthz`, `/metrics`

**UI:** a flaky leaderboard, trends, a page per test with its history and failures per day, and a run view.

**Configuration:** flags, with `FLAKETRAP_DB`, `FLAKETRAP_SERVER`, `FLAKETRAP_TOKEN`, `FLAKETRAP_ADDR` and `FLAKETRAP_PUBLIC_URL` from the environment. A `flaketrap.yaml` file is deferred until flags stop being enough.

**Security:**
- SHA-256-hashed tokens; ingest tokens are repo-scoped and cannot change quarantine; UI reads need a session or SSO proxy, and UI changes need an admin session.
- Limits: 50 MB compressed, 500 MB decompressed, 200k cases, XML depth 64; `encoding/xml` expands no external entities (no XXE).
- Failure messages cut to 4 KB and redacted (GitHub, AWS, JWT, Bearer, custom regexes); per-token rate limits.
- UI sessions have their own hashed secret, end at sign-out, after 30 days or when the token is revoked. Form posts are refused when `Sec-Fetch-Site` or `Origin` shows another origin; a post with neither header comes from a client that is not a browser and is accepted.
- The Action posts the PR comment and the check run with its own `GITHUB_TOKEN`, so the server holds no GitHub credentials.

## 8. Testing and layout

**Fixtures:**
- `testdata/junit/<runner>/<scenario>.xml` covers pass, fail, skip, retry-pass, retry-fail, parametrised, nested and unicode cases.
- The fixtures are produced by small sample projects in `fixtures/<runner>/` through a CI job, then committed.
- Golden JSON files are refreshed with `-update`.

**Scoring tests:** table-driven tests plus `testing/quick` properties:
- A test that always passes is never FLAKY.
- A test that fails on every attempt from some point on is BROKEN.
- Reordering or re-uploading runs leaves every state unchanged.

**Other tests:** parser fuzzing; the store suite on SQLite always and on Postgres when `FLAKETRAP_TEST_POSTGRES` is set (CI uses 15 and 18), as are the server and command tests; an `httptest` end-to-end test of the wrapper's exit-code matrix.

**Layout:** `cmd/flaketrap`, `internal/{junit,identity,score,store,server,ci,quarantine,report,source,owners}`, `action.yml`, `action/`, `testdata/`, `fixtures/`.

## 9. Release

- GoReleaser builds with `CGO_ENABLED=0` for linux, darwin and windows on amd64 and arm64, with checksums, an SBOM and cosign signatures.
- A distroless nonroot image at `ghcr.io/invincible2511/flaketrap`.
- A composite Action that downloads a pinned, checksum-verified binary.
- SemVer.
- **Licence:** Apache-2.0, which is permissive, includes a patent grant, and matches gotestsum and Allure. MIT also works.

## 10. Name

All six were checked on 2026-12-07. The path `github.com/invincible2511/<name>` is free for each.

| Name | github.com/<name> | Collisions | Verdict |
|---|---|---|---|
| **flaketrap** | free | 0 repos, nothing on the web, npm or pkg.go.dev | **Recommended** |
| fitful | taken | 48 minor repos | Fits "intermittent", but the meaning is less obvious |
| teeter | taken | 319 repos; a Go module rjpw/teeter | Too generic |
| unflake | taken | robinaider/unflake has the same pitch; clashes with Nix flakes | Confusing |
| deflake | taken | gmu-swe/DeFlaker (ICSE tool) | Collides |
| flakehound | free | 13 repos, 3 of them 2026 flaky tools | Crowded |

## 11. Decisions (ADR)

1. Single binary (A) over artifact history (B): history cap and write races.
2. SQLite first, Postgres in v0.2: covers 1M rows/day; Postgres for 25x and replicas.
3. Mute over skip: runner-agnostic, keeps recovery evidence.
4. PR comment from the Action: no GitHub credentials on the server.
5. No stored stdout, plus redaction.
6. Flags and env only in v0.1, no config file: every setting fits on the `serve` command line, and a file can be added later without breaking anyone.
7. The first release is v0.0.1: the API and schema may still change, which a 0.0.x version says plainly.
8. Quarantine mutes known errors only, by default: hiding a real bug is worse than one more red build, and a rerun on the same commit teaches flaketrap the new error.
9. Reruns select tests with the runner's own arguments and a command that the user writes: a general rerun of the whole command would cost a full run, and guessing the command would break on every custom setup.
10. Quarantine ends by itself once a test is stable: the state is measured anyway, and people rarely come back to remove an entry.
11. The git tree identifies the code, not the commit: squash and rebase merges give the same files a new SHA. The command asks git for the tree of the stated commit, never of HEAD, because the directory can belong to other code than the reports. It is optional, and one upload in the scoring window that knows the tree is enough for all uploads of that commit in the suite. Commits with one tree are merged only when they failed and passed together but none of them did alone, so a tree adds evidence and never removes any.
12. The command reads CODEOWNERS and sends the owners of failed tests: the server has neither the repository nor credentials for it. Only failed tests, because only they need an owner, and an upload stays small. The last upload wins, also one from an old branch; the next failure corrects it. When several files fit a test and their owners differ, there is no owner, because a wrong one sends people the wrong way.
13. The cost of flaky tests is counted low on purpose, because a number that is too high makes people distrust all of them. A build counts only when every failure in it is shown to be flaky or older than the change. The scoring pass stores the cause with each failure, because the evidence can leave the window, and an upload stores which failures quarantine muted, because entries that end are deleted. A repeated run needs a higher attempt number and the same test in it; a second upload of the same attempt can be another shard. A failure that nothing explains also blames the later attempts, because rerunning one job leaves the others red. Errors that a person accepted by quarantining a test explain only later failures.

    Failures have a table of their own for speed. Causes change after the upload, and as a column of `results` they rewrote rows all over the largest table: on PostgreSQL that cut the uploads a minute to less than half. Counting goes through the failures of three weeks however small an upload was, so after each count the server waits nine times as long as it took, and counts the new uploads together. Scoring does not wait for it.
14. Trends come from the daily totals, not from the results, so they outlive the results by up to a year. That year is fixed: the rows are small and one more setting helps nobody. The number of flaky tests is only known for today, because the state of a test is overwritten, and working it out for the past would need the settings and results of that time. The charts are SVG that the server draws, because the pages allow no scripts: the browser shows the numbers of a column from its `title`, and a table has all of them. A period of more than a month has one column per week, so that a column stays wide enough to point at.
15. Search looks for substrings with a scan, not with a full-text index. SQLite and PostgreSQL have different ones that split words differently, and people search for parts of names, paths and errors. With 100,000 tests and 29,000 stored errors, a word takes one to two seconds; lists without a search do not pay for it. Stored errors are searched once per word for the count and the list together.
16. Tests share an error only when the text is the same without its variable parts and, apart from errors of the environment such as a refused connection, comes from the same place in the code. An error that every kind of bug can cause, such as `undefined`, has no group if the report does not show the place. Fuzzy matching would find more groups, but one wrong group makes people distrust all of them. The ID is computed at upload, so that the page needs no text comparison.
17. The MCP server is part of the server and written without the official library: it has four tools that only read, and answers every request with one JSON object. That is a few hundred lines against a dependency with sessions, streams and OAuth. It keeps no state, as the protocol of 2026-07-28 wants it, and serves the handshake of older versions from the same code. A failure is called flaky only when its error came and went without a change in the code. An error that a person accepted with quarantine has a verdict of its own, and so has a new error of a test that was broken before.
18. The command that reproduces a failure is built from names in reports, and people copy it into a shell. So every part is quoted, and there is no command at all when a name has invisible characters or could be read as an option.
19. The import from GitHub runs on the user's machine with their login, so the server still holds no GitHub credentials (4). It reads artifacts in parts: the directory of a zip file is at its end, so looking into a build of 1 GB costs a few hundred kilobytes, and nobody has to say which artifacts hold reports. A run of a pull request gets its own commit ID, that of the pull request plus the ID of the run: GitHub does not name the merge commit that was tested, and two runs with the same ID can have tested different code. This loses evidence between runs and never invents any. The name of an artifact is a variant for the same reason. Imported uploads have a CI job that starts with "artifact ", which GitHub does not allow in the ID of a job. So a repeated import knows what it did, and what the CI sent itself, without another column. Runs of forks are left out unless asked for: their authors decide what is in the report, and evidence from a stranger could mute a real failure.
20. `flaketrap init` changes a workflow as text: it finds the lines of a step with the YAML parser, and replaces only those, so comments and layout stay. Writing the parsed file back would lose them. It then reads both versions and refuses the change if anything but these steps differs. A step whose behaviour could change (another shell, a container, outputs, a pipe) stays as it is, with the reason, because a broken CI on the first day costs more trust than a missing step. A script that goes on after the tests stays as it is too: it ends at a failure, so muting that failure would hide that the rest did not run. For the same reason Maven and Gradle keep their step, and get another one that only uploads. Options that stop at the first failure rule a change out too. gotestsum is installed first instead of started with `go run`, which would test an old Go version with a newer one. `flaketrap run` takes the commit from git only if the clone has no changes: two versions of the code under one commit ID would look like a flaky test.
21. SQLite's log is copied into the database by a goroutine of the store, not at the end of a transaction as by default, which took almost half the time of an upload. SQLite only starts the log again when all of it is copied and nobody reads from it, which never happens by itself while uploads keep coming. So above 64 MB the goroutine takes the turn of a writer, copies the rest and waits up to half a second for the readers. If one takes longer, it tries again when the log is twice as large.

## 12. Workflow

1. Get the plan approved.
2. Implement with tests.
3. Review twice: first for bugs and simplification, then for security, reliability and maintainability.
4. Clean up comments.
5. Re-verify.

Commit subjects use `type(scope): summary` with a short body explaining why. No co-author trailer, no mention of AI. No en or em dashes anywhere.

## Sources

[1] claude.com/blog/agentic-coding-is-straining-ci-heres-how-we-scaled-test-impact-analysis-at-anthropic
[2] testing.googleblog.com/2016/05/flaky-tests-at-google-and-how-we.html
[3] github.com/golang/go/issues/62244
[4] docs.trunk.io/flaky-tests/detection (pass-on-retry, infrastructure-failure-protection, quarantining)
[5] docs.datadoghq.com/tests/flaky_management, .../flaky_tests/early_flake_detection
[6] buildkite.com/docs/test-engine/test-suites/test-state-and-quarantine
[7] docs.gradle.com/develocity/flaky-test-detection
[8] docs.buildpulse.io
[9] help.launchableinc.com
[10] github.com/rwx-research/captain, rwx.com/docs/captain/oss/guide
[11] maven.apache.org/surefire/maven-surefire-plugin/examples/rerun-failing-tests.html
[12] docs.gradle.org/current/userguide/java_testing.html
[13] github.com/microsoft/playwright, packages/playwright/src/reporters/junit.ts
[14] github.com/gotestyourself/gotestsum
[15] github.com/jest-community/jest-junit
[16] docs.pytest.org/en/stable/reference/reference.html (junit_family)
[17] github.com/vitest-dev/vitest, packages/vitest/src/node/reporters/junit.ts
[18] Kowalczyk et al., "Modeling and ranking flaky tests at Apple", ICSE-SEIP 2020, doi.org/10.1145/3377813.3381370
[19] go.dev/doc/go1.20
[20] docs.pytest.org/en/stable/example/pythoncollection.html
[21] maven.apache.org/surefire/maven-surefire-plugin/test-mojo.html (excludesFile)
[22] docs.gradle.org/current/javadoc/org/gradle/api/tasks/testing/TestFilter.html
