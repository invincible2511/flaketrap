#!/usr/bin/env bash
# Steps of the flaketrap GitHub Action. Inputs arrive as environment
# variables, never interpolated into this script, so they cannot inject
# shell code.
set -euo pipefail

repo_url="https://github.com/invincible2511/flaketrap"
bin_dir="${RUNNER_TEMP:-/tmp}/flaketrap-bin"
run_id_file="${RUNNER_TEMP:-/tmp}/flaketrap-run-id"
report_file="${RUNNER_TEMP:-/tmp}/flaketrap-report.md"
check_file="${RUNNER_TEMP:-/tmp}/flaketrap-check.jsonl"

die() {
  echo "::error::flaketrap: $*" >&2
  exit 1
}

sha256() {
  if command -v sha256sum >/dev/null; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

install() {
  mkdir -p "$bin_dir"
  local exe="flaketrap"
  [[ "${RUNNER_OS:-}" == "Windows" ]] && exe="flaketrap.exe"
  if [[ -n "${FT_BINARY:-}" ]]; then
    [[ -x "$FT_BINARY" ]] || die "binary $FT_BINARY is not executable"
    cp "$FT_BINARY" "$bin_dir/$exe"
    echo "$bin_dir" >>"$GITHUB_PATH"
    return
  fi
  [[ "$FT_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$ ]] || die "version must look like 0.0.1, got $FT_VERSION"

  local os arch ext
  case "${RUNNER_OS:-Linux}" in
    Linux) os=linux ;;
    macOS) os=darwin ;;
    Windows) os=windows ;;
    *) die "unsupported runner OS ${RUNNER_OS:-}" ;;
  esac
  case "${RUNNER_ARCH:-X64}" in
    X64) arch=amd64 ;;
    ARM64) arch=arm64 ;;
    *) die "unsupported runner architecture ${RUNNER_ARCH:-}" ;;
  esac
  ext=tar.gz
  [[ "$os" == windows ]] && ext=zip

  local name="flaketrap_${FT_VERSION}_${os}_${arch}.${ext}"
  local base="$repo_url/releases/download/v${FT_VERSION}"
  local tmp
  tmp="$(mktemp -d)"
  curl -fsSL --retry 3 -o "$tmp/$name" "$base/$name" || die "download of $name failed"
  curl -fsSL --retry 3 -o "$tmp/checksums.txt" "$base/checksums.txt" || die "download of checksums.txt failed"
  local want
  want="$(awk -v n="$name" '$2 == n { print $1 }' "$tmp/checksums.txt")"
  [[ -n "$want" ]] || die "$name is not listed in checksums.txt"
  [[ "$(sha256 "$tmp/$name")" == "$want" ]] || die "checksum mismatch for $name"
  # checksums.txt comes from the same release, so it only proves the
  # download is intact. The attestation proves the release workflow of this
  # repository built the archive.
  if [[ "${FT_VERIFY_PROVENANCE:-true}" == "true" ]]; then
    GH_TOKEN="$FT_GH_TOKEN" gh attestation verify "$tmp/$name" --repo invincible2511/flaketrap \
      --signer-workflow invincible2511/flaketrap/.github/workflows/release.yml >/dev/null ||
      die "build provenance of $name could not be verified"
  fi
  if [[ "$ext" == zip ]]; then
    # Git Bash has no unzip, and its own tar cannot read zip files.
    "$(cygpath -u "$SYSTEMROOT")/System32/tar.exe" -xf "$(cygpath -w "$tmp/$name")" -C "$(cygpath -w "$bin_dir")" "$exe"
  else
    tar -xzf "$tmp/$name" -C "$bin_dir" "$exe"
  fi
  rm -rf "$tmp"
  echo "$bin_dir" >>"$GITHUB_PATH"
  "$bin_dir/$exe" version
}

