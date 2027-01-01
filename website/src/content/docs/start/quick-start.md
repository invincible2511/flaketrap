---
title: Quick start
description: Start a flaketrap server with Docker, connect your CI and find your first flaky tests in about five minutes.
---

You need Docker for the server, and [flaketrap on your machine](/flaketrap/start/install/).

## 1. Start the server

```sh
docker run -d --name flaketrap -p 8080:8080 -v flaketrap:/home/nonroot \
  ghcr.io/invincible2511/flaketrap:0.0.7
docker exec flaketrap /flaketrap token create -scope admin
```

The second command prints a token once. Keep it: you need it now and to sign in.

## 2. Send test results

```sh
export FLAKETRAP_SERVER=http://localhost:8080
export FLAKETRAP_TOKEN=ft_...          # the token
cd your-repository
```

**If your GitHub workflows store JUnit reports,** import the last two weeks and see your flaky tests now:

```sh
flaketrap import github
```

**If not,** run your tests through flaketrap. For Go:

```sh
flaketrap run -suite api -repo acme/api -junit 'reports/*.xml' -ingest -- \
  go run gotest.tools/gotestsum@v1.13.0 --junitfile reports/unit.xml ./...
```

Other languages need [another command](/flaketrap/runners/other/). A test starts as NEW, and flaketrap needs at least 5 runs before it calls it FLAKY or HEALTHY.

## 3. Look at the results

Open `http://localhost:8080` and sign in with the token.

## 4. Connect your CI

Your CI needs a server that it can reach, so [deploy it with HTTPS](/flaketrap/server/deploy/) first. Then let flaketrap change your workflow:

```sh
flaketrap init -server https://flaketrap.example.com
```

It shows the change, and what is left to do. Nothing is written until you add `-write`. There is a guide for [GitHub Actions](/flaketrap/ci/github-actions/), [GitLab CI](/flaketrap/ci/gitlab-ci/), [Buildkite](/flaketrap/ci/buildkite/), [CircleCI](/flaketrap/ci/circleci/) and [any other CI](/flaketrap/ci/other-ci/).

If something does not work, `flaketrap doctor` finds out why. Next, [make retries visible](/flaketrap/tasks/retries/): it is the fastest way to find flaky tests.
