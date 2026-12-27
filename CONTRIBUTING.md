# Contributing to flaketrap

Bug reports, JUnit files that flaketrap reads wrongly, and corrections to the documentation are all welcome.

## Report a problem

[Open an issue](https://github.com/invincible2511/flaketrap/issues/new/choose). For a wrong result, attach the JUnit XML if you can, with private names removed.

Do not describe a security problem in a public issue. See [Report a problem](https://invincible2511.github.io/flaketrap/server/security/#report-a-problem).

## Change the code

You need Go 1.25 or later and no C compiler.

```sh
go vet ./...
go test ./...
```

- For anything larger than a small fix, open an issue first so that we agree on the approach. [docs/DESIGN.md](docs/DESIGN.md) explains the decisions made so far.
- Add a test that fails without your change.
- Support for a new test runner needs a real report from that runner. [testdata/README.md](testdata/README.md) explains how the existing ones were made.
- If you change a flag, a help text or `action/action.yml`, refresh the reference pages: `go test ./cmd/flaketrap -run TestReferencePages -update-docs`.
- Commit messages look like `fix(junit): keep the file of a nested suite`, with a body that says why.

## Change the documentation

The pages are Markdown files in `website/src/content/docs`. Every page on the website has an "Edit page" link. To see your change locally you need Node 22.23.4 or later:

```sh
cd website
npm ci --ignore-scripts
npm run dev
```

`npm run build` also checks the links between pages.
