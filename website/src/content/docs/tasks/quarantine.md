---
title: Quarantine a flaky test
description: Stop a flaky test from failing your builds while it still runs, from the web UI, the command line or automatically.
---

A quarantined test still runs. If it fails the way it usually does, the failure no longer breaks the build. If it fails with a new error, the build breaks as usual, because that may be a real bug.

## Known and new errors

A flaky test can also catch a real bug. So flaketrap mutes only the errors a test is known for:

- the errors on record when you quarantine it, which are the ones under **Recent failures** on its page,
- every error it fails with on a commit where it also passes. The code was the same, so the code is not the cause,
- for a test that is FLAKY only because it keeps [flipping](/flaketrap/reference/how-scoring-works/#evidence): an error that came back on a protected branch after the test had passed again.

Everything else is a new error. The build fails, and the pull request comment says "quarantined, but this error is new". If you think it is only another flake, run the job again on the same commit. When the test then passes, flaketrap learns the error by itself. A build is never muted by an error that it reports for the first time. If a test is retried, the errors of all attempts must be known.

Two errors count as the same when their messages differ only in numbers, times, ids, directories and stack traces. This has limits:

- `expected 5, got 6` and `expected 5, got 7` are the same error, because numbers are ignored.
- Two assertions in one test that print the same text, such as `Should be true`, look the same unless the report shows the source line, as Jest and Playwright do.
- A test that prints something different each time always looks new. Quarantine it with the mode `mute`.

## Modes

| Mode | Failures that are muted |
|---|---|
| `mute-known` (default) | Known errors |
| `mute` | All |
| `skip` | All. The test is also listed for [skipping it completely](/flaketrap/tasks/skip-tests/) |

No mode mutes a BROKEN test.

## From the web UI

Sign in with an admin token, open the test and use the quarantine form. Give a reason and an owner, so that people know who is fixing it. Without an owner, the one from [CODEOWNERS](/flaketrap/tasks/owners/) is shown. Changing the entry later does not accept new errors; to accept all errors on record, remove the test from quarantine and add it again.

![A test page in the flaketrap web UI with its quarantine, its score, its recent results and a chart of its failures per day](../../../assets/ui-test-history.png)

## From the command line

```sh
export FLAKETRAP_SERVER=https://flaketrap.example.com FLAKETRAP_TOKEN=ft_...   # an admin token

flaketrap quarantine add -suite api -key 'example.com/api/store::TestLock/slow_path' \
  -reason 'lock race' -owner @storage
flaketrap quarantine list
flaketrap quarantine rm -suite api -key 'example.com/api/store::TestLock/slow_path'
```

Copy the key from `flaketrap report` or from the web UI. If the same suite name exists in several repositories, add `-repo owner/name`.

## Automatically

Start the server with `-auto-quarantine`. It looks for FLAKY tests when it starts and then every hour (`-full-rescore-every`), and quarantines them for 28 days in the mode `mute-known`.

There is a limit: at most 2% of a suite, but at least one test and never more than 50. Above that, nothing is added and you get a warning instead, because so many flaky tests at once usually have one common cause, such as a slow database.

Leave this off if you do not trust everyone who holds an ingest token. Uploaded results decide what counts as flaky.

## When it ends

### The test is stable

The server takes a test out of quarantine when it no longer fails. All of these must be true:

- no attempt of the test has failed for 7 days, and it has been in quarantine for at least 7 days,
- it has passed 20 or more runs in a row since then,
- if it used to fail rarely, it has passed more runs than that: enough to be 95% sure that it no longer fails as often as before. A test that failed in 1 of 50 runs needs 149,
- it is HEALTHY. If you use variants, no variant is FLAKY or BROKEN, and each one that failed has passed enough runs itself.

Only stored results count, and the server deletes them after 30 days (`-retention`). So a rare failure that is older than that no longer asks for extra runs.

From then on, a failure breaks the build again. The test page shows when this happened, and with [notifications](/flaketrap/tasks/notifications/) on you get a message.

The server checks this every hour, for entries that you added too. Entries with the mode `skip` stay, because those tests may not run at all. To end quarantines only by hand or by date, start the server with `-end-quarantine=false`.

To check a fix without waiting a week, run the test many times with [`flaketrap verify`](/flaketrap/tasks/verify/), then remove it from quarantine yourself.

### The entry expires

Entries expire after 28 days, so that quarantine does not become a place where tests are forgotten. Change this with `-days`; `-days 0` means no expiry. With [notifications](/flaketrap/tasks/notifications/) on, you get a reminder three days before.

## When the build still fails

`flaketrap run` turns a failure into a success only when **all** of these are true:

- the test command failed,
- the JUnit reports of this run could all be read,
- every failure is muted by quarantine.

These always keep the failure:

- **A BROKEN test.** It fails every time, so muting it would hide a real bug.
- **A build error or crash** without a failing test. See the [limits of this](/flaketrap/help/faq/#can-quarantine-hide-a-real-bug).
- **A new error** of a quarantined test, in the mode `mute-known`.
- **A failing test that is not quarantined.**

## When the server is down

`flaketrap run` then uses the file `.flaketrap/quarantine.yaml` from your repository. Without it, the failure stands. The file does not know which tests became BROKEN and which errors became known since you exported it, so refresh it from time to time:

```sh
flaketrap quarantine export -suite api -o .flaketrap/quarantine.yaml
```
