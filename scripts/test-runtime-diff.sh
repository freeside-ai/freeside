#!/usr/bin/env bash
# Hermetic runtime-diff fixtures: a synthetic repository and a go stand-in
# on PATH, with no network access and no real toolchain. The --surfaces
# cases also need jq, which the mode itself requires.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
CHECK=$SCRIPT_DIR/runtime-diff.sh
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
export GIT_AUTHOR_DATE='2026-01-01T00:00:00Z'
export GIT_COMMITTER_DATE='2026-01-01T00:00:00Z'
unset GIT_DIR GIT_WORK_TREE

# The stand-in "binary" is a digest of go.mod and the non-test Go sources,
# so a test-only edit leaves it unchanged and a main.go edit changes it, as
# the real reproducible build does. A source containing BUILD_FAILS fails.
# With GO_MUST_NOT_RUN set, any call fails and says so.
mkdir "$TMP/bin"
cat >"$TMP/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
if [ -n "${GO_MUST_NOT_RUN-}" ]; then
  echo "stand-in go: called" >&2
  exit 1
fi
[ "${1-}" = build ] || exit 2
out=''
while [ "$#" -gt 0 ]; do
  case $1 in
    -o) out=$2; shift 2 ;;
    *) shift ;;
  esac
done
[ -n "$out" ] || exit 2
sources=$(find . \( -name go.mod -o -name '*.go' \) ! -name '*_test.go' | LC_ALL=C sort)
if grep -q BUILD_FAILS $sources; then
  echo "stand-in go: build failed" >&2
  exit 1
fi
for f in $sources; do printf '%s\n' "$f"; cat "$f"; done | git hash-object --stdin >"$out"
GO
chmod +x "$TMP/bin/go"
export PATH="$TMP/bin:$PATH"

pass=0
fail=0
OUT=''
RC=0
CASE=''

assert_rc() {
  if [ "$RC" -eq "$1" ]; then
    pass=$((pass + 1))
  else
    echo "FAIL [$CASE]: expected rc=$1, got rc=$RC: $OUT"
    fail=$((fail + 1))
  fi
}

assert_contains() {
  if [[ $OUT == *"$1"* ]]; then
    pass=$((pass + 1))
  else
    echo "FAIL [$CASE]: missing '$1': $OUT"
    fail=$((fail + 1))
  fi
}

assert_not_contains() {
  if [[ $OUT != *"$1"* ]]; then
    pass=$((pass + 1))
  else
    echo "FAIL [$CASE]: unexpected '$1': $OUT"
    fail=$((fail + 1))
  fi
}

REPO=$TMP/repo
commit() { # <message>; prints the new commit SHA
  git -C "$REPO" add -A
  git -C "$REPO" commit -qm "$1"
  git -C "$REPO" rev-parse HEAD
}

git init -q -b main "$REPO"
mkdir -p "$REPO/daemon/cmd/freesided" "$REPO/docs" "$REPO/images/x"
printf 'module example.invalid/daemon\n\ngo 1.26\n' >"$REPO/daemon/go.mod"
printf 'package main\n\nvar version string\n\nfunc main() {}\n' >"$REPO/daemon/cmd/freesided/main.go"
printf 'package main\n' >"$REPO/daemon/cmd/freesided/main_test.go"
printf 'Docs\n' >"$REPO/docs/a.md"
printf 'FROM scratch\n' >"$REPO/images/x/Containerfile"
C0=$(commit base)
printf 'More docs\n' >>"$REPO/docs/a.md"
C1=$(commit docs)
printf '\nfunc TestNothing() {}\n' >>"$REPO/daemon/cmd/freesided/main_test.go"
C2=$(commit test)
printf '\nfunc helper() {}\n' >>"$REPO/daemon/cmd/freesided/main.go"
C3=$(commit main)
printf 'LABEL x=y\n' >>"$REPO/images/x/Containerfile"
C4=$(commit image)
mkdir -p "$REPO/prompts" "$REPO/policy" "$REPO/scripts" "$REPO/daemon/cmd/freeside-export" "$REPO/daemon/cmd/freeside-commit-plan"
printf 'prompt\n' >"$REPO/prompts/p.md"
printf 'policy\n' >"$REPO/policy/p.yaml"
printf '#!/bin/sh\n' >"$REPO/scripts/build-x-image.sh"
printf '#!/bin/sh\n' >"$REPO/scripts/build-x.sh"
printf 'package main\n' >"$REPO/daemon/cmd/freeside-export/main_test.go"
printf 'package main\n' >"$REPO/daemon/cmd/freeside-commit-plan/main_test.go"
C5=$(commit flagged)
printf '\n// BUILD_FAILS\n' >>"$REPO/daemon/cmd/freesided/main.go"
C6=$(commit broken)

