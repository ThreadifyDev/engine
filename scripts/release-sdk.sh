#!/usr/bin/env bash
# Release one Threadify SDK. The root Makefile calls this.
#
#   scripts/release-sdk.sh <sdk> version <x.y.z>   bump the version files and CHANGELOG.md
#   scripts/release-sdk.sh <sdk> check             run the same checks as the SDK's CI
#   scripts/release-sdk.sh <sdk> release           check, tag, publish, then follow the registry
#   scripts/release-sdk.sh <sdk> status            show the tag, release, publish runs and registry
#
# <sdk> is js (node, javascript), python (py) or go (golang).
# DRY_RUN=1 runs the preflight and checks but only prints what would be tagged,
# pushed or published. SKIP_CHECKS=1 skips the local checks.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
DRY_RUN=${DRY_RUN:-0}
SKIP_CHECKS=${SKIP_CHECKS:-0}

die() { printf 'release: %s\n' "$*" >&2; exit 1; }
step() { printf '\n==> %s\n' "$*"; }
run() { if [[ $DRY_RUN == 1 ]]; then printf '[dry run] %s\n' "$*"; else "$@"; fi; }

# ---------------------------------------------------------------- per-SDK setup
# DIR     folder under the workspace root
# REPO    GitHub repository
# WORKFLOW / EVENT   the workflow that publishes, and what starts it
# TRIGGER release: publishing a GitHub release publishes the package (npm)
#         tag:     pushing the tag publishes the package (PyPI, Go)
# NOTES   yes when this script writes the GitHub release notes
#         (Go's workflow writes its own release)
case ${1:-} in
  js|node|javascript)
    SDK=js; DIR=threadify-sdk; REPO=ThreadifyDev/node-sdk
    WORKFLOW=npm-publish.yml; EVENT=release; TRIGGER=release; NOTES=yes ;;
  python|py)
    SDK=python; DIR=threadify-sdk-python; REPO=ThreadifyDev/python-sdk
    WORKFLOW=pypi-publish.yml; EVENT=push; TRIGGER=tag; NOTES=yes ;;
  go|golang)
    SDK=go; DIR=threadify-sdk-go; REPO=ThreadifyDev/go-sdk
    WORKFLOW=release.yml; EVENT=push; TRIGGER=tag; NOTES=no ;;
  "") die "say which SDK: SDK=js, SDK=python or SDK=go" ;;
  *) die "unknown SDK '$1': use js, python or go" ;;
esac
shift
cd "$ROOT/$DIR" 2>/dev/null || die "$ROOT/$DIR not found"

current_version() {
  case $SDK in
    js) node -p "require('./package.json').version" ;;
    python) sed -n 's/^version = "\(.*\)"/\1/p' pyproject.toml | head -1 ;;
    go) tr -d '\r\n' < VERSION ;;
  esac
}

package_name() {
  case $SDK in
    js) node -p "require('./package.json').name" ;;
    python) sed -n 's/^name = "\(.*\)"/\1/p' pyproject.toml | head -1 ;;
    go) awk '/^module /{print $2; exit}' go.mod ;;
  esac
}

# Every place that carries the version must agree before releasing.
versions_agree() {
  local v=$1
  case $SDK in
    js) [[ $(node -p "require('./package-lock.json').version") == "$v" ]] ;;
    python) grep -q "^__version__ = \"$v\"" threadify/__init__.py ;;
    go) true ;;
  esac
}

write_version() {
  local v=$1
  case $SDK in
    js) npm version "$v" --no-git-tag-version >/dev/null ;;
    python)
      sed -i.bak "s/^version = \".*\"/version = \"$v\"/" pyproject.toml
      sed -i.bak "s/^__version__ = \".*\"/__version__ = \"$v\"/" threadify/__init__.py
      rm -f pyproject.toml.bak threadify/__init__.py.bak ;;
    go) printf '%s\n' "$v" > VERSION ;;
  esac
}

version_files() {
  case $SDK in
    js) echo "package.json, package-lock.json" ;;
    python) echo "pyproject.toml, threadify/__init__.py" ;;
    go) echo "VERSION" ;;
  esac
}

run_checks() {
  case $SDK in
    js) npm ci && npm test && npm run test:package ;;
    python) ruff check . && python3 -m pytest -q ;;
    go) go vet ./... && golangci-lint config verify && golangci-lint run ./... && go test -race ./... && (cd examples && go vet ./... && golangci-lint config verify && golangci-lint run ./... && go test -race ./... && go build ./...) ;;
  esac
}

