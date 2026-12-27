---
title: Install flaketrap
description: Install the flaketrap command on Linux, macOS or Windows, with Go, or as a Docker image.
---

flaketrap is one program with no dependencies. The server and the command-line tool are the same file.

## Linux and macOS

```sh
curl -fsSL https://github.com/invincible2511/flaketrap/releases/download/v0.0.2/flaketrap_0.0.2_linux_amd64.tar.gz | tar -xz flaketrap
sudo mv flaketrap /usr/local/bin/
flaketrap version
```

Replace `linux_amd64` with `linux_arm64`, `darwin_arm64` (Apple silicon) or `darwin_amd64` (Intel Mac) when needed.

## Windows

Download the `windows_amd64` or `windows_arm64` zip from the [releases page](https://github.com/invincible2511/flaketrap/releases), unpack it and put `flaketrap.exe` in a folder on your `PATH`.

## With Go

Go 1.25 or later. No C compiler is needed.

```sh
go install github.com/invincible2511/flaketrap/cmd/flaketrap@v0.0.2
```

## Docker

```sh
docker pull ghcr.io/invincible2511/flaketrap:0.0.2
```

The image runs the server by default. See [Deploy the server](/flaketrap/server/deploy/).

## GitHub Actions

You do not need to install anything. [The action](/flaketrap/ci/github-actions/) downloads and checks the program for you.

## Check what you downloaded

Every release is signed. See [Verify a release](/flaketrap/server/verify-releases/).
