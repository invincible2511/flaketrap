---
title: Use PostgreSQL
description: Store flaketrap data in PostgreSQL instead of SQLite and run several servers on one database, with the URL, TLS and connection pooler settings.
---

flaketrap keeps its data in a SQLite file by default. Use PostgreSQL when you already run it, when the server has no disk that survives a restart, or when you want to [run several servers](#run-several-servers).

You need PostgreSQL 15 or later and a database with the `UTF8` encoding.

## Create the database

```sql
CREATE ROLE flaketrap LOGIN PASSWORD 'change-me';
CREATE DATABASE flaketrap OWNER flaketrap ENCODING 'UTF8' TEMPLATE template0;
```

flaketrap creates and updates its tables by itself when it starts, so its user must own the database or be allowed to create tables.

## Connect

Put the URL in `FLAKETRAP_DB`:

```sh
export FLAKETRAP_DB='postgres://flaketrap:change-me@db.example.com:5432/flaketrap?sslmode=verify-full'

flaketrap token create -scope admin
flaketrap serve
```

`-db` takes the same URL, but other users of the machine can see it in the process list.

- Percent-encode special characters in the password. For example, `/` becomes `%2F`.
- `sslmode=verify-full` checks the server's certificate. Add `&sslrootcert=/path/ca.pem` if a private authority signed it.
- flaketrap never prints the password in logs, errors or help texts.

## Connections

One server uses up to 10 connections. With PgBouncer or another pooler, use session mode, or connect to PostgreSQL directly. In transaction mode the locks that several servers rely on do not work.

When PostgreSQL restarts or cannot be reached, uploads get a 503 answer and the command-line tool tries again. The server reconnects by itself.

## Run several servers

Several servers can share one database behind a load balancer. If one stops, the others carry on.

- Any server can answer any request. Uploads, logins and test states are in the database, so no sticky sessions are needed.
- One server at a time scores new runs, sends notifications and deletes old results. If it stops, another one takes over within about a minute.
- Give every server the same flags and the same version. To upgrade, stop all of them before you start the new version.
- `-rate` and `-burst` apply to each server on its own, and so does the number of uploads read at the same time.
- `/metrics` counts what one server did, so add the servers up. `flaketrap_tests` and `flaketrap_pending_runs` describe the database and are the same everywhere.

On Kubernetes, set `replicas` to the number you want and leave out the `PersistentVolumeClaim`. Put the URL in a `Secret` and pass it as `FLAKETRAP_DB`.

## Back up

Use `pg_dump` or the backups of your database provider. Nothing is stored outside the database.
