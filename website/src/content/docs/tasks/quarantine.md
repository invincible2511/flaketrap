---
title: Quarantine a flaky test
description: Stop a flaky test from failing your builds while it still runs, from the web UI, the command line or automatically.
---

A quarantined test still runs. If it fails, the failure no longer breaks the build. You see when it recovers, and nobody has to delete or comment out the test.

## From the web UI

Sign in with an admin token, open the test and use the quarantine form. Give a reason and an owner, so that people know who is fixing it.

![A test page in the flaketrap web UI with its score, recent results and last failures](../../../assets/ui-test-history.png)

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

Start the server with `-auto-quarantine`. It looks for FLAKY tests when it starts and then every hour (`-full-rescore-every`), and quarantines them for 28 days.

There is a limit: at most 2% of a suite, but at least one test and never more than 50. Above that, nothing is added and you get a warning instead, because so many flaky tests at once usually have one common cause, such as a slow database.

Leave this off if you do not trust everyone who holds an ingest token. Uploaded results decide what counts as flaky.

## Expiry

Entries expire after 28 days, so that quarantine does not become a place where tests are forgotten. Change this with `-days`; `-days 0` means no expiry. With [notifications](/flaketrap/tasks/notifications/) on, you get a reminder three days before.

## When the build still fails

`flaketrap run` turns a failure into a success only when **all** of these are true:

- the test command failed,
- the JUnit reports of this run could all be read,
- every failing test is quarantined.

These always keep the failure:

- **A BROKEN test.** It fails every time, so muting it would hide a real bug.
- **A build error or crash** without a failing test. See the [limits of this](/flaketrap/help/faq/#can-quarantine-hide-a-real-bug).
- **A failing test that is not quarantined.**

## When the server is down

`flaketrap run` then uses the file `.flaketrap/quarantine.yaml` from your repository. Without it, the failure stands. The file does not know which tests became BROKEN since you exported it, so refresh it from time to time:

```sh
flaketrap quarantine export -suite api -o .flaketrap/quarantine.yaml
```
