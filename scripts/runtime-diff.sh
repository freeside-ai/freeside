#!/usr/bin/env bash
# runtime-diff.sh: say whether an exit run's rehearsal pass carries to a
# newer tip, or which of a ready record's surfaces a newer tip reaches.
#
# Usage: bash scripts/runtime-diff.sh <pass-sha> <run-sha>
#        bash scripts/runtime-diff.sh --surfaces <record-sha> <run-sha>
# Local verification:
#   bash scripts/runtime-diff.sh 3ad219fec 0ceb010d7
#   bash scripts/runtime-diff.sh --surfaces 3ad219fec 0ceb010d7
#   bash scripts/test-runtime-diff.sh
#
# A real run may start from a newer tip than its rehearsal pass when this
# command exits 0 and the run record names both SHAs and the verdict line
# (docs/production-walkthrough.md, Rehearse Before The Real Run). The pass
# carries only when both hold:
#
#   - The two SHAs build the same freesided. Each SHA's daemon/ tree is
#     extracted with git archive into a temporary directory and built with
#     go build -trimpath -buildvcs=false -ldflags "-X main.version=runtime-diff",
#     and the two binaries' git hash-object digests must match. The fixed
#     version string stands in for the per-SHA one an operator's build
#     stamps. -trimpath drops the extraction paths; -buildvcs=false keeps a
#     TMPDIR inside some repository from stamping that repository's vcs.*
#     settings. The build clears GOFLAGS and sets GOWORK=off, so a
#     caller's build tags or workspace can't hide a change from both
#     builds. This rests on the build being reproducible: the daemon
#     module is pure Go with no replace directive and no build input
#     outside daemon/, and the same toolchain rebuilds it bit for bit. If
#     that stops holding (cgo, a replace, a Go release), the digests differ
#     and the verdict is "changed": a lost pass, never a wrong carry. A
#     changed go.mod toolchain line changes the binary the same way.
#   - The diff touches no image source (images/, scripts/build-*-image.sh,
#     daemon/cmd/freeside-export/, daemon/cmd/freeside-commit-plan/), no
#     prompts/ path, and no policy/ path.
#     The settings pin the images, the role prompts are Go constants in the
#     daemon (nothing reads prompts/ yet), and the agent tree lives in its
#     own repository, so this is a conservative flag, not a proof about
#     those artifacts. The comparison covers the host's freesided only: the
#     linker drops code it doesn't reach, and the exporter builds for linux,
#     so an exporter-only change can leave freesided identical. The pinned
#     exporter image is what keeps that from mattering.
#
# The output is the name-status diff, both build digests, and one verdict
# line: "runtime-diff: carries" or "runtime-diff: changed: <reasons>". Both
# builds run even when a path is already flagged, so the record carries
# both facts. The same commit twice carries without building. This command
# reads the caller's repository without changing it: no worktree, no
# checkout, no fetch. Building an old SHA may download its Go modules.
#
# Exit codes:
#   0  the pass carries
#   1  the runtime changed (the differing build or each flagged path is named)
#   2  usage or environment error (no go on PATH, not inside a git worktree)
#   3  git could not read a SHA or a build failed
#
# --surfaces mode builds nothing and needs no go. It reads the diff between
# the two commits and reports the two ready-record surfaces a move from
# <record-sha> to <run-sha> reaches (.claude/skills/exit-run/SKILL.md,
# Prepare Without The Owner, When it lapses). The fixture pass never
# carries by this mode; it carries only by the default mode above.
#
#   - image: "changed", naming each path, when the diff touches the
#     project-image builder, proof, provenance, or room-contract sources
#     (daemon/internal/projectimage/, daemon/cmd/freeside-project-image/,
#     daemon/internal/verify/, daemon/internal/ward/verification_room.go,
#     daemon/internal/domain/project_image.go, images/), the recipe
#     (.freeside/verify.json), or a dependency manifest (any path whose
#     file name is go.mod, go.sum, Package.swift, Package.resolved,
#     package.json, or package-lock.json). The list is curated, not a build
#     comparison: freeside-project-image links the store, whose embedded
#     migrations would make a binary comparison report a change on most
#     daemon commits. A change in another package the builder links can
#     change the image without flagging it; onboarding builds and proves
#     the run's image again at preflight, so that costs an owner turn, never
#     a wrong run.
#   - macos: one "rerun <argv>" line, the argv quoted for the shell, for
#     each macos_host command in <run-sha>'s .freeside/verify.json that
#     doesn't ask for history and whose selector a changed path reaches.
#     It reads the recipe at <run-sha> because those are the commands a
#     rerun would run. The rule grammar is the daemon's (Recipe.Skips,
#     daemon/internal/verify/applicability.go): a changed path matching a
#     run_all_on rule reruns every such command; otherwise a command reruns
#     when it has no paths or a changed path matches one of them. A rule
#     ending in "/" matches every path under it, and any other rule one
#     exact path. As the daemon does, a path that isn't valid UTF-8 reruns
#     every such command. ASCII-lowercased forms are matched too, which
#     covers the daemon's case folding for ASCII paths only: its alias
#     normalization (trailing dots and spaces, stream suffixes, ignorable
#     code points) and Unicode folding are not copied, so a path that
#     matches a rule only through those reruns nothing here. A history
#     command has no candidate before the run, so no ready record runs it
#     and it is never listed.
#
# The output is the name-status diff, then "runtime-diff: image: unchanged"
# or "runtime-diff: image: changed: path <p>; path <q>", then each
# "runtime-diff: macos: rerun <argv>" line or "runtime-diff: macos: none".
# The same commit twice, or two commits with the same tree, reach neither
# surface, and the same commit is reported without reading the recipe.
#
# --surfaces exit codes:
#   0  the image is unchanged and no macos_host command reruns
#   1  either surface changed
#   2  usage or environment error (no jq on PATH, not inside a git worktree)
#   3  git could not read a SHA, or the recipe at <run-sha> can't be read
set -euo pipefail