on_registry() {
  local v=$1 name
  name=$(package_name)
  case $SDK in
    js) npm view "$name@$v" version >/dev/null 2>&1 ;;
    python) curl -sf "https://pypi.org/pypi/$name/$v/json" >/dev/null ;;
    # The Go proxy fetches tags on demand, so this also checks the tag is public.
    go) curl -sf "https://proxy.golang.org/$(go_escape "$name")/@v/v$v.info" >/dev/null ;;
  esac
}

registry_url() {
  local v=$1 name
  name=$(package_name)
  case $SDK in
    js) echo "https://www.npmjs.com/package/$name/v/$v" ;;
    python) echo "https://pypi.org/project/$name/$v/" ;;
    go) echo "https://pkg.go.dev/$name@v$v" ;;
  esac
}

registry_latest() {
  local name
  name=$(package_name)
  case $SDK in
    js) npm view "$name" dist-tags --json 2>/dev/null | tr -d '\n ' ;;
    python) curl -sf "https://pypi.org/pypi/$name/json" | python3 -c 'import sys,json;print(json.load(sys.stdin)["info"]["version"])' ;;
    go) curl -sf "https://proxy.golang.org/$(go_escape "$name")/@latest" | tr -d '\n' ;;
  esac
}

# Module paths in proxy URLs write capitals as '!' plus the lower-case letter.
go_escape() { perl -pe 's/([A-Z])/!\l$1/g' <<<"$1"; }

# ------------------------------------------------------------------- helpers
need_gh() {
  command -v gh >/dev/null || die "the GitHub CLI (gh) is required: brew install gh"
  gh auth status >/dev/null 2>&1 || die "run 'gh auth login' first"
}

# The text under a version's CHANGELOG.md heading, without the heading.
# Matches '## [0.5.0] - date' and '## [0.5.0](compare-link) (date)'.
changelog_section() {
  awk -v h="## [$1]" 'index($0, h) == 1 { f = 1; next } f && /^## / { exit } f' CHANGELOG.md
}

remote_tag() { git ls-remote --exit-code --tags origin "refs/tags/$1" >/dev/null 2>&1; }

