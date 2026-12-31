---
title: Find flaky tests in Go
description: Detect and quarantine flaky Go tests with gotestsum or go-junit-report and flaketrap, including reruns and subtests.
sidebar:
  label: Go
---

`go test` does not write JUnit XML itself. Use [gotestsum](https://github.com/gotestyourself/gotestsum), which wraps `go test`:

```sh
flaketrap run -suite api -junit 'reports/*.xml' -ingest -- \
  go run gotest.tools/gotestsum@v1.13.0 --junitfile reports/unit.xml ./...
```

Arguments for `go test` go after another `--`:

```sh
flaketrap run -suite api -junit 'reports/*.xml' -ingest -- \
  go run gotest.tools/gotestsum@v1.13.0 --junitfile reports/unit.xml -- -race ./...
```

**With a Go version before 1.24,** `go run` switches to a newer Go, because gotestsum needs one, and then your tests run with the newer one too. Install gotestsum in a step of its own instead, which uses the Go that you set up:

```sh
GOBIN="$PWD/bin" GOTOOLCHAIN=auto go install gotest.tools/gotestsum@v1.13.0
bin/gotestsum --junitfile reports/unit.xml ./...
```

## Find flakes faster with reruns

gotestsum can rerun failed tests, and flaketrap sees every attempt:

```sh
gotestsum --junitfile reports/unit.xml --rerun-fails=2 --packages=./...
```

A test that fails and then passes is evidence of a flake, even though the build stays green.

## go-junit-report

This works too, but pipe carefully: `-set-exit-code` keeps the failure status.

```sh
mkdir -p reports
go test -v ./... 2>&1 | go-junit-report -set-exit-code > reports/unit.xml
```

## Test names

A key is the package path and the test name, with subtests after a slash:

```text
example.com/api/store::TestLock/slow_path
```

Avoid random or time-based subtest names. Each new name looks like a new test. If you cannot change them, remove the changing part with [`-strip`](/flaketrap/help/troubleshooting/).

## Skip a quarantined test

```sh
flaketrap quarantine export -suite api -format go-skip
```

```text
go test -skip '^TestLock$/^slow_path$' example.com/api/store
```

This needs Go 1.20 or later. See [Skip tests](/flaketrap/tasks/skip-tests/).

## Compile errors

A package that does not build is reported as one failed entry, `<package>::TestMain`. The build stays red, unless somebody quarantines that entry itself, so do not do that.