run() {
  local args=(-suite "$FT_SUITE" -run-id-file "$run_id_file")
  [[ -n "${FT_VARIANT:-}" ]] && args+=(-variant "$FT_VARIANT")
  rm -f "$run_id_file"

  local code=0
  if [[ -n "${FT_COMMAND:-}" ]]; then
    args+=(-junit "$FT_JUNIT" -quarantine "$FT_QUARANTINE")
    [[ -n "${FLAKETRAP_SERVER:-}" ]] && args+=(-ingest)
    [[ -n "${FT_RERUN:-}" ]] && args+=(-rerun "$FT_RERUN" -rerun-format "$FT_RERUN_FORMAT"
      -rerun-attempts "$FT_RERUN_ATTEMPTS" -rerun-limit "$FT_RERUN_LIMIT")
    flaketrap run "${args[@]}" -- bash -c "$FT_COMMAND" || code=$?
  else
    [[ -n "${FLAKETRAP_SERVER:-}" ]] || die "without a command, server-url is needed to upload the reports"
    flaketrap ingest "${args[@]}" "$FT_JUNIT" || code=$?
  fi
  echo "exit-code=$code" >>"$GITHUB_OUTPUT"
  if [[ -s "$run_id_file" ]]; then
    echo "run-id=$(tr -d '[:space:]' <"$run_id_file")" >>"$GITHUB_OUTPUT"
  fi
}

report() {
  [[ -n "${FLAKETRAP_SERVER:-}" ]] || return 0
  if flaketrap report -run "$FT_RUN_ID" -format markdown >"$report_file"; then
    cat "$report_file" >>"$GITHUB_STEP_SUMMARY"
    if [[ "${FT_COMMENT:-true}" == "true" && -n "${FT_PR:-}" ]]; then
      comment
    fi
  else
    echo "::warning::flaketrap: could not fetch the run report"
  fi
  if [[ "${FT_CHECK_RUN:-false}" == "true" ]]; then
    check_run
  fi
}

comment() {
  local marker
  marker="$(head -n 1 "$report_file")"
  local existing
  # A plain GET: adding -f would turn it into a POST. The marker reaches jq
  # through the environment, never through the filter text.
  existing="$(FT_MARKER="$marker" gh api --paginate "repos/$GITHUB_REPOSITORY/issues/$FT_PR/comments" \
    --jq '.[] | select(.user.type == "Bot" and (.body | startswith(env.FT_MARKER))) | .id' | head -n 1)" || existing=""
  if [[ -n "$existing" ]]; then
    gh api -X PATCH "repos/$GITHUB_REPOSITORY/issues/comments/$existing" -F "body=@$report_file" >/dev/null ||
      echo "::warning::flaketrap: could not update the pull request comment"
  else
    gh api -X POST "repos/$GITHUB_REPOSITORY/issues/$FT_PR/comments" -F "body=@$report_file" >/dev/null ||
      echo "::warning::flaketrap: could not comment on the pull request (does the job have pull-requests: write?)"
  fi
}

# check_run sends one request per line of the report: the first creates the
# check run, the others add annotations to it.
check_run() {
  local args=(-run "$FT_RUN_ID" -format github-check -head-sha "$FT_HEAD_SHA")
  # An upload-only step exits 0 whatever the tests did, so there the
  # failures decide.
  [[ -n "${FT_COMMAND:-}" ]] && args+=(-exit-code "$FT_EXIT")
  if ! flaketrap report "${args[@]}" >"$check_file"; then
    echo "::warning::flaketrap: could not build the check run"
    return 0
  fi
  local body id=""
  while IFS= read -r body; do
    if [[ -z "$id" ]]; then
      if ! id="$(gh api -X POST "repos/$GITHUB_REPOSITORY/check-runs" --input - --jq .id <<<"$body")"; then
        echo "::warning::flaketrap: could not create the check run (does the job have checks: write?)"
        return 0
      fi
    elif ! gh api -X PATCH "repos/$GITHUB_REPOSITORY/check-runs/$id" --input - <<<"$body" >/dev/null; then
      echo "::warning::flaketrap: could not add every annotation to the check run"
      return 0
    fi
  done <"$check_file"
}

case "${1:-}" in
  install) install ;;
  run) run ;;
  report) report ;;
  *) die "unknown step ${1:-}" ;;
esac
