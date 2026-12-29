---
title: Use flaketrap with Jenkins or any other CI
description: Detect flaky tests in Jenkins, TeamCity, Azure Pipelines, Drone or any CI that can run a command. Pass the commit and branch as flags.
sidebar:
  label: Jenkins and any other CI
---

flaketrap works in any CI that can run a command. GitHub Actions, GitLab CI, Buildkite and CircleCI are detected automatically. Everywhere else, you pass a few values yourself.

```sh
export FLAKETRAP_SERVER=https://flaketrap.example.com
export FLAKETRAP_TOKEN=ft_...          # from your CI's secret store

flaketrap run -suite api -junit 'reports/*.xml' -ingest \
  -repo acme/api -sha "$SHA" -branch "$BRANCH" -pr "${PR_NUMBER:-0}" \
  -run-id "$BUILD_ID" -job "$JOB_NAME" \
  -- make test
```

| Flag | Why it matters |
|---|---|
| `-sha` | **Most important.** Lets flaketrap see that one commit both failed and passed. Run flaketrap inside the checkout, so that it also [recognises the same code](/flaketrap/reference/how-scoring-works/#evidence) after a squash or rebase. |
| `-branch` | Runs on `main` and `master` also count pass and fail flips. |
| `-repo` | Needed when one server holds several repositories. |
| `-pr` | Marks pull request runs. Use `0` for branch builds; an empty value is an error. |
| `-run-id`, `-job`, `-attempt` | Tell builds apart, so that a rerun is not taken for a repeated upload. |
| `-commit-time` | Orders runs when builds finish out of order. |

## Jenkins

```groovy
pipeline {
  agent any
  environment {
    FLAKETRAP_SERVER = 'https://flaketrap.example.com'
    FLAKETRAP_TOKEN  = credentials('flaketrap-token')
  }
  stages {
    stage('Test') {
      steps {
        sh '''
          flaketrap run -suite api -junit 'reports/*.xml' -ingest \
            -repo acme/api -sha "$GIT_COMMIT" -branch "${CHANGE_BRANCH:-$BRANCH_NAME}" \
            -pr "${CHANGE_ID:-0}" -run-id "$BUILD_TAG" -- make test
        '''
      }
    }
  }
  post {
    always { junit 'reports/*.xml' }
  }
}
```

`flaketrap-token` is a **Secret text** credential. `BRANCH_NAME`, `CHANGE_ID` and `CHANGE_BRANCH` exist in multibranch pipelines.

## Upload without wrapping the command

If you cannot change how the tests start, upload the reports afterwards:

```sh
flaketrap ingest -suite api -repo acme/api -sha "$SHA" -branch "$BRANCH" 'reports/*.xml'
```

Make sure this step also runs when the tests failed, and that your CI ignores its result: it fails when the server cannot be reached. Detection works the same, but quarantine cannot turn the failed step green.
