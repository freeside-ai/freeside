#!/usr/bin/env bash
# exit-root.sh — stand up an exit-run root for one pass with one command.
#
# Usage: exit-root.sh --pass PASS --build SHA [--machine FILE] [--template DIR]
#                     [--replace-intent] NAME
#        exit-root.sh --rehearse --pass LABEL --template DIR --build SHA
#                     [--machine FILE] NAME
#
# Creates <roots_dir>/NAME (roots_dir from the machine file) for a deputy
# pass, such as `fixture` or `seeded-routing`, or a scenario pass,
# `scenario:<name>`, on a freesided built from a clean tree of SHA. It is
# resumable: each run reads the root's state file, <root>/exit-root.json, does
# every step it can, and stops at the first approval with the exact command
# or client action to take. Running it again afterwards continues from there.
# docs/production-walkthrough.md (Rehearse Before The Real Run) is the
# procedure this automates; issue #3061 is its contract.
#
#   --pass PASS      a pass under scripts/exit-root/passes/, the label of an
#                    operator-written --template, or scenario:<name>
#   --build SHA      the commit to build; reruns on a new SHA rebuild and
#                    re-adopt the tree, keeping the root, database, and port
#   --machine FILE   machine-bound values (default
#                    $HOME/.config/freeside/exit-root-machine.json; see
#                    scripts/exit-root/machine.example.json). Never written.
#   --template DIR   a pass directory of the operator's own, for the real run
#   --replace-intent run this run's onboarding review with -replace-intent in
#                    place of -resume, opening a new installation intent over
#                    an expired one; the approval digest changes. A review
#                    that fails on an expired intent says to rerun with this
#                    flag.
#   --rehearse       check a real run's configuration on a new root (A
#                    rehearsal, below); needs --template
#
# A pass directory holds settings.json (deputy settings keys), the submit
# inputs (task.md, policy.json, publication.json, work-unit.json), and an
# optional pass.json: `base` (a bundled pass whose settings and inputs it
# extends), `second_writer` (true adds the machine's second writer),
# `routing` and `pool_limits` (by the symbols `writer` and `second_writer`),
# and `seed_exhausted` (the symbol whose pool the pass seeds before submit).
#
# Every deputy pass runs its project cordoned, with no project image. In
# order, each step skipped once done:
#   1. Refuse, before anything is created: a root under a supervised state
#      root (supervised-paths.sh), a root another pass or an older version of
#      this script made, settings that a template and the machine file both
#      set or that set a key this script computes, a configuration with no
#      settings.cordon or settings.images.agent_base, one with a Codex
#      reviewer and no Codex CLI in settings.cordon, one whose
#      repository.execution_mode isn't cordoned, and one that still has a key
#      or onboard flag of the retired project images, naming it.
#      Fetch repository.base_ref from origin into the repository checkout
#      the machine file names; a failed fetch stops the run (exit 1) before
#      anything is created. A template or machine file that sets
#      repository.base_sha names the base the pass requires, and a fetched
#      tip other than that commit is refused (exit 2), on a new root and a
#      rerun alike; a real run's template leaves it out.
#   2. Pick the lowest free port from port_base that no other root under
#      roots_dir claims, and keep it on every rerun.
#   3. Build <root>/builds/<sha>/freesided from `git archive`, stamped with
#      -X main.version=<sha>.
#   4. Render <root>/daemon/settings.json, mode 0600, from the machine file,
#      the template, the state file, and the fetched tip, on every run.
#      approved_recipe is the SHA-256 of .freeside/verify.json at the tip
#      until onboarding binds the project's recipe, and the stored
#      recipe_binding's digest after that: a later recipe change on the base
#      ref needs no approval, and an import that disagrees with the binding
#      is refused.
#   5. Stop with approval=claude_enrollment, one line per login, while the
#      root's host token store lacks a matching token for the writer, the
#      second writer, or a Claude reviewer on its own identity. Then stop with
#      approval=codex_enrollment while a Codex reviewer's review.auth_snapshot
#      doesn't exist: the login and enroll-codex commands that create it.
#   6. When the settings, apart from repository.base_sha, or the root's
#      enrollments (from `freesided auth list`) differ from the last prepared
#      inputs (a new root, a new build's prompt packages, a changed machine
#      file, a new enrollment), run `freesided auth prepare -db ... -create
#      -settings ... -out ...`; a moved tip alone runs none, since no
#      adoption input reads the base. On a tree mismatch, commit its patch on
#      branch exit-root/<pass> of the agent-tree checkout, never touching the
#      checkout's current branch or working tree, re-render settings.json,
#      and run auth prepare again. Record its review_configuration_digest in
#      the state file. No deputy is started to do setup.
#   7. Import the rendered settings into <root>/daemon/freeside.db with
#      `freesided settings import -update`. It comes before onboarding, which
#      reads the project's repository and approved recipe from the store.
#   8. Run the onboarding review, `freesided onboard -no-image`, never with
#      -approve, and stop with its installation or approval command. The
#      approval writes <root>/daemon/onboard-approved.json and the project's
#      recipe_binding. It is refused when the tip's recipe isn't the stored
#      approved_recipe; a rerun imports the new one and reviews again. Once
#      approved, review again when the review configuration digest or the
#      rendered repository, base ref, allowed paths, or project differ from
#      what the last review answered. A review that changes nothing the active
#      approval trusts completes with no stop.
#   9. Turn on the instance `execution` switch and the project's `enabled`
#      switch, apply the pass's routing order and pool limits, and check the
#      submit inputs with `freesided check-submission`, exiting 2 when submit
#      would refuse them.
# Onboarding and the deputy each take the App authority, which an executing
# prod holds, so pause prod first (daemon/README.md, Pause Execution For A
# Deputy Run). The deputy's own start checks come after this script: it makes
# no provider call, so a wrong model name shows only there.
#
# A scenario pass extracts the build's source tree and execs its
# scripts/dev-instance.sh --daemon-only --scenario <name> --root
# <root>/instance --listen <listen_host>:<port>, which stays in the
# foreground; a scenario instance is single-use, so a rerun is refused.
#
# A rehearsal (--rehearse, #3753) checks a real run's template on a new
# ephemeral root before the owner is booked, so defects in the real
# configuration surface without the operator. It shares step 1's refusals
# and fetch, step 3's build, and step 4's render, then checks the submit
# inputs as step 9 does and stops on a missing Codex reviewer store as step 5
# does. It enrolls nothing, runs no other freesided command, calls no
# provider, and needs no App credential. Its root is single-use: a rerun
# names a new root, and no deputy pass resumes one.
#
# Stdout: root=<root>, api_url=<url> once known, client=<command> (attaches
# the Debug app, built from the same <sha> source tree as the deputy, once
# the deputy serves: dev-instance.sh --attach), one approval=<step> per
# approval still needed, next=<command> for a step the operator runs just
# before submit, and, on a ready root, submit=<command>, which submits the
# pass's inputs once the deputy is started. A scenario pass prints its
# approval= line, then dev-instance.sh's own root= (the instance), api_url=,
# and task= lines. A rehearsal prints root=, then its approval= line when the
# reviewer's store is missing, or rehearsal=passed.
# Progress goes to stderr; logs go to <root>/logs.
#
# Exit codes: 0 when the root is ready or the rehearsal passed, 3 when it
# stopped for an approval, 2 on a usage error, a refusal, or submit inputs
# that submit would refuse, 1 on any other failure, including a failed fetch
# of the base ref. A scenario pass exits with dev-instance.sh's code.
#
# Bash 3.2 compatible (macOS /bin/bash). Needs jq, git, go, lsof, and
# sha256sum or shasum.
set -euo pipefail

