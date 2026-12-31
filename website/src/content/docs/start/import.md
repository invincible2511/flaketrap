---
title: Import past runs from GitHub Actions
description: Find your flaky tests today. One command reads the JUnit reports of your past GitHub Actions runs, so you do not have to wait for new builds.
sidebar:
  label: Import past runs
---

flaketrap needs several runs of a test before it can call it flaky. If your GitHub workflows already store JUnit reports as artifacts, you have those runs. One command gets them:

```sh
cd your-repository
flaketrap import github
```

```text
Looking for test reports of acme/api since 17 December
Found 142 workflow runs with reports, 284 artifacts in 61 MB:
  suite ci, variant junit-linux: 142 artifacts
  suite ci, variant junit-windows: 142 artifacts
Imported 710000 test results from 284 artifacts.

STATE  SCORE  BROKE  LOST  ...
```

You need flaketrap [on your machine](/flaketrap/start/install/) and a GitHub login: that of the [`gh` command](https://cli.github.com), or a token in `GH_TOKEN` that may read Actions. Nothing changes in your repository.

Add `-dry-run` to see what it would import.

## Into your server

```sh
flaketrap import github -repo acme/api -server https://flaketrap.example.com
```

`FLAKETRAP_TOKEN` must hold the ingest token of the repository. Your GitHub login stays on your machine; the server never gets it.

If the server sends [notifications](/flaketrap/tasks/notifications/), it reports the flaky tests that it finds in the import, too.

## Choose what to import

| Flag | Meaning |
|---|---|
| `-workflow ci.yml` | Only this workflow |
| `-artifact 'junit-*'` | Only artifacts with such a name. What `*` or `?` stands for becomes the variant, here `linux` and `windows` |
| `-suite api` | Name of the suite. Without it, each workflow is a suite with the name of its file |
| `-days 30` | Go back further. Scoring looks at the last 14 days, which is the default |
| `-limit 1000` | More workflow runs than 300 |
| `-forks` | Also pull requests from forks. Leave it out where strangers can open one: they decide what is in their reports, and could make a test look flaky |

**If you will also send new runs with the action,** use the same `-suite`, and a pattern that gives the same variants. Otherwise the old and the new results of a test are counted apart.

## Without changing your workflows

You can run the command again at any time, and it only gets what is new. So a scheduled workflow is enough to keep flaketrap up to date:

```yaml
on:
  schedule:
    - cron: '17 * * * *'
permissions:
  actions: read
jobs:
  import:
    runs-on: ubuntu-latest
    steps:
      - run: |
          curl -fsSL https://github.com/invincible2511/flaketrap/releases/download/v0.0.6/flaketrap_0.0.6_linux_amd64.tar.gz | tar -xz flaketrap
          ./flaketrap import github -artifact 'junit-*' -suite api -days 2
        env:
          GITHUB_TOKEN: ${{ github.token }}
          FLAKETRAP_SERVER: https://flaketrap.example.com
          FLAKETRAP_TOKEN: ${{ secrets.FLAKETRAP_TOKEN }}
```

This finds flaky tests, but it cannot keep a build green. For [quarantine](/flaketrap/tasks/quarantine/) and pull request reports, use [the action](/flaketrap/ci/github-actions/).

## If it finds no reports

The reports must be JUnit XML and stored with `actions/upload-artifact`, also when tests fail:

```yaml
      - run: npm test
      - uses: actions/upload-artifact@v4
        if: always()
        with:
          name: junit-${{ matrix.os }}
          path: reports/*.xml
```

See [how to write JUnit XML](/flaketrap/runners/other/) with your runner. GitHub deletes artifacts after 90 days, or earlier if your settings say so.

## What counts as evidence

A test is flaky when it fails and passes on the same code. The import is careful about what "the same code" is:

- **A workflow run that somebody ran again** is the best evidence. The reports of all its attempts are imported.
- **Systems and versions stay apart.** Each name of an artifact is a variant of its own, so a test that fails only on Windows is not flaky. If one artifact holds the reports of several jobs, their directories are the variants, or the names of the files. Names that only count attempts, such as `retry.xml`, are not: a test that failed first and then passed is what the import looks for.
- **Each run of a pull request counts for itself.** It tests a merge with the target branch, and GitHub does not say with which state of it.
- **Left out** are runs that are not finished, runs that another workflow started, because they can hold the results of any code, and runs that flaketrap already got from the action.
