---
title: Quick start
description: Start a flaketrap server with Docker, connect your CI and find your first flaky tests in about five minutes.
---

This guide starts a server, sends it one test run and opens the web UI. You need Docker.

## 1. Start the server

```sh
docker run -d --name flaketrap -p 8080:8080 \
  -v flaketrap:/home/nonroot \
  ghcr.io/invincible2511/flaketrap:0.0.6
```

The database lives in the `flaketrap` volume, so it survives restarts and upgrades.

## 2. Create two tokens

```sh
docker exec flaketrap /flaketrap token create -scope admin
docker exec flaketrap /flaketrap token create -scope ingest -repo acme/api
```

The admin token is for you. The ingest token is for CI and works for one repository only. Each token is shown once, so save both now.

## 3. Send a test run

[Install the command-line tool](/flaketrap/start/install/), then wrap your test command with `flaketrap run`. For a Go project:

```sh
export FLAKETRAP_SERVER=http://localhost:8080
export FLAKETRAP_TOKEN=ft_...          # the ingest token

flaketrap run -suite api -repo acme/api -junit 'reports/*.xml' -ingest \
  -sha "$(git rev-parse HEAD)" -branch "$(git branch --show-current)" \
  -- go run gotest.tools/gotestsum@v1.13.0 --junitfile reports/unit.xml ./...
```

For another language, see [how to write JUnit XML](/flaketrap/runners/other/) with your runner.

## 4. Open the web UI

Go to `http://localhost:8080` and sign in with the admin token. Your run is under **Recent runs**.

New tests start as NEW. flaketrap needs at least 5 runs of a test before it calls it FLAKY or HEALTHY, so the list fills up over your next few builds. If your GitHub workflows already store JUnit reports, [import them](/flaketrap/start/import/) and see your flaky tests now.

## Next steps

- Connect your CI: [GitHub Actions](/flaketrap/ci/github-actions/), [GitLab CI](/flaketrap/ci/gitlab-ci/), [Buildkite](/flaketrap/ci/buildkite/), [CircleCI](/flaketrap/ci/circleci/) or [any other](/flaketrap/ci/other-ci/).
- [Make retries visible](/flaketrap/tasks/retries/), the fastest way to find flaky tests.
- [Put HTTPS in front of the server](/flaketrap/server/deploy/) before you use it for real.
