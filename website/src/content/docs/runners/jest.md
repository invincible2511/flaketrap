---
title: Find and quarantine flaky tests in Jest
description: Set up jest-junit and flaketrap to detect flaky Jest tests, and see why jest.retryTimes hides them.
sidebar:
  label: Jest
---

Jest needs the [jest-junit](https://github.com/jest-community/jest-junit) reporter:

```sh
npm install --save-dev jest-junit
```

Configure it in `package.json`:

```json
{
  "jest-junit": {
    "outputDirectory": "reports",
    "outputName": "unit.xml",
    "addFileAttribute": "true"
  }
}
```

`addFileAttribute` is important. With it, two tests that have the same title in different files stay two tests, and failures can be annotated in the pull request.

Then run:

```sh
flaketrap run -suite web -junit 'reports/*.xml' -ingest -- \
  npx jest --ci --reporters=default --reporters=jest-junit
```

## jest.retryTimes hides flakes

With `jest.retryTimes(2)`, a test that fails and then passes looks like a plain pass in the report. To find flaky tests, retry the **CI job** instead. The second attempt runs on the same commit, so flaketrap sees both results. See [Make retries visible](/flaketrap/tasks/retries/).

## Skip a quarantined test

```sh
flaketrap quarantine export -suite web -format jest
```

```text
-t '^(?!math passes on the second attempt$)'
```

To pass this on to Jest:

```sh
flaketrap quarantine export -suite web -format jest | xargs npx jest --ci
```

Tests are exported only when they are quarantined with `-mode skip`. See [Skip tests](/flaketrap/tasks/skip-tests/).