# ------------------------------------------------------------------ commands
cmd_version() {
  local v=${1:-} old
  old=$(current_version)
  [[ -n $v ]] || die "usage: make sdk-version SDK=$SDK V=<x.y.z>"
  [[ $v =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || die "V must look like 1.2.3, without a leading v"
  [[ $SDK == js || $v != *-* ]] || die "$SDK releases do not take prerelease versions"
  [[ $v != "$old" ]] || die "$DIR is already $v"
  on_registry "$v" && die "$(package_name) $v is already published; pick a new version"
  grep -q "^## \[$v\]" CHANGELOG.md && die "CHANGELOG.md already has a [$v] section"

  write_version "$v"
  # Turn the Unreleased notes into the new version's section, keeping an empty
  # Unreleased heading on top. Each SDK keeps its own heading style.
  V="$v" OLD="$old" D="$(date +%F)" REPO="$REPO" SDK="$SDK" node -e '
    const fs = require("fs");
    const { V, OLD, D, REPO, SDK } = process.env;
    let s = fs.readFileSync("CHANGELOG.md", "utf8");
    const m = s.match(/^## \[?Unreleased\]?[^\n]*$/m);
    if (!m) { console.error("CHANGELOG.md has no Unreleased heading"); process.exit(1); }
    const heading = SDK === "go"
      ? `## [${V}](https://github.com/${REPO}/compare/v${OLD}...v${V}) (${D})`
      : `## [${V}] - ${D}`;
    fs.writeFileSync("CHANGELOG.md", s.replace(m[0], `${m[0]}\n\n${heading}`));
  '
  echo "Bumped $DIR from $old to $v ($(version_files), CHANGELOG.md)."
  if [[ -z $(changelog_section "$v" | tr -d '[:space:]') ]]; then
    echo "The [$v] section of CHANGELOG.md is empty: add the notes before releasing."
  fi
  echo "Next: review CHANGELOG.md, commit and push in $DIR, then run 'make sdk-release SDK=$SDK'."
}

cmd_check() { run_checks; }

cmd_release() {
  need_gh
  local v tag name existing=""
  v=$(current_version); tag="v$v"; name=$(package_name)

  step "Preflight for the $SDK SDK: $name $v ($tag)"
  [[ $(git branch --show-current) == main ]] || die "switch $DIR to main first"
  [[ -z $(git status --porcelain --untracked-files=no) ]] || die "commit or stash the changes in $DIR first"
  git fetch -q origin main --tags
  [[ $(git rev-parse HEAD) == $(git rev-parse origin/main) ]] \
    || die "local main and origin/main differ in $DIR: push or pull first"
  versions_agree "$v" || die "the version files disagree: run 'make sdk-version SDK=$SDK V=$v'"
  [[ -n $(changelog_section "$v" | tr -d '[:space:]') ]] \
    || die "CHANGELOG.md has no notes under '## [$v]'"
  on_registry "$v" && die "$name $v is already published: bump with 'make sdk-version SDK=$SDK V=...'"

  if [[ $TRIGGER == release ]]; then
    # An existing release is a draft (publish it) or a published release whose
    # package publish failed (look at the run instead).
    existing=$(gh release view "$tag" -R "$REPO" --json isDraft -q .isDraft 2>/dev/null || true)
    [[ $existing != false ]] \
      || die "the $tag release is published but $v is not on the registry: run 'make sdk-status SDK=$SDK'"
  elif remote_tag "$tag"; then
    die "$tag is already on GitHub but $v is not published: run 'make sdk-status SDK=$SDK' to see the failed run"
  fi

  if git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
    [[ $(git rev-parse "$tag^{commit}") == $(git rev-parse HEAD) ]] \
      || die "tag $tag exists in $DIR but is not on HEAD; delete it or bump the version"
    echo "Tag $tag already exists on HEAD."
  fi
  echo "Preflight passed."

  if [[ $SKIP_CHECKS != 1 ]]; then
    step "Running the same checks as CI"
    run_checks
  fi

  step "Tagging and pushing $tag"
  git rev-parse -q --verify "refs/tags/$tag" >/dev/null || run git tag -a "$tag" -m "Release $v"
  run git push origin "$tag"
  [[ $TRIGGER == tag ]] && echo "Pushing the tag starts the publish."

  if [[ $NOTES == yes ]]; then
    step "Publishing the GitHub release"
    [[ $TRIGGER == release ]] && echo "Publishing the release starts the publish."
    if [[ $existing == true ]]; then
      run gh release edit "$tag" -R "$REPO" --draft=false
    else
      NOTES_FILE=$(mktemp)
      trap 'rm -f "$NOTES_FILE"' EXIT
      changelog_section "$v" > "$NOTES_FILE"
      local flags=(--verify-tag --title "$tag" --notes-file "$NOTES_FILE")
      [[ $v == *-* ]] && flags+=(--prerelease)
      run gh release create "$tag" -R "$REPO" "${flags[@]}"
    fi
  fi

  if [[ $DRY_RUN == 1 ]]; then
    step "Dry run finished: nothing was tagged, pushed or published"
    return
  fi

  step "Following $WORKFLOW"
  local id="" i
  for i in $(seq 1 30); do
    id=$(gh run list -R "$REPO" --workflow "$WORKFLOW" --event "$EVENT" --limit 10 \
      --json databaseId,headBranch -q "map(select(.headBranch == \"$tag\"))[0].databaseId // empty")
    [[ -n $id ]] && break
    sleep 4
  done
  [[ -n $id ]] || die "no $WORKFLOW run started for $tag: check https://github.com/$REPO/actions"
  gh run watch "$id" -R "$REPO" --exit-status \
    || die "the publish run failed: gh run view $id -R $REPO --log-failed"

  step "Waiting for the registry to list $v"
  for i in $(seq 1 24); do
    if on_registry "$v"; then
      echo "Released: $(registry_url "$v")"
      return
    fi
    sleep 5
  done
  die "the run passed but $v is not listed yet; try 'make sdk-status SDK=$SDK' in a minute"
}

cmd_status() {
  need_gh
  local v tag rel
  v=$(current_version); tag="v$v"
  echo "SDK:          $SDK ($DIR, $REPO)"
  echo "version:      $(package_name) $v"
  if remote_tag "$tag"; then echo "tag:          $tag is on GitHub"; else echo "tag:          $tag is not on GitHub"; fi
  rel=$(gh release view "$tag" -R "$REPO" --json isDraft \
    -q 'if .isDraft then "draft (not published)" else "published" end' 2>/dev/null || echo "none")
  echo "release:      $rel"
  if on_registry "$v"; then echo "registry:     $v is published"; else echo "registry:     $v is not published"; fi
  echo "latest:       $(registry_latest || echo unknown)"
  echo "publish runs ($WORKFLOW):"
  gh run list -R "$REPO" --workflow "$WORKFLOW" --limit 3
}

case ${1:-} in
  version) cmd_version "${2:-}" ;;
  check) cmd_check ;;
  release) cmd_release ;;
  status) cmd_status ;;
  *) die "usage: scripts/release-sdk.sh <js|python|go> version <x.y.z> | check | release | status" ;;
esac
