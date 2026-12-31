---
title: Back up, upgrade and monitor
description: Back up the flaketrap SQLite database, upgrade safely, watch Prometheus metrics and control how long results are kept.
---

## Back up

Everything is in the database file. Copy it while the server runs with the `sqlite3` tool:

```sh
sqlite3 /var/lib/flaketrap/flaketrap.db ".backup '/backup/flaketrap.db'"
```

Do not copy the file with `cp` while the server runs, because recent changes may still be in the `-wal` file next to it.

With Docker, stop the server for a moment:

```sh
docker stop flaketrap
docker run --rm --volumes-from flaketrap -v "$PWD":/backup alpine \
  tar -czf /backup/flaketrap.tgz -C /home/nonroot .
docker start flaketrap
```

`flaketrap` is the name of the container. Docker Compose chooses another one, so look it up first with `docker compose ps -a`.

## Upgrade

1. Read the notes on the [releases page](https://github.com/invincible2511/flaketrap/releases).
2. Back up the database.
3. Start the new version with the same database. It updates the database by itself.

To go back, restore the backup and start the old version.

Use the same version of the server and the command. A command older than 0.0.4 mutes every failure of a quarantined test, also in the mode [`mute-known`](/flaketrap/tasks/quarantine/#modes).

Versions before 1.0 may still change commands and the API. The notes say when they do.

## Monitor

- `GET /healthz` answers 200 when the server and its database work.
- `GET /metrics` serves Prometheus metrics.

| Metric | Watch for |
|---|---|
| `flaketrap_uploads_total{result="rejected"}` | Uploads that failed, for example broken reports |
| `flaketrap_pending_runs` | Uploads waiting to be scored. Should fall back to 0 within a minute or two |
| `flaketrap_rescore_errors_total` | Scoring problems. Should stay 0 |
| `flaketrap_rescore_last_seconds` | How long scoring takes |
| `flaketrap_notification_errors_total` | Slack or webhook deliveries that failed |
| `flaketrap_auth_failures_total` | Wrong or revoked tokens |
| `flaketrap_rate_limited_total` | Clients that send too many requests |

Both addresses are open to everyone who can reach the server. They contain numbers only, no test names. Block `/metrics` in your proxy if you do not want it public.

## How long data is kept

Results of single runs are deleted after 30 days. Change this with `-retention`, but keep it above 14 days, which is the period that scoring looks at. The state of each test, quarantine and the audit log are kept. The daily numbers of the [Trends page](/flaketrap/tasks/costs/#see-whether-it-gets-better) are deleted after one year.

## Limits

| Limit | Value |
|---|---|
| Upload | 50 MB compressed (`-max-upload-mb`), 500 MB unpacked, 200,000 tests |
| Requests per token | 10 per second, bursts of 60 (`-rate`, `-burst`) |
| Uploads read at the same time | 2; others wait up to a minute, then get a 503 and the CLI tries again |
| Failure message | 4 KB |
| Repository, suite, branch, commit, variant and job names | 1,000 bytes each |

## How much one server can take

One server on a small machine handles 3 million test results a day on either database. That is 600 runs of 5,000 tests.

We measured this on a GitHub-hosted Linux runner. The database held 14 days of results, which is what scoring reads, and PostgreSQL 18 ran on the same machine with its default settings.

| | SQLite, 1M a day | SQLite, 3M a day | PostgreSQL, 1M a day | PostgreSQL, 3M a day |
|---|---|---|---|---|
| Uploads of 5,000 tests, 4 at a time | 150 a minute | 266 a minute | 504 a minute | 449 a minute |
| One such upload, median | 1.7 s | 1.0 s | 0.4 s | 0.5 s |
| Summary for the pull request, after an upload | 0.5 s | 0.3 s | 0.3 s | 0.3 s |
| Scoring every test, once an hour | 5 s | 8 s | 4 s | 12 s |
| List of flaky and broken tests | 3 ms | 2 ms | 2 ms | 2 ms |
| Memory of flaketrap | 70 MB | 84 MB | 63 MB | 76 MB |
| Database | 1.0 GB | 2.8 GB | 4.1 GB | 9.6 GB |

These are single measurements, meant to show the order of magnitude. The machines differ, and on another one the same version can be half as fast. That is why SQLite looks faster with 3 million results than with 1 million here. With the default retention of 30 days the database is about twice as large. With SQLite, also leave 1 GB free for the `-wal` file next to it, which grows while many uploads arrive and shrinks again later.

The server scores new uploads once a minute, and right away when a pull request waits for the summary. It kept up with the uploads in all four cases.

- Up to about 1 million results a day, SQLite is enough.
- Above that, or when many jobs finish at the same moment, use [PostgreSQL](/flaketrap/server/postgres/).

To measure your own machine, run `go run ./scripts/loadtest -h` in a copy of the [repository](https://github.com/invincible2511/flaketrap).