usage() {
  echo 'usage: exit-root.sh --pass PASS --build SHA [--machine FILE] [--template DIR] [--replace-intent] NAME' >&2
  echo '       exit-root.sh --rehearse --pass LABEL --template DIR --build SHA [--machine FILE] NAME' >&2
  exit 2
}
say() { echo "exit-root: $*" >&2; }
refuse() {
  say "$*"
  exit 2
}
die() {
  say "$*"
  exit 1
}

pass=''
build=''
machine="${HOME:-}/.config/freeside/exit-root-machine.json"
template=''
replace_intent=false
rehearse=false
name=''
while [[ $# -gt 0 ]]; do
  case $1 in
  --replace-intent) replace_intent=true ;;
  --rehearse) rehearse=true ;;
  --pass | --build | --machine | --template)
    [[ $# -ge 2 && -n "$2" ]] || usage
    case $1 in
    --pass) pass=$2 ;;
    --build) build=$2 ;;
    --machine) machine=$2 ;;
    --template) template=$2 ;;
    esac
    shift
    ;;
  -*) usage ;;
  *)
    [[ -z "$name" ]] || usage
    name=$1
    ;;
  esac
  shift
done
[[ -n "$pass" && -n "$build" && -n "$name" ]] || usage

repo_root="$(cd -P "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
passes_dir="$repo_root/scripts/exit-root/passes"
# shellcheck source=scripts/supervised-paths.sh
source "$repo_root/scripts/supervised-paths.sh"
# shellcheck source=scripts/claude-enrollments.sh
source "$repo_root/scripts/claude-enrollments.sh"
for tool in jq git go lsof; do
  # Without lsof every port would look free.
  command -v "$tool" >/dev/null || refuse "$tool is required"
done

if command -v sha256sum >/dev/null; then
  sha256=(sha256sum)
elif command -v shasum >/dev/null; then
  sha256=(shasum -a 256)
else
  refuse 'sha256sum or shasum is required'
fi

[[ "$name" =~ ^[A-Za-z0-9._-]+$ && "$name" != . && "$name" != .. ]] ||
  refuse "root name \"$name\" must be letters, digits, '.', '_', or '-'"
scenario=''
case $pass in
scenario:*)
  scenario=${pass#scenario:}
  [[ "$scenario" =~ ^[a-z0-9-]+$ ]] || refuse "scenario name \"$scenario\" is not a scenario name"
  [[ -z "$template" ]] || refuse '--template does not apply to a scenario pass'
  ;;
*)
  # The pass names the agent-tree branch, so it must be a plain ref segment.
  [[ "$pass" =~ ^[a-z0-9][a-z0-9-]*$ ]] || refuse "pass name \"$pass\" must be lowercase letters, digits, and '-'"
  ;;
esac
if [[ "$rehearse" == true ]]; then
  [[ -z "$scenario" ]] || refuse '--rehearse does not apply to a scenario pass'
  [[ -n "$template" ]] || refuse "--rehearse needs --template, the real run's template"
  [[ "$replace_intent" == false ]] || refuse '--rehearse runs no onboarding review, so --replace-intent does not apply'
fi

[[ -f "$machine" ]] || refuse "no machine file at $machine (copy scripts/exit-root/machine.example.json there and fill it in)"
jq -e 'type == "object" and (.exit_root | type == "object") and ((.settings // {}) | type == "object")' \
  "$machine" >/dev/null 2>&1 || refuse "machine file $machine must be a JSON object with an exit_root object"
mval() { jq -r "$1 // empty" "$machine"; }
roots_dir=$(mval .exit_root.roots_dir)
listen_host=$(mval .exit_root.listen_host)
port_base=$(mval .exit_root.port_base)
# Settings paths must be absolute and clean, and every root path is built
# from roots_dir.
[[ "$roots_dir" == /* && "$roots_dir" != */ && "$roots_dir" != *//* && "$roots_dir" != */./* &&
  "$roots_dir" != */../* && "$roots_dir" != */. && "$roots_dir" != */.. ]] ||
  refuse "exit_root.roots_dir \"$roots_dir\" must be an absolute, clean path"
