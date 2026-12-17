#!/usr/bin/env bash
# check-vocabulary.sh — refuse the pre-rename stage vocabulary (#986).
#
# Usage: check-vocabulary.sh [<repo-root>]
#
# The specification stage was renamed from its earlier name in #986. This
# check greps for the retired word stem (case-insensitive) in the surfaces
# the rename covers and fails when it reappears. In a git checkout it reads
# tracked files only, so untracked scratch files never fail it. In a tree
# without git (a verification room or a `git archive` export, which hold a
# commit's tree and no .git) it reads every regular file except those an
# in-tree .gitignore ignores, so output a preparation step adds to the room,
# such as the Swift checkouts `freeside-project-prepare` resolves under
# app/.build/, is skipped as git mode skips it. A per-user ignore file is
# never read, so it cannot hide a file. One difference from git mode
# remains: a tracked file that a committed .gitignore also matches is read
# in git mode and skipped without git. The required check runs in git mode,
# so it still reads such a file. Both modes search with git grep, so they
# print the same lines and apply the same binary rule. The scope:
#
#   daemon/**/*.go   non-test Go code, except one legacy_vocabulary.go per
#                    package, which is the only place pre-rename literals
#                    may live (they canonicalize stored rows on decode)
#   daemon/migrations/*.sql   files numbered above 0064; earlier migrations
#                    predate the rename and 0064 must name the old column
#                    it renames
#   api/ app/ prompts/ scripts/   every file
#
# devlog/ and docs/history/ are frozen records; docs/ prose is reviewed by
# hand because the word also has an ordinary English sense. The retired stem
# is assembled at runtime so this file passes its own check. The script
# performs no network I/O and does not mutate the repository.
#
# Exit codes:
#   0  no file in scope spells the retired vocabulary
#   1  one or more hits, listed as path:line:text
#   2  usage/environment error: <repo-root> is not a directory, or listing
#      or searching a file failed
set -euo pipefail

PROG=check-vocabulary

usage() {
  echo "usage: $PROG [<repo-root>]" >&2
}

if [ "$#" -gt 1 ]; then
  usage
  exit 2
fi
root=${1:-.}
if git -C "$root" rev-parse --show-toplevel >/dev/null 2>&1; then
  in_git=1
elif [ -d "$root" ]; then
  in_git=0
else
  echo "$PROG: $root is not a directory" >&2
  exit 2
fi

stem="elab""orat"
last_prerename_migration=64

in_scope() {
  case "$1" in
    daemon/migrations/*.sql)
      number=$(basename "$1" | cut -c1-4)
      case "$number" in
        [0-9][0-9][0-9][0-9]) [ "$((10#$number))" -gt "$last_prerename_migration" ] ;;
        *) return 0 ;;
      esac
      ;;
    daemon/*_test.go) return 1 ;;
    daemon/*/legacy_vocabulary.go) return 1 ;;
    daemon/*.go) return 0 ;;
    daemon/*) return 1 ;;
    api/*|app/*|prompts/*|scripts/*) return 0 ;;
    *) return 1 ;;
  esac
}

surfaces=(daemon api app prompts scripts)

# list_files prints NUL-delimited repo-relative paths in byte order, the
# order git ls-files uses, without quoting unusual filenames.
list_files() {
  if [ "$in_git" -eq 1 ]; then
    git -C "$root" ls-files -z -- "${surfaces[@]}"
    return
  fi
  (
    cd "$root"
    for dir in "${surfaces[@]}"; do
      if [ -d "$dir" ]; then
        find "$dir" -type f -print0 || exit
      fi
    done
  ) | LC_ALL=C sort -z
}

search_batch() {
  if [ "$in_git" -eq 1 ]; then
    git --literal-pathspecs -C "$root" grep -z -I -i -n -e "$stem" -- "$@"
  else
    (cd "$root" && git --literal-pathspecs -c core.excludesFile=/dev/null grep --no-index \
      --exclude-standard -z -I -i -n -e "$stem" -- "$@")
  fi
}

tmp_base=${TMPDIR:-/tmp}
tmp_base=${tmp_base%/}
if ! tmp_dir=$(mktemp -d "$tmp_base/check-vocabulary.XXXXXX"); then
  echo "$PROG: cannot create temporary directory" >&2
  exit 2
fi
readonly tmp_dir
trap 'rm -rf -- "$tmp_dir"' EXIT
files=$tmp_dir/files
out_file=$tmp_dir/matches
if ! list_files > "$files"; then
  echo "$PROG: cannot list files under $root" >&2
  exit 2
fi

hits=0
run_batch() {
  local rc=0 batch_rc=0 batch_hits=0 match_path='' match_line='' match_text='' last_hit='' file=''
  : > "$out_file"
  search_batch "$@" > "$out_file" || rc=$?
  case "$rc" in
    0)
      while IFS= read -r -d '' match_path; do
        if ! IFS= read -r -d '' match_line; then
          echo "$PROG: git grep produced malformed output" >&2
          exit 2
        fi
        if ! IFS= read -r match_text && [ -z "$match_text" ]; then
          echo "$PROG: git grep produced malformed output" >&2
          exit 2
        fi
        printf '%s:%s:%s\n' "$match_path" "$match_line" "$match_text"
        if [ "$match_path" != "$last_hit" ]; then
          hits=$((hits + 1))
          batch_hits=$((batch_hits + 1))
          last_hit=$match_path
        fi
      done < "$out_file"
      if [ "$batch_hits" -eq 0 ]; then
        echo "$PROG: git grep exited 0 without readable matches" >&2
        exit 2
      fi
      ;;
    1) ;;
    *)
      batch_rc=$rc
      for file in "$@"; do
        rc=0
        search_batch "$file" >/dev/null || rc=$?
        if [ "$rc" -gt 1 ]; then
          echo "$PROG: git grep failed on $file (exit $rc)" >&2
          exit 2
        fi
      done
      echo "$PROG: git grep failed (exit $batch_rc)" >&2
      exit 2
      ;;
  esac
}

batch=()
while IFS= read -r -d '' path; do
  in_scope "$path" || continue
  batch+=("$path")
  if [ "${#batch[@]}" -ge 256 ]; then
    run_batch "${batch[@]}"
    batch=()
  fi
done < "$files"
if [ "${#batch[@]}" -gt 0 ]; then
  run_batch "${batch[@]}"
fi

if [ "$hits" -gt 0 ]; then
  echo "$PROG: retired vocabulary in $hits file(s) in scope; see AGENTS.md build table" >&2
  exit 1
fi
echo "$PROG: no retired vocabulary in scope"
