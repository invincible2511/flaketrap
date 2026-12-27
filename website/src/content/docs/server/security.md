---
title: Security and privacy
description: What data flaketrap stores, how it protects tokens and secrets, and what an attacker with an ingest token could do.
---

## What is stored

- Names of tests, suites, repositories, branches and commits.
- Results and durations.
- The last 5 failure messages of each test, at most 4 KB each.

Standard output and error output are never stored. flaketrap sends nothing to anybody except to the Slack or webhook address that you set.

## Secrets in failure messages

GitHub tokens, AWS keys, JWTs, bearer tokens and flaketrap's own tokens are removed before a message is stored. Add your own patterns on the server:

```sh
flaketrap serve -redact 'sk_live_[A-Za-z0-9]+' -redact 'password=\S+'
```

## Tokens

- Tokens are random 256-bit values. The database holds only their SHA-256 hashes.
- `flaketrap run` removes `FLAKETRAP_TOKEN`, `GH_TOKEN` and `GITHUB_TOKEN` from the environment of your test command, and `FLAKETRAP_DB` if it is a PostgreSQL URL. It keeps `PGPASSWORD`, because your tests may need it. This prevents accidental leaks. It does not stop hostile test code that runs on the same machine.
- The server holds no GitHub credentials. Comments and check runs are posted by the action with the job's own token.

## What somebody with an ingest token can do

They can upload results for one repository, and results decide what is flaky. With `-auto-quarantine` on, they could make a test look flaky and get it muted. So:

- keep ingest tokens in your CI's secret store,
- leave `-auto-quarantine` off if you do not trust everybody who can read them.

They cannot read other repositories or change quarantine directly. They can slow the server down for everybody with many large uploads. `-h` of `flaketrap serve` lists the limits for uploads.

## Web UI

- Sessions last 30 days and end when you sign out or the token is revoked.
- Changes need an admin session and are refused when they come from another website.
- Each change is written to an audit log with the name of the token.

Always use HTTPS. See [Deploy the server](/flaketrap/server/deploy/).

## Report a problem

Please do not describe a security problem in a public issue. [Report it privately on GitHub](https://github.com/invincible2511/flaketrap/security/advisories/new) instead; only the maintainer can read it.
