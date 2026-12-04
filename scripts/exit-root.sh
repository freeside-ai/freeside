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
#   --rehearse       rehearse a real run's configuration on a new root (A
#                    rehearsal, below); needs --template
#
# A pass directory holds settings.json (deputy settings keys), the submit
# inputs (task.md, policy.json, publication.json, work-unit.json), and an
# optional pass.json: `base` (a bundled pass whose settings and inputs it
# extends), `second_writer` (true adds the machine's second writer),
# `routing` and `pool_limits` (by the symbols `writer` and `second_writer`),
# and `seed_exhausted` (the symbol whose pool the pass seeds before submit).
#
# A deputy pass, in order, each step skipped once done:
#   1. Refuse a root under a supervised state root (supervised-paths.sh), a
#      root another pass made, and settings that a template and the machine
#      file both set, or that set a key this script computes, all before
#      anything is created. Refuse (exit 2) a production rig lease another
#      root holds, before the fetch: a manifest at
#      <passwd home>/.freeside/rig-locks/production-rig.json (the lease
#      directory EXIT_ROOT_RIG_LEASE_ROOT replaces, for tests) whose
#      resources.state_root isn't this root's daemon directory, or one that
#      can't be read. This root's own lease goes on, since the deputy
#      recovers an interrupted run's lease on its own root. Fetch
#      repository.base_ref from origin into the
#      repository checkout the machine file names; a failed fetch stops the
#      run (exit 1) before anything is created. A template or machine file
#      that sets repository.base_sha names the base the pass requires, and
#      a fetched tip other than that commit is refused (exit 2), on a new
#      root and a rerun alike, and again at each review's fetch; a real
#      run's template leaves it out.
#   2. Pick the lowest free port from port_base that no other root under
#      roots_dir claims, and keep it on every rerun.
#   3. Build <root>/builds/<sha>/freesided from `git archive`, stamped with
#      -X main.version=<sha> (preflight's daemon_build check needs the stamp).
#   4. Render <root>/daemon/settings.json, mode 0600, from the machine file,
#      the template, and the state file, on every run. The rendered
#      repository.base_sha is the tip step 1 fetched, or the tip a later
#      onboarding review in the same run fetched, so the deputy follows the
#      base ref with no fetch or re-pin by hand.
#   5. Pin images.agent and approved_recipe from
#      <root>/daemon/onboard-approved.json whenever it holds a completed
#      approval the script hasn't pinned from yet. An approval that applied
#      at a tip the base ref moved to after its review records that tip as
#      its image_request.commit_sha; the state file takes it as the
#      reviewed tip. A pin that replaces the recipe adds the replaced one
#      to retained_recipes, so evidence stored under it still reads
#      (#3556). When the settings, apart from repository.base_sha, or the
#      root's enrollments (from `freesided auth list`) differ from the last
#      start that composed (a new root, a new build's prompt packages, a
#      changed machine file, a new image, an enrollment from enroll-codex),
#      start the deputy once and stop it; a moved tip alone starts none,
#      since no adoption input reads the base. Before that start, a Codex
#      reviewer whose review.auth_snapshot doesn't exist stops the run with
#      approval=codex_enrollment: the login and enroll-codex commands that
#      create it; a rerun once it exists goes on. On a tree mismatch, commit
#      its patch on branch exit-root/<pass> of the agent-tree checkout, never
#      touching the checkout's current branch or working tree, and start
#      again. Prelaunch can't see such a change, since it compares the tree
#      only with the last start's patch. The start's composition manifest
#      is copied to <root>/logs while the deputy serves, since its stop
#      removes the original, and the copy's review_configuration_digest
#      goes to the state file. A start that composes enables execution
#      until it is stopped, so on a root that already ran tasks a rerun may
#      resume one; reruns are for iterating, and a counted pass uses a
#      fresh root. The start waits as long as the deputy's log grows, and
#      gives up once the log stays still for EXIT_ROOT_SERVE_STALL_SECONDS
#      (default 900).
#   6. Every onboarding review runs at the base ref's tip, fetched from the
#      repository checkout's origin just before `freesided onboard` runs
#      (which refuses any other -commit), with no deputy start in between;
#      the state file records that tip, and step 4 renders the deputy at it.
#      A review refused because the tip moved in those seconds keeps the
#      completed approval in place, and a rerun reviews the new tip with no
#      start first. Once onboarded, run the review again when the review
#      configuration digest or the template's repository.base_sha differs
#      from the ones the last review answered, since prelaunch keeps passing
#      the old trust profile; the base ref moving on its own asks for none.
#      A root whose state file predates that record but holds a completed
#      approval reviews again once, to record what its review binds.
#      Before that review's approval, stop with its approval command, which
#      fetches the base ref into the repository checkout first: an approval
#      after the tip moved applies at the new tip when nothing it covers
#      changed there, and reads that tip's recipe and image inputs. A
#      review that changes nothing the active approval trusts completes on
#      its own (`freesided onboard` carries the approval forward): its
#      output becomes the completed approval, step 5 pins its image, and the
#      run goes on with no stop. Then run `freesided prelaunch -no-live` and
#      act on its first_missing:
#      trust_profile: run the onboarding review (never -approve) with the
#        state file's review digest and stop with the approval command,
#        unless it carried the approval forward;
#      project_image, approved_recipe: stop with the approval command when
#        the approving run's output, <root>/daemon/onboard-approved.json,
#        is missing or incomplete.
#      With nothing left to onboard, when prelaunch's only failure is
#      system_health items that all close on a deputy start, start the
#      deputy once to rerun its start-up checks and prelaunch again; a second
#      such failure stops with the items' ids.
#   7. Stop (exit 1) while the passing prelaunch says no recorded image
#      serves the rendered base: a submit then would hold under
#      image_upkeep_pending until image upkeep builds the tip's image, so
#      the operator reruns once it has. Then apply the pass's routing
#      order and pool limits, run
#      `freesided probe-lineup` (one short call per role), and require
#      `prelaunch -no-live` to pass.
#
# A scenario pass extracts the build's source tree and execs its
# scripts/dev-instance.sh --daemon-only --scenario <name> --root
# <root>/instance --listen <listen_host>:<port>, which stays in the
# foreground; a scenario instance is single-use, so a rerun is refused.
#
# A rehearsal (--rehearse, #3753) runs a real run's template on a new
# ephemeral root before the owner is booked, so defects in the real
# configuration surface without the operator. It shares step 1's refusals
# and fetch, step 3's build (which also builds freeside-project-image), and
# step 4's render, then:
#   a. Checks the submit inputs it rendered under <root>/inputs with
#      `freesided check-submission` (#4004), prelaunch's inputs submission
#      check alone: what submit refuses of a new submission before it saves
#      anything, plus the policy's paths against the rendered settings'
#      repository.allowed_paths, which submit leaves to admission. It reads
#      the settings and the four files and nothing else. Inputs it refuses
#      stop the rehearsal with exit 2 before the reviewer check and the
#      build, so the template is corrected without spending an attempt or
#      reaching the operator's checkpoint. A build whose source has no
#      check-submission verb can't be rehearsed and exits 1.
#   b. Stops before the image build, so neither stop spends an attempt
#      (#3967), when a Codex reviewer's store is missing, with
#      approval=codex_enrollment (exit 3) as step 5 does, or when its access
#      token has under an hour left (`freesided probe-lineup
#      -review-credential-only`), with approval=codex_renewal (exit 3): the
#      renew-codex command, whose <root> and <approved_recipe> are the root
#      whose database enrolled the reviewer. Any other failure of that check
#      exits 1 before the build.
#   c. Reads .freeside/verify.json at the fetched tip, the bytes
#      `freesided onboard` reads, and builds the project image with
#      freeside-project-image, which runs the recipe's project_image
#      commands that don't ask for history in the image. It first reuses an
#      image an earlier rehearsal on this host recorded, when one is still
#      admissible at the tip (-reuse-if-admissible -source <checkout>, on
#      the terms onboarding reuses an admitted image, and with the image
#      still in the local container store); --rebuild-image skips that and
#      always builds. Images are recorded in a rehearsal-only catalog,
#      <roots_dir>/.rehearsal-images/<fingerprint>/freeside.db, where the
#      fingerprint is `git hash-object` of `git ls-tree -r <sha>` over the
#      builder and proof sources and the database's migrations at --build
#      (builder_sources), so a build whose builder or migration history
#      differs gets an empty catalog and builds fresh, and never opens a
#      database another build's migrations moved past it. Rehearsals with
#      the same builder sources share that database; SQLite orders their
#      writes and the builder turn their builds, though two that create a
#      new catalog at once can race, and the loser fails and is rerun.
#      A reused image's recipe proof ran at its own build commit, not at
#      the tip.
#      The builder gets only the image flags from the machine file's
#      onboard_args lists (see builder_flags) and
#      -local-registry-port exit_root.rehearsal.local_registry_port, a
#      registry no onboarding pushes to. It has no token source, so it
#      clones anonymously and a private repository's build fails; that
#      project's recipe is proven at onboarding instead.
#   d. Renders the settings again with images.agent set to the built image
#      and runs `freesided probe-lineup` with no rig token, whose writer
#      calls take the probe path `auth add` takes, and whose reviewer call
#      still refuses a token that aged under its ten-minute floor during
#      the build.
# It never runs onboard, prelaunch, deputy, submit, routing, set-pool-limit,
# or auth add, needs no App credential, reads or writes nothing under the
# prod root, and reads no rig lease, since it takes none; a scenario pass
# reads none either. Its root is single-use: a rerun names a new root, and no
# deputy pass resumes one.
#
# Stdout: root=<root>, api_url=<url> once known, client=<command> (attaches
# the Debug app, built from the same <sha> source tree as the deputy, once
# the deputy serves: dev-instance.sh --attach), one approval=<step> per
# approval still needed, next=<command> for a step the operator runs just
# before submit, and, on a ready root, submit=<command>, which submits the
# pass's inputs once the deputy is started. A scenario pass prints its
# approval= line, then dev-instance.sh's own root= (the instance), api_url=,
# and task= lines. A rehearsal prints root=, then nothing more when the
# submit-input check refuses, its one approval= line when a reviewer stop
# comes before the build, or image=<ref> once the image builds,
# image_source=reused or image_source=built right after it,
# probe=<root>/daemon/lineup-probe.json once the probe passes, and
# rehearsal=passed last.
# Progress goes to stderr; logs go to <root>/logs.
#
# Exit codes: 0 when the root is ready, 3 when it stopped for an approval,
# 2 on a usage error or refusal, 1 on any other failure, including a failed
# fetch of the base ref and a tip no recorded image serves yet. A scenario
# pass exits with dev-instance.sh's code. A rehearsal exits 0 only when both
# the image build and the probe passed, 2 when the submit-input check
# refused the template's inputs or could not load the settings rendered
# from the template and machine file, 3 when a reviewer stop came before the
# build, and 1 when the input check could not run (including a build
# without it), or the reviewer check, the build, or the probe failed.
#
# Bash 3.2 compatible (macOS /bin/bash). Needs jq, git, go, and lsof.
set -euo pipefail

