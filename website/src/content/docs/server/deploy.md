---
title: Deploy the server
description: Run the flaketrap server with Docker Compose, systemd or Kubernetes, with HTTPS from Caddy or nginx.
---

The server is one program and one SQLite file. A small machine is enough to start with. You can also use [PostgreSQL](/flaketrap/server/postgres/).

:::note
Run exactly one server per SQLite file. To run several servers, [use PostgreSQL](/flaketrap/server/postgres/#run-several-servers).
:::

## Docker Compose with HTTPS

This uses [Caddy](https://caddyserver.com), which gets a certificate by itself. Point your domain at the machine first.

```yaml
# compose.yaml
services:
  flaketrap:
    image: ghcr.io/invincible2511/flaketrap:0.0.7
    command: ["serve", "-public-url", "https://flaketrap.example.com"]
    volumes:
      - flaketrap:/home/nonroot
    restart: unless-stopped
  caddy:
    image: caddy:2
    command: caddy reverse-proxy --from flaketrap.example.com --to flaketrap:8080
    ports: ["80:80", "443:443"]
    volumes:
      - caddy:/data
    restart: unless-stopped
volumes:
  flaketrap:
  caddy:
```

```sh
docker compose up -d
docker compose exec flaketrap /flaketrap token create -scope admin
```

## Behind nginx

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto $scheme;
    client_max_body_size 50m;
    proxy_read_timeout 600s;
}
```

`X-Forwarded-Proto` tells flaketrap that the browser uses HTTPS, so that it marks the login cookie as secure. `client_max_body_size` allows large uploads; nginx stops at 1 MB otherwise.

## systemd

```ini
# /etc/systemd/system/flaketrap.service
[Unit]
Description=flaketrap
After=network-online.target

[Service]
ExecStart=/usr/local/bin/flaketrap serve -db /var/lib/flaketrap/flaketrap.db -addr 127.0.0.1:8080
DynamicUser=yes
StateDirectory=flaketrap
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

To add Slack or webhook secrets, put them in a file that only root can read and add `EnvironmentFile=/etc/flaketrap.env`.

## Kubernetes

Use a `Deployment` with:

- `replicas: 1` and `strategy: { type: Recreate }`, because only one server may use a SQLite file,
- a `PersistentVolumeClaim` mounted at `/home/nonroot`,
- `securityContext: { runAsNonRoot: true, fsGroup: 65532 }`,
- a probe on `/healthz`, port 8080.

## Settings

Everything is set with flags or environment variables. There is no config file.

| Flag | Environment | Default |
|---|---|---|
| `-db` | `FLAKETRAP_DB` | `flaketrap.db` |
| `-addr` | `FLAKETRAP_ADDR` | `:8080` |
| `-public-url` | `FLAKETRAP_PUBLIC_URL` | none |
| `-slack-webhook` | `FLAKETRAP_SLACK_WEBHOOK` | none |
| `-webhook-url` | `FLAKETRAP_WEBHOOK_URL` | none |
| `-webhook-secret` | `FLAKETRAP_WEBHOOK_SECRET` | none |
| `-protected` | | `main,master` |
| `-retention` | | `720h` (30 days) |
| `-auto-quarantine` | | off |
| `-end-quarantine` | | on |

Set `-protected 'main,release/*'` if your main branch has another name. The [command reference](/flaketrap/reference/cli/) lists every flag.
