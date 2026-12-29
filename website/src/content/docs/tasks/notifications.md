---
title: Flaky test alerts in Slack or by webhook
description: Get a Slack message or a signed webhook when a test becomes flaky or broken, or when a quarantine ends.
sidebar:
  label: Slack and webhook alerts
---

The server can tell you when something changes. Each event is sent once.

## Slack

Create an [incoming webhook](https://api.slack.com/messaging/webhooks) in Slack, then start the server with:

```sh
export FLAKETRAP_SLACK_WEBHOOK=https://hooks.slack.com/services/...
flaketrap serve -public-url https://flaketrap.example.com
```

`-public-url` puts links to the web UI into the messages.

## What you are told

| Event | Sent when |
|---|---|
| `test.flaky`, `test.broken` | A test becomes FLAKY or BROKEN. |
| `quarantine.broken` | A quarantined test is now BROKEN, so its failures break the build again. |
| `quarantine.expiring` | A quarantine expires in less than three days. Change this with `-remind-before`. |
| `quarantine.ended` | A test is [stable](/flaketrap/tasks/quarantine/#the-test-is-stable), so the server took it out of quarantine. |
| `autoquarantine.over_limit` | A suite has more flaky tests than `-auto-quarantine` may handle. Sent once a week while it lasts. |

Turning notifications on does not flood you with old news: changes older than three days are not sent. The server looks for new events every minute (`-rescore-every`) and puts them into one Slack message, which lists the 20 most important and counts the rest.

## Your own webhook

Use this to open issues in GitHub or Jira, or to post to another chat tool:

```sh
export FLAKETRAP_WEBHOOK_URL=https://hooks.example.com/flaketrap
export FLAKETRAP_WEBHOOK_SECRET=a-long-random-string
```

flaketrap sends a JSON `POST` with up to 100 events:

```json
{
  "events": [
    {
      "id": "3f1c0c5e9a7b4d2e8f60a1b2c3d4e5f6",
      "type": "test.flaky",
      "repo": "acme/api",
      "suite": "api",
      "test_id": 17,
      "test": "example.com/api/store::TestLock/slow_path",
      "state": "FLAKY",
      "since": "2026-12-21T10:05:00Z",
      "url": "https://flaketrap.example.com/tests/17"
    }
  ]
}
```

Some events also have `variant`, `owner`, `reason` and `expires_at`. The `owner` comes from the quarantine entry or from [CODEOWNERS](/flaketrap/tasks/owners/), and can be several names with spaces between them. Fields without a value are left out.

### Answer

Reply with any 2xx status. Anything else is tried again the next time, normally a minute later. If you answer 400, 413 or 422, the events are sent again in smaller groups, so that one bad event does not hold back the rest.

A delivery can repeat if the server stops at the wrong moment. Use `id` to drop duplicates.

### Check the signature

Always do this, so that nobody else can send you events:

```python
import hashlib, hmac, time

def is_valid(headers, body: bytes, secret: str) -> bool:
    timestamp = headers["X-Flaketrap-Timestamp"]
    if abs(time.time() - int(timestamp)) > 300:
        return False
    digest = hmac.new(secret.encode(), timestamp.encode() + b"." + body, hashlib.sha256).hexdigest()
    return hmac.compare_digest("sha256=" + digest, headers["X-Flaketrap-Signature"])
```

Use the raw request body, before any JSON parsing.
