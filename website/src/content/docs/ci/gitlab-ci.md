---
title: Detect flaky tests in GitLab CI
description: Wrap your test job in GitLab CI with flaketrap to detect flaky tests and stop quarantined ones failing your merge request pipelines.
sidebar:
  label: GitLab CI
---

Wrap your test command with `flaketrap run`. The project, commit, branch, merge request, pipeline and job are read from GitLab's own variables.

## Before you start

- A [flaketrap server](/flaketrap/start/quick-start/) that your runners can reach.
- An ingest token for the project. Its `-repo` value must be the project path, for example `acme/api` or `group/subgroup/api`.
- The token saved as the CI/CD variable `FLAKETRAP_TOKEN`, with **Mask variable** on. Turn **Protect variable** off if you want results from merge requests, because GitLab gives protected variables only to protected branches and tags.

## Add it to the job

```yaml
test:
  image: golang:1.25
  variables:
    FLAKETRAP_SERVER: https://flaketrap.example.com
  before_script:
    - curl -fsSL https://github.com/invincible2511/flaketrap/releases/download/v0.0.4/flaketrap_0.0.4_linux_amd64.tar.gz | tar -xz -C /usr/local/bin flaketrap
  script:
    - flaketrap run -suite api -junit 'reports/*.xml' -ingest -- go run gotest.tools/gotestsum@v1.13.0 --junitfile reports/unit.xml ./...
  artifacts:
    when: always
    reports:
      junit: reports/*.xml
```

The `artifacts` part is optional. It keeps GitLab's own test report, which reads the same files.

The job passes when the tests pass, or when every failing test is quarantined.

## Retries

- **`retry:` on the job** and the **Retry** button test the same commit again. flaketrap compares the attempts, so a test that failed and then passed is evidence of a flake.
- GitLab 19.3 and later tell flaketrap the attempt number. Older versions work too: attempts are told apart by what is in the reports.

## Parallel and matrix jobs

With `parallel: N`, each job uploads its own part of the suite and no extra setting is needed. With `parallel: matrix`, pass the axis as the variant so that each leg is scored on its own:

```yaml
  script:
    - flaketrap run -suite api -variant "$DATABASE" -junit 'reports/*.xml' -ingest -- make test
```

## Reports in merge requests

flaketrap posts comments on GitHub only. On GitLab, use the web UI or [notifications](/flaketrap/tasks/notifications/), or print a report in the job log:

```yaml
  after_script:
    - flaketrap report -run-file run-id.txt -format markdown
```

Add `-run-id-file run-id.txt` to the `flaketrap run` command for this.