[[ -n "$listen_host" ]] || refuse 'exit_root.listen_host is required'
if ! [[ "$port_base" =~ ^[0-9]+$ ]] || ((port_base < 1024 || port_base > 65535)); then
  refuse 'exit_root.port_base must be a port from 1024 to 65535'
fi

build_sha=$(git -C "$repo_root" rev-parse --verify --quiet "$build^{commit}") ||
  refuse "--build $build is not a commit in $repo_root; fetch it first"

root="$roots_dir/$name"
state="$root/exit-root.json"
logs="$root/logs"

work=$(mktemp -d)
partial=''
cleanup() {
  rm -rf -- "$work"
  [[ -z "$partial" ]] || rm -rf -- "$partial"
}
trap cleanup EXIT

# ------------------------------------------------------------ the template
# Settings paths the script sets itself; a template or machine file that sets
# one, or a key inside one, is refused. repository.base_sha isn't one: the
# script always renders the fetched tip there, but a template may set it to
# name the base the pass requires.
computed_paths='[["version"],["listen"],["seed_root"],["prompts","prompt_package"],
  ["prompts","specification_prompt_package"],["prompts","remediation_prompt_package"],
  ["repository","checkout"],["agent_tree","commit"],["agent_tree","second_writer"],
  ["approved_recipe"]]'
# leaves lists every key path that holds a non-object or an empty object;
# arrays are leaves. clash names each path in one list that equals, or sits
# above or below, a path in the other.
# shellcheck disable=SC2016 # jq's variables, not the shell's
jq_lib='def leaves: [paths(type != "object" or length == 0) | select(all(.[]; type == "string"))];
def prefix($a; $b): ($a | length) <= ($b | length) and $b[0:($a | length)] == $a;
def clash($ps; $qs): [$ps[] as $p | $qs[] as $q | select(prefix($p; $q) or prefix($q; $p)) | $p | join(".")] | unique;'

