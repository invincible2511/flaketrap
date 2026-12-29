---
title: Find and quarantine flaky tests in Cypress
description: Use mocha-junit-reporter and flaketrap to detect flaky Cypress tests without Cypress Cloud.
sidebar:
  label: Cypress
---

Cypress needs [mocha-junit-reporter](https://github.com/michaelleeallen/mocha-junit-reporter):

```sh
npm install --save-dev mocha-junit-reporter
```

```js
// cypress.config.js
module.exports = defineConfig({
  reporter: 'mocha-junit-reporter',
  reporterOptions: { mochaFile: 'results/[hash].xml' },
});
```

Keep `[hash]` in the file name. Cypress writes one report per spec file, and without it each spec overwrites the last one.

Then run:

```sh
flaketrap run -suite e2e -junit 'results/*.xml' -ingest -- npx cypress run
```

## Retries hide flakes

With `retries` set, the reporter sees only the last attempt, so a test that fails and then passes looks like a plain pass. To find flaky tests, let flaketrap [run the failed tests again](/flaketrap/tasks/rerun/) instead, or retry the CI job. Either way it sees both results. See [Make retries visible](/flaketrap/tasks/retries/).

## Skipping tests

Cypress cannot leave out single tests from the command line, so there is no skip export for it. Quarantine works as usual: the test runs, and its failure does not break the build.
