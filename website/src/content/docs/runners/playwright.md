---
title: Find and quarantine flaky tests in Playwright
description: Make Playwright's JUnit reporter show retries, then detect and quarantine flaky end-to-end tests with flaketrap.
sidebar:
  label: Playwright
---

Playwright has a JUnit reporter built in. Turn on `includeRetries`, because the default report hides tests that passed on a retry:

```js
// playwright.config.js
module.exports = defineConfig({
  retries: 2,
  reporter: [
    ['list'],
    ['junit', { outputFile: 'reports/e2e.xml', includeRetries: true }],
  ],
});
```

If you cannot change the config, set `PLAYWRIGHT_JUNIT_INCLUDE_RETRIES=1` instead.

Then run:

```sh
flaketrap run -suite e2e -junit 'reports/*.xml' -ingest -- npx playwright test
```

Now a test that fails and passes on retry is evidence of a flake, even though the build stays green.

## Browsers and projects

Each Playwright project (`chromium`, `firefox` and so on) is scored on its own as a variant. A test that is flaky only in Firefox shows up as exactly that.

## Test names

```text
math.spec.js::math › passes on the second attempt
```

The `›` is part of the key. Copy keys from `flaketrap report` or the web UI instead of typing them.

## Skip a quarantined test

```sh
flaketrap quarantine export -suite e2e -format playwright
```

```text
--grep-invert '(?:^| )math\.spec\.js math passes on the second attempt(?: @\S+)*$'
```

To pass this on to Playwright:

```sh
flaketrap quarantine export -suite e2e -format playwright | xargs npx playwright test
```

Tests are exported only when they are quarantined with `-mode skip`. See [Skip tests](/flaketrap/tasks/skip-tests/).
