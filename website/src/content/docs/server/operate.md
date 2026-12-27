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

Results of single runs are deleted after 30 days. Change this with `-retention`, but keep it above 14 days, which is the period that scoring looks at. The state of each test, quarantine and the audit log are kept.

## Limits

| Limit | Value |
|---|---|
| Upload | 50 MB compressed (`-max-upload-mb`), 500 MB unpacked, 200,000 tests |
| Requests per token | 10 per second, bursts of 60 (`-rate`, `-burst`) |
| Uploads read at the same time | 2; others wait up to a minute, then get a 503 and the CLI tries again |
| Failure message | 4 KB |
