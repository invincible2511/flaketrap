#!/usr/bin/env bash
# Checks "flaketrap run -rerun" and "flaketrap verify" with a real test runner:
#
#   fixtures/rerun/check.sh RUNNER FLAKETRAP_BINARY
#
# Every sample suite has tests that fail once, with names that are hard to
# quote or to select, so the rerun has to select each of them, and verify has
# to find each by the key that the report shows.
set -euo pipefail

runner=$1
bin=$(realpath "$2")
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/once" "$work/p"
FT_ONCE=$work/once
command -v cygpath >/dev/null && FT_ONCE=$(cygpath -m "$FT_ONCE")
export FT_ONCE

cd "$work/p"
if [[ $runner != go ]]; then
  # Only what is in git, not what an earlier run installed.
  (cd "$here/../$runner" && git ls-files -z | xargs -0 tar -cf -) | tar -xf -
  rm -rf tests spec/*_spec.rb src/test cypress/e2e Sample.Tests/CalculatorTests.cs
fi
cp -R "$here/$runner/." .

check() {
  local junit=$1 first=$2 again=$3
  "$bin" run -suite s -db ft.db -ingest -sha abc -junit "$junit" -rerun "$again" -rerun-format "$runner" -- bash -c "$first"
  # Exit status 0 alone could also mean that nothing failed.
  "$bin" report -db ft.db -run 1 | tee report.txt
  grep -q ' 0 failed, 0 quarantined, [1-9][0-9]* passed on retry' report.txt

  # On Windows, bash garbles arguments with both kinds of quotes, so pytest
  # fails here.
  local key
  sed -n 's/^  RETRIED \(.*\) \[[^]]*\] [0-9]*\/[0-9]* attempts failed.*/\1/p' report.txt | sort -u >keys.txt
  [[ -s keys.txt ]]
  while IFS= read -r key <&3; do
    rm -f "$FT_ONCE"/*
    if "$bin" verify -test "$key" -format "$runner" -times 2 -junit "$junit" -- bash -c "$again" bash >verify.txt; then
      cat verify.txt
      echo "verify did not see the first failure of $key" >&2
      exit 1
    fi
    grep -F "$key failed in 1 of 2 runs (50%)." verify.txt
  done 3<keys.txt
}

case $runner in
  go)
    gotestsum='go run gotest.tools/gotestsum@v1.13.0 --junitfile reports/report.xml'
    check 'reports/*.xml' "$gotestsum ./..." "$gotestsum -- \"\$@\""
    ;;
  pytest)
    check 'reports/*.xml' 'pytest --junitxml=reports/report.xml' 'pytest --junitxml=reports/report.xml "$@"'
    ;;
  jest)
    npm ci
    jest='npx jest --ci --reporters=default --reporters=jest-junit'
    check 'reports/*.xml' "$jest" "$jest \"\$@\""
    ;;
  vitest)
    npm ci
    vitest='npx vitest run --retry=0 --reporter=junit --outputFile=reports/report.xml'
    check 'reports/*.xml' "$vitest" "$vitest \"\$@\""
    ;;
  playwright)
    npm ci
    check 'reports/*.xml' 'npx playwright test' 'npx playwright test "$@"'
    ;;
  surefire)
    check 'target/surefire-reports/TEST-*.xml' 'mvn -B test' 'mvn -B test "$@"'
    ;;
  gradle)
    sed -i 's/maxRetries.set(2)/maxRetries.set(0)/' build.gradle.kts
    check 'build/test-results/test/TEST-*.xml' 'gradle test' 'gradle test "$@"'
    ;;
  dotnet)
    dotnet build Sample.Tests
    test='dotnet test Sample.Tests --no-build --logger "junit;LogFilePath='$PWD'/reports/{assembly}.xml;MethodFormat=Class"'
    check 'reports/*.xml' "$test" "$test \"\$@\""
    ;;
  rspec)
    bundle install
    rspec='bundle exec rspec --format progress --format RspecJunitFormatter --out reports/report.xml'
    check 'reports/*.xml' "$rspec" "$rspec \"\$@\""
    ;;
  cypress)
    npm ci
    check 'results/*.xml' 'npx cypress run' 'npx cypress run "$@"'
    ;;
  *)
    echo "unknown runner $runner" >&2
    exit 2
    ;;
esac