# The --surfaces fixture is a branch off the default-mode commits, so their
# SHAs and cases stay as they were and main stays checked out: the mode
# reads commits, never the working tree. The recipe mirrors this repository's
# shape: four app stand-ins, one convergence stand-in whose selector adds
# daemon/, a project_image command, and a macos_host history command.
git -C "$REPO" checkout -q -b surfaces
mkdir -p "$REPO/.freeside" "$REPO/app/Sources" "$REPO/daemon/internal/projectimage" "$REPO/tools/x"
cat >"$REPO/.freeside/verify.json" <<'JSON'
{
  "run_all_on": [".freeside/verify.json", ".github/workflows/"],
  "commands": [
    {"argv": ["bash", "scripts/check.sh", "daemon", "test"], "room": "project_image", "paths": ["daemon/"]},
    {"argv": ["bash", "scripts/history-check.sh"], "room": "macos_host", "history": true},
    {"argv": ["bash", "scripts/check.sh", "app", "format"], "room": "macos_host", "paths": ["app/", "api/openapi.yaml"]},
    {"argv": ["env", "APP_MACVERIFY=1", "bash", "scripts/check.sh", "app", "test"], "room": "macos_host", "paths": ["app/", "api/openapi.yaml"]},
    {"argv": ["env", "APP_MACVERIFY=1", "bash", "scripts/check.sh", "app", "build-mac"], "room": "macos_host", "paths": ["app/", "api/openapi.yaml"]},
    {"argv": ["env", "APP_MACVERIFY=1", "bash", "scripts/check.sh", "app", "build-ios"], "room": "macos_host", "paths": ["app/", "api/openapi.yaml"]},
    {"argv": ["env", "APP_MACVERIFY=1", "bash", "scripts/check.sh", "convergence", "run"], "room": "macos_host", "paths": ["app/", "daemon/"]}
  ]
}
JSON
printf 'app\n' >"$REPO/app/Sources/a.swift"
printf 'package projectimage\n' >"$REPO/daemon/internal/projectimage/builder.go"
printf 'sum\n' >"$REPO/tools/x/go.sum"
S0=$(commit surfaces-base)
printf 'More docs\n' >>"$REPO/docs/a.md"
S1=$(commit surfaces-docs)
printf '\nfunc other() {}\n' >>"$REPO/daemon/cmd/freesided/main.go"
S2=$(commit surfaces-daemon)
printf 'more app\n' >>"$REPO/app/Sources/a.swift"
S3=$(commit surfaces-app)
printf '\n// builder\n' >>"$REPO/daemon/internal/projectimage/builder.go"
S4=$(commit surfaces-builder)
printf 'more sum\n' >>"$REPO/tools/x/go.sum"
S5=$(commit surfaces-manifest)
mkdir -p "$REPO/.github/workflows"
printf 'on: push\n' >"$REPO/.github/workflows/ci.yml"
S6=$(commit surfaces-run-all-on)
git -C "$REPO" commit -q --allow-empty -m surfaces-empty
S7=$(git -C "$REPO" rev-parse HEAD)
printf '\n// verify edit\n' >>"$REPO/docs/a.md"
jq '.commands[0].paths += ["docs/"]' "$REPO/.freeside/verify.json" >"$TMP/verify.json"
mv "$TMP/verify.json" "$REPO/.freeside/verify.json"
S8=$(commit surfaces-recipe)
# A path that isn't valid UTF-8 goes in by plumbing, since some
# filesystems refuse to create it; the checkout below never writes it.
blob=$(printf 'bytes\n' | git -C "$REPO" hash-object -w --stdin)
git -C "$REPO" update-index --add --cacheinfo "100644,$blob,docs/z$(printf '\377').txt"
git -C "$REPO" commit -qm surfaces-non-utf8
S9=$(git -C "$REPO" rev-parse HEAD)
git -C "$REPO" checkout -q main