usage() {
  echo 'usage: exit-root.sh --pass PASS --build SHA [--machine FILE] [--template DIR] [--replace-intent] NAME' >&2
  echo '       exit-root.sh --rehearse --pass LABEL --template DIR --build SHA [--machine FILE] [--rebuild-image] NAME' >&2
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
rebuild_image=false
name=''
while [[ $# -gt 0 ]]; do
  case $1 in
  --replace-intent) replace_intent=true ;;
  --rehearse) rehearse=true ;;
  --rebuild-image) rebuild_image=true ;;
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
serve_stall=${EXIT_ROOT_SERVE_STALL_SECONDS:-900}
[[ "$serve_stall" =~ ^[1-9][0-9]*$ ]] || refuse "EXIT_ROOT_SERVE_STALL_SECONDS must be a positive number of seconds"

repo_root="$(cd -P "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
passes_dir="$repo_root/scripts/exit-root/passes"
# shellcheck source=scripts/supervised-paths.sh
source "$repo_root/scripts/supervised-paths.sh"
for tool in jq git go lsof; do
  # Without lsof every port would look free.
  command -v "$tool" >/dev/null || refuse "$tool is required"
done

[[ "$name" =~ ^[A-Za-z0-9._-]+$ && "$name" != . && "$name" != .. ]] ||
  refuse "root name \"$name\" must be letters, digits, '.', '_', or '-'"
[[ "$name" != .rehearsal-images ]] || refuse 'a root may not be named .rehearsal-images, the rehearsal image catalog'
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
[[ "$rebuild_image" == false || "$rehearse" == true ]] || refuse '--rebuild-image applies only to --rehearse'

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
  ["images","agent"],["approved_recipe"],["retained_recipes"]]'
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