# merge_refusing_clash <label> <a.json> <b.json> <out.json>
merge_refusing_clash() {
  local clashes
  clashes=$(jq -n -r --slurpfile a "$2" --slurpfile b "$3" "$jq_lib"'
    clash($a[0] | leaves; $b[0] | leaves) | join(", ")')
  [[ -z "$clashes" ]] || refuse "$1 both set: $clashes"
  jq -n --slurpfile a "$2" --slurpfile b "$3" '$a[0] * $b[0]' >"$4"
}

# pass_file <file>: the pass directory's file, else its base's.
pass_file() {
  if [[ -f "$template_dir/$1" ]]; then
    printf '%s\n' "$template_dir/$1"
  elif [[ -n "$base_dir" && -f "$base_dir/$1" ]]; then
    printf '%s\n' "$base_dir/$1"
  fi
}

resolve_tip() {
  git -C "$repo_checkout" fetch --quiet --no-tags origin "$1" 2>"$work/fetch-base.err" || {
    tail -n 20 "$work/fetch-base.err" >&2
    die "could not fetch $1 from origin in $repo_checkout; exit-root renders the deputy at the base ref's tip"
  }
  git -C "$repo_checkout" rev-parse --verify --quiet 'FETCH_HEAD^{commit}' ||
    die "fetching $1 in $repo_checkout gave no commit"
}

inputs=(task.md policy.json publication.json work-unit.json)
if [[ -z "$scenario" ]]; then
  template_dir=${template:-$passes_dir/$pass}
  [[ -d "$template_dir" ]] || refuse "no pass directory at $template_dir"
  template_dir=$(cd -P "$template_dir" && pwd -P)
  pass_json='{}'
  if [[ -f "$template_dir/pass.json" ]]; then
    pass_json=$(jq -c . "$template_dir/pass.json") || refuse "$template_dir/pass.json is not JSON"
  fi
  base_dir=''
  base=$(jq -r '.base // empty' <<<"$pass_json")
  if [[ -n "$base" ]]; then
    base_dir="$passes_dir/$base"
    [[ -d "$base_dir" ]] || refuse "pass.json names base \"$base\", which is not a pass under $passes_dir"
    [[ ! -f "$base_dir/pass.json" ]] || ! jq -e 'has("base")' "$base_dir/pass.json" >/dev/null ||
      refuse "base pass \"$base\" has a base of its own"
  fi
  for input in settings.json "${inputs[@]}"; do
    [[ -n "$(pass_file "$input")" ]] || refuse "the $pass pass has no $input"
  done

  printf '{}\n' >"$work/template.json"
  [[ -z "$base_dir" || ! -f "$base_dir/settings.json" ]] || cp "$base_dir/settings.json" "$work/template.json"
  if [[ -f "$template_dir/settings.json" ]]; then
    merge_refusing_clash "the $pass pass and its base" "$work/template.json" "$template_dir/settings.json" "$work/t.json"
    mv "$work/t.json" "$work/template.json"
  fi
  jq '.settings // {}' "$machine" >"$work/machine-settings.json"
  merge_refusing_clash "the $pass template and the machine file" "$work/template.json" \
    "$work/machine-settings.json" "$work/sources.json"
  retired=$(jq -n -r --slurpfile m "$machine" --slurpfile s "$work/sources.json" '
    [($m[0].exit_root | keys_unsorted[] | select(. == "placeholder" or . == "rehearsal") | "exit_root." + .),
     ($s[0] | (.images | objects | select(has("agent")) | "images.agent"),
       (select(has("retained_recipes")) | "retained_recipes"))] | join(", ")')
  [[ -z "$retired" ]] ||
    refuse "the template or machine file has keys that retired with project images: $retired; remove them"
  jq -e '.cordon | type == "object" and
    ([.agent_cli, .agent_cli_sha256, .projects] | all(type == "string" and length > 0))' "$work/sources.json" >/dev/null ||
    refuse 'neither the template nor the machine file has a cordon section with agent_cli, agent_cli_sha256, and projects, which a cordoned project needs'
  jq -e '(.agent_tree.review_harness // "" | . != "" and . != "codex_cli") or
    (.cordon | [.codex_cli, .codex_cli_sha256] | all(type == "string" and length > 0))' "$work/sources.json" >/dev/null ||
    refuse 'the reviewer runs on Codex, so the cordon section must name codex_cli and codex_cli_sha256'
  jq -e '.images.agent_base | type == "string" and length > 0' "$work/sources.json" >/dev/null 2>&1 ||
    refuse 'neither the template nor the machine file sets images.agent_base, which a project with no image needs'
  mode=$(jq -r '.repository.execution_mode // ""' "$work/sources.json")
  [[ -z "$mode" || "$mode" == cordoned ]] ||
    refuse "repository.execution_mode is \"$mode\"; exit-root runs every project cordoned, and ward is retired"
  computed_clash=$(jq -r --argjson c "$computed_paths" "$jq_lib"'clash(leaves; $c) | join(", ")' "$work/sources.json")
  [[ -z "$computed_clash" ]] || refuse "the template or machine file sets keys this script computes: $computed_clash"

  repo=$(jq -r '.repository.repo // empty' "$work/sources.json")
  [[ -n "$repo" ]] || refuse 'neither the template nor the machine file sets repository.repo'
  repo_checkout=$(jq -r --arg r "$repo" '.exit_root.repositories[$r].checkout // empty' "$machine")
  [[ "$repo_checkout" == /* ]] || refuse "the machine file names no absolute exit_root.repositories[\"$repo\"].checkout"
  # The base the template requires, if any, read here once: the rendered
  # settings carry the fetched tip in its place.
  template_base=$(jq -r '.repository.base_sha // empty' "$work/sources.json")
  base_ref=$(jq -r '.repository.base_ref // empty' "$work/sources.json")
  [[ -n "$base_ref" ]] || refuse 'neither the template nor the machine file sets repository.base_ref'
  tree_checkout=$(jq -r '.agent_tree.checkout // empty' "$work/sources.json")
  [[ "$tree_checkout" == /* ]] || refuse 'agent_tree.checkout must be an absolute path'
  second_writer=$(jq -r '.second_writer // false' <<<"$pass_json")
  if [[ "$second_writer" == true ]]; then
    jq -e '.exit_root.second_writer | type == "object" and
      ([.auth_identity, .auth_volume, .claude_account, .cost_owner] | all(type == "string" and length > 0))' \
      "$machine" >/dev/null || refuse 'the pass needs exit_root.second_writer with auth_identity, auth_volume, claude_account, and cost_owner'
  fi
  # The pass names enrollments and pools only through these two symbols.
  jq -e '[(.routing // {} | .[][]), (.pool_limits // {} | keys[]), (.seed_exhausted // empty)]
    | all(. == "writer" or . == "second_writer")' <<<"$pass_json" >/dev/null ||
    refuse 'pass.json routing, pool_limits, and seed_exhausted take only "writer" and "second_writer"'
  jq -e '[(.routing // {} | .[][]), (.pool_limits // {} | keys[]), (.seed_exhausted // empty)]
    | all(. != "second_writer")' <<<"$pass_json" >/dev/null || [[ "$second_writer" == true ]] ||
    refuse 'pass.json names second_writer without "second_writer": true'
  # shellcheck disable=SC2016 # $r is jq's
  for list in '.exit_root.onboard_args' '.exit_root.repositories[$r].onboard_args'; do
    flags=$(jq -r --arg r "$repo" "($list // []) | if type == \"array\" and all(type == \"string\") then .[] else error end
      | select(startswith(\"-\")) | sub(\"^--?\"; \"\") | split(\"=\")[0]" "$machine" 2>/dev/null) ||
      refuse "$list must be an array of strings"
    while IFS= read -r flag; do
      case $flag in
      db | repository-id | base-ref | review-config-digest | approve | resume | replace-intent | no-image | project | allowed-path)
        refuse "$list has -$flag, which this script sets, the settings supply, or the operator passes"
        ;;
      commit | source | recipe | base-image | base-build-ref | registry | local-registry-port | image-name | ref-tag | \
        git | container | temp-dir | dns | build-proxy | go-module-dir | swift-package-dir)
        refuse "$list has -$flag, which retired with project images; remove it"
        ;;
      esac
    done <<<"$flags"
  done

  base_tip=$(resolve_tip "$base_ref") || exit 1
  [[ -z "$template_base" || "$template_base" == "$base_tip" ]] ||
    refuse "the template requires repository.base_sha $template_base, but $base_ref's tip in $repo_checkout is $base_tip; reset $base_ref to $template_base, or drop repository.base_sha from the template or machine file so exit-root renders the tip"
  git -C "$repo_checkout" show "$base_tip:.freeside/verify.json" >"$work/verify.json" 2>"$work/verify.err" || {
    tail -n 20 "$work/verify.err" >&2
    die "$base_ref's tip $base_tip in $repo_checkout has no readable .freeside/verify.json, which onboarding would refuse too"
  }
  tip_recipe="sha256:$("${sha256[@]}" <"$work/verify.json" | cut -d' ' -f1)"
fi

# --------------------------------------------------------- refuse and create
refuse_supervised_path "exit root" "$root" || exit 2

state_version=exit-root-v2
state_get() { jq -r "$1 // empty" "$state"; }
# state_set <key> <json value>
state_set() {
  jq --arg k "$1" --argjson v "$2" '.[$k] = $v' "$state" >"$state.tmp"
  mv "$state.tmp" "$state"
}

# port_listening <port>: whether anything listens on the port, any address.
port_listening() { lsof -nP -iTCP:"$1" -sTCP:LISTEN >/dev/null 2>&1; }

if [[ -e "$root" || -L "$root" ]]; then
  [[ -f "$state" ]] || refuse "$root exists but holds no exit-root.json; name a new root"
  [[ "$(state_get .version)" == "$state_version" ]] ||
    refuse "$root was made by an older exit-root.sh, whose projects have an image no daemon serves; name a new root"
  [[ "$rehearse" == false ]] || refuse "$root already exists; a rehearsal root is single-use, so name a new root"
  [[ "$(state_get .rehearsal)" != true ]] ||
    refuse "$root is a rehearsal root, which is single-use; name a new root for this pass"
  recorded_pass=$(state_get .pass)
  [[ "$recorded_pass" == "$pass" ]] || refuse "$root was made for the \"$recorded_pass\" pass, not \"$pass\""
  port=$(state_get .port)
  ! port_listening "$port" ||
    refuse "port $port of $root is in use; stop that root's deputy (or whatever holds the port) and rerun"
  say "resuming $root (port $port)"
else
  mkdir -p "$roots_dir"
  claimed=$(find "$roots_dir" -mindepth 2 -maxdepth 2 -name exit-root.json -exec jq -r '.port // empty' {} \; 2>/dev/null || true)
  port=$port_base
  while port_listening "$port" || grep -qx -- "$port" <<<"$claimed"; do
    port=$((port + 1))
    ((port <= 65535)) || die "no free port from $port_base"
  done
  mkdir -m 0700 "$root"
  mkdir -m 0700 "$root/daemon" "$root/seed" "$logs"
  jq -n --arg pass "$pass" --argjson port "$port" --argjson rehearsal "$rehearse" --arg version "$state_version" '
    {version: $version, pass: $pass, port: $port} + (if $rehearsal then {rehearsal: true} else {} end)' >"$state"
  say "created $root (port $port)"
  # Printed now, so a build that fails below still names the root.
  [[ "$rehearse" == false ]] || printf 'root=%s\n' "$root"
fi
mkdir -p "$logs" "$root/builds"
listen="$listen_host:$port"

# ------------------------------------------------------------------- build
build_dir="$root/builds/$build_sha"
src="$build_dir/src"
freesided="$build_dir/freesided"
if [[ ! -d "$build_dir" ]]; then
  partial=$(mktemp -d "$root/builds/.partial.XXXXXX")
  mkdir "$partial/src"
  say "extracting $build_sha"
  # tar can exit at the end-of-archive marker before git writes the last
  # padding; draining the rest keeps that from failing the pipe on SIGPIPE.
  git -C "$repo_root" archive "$build_sha" | { tar -x -C "$partial/src" && cat >/dev/null; }
  if [[ -z "$scenario" ]]; then
    say "building freesided at $build_sha (log: $logs/build.log)"
    (cd "$partial/src/daemon" && go build -ldflags "-X main.version=$build_sha" -o "$partial/freesided" ./cmd/freesided) \
      >"$logs/build.log" 2>&1 || {
      tail -n 20 "$logs/build.log" >&2
      die "go build failed at $build_sha"
    }
  fi
  mv "$partial" "$build_dir"
  partial=''
fi
if [[ "$(state_get .build)" != "$build_sha" ]]; then
  state_set build "\"$build_sha\""
fi

# ---------------------------------------------------------------- scenario
if [[ -n "$scenario" ]]; then
  instance="$root/instance"
  [[ ! -e "$instance" ]] ||
    refuse "$instance already ran a scenario, which is single-use; name a new root for another instance"
  printf 'approval=approve the %s scenario'"'"'s specification in a paired client when its task waits for it\n' "$scenario"
  cleanup
  trap - EXIT
  exec bash "$src/scripts/dev-instance.sh" --daemon-only --scenario "$scenario" \
    --root "$instance" --listen "$listen"
fi

# -------------------------------------------------------- render settings
settings="$root/daemon/settings.json"
if [[ -z "$(state_get .tree_commit)" ]]; then
  # Start from the pass's last adopted tree, else the checkout's HEAD; auth
  # prepare says whether it matches.
  tree_start=$(git -C "$tree_checkout" rev-parse --verify --quiet "refs/heads/exit-root/$pass") ||
    tree_start=$(git -C "$tree_checkout" rev-parse --verify --quiet HEAD) ||
    die "the agent-tree checkout $tree_checkout has no commit (docs/production-walkthrough.md, Where The Agent Tree Lives)"
  state_set tree_commit "\"$tree_start\""
fi

bound_recipe() {
  local db="$root/daemon/freeside.db"
  [[ -f "$db" ]] || return 0
  "$freesided" settings show -db "$db" -project "$(jq -r '.repository.project // empty' "$work/sources.json")" \
    >"$logs/settings-show.json" 2>"$logs/settings-show.err" || {
    tail -n 20 "$logs/settings-show.err" >&2
    die "could not read the project's stored settings; see $logs/settings-show.err"
  }
  jq -r '.sections // [] | .[] | select(.section == "recipe_binding") | .value.recipe_digest' "$logs/settings-show.json"
}
recipe=$(bound_recipe) || exit 1
recipe=${recipe:-$tip_recipe}

render_settings() {
  local second='null'
  [[ "$second_writer" != true ]] || second=$(jq -c '.exit_root.second_writer' "$machine")
  jq -n --slurpfile sources "$work/sources.json" --slurpfile s "$state" --arg recipe "$recipe" \
    --arg listen "$listen" --arg root "$root" --arg prompts "$src/prompts/phase-1a" \
    --arg checkout "$repo_checkout" --arg base "$base_tip" --argjson second "$second" '
    $sources[0] * {
      version: "freeside-deputy-settings-v1",
      listen: $listen,
      seed_root: ($root + "/seed"),
      prompts: {
        prompt_package: ($prompts + "/implementer.md"),
        specification_prompt_package: ($prompts + "/specifier.md"),
        remediation_prompt_package: ($prompts + "/remediator.md")
      },
      repository: {checkout: $checkout, base_sha: $base, execution_mode: "cordoned"},
      agent_tree: ({commit: $s[0].tree_commit} + (if $second == null then {} else {second_writer: $second} end)),
      approved_recipe: $recipe
    }' >"$settings.tmp"
  chmod 0600 "$settings.tmp"
  mv "$settings.tmp" "$settings"
}

mkdir -p "$root/inputs"
for input in task.md policy.json work-unit.json; do
  cp "$(pass_file "$input")" "$root/inputs/$input"
done
jq --argjson author "$(jq -c '.exit_root.commit_author // null' "$machine")" '
  if $author == null then .
  elif has("commit_author") then error("the template and the machine file both set commit_author")
  else . + {commit_author: $author} end' "$(pass_file publication.json)" >"$root/inputs/publication.json" ||
  refuse 'could not render publication.json'

setting() { jq -r "$1" "$settings"; }

# ------------------------------------------------------------- the steps
unread_container_bin=/usr/local/bin/container

prepare_root() {
  local db="$root/daemon/freeside.db" result="$logs/auth-prepare.json" attempt matches
  for attempt in 1 2; do
    say "running auth prepare (log: $logs/auth-prepare.err)"
    "$freesided" auth prepare -db "$db" -create -settings "$settings" -out "$root/daemon" \
      >"$result" 2>"$logs/auth-prepare.err" || {
      tail -n 20 "$logs/auth-prepare.err" >&2
      die "auth prepare failed; see $logs/auth-prepare.err"
    }
    matches=$(jq -r '.agent_tree_matches' "$result")
    if [[ "$matches" == true ]]; then
      state_set review_configuration_digest "$(jq -c '.review_configuration_digest // null' "$result")"
      [[ -n "$(state_get .review_configuration_digest)" ]] ||
        die "auth prepare matched but printed no review_configuration_digest; see $result"
      return 0
    fi
    [[ "$attempt" == 1 ]] ||
      die "the tree auth prepare emitted still differs from the committed one; see $result"
    commit_tree "$(jq -r '.patch' "$result")"
    render_settings
  done
}

settings_set() {
  local name=$1
  shift
  "$freesided" settings set -db "$root/daemon/freeside.db" "$@" \
    >"$logs/settings-set-$name.json" 2>"$logs/settings-set-$name.err" || {
    tail -n 20 "$logs/settings-set-$name.err" >&2
    die "settings set $name failed; see $logs/settings-set-$name.err"
  }
}

import_settings() {
  local db="$root/daemon/freeside.db"
  say "importing settings into $db (log: $logs/settings-import.json)"
  "$freesided" settings import -update -db "$db" -settings "$settings" -container-bin "$unread_container_bin" \
    >"$logs/settings-import.json" 2>"$logs/settings-import.err" || {
    tail -n 20 "$logs/settings-import.err" >&2
    die "settings import failed; see $logs/settings-import.err"
  }
}

switch_on() {
  local project
  project=$(setting .repository.project)
  if [[ "$(state_get .switched_on_project)" != "$project" ]]; then
    settings_set execution -section execution -value '{"enabled":true}'
    settings_set enabled -project "$project" -section enabled -value '{"enabled":true}'
    state_set switched_on_project "$(jq -cn --arg p "$project" '$p')"
  fi
}

commit_tree() {
  local patch=$1 ref="refs/heads/exit-root/$pass" old base index tree commit
  [[ -s "$patch" ]] || die "auth prepare wrote no tree patch at $patch; see $root/daemon/auth-adopt.log"
  # Moving a branch some worktree has checked out would change its files
  # under it, so that is the operator's to resolve.
  [[ -z "$(git -C "$tree_checkout" for-each-ref --format='%(worktreepath)' "$ref")" ]] ||
    refuse "exit-root/$pass is checked out in a worktree of $tree_checkout; switch that worktree off it and rerun"
  old=$(git -C "$tree_checkout" rev-parse --verify --quiet "$ref" || true)
  base=${old:-$(state_get .tree_commit)}
  index="$work/tree-index"
  rm -f "$index"
  GIT_INDEX_FILE=$index git -C "$tree_checkout" read-tree "$base"
  # The scratch index holds the branch tip, but git rm checks its entries
  # against the checkout's HEAD and working tree, which needn't match the
  # tip; -f skips that check, and with --cached it still touches only the
  # scratch index.
  GIT_INDEX_FILE=$index git -C "$tree_checkout" rm --cached -f -r -q --ignore-unmatch -- \
    policy/fragments policy/lineup policy/agents.lock
  GIT_INDEX_FILE=$index git -C "$tree_checkout" apply --cached "$patch"
  tree=$(GIT_INDEX_FILE=$index git -C "$tree_checkout" write-tree)
  commit=$(git -C "$tree_checkout" commit-tree "$tree" -p "$base" \
    -m "Adopt the $pass exit-root tree" -m "Emitted by freesided $build_sha on $root.")
  # An empty old value means the ref must not exist yet, in either hash.
  git -C "$tree_checkout" update-ref -m "exit-root: adopt the $pass tree" "$ref" "$commit" "$old"
  say "committed $patch as $commit on exit-root/$pass in $tree_checkout"
  state_set tree_commit "\"$commit\""
}

emit_head() {
  # A rehearsal printed root= when it made the root and serves no deputy
  # to attach.
  [[ "$rehearse" == false ]] || return 0
  printf 'root=%s\n' "$root"
  printf 'api_url=http://%s\n' "$listen"
  # The deputy's first question reaches no one until a client pairs, so
  # every stop names the command that attaches one from the same tree.
  printf 'client=bash %s --attach %s\n' "$(printf '%q' "$src/scripts/dev-instance.sh")" "$(printf '%q' "$root")"
}

require_claude_enrollments() {
  local missing identity token_state command
  missing=$(missing_claude_enrollments "$freesided" "$root/daemon/freeside.db" "$root/daemon" "$settings" \
    "$(setting .cordon.agent_cli)" "$(setting .cordon.agent_cli_sha256)" "$logs/host-tokens.err" "$recipe") || {
    tail -n 20 "$logs/host-tokens.err" >&2
    die "could not read the root's Claude tokens; see $logs/host-tokens.err"
  }
  [[ -n "$missing" ]] || return 0
  emit_head
  say "run each approval=claude_enrollment command, which prompts for a token from \`claude setup-token\`, then rerun this command"
  while IFS=$'\t' read -r identity token_state command; do
    say "$identity: $token_state"
    printf 'approval=claude_enrollment: %s\n' "$command"
  done <<<"$missing"
  exit 3
}

onboard_review() {
  local digest answered args=() arg status review="$root/daemon/onboard-review.json" approved="$root/daemon/onboard-approved.json"
  digest=$(state_get .review_configuration_digest)
  [[ -n "$digest" ]] || die "auth prepare recorded no review_configuration_digest; see $logs/auth-prepare.json"
  args=(onboard "$repo" -db "$root/daemon/freeside.db" -no-image -project "$(setting .repository.project)"
    -repository-id "$(setting .repository.repository_id)" -base-ref "$base_ref" -review-config-digest "$digest")
  while IFS= read -r arg; do args+=("$arg"); done < <(jq -r --arg r "$repo" \
    '(.exit_root.onboard_args // [])[], (.exit_root.repositories[$r].onboard_args // [])[]' "$machine")
  if [[ "$replace_intent" == true ]]; then
    args+=(-replace-intent)
  elif [[ "$(state_get .onboard_resume)" == true ]]; then
    args+=(-resume)
  fi
  say "running the onboarding review (log: $logs/onboard-review.err)"
  "$freesided" "${args[@]}" >"$review" 2>"$logs/onboard-review.err" || {
    tail -n 20 "$logs/onboard-review.err" >&2
    # An expired intent's error ends with the -replace-intent command that
    # recovers; this script runs it under its own flag. Match that sentence,
    # not any mention of -replace-intent: the refusal of another root's
    # pending intent and the usage text name the flag too.
    [[ "$replace_intent" == true ]] ||
      ! grep -q -F 'open a new intent, which changes the approval digest, with:' "$logs/onboard-review.err" ||
      say "rerun this command with --replace-intent to open a new installation intent"
    die 'the onboarding review failed; the completed approval, if any, stays in place, and a rerun reviews again'
  }
  [[ ! -e "$approved" ]] || mv "$approved" "$root/daemon/onboard-approved.superseded-$(date +%s).json"
  answered=$(jq -n --arg d "$digest" --argjson a "$(repository_authority)" \
    '{review_configuration_digest: $d, repository_authority: $a}')
  status=$(jq -r '.status // empty' "$review")
  case $status in
  installation_pending)
    state_set onboard_resume true
    state_set onboarded null
    state_set approval_command null
    emit_head
    local rerun='rerun this command'
    [[ "$replace_intent" != true ]] || rerun='rerun this command without --replace-intent'
    printf 'approval=complete the GitHub App installation for %s at %s, then %s\n' \
      "$repo" "$(jq -r '.installation_url' "$review")" "$rerun"
    exit 3
    ;;
  review_required)
    local command expires
    command="$(printf '%q ' "$freesided" "${args[@]}" -approve "$(jq -r '.approval_digest' "$review")")> $(printf '%q' "$approved")"
    state_set approval_command "$(jq -n --arg c "$command" '$c')"
    state_set onboarded "$answered"
    emit_head
    say "read the review in $review before approving"
    expires=$(jq -r '.installation.pending.expires_at // empty' "$review")
    [[ -z "$expires" ]] ||
      say "approve before the installation intent expires at $expires; rerun with --replace-intent after that"
    printf 'approval=%s\n' "$command"
    exit 3
    ;;
  complete)
    cp "$review" "$approved"
    state_set onboarded "$answered"
    say "the onboarding review carried the active approval forward; no approval needed"
    ;;
  *) die "the onboarding review returned status \"$status\"; see $review" ;;
  esac
}

require_review_store() {
  local snapshot input_root login command
  [[ "$(setting '.agent_tree.review_harness // ""')" =~ ^(codex_cli)?$ ]] || return 0
  snapshot=$(setting .review.auth_snapshot)
  [[ ! -e "$snapshot" ]] || return 0
  input_root=$(setting .review.input_root)
  login="$root/codex-login"
  command="$(printf '%q ' install -d -m 700 "$login" "$input_root")&& CODEX_HOME=$(printf '%q' "$login") codex login"
  command+=" && $(printf '%q ' chmod 600 "$login/auth.json")&& $(printf '%q ' "$freesided" enroll-codex \
    -db "$root/daemon/freeside.db" -project "$(setting .repository.project)" \
    -auth-identity "$(setting .agent_tree.review_auth_identity)" -input-root "$login" \
    -input-file "$login/auth.json" -auth-store-root "$input_root" -auth-store "$snapshot")"
  command+="&& $(printf '%q ' rm -rf "$login")"
  emit_head
  if [[ "$rehearse" == true ]]; then
    say "the reviewer's store $snapshot does not exist; enroll the reviewer, then rehearse again on a new root"
  else
    say "the reviewer's store $snapshot does not exist; enroll the reviewer, then rerun this command"
  fi
  say "never put a raw codex login at $snapshot (docs/production-walkthrough.md, Enroll The Reviewer Before The First Start)"
  printf 'approval=codex_enrollment: %s\n' "${command% }"
  exit 3
}

approved_complete() {
  local approved="$root/daemon/onboard-approved.json"
  [[ -s "$approved" && "$(jq -r '.status // empty' "$approved" 2>/dev/null)" == complete ]]
}

stop_for_approval() {
  emit_head
  say "no completed onboarding approval at $root/daemon/onboard-approved.json; run the approval command, which writes it"
  printf 'approval=%s\n' "$(state_get .approval_command)"
  exit 3
}

repository_authority() {
  jq -cS '.repository | {repo, repository_id, base_ref, allowed_paths, project}' "$settings"
}

onboard_project() {
  local review=''
  if [[ -z "$(state_get .onboarded)" ]]; then
    review='no onboarding review is recorded'
  elif [[ "$replace_intent" == true ]]; then
    review='--replace-intent opens a new installation intent'
  elif [[ -e "$root/daemon/onboard-approved.json" ]] && ! approved_complete; then
    review='the approval command ran but did not complete'
  elif [[ "$(state_get .onboarded.review_configuration_digest)" != "$(state_get .review_configuration_digest)" ]]; then
    review='the review configuration changed since the last review'
  elif [[ "$(jq -cS .onboarded.repository_authority "$state")" != "$(repository_authority)" ]]; then
    review="the project's repository settings changed since the last review"
  fi
  if [[ -n "$review" ]]; then
    say "$review; reviewing"
    onboard_review
  fi
  approved_complete || stop_for_approval
  [[ -n "$(bound_recipe)" ]] ||
    die "onboarding completed, but the project has no stored recipe_binding; see $root/daemon/onboard-approved.json"
}

check_submission() {
  local rc=0
  say "checking the submit inputs in $root/inputs as submit would (log: $logs/check-submission.err)"
  "$freesided" check-submission -root "$root" -task "$root/inputs/task.md" \
    -policy "$root/inputs/policy.json" -publication "$root/inputs/publication.json" \
    -work-unit "$root/inputs/work-unit.json" >"$logs/check-submission.err" 2>&1 || rc=$?
  [[ "$rc" -ne 0 ]] || return 0
  tail -n 20 "$logs/check-submission.err" >&2
  [[ "$rc" -ne 1 ]] ||
    refuse "submit would refuse the pass's inputs; correct the template or the machine file, then rerun (a rehearsal needs a new root)"
  die "check-submission did not run (status $rc); see $logs/check-submission.err"
}

start_key() {
  local settings_key enrollments db="$root/daemon/freeside.db"
  settings_key=$(jq -S 'del(.repository.base_sha)' "$settings" | git -C "$repo_root" hash-object --stdin)
  if [[ ! -f "$db" ]]; then
    enrollments=none
  elif ! enrollments=$("$freesided" auth list -db "$db" 2>"$logs/auth-list.err" | jq -cS '
    [.identities | sort_by(.id)[] | {id, enabled, enrollments: (.enrollments | sort_by(.id)
      | map({id, harness_client, route, auth_method, credential_mode}))}]'); then
    say "could not read the enrollments in $db (log: $logs/auth-list.err); running auth prepare"
    return 0
  fi
  printf '%s\n%s\n' "$settings_key" "$enrollments" | git -C "$repo_root" hash-object --stdin
}

render_settings

# ------------------------------------------------------------- rehearsal
if [[ "$rehearse" == true ]]; then
  check_submission
  require_review_store
  printf 'rehearsal=passed\n'
  exit 0
fi

# ---------------------------------------------------------------- onboard
require_claude_enrollments
require_review_store
key=$(start_key)
if [[ -z "$key" || "$key" != "$(state_get .composed_inputs)" ]]; then
  prepare_root
  key=$(start_key)
  [[ -z "$key" ]] || state_set composed_inputs "\"$key\""
fi
import_settings
onboard_project
switch_on

# ------------------------------------------------------- routing and pools
writer=$(setting .agent_tree.auth_identity)
second=$(setting '.agent_tree.second_writer.auth_identity // ""')
# shellcheck disable=SC2016 # jq's variables, not the shell's
symbols='def id: if . == "writer" then $w else $s end;'
orders=()
while IFS= read -r order; do orders+=(-order "$order"); done < <(jq -r --arg w "$writer" --arg s "$second" "$symbols"'
  (.routing // {}) | to_entries[] | "\(.key)=" + (.value | map(id + "/claude_code") | join(","))' <<<"$pass_json")
if ((${#orders[@]} > 0)); then
  say "setting the routing order"
  "$freesided" routing set -db "$root/daemon/freeside.db" -agent-tree "$tree_checkout" \
    -agent-tree-commit "$(state_get .tree_commit)" "${orders[@]}" >"$logs/routing-set.json" 2>"$logs/routing-set.err" || {
    tail -n 20 "$logs/routing-set.err" >&2
    die 'routing set failed'
  }
fi
while IFS=$'\t' read -r pool limit; do
  [[ -n "$pool" ]] || continue
  say "setting $pool's parallel limit to $limit"
  "$freesided" set-pool-limit -db "$root/daemon/freeside.db" -pool "$pool" -max-parallel-executions "$limit" \
    >>"$logs/set-pool-limit.json" 2>"$logs/set-pool-limit.err" || {
    tail -n 20 "$logs/set-pool-limit.err" >&2
    die "set-pool-limit failed for $pool"
  }
done < <(jq -r --arg w "$writer" --arg s "$second" "$symbols"'
  (.pool_limits // {}) | to_entries[] | "identity:\(.key | id)\t\(.value)"' <<<"$pass_json")

# ------------------------------------------------------------------ ready
check_submission
emit_head
seed=$(jq -r '.seed_exhausted // empty' <<<"$pass_json")
if [[ -n "$seed" ]]; then
  seed_identity=$writer
  [[ "$seed" == writer ]] || seed_identity=$second
  say "run the next= command, with the reset filled in, just before submit: the pool's next collection clears the seed"
  printf 'next=%s-resets-at <RFC 3339 reset, in the future>\n' \
    "$(printf '%q ' "$freesided" auth seed-exhausted -db "$root/daemon/freeside.db" -pool "identity:$seed_identity" \
      -window five_hour -model "$(setting .writers.specifier.model)")"
fi
printf 'submit=%s\n' "$(printf '%q ' "$freesided" submit -db "$root/daemon/freeside.db" \
  -project "$(setting .repository.project)" -task "$root/inputs/task.md" -policy "$root/inputs/policy.json" \
  -publication "$root/inputs/publication.json" -work-unit "$root/inputs/work-unit.json" | sed 's/ $//')"
say "ready: start the deputy with $freesided deputy -root $root -listen $listen -prod-daemon $(setting .prod.installed_daemon) -memory-budget-mib $(setting .memory_budget_mib), attach a client with the client= command, then run the submit= command once the deputy logs 'ready for submissions'"
