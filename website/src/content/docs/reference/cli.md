---
title: Command reference
description: Every flaketrap command and flag, with defaults and environment variables.
---

<!-- Generated: go test ./cmd/flaketrap -run TestReferencePages -update-docs -->

Every command prints this text with `-h`. Flags can be written with one or two dashes.

## flaketrap run

```text
Usage: flaketrap run -suite NAME -junit GLOB [flags] -- COMMAND [ARGS...]

Runs a test command and keeps its exit status, except in one case: when the
command failed, its JUnit reports parsed, and every failure is muted by
quarantine, run exits 0. In the default mode, mute-known, quarantine mutes
only errors the test is known for. BROKEN tests are never muted, and a
build error, a crash or a suite that failed without running its test cases
keeps the failure. FLAKETRAP_TOKEN and GH_TOKEN are removed
from the command's environment.

The quarantine list comes from -server; if the server cannot be reached,
or no server is set, from the committed -quarantine file. With neither,
the original status stands. Reports are uploaded when -ingest is set.
Without -sha and outside a known CI, the commit and branch are those of your
git clone, if it has no uncommitted changes.

With -rerun, the failed tests that quarantine does not mute run again, and
run exits 0 when each of them passes and nothing new fails. A test that passes this way is still
recorded as flaky. For example:

  flaketrap run -suite api -junit 'reports/*.xml' -ingest \
    -rerun 'pytest --junitxml=reports/unit.xml "$@"' -rerun-format pytest \
    -- pytest --junitxml=reports/unit.xml

Flags:
  -attempt number
        CI run attempt number
  -branch name
        branch name
  -cancelled
        the run was cancelled; it is stored but not scored
  -commit-time time
        commit time in RFC 3339, used to order runs
  -db database
        SQLite file or postgres:// URL of the database (env FLAKETRAP_DB); ignored with -server (default flaketrap.db)
  -ingest
        also store the run (in -db, or on -server)
  -job name
        CI job name
  -junit glob
        glob of the JUnit reports the command writes (required)
  -pr number
        pull request number; 0 for branch builds
  -quarantine file
        committed quarantine file used without a reachable server (default ".flaketrap/quarantine.yaml")
  -redact regexp
        extra regexp redacted from failure messages (repeatable)
  -repo owner/name
        repository owner/name
  -rerun command
        shell command that runs the failed tests again; it gets them as "$@"
  -rerun-attempts times
        run failed tests again at most this many times, up to 10 (default 1)
  -rerun-format runner
        test runner that "$@" is for: go, pytest, jest, vitest, playwright, surefire, gradle, dotnet, rspec, cypress
  -rerun-limit number
        do not run tests again when more than this number failed (default 20)
  -run-id ID
        CI run ID
  -run-id-file file
        write the stored run ID to this file
  -server URL
        flaketrap server URL to upload to instead of a local database (env FLAKETRAP_SERVER)
  -sha SHA
        commit SHA under test
  -strip regexp
        extra regexp removed from test names (repeatable)
  -suite name
        test suite name, for example api (required)
  -time time
        run start time in RFC 3339 (default now)
  -token token
        API token for -server (default env FLAKETRAP_TOKEN)
  -variant axis
        matrix axis such as linux or py3.12; scored separately
```

## flaketrap verify

```text
Usage: flaketrap verify -junit GLOB [flags] -- COMMAND [ARGS...]

Runs tests many times to check that a flaky test is fixed. It exits 0 when
every run passes, and otherwise shows how often the test failed and why.

With -test and -format, the arguments that select this one test are added
to the end of COMMAND. Without them, COMMAND runs as it is and every test in
its reports counts. For example:

  flaketrap verify -test 'example.com/api/store::TestLock' -format go \
    -junit 'reports/*.xml' -- gotestsum --junitfile reports/unit.xml --

Nothing is stored or uploaded. The output of COMMAND is shown only when it
does not work at all.

Flags:
  -fail-fast
        stop at the first failure
  -format runner
        test runner to select -test for: go, pytest, jest, vitest, playwright, surefire, gradle, dotnet, rspec, cypress
  -junit glob
        glob of the JUnit reports the command writes (required)
  -redact regexp
        extra regexp redacted from failure messages (repeatable)
  -strip regexp
        extra regexp removed from test names (repeatable)
  -test key
        key of the test, as shown in reports and the web UI
  -times number
        number of runs (default 50)
```

## flaketrap ingest

