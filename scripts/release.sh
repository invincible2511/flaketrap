#!/usr/bin/env bash
# Publishes a release: moves every version reference, commits, tags and
# pushes. The release workflow builds from the tag.
#
#   scripts/release.sh [-n] X.Y.Z NOTES.md   release; -n only shows the diff
#   scripts/release.sh check [X.Y.Z]         do all references agree?
set -euo pipefail
cd "$(dirname "$0")/.."

semver='[0-9]+\.[0-9]+\.[0-9]+'
# What precedes a version in the README and the website that has to be the
# newest one.
# shellcheck disable=SC2016 # the backticks are markdown
before='(flaketrap(@v|:|_)|flaketrap/releases/download/v|current release is v|`version` \| `)'

die() { echo "release: $*" >&2; exit 1; }

docs() { git ls-files README.md 'website/src/content/docs/*.md' 'website/src/content/docs/*.mdx'; }

action_version() { sed -n '/^  version:/,/default:/s/.*default: "\(.*\)"/\1/p' "${1:-action.yml}"; }

check() {
  local want=${1:-$(action_version)} found file
  for file in action.yml action/action.yml; do
    [ "$(action_version $file)" = "$want" ] || die "$file installs $(action_version $file), want $want"
  done
  found=$(docs | xargs grep -HoE "$before$semver") || die "no version found in the documentation"
  if grep -vE "[^0-9.]${want//./\\.}\$" <<<"$found" >&2; then
    die "the documentation does not name $want in the places above"
  fi
}

if [ "${1:-}" = check ]; then
  check "${2:-}"
  exit
fi

dry=
if [ "${1:-}" = -n ]; then
  dry=1
  shift
fi
[ $# = 2 ] || die "usage: scripts/release.sh [-n] X.Y.Z NOTES.md"
version=$1 notes=$2 tag=v$1
[[ $version =~ ^$semver$ ]] || die "version must look like 0.0.3, got $version"
[ -s "$notes" ] || die "$notes is missing or empty"
[ -z "$(git status --porcelain)" ] || die "commit or stash your changes first"

git fetch --quiet --tags origin main
head=$(git rev-parse HEAD)
[ "$(git symbolic-ref --short HEAD)" = main ] || die "switch to main first"
[ "$head" = "$(git rev-parse origin/main)" ] || die "main and origin/main differ"
last=$(git tag --list 'v*' --sort=-v:refname | head -n 1)
[ "$(printf '%s\n' "$last" "$tag" | sort -V | tail -n 1)" = "$tag" ] && [ "$last" != "$tag" ] ||
  die "$tag is not newer than $last"
ci=$(gh run list --workflow ci.yml --commit "$head" --limit 1 --json conclusion --jq '.[].conclusion')
[ "$ci" = success ] || die "CI has not passed on $head"

undo() {
  git tag -d "$tag" >/dev/null 2>&1 || true
  git reset --quiet --hard "$head"
}
trap undo EXIT

docs | xargs sed -i -E "s#$before$semver#\\1$version#g"
sed -i -E "/^  version:/,/default:/s/default: \"$semver\"/default: \"$version\"/" action.yml action/action.yml
check "$version"
git --no-pager diff
if [ -n "$dry" ]; then
  echo "dry run: nothing was committed or pushed"
  exit
fi

# Sign with the identity of the last release, whatever this clone is set to.
name=$(git for-each-ref --format='%(taggername)' "refs/tags/$last")
email=$(git for-each-ref --format='%(taggeremail:trim)' "refs/tags/$last")
[ -n "$name" ] && [ -n "$email" ] || die "$last is not an annotated tag"
export GIT_AUTHOR_NAME=$name GIT_AUTHOR_EMAIL=$email GIT_COMMITTER_NAME=$name GIT_COMMITTER_EMAIL=$email

git commit --quiet -m "chore(release): $tag" -a
# Keep lines that start with #; they are headings here.
{ printf 'flaketrap %s\n\n' "$tag"; cat "$notes"; } | git tag -a "$tag" --cleanup=whitespace -F -
git push --atomic origin main "refs/tags/$tag"
trap - EXIT
echo "pushed $tag as $name <$email>; follow it with: gh run watch"
