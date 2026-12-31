#!/usr/bin/env bash
# Follows the quick start on the website with its own commands, as somebody
# with a new Go project does. Needs Docker, Go and flaketrap on the PATH.
#
#   scripts/quickstart.sh
set -euo pipefail
cd "$(dirname "$0")/.."
page=website/src/content/docs/start/quick-start.md

die() { echo "quick start: $*" >&2; exit 1; }

# block prints the only shell example of the page that has $1 in it.
block() {
  awk -v want="$1" '
    /^```sh$/ { inside = 1; text = ""; next }
    /^```$/ && inside { inside = 0; if (index(text, want)) { printf "%s", text; n++ } next }
    inside { text = text $0 "\n" }
    END { exit n != 1 }' "$page" || die "want exactly one example with '$1'"
}

# A reader is not in a CI job, whose commit flaketrap would take.
while read -r name; do unset "$name"; done < <(compgen -e | grep -E '^(CI|GITHUB_.*)$')

start=$(block 'docker run')
connect=$(block 'export FLAKETRAP_TOKEN')
run=$(block 'flaketrap run')
init=$(block 'flaketrap init')

work=$(mktemp -d)
trap 'docker rm -f flaketrap >/dev/null 2>&1; docker volume rm flaketrap >/dev/null 2>&1; rm -rf "$work"' EXIT
mkdir "$work/your-repository"
cd "$work/your-repository"
git init -q -b main
git remote add origin https://github.com/acme/api.git
printf 'module example.com/api\n\ngo 1.25\n' >go.mod
printf 'package api\n\nimport "testing"\n\nfunc TestLock(t *testing.T) {}\n' >api_test.go
mkdir -p .github/workflows
cat >.github/workflows/ci.yml <<'YML'
on: push
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: go test ./...
YML
git add .
git -c user.name=t -c user.email=t@example.com commit -q -m first
cd ..

began=$SECONDS
echo "== 1. start the server"
token=$(eval "$start" | tail -n 1)
[[ $token == ft_* ]] || die "no token, but '$token'"
for _ in $(seq 30); do curl -fs http://localhost:8080/healthz >/dev/null && break; sleep 1; done

echo "== 2. send test results"
[[ $connect == *ft_...* ]] || die "the example has no place for the token"
eval "${connect/ft_.../$token}"
eval "$run"

echo "== 3. look at the results"
api() { curl -fsS -H "Authorization: Bearer $token" "http://localhost:8080/api/v1/$1"; }
api runs | grep -q "$(git rev-parse HEAD)" || die "the run is not stored with its commit: $(api runs)"
flaketrap doctor || die "the doctor found a problem"

echo "== 4. connect the CI"
eval "$init" | tee ../shown
grep -q '^+ .*uses: invincible2511/flaketrap@v' ../shown || die "init shows no change"
git diff --quiet || die "init changed a file without -write"
eval "$init -write" >/dev/null
grep -q 'server-url: https://flaketrap.example.com' .github/workflows/ci.yml || die "init -write changed nothing"

echo "quick start: works, in $((SECONDS - began)) seconds"