# Missing objects in a partial clone must fail instead of fetching implicitly.
export GIT_NO_LAZY_FETCH=1

PROG=runtime-diff

fail_env() {
  echo "$PROG: $*" >&2
  exit 2
}

fail_git() {
  echo "$PROG: $*" >&2
  exit 3
}

MODE=pass
if [ "${1-}" = --surfaces ]; then
  MODE=surfaces
  shift
fi
if [ "$#" -ne 2 ]; then
  echo "usage: $PROG <pass-sha> <run-sha>" >&2
  echo "       $PROG --surfaces <record-sha> <run-sha>" >&2
  exit 2
fi
if [ "$MODE" = surfaces ]; then
  command -v jq >/dev/null 2>&1 || fail_env "jq is not on PATH"
else
  command -v go >/dev/null 2>&1 || fail_env "go is not on PATH"
fi

ROOT=$(git rev-parse --show-toplevel 2>/dev/null) || fail_env "not inside a git worktree"
cd "$ROOT" || fail_env "cannot enter repository root"

resolve_commit() { # <ref> <role>; prints the resolved commit SHA
  local ref=$1 role=$2 sha
  sha=$(git rev-parse --verify --quiet --end-of-options "${ref}^{commit}") \
    || fail_git "cannot resolve $role SHA '$ref' to a commit"
  printf '%s' "$sha"
}