run_check() { # [runtime-diff arguments...]; runs from a subdirectory
  RC=0
  OUT=$(cd "$REPO/docs" && bash "$CHECK" "$@" 2>&1) || RC=$?
}

CASE=same-sha
run_check "$C0" "$C0"
assert_rc 0
assert_contains "runtime-diff: carries"
assert_not_contains "pass build:"

CASE=docs-only
run_check "$C0" "$C1"
assert_rc 0
assert_contains "$(printf 'M\tdocs/a.md')"
assert_contains "pass build: "
assert_contains "runtime-diff: carries"

CASE=test-only
run_check "$C1" "$C2"
assert_rc 0
assert_contains "runtime-diff: carries"

CASE=main-go
run_check "$C2" "$C3"
assert_rc 1
assert_contains "runtime-diff: changed: freesided differs"
assert_not_contains "path "

CASE=image-only
run_check "$C3" "$C4"
assert_rc 1
assert_contains "runtime-diff: changed: path images/x/Containerfile"
assert_not_contains "freesided differs"

CASE=both
run_check "$C2" "$C4"
assert_rc 1
assert_contains "runtime-diff: changed: freesided differs; path images/x/Containerfile"

CASE=every-flagged-path
run_check "$C4" "$C5"
assert_rc 1
assert_contains "runtime-diff: changed: path daemon/cmd/freeside-commit-plan/main_test.go; path daemon/cmd/freeside-export/main_test.go; path policy/p.yaml; path prompts/p.md; path scripts/build-x-image.sh"
assert_not_contains "path scripts/build-x.sh"
assert_not_contains "freesided differs"

CASE=one-argument
run_check "$C0"
assert_rc 2
assert_contains "usage:"

CASE=unknown-sha
run_check "$C0" deadbeef
assert_rc 3
assert_contains "cannot resolve run SHA 'deadbeef'"

CASE=build-fails
run_check "$C5" "$C6"
assert_rc 3
assert_contains "go build failed at $C6"
assert_not_contains "runtime-diff: carries"

CASE=no-go
mkdir "$TMP/empty"
RC=0
OUT=$(cd "$REPO" && PATH="$TMP/empty" "$BASH" "$CHECK" "$C0" "$C1" 2>&1) || RC=$?
assert_rc 2
assert_contains "go is not on PATH"

CASE=not-a-repository
mkdir "$TMP/outside"
RC=0
OUT=$(cd "$TMP/outside" && GIT_CEILING_DIRECTORIES=$TMP bash "$CHECK" "$C0" "$C1" 2>&1) || RC=$?
assert_rc 2
assert_contains "not inside a git worktree"

# --surfaces: every case runs with GO_MUST_NOT_RUN set, so a go call fails
# the run, and checks that it never says the stand-in was called.
run_surfaces() { # [runtime-diff arguments...]
  RC=0
  OUT=$(cd "$REPO/docs" && GO_MUST_NOT_RUN=1 bash "$CHECK" --surfaces "$@" 2>&1) || RC=$?
  assert_not_contains "stand-in go"
}
APP_FORMAT="runtime-diff: macos: rerun 'bash' 'scripts/check.sh' 'app' 'format'"
APP_TEST="runtime-diff: macos: rerun 'env' 'APP_MACVERIFY=1' 'bash' 'scripts/check.sh' 'app' 'test'"
APP_MAC="runtime-diff: macos: rerun 'env' 'APP_MACVERIFY=1' 'bash' 'scripts/check.sh' 'app' 'build-mac'"
APP_IOS="runtime-diff: macos: rerun 'env' 'APP_MACVERIFY=1' 'bash' 'scripts/check.sh' 'app' 'build-ios'"
CONVERGENCE="runtime-diff: macos: rerun 'env' 'APP_MACVERIFY=1' 'bash' 'scripts/check.sh' 'convergence' 'run'"
assert_never_listed() { # the project_image and history commands
  assert_not_contains "'daemon' 'test'"
  assert_not_contains "history-check"
}

