#!/usr/bin/env bash
# test-check-vocabulary.sh — fixtures for the retired-vocabulary check.
#
# Builds isolated synthetic repositories with fixed identity and no network.
# The retired stem is assembled at runtime so this file passes the real
# check too. Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
CHECK=$SCRIPT_DIR/check-vocabulary.sh

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

export GIT_CONFIG_GLOBAL=/dev/null
export GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
unset GIT_DIR GIT_WORK_TREE

stem="elab""orat"
word="${stem}ion"

pass=0
fail=0
case_number=0
CASE=''
OUT=''
RC=0

begin_case() {
  case_number=$((case_number + 1))
  CASE=$(printf '%02d %s' "$case_number" "$1")
  echo "case: $CASE"
}

report_failure() {
  fail=$((fail + 1))
  echo "FAIL [$CASE]: $*"
  printf '%s\n' "$OUT" | sed 's/^/    | /'
}

assert_rc() {
  if [ "$RC" -eq "$1" ]; then
    pass=$((pass + 1))
  else
    report_failure "expected exit $1, got $RC"
  fi
}

assert_contains() {
  if printf '%s\n' "$OUT" | grep -qF -- "$1"; then
    pass=$((pass + 1))
  else
    report_failure "expected output to contain: $1"
  fi
}

assert_not_contains() {
  if printf '%s\n' "$OUT" | grep -qF -- "$1"; then
    report_failure "expected output not to contain: $1"
  else
    pass=$((pass + 1))
  fi
}

# new_repo <name> creates a repository with one committed clean file.
new_repo() {
  local dir=$TMP/$1
  mkdir -p "$dir"
  git -C "$dir" init -q
  mkdir -p "$dir/daemon/internal/domain"
  printf 'package domain\n' > "$dir/daemon/internal/domain/doc.go"
  git -C "$dir" add -A
  git -C "$dir" commit -q -m "Seed"
  echo "$dir"
}

# add_file <repo> <path> <content> writes and stages a tracked file.
add_file() {
  mkdir -p "$(dirname "$1/$2")"
  printf '%s\n' "$3" > "$1/$2"
  git --literal-pathspecs -C "$1" add -- "$2"
}

# commit_all <repo> commits everything staged, so an export carries it.
commit_all() {
  git -C "$1" commit -q -m "Add fixtures"
}

# export_tree <repo> <name> writes HEAD's tree with no .git to $TMP/<name>,
# the shape a verification room holds, and prints its path.
export_tree() {
  local dir=$TMP/$2
  mkdir -p "$dir"
  # Drain past tar's end-of-archive exit, so git's last padding write can't
  # fail the pipe on SIGPIPE.
  git -C "$1" archive HEAD | { tar -x -C "$dir" && cat >/dev/null; }
  echo "$dir"
}

run_check() {
  set +e
  OUT=$(bash "$CHECK" "$@" 2>&1)
  RC=$?
  set -e
}

# assert_export_parity <repo> <name> runs the check on the checkout and on
# its export and asserts the same exit code and output. It leaves the
# export's result in OUT and RC for further assertions.
assert_export_parity() {
  local exported checkout_out checkout_rc
  exported=$(export_tree "$1" "$2")
  if [ -e "$exported/.git" ]; then
    report_failure "export $exported has a .git"
  fi
  run_check "$1"
  checkout_out=$OUT
  checkout_rc=$RC
  run_check "$exported"
  if [ "$RC" -eq "$checkout_rc" ] && [ "$OUT" = "$checkout_out" ]; then
    pass=$((pass + 1))
  else
    report_failure "export gave exit $RC, checkout gave exit $checkout_rc; checkout output:
$checkout_out"
  fi
}

begin_case "clean repository passes"
repo=$(new_repo clean)
run_check "$repo"
assert_rc 0
assert_contains "no retired vocabulary in scope"

begin_case "usage error on extra arguments"
run_check "$repo" extra
assert_rc 2

begin_case "a path that does not exist is an environment error"
run_check "$TMP/missing"
assert_rc 2
assert_contains "is not a directory"

begin_case "non-test daemon Go code fails and names the line"
repo=$(new_repo daemon-go)
add_file "$repo" daemon/internal/engine/stage.go "package engine // the $word stage"
run_check "$repo"
assert_rc 1
assert_contains "daemon/internal/engine/stage.go:1:"
assert_contains "retired vocabulary in 1 file(s) in scope"