# resolve_tip <base_ref>: fetches the base ref from the repository checkout's
# origin and prints its tip. The fetch also puts the tip in the checkout,
# which the deputy's base checks and `freesided onboard -source` read the
# commit from. git's error goes to the scratch directory, since the root's
# logs may not exist yet.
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
  # The script passes these itself; -approve stays the operator's.
  # shellcheck disable=SC2016 # $r is jq's
  for list in '.exit_root.onboard_args' '.exit_root.repositories[$r].onboard_args'; do
    jq -e --arg r "$repo" "($list // []) | type == \"array\" and all(type == \"string\") and
      all(. != \"-db\" and . != \"-repository-id\" and . != \"-commit\" and . != \"-base-ref\" and
        . != \"-source\" and . != \"-review-config-digest\" and . != \"-approve\" and . != \"-resume\" and
        . != \"-replace-intent\")" "$machine" >/dev/null ||
      refuse "$list must be an array of strings without a flag the script sets or -approve"
  done

  if [[ "$rehearse" == true ]]; then
    # flag_pairs splits one onboard_args list into [name, value] pairs, each
    # either "-name value" or "-name=value" with one or two dashes; onboard's
    # only boolean flags are the ones the loop above refuses. A pair never
    # spans the two lists.
    # shellcheck disable=SC2016 # jq's variables, not the shell's
    jq_flags='def flag_pairs: if length == 0 then empty
      elif (.[0] | test("^--?[^-=][^=]*=")) then (.[0] | sub("^--?"; "") | capture("^(?<n>[^=]+)=(?<v>.*)$") | [.n, .v]), (.[1:] | flag_pairs)
      elif (.[0] | test("^--?[^-]")) and length >= 2 then [(.[0] | sub("^--?"; "")), .[1]], (.[2:] | flag_pairs)
      else error("\(.[0]) is not a flag with a value") end;
    def pairs($r): ((.exit_root.onboard_args // []) | flag_pairs), ((.exit_root.repositories[$r].onboard_args // []) | flag_pairs);'
    jq -e --arg r "$repo" "$jq_flags"'[pairs($r)] | length >= 0' "$machine" >/dev/null 2>&1 ||
      refuse "the machine file's onboard_args must hold flags with values, as freesided onboard reads them"
    rehearsal_port=$(mval '(.exit_root.rehearsal | objects | .local_registry_port)')
    if ! [[ "$rehearsal_port" =~ ^[0-9]+$ ]] || ((rehearsal_port < 1024 || rehearsal_port > 65535)); then
      refuse 'a rehearsal needs exit_root.rehearsal.local_registry_port, a loopback registry port from 1024 to 65535 that no onboarding uses'
    fi
    jq -e --arg r "$repo" --arg p "$rehearsal_port" "$jq_flags"'
      all(pairs($r); .[0] != "local-registry-port" or (.[1] | tostring) != $p)' "$machine" >/dev/null ||
      refuse "exit_root.rehearsal.local_registry_port $rehearsal_port is onboarding's -local-registry-port; a rehearsal must never push into the registry real roots' images come from"
    # builder_flags: the image flags freeside-project-image takes, by an
    # allowlist so a new App flag in onboard_args never reaches the builder.
    # -registry is left out too, so the image lands only in the rehearsal's
    # own loopback registry.
    builder_flags=()
    while IFS= read -r arg; do builder_flags+=("$arg"); done < <(jq -r --arg r "$repo" "$jq_flags"'
      pairs($r) | select(.[0] | IN("base-image", "base-build-ref", "dns", "build-proxy", "image-name",
        "go-module-dir", "swift-package-dir", "ref-tag", "git", "container", "temp-dir")) | "-" + .[0], .[1]' "$machine")
    # builder_sources: what the build's builder and offline proof are made
    # of, and the migrations its store opens the catalog with. Their tree at
    # --build names the image catalog, so an image is reused only by a
    # builder built from the same sources as the one that built it, and a
    # build never meets a catalog whose migration history it would refuse.
    builder_sources=(daemon/internal/projectimage daemon/cmd/freeside-project-image daemon/internal/verify
      daemon/internal/ward/verification_room.go daemon/internal/domain/project_image.go images daemon/migrations)
    fingerprint=$(git -C "$repo_root" ls-tree -r "$build_sha" -- "${builder_sources[@]}" | git -C "$repo_root" hash-object --stdin) ||
      die "could not read the builder sources at $build_sha in $repo_root"
    catalog="$roots_dir/.rehearsal-images/$fingerprint"
  fi

  if [[ "$rehearse" == false ]]; then
    # A deputy start on this root would refuse a lease another root holds,
    # so refuse it here, before the fetch and anything this run creates.
    # The lease directory is the passwd home's, as the daemon's is, not
    # $HOME's.
    if [[ -n "${EXIT_ROOT_RIG_LEASE_ROOT:-}" ]]; then
      rig_lease_root=$EXIT_ROOT_RIG_LEASE_ROOT
    else
      account_home=$(supervised_account_home) ||
        refuse 'no passwd home to find the production rig lease in; set EXIT_ROOT_RIG_LEASE_ROOT'
      rig_lease_root=$account_home/.freeside/rig-locks
    fi
    rig_manifest=$rig_lease_root/production-rig.json
    if [[ -e "$rig_manifest" || -L "$rig_manifest" ]]; then
      rig_holder=$(jq -er '.resources.state_root | strings' "$rig_manifest" 2>/dev/null) ||
        refuse "the production rig manifest at $rig_manifest can't be read; inspect it before running a deputy pass"
      # The daemon records the state root with symlinks resolved.
      own_state_root=$(supervised_physical_path "$root/daemon") ||
        refuse "can't resolve $root/daemon to compare with the production rig lease at $rig_manifest"
      if [[ "$rig_holder" == "$own_state_root" ]]; then
        say "this root holds the production rig lease at $rig_manifest; going on, since this root's next deputy start recovers it"
      else
        rig_owner=$(jq -r '"\(.owner.user // "?")@\(.owner.host // "?") pid=\(.owner.pid // "?") since \(.acquired_at // "?")"' \
          "$rig_manifest" 2>/dev/null || echo 'an unreadable owner')
        refuse "the production rig lease at $rig_manifest belongs to $rig_holder, not this root: held by $rig_owner. If that run is over, recover it with \`freesided rig recover -state-root $rig_holder\`, then rerun"
      fi
    fi
  fi

  # Every pass renders the deputy at the base ref's tip, so it fetches that
  # first, before anything on the root is created or changed: the deputy's
  # repository_base and implementer_image checks read the base from this
  # checkout. A required base guards a pass that needs one exact commit,
  # such as the fixture's reset baseline.
  base_tip=$(resolve_tip "$base_ref") || exit 1
  [[ -z "$template_base" || "$template_base" == "$base_tip" ]] ||
    refuse "the template requires repository.base_sha $template_base, but $base_ref's tip in $repo_checkout is $base_tip; reset $base_ref to $template_base, or drop repository.base_sha from the template or machine file so exit-root renders the tip"
fi

# --------------------------------------------------------- refuse and create
refuse_supervised_path "exit root" "$root" || exit 2
[[ "$rehearse" == false ]] || refuse_supervised_path "rehearsal image catalog" "$catalog" || exit 2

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
  # Each rehearsal attempt keeps its own record as it ran.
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
  jq -n --arg pass "$pass" --argjson port "$port" --argjson rehearsal "$rehearse" '
    {version: "exit-root-v1", pass: $pass, port: $port} + (if $rehearsal then {rehearsal: true} else {} end)' >"$state"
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
  if [[ "$rehearse" == true ]]; then
    (cd "$partial/src/daemon" && go build -o "$partial/freeside-project-image" ./cmd/freeside-project-image) \
      >>"$logs/build.log" 2>&1 || {
      tail -n 20 "$logs/build.log" >&2
      die "go build of freeside-project-image failed at $build_sha"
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
  # Start from the pass's last adopted tree, else the checkout's HEAD; the
  # deputy's self-check says whether it matches.
  tree_start=$(git -C "$tree_checkout" rev-parse --verify --quiet "refs/heads/exit-root/$pass") ||
    tree_start=$(git -C "$tree_checkout" rev-parse --verify --quiet HEAD) ||
    die "the agent-tree checkout $tree_checkout has no commit (docs/production-walkthrough.md, Where The Agent Tree Lives)"
  state_set tree_commit "\"$tree_start\""
fi

# render_settings: repository.base_sha is the tip this run fetched last,
# step 1's or a later review's, so the deputy follows the base ref; the
# approval stays the trust profile's, which a moved tip alone doesn't change.
render_settings() {
  local second='null'
  [[ "$second_writer" != true ]] || second=$(jq -c '.exit_root.second_writer' "$machine")
  jq -n --slurpfile sources "$work/sources.json" --slurpfile s "$state" --slurpfile m "$machine" \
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
      repository: {checkout: $checkout, base_sha: $base},
      agent_tree: ({commit: $s[0].tree_commit} + (if $second == null then {} else {second_writer: $second} end)),
      images: {agent: ($s[0].image // $m[0].exit_root.placeholder.image)},
      approved_recipe: ($s[0].recipe // $m[0].exit_root.placeholder.recipe)
    } + (if ($s[0].retained_recipes // []) == [] then {} else {retained_recipes: $s[0].retained_recipes} end)' >"$settings.tmp"
  chmod 0600 "$settings.tmp"
  mv "$settings.tmp" "$settings"
}

# The submit inputs prelaunch checks and the pass submits.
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
missing=''
passed=''
run_prelaunch() {
  local rc=0
  rm -f "$root/daemon/prelaunch.json"
  "$freesided" prelaunch -root "$root" -no-live -task "$root/inputs/task.md" \
    -policy "$root/inputs/policy.json" -publication "$root/inputs/publication.json" \
    -work-unit "$root/inputs/work-unit.json" >"$logs/prelaunch.json" 2>"$logs/prelaunch.err" || rc=$?
  if [[ "$rc" -gt 1 || ! -f "$root/daemon/prelaunch.json" ]]; then
    tail -n 20 "$logs/prelaunch.err" >&2
    die "prelaunch did not run (status $rc)"
  fi
  missing=$(jq -r '.first_missing.prerequisite // ""' "$root/daemon/prelaunch.json")
  passed=$(jq -r '.passed' "$root/daemon/prelaunch.json")
}

prelaunch_failures() {
  jq -r '.checks[] | select(.status == "failed") | "  \(.group) \(.name): \(.evidence)"' "$root/daemon/prelaunch.json" >&2
}

# deputy_owned_items: prints the held system_health items' ids, comma
# separated, when they are prelaunch's only failure, each closes on a deputy
# start, and no operator stop is in force; fails otherwise. Prelaunch reads
# the database read-only, so a deputy start is what reruns the checks that
# close these items.
deputy_owned_items() {
  jq -er '
    select([.checks[] | select(.status == "failed") | "\(.group) \(.name)"] == ["state system_health"]
      and (.health_items | length > 0)
      and all(.health_items[]; .closes_on_deputy_start == true and .operator_stop == false))
    | [.health_items[].id] | join(", ")' "$root/daemon/prelaunch.json"
}

# setup_start: one deputy start, stopped once it serves. It adopts the
# identities and the tree and, when the tree matches, writes the composition
# manifest. Sets start_result to tree_mismatch or composed (the manifest was
# written, whatever composition checks failed); a failure before the tree
# comparison, such as exporter_image, ends the script. The deputy writes the
# manifest before it prints api_url and removes it on every stop, so the
# manifest is copied to the logs while the deputy serves; a composed start
# records the copy's review_configuration_digest in the state file.
start_result=''
setup_start() {
  local out="$logs/deputy-setup.out" err="$logs/deputy-setup.err" manifest="$root/daemon/composition-manifest.json"
  local copy="$logs/composition-manifest.json" pid rc=0 _ line size=-1 now_size started=$SECONDS still_since=$SECONDS
  say "starting the deputy once on $root (log: $err)"
  # The deputy removes an earlier manifest itself; removing it and the
  # copy here too keeps a stale one from passing for this start's.
  rm -f "$manifest" "$copy"
  # Created here so the wait below never reads the log before the
  # background job's redirect makes it.
  : >"$out"
  : >"$err"
  "$freesided" deputy -root "$root" >"$out" 2>"$err" &
  pid=$!
  # A cold base can take longer than any fixed deadline to build and check,
  # so the wait lasts while the deputy's log grows and ends only once it
  # has stayed still for the stall limit.
  while ! grep -q '"api_url"' "$out" 2>/dev/null; do
    if ! kill -0 "$pid" 2>/dev/null; then
      # It may have served just before it exited.
      grep -q '"api_url"' "$out" 2>/dev/null && break
      wait "$pid" 2>/dev/null || rc=$?
      tail -n 20 "$err" >&2
      die "the deputy exited before it served (status $rc)"
    fi
    now_size=$(wc -c <"$err" | tr -d ' ')
    if [[ "$now_size" != "$size" ]]; then
      size=$now_size
      still_since=$SECONDS
    elif ((SECONDS - still_since >= serve_stall)); then
      kill -TERM "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      tail -n 20 "$err" >&2
      die "the deputy timed out after $((SECONDS - started)) s; its log $err stayed still for $serve_stall s"
    fi
    sleep 0.2
  done
  # Kept at the deputy's own mode, and outside daemon/, where
  # submit --require-composition would read it as this run's manifest.
  [[ ! -f "$manifest" ]] || (umask 077 && cp "$manifest" "$copy")
  # TERM ends the deputy as Ctrl-C does (its signal context takes both), and
  # unlike INT a background job can receive it.
  kill -TERM "$pid"
  for _ in $(seq 1 300); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.2
  done
  ! kill -0 "$pid" 2>/dev/null || kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" || rc=$?
  ((rc == 0)) || {
    tail -n 20 "$err" >&2
    die "the deputy exited $rc; it may have left the rig lease: $freesided rig recover -state-root $root/daemon -confirm"
  }
  state_set api_url "$(head -n 1 "$out" | jq -c '.api_url')"
  if [[ -f "$copy" ]]; then
    state_set review_configuration_digest "$(jq -c '.review_configuration_digest // null' "$copy")"
    start_result=composed
  elif grep -q '^freesided deputy: agent_tree failed;' "$err"; then
    start_result=tree_mismatch
  else
    line=$(grep -m 1 '^freesided deputy: .* failed; execution stays disabled' "$err" || true)
    die "the deputy's start stopped before its tree comparison: ${line:-no self-check result}; see $err"
  fi
}

# commit_tree: commits the deputy's patch on exit-root/<pass> with a scratch
# index, so the checkout's HEAD, index, and working tree never change.
commit_tree() {
  local patch="$root/daemon/agent-tree.patch" ref="refs/heads/exit-root/$pass" old base index tree commit
  [[ -s "$patch" ]] || die "the deputy wrote no tree patch; see $root/daemon/auth-adopt.log"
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
  local url
  url=$(state_get .api_url)
  [[ -z "$url" ]] || printf 'api_url=%s\n' "$url"
  # The deputy's first question reaches no one until a client pairs, so
  # every stop names the command that attaches one from the same tree.
  printf 'client=bash %s --attach %s\n' "$(printf '%q' "$src/scripts/dev-instance.sh")" "$(printf '%q' "$root")"
}

# onboard_review: the one-time review, never -approve; stops with exit 3
# unless the review carried the active approval forward, which it records
# as the completed approval and returns. The digest comes from the state
# file, so a rerun that starts no deputy (the installation resume) still
# has it. `freesided onboard` refuses a -commit that isn't the base ref's
# live tip, so the review runs at the tip fetched just before it, with no
# deputy start in between, and the run then renders the deputy there.
onboard_review() {
  local digest tip bound args=() arg status review="$root/daemon/onboard-review.json" approved="$root/daemon/onboard-approved.json"
  digest=$(state_get .review_configuration_digest)
  [[ -n "$digest" ]] || die "the last composed start's manifest names no review_configuration_digest; see $logs/composition-manifest.json"
  tip=$(resolve_tip "$base_ref") || exit 1
  # The tip can move during a deputy start; a required base still binds.
  [[ -z "$template_base" || "$template_base" == "$tip" ]] ||
    refuse "the template requires repository.base_sha $template_base, but $base_ref moved to $tip before the onboarding review; reset $base_ref to $template_base and rerun"
  base_tip=$tip
  args=(onboard "$(setting .repository.repo)" -db "$root/daemon/freeside.db"
    -repository-id "$(setting .repository.repository_id)" -commit "$tip"
    -base-ref "$base_ref" -source "$repo_checkout" -review-config-digest "$digest")
  while IFS= read -r arg; do args+=("$arg"); done < <(jq -r --arg r "$repo" \
    '(.exit_root.onboard_args // [])[], (.exit_root.repositories[$r].onboard_args // [])[]' "$machine")
  if [[ "$replace_intent" == true ]]; then
    args+=(-replace-intent)
  elif [[ "$(state_get .onboard_resume)" == true ]]; then
    args+=(-resume)
  fi
  say "running the onboarding review at $tip (log: $logs/onboard-review.err)"
  "$freesided" "${args[@]}" >"$review" 2>"$logs/onboard-review.err" || {
    tail -n 20 "$logs/onboard-review.err" >&2
    # An expired intent's error ends with the -replace-intent command that
    # recovers; this script runs it under its own flag. Match that sentence,
    # not any mention of -replace-intent: the refusal of another root's
    # pending intent and the usage text name the flag too.
    [[ "$replace_intent" == true ]] ||
      ! grep -q -F 'open a new intent, which changes the approval digest, with:' "$logs/onboard-review.err" ||
      say "rerun this command with --replace-intent to open a new installation intent"
    die 'the onboarding review failed; the completed approval, if any, stays in place, and a rerun reviews the tip again'
  }
  # An approval from before this review binds an older review; keep it, but
  # out of the way of the step that reads the new one. A refused review
  # leaves it where it is.
  [[ ! -e "$approved" ]] || mv "$approved" "$root/daemon/onboard-approved.superseded-$(date +%s).json"
  # What this review bound, so a later run sees when either moves.
  bound=$(jq -n --arg d "$digest" --arg b "$tip" --arg t "$template_base" \
    '{review_configuration_digest: $d, base_sha: $b, template_base_sha: $t}')
  status=$(jq -r '.status // empty' "$review")
  case $status in
  installation_pending)
    state_set onboard_resume true
    # A new intent voids any recorded review's approval: its digest binds
    # the old intent revision.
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
    # The approval fetches the base ref first: if the tip moved since this
    # review, `freesided onboard` applies the approval there when nothing it
    # covers changed, reading the tip's recipe and image inputs from the
    # checkout.
    local command
    command="$(printf '%q ' git -C "$repo_checkout" fetch --quiet --no-tags origin "$base_ref")&& "
    command+="$(printf '%q ' "$freesided" "${args[@]}" -approve "$(jq -r '.approval_digest' "$review")")> $(printf '%q' "$approved")"
    state_set approval_command "$(jq -n --arg c "$command" '$c')"
    state_set onboarded "$bound"
    render_settings
    emit_head
    say "read the review in $review before approving"
    local expires
    expires=$(jq -r '.installation.pending.expires_at // empty' "$review")
    [[ -z "$expires" ]] ||
      say "approve before the installation intent expires at $expires; rerun with --replace-intent after that"
    printf 'approval=%s\n' "$command"
    exit 3
    ;;
  complete)
    # Nothing the active approval trusts changed, so the review carried it
    # forward: the review's output is the completed approval.
    cp "$review" "$approved"
    state_set onboarded "$bound"
    render_settings
    say "the onboarding review carried the active approval forward; no approval needed"
    onboard_carried=true
    ;;
  *) die "the onboarding review returned status \"$status\"; see $review" ;;
  esac
}

# require_review_store: a Codex reviewer's store exists before the first
# start, or this stops with the enrollment commands; exit 3. Only
# enroll-codex creates that store, from a login in a separate CODEX_HOME,
# because a raw login placed at review.auth_snapshot would be spent by the
# first refresh and leave the reviewer unenrolled.
require_review_store() {
  local snapshot input_root login command
  [[ "$(setting '.agent_tree.review_harness // "codex_cli"')" == codex_cli ]] || return 0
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

# require_review_lifetime: a rehearsal's Codex reviewer token outlasts the
# image build, or this stops with the renewal command before the build;
# exit 3 (#3967). probe-lineup -review-credential-only holds it to the
# one-hour floor renew-codex guarantees, reading only the store. The
# lineup probe's own ten-minute floor still applies after the build. The
# rehearsal root's database never enrolled the reviewer, so the command
# leaves <root> and <approved_recipe> for the root whose database did. Any
# other failure of the check exits 1 with its log tail.
require_review_lifetime() {
  local command
  [[ "$(setting '.agent_tree.review_harness // "codex_cli"')" == codex_cli ]] || return 0
  say "checking that the reviewer's access token outlasts the image build (log: $logs/review-credential.err)"
  "$freesided" probe-lineup -root "$root" -review-credential-only \
    >"$logs/review-credential.json" 2>"$logs/review-credential.err" && return 0
  tail -n 20 "$logs/review-credential.err" >&2
  grep -q 'under the lifetime floor' "$logs/review-credential.err" ||
    die "the reviewer's credential check failed before the image build; see $logs/review-credential.err"
  command="freesided renew-codex -db <root>/daemon/freeside.db"
  command+=" $(printf '%q ' -auth-identity "$(setting .agent_tree.review_auth_identity)" \
    -auth-store-root "$(setting .review.input_root)" -auth-store "$(setting .review.auth_snapshot)")"
  command+="-approved-recipe <approved_recipe>"
  emit_head
  say "the reviewer's access token must outlast the image build; renew it against the root whose database enrolled it"
  say "(<root> and <approved_recipe> are that root's, which may be an earlier rehearsal root;" \
    "docs/production-walkthrough.md, Recover Expired Reviewer Credentials), then rehearse again on a new root"
  printf 'approval=codex_renewal: %s\n' "$command"
  exit 3
}

approved_complete() {
  local approved="$root/daemon/onboard-approved.json"
  [[ -s "$approved" && "$(jq -r '.status // empty' "$approved" 2>/dev/null)" == complete ]]
}

# stop_for_approval: the review ran, but its approval hasn't; exit 3.
stop_for_approval() {
  emit_head
  say "no completed onboarding approval at $root/daemon/onboard-approved.json; run the approval command, which writes it"
  printf 'approval=%s\n' "$(state_get .approval_command)"
  exit 3
}

# pin_approved_image: pins the image and recipe of a completed approval the
# script hasn't pinned from yet. A re-onboarding's approval can name a new
# image while prelaunch still passes on the old one, so this runs whenever
# the approval changes, not only when prelaunch names the image missing.
# An approval that applied at a tip the base ref moved to after the review
# names that tip in image_request.commit_sha, which the state file records
# as the base the approval bound.
pin_approved_image() {
  local approved="$root/daemon/onboard-approved.json" source image recipe commit bound previous
  approved_complete || return 0
  source=$(git -C "$repo_root" hash-object -- "$approved")
  [[ "$source" != "$(state_get .image_source)" ]] || return 0
  image=$(jq -r '.project_image.image_ref // empty' "$approved")
  recipe=$(jq -r '.project_image.recipe_digest // empty' "$approved")
  [[ -n "$image" && -n "$recipe" ]] || die "$approved names no project_image"
  commit=$(jq -r '.image_request.commit_sha // empty' "$approved")
  bound=$(state_get .onboarded.base_sha)
  if [[ -n "$commit" && -n "$bound" && "$commit" != "$bound" ]]; then
    state_set onboarded "$(jq -c --arg b "$commit" '.onboarded + {base_sha: $b}' "$state")"
    say "the approval applied at $commit, the base ref's tip after the review at $bound"
  fi
  # Evidence the root stored under the recipe this replaces still names it,
  # and the deputy's store refuses evidence under a recipe it doesn't
  # approve, so the replaced recipe stays retained (#3556).
  previous=$(state_get .recipe)
  if [[ -n "$previous" && "$previous" != "$recipe" ]]; then
    state_set retained_recipes "$(jq -c --arg p "$previous" --arg r "$recipe" \
      '[(.retained_recipes // [])[], $p] | unique | map(select(. != $r))' "$state")"
    say "retained_recipes keeps $previous, so evidence stored under it still reads"
  fi
  state_set image "\"$image\""
  state_set recipe "\"$recipe\""
  state_set image_source "\"$source\""
  say "set images.agent to $image and approved_recipe to $recipe"
}

# take_onboarding_image: prelaunch names project_image or approved_recipe
# missing, after pin_approved_image already pinned any completed approval.
take_onboarding_image() {
  approved_complete || stop_for_approval
  die "settings already carry the approved image, but prelaunch still reports $missing: $(jq -r '.first_missing.evidence' "$root/daemon/prelaunch.json")"
}

# check_onboarding: prelaunch keeps passing a trust profile whose review
# configuration or base has since moved, so the script compares the review
# configuration digest and the template's repository.base_sha with what its
# onboarding review answered, and reviews again, once, when either moved.
# The base ref moving on its own asks for no review: the deputy follows the
# tip, and the approval stays the trust profile's. A review not yet approved
# stops for its approval rather than running again, with two exceptions:
# --replace-intent reviews again under a new intent, and an approval that
# ran but did not complete (its redirect left onboard-approved.json without
# a complete status) reviews again, because its digest may no longer match:
# an approval that promoted the installation before a failed build leaves
# it trusted, and the next review returns a new digest. A root with no
# record and no completed approval is a fresh one, which prelaunch's
# trust_profile step onboards. A root with no record but a completed
# approval was onboarded before the script recorded what a review bound, so
# there is nothing to compare: it reviews again, and that review records
# it. One recorded before the template's pin was kept reads the reviewed
# base, which was then that pin.
check_onboarding() {
  local bound_digest bound_base digest moved=false
  if [[ -z "$(state_get .onboarded)" ]]; then
    approved_complete || return 0
    say "the root's onboarding predates the record of what its review bound; reviewing again at $base_ref's tip"
    onboard_review
    approved_complete || stop_for_approval
    return 0
  fi
  if [[ "$replace_intent" == true ]]; then
    say "reviewing again under a new installation intent (--replace-intent)"
    moved=true
  elif [[ -e "$root/daemon/onboard-approved.json" ]] && ! approved_complete; then
    say "the approval command ran but did not complete; reviewing again"
    moved=true
  fi
  bound_digest=$(state_get .onboarded.review_configuration_digest)
  bound_base=$(state_get '.onboarded.template_base_sha // .onboarded.base_sha')
  digest=$(state_get .review_configuration_digest)
  if [[ "$digest" != "$bound_digest" ]]; then
    say "the review configuration moved from $bound_digest to $digest since the onboarding review; reviewing again"
    moved=true
  fi
  if [[ "$template_base" != "$bound_base" ]]; then
    say "repository.base_sha moved from ${bound_base:-none} to ${template_base:-none} in the template since the onboarding review; reviewing the base ref's tip"
    moved=true
  fi
  [[ "$moved" == false ]] || onboard_review
  approved_complete || stop_for_approval
}

# start_key: the inputs a deputy start adopts from, the rendered settings
# and the root's enrollments, as one digest. The settings part leaves out
# repository.base_sha, which no adoption input reads and which follows the
# base ref, so a moved tip alone starts no deputy; prelaunch reads the base
# from the settings itself. The enrollment part keeps only what adoption
# reads, leaving out generations, expiries, timestamps, pools, and model
# catalogs, which change without changing the adopted tree. Prints nothing
# when the enrollments can't be read, which forces a start.
start_key() {
  local settings_key enrollments db="$root/daemon/freeside.db"
  settings_key=$(jq -S 'del(.repository.base_sha)' "$settings" | git -C "$repo_root" hash-object --stdin)
  if [[ ! -f "$db" ]]; then
    enrollments=none
  elif ! enrollments=$("$freesided" auth list -db "$db" 2>"$logs/auth-list.err" | jq -cS '
    [.identities | sort_by(.id)[] | {id, enabled, enrollments: (.enrollments | sort_by(.id)
      | map({id, harness_client, route, auth_method, credential_mode}))}]'); then
    say "could not read the enrollments in $db (log: $logs/auth-list.err); starting the deputy"
    return 0
  fi
  printf '%s\n%s\n' "$settings_key" "$enrollments" | git -C "$repo_root" hash-object --stdin
}

# ------------------------------------------------------------- rehearsal
# A rehearsal builds the real project's image, then probes the real lineup
# on it, and stops there: nothing below this block runs on its root.
if [[ "$rehearse" == true ]]; then
  mkdir -p "$root/rehearsal"
  recipe_file="$root/rehearsal/verify.json"
  git -C "$repo_checkout" show "$base_tip:.freeside/verify.json" >"$recipe_file" 2>"$logs/verify-recipe.err" || {
    tail -n 20 "$logs/verify-recipe.err" >&2
    die "$base_ref's tip $base_tip in $repo_checkout has no readable .freeside/verify.json, which onboarding would refuse too"
  }
  # The input check and both reviewer stops come before the build, so none
  # spends the attempt the build costs. This render pins the placeholder
  # image, which none of them reads.
  render_settings
  # An older freesided would read the unknown verb as the daemon's own
  # command line, so a build without it is refused from its source instead.
  grep -qF 'case "check-submission":' "$src/daemon/cmd/freesided/main.go" ||
    die "the build at $build_sha has no freesided check-submission (#4004), so its rehearsal can't check the submit inputs; rehearse on a build that has it"
  say "checking the submit inputs in $root/inputs as submit would (log: $logs/check-submission.err)"
  check_rc=0
  "$freesided" check-submission -root "$root" -task "$root/inputs/task.md" \
    -policy "$root/inputs/policy.json" -publication "$root/inputs/publication.json" \
    -work-unit "$root/inputs/work-unit.json" >"$logs/check-submission.err" 2>&1 || check_rc=$?
  if [[ "$check_rc" -eq 1 ]]; then
    tail -n 20 "$logs/check-submission.err" >&2
    refuse "the template's submit inputs fail the check submit would make; correct the template or the machine file, then rehearse again on a new root"
  elif [[ "$check_rc" -ne 0 ]]; then
    tail -n 20 "$logs/check-submission.err" >&2
    die "check-submission did not run (status $check_rc); see $logs/check-submission.err"
  fi
  require_review_store
  require_review_lifetime
  # The catalog outlives this root, so it sits beside the roots, never in
  # one; each mkdir makes one level so both get mode 0700.
  for dir in "$roots_dir/.rehearsal-images" "$catalog"; do
    mkdir -m 0700 "$dir" 2>/dev/null || [[ -d "$dir" ]] || die "could not create the rehearsal image catalog $dir"
  done
  reuse_flags=(-reuse-if-admissible -source "$repo_checkout")
  if [[ "$rebuild_image" == true ]]; then
    reuse_flags=()
    say "building the project image at $base_tip and running its recipe proof (log: $logs/project-image.err)"
  else
    say "reusing an admissible project image from $catalog, or building one at $base_tip and running its recipe proof (log: $logs/project-image.err)"
  fi
  "$build_dir/freeside-project-image" -db "$catalog/freeside.db" -repository "$repo" \
    -repository-id "$(jq -r '.repository.repository_id // empty' "$work/sources.json")" -commit "$base_tip" \
    -recipe "$recipe_file" -local-registry-port "$rehearsal_port" ${builder_flags[@]+"${builder_flags[@]}"} \
    ${reuse_flags[@]+"${reuse_flags[@]}"} >"$logs/project-image.json" 2>"$logs/project-image.err" || {
    tail -n 20 "$logs/project-image.err" >&2
    say "if $repo is private, its image can't build without the App's token, and its recipe is proven at onboarding instead"
    die "the project image build or its recipe proof failed at $base_tip; see $logs/project-image.err"
  }
  image=$(jq -r '.image_ref // empty' "$logs/project-image.json")
  [[ -n "$image" ]] || die "freeside-project-image printed no image_ref; see $logs/project-image.json"
  image_source=built
  if [[ "$rebuild_image" == false ]]; then
    image_source=$(tail -n 1 "$logs/project-image.err")
    [[ "$image_source" =~ ^image_source=(reused|built)$ ]] ||
      die "freeside-project-image did not end with image_source=reused or image_source=built; see $logs/project-image.err"
    image_source=${image_source#image_source=}
  fi
  state_set image "\"$image\""
  state_set image_source "\"$image_source\""
  printf 'image=%s\n' "$image"
  printf 'image_source=%s\n' "$image_source"
  # images.agent is the built image; approved_recipe keeps the placeholder,
  # which probe-lineup doesn't read.
  render_settings
  say "probing the lineup on $image (one short call per launch; log: $logs/probe-lineup.err)"
  "$freesided" probe-lineup -root "$root" >"$logs/probe-lineup.json" 2>"$logs/probe-lineup.err" || {
    tail -n 20 "$logs/probe-lineup.err" >&2
    die "probe-lineup failed; see $logs/probe-lineup.err and, when it wrote one, $root/daemon/lineup-probe.json"
  }
  printf 'probe=%s\n' "$root/daemon/lineup-probe.json"
  printf 'rehearsal=passed\n'
  exit 0
fi

# Prelaunch compares agent_tree.commit only with the patch the last start
# wrote, and a new build's prompt packages, a changed machine file, or a new
# enrollment alter what adoption emits without changing that patch. So any
# change to the start's inputs since the last start that composed gets a
# start of its own, before prelaunch is trusted; the state file keeps the
# inputs' digest as that start left them, since the start itself records
# the settings' identities.
committed=false
rechecked=false
onboard_carried=false
for _ in 1 2 3 4 5 6 7 8; do
  pin_approved_image
  render_settings
  key=$(start_key)
  if [[ -z "$key" || "$key" != "$(state_get .composed_inputs)" ]]; then
    require_review_store
    setup_start
    if [[ "$start_result" == tree_mismatch ]]; then
      [[ "$committed" == false ]] || die "the deputy still reports a tree mismatch after the commit; see $logs/deputy-setup.err"
      commit_tree
      committed=true
      continue
    fi
    key=$(start_key)
    [[ -z "$key" ]] || state_set composed_inputs "\"$key\""
  fi
  check_onboarding
  if [[ "$onboard_carried" == true ]]; then
    # Pin and render the carried approval's image before prelaunch reads it.
    onboard_carried=false
    continue
  fi
  run_prelaunch
  case $missing in
  agent_tree)
    die "prelaunch still reports agent_tree after a start whose tree matched: $(jq -r '.first_missing.evidence' "$root/daemon/prelaunch.json")"
    ;;
  trust_profile)
    onboard_review
    onboard_carried=false
    ;;
  project_image | approved_recipe) take_onboarding_image ;;
  '')
    [[ "$passed" != true ]] || break
    if items=$(deputy_owned_items); then
      [[ "$rechecked" == false ]] || {
        prelaunch_failures
        die "one deputy start did not clear $items; see $logs/deputy-setup.err"
      }
      say "$items close on the next deputy start whose start-up checks pass; starting it once to recheck"
      setup_start
      [[ "$start_result" == composed ]] || die "the recheck start reported a tree mismatch; see $logs/deputy-setup.err"
      rechecked=true
      continue
    fi
    prelaunch_failures
    die "prelaunch failed with nothing left to onboard; see $root/daemon/prelaunch.json"
    ;;
  *) die "prelaunch reports an unknown first_missing \"$missing\"" ;;
  esac
done
[[ -z "$missing" && "$passed" == true ]] || die 'the root did not converge; see the steps above'

# Readiness passes a base no recorded image serves, since attempts hold on
# it, so a submit now would wait under image_upkeep_pending. The match is on
# the evidence prose of preflight's implementer_image selection
# (daemon/cmd/freesided/preflight.go), which prelaunch -no-live copies under
# the composition group; if that wording changes, this stop stops firing.
# It runs before routing, so a rerun pays for no lineup probe.
rendered_base=$(setting .repository.base_sha)
if jq -e --arg e "no recorded image serves base $rendered_base" \
  'any(.checks[]; .group == "composition" and .name == "implementer_image" and (.evidence | contains($e)))' \
  "$root/daemon/prelaunch.json" >/dev/null; then
  emit_head
  say "no recorded image serves $base_ref's tip $rendered_base yet, so a submit now would hold under image_upkeep_pending"
  say "image upkeep builds it in a running deputy: start $freesided deputy -root $root, wait for its image upkeep to record the tip's image, stop it, and rerun this command"
  say "if upkeep refuses the tip instead, as its gate may for a changed recipe, this stop stays until that change is approved and an image serves the tip"
  exit 1
fi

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

# --------------------------------------------------------- probe and check
say "probing the lineup (one short call per role; log: $logs/probe-lineup.err)"
"$freesided" probe-lineup -root "$root" >"$logs/probe-lineup.json" 2>"$logs/probe-lineup.err" || {
  tail -n 20 "$logs/probe-lineup.err" >&2
  die 'probe-lineup failed'
}
run_prelaunch
[[ "$passed" == true ]] || {
  prelaunch_failures
  die "the final prelaunch failed; see $root/daemon/prelaunch.json"
}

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
printf 'submit=%s\n' "$(printf '%q ' "$freesided" submit -db "$root/daemon/freeside.db" -require-composition \
  -project "$(setting .repository.project)" -task "$root/inputs/task.md" -policy "$root/inputs/policy.json" \
  -publication "$root/inputs/publication.json" -work-unit "$root/inputs/work-unit.json" | sed 's/ $//')"
say "ready: start the deputy with $freesided deputy -root $root, attach a client with the client= command, then run the submit= command, which waits for the deputy to finish starting"