```text
Usage: flaketrap ingest -suite NAME [flags] FILE|DIR|GLOB...

Parses JUnit XML reports from one CI run and appends them to the database,
or uploads them to a flaketrap server with -server. Directories are
searched for *.xml files; globs may use ** and should be quoted. On GitHub
Actions, GitLab CI, Buildkite and CircleCI the repository, SHA, branch,
pull or merge request, run and job are read from the environment (plus the
attempt where the CI has one, and the commit time on GitLab); flags
override them. Uploading the same run twice is a no-op.

Flags:
  -attempt number
        CI run attempt number
  -branch name
        branch name
  -cancelled
        the run was cancelled; it is stored but not scored
  -commit-time time
        commit time in RFC 3339, used to order runs
  -db database
        SQLite file or postgres:// URL of the database (env FLAKETRAP_DB); ignored with -server (default flaketrap.db)
  -job name
        CI job name
  -pr number
        pull request number; 0 for branch builds
  -redact regexp
        extra regexp redacted from failure messages (repeatable)
  -repo owner/name
        repository owner/name
  -run-id ID
        CI run ID
  -run-id-file file
        write the stored run ID to this file
  -server URL
        flaketrap server URL to upload to instead of a local database (env FLAKETRAP_SERVER)
  -sha SHA
        commit SHA under test
  -strip regexp
        extra regexp removed from test names (repeatable)
  -suite name
        test suite name, for example api (required)
  -time time
        run start time in RFC 3339 (default now)
  -token token
        API token for -server (default env FLAKETRAP_TOKEN)
  -variant axis
        matrix axis such as linux or py3.12; scored separately
```

## flaketrap init

```text
Usage: flaketrap init [flags] [WORKFLOW...]

Connects a repository to flaketrap: finds the steps of your GitHub workflows
that run tests, and puts the flaketrap action around them. It only shows the
change, until you add -write. Name workflow files, for example ci.yml, to
leave the others alone.

It knows Go, pytest, Jest, Vitest, Playwright, Cypress, RSpec, .NET, Maven and
Gradle. The last two do more than run tests, so their step stays as it is, and
another one after it uploads the reports. A step that it cannot change safely
stays as it is, and you see why.
For GitLab CI, CircleCI and Buildkite it shows the commands to use.

Flags:
  -action-version release
        release of the action to use (default the version of this command)
  -dir directory
        directory of the repository (default the one you are in)
  -server URL
        flaketrap server URL that the CI can reach (env FLAKETRAP_SERVER)
  -write
        change the workflow files
```

## flaketrap import

```text
Usage: flaketrap import github [flags]

Reads the JUnit reports of past GitHub Actions runs, so that flaketrap knows
your flaky tests right away. It needs reports that a workflow stored with
actions/upload-artifact, and looks into the artifacts to find them. Without
-server it keeps the results in the local database and lists the FLAKY and
BROKEN tests.

It runs with your own GitHub login: GH_TOKEN, GITHUB_TOKEN or that of the gh
command. It only reads, and the flaketrap server never gets the login.

Run it again at any time, it only gets what is new. A workflow run that
flaketrap got directly from the CI is left out.

Flags:
  -artifact pattern
        only artifacts whose name matches this pattern, for example 'junit-*'; what * and ? stand for becomes the variant
  -days days
        go back this many days; scoring looks at 14 (default 14)
  -db database
        SQLite file or postgres:// URL of the database (env FLAKETRAP_DB); ignored with -server (default flaketrap.db)
  -dry-run
        only show what would be imported
  -forks
        also pull requests from forks; their authors decide what is in the reports
  -limit number
        import at most this number of workflow runs, the newest first (default 300)
  -protected patterns
        without -server: comma-separated protected branch patterns; the default branch of the repository is always one (default "main,master")
  -redact regexp
        extra regexp redacted from failure messages (repeatable)
  -repo owner/name
        repository owner/name (default that of the current directory)
  -server URL
        flaketrap server URL to upload to instead of a local database (env FLAKETRAP_SERVER)
  -strip regexp
        extra regexp removed from test names (repeatable)
  -suite name
        test suite name (default the name of the workflow file)
  -token token
        API token for -server (default env FLAKETRAP_TOKEN)
  -workflow file
        only the workflow with this file name, for example ci.yml
```

## flaketrap report