begin_case "the match is case-insensitive"
repo=$(new_repo daemon-case)
upper_stem=$(printf '%s' "$stem" | LC_ALL=C tr '[:lower:]' '[:upper:]')
add_file "$repo" daemon/internal/engine/stage.go "package engine // ${upper_stem}ION"
run_check "$repo"
assert_rc 1

begin_case "daemon test files, legacy_vocabulary.go, and non-Go files are out of scope"
repo=$(new_repo daemon-exempt)
add_file "$repo" daemon/internal/engine/stage_test.go "package engine // $word"
add_file "$repo" daemon/internal/engine/legacy_vocabulary.go "package engine // $word"
add_file "$repo" daemon/internal/store/testdata/fixture.sql "INSERT INTO runs VALUES('run-$word-1');"
add_file "$repo" daemon/README.md "The $word stage."
run_check "$repo"
assert_rc 0

begin_case "a legacy_vocabulary.go must sit directly in its package"
repo=$(new_repo daemon-nested)
add_file "$repo" daemon/internal/engine/legacy_vocabulary.go "package engine // $word"
add_file "$repo" daemon/internal/engine/other_legacy_vocabulary.go "package engine // $word"
run_check "$repo"
assert_rc 1
assert_contains "other_legacy_vocabulary.go:1:"
assert_not_contains "engine/legacy_vocabulary.go:1:"

begin_case "migrations up to 0064 are exempt, later ones are checked"
repo=$(new_repo migrations)
add_file "$repo" daemon/migrations/0048_production_attempts.sql "ALTER TABLE t ADD ${word}_run_id TEXT;"
add_file "$repo" daemon/migrations/0064_specification_vocabulary.sql "ALTER TABLE t RENAME COLUMN ${word}_run_id TO specification_run_id;"
run_check "$repo"
assert_rc 0
add_file "$repo" daemon/migrations/0065_next.sql "-- mentions the $word column"
run_check "$repo"
assert_rc 1
assert_contains "0065_next.sql:1:"

begin_case "api, app, prompts, and scripts are checked in full, including tests"
for path in api/openapi.yaml app/Tests/Example.swift prompts/phase-1a/x.md scripts/example.sh; do
  repo=$(new_repo "surface-$(echo "$path" | tr '/.' '__')")
  add_file "$repo" "$path" "$word"
  run_check "$repo"
  assert_rc 1
  assert_contains "$path:1:"
done

begin_case "devlog, docs, and untracked files are out of scope"
repo=$(new_repo frozen)
add_file "$repo" devlog/2026-01-01-0000-note.md "$word"
add_file "$repo" docs/history/old.md "$word"
add_file "$repo" docs/plan.md "request further $word"
mkdir -p "$repo/scripts"
printf '%s\n' "$word" > "$repo/scripts/untracked.sh"
run_check "$repo"
assert_rc 0

begin_case "defaults to the current directory"
repo=$(new_repo cwd)
add_file "$repo" scripts/x.sh "$word"
set +e
OUT=$(cd "$repo" && bash "$CHECK" 2>&1)
RC=$?
set -e
assert_rc 1

begin_case "an exported clean tree passes like its checkout"
repo=$(new_repo export-clean)
assert_export_parity "$repo" export-clean-tree
assert_rc 0
assert_contains "no retired vocabulary in scope"

begin_case "an exported tree reports the same hits as its checkout"
repo=$(new_repo export-hit)
add_file "$repo" daemon/internal/engine/stage.go "package engine // the $word stage"
add_file "$repo" scripts/example.sh "# $word"
commit_all "$repo"
assert_export_parity "$repo" export-hit-tree
assert_rc 1
assert_contains "daemon/internal/engine/stage.go:1:"
assert_contains "scripts/example.sh:1:"
assert_contains "retired vocabulary in 2 file(s) in scope"

begin_case "unusual filenames keep checkout and export parity"
repo=$(new_repo export-filenames)
for path in 'scripts/é.sh' 'scripts/name with spaces.sh' 'scripts/back\slash.sh' $'scripts/new\nline.sh'; do
  add_file "$repo" "$path" "# $word"
done
commit_all "$repo"
assert_export_parity "$repo" export-filenames-tree
assert_rc 1
assert_contains "retired vocabulary in 4 file(s) in scope"

