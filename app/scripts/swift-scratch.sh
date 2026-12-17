# shellcheck shell=bash
# swift-scratch.sh: where the app's scripts put SwiftPM's build products.
# Source it; it runs nothing.
#
#   scratch=$(swift_scratch_path <checkout> <name>) || exit
#   swift test ... ${scratch:+--scratch-path "$scratch"}
#
# A cordoned run's agent works in <runs>/cordon-runs/<run id>/run/worktree,
# and the daemon's import counts every file the run added or changed there
# toward its size limit, ignored files included. One app build is larger than
# the limit, so for that layout swift_scratch_path prints
# run/tmp/swift-<name>, beside the worktree and outside the import. <name>
# keeps one package's products apart from another's. For any other checkout
# it prints nothing, and SwiftPM keeps its own .build directory.
#
# It returns 1, and names the path on stderr, when run/tmp or the scratch
# isn't a real writable directory, because building in the worktree instead
# would lose the run's work at import. SwiftPM creates a missing scratch.
#
# The path decides placement only. It never turns SwiftPM's sandbox off:
# that takes APP_MACVERIFY (scripts/check.sh documents it).

swift_scratch_is_writable_directory() {
  [[ -d $1 && ! -L $1 && -w $1 && -x $1 ]]
}

swift_scratch_path() {
  local checkout run_tmp scratch
  checkout=$(cd -P "$1" && pwd -P) || return 1
  [[ $checkout =~ /cordon-runs/[^/]+/run/worktree$ ]] || return 0
  run_tmp=${checkout%/worktree}/tmp
  scratch=$run_tmp/swift-$2
  if ! swift_scratch_is_writable_directory "$run_tmp"; then
    echo "swift-scratch: $run_tmp must be a writable directory, not a link, to build outside the worktree" >&2
    return 1
  fi
  if [[ -e $scratch || -L $scratch ]] && ! swift_scratch_is_writable_directory "$scratch"; then
    echo "swift-scratch: $scratch must be a writable directory, not a link, to build outside the worktree" >&2
    return 1
  fi
  printf '%s\n' "$scratch"
}
