---
title: Detect flaky tests in Buildkite
description: Add flaketrap to a Buildkite pipeline step to detect flaky tests and mute quarantined ones, with any test runner.
sidebar:
  label: Buildkite
---

Wrap the test command of your step with `flaketrap run`. The repository, commit, branch, pull request, build and step are read from Buildkite's own variables.

## Before you start

- A [flaketrap server](/flaketrap/start/quick-start/) that your agents can reach.
- An ingest token for the repository, available to the step as `FLAKETRAP_TOKEN`, for example as a Buildkite secret or from an agent hook. Do not put it in the pipeline file.
- `flaketrap` [installed](/flaketrap/start/install/) on the agents or in the image that runs the step.

## Add it to the step

```yaml
steps:
  - label: "Tests"
    key: tests
    env:
      FLAKETRAP_SERVER: https://flaketrap.example.com
    command: flaketrap run -suite api -junit 'reports/*.xml' -ingest -- make test
    retry:
      automatic:
        - exit_status: "*"
          limit: 1
```

Give the step a `key`. flaketrap uses it as the job name; without a key it uses the label.

The automatic retry is optional and useful: it tests the same commit again, so a test that fails and then passes is seen as flaky. Buildkite tells flaketrap the attempt number.

## Builds without a commit

A build started from the UI or the API without a commit reports `HEAD` instead of a SHA. flaketrap ignores that value, because it would make different commits look like one. Pass the real SHA in that case:

```sh
flaketrap run -sha "$(git rev-parse HEAD)" -suite api -junit 'reports/*.xml' -ingest -- make test
```

## Steps in Docker

When the step runs in a container, pass the variables through, or flaketrap cannot see the build. With the Docker plugin, use `propagate-environment: true` and add `FLAKETRAP_TOKEN` to its `environment` list.