begin_case "an exported tree keeps the test, legacy, and migration exemptions"
repo=$(new_repo export-exempt)
add_file "$repo" daemon/internal/engine/stage_test.go "package engine // $word"
add_file "$repo" daemon/internal/engine/legacy_vocabulary.go "package engine // $word"
add_file "$repo" daemon/migrations/0064_specification_vocabulary.sql "ALTER TABLE t RENAME COLUMN ${word}_run_id TO specification_run_id;"
add_file "$repo" docs/plan.md "request further $word"
commit_all "$repo"
assert_export_parity "$repo" export-exempt-tree
assert_rc 0
add_file "$repo" daemon/migrations/0065_next.sql "-- mentions the $word column"
commit_all "$repo"
assert_export_parity "$repo" export-exempt-tree-0065
assert_rc 1
assert_contains "0065_next.sql:1:"
assert_not_contains "0064_specification_vocabulary.sql"
assert_not_contains "legacy_vocabulary.go"
assert_not_contains "stage_test.go"

# add_ignored <tree> writes a hit where preparation puts the Swift checkouts,
# into the exported tree only, as freeside-project-prepare does in a room.
add_ignored() {
  mkdir -p "$1/app/.build/checkouts/dep"
  printf '%s\n' "the $word of rights" > "$1/app/.build/checkouts/dep/LICENSE.txt"
}

begin_case "an exported tree skips preparation output its .gitignore ignores"
repo=$(new_repo export-ignored)
add_file "$repo" app/.gitignore ".build/"
commit_all "$repo"
exported=$(export_tree "$repo" export-ignored-tree)
add_ignored "$exported"
run_check "$exported"
assert_rc 0
assert_contains "no retired vocabulary in scope"

begin_case "an exported tree with ignored output still fails on every surface"
repo=$(new_repo export-ignored-surfaces)
add_file "$repo" app/.gitignore ".build/"
surface_paths=(daemon/internal/engine/stage.go api/x.yaml app/Sources/x.swift prompts/x.md scripts/x.sh)
for path in "${surface_paths[@]}"; do
  add_file "$repo" "$path" "# $word"
done
commit_all "$repo"
exported=$(export_tree "$repo" export-ignored-surfaces-tree)
add_ignored "$exported"
run_check "$exported"
assert_rc 1
for path in "${surface_paths[@]}"; do
  assert_contains "$path:1:"
done
assert_not_contains "app/.build/"
assert_contains "retired vocabulary in 5 file(s) in scope"

begin_case "a per-user ignore file hides nothing in an exported tree"
repo=$(new_repo export-user-ignore)
add_file "$repo" scripts/x.sh "# $word"
commit_all "$repo"
exported=$(export_tree "$repo" export-user-ignore-tree)
xdg=$TMP/xdg
mkdir -p "$xdg/git"
printf '*.sh\n' > "$xdg/git/ignore"
set +e
OUT=$(XDG_CONFIG_HOME=$xdg bash "$CHECK" "$exported" 2>&1)
RC=$?
set -e
assert_rc 1
assert_contains "scripts/x.sh:1:"

begin_case "a failed directory listing cannot be hidden by a later successful one"
repo=$(new_repo list-fails)
add_file "$repo" scripts/example.sh "# clean"
commit_all "$repo"
exported=$(export_tree "$repo" list-fails-tree)
shim=$TMP/find-shim
mkdir -p "$shim"
real_find=$(command -v find)
cat > "$shim/find" <<SHIM
#!/usr/bin/env bash
if [ "\$1" = daemon ]; then
  echo "find: injected directory failure" >&2
  exit 1
fi
exec "$real_find" "\$@"
SHIM
chmod +x "$shim/find"
set +e
OUT=$(PATH="$shim:$PATH" bash "$CHECK" "$exported" 2>&1)
RC=$?
set -e
assert_rc 2
assert_contains "cannot list files under"

begin_case "a failing search is an environment error, not a clean file"
repo=$(new_repo search-fails)
exported=$(export_tree "$repo" search-fails-tree)
shim=$TMP/shim
mkdir -p "$shim"
real_git=$(command -v git)
cat > "$shim/git" <<SHIM
#!/usr/bin/env bash
for arg in "\$@"; do
  if [ "\$arg" = grep ]; then
    echo "fatal: injected failure" >&2
    exit 128
  fi
