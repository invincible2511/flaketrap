---
title: Tokens and access
description: Create, revoke and rotate flaketrap API tokens for CI, the web UI and admins, or put the UI behind single sign-on.
---

Uploading, the API and the web UI all need a token. Only `/healthz` and `/metrics` are open. There are three kinds of token:

| Scope | Can do | Use it for |
|---|---|---|
| `ingest` | Upload runs of **one** repository, and read its run summaries and quarantine list | CI |
| `read` | See everything | People who look at the UI, dashboards |
| `admin` | Everything, including changing quarantine | You |

## Create a token

Run this where the database is:

```sh
flaketrap token create -scope ingest -repo acme/api -name "api CI"
flaketrap token create -scope read -name "team"
flaketrap token create -scope admin -name "alex"
```

Without `-db` this uses `flaketrap.db` in the current folder. Name the server's database if it is somewhere else. For the [systemd setup](/flaketrap/server/deploy/#systemd), start the service once, then:

```sh
sudo flaketrap token create -db /var/lib/flaketrap/flaketrap.db -scope admin
```

With Docker, use `docker exec flaketrap /flaketrap` instead of `flaketrap`; the database is found by itself.

A token is shown once. The database keeps only a hash of it, so nobody can look it up later.

Give each person their own admin token. Changes to quarantine are recorded under the token's name.

## Revoke or rotate

```sh
flaketrap token list
flaketrap token revoke 3
```

To rotate, create a new token, put it in your CI, then revoke the old one.

## Signing in

Signing in to the web UI with a token starts a session of 30 days. The browser does not store the token.

- `flaketrap token revoke ID` disables the token and signs out every browser that used it.
- `flaketrap token signout ID` only signs the browsers out.

## Single sign-on

flaketrap has no SSO of its own. If you already have a proxy that checks who somebody is, such as oauth2-proxy or Cloudflare Access, put the server behind it and start it with `-open-ui`. Everybody who gets past the proxy can then read the UI without a token.

Changing quarantine in the UI still needs an admin sign-in, and the API still needs tokens. CI must be able to reach `/api/` through the proxy.
