---
title: GitHub Action reference
description: Every input and output of the flaketrap GitHub Action, with defaults.
---

<!-- Generated: go test ./cmd/flaketrap -run TestReferencePages -update-docs -->

See [Detect flaky tests in GitHub Actions](/flaketrap/ci/github-actions/) for a complete workflow.

## Inputs

| Input | Default | Meaning |
|---|---|---|
| `suite` | required | Test suite name, for example api. |
| `junit` | required | Glob of the JUnit XML reports the tests write, for example reports/\*\*/\*.xml. |
| `command` | empty | Test command to run through "flaketrap run". Leave empty to only upload reports written by an earlier step. |
| `rerun-command` | empty | Shell command that runs the failed tests again; it gets them as "$@". Empty means no rerun. |
| `rerun-format` | empty | Test runner that rerun-command uses, for example pytest. Required with rerun-command. |
| `rerun-attempts` | `1` | Run failed tests again at most this many times. |
| `rerun-limit` | `20` | Do not run tests again when more than this number failed. |
| `server-url` | empty | URL of your flaketrap server. Without it the action uses the committed quarantine file and posts no report. |
| `token` | empty | flaketrap ingest token for this repository. Pass it from a secret. |
| `variant` | empty | Matrix axis such as linux or py3.12; scored separately. |
| `quarantine-file` | `.flaketrap/quarantine.yaml` | Committed quarantine file used when the server cannot be reached. |
| `public-url` | empty | Public URL of the flaketrap UI, for links in the report. Defaults to server-url. |
| `comment` | `true` | Post or update a comment on the pull request. Needs pull-requests write permission. |
| `check-run` | `false` | Create a check run on the commit, with annotations on the failing tests. Needs checks write permission. |
| `github-token` | `github.token` | Token used for the pull request comment and the check run. |
| `version` | `0.0.3` | flaketrap release to download, without the leading v. |
| `verify-provenance` | `true` | Check the downloaded release against its GitHub build attestation. |
| `binary` | empty | Path to an existing flaketrap binary; skips the download. |
| `working-directory` | `.` | Directory to run in. |

## Outputs

| Output | Meaning |
|---|---|
| `exit-code` | Exit status of the test command after quarantine, or of the upload. |
| `run-id` | ID of the stored run, when a server is used. |

The step fails when `exit-code` is not 0.
