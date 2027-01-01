<picture>
  <source media="(prefers-color-scheme: dark)" srcset="website/src/assets/logo-dark.svg">
  <img src="website/src/assets/logo-light.svg" alt="" width="72" height="72">
</picture>

# flaketrap

Open source, self-hosted flaky test detection and quarantine for any CI and any test runner.

**[Documentation](https://invincible2511.github.io/flaketrap/)** · [Quick start](https://invincible2511.github.io/flaketrap/start/quick-start/) · [GitHub Actions](https://invincible2511.github.io/flaketrap/ci/github-actions/) · [Releases](https://github.com/invincible2511/flaketrap/releases)

A flaky test passes and fails on the same code. flaketrap reads the JUnit XML your tests already write, keeps the history of every test in a database you run yourself, and finds the flaky ones. Quarantined tests keep running, but their failures stop breaking the build until somebody fixes them.

![The flaketrap web UI listing three flaky tests and one broken test with the builds they broke, the time they cost and their owners](website/src/assets/ui-tests.png)

- **Evidence, not guesses.** A test is FLAKY when it both failed and passed on the same commit, at least twice, or keeps flipping on a protected branch. A test that fails every time is BROKEN, and flaketrap never hides it. See [how scoring works](https://invincible2511.github.io/flaketrap/reference/how-scoring-works/).
- **Shows what to fix first.** For each test you see how many builds it broke, how much time it cost and [who owns it](https://invincible2511.github.io/flaketrap/tasks/owners/), and charts show whether it gets better. See [what flaky tests cost](https://invincible2511.github.io/flaketrap/tasks/costs/).
- **Helps you fix it.** You see [which tests fail with the same error](https://invincible2511.github.io/flaketrap/tasks/shared-errors/), get [a ready command that makes a test fail on your machine](https://invincible2511.github.io/flaketrap/tasks/reproduce/), and your [AI assistant can ask flaketrap](https://invincible2511.github.io/flaketrap/tasks/ai-assistants/) whether a failure is flaky.
- **Works with what you have.** [Go](https://invincible2511.github.io/flaketrap/runners/go/), [pytest](https://invincible2511.github.io/flaketrap/runners/pytest/), [Jest](https://invincible2511.github.io/flaketrap/runners/jest/), [Vitest](https://invincible2511.github.io/flaketrap/runners/vitest/), [Playwright](https://invincible2511.github.io/flaketrap/runners/playwright/), [Cypress](https://invincible2511.github.io/flaketrap/runners/cypress/), [Maven](https://invincible2511.github.io/flaketrap/runners/maven/), [Gradle](https://invincible2511.github.io/flaketrap/runners/gradle/), [RSpec](https://invincible2511.github.io/flaketrap/runners/rspec/), [.NET](https://invincible2511.github.io/flaketrap/runners/dotnet/) and [anything else that writes JUnit XML](https://invincible2511.github.io/flaketrap/runners/other/).
- **Any CI.** A ready-made action for [GitHub Actions](https://invincible2511.github.io/flaketrap/ci/github-actions/), and one command to wrap your tests in [GitLab CI](https://invincible2511.github.io/flaketrap/ci/gitlab-ci/), [Buildkite](https://invincible2511.github.io/flaketrap/ci/buildkite/), [CircleCI](https://invincible2511.github.io/flaketrap/ci/circleci/) and [everywhere else](https://invincible2511.github.io/flaketrap/ci/other-ci/).
- **Runs on your own machine.** One binary and one SQLite file, or PostgreSQL when you need several servers. Test names and failure messages stay with you.

The current release is v0.0.7. Commands, the API and the database schema may still change before 1.0.

## Try it

Score a folder of JUnit reports you already have, without a server:

```sh
go install github.com/invincible2511/flaketrap/cmd/flaketrap@v0.0.7
flaketrap analyze artifacts/
```

Or start the server:

```sh
docker run -d --name flaketrap -p 8080:8080 -v flaketrap:/home/nonroot \
  ghcr.io/invincible2511/flaketrap:0.0.7
docker exec flaketrap /flaketrap token create -scope admin                    # for you
docker exec flaketrap /flaketrap token create -scope ingest -repo acme/api    # for CI
```

and run your tests through the action. `flaketrap init -server https://flaketrap.example.com` makes this change for you, and shows it first:

```yaml
- uses: invincible2511/flaketrap@v0.0.7   # pin to a commit SHA in practice
  with:
    suite: api
    junit: reports/*.xml
    command: go run gotest.tools/gotestsum@v1.13.0 --junitfile reports/unit.xml ./...
    server-url: https://flaketrap.example.com
    token: ${{ secrets.FLAKETRAP_TOKEN }}
```

The [quick start](https://invincible2511.github.io/flaketrap/start/quick-start/) explains each step, and there are other ways to [install](https://invincible2511.github.io/flaketrap/start/install/) it. Put HTTPS in front of the server [before you use it for real](https://invincible2511.github.io/flaketrap/server/deploy/).

## Development

```sh
go vet ./...
go test ./...
go test ./internal/junit -run TestGolden -update                      # refresh parser golden files
go test ./cmd/flaketrap -run TestReferencePages -update-docs          # refresh the reference pages
```

The design is in [docs/DESIGN.md](docs/DESIGN.md). [testdata/README.md](testdata/README.md) explains how each JUnit fixture was produced; the `fixtures` workflow regenerates the reports of the sample projects in `fixtures/`. The website is in `website/` (Node 22.23.4 or later: `npm ci --ignore-scripts`, then `npm run dev`) and is published from `main`.

To release, write the upgrade notes to a file and run `scripts/release.sh X.Y.Z notes.md` on an up-to-date `main` whose CI has passed. It moves every version reference, commits, tags and pushes; the `release` workflow then publishes the binaries, the image and the release page, which opens with your notes. `-n` shows the changes without making them.

## License

Apache-2.0. See [LICENSE](LICENSE).
