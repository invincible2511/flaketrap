---
title: Let your AI assistant ask flaketrap (MCP)
description: Connect Claude Code, Cursor, VS Code or another assistant to flaketrap, so it knows which failed tests are flaky and how to reproduce them.
sidebar:
  label: AI assistants (MCP)
---

An assistant that looks at a red build has to guess whether the change broke the test. flaketrap knows. It has an MCP server, so that assistants can ask:

- "CI failed on my pull request 123. Is it my change?"
- "Which flaky test costs us the most? Fix it."
- "Do several of our flaky tests have the same cause?"

The assistant can only read. It cannot quarantine a test or change anything else.

## Connect to your server

The address is that of your flaketrap server with `/mcp` at the end. [Create a read token](/flaketrap/server/tokens/) for it.

**Claude Code**

```sh
claude mcp add --transport http flaketrap https://flaketrap.example.com/mcp \
  --header "Authorization: Bearer $FLAKETRAP_TOKEN"
```

**Cursor** (`~/.cursor/mcp.json`)

```json
{
  "mcpServers": {
    "flaketrap": {
      "url": "https://flaketrap.example.com/mcp",
      "headers": { "Authorization": "Bearer YOUR_READ_TOKEN" }
    }
  }
}
```

**VS Code** (`.vscode/mcp.json`; it asks for the token once and keeps it)

```json
{
  "inputs": [
    { "type": "promptString", "id": "flaketrap", "description": "flaketrap read token", "password": true }
  ],
  "servers": {
    "flaketrap": {
      "type": "http",
      "url": "https://flaketrap.example.com/mcp",
      "headers": { "Authorization": "Bearer ${input:flaketrap}" }
    }
  }
}
```

Do not commit a token to your repository.

## Assistants that can only start a program

[Install flaketrap](/flaketrap/start/install/) on your machine and let the assistant start `flaketrap mcp`. It passes the questions on to the server:

```json
{
  "mcpServers": {
    "flaketrap": {
      "command": "flaketrap",
      "args": ["mcp"],
      "env": {
        "FLAKETRAP_SERVER": "https://flaketrap.example.com",
        "FLAKETRAP_TOKEN": "YOUR_READ_TOKEN"
      }
    }
  }
}
```

[Without a server](/flaketrap/start/without-a-server/), it can read your local database: use `"args": ["mcp", "-db", "/path/to/flaketrap.db"]` and leave out `env`. It then scores new results by itself. With a PostgreSQL address it only reads, because the server does the scoring.

## What it can ask

| Tool | Answer |
|---|---|
| `check_failures` | The failed tests of a pull request, commit, branch or run, with a verdict for each |
| `list_flaky_tests` | Tests by state, owner, quarantine or words in the name or error, those that broke the most builds first |
| `get_test` | One test: how often it fails, its recent errors, and [the command that makes it fail again](/flaketrap/tasks/reproduce/) |
| `list_shared_errors` | [Errors that several flaky tests share](/flaketrap/tasks/shared-errors/) |

The verdicts of `check_failures`:

| Verdict | Meaning |
|---|---|
| `known_flaky` | The test is FLAKY, and this error is known to come and go without a change in the code |
| `flaky_test_but_new_error` | The test is FLAKY, but this error is new. Have a look: it can be a real bug |
| `broken_before_this_change` | The test failed on a protected branch before this change, with the same error |
| `broken_test_but_new_error` | The test was broken before this change, but not with this error. The change may have a second bug |
| `accepted_by_quarantine` | Somebody put the test in quarantine with this error on record. Nothing shows that it is flaky |
| `error_came_and_went` | The test is not FLAKY, but this error came and went without a change in the code at least once, maybe on this very commit |
| `probably_caused_by_this_change` | Nothing in its history excuses the failure |

If a test failed in several jobs of the same commit, the verdict that needs the most attention counts.

For a pull request or a branch, the newest commit with results counts. A protected branch never includes pull requests, because a fork can call its branch `main` too.

## Safety

- Every tool only reads, and a read token is enough. An ingest token is refused.
- Test names and error messages come from your test reports. Whoever can open a pull request can put text into them, even text that is meant for your assistant. flaketrap tells the assistant not to follow such text, but no assistant is perfect. Review what it does, and do not let it run commands without asking you.
- Failure messages are [redacted](/flaketrap/server/security/) before they are stored, so the assistant does not see secrets that flaketrap recognized.
- Requests from web pages are refused.

flaketrap speaks version 2026-07-28 of the protocol, and 2025-11-25 and 2025-06-18 for older assistants. Answers are kept short: at most 30 failed tests and 1,000 characters for each error, so that they do not fill up the assistant's memory.
