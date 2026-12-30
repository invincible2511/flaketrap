---
title: Verify a release
description: Check the signature, checksum and build attestation of flaketrap downloads and container images with cosign and the GitHub CLI.
---

You do not have to do this. The GitHub Action checks its download on its own.

## Archives

With the [GitHub CLI](https://cli.github.com):

```sh
gh attestation verify flaketrap_0.0.5_linux_amd64.tar.gz --repo invincible2511/flaketrap
```

This proves that the archive was built by the release workflow of the flaketrap repository.

With [cosign](https://docs.sigstore.dev), using `checksums.txt`, `checksums.txt.pem` and `checksums.txt.sig` from the release page:

```sh
cosign verify-blob --certificate checksums.txt.pem --signature checksums.txt.sig \
  --certificate-identity-regexp '^https://github.com/invincible2511/flaketrap/.github/workflows/release.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
sha256sum --ignore-missing -c checksums.txt
```

## Container image

```sh
COSIGN_REPOSITORY=ghcr.io/invincible2511/flaketrap-signatures \
cosign verify ghcr.io/invincible2511/flaketrap:0.0.5 \
  --certificate-identity-regexp '^https://github.com/invincible2511/flaketrap/.github/workflows/release.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The signatures live in their own package. Version 0.0.1 is the exception: leave out `COSIGN_REPOSITORY` for it.
