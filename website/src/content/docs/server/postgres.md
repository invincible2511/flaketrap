---
title: Use PostgreSQL
description: Store flaketrap data in PostgreSQL instead of SQLite, with the connection URL, permissions, TLS and connection pooler settings.
---

flaketrap keeps its data in a SQLite file by default. Use PostgreSQL when you already run it, or when the server has no disk that survives a restart.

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

One server uses up to 10 connections. With PgBouncer or another pooler, use session mode, or connect to PostgreSQL directly.

When PostgreSQL restarts or cannot be reached, uploads get a 503 answer and the command-line tool tries again. The server reconnects by itself.

## Back up

Use `pg_dump` or the backups of your database provider. Nothing is stored outside the database.
