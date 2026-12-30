---
title: Reproduce a flaky test on your machine
description: Copy a ready command that runs one flaky test until it fails, as often as its failure rate in CI requires.
sidebar:
  label: Reproduce a failure
---

You can only fix what you can see. The page of a test in the web UI has a ready command under **Reproduce it**:

```text
7 of the last 100 attempts failed. If it fails as often on your machine,
42 runs show the failure with 95% certainty.
```

```sh
go test -failfast -count=42 -run '^TestLock$' example.com/api/store
```

Click the command to select all of it, and paste it into sh, bash or zsh (on Windows for example Git Bash), in the folder where you run the tests. Above it is the command that gets the commit of the last failure.

There is nothing to set up. flaketrap recognizes the test runner from the reports: Go, pytest, Jest, Vitest, Playwright, Cypress, Maven, Gradle, RSpec and .NET.

## If it does not fail

Then your machine is missing something that CI has. Try these, the most common causes first:

1. **Less power.** CI machines are small and busy. Run something else at the same time, or limit the test to one processor, for example with `docker run --cpus 1`.
2. **The other tests.** Shared data or the order can matter. Run the whole file or package, [as described here](/flaketrap/tasks/verify/#when-the-test-fails-only-together-with-others).
3. **The place.** If the test has several variants, the page names the one that failed. Try the same system or browser. Time zone and language differ often, too.

[Shared errors](/flaketrap/tasks/shared-errors/) can also help: if other tests fail with the same error, the cause is probably not in this test.

## After the fix

Run the same command again. If it passes every time, the fix holds with the same certainty, as long as the command did fail before. [`flaketrap verify`](/flaketrap/tasks/verify/) does this too, and shows all the errors it saw.

## Why is there no command?

- The test did not fail in its last 100 results.
- The runs were uploaded before this feature existed, or by a runner that flaketrap does not recognize. New uploads bring the command.
- The test cannot be selected by its name, or the name contains characters that would make the command unsafe to copy.

Some commands run more than the one test: all subtests of a Go test, or the whole class when Java or .NET reports only a display name. Extra options that your project needs, such as a Maven module or a Playwright project, are for you to add.

The command is also in the [API](/flaketrap/reference/api/#one-test).