done
exec "$real_git" "\$@"
SHIM
chmod +x "$shim/git"
for tree in "$repo" "$exported"; do
  set +e
  OUT=$(PATH="$shim:$PATH" bash "$CHECK" "$tree" 2>&1)
  RC=$?
  set -e
  assert_rc 2
  assert_contains "git grep failed on daemon/internal/domain/doc.go (exit 128)"
done

begin_case "multiple hits in one file count as one file and run a single grep per batch"
repo=$(new_repo multi-hit-single-grep)
add_file "$repo" scripts/a.sh "$(printf '# first %s\n# second %s\n' "$word" "$word")"
add_file "$repo" scripts/b.sh "# only $word"
commit_all "$repo"
assert_export_parity "$repo" multi-hit-single-grep-tree
assert_rc 1
assert_contains "scripts/a.sh:1:"
assert_contains "scripts/a.sh:2:"
assert_contains "scripts/b.sh:1:"
assert_contains "retired vocabulary in 2 file(s) in scope"
count_file=$TMP/grep-count
shim_single=$TMP/shim-single
mkdir -p "$shim_single"
cat > "$shim_single/git" <<SHIM
#!/usr/bin/env bash
for arg in "\$@"; do
  if [ "\$arg" = grep ]; then
    n=0
    [ -f "$count_file" ] && n=\$(cat "$count_file")
    n=\$((n + 1))
    printf '%s\n' "\$n" > "$count_file"
    if [ "\$n" -gt 1 ]; then
      echo "fatal: unexpected second git grep" >&2
      exit 128
    fi
    break
  fi
done
exec "$real_git" "\$@"
SHIM
chmod +x "$shim_single/git"
set +e
OUT=$(PATH="$shim_single:$PATH" bash "$CHECK" "$repo" 2>&1)
RC=$?
set -e
assert_rc 1
assert_contains "retired vocabulary in 2 file(s) in scope"

begin_case "a zero exit from git grep with no readable matches fails as an environment error"
repo=$(new_repo empty-zero-grep)
shim_empty=$TMP/shim-empty
mkdir -p "$shim_empty"
cat > "$shim_empty/git" <<SHIM
#!/usr/bin/env bash
for arg in "\$@"; do
  if [ "\$arg" = grep ]; then
    exit 0
  fi
done
exec "$real_git" "\$@"
SHIM
chmod +x "$shim_empty/git"
set +e
OUT=$(PATH="$shim_empty:$PATH" bash "$CHECK" "$repo" 2>&1)
RC=$?
set -e
assert_rc 2
assert_contains "exited 0 without readable matches"

begin_case "transient batch grep failure preserves the batch exit status"
repo=$(new_repo transient-batch-fail)
shim_transient=$TMP/shim-transient
mkdir -p "$shim_transient"
flag_file=$TMP/transient-fired
cat > "$shim_transient/git" <<SHIM
#!/usr/bin/env bash
for arg in "\$@"; do
  if [ "\$arg" = grep ]; then
    if [ ! -f "$flag_file" ]; then
      : > "$flag_file"
      exit 128
    fi
    exit 1
  fi
done
exec "$real_git" "\$@"
SHIM
chmod +x "$shim_transient/git"
set +e
OUT=$(PATH="$shim_transient:$PATH" bash "$CHECK" "$repo" 2>&1)
RC=$?
set -e
assert_rc 2
assert_contains "git grep failed (exit 128)"

begin_case "wildcard filenames are searched literally without expanding globs"
repo=$(new_repo wildcard-names)
add_file "$repo" 'daemon/internal/engine/stage*.go' 'package engine'
add_file "$repo" daemon/internal/engine/stage_test.go "package engine // $word"
commit_all "$repo"
assert_export_parity "$repo" wildcard-names-clean-tree
assert_rc 0
assert_contains "no retired vocabulary in scope"
add_file "$repo" 'scripts/glob[1]*?.sh' "# $word"
commit_all "$repo"
assert_export_parity "$repo" wildcard-names-hit-tree
assert_rc 1
assert_contains 'scripts/glob[1]*?.sh:1:'
assert_contains "retired vocabulary in 1 file(s) in scope"

echo
echo "passed $pass assertion(s), failed $fail"
[ "$fail" -eq 0 ]
