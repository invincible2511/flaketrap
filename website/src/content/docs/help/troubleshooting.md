---
title: Troubleshooting
description: "Fix common flaketrap problems: tests stay NEW, no flaky tests found, quarantine does not work, uploads fail or names change."
---

## Let flaketrap look first

`flaketrap doctor` checks most of this page for you: the server, the token, what your CI tells about the commit, the uploads of the last 14 days, and your reports. It says how to fix each problem that it finds.

```sh
flaketrap doctor 'reports/*.xml'
```

```text
This CI job
  ok       repository acme/api
  ok       commit c0ffee1234
  ok       branch main

Server https://flaketrap.example.com
  ok       reachable, version 0.0.7
  PROBLEM  The token is for the repository acme/web, but this one is acme/api.
           The names must be exactly the same, with upper and lower case. Create a token for this repository on the server:
           flaketrap token create -scope ingest -repo acme/api
```

Run it where the problem is, for example as a step of the CI job, with the same `FLAKETRAP_SERVER` and `FLAKETRAP_TOKEN`. It changes nothing.

## Every test stays NEW

A test needs 5 runs before it gets another state. Wait for a few more builds.

If a test had more runs than that, its **name probably changes** between runs, so each run looks like a new test. Compare the names:

```sh
flaketrap analyze -state all reports/unit.xml
```

Random ids, dates and temporary paths in names are common causes. Fix the name in the test, or remove the changing part with a pattern. Give the **same** pattern to the server and to `flaketrap run`:

```sh
flaketrap serve -strip ' at 0x[0-9a-f]+'
flaketrap run -strip ' at 0x[0-9a-f]+' ...
```

If only the server has it, the names no longer match and quarantine stops working. The GitHub Action has no input for this yet; fix the name in the test there. Without a server, pass `-strip` to `ingest`, `run` and `analyze`.

## A test that I know is flaky is not found

Check these in order:

1. **Is there enough evidence?** A test must fail and pass on the same commit, on at least 2 commits. Without that, it needs at least 3 changes between pass and fail over at least 20 runs on your main branch.
2. **Do failed runs upload their results?** An upload step after a failed test step is skipped by default in most CIs. `flaketrap run -ingest` always uploads.
3. **Does your runner hide retries?** Many do. See [Make retries visible](/flaketrap/tasks/retries/).
4. **Is the commit known?** Look at the run in the web UI. Without a commit, flaketrap cannot see that the same code failed and passed.
5. **Is your main branch protected?** If it is not called `main` or `master`, start the server with `-protected 'develop,release/*'`.

## The build fails although the test is quarantined

`flaketrap run` prints the reason at the end of the log. The usual ones:

- **Another test failed too**, and that one is not quarantined.
- **The test is BROKEN.** It fails every time, so it is not muted.
- **The error is new.** The log says "quarantined, but this error is new". See [known and new errors](/flaketrap/tasks/quarantine/#known-and-new-errors).
- **The build crashed** or did not compile.
- **The tests did not run inside `flaketrap run`.** Uploading afterwards cannot change the result of an earlier step.
- **The report was not found.** Check the `-junit` pattern, and put it in quotes so that your shell does not expand it.

## No comment on the pull request

- The job needs `pull-requests: write`.
- Pull requests from forks get no comment.
- The action needs `server-url` and `token`.

## 401 or 403 from the server

- **401:** the token is wrong or revoked, or the variable is empty. In GitLab, a protected variable is empty on unprotected branches.
- **403:** an ingest token works for one repository only. Its `-repo` must be exactly the name that your CI reports, such as `acme/api`.

## 413 when uploading

If the answer is an HTML page, a proxy in front of the server limits the size. For nginx, set `client_max_body_size 50m`.

The server itself refuses more than 50 MB compressed (change this with `-max-upload-mb`), 500 MB unpacked or 200,000 tests in one upload. Split larger reports into several suites.

## "exists in 2 repositories; pass repo"

The same suite name is used in several repositories. Add `-repo owner/name` to the command.

## Still stuck?

[Open an issue](https://github.com/invincible2511/flaketrap/issues) with the output of `flaketrap doctor`, the command you ran and what it printed. Remove tokens and private names first.