```text
Usage: flaketrap report [flags]
       flaketrap report -run ID [flags]

Re-scores every test with results in the last 14 days, saves the new
statuses, and lists the tests in the chosen states with their evidence:
score, runs, red runs, mixed commits (a commit with both a failed and a
passed attempt) and flips (pass/fail changes between runs on a protected
branch). With -run it summarises one run instead: every test that failed
an attempt, its state and whether it is quarantined. -format markdown is
what the GitHub Action posts on pull requests, and -format github-check
prints the request bodies for a GitHub check run, one per line: create it
with the first and update it with the rest. Its annotations point at files
tracked by git in the current directory. With -server the data
comes from a flaketrap server, which scores in the background.

Flags:
  -base-url URL
        public UI URL for links in markdown (env FLAKETRAP_PUBLIC_URL)
  -db database
        SQLite file or postgres:// URL of the database (env FLAKETRAP_DB) (default flaketrap.db)
  -exit-code status
        github-check: status of the test command after quarantine; decides whether the check passes
  -format format
        output format: text, json, markdown, or github-check with -run (default "text")
  -head-sha commit
        github-check: commit to attach the check run to (default the run's own)
  -now time
        evaluate as of this RFC 3339 time (default now)
  -protected patterns
        comma-separated protected branch patterns, for example main,release/* (default "main,master")
  -repo owner/name
        only this repository owner/name
  -run ID
        summarise this run ID
  -run-file file
        summarise the run whose ID is in this file (written by -run-id-file)
  -server URL
        flaketrap server URL (env FLAKETRAP_SERVER)
  -state states
        comma-separated states to list: flaky, broken, healthy, new, inactive, or all (default "flaky,broken")
  -suite name
        only this suite name
  -token token
        API token for -server (default env FLAKETRAP_TOKEN)
  -wait duration
        with -run and -server: how long to wait until the run is scored (default 1m0s)
```

## flaketrap quarantine

```text
Usage: flaketrap quarantine list [-suite NAME]
       flaketrap quarantine add -suite NAME -key KEY [-mode mute-known|mute|skip] [-reason TEXT] [-owner WHO] [-days N]
       flaketrap quarantine rm -suite NAME -key KEY
       flaketrap quarantine export -suite NAME [-format yaml|go-skip|pytest|jest|vitest|playwright|surefire|gradle|dotnet|rspec] [-o FILE]

Manages quarantine in a local database, or on a server with -server (add
and rm need an admin token). KEY is the test key that report prints.

-mode mute-known, the default, mutes only errors the test is known for: those
on record when you quarantine it, and those it later fails with on a commit
where it also passes. A new error breaks the build. -mode mute mutes every
failure. -mode skip does too, and lists the test in the skip formats.

export -format yaml writes the file "flaketrap run" reads when the server
is unreachable; commit it as .flaketrap/quarantine.yaml. The other formats
print skip arguments for that runner, for tests quarantined with -mode
skip (or every muted test with -all). BROKEN tests are never exported.

Flags:
  -all
        export: include tests of the other modes in skip formats
  -days days
        quarantine for this many days; 0 means no expiry (default 28)
  -db database
        SQLite file or postgres:// URL of the database (env FLAKETRAP_DB) (default flaketrap.db)
  -expired
        list: include expired entries
  -format format
        export format (default "yaml")
  -key key
        test key
  -mode mode
        mode: mute-known, mute or skip (default "mute-known")
  -o file
        write the export to this file instead of stdout
  -owner string
        who will fix it, for example @team
  -reason string
        why the test is quarantined
  -repo owner/name
        repository owner/name, when a suite name exists in several
  -server URL
        flaketrap server URL (env FLAKETRAP_SERVER)
  -suite name
        suite name
  -token token
        API token for -server (default env FLAKETRAP_TOKEN)
```

## flaketrap doctor

```text
Usage: flaketrap doctor [flags] [REPORT|DIR|GLOB...]

Finds out why flaketrap does not work as expected: checks the server, the
token, what CI tells about the commit, the uploads of the last 14 days, and
the JUnit reports that you name. Says for each problem how to fix it. It changes
nothing, and exits 1 if there is a problem.

Run it where the problem is: in the CI job, or in your clone with the same
flags or environment variables.

Flags:
  -db database
        SQLite file or postgres:// URL of the database (env FLAKETRAP_DB); ignored with -server (default flaketrap.db)
  -protected patterns
        without -server: comma-separated protected branch patterns (default "main,master")
  -quarantine file
        committed quarantine file to check, if it exists (default ".flaketrap/quarantine.yaml")
  -repo owner/name
        repository owner/name (default from CI or the git remote)
  -server URL
        flaketrap server URL (env FLAKETRAP_SERVER)
  -strip regexp
        extra regexp removed from test names (repeatable)
  -token token
        API token for -server (default env FLAKETRAP_TOKEN)
```

## flaketrap mcp

```text
Usage: flaketrap mcp [flags]

Lets an AI assistant ask flaketrap about flaky tests, over the Model Context
Protocol on standard input and output. The assistant starts this command by
itself; you only add it to its settings. All tools only read.

With -server it passes the questions on to a flaketrap server. An assistant
that can use a remote server does not need this command: give it the address
of the server with /mcp at the end, and a read token as bearer token.
Without -server it reads the local database, and scores new results in it
first. In a PostgreSQL database the server does that.

Flags:
  -db database
        SQLite file or postgres:// URL of the database (env FLAKETRAP_DB) (default flaketrap.db)
  -protected patterns
        comma-separated protected branch patterns, for example main,release/* (default "main,master")
  -server URL
        flaketrap server URL (env FLAKETRAP_SERVER)
  -token token
        API token for -server (default env FLAKETRAP_TOKEN)
```

