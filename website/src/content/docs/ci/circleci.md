---
title: Detect flaky tests in CircleCI
description: Use flaketrap in a CircleCI job to detect flaky tests from JUnit XML and keep quarantined tests from failing your builds.
sidebar:
  label: CircleCI
---

Wrap your test command with `flaketrap run`. The project, commit, branch, pull request, workflow and job are read from CircleCI's own variables.

## Before you start

- A [flaketrap server](/flaketrap/start/quick-start/) that your jobs can reach.
- An ingest token for the project, saved as `FLAKETRAP_TOKEN` under **Project Settings > Environment Variables** or in a context.

## Add it to the job

```yaml
version: 2.1
jobs:
  test:
    docker:
      - image: cimg/go:1.25
    environment:
      FLAKETRAP_SERVER: https://flaketrap.example.com
    steps:
      - checkout
      - run:
          name: Install flaketrap
          command: |
            mkdir -p ~/bin
            curl -fsSL https://github.com/invincible2511/flaketrap/releases/download/v0.0.2/flaketrap_0.0.2_linux_amd64.tar.gz | tar -xz -C ~/bin flaketrap
            echo 'export PATH="$HOME/bin:$PATH"' >> "$BASH_ENV"
      - run:
          name: Test
          command: flaketrap run -suite api -junit 'reports/*.xml' -ingest -- go run gotest.tools/gotestsum@v1.13.0 --junitfile reports/unit.xml ./...
      - store_test_results:
          path: reports
workflows:
  main:
    jobs:
      - test
```

`store_test_results` is optional. It keeps CircleCI's own test view, which reads the same files.

## Rerun from failed

**Rerun workflow from failed** tests the same commit again. flaketrap compares the two runs, so a test that failed and then passed is evidence of a flake.

## Parallelism

With `parallelism` set, each container uploads its own part of the suite. No extra setting is needed.