CASE=surfaces-same-sha
run_surfaces "$S0" "$S0"
assert_rc 0
assert_contains "runtime-diff: image: unchanged"
assert_contains "runtime-diff: macos: none"
assert_not_contains "changed paths:"

CASE=surfaces-docs-only
run_surfaces "$S0" "$S1"
assert_rc 0
assert_contains "record: $S0"
assert_contains "$(printf 'M\tdocs/a.md')"
assert_contains "runtime-diff: image: unchanged"
assert_contains "runtime-diff: macos: none"

CASE=surfaces-daemon-only
run_surfaces "$S1" "$S2"
assert_rc 1
assert_contains "runtime-diff: image: unchanged"
assert_contains "$CONVERGENCE"
assert_not_contains "'app' 'format'"
assert_not_contains "'app' 'test'"
assert_not_contains "'app' 'build-mac'"
assert_not_contains "'app' 'build-ios'"
assert_not_contains "macos: none"
assert_never_listed

CASE=surfaces-app-only
run_surfaces "$S2" "$S3"
assert_rc 1
assert_contains "runtime-diff: image: unchanged"
assert_contains "$APP_FORMAT
$APP_TEST
$APP_MAC
$APP_IOS
$CONVERGENCE"
assert_never_listed

CASE=surfaces-builder-source
run_surfaces "$S3" "$S4"
assert_rc 1
assert_contains "runtime-diff: image: changed: path daemon/internal/projectimage/builder.go"
assert_contains "$CONVERGENCE"
assert_not_contains "'app' 'format'"

CASE=surfaces-nested-manifest
run_surfaces "$S4" "$S5"
assert_rc 1
assert_contains "runtime-diff: image: changed: path tools/x/go.sum"
assert_contains "runtime-diff: macos: none"

CASE=surfaces-run-all-on
run_surfaces "$S5" "$S6"
assert_rc 1
assert_contains "runtime-diff: image: unchanged"
assert_contains "$APP_FORMAT
$APP_TEST
$APP_MAC
$APP_IOS
$CONVERGENCE"
assert_never_listed

CASE=surfaces-same-tree
run_surfaces "$S6" "$S7"
assert_rc 0
assert_contains "runtime-diff: image: unchanged"
assert_contains "runtime-diff: macos: none"

CASE=surfaces-recipe-change
run_surfaces "$S7" "$S8"
assert_rc 1
assert_contains "runtime-diff: image: changed: path .freeside/verify.json"
assert_contains "$APP_FORMAT
$APP_TEST
$APP_MAC
$APP_IOS
$CONVERGENCE"
assert_never_listed

CASE=surfaces-non-utf8-path
run_surfaces "$S8" "$S9"
assert_rc 1
assert_contains "runtime-diff: image: unchanged"
assert_contains "$APP_FORMAT
$APP_TEST
$APP_MAC
$APP_IOS
$CONVERGENCE"
assert_never_listed

CASE=surfaces-span
run_surfaces "$S1" "$S5"
assert_rc 1
assert_contains "runtime-diff: image: changed: path daemon/internal/projectimage/builder.go; path tools/x/go.sum"
assert_never_listed

CASE=surfaces-no-recipe
run_surfaces "$C6" "$S0"
assert_rc 1
run_surfaces "$S0" "$C6"
assert_rc 3
assert_contains "cannot read .freeside/verify.json at $C6"

CASE=surfaces-one-argument
run_surfaces "$S0"
assert_rc 2
assert_contains "usage:"

CASE=surfaces-unknown-sha
run_surfaces "$S0" deadbeef
assert_rc 3
assert_contains "cannot resolve run SHA 'deadbeef'"

CASE=checkout-unchanged
OUT="status=[$(git -C "$REPO" status --porcelain)] head=$(git -C "$REPO" rev-parse HEAD)"
OUT="$OUT worktrees=$(git -C "$REPO" worktree list --porcelain | grep -c '^worktree ')"
if [ "$OUT" = "status=[] head=$C6 worktrees=1" ]; then
  pass=$((pass + 1))
else
  echo "FAIL [$CASE]: checkout changed or a worktree appeared: $OUT"
  fail=$((fail + 1))
fi

echo "runtime-diff fixtures: $pass assertions passed, $fail failed"
[ "$fail" -eq 0 ]