## flaketrap analyze

```text
Usage: flaketrap analyze [flags] DIR|FILE...

Scores JUnit reports across runs without a database or server.

Each FILE is one run. In a DIR, every subdirectory is one run (all *.xml
files below it) and every *.xml file directly inside is one run. A directory
that holds a flaketrap-run.json file is a single run; that file may set
{"sha", "branch", "pr", "time", "variant"}. Without it a run is its own
commit on a protected branch, timed by its newest file. Runs that share a
SHA are compared for mixed results, so set "sha" to catch retries across
CI attempts.

Flags:
  -format format
        output format: text or json (default "text")
  -now time
        evaluate as of this RFC 3339 time (default the newest run)
  -protected patterns
        comma-separated protected branch patterns; a run without a branch counts as main (default "main,master")
  -redact regexp
        extra regexp redacted from failure messages (repeatable)
  -state states
        comma-separated states to list: flaky, broken, healthy, new, inactive, or all (default "flaky,broken")
  -strip regexp
        extra regexp removed from test names (repeatable)
  -suite name
        suite name used in the output (default "default")
```

## flaketrap serve

```text
Usage: flaketrap serve [flags]

Serves the HTTP API (/api/v1), the web UI, /healthz and /metrics, and
re-scores uploaded runs in the background. Create tokens first with
"flaketrap token create". Put TLS in front of it (a reverse proxy or load
balancer); tokens travel in headers and cookies.

With -slack-webhook or -webhook-url it announces tests that become FLAKY or
BROKEN, quarantines that ended or are about to expire, and suites with too many
FLAKY tests to auto-quarantine.

Flags:
  -addr address
        listen address (env FLAKETRAP_ADDR) (default ":8080")
  -auto-quarantine
        quarantine FLAKY tests automatically for 28 days, at most 2% of a suite or 50 tests
  -burst int
        request burst allowed per token (default 60)
  -db database
        SQLite file or postgres:// URL of the database (env FLAKETRAP_DB) (default flaketrap.db)
  -end-quarantine
        take tests out of quarantine once they are stable (default true)
  -full-rescore-every duration
        how often every test is re-scored (default 1h0m0s)
  -max-upload-mb MB
        largest compressed upload in MB (default 50)
  -open-ui
        serve the UI without a token, for deployments behind an SSO proxy
  -protected patterns
        comma-separated protected branch patterns (default "main,master")
  -public-url URL
        URL of the web UI, for links in notifications (env FLAKETRAP_PUBLIC_URL)
  -rate float
        requests per second allowed per token (default 10)
  -redact regexp
        extra regexp redacted from failure messages (repeatable)
  -remind-before duration
        how long before a quarantine expires to announce it; 0 turns it off (default 72h0m0s)
  -rescore-every duration
        how often new uploads are scored (default 1m0s)
  -retention duration
        how long raw results are kept (default 720h0m0s)
  -slack-webhook URL
        Slack incoming webhook URL (default env FLAKETRAP_SLACK_WEBHOOK)
  -strip regexp
        extra regexp removed from test names (repeatable)
  -webhook-secret secret
        secret that signs webhook requests; required with -webhook-url (default env FLAKETRAP_WEBHOOK_SECRET)
  -webhook-url URL
        URL that receives events as signed JSON (default env FLAKETRAP_WEBHOOK_URL)
```

## flaketrap token

```text
Usage: flaketrap token create -scope ingest|read|admin [-repo OWNER/NAME] [-name NAME]
       flaketrap token list
       flaketrap token revoke ID
       flaketrap token signout ID

Manages API tokens in the server's database. Ingest tokens upload runs and
read the quarantine list of one repository; read tokens see everything;
admin tokens can also change quarantine. A new token is printed once.
revoke disables a token and signs out every browser that used it; signout
only does the latter.

Flags:
  -db database
        SQLite file or postgres:// URL of the database (env FLAKETRAP_DB) (default flaketrap.db)
  -name label
        label shown in token list
  -repo owner/name
        repository owner/name; required for ingest tokens
  -scope scope
        token scope: ingest, read or admin (required)
```

## flaketrap migrate

```text
Usage: flaketrap migrate [flags]
       flaketrap migrate -from flaketrap.db -db postgres://...

Creates the database or applies pending schema migrations. Every command
does this on open; migrate does only that, for deploy scripts.

With -from it also copies a SQLite file into an empty PostgreSQL database:
results, test states, quarantine, tokens and sign-ins. Stop the server
first, or uploads it accepts during the copy are missing afterwards. The
data in the file stays as it is.

Flags:
  -db database
        SQLite file or postgres:// URL of the database (env FLAKETRAP_DB) (default flaketrap.db)
  -from file
        SQLite file to copy into the PostgreSQL database -db
```