# surfaces: the --surfaces mode, from <record-sha> to <run-sha>. Exits.
surfaces() {
  local record_sha run_sha path base image='' changed=false
  record_sha=$(resolve_commit "$1" record)
  run_sha=$(resolve_commit "$2" run)
  echo "record: $record_sha"
  echo "run:    $run_sha"
  if [ "$record_sha" = "$run_sha" ]; then
    echo "$PROG: image: unchanged (same commit)"
    echo "$PROG: macos: none (same commit)"
    exit 0
  fi

  TMP=$(mktemp -d) || fail_env "cannot create a temporary directory"
  trap 'rm -rf "$TMP"' EXIT
  # Materialize each diff and the recipe before reading them, so a failed
  # git command never reads as an empty change set or an empty recipe.
  git diff --no-renames --name-status "$record_sha" "$run_sha" >"$TMP/name-status" \
    || fail_git "cannot compare $record_sha with $run_sha"
  git diff --no-renames --name-only -z "$record_sha" "$run_sha" >"$TMP/names" \
    || fail_git "cannot compare $record_sha with $run_sha"
  git show "$run_sha:.freeside/verify.json" >"$TMP/recipe.json" 2>"$TMP/recipe.err" \
    || fail_git "cannot read .freeside/verify.json at $run_sha: $(head -n 1 "$TMP/recipe.err")"
  jq -e '.commands | type == "array"' "$TMP/recipe.json" >/dev/null 2>&1 \
    || fail_git ".freeside/verify.json at $run_sha is not a recipe with a commands array"
  echo "changed paths:"
  sed 's/^/  /' "$TMP/name-status"

  while IFS= read -r -d '' path; do
    base=${path##*/}
    case $path in
      daemon/internal/projectimage/* | daemon/cmd/freeside-project-image/* | daemon/internal/verify/* | images/* \
        | daemon/internal/ward/verification_room.go | daemon/internal/domain/project_image.go | .freeside/verify.json)
        image=${image:+$image; }"path $path"
        continue
        ;;
    esac
    case $base in
      go.mod | go.sum | Package.swift | Package.resolved | package.json | package-lock.json)
        image=${image:+$image; }"path $path"
        ;;
    esac
  done <"$TMP/names"
  if [ -n "$image" ]; then
    echo "$PROG: image: changed: $image"
    changed=true
  else
    echo "$PROG: image: unchanged"
  fi

  # An empty change set (two commits with one tree) reaches no command,
  # where the daemon runs every command on one: it has nothing to read,
  # and here git has said that nothing changed. jq reads a byte that isn't
  # UTF-8 as U+FFFD, so a path holding one reruns every command, as an
  # unreadable path does in the daemon; a real U+FFFD in a path does too,
  # which only adds reruns.
  jq -r --rawfile names "$TMP/names" '
    def lower: ascii_downcase;
    def rule_matches($rule; $p): $p == $rule or (($rule | endswith("/")) and ($p | startswith($rule)));
    ($names | split("\u0000") | map(select(length > 0))) as $paths
    | def hit($rules): any(($rules // [])[]; . as $r
        | any($paths[]; rule_matches($r; .) or rule_matches($r | lower; lower)));
    if ($paths | length) == 0 then empty else
      (hit(.run_all_on) or any($paths[]; contains("\ufffd"))) as $all
      | .commands[] | objects
      | select(.room == "macos_host" and .history != true)
      | select($all or .paths == null or hit(.paths))
      | .argv | @sh
    end' "$TMP/recipe.json" >"$TMP/reruns" \
    || fail_git "cannot read the commands in .freeside/verify.json at $run_sha"
  if [ -s "$TMP/reruns" ]; then
    sed "s/^/$PROG: macos: rerun /" "$TMP/reruns"
    changed=true
  else
    echo "$PROG: macos: none"
  fi

  [ "$changed" = false ] || exit 1
  exit 0
}

if [ "$MODE" = surfaces ]; then
  surfaces "$1" "$2"
fi

PASS_SHA=$(resolve_commit "$1" pass)
RUN_SHA=$(resolve_commit "$2" run)
echo "pass: $PASS_SHA"
echo "run:  $RUN_SHA"

if [ "$PASS_SHA" = "$RUN_SHA" ]; then
  echo "$PROG: carries (same commit)"
  exit 0
fi

TMP=$(mktemp -d) || fail_env "cannot create a temporary directory"
trap 'rm -rf "$TMP"' EXIT

# Materialize each diff before reading it, so a failed git command never
# reads as an empty change set.
git diff --no-renames --name-status "$PASS_SHA" "$RUN_SHA" >"$TMP/name-status" \
  || fail_git "cannot compare $PASS_SHA with $RUN_SHA"
git diff --no-renames --name-only -z "$PASS_SHA" "$RUN_SHA" >"$TMP/names" \
  || fail_git "cannot compare $PASS_SHA with $RUN_SHA"
echo "changed paths:"
sed 's/^/  /' "$TMP/name-status"

reasons=()
while IFS= read -r -d '' path; do
  case $path in
    images/* | prompts/* | policy/* | daemon/cmd/freeside-export/* | daemon/cmd/freeside-commit-plan/* | scripts/build-*-image.sh)
      reasons+=("path $path")
      ;;
  esac
done <"$TMP/names"

build() { # <sha> <name>; prints the built binary's digest
  local sha=$1 name=$2
  mkdir "$TMP/$name"
  # tar can exit at the end-of-archive marker before git writes the last
  # padding; draining the rest keeps that from failing the pipe on SIGPIPE.
  git archive --format=tar "$sha" -- daemon | { tar -x -C "$TMP/$name" && cat >/dev/null; } \
    || fail_git "cannot extract daemon/ at $sha"
  (cd "$TMP/$name/daemon" \
    && env -u GOFLAGS GOWORK=off go build -trimpath -buildvcs=false -ldflags "-X main.version=runtime-diff" \
      -o "$TMP/freesided-$name" ./cmd/freesided) >&2 \
    || fail_git "go build failed at $sha"
  git hash-object "$TMP/freesided-$name" || fail_git "cannot hash the build of $sha"
}

PASS_DIGEST=$(build "$PASS_SHA" pass)
RUN_DIGEST=$(build "$RUN_SHA" run)
echo "pass build: $PASS_DIGEST"
echo "run build:  $RUN_DIGEST"
if [ "$PASS_DIGEST" != "$RUN_DIGEST" ]; then
  reasons=("freesided differs" ${reasons[@]+"${reasons[@]}"})
fi

if [ "${#reasons[@]}" -eq 0 ]; then
  echo "$PROG: carries"
  exit 0
fi
verdict=''
for reason in "${reasons[@]}"; do
  verdict=${verdict:+$verdict; }$reason
done
echo "$PROG: changed: $verdict"
exit 1
