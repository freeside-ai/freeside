#!/usr/bin/env bash
# prod-onboard.sh — take the installed prod daemon from a fresh store to
# executing one project, by running one command until it says done.
#
# Usage: prod-onboard.sh --config FILE DIR
#
# DIR is an absolute directory this script owns: prod's settings.json, its
# seed root, its prompt packages, the onboarding review's output, logs, and
# the state file, DIR/prod-onboard.json. Prod reads the settings' paths for
# as long as it runs, so DIR must be durable: a relative path, or one under
# a temporary root (PROD_ONBOARD_TEMP_ROOTS, colon-separated, default
# $TMPDIR, /tmp, /private/tmp, /var/tmp, and /private/var/tmp), is refused.
# FILE is the machine's config (scripts/prod-onboard/config.example.json);
# the script never writes it. Issue #3711 is the contract; daemon/README.md
# (Run The Installed Daemon From Its Settings) is the procedure this
# automates and keeps the by-hand steps.
#
# It is resumable: each run reads the state file, does every step that
# remains, and stops at the first one only the operator can take, printing
# one approval= line with the command to run. It never runs a command that
# stops, starts, pauses, or resumes prod (docs/plan.md §10): it prints those.
# In order, each skipped once the state file records it:
#   1. Refuse a bad DIR, a config that sets a key or flag this script sets
#      or a writer class the installed daemon can't launch, a placeholder
#      image or recipe that isn't a digest, an agent-tree checkout that
#      isn't a repository holding the commit the run starts from (or, on a
#      resume, the recorded one), and a missing tool, before anything is
#      created.
#   2. Copy prompts/phase-1a from the commit the installed app was built
#      from (its Info.plist's FreesideBuildCommit; a -dirty or unknown
#      commit is refused unless prod_onboard.prompt_commit names one) into
#      DIR/prompts/<commit>, with `git archive` from this script's checkout.
#   3. Until the settings are imported, first check that the writer's
#      Claude credential volume (agent_tree.auth_volume, and
#      agent_tree.second_writer.auth_volume when set) holds a valid setup
#      token with `freesided auth check-volume`, exiting 1 when one is absent
#      or holds none. Then fetch repository.base_ref from
#      origin in repository.checkout and render DIR/settings.json, mode
#      0600: the config's settings plus the keys this script computes, every
#      computed path under DIR. images.agent and approved_recipe are the
#      config's placeholders until the onboarding approval names the real
#      ones; build.base_build_ref and build.dns are the config's, the same
#      values `onboard` gets. Settings that differ from the ones auth prepare
#      read (apart from the base tip, the tree commit, and the image and
#      recipe) clear its digest and the approval, so steps 6 and 7 run again.
#   4. While a step that needs prod stopped remains (auth prepare and the
#      onboarding review), stop with approval=FreesideMac daemon stop when a
#      daemon holds the database (`freesided drain -status` answers), or
#      when one of those steps refuses a held database.
#   5. A Codex reviewer with no store at review.auth_snapshot stops with the
#      login and `freesided enroll-codex` commands; only enrollment creates
#      that store.
#   6. Run `freesided auth prepare`. On a tree mismatch, commit its patch on
#      branch prod-onboard/<project> of the agent-tree checkout with a
#      scratch index, never touching a branch a worktree has checked out,
#      render again at the new commit, and run it again. Record the review
#      configuration digest it prints. It runs the container CLI from PATH,
#      with prod_onboard.container_bin's directory first when that is set.
#   7. Run `freesided onboard` at the base ref's tip with that digest (with
#      -resume after an installation stop). installation_pending and
#      review_required each stop with their approval; the approval command
#      writes DIR/onboard-approved.json. A review that carries an active
#      approval forward completes with no stop.
#   8. Pin the approval's image and recipe, render the final settings, and
#      run `freesided settings import` once.
#   9. `freesided settings set` each prod_onboard.instance_sections entry
#      (cordon and execution_host_launcher among them), then the project's
#      writer_class, warded, when the config names no class, then the
#      instance's execution and the project's enabled switches. A directory
#      onboarded before this script set writer_class gets it on its next
#      run. A class the config names is imported, or set once when the
#      directory was imported without it; cordoned_host_process needs
#      instance_sections.cordon.
#  10. Stop once with approval=FreesideMac daemon start --timeout 30 when
#      prod is stopped, or `freesided execution resume` when it runs driverless.
#  11. Every later run confirms: `freesided execution status` prints
#      "executes":true within PROD_ONBOARD_STATUS_WAIT_SECONDS (default 30;
#      the first answer after a restart can be stale), and `freesided inspect
#      health` lists no item that holds admission (or whose admission it
#      couldn't decide). Otherwise it prints each such item's id and
#      diagnostic code and exits 1.
#
# Stdout: one approval=<command> per stop, and next=<step> once prod
# executes. Progress goes to stderr; command output goes to DIR/logs.
#
# Exit codes: 0 when prod executes, 3 when it stopped for the operator, 2 on
# a usage error or refusal, 1 on any other failure.
#
# Bash 3.2 compatible (macOS /bin/bash). Needs jq, git, and tar; plutil only
# when the config names no prompt_commit.
set -Eeuo pipefail
# A failure no step names still exits 1, as the exit codes above promise.
trap 'exit 1' ERR

usage() {
  echo 'usage: prod-onboard.sh --config FILE DIR' >&2
  exit 2
}
say() { echo "prod-onboard: $*" >&2; }
refuse() {
  say "$*"
  exit 2
}
die() {
  say "$*"
  exit 1
}

config=''
dir=''
while [[ $# -gt 0 ]]; do
  case $1 in
  --config)
    [[ $# -ge 2 && -n "$2" ]] || usage
    config=$2
    shift
    ;;
  -*) usage ;;
  *)
    [[ -z "$dir" ]] || usage
    dir=$1
    ;;
  esac
  shift
done
[[ -n "$config" && -n "$dir" ]] || usage
status_wait=${PROD_ONBOARD_STATUS_WAIT_SECONDS:-30}
[[ "$status_wait" =~ ^[0-9]+$ ]] || refuse 'PROD_ONBOARD_STATUS_WAIT_SECONDS must be a number of seconds'

repo_root="$(cd -P "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
# shellcheck source=scripts/supervised-paths.sh
source "$repo_root/scripts/supervised-paths.sh"
for tool in jq git tar; do
  command -v "$tool" >/dev/null || refuse "$tool is required"
done

# ------------------------------------------------------------ the directory
clean_absolute() {
  [[ "$1" == /* && "$1" != */ && "$1" != *//* && "$1" != */./* && "$1" != */../* &&
    "$1" != */. && "$1" != */.. ]]
}
clean_absolute "$dir" || refuse "DIR \"$dir\" must be an absolute, clean path"
physical_dir=$(supervised_physical_path "$dir") || refuse "cannot resolve $dir"
temp_roots=${PROD_ONBOARD_TEMP_ROOTS-${TMPDIR:-}:/tmp:/private/tmp:/var/tmp:/private/var/tmp}
old_ifs=$IFS
IFS=:
for temp_root in $temp_roots; do
  IFS=$old_ifs
  [[ -n "$temp_root" ]] || continue
  temp_root=$(supervised_physical_path "${temp_root%/}") || continue
  case "$physical_dir/" in
  "${temp_root%/}"/*) refuse "DIR $dir is under the temporary root $temp_root; prod reads its settings' paths for as long as it runs, so name a durable directory" ;;
  esac
done
IFS=$old_ifs

# --------------------------------------------------------------- the config
[[ -f "$config" ]] || refuse "no config at $config (copy scripts/prod-onboard/config.example.json and fill it in)"
jq -e 'type == "object" and (.prod_onboard | type == "object") and (.settings | type == "object")' \
  "$config" >/dev/null 2>&1 || refuse "config $config must be a JSON object with prod_onboard and settings objects"
cval() { jq -r "$1 // empty" "$config"; }

# Settings keys the script computes; a config that sets one, or a key inside
# one, is refused. leaves lists every key path holding a non-object or an
# empty object; clash names each path in one list that equals, or sits
# above or below, a path in the other.
computed_paths='[["version"],["seed_root"],["prompts","prompt_package"],
  ["prompts","specification_prompt_package"],["prompts","remediation_prompt_package"],
  ["repository","base_sha"],["agent_tree","commit"],["images","agent"],["approved_recipe"],
  ["build","base_build_ref"],["build","dns"]]'
# shellcheck disable=SC2016 # jq's variables, not the shell's
jq_lib='def leaves: [paths(type != "object" or length == 0) | select(all(.[]; type == "string"))];
def prefix($a; $b): ($a | length) <= ($b | length) and $b[0:($a | length)] == $a;
def clash($ps; $qs): [$ps[] as $p | $qs[] as $q | select(prefix($p; $q) or prefix($q; $p)) | $p | join(".")] | unique;'
computed_clash=$(jq -r --argjson c "$computed_paths" "$jq_lib"'.settings | clash(leaves; $c) | join(", ")' "$config")
[[ -z "$computed_clash" ]] || refuse "the config's settings set keys this script computes: $computed_clash"
# The script passes these itself; -approve stays the operator's.
jq -e '(.prod_onboard.onboard_args // []) | type == "array" and all(type == "string") and
  all(. != "-db" and . != "-repository-id" and . != "-commit" and . != "-base-ref" and . != "-source" and
    . != "-review-config-digest" and . != "-approve" and . != "-resume" and . != "-replace-intent" and
    . != "-base-build-ref" and . != "-dns")' "$config" >/dev/null ||
  refuse 'prod_onboard.onboard_args must be an array of strings without a flag the script sets or -approve'
# The sections the script sets after the import. The script sets the
# execution switch itself, and a pause is the operator's. The retired
# cordoned_launches is refused here, because `settings set` would refuse it
# only after the import.
# Each value is an object, because `settings set -value null` clears a
# section rather than setting it.
jq -e '.prod_onboard.instance_sections | type == "object" and
  (keys | all(. == "image_builds" or . == "agent_base" or . == "cordon" or . == "execution_host_launcher")) and
  all(.[]; type == "object")' \
  "$config" >/dev/null ||
  refuse 'prod_onboard.instance_sections must be an object with only image_builds, agent_base, cordon, or execution_host_launcher, each an object; cordoned_launches is retired (set a count per host with freesided execution-host-count)'
# The settings file takes cordon and execution_host_launcher too, but a
# rendered key would neither reach a directory already imported nor leave
# its prepared fingerprint alone; a set after the import does both.
for key in cordon execution_host_launcher; do
  jq -e --arg k "$key" '.settings | has($k) | not' "$config" >/dev/null ||
    refuse "settings.$key is set: name it under prod_onboard.instance_sections.$key, which the script sets after the import"
done
# The installed daemon composes a cordon only from the stored cordon section
# (#3850), so a cordoned writer would wait at admission without it.
warded_class=fresh_vm_read_only_volume_handoff
cordoned_class=cordoned_host_process
jq -e --arg warded "$warded_class" --arg cordoned "$cordoned_class" '
  (.prod_onboard.instance_sections | has("cordon")) as $cordon |
  [.settings.repository | objects | select(has("writer_class")) | .writer_class] |
  all(. == "" or . == $warded or (. == $cordoned and $cordon))' "$config" >/dev/null ||
  refuse "settings.repository.writer_class must be unset or $warded_class, or $cordoned_class with prod_onboard.instance_sections.cordon set: the installed daemon composes a cordon only from that section"
# A class the config names reaches the store through the import, or one
# set after it (step 9).
config_class=$(jq -r '.settings.repository.writer_class // ""' "$config")
jq -e '(.prod_onboard.dns // []) | type == "array" and all(type == "string")' "$config" >/dev/null ||
  refuse 'prod_onboard.dns must be an array of strings'

app=$(cval .prod_onboard.app)
base_build_ref=$(cval .prod_onboard.base_build_ref)
container_bin=$(cval .prod_onboard.container_bin)
repo=$(cval .settings.repository.repo)
repository_id=$(cval .settings.repository.repository_id)
base_ref=$(cval .settings.repository.base_ref)
repo_checkout=$(cval .settings.repository.checkout)
project=$(cval .settings.repository.project)
tree_checkout=$(cval .settings.agent_tree.checkout)
freesided=$(cval .settings.prod.installed_daemon)
app_state_dir=$(cval .settings.prod.app_state_dir)
exporter=$(cval .settings.images.exporter)
auth_volume=$(cval .settings.agent_tree.auth_volume)
second_volume=$(cval .settings.agent_tree.second_writer.auth_volume)
[[ "$app" == /*.app ]] || refuse 'prod_onboard.app must be the absolute path of the installed Freeside.app'
[[ -n "$base_build_ref" ]] || refuse 'prod_onboard.base_build_ref is required (the local tag matching onboard -base-image)'
[[ -z "$container_bin" || ("$container_bin" == /* && "${container_bin##*/}" == container) ]] ||
  refuse 'prod_onboard.container_bin must be the absolute path of a file named container'
# The placeholders reach the rendered settings as they are, and the daemon
# refuses either unless it is a digest. The image pattern is
# domain.ImageRef.Validate's plus '<' and '>', which no OCI reference holds,
# so the example's <...> text is refused; its whitespace set is RE2's \s,
# not the wider [:space:]. The recipe's is contentaddr.Valid. Each is read
# with a sentinel, because command substitution would strip a trailing
# newline the daemon refuses. Patterns sit in variables, which bash 3.2
# needs for some regex quoting.
jq -e '.prod_onboard.placeholder | type == "object"' "$config" >/dev/null ||
  refuse 'prod_onboard.placeholder must be an object with image and recipe'
placeholder_image_pattern=$'^[^ \t\n\f\r@<>]+@sha256:[0-9a-f]{64}$'
placeholder_recipe_pattern='^sha256:[0-9a-f]{64}$'
placeholder_image=$(jq -j '.prod_onboard.placeholder.image // empty' "$config" && printf .)
placeholder_image=${placeholder_image%.}
placeholder_recipe=$(jq -j '.prod_onboard.placeholder.recipe // empty' "$config" && printf .)
placeholder_recipe=${placeholder_recipe%.}
[[ "$placeholder_image" =~ $placeholder_image_pattern ]] ||
  refuse 'prod_onboard.placeholder.image must be a digest-pinned image reference (name@sha256:<64 lowercase hex>), not the example'"'"'s <...> text'
[[ "$placeholder_recipe" =~ $placeholder_recipe_pattern ]] ||
  refuse 'prod_onboard.placeholder.recipe must be a recipe digest (sha256:<64 lowercase hex>), not the example'"'"'s <...> text'
[[ -n "$repo" && -n "$repository_id" && -n "$base_ref" ]] ||
  refuse 'settings.repository needs repo, repository_id, and base_ref'
[[ "$repo_checkout" == /* ]] || refuse 'settings.repository.checkout must be an absolute path'
[[ "$tree_checkout" == /* ]] || refuse 'settings.agent_tree.checkout must be an absolute path'
# The project names the agent-tree branch, so it must be a plain ref segment.
[[ "$project" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] ||
  refuse "settings.repository.project \"$project\" must be letters, digits, '.', '_', or '-'"
# The agent tree must hold the commit a run starts from, or on a resume the
# one already recorded, which the rendered settings and the running daemon
# read; nothing below would find out until after DIR and the prompts exist.
[[ -d "$tree_checkout" ]] ||
  refuse "settings.agent_tree.checkout $tree_checkout is not a directory (docs/production-walkthrough.md, Where The Agent Tree Lives)"
recorded_tree=''
if [[ -f "$dir/prod-onboard.json" ]]; then
  recorded_tree=$(jq -r '.tree_commit // empty' "$dir/prod-onboard.json")
fi
tree_start=''
if [[ -n "$recorded_tree" ]]; then
  git -C "$tree_checkout" cat-file -e "$recorded_tree^{commit}" 2>/dev/null ||
    refuse "the agent-tree checkout $tree_checkout (settings.agent_tree.checkout) does not hold the recorded tree commit $recorded_tree; restore that checkout (docs/production-walkthrough.md, Where The Agent Tree Lives)"
else
  # Start from the branch's last adopted tree, else the checkout's HEAD;
  # auth prepare says whether it matches.
  tree_start=$(git -C "$tree_checkout" rev-parse --verify --quiet "refs/heads/prod-onboard/$project^{commit}") ||
    tree_start=$(git -C "$tree_checkout" rev-parse --verify --quiet 'HEAD^{commit}') ||
    refuse "the agent-tree checkout $tree_checkout (settings.agent_tree.checkout) has no commit (docs/production-walkthrough.md, Where The Agent Tree Lives)"
fi
[[ "$app_state_dir" == /* ]] || refuse 'settings.prod.app_state_dir must be an absolute path'
[[ -x "$freesided" ]] || refuse "settings.prod.installed_daemon $freesided is not an executable file"
db="$app_state_dir/freeside.db"
freeside_mac="$app/Contents/MacOS/FreesideMac"
quote() { printf '%q' "$1"; }
mac_command() { printf '%s daemon %s' "$(quote "$freeside_mac")" "$*"; }

# ------------------------------------------------------- refuse and create
state="$dir/prod-onboard.json"
if [[ -f "$state" ]]; then
  say "resuming $dir"
elif [[ -e "$dir" && -n "$(ls -A "$dir" 2>/dev/null || echo unreadable)" ]]; then
  refuse "$dir holds files but no prod-onboard.json; name a new or empty directory"
else
  mkdir -p "$dir"
  chmod 0700 "$dir"
  jq -n '{version: "prod-onboard-v1"}' >"$state"
  say "created $dir"
fi
logs="$dir/logs"
mkdir -p "$logs" "$dir/seed" "$dir/prompts"
chmod 0700 "$logs" "$dir/seed" "$dir/prompts"

state_get() { jq -r "$1 // empty" "$state"; }
# state_set <key> <json value>
state_set() {
  jq --arg k "$1" --argjson v "$2" '.[$k] = $v' "$state" >"$state.tmp"
  mv "$state.tmp" "$state"
}

work=$(mktemp -d)
partial=''
# shellcheck disable=SC2329 # the EXIT trap runs it
cleanup() {
  rm -rf -- "$work"
  [[ -z "$partial" ]] || rm -rf -- "$partial"
}
trap cleanup EXIT

# ------------------------------------------------------- prompt packages
# Prod's prompt packages match the build that runs them, as an exit root's
# match its source checkout. The commit is fixed at the first run, so a
# daemon update mid-onboarding doesn't move them (refreshing them is upkeep).
prompt_commit=$(state_get .prompt_commit)
if [[ -z "$prompt_commit" ]]; then
  prompt_commit=$(cval .prod_onboard.prompt_commit)
  if [[ -z "$prompt_commit" ]]; then
    plist="$app/Contents/Info.plist"
    [[ -f "$plist" ]] || refuse "no Info.plist at $plist; name prod_onboard.prompt_commit in the config"
    command -v plutil >/dev/null || refuse 'plutil is required to read the app build commit; name prod_onboard.prompt_commit in the config'
    prompt_commit=$(plutil -extract FreesideBuildCommit raw -o - "$plist" 2>/dev/null) ||
      refuse "$plist names no FreesideBuildCommit; name prod_onboard.prompt_commit in the config"
  fi
  [[ "$prompt_commit" =~ ^[0-9a-f]{40}$ ]] ||
    refuse "the prompt commit \"$prompt_commit\" is not a clean full commit (a -dirty build has no commit to copy from); name prod_onboard.prompt_commit in the config"
  state_set prompt_commit "\"$prompt_commit\""
fi
prompts="$dir/prompts/$prompt_commit"
if [[ ! -d "$prompts" ]]; then
  git -C "$repo_root" cat-file -e "$prompt_commit^{commit}" 2>/dev/null ||
    refuse "the prompt commit $prompt_commit is not in $repo_root; fetch it first"
  partial=$(mktemp -d "$dir/prompts/.partial.XXXXXX")
  # tar can exit at the end-of-archive marker before git writes the last
  # padding; draining the rest keeps that from failing the pipe on SIGPIPE.
  git -C "$repo_root" archive "$prompt_commit:prompts/phase-1a" | { tar -x -C "$partial" && cat >/dev/null; } ||
    die "could not copy prompts/phase-1a at $prompt_commit from $repo_root"
  for package in implementer specifier remediator; do
    [[ -s "$partial/$package.md" ]] || die "prompts/phase-1a/$package.md is missing or empty at $prompt_commit"
  done
  mv "$partial" "$prompts"
  partial=''
  say "copied prompts/phase-1a at $prompt_commit to $prompts"
fi

# ---------------------------------------------------------------- helpers
settings="$dir/settings.json"
approved="$dir/onboard-approved.json"
setting() { jq -r "$1" "$settings"; }

# Step 1 resolved tree_start whenever the state file records no tree commit.
if [[ -z "$(state_get .tree_commit)" ]]; then
  state_set tree_commit "\"$tree_start\""
fi

# resolve_tip: fetches the base ref from origin into the repository checkout,
# which `onboard -source` reads, and prints its tip.
resolve_tip() {
  git -C "$repo_checkout" fetch --quiet --no-tags origin "$base_ref" 2>"$work/fetch-base.err" || {
    tail -n 20 "$work/fetch-base.err" >&2
    die "could not fetch $base_ref from origin in $repo_checkout"
  }
  git -C "$repo_checkout" rev-parse --verify --quiet 'FETCH_HEAD^{commit}' ||
    die "fetching $base_ref in $repo_checkout gave no commit"
}

render_settings() {
  jq -n --slurpfile c "$config" --slurpfile s "$state" --arg dir "$dir" --arg prompts "$prompts" \
    --arg base "$base_tip" '
    $c[0].settings * {
      version: "freeside-deputy-settings-v1",
      seed_root: ($dir + "/seed"),
      prompts: {
        prompt_package: ($prompts + "/implementer.md"),
        specification_prompt_package: ($prompts + "/specifier.md"),
        remediation_prompt_package: ($prompts + "/remediator.md")
      },
      repository: {base_sha: $base},
      agent_tree: {commit: $s[0].tree_commit},
      images: {agent: ($s[0].image // $c[0].prod_onboard.placeholder.image)},
      approved_recipe: ($s[0].recipe // $c[0].prod_onboard.placeholder.recipe),
      build: {base_build_ref: $c[0].prod_onboard.base_build_ref, dns: ($c[0].prod_onboard.dns // [])}
    }' >"$settings.tmp"
  chmod 0600 "$settings.tmp"
  mv "$settings.tmp" "$settings"
}

# daemon_running: whether a daemon holds the database. drain -status answers
# from a serving daemon and refuses with "no daemon is running" when the lock
# is free; any other refusal, such as a daemon still starting, counts as
# running.
daemon_running() {
  "$freesided" drain -db "$db" -status >/dev/null 2>"$work/drain.err" && return 0
  ! grep -q -F 'no daemon is running' "$work/drain.err"
}

stop_for_daemon() {
  say "a daemon holds $db, and the next steps need prod stopped; stop it, then rerun this command"
  printf 'approval=%s\n' "$(mac_command stop)"
  exit 3
}

# run_stopped <out> <log> <command...>: runs a command that needs prod
# stopped, its stdout to out and stderr to log; a refusal of a held database
# is the stop, whose approval line goes to this script's stdout.
run_stopped() {
  local out=$1 log=$2
  shift 2
  "$@" >"$out" 2>"$log" && return 0
  ! grep -q -F '.daemon.lock is held' "$log" || stop_for_daemon
  tail -n 20 "$log" >&2
  return 1
}

# require_review_store: as exit-root.sh's. Only enroll-codex creates a Codex
# reviewer's store, from a login in a separate CODEX_HOME, because a raw
# login placed at review.auth_snapshot would be spent by the first refresh.
require_review_store() {
  local snapshot input_root login command
  [[ "$(setting '.agent_tree.review_harness // "codex_cli"')" == codex_cli ]] || return 0
  snapshot=$(setting .review.auth_snapshot)
  [[ ! -e "$snapshot" ]] || return 0
  input_root=$(setting .review.input_root)
  login="$dir/codex-login"
  command="$(printf '%q ' install -d -m 700 "$login" "$input_root")&& CODEX_HOME=$(quote "$login") codex login"
  command+=" && $(printf '%q ' chmod 600 "$login/auth.json")&& $(printf '%q ' "$freesided" enroll-codex \
    -db "$db" -project "$project" -auth-identity "$(setting .agent_tree.review_auth_identity)" \
    -input-root "$login" -input-file "$login/auth.json" -auth-store-root "$input_root" -auth-store "$snapshot")"
  command+="&& $(printf '%q ' rm -rf "$login")"
  say "prod has no reviewer store at $snapshot; enroll the reviewer with prod stopped, then rerun this command"
  say "never put a raw codex login at $snapshot (docs/production-walkthrough.md, Enroll The Reviewer Before The First Start)"
  printf 'approval=codex_enrollment: %s\n' "${command% }"
  exit 3
}

# check_volume <label> <volume>: refuses a writer credential volume that is
# absent or holds no valid Claude setup token, before auth prepare, whose
# adoption reuses an enrollment without looking at its volume. The command
# reads the token and prints only the volume's name; auth add, not this
# script, creates a volume.
check_volume() {
  local args=(auth check-volume -exporter-image "$exporter" -auth-volume "$2")
  [[ -z "$container_bin" ]] || args+=(-container-bin "$container_bin")
  "$freesided" "${args[@]}" >"$logs/auth-check-volume-$1.json" 2>"$logs/auth-check-volume-$1.err" || {
    tail -n 20 "$logs/auth-check-volume-$1.err" >&2
    die "auth check-volume refused the $1 credential volume $2: it is absent, holds no valid setup token, or could not be read (the error above says which; daemon/README.md, Enroll An Agent Credential); fix it, then rerun this command"
  }
}

# commit_tree: commits auth prepare's patch on prod-onboard/<project> with a
# scratch index, so the checkout's HEAD, index, and working tree never change.
commit_tree() {
  local patch=$1 ref="refs/heads/prod-onboard/$project" old base index tree commit
  [[ -s "$patch" ]] || die "auth prepare wrote no tree patch at $patch"
  # Moving a branch some worktree has checked out would change its files
  # under it, so that is the operator's to resolve.
  [[ -z "$(git -C "$tree_checkout" for-each-ref --format='%(worktreepath)' "$ref")" ]] ||
    refuse "prod-onboard/$project is checked out in a worktree of $tree_checkout; switch that worktree off it and rerun"
  old=$(git -C "$tree_checkout" rev-parse --verify --quiet "$ref" || true)
  base=${old:-$(state_get .tree_commit)}
  index="$work/tree-index"
  rm -f "$index"
  GIT_INDEX_FILE=$index git -C "$tree_checkout" read-tree "$base"
  # -f skips git rm's check against the checkout's HEAD and working tree;
  # with --cached it still touches only the scratch index.
  GIT_INDEX_FILE=$index git -C "$tree_checkout" rm --cached -f -r -q --ignore-unmatch -- \
    policy/fragments policy/lineup policy/agents.lock
  GIT_INDEX_FILE=$index git -C "$tree_checkout" apply --cached "$patch"
  tree=$(GIT_INDEX_FILE=$index git -C "$tree_checkout" write-tree)
  commit=$(git -C "$tree_checkout" commit-tree "$tree" -p "$base" \
    -m "Adopt prod's agent tree for $project" -m "Emitted by freesided auth prepare for $dir.")
  # An empty old value means the ref must not exist yet, in either hash.
  git -C "$tree_checkout" update-ref -m "prod-onboard: adopt the $project tree" "$ref" "$commit" "$old"
  say "committed $patch as $commit on prod-onboard/$project in $tree_checkout"
  state_set tree_commit "\"$commit\""
}

# prepared_fingerprint: the rendered settings less the keys that move after
# auth prepare without moving its digest: the base tip, the tree commit
# prepare itself writes, and the approval's image and recipe.
prepared_fingerprint() {
  jq -S 'del(.repository.base_sha, .agent_tree.commit, .images.agent, .approved_recipe)' "$settings" |
    git hash-object --stdin
}

# prepare: auth prepare until the tree matches, then record its digest and
# the settings it was computed for. auth prepare runs the container CLI from
# PATH, so a configured one goes first there.
prepare() {
  local out="$dir/prepare" result="$dir/prepare/result.json" attempt matches path=$PATH
  [[ -z "$container_bin" ]] || path="${container_bin%/*}:$PATH"
  for attempt in 1 2; do
    mkdir -p "$out"
    chmod 0700 "$out"
    say "running auth prepare (log: $logs/auth-prepare.err)"
    run_stopped "$result" "$logs/auth-prepare.err" \
      env PATH="$path" "$freesided" auth prepare -db "$db" -settings "$settings" -out "$out" ||
      die "auth prepare failed; see $logs/auth-prepare.err"
    matches=$(jq -r '.agent_tree_matches' "$result")
    if [[ "$matches" == true ]]; then
      state_set review_configuration_digest "$(jq -c '.review_configuration_digest' "$result")"
      [[ -n "$(state_get .review_configuration_digest)" ]] || die "auth prepare matched but printed no digest; see $result"
      state_set prepared_settings "\"$(prepared_fingerprint)\""
      say "the agent tree matches; review configuration digest $(state_get .review_configuration_digest)"
      return 0
    fi
    [[ "$attempt" == 1 ]] || die "the tree auth prepare emitted still differs from the committed one; see $result"
    commit_tree "$(jq -r '.patch' "$result")"
    render_settings
  done
}

approved_complete() {
  [[ -s "$approved" && "$(jq -r '.status // empty' "$approved" 2>/dev/null)" == complete ]]
}

stop_for_approval() {
  say "no completed onboarding approval at $approved; read $dir/onboard-review.json, then run the approval command, which writes it"
  printf 'approval=%s\n' "$(state_get .approval_command)"
  exit 3
}

# onboard_review: the one-time review, never -approve, at the base ref's tip
# fetched just before it, since `freesided onboard` refuses any other
# -commit. Stops with exit 3 unless the review carried an active approval
# forward.
onboard_review() {
  local tip args=() arg status review="$dir/onboard-review.json" command dns
  tip=$(resolve_tip) || exit 1
  base_tip=$tip
  args=(onboard "$repo" -db "$db" -repository-id "$repository_id" -commit "$tip" -base-ref "$base_ref"
    -source "$repo_checkout" -review-config-digest "$(state_get .review_configuration_digest)"
    -base-build-ref "$base_build_ref")
  while IFS= read -r dns; do args+=(-dns "$dns"); done < <(jq -r '(.prod_onboard.dns // [])[]' "$config")
  while IFS= read -r arg; do args+=("$arg"); done < <(jq -r '(.prod_onboard.onboard_args // [])[]' "$config")
  [[ "$(state_get .onboard_resume)" != true ]] || args+=(-resume)
  say "running the onboarding review at $tip (log: $logs/onboard-review.err)"
  run_stopped "$review" "$logs/onboard-review.err" "$freesided" "${args[@]}" ||
    die 'the onboarding review failed; a rerun reviews the tip again'
  # An approval output from an earlier review binds that review; keep it
  # out of the way of the step that reads the new one.
  [[ ! -e "$approved" ]] || mv "$approved" "$dir/onboard-approved.superseded-$(date +%s).json"
  status=$(jq -r '.status // empty' "$review")
  case $status in
  installation_pending)
    state_set onboard_resume true
    state_set approval_command null
    printf 'approval=complete the GitHub App installation for %s at %s, then rerun this command\n' \
      "$repo" "$(jq -r '.installation_url' "$review")"
    exit 3
    ;;
  review_required)
    # The approval fetches the base ref first: if the tip moved since this
    # review, `freesided onboard` applies the approval there when nothing it
    # covers changed.
    command="$(printf '%q ' git -C "$repo_checkout" fetch --quiet --no-tags origin "$base_ref")&& "
    command+="$(printf '%q ' "$freesided" "${args[@]}" -approve "$(jq -r '.approval_digest' "$review")")> $(quote "$approved")"
    state_set approval_command "$(jq -n --arg c "$command" '$c')"
    stop_for_approval
    ;;
  complete)
    cp "$review" "$approved"
    say "the onboarding review carried the active approval forward; no approval needed"
    ;;
  *) die "the onboarding review returned status \"$status\"; see $review" ;;
  esac
}

# pin_approved_image: the approval's image and recipe go into the settings.
pin_approved_image() {
  local image recipe
  image=$(jq -r '.project_image.image_ref // empty' "$approved")
  recipe=$(jq -r '.project_image.recipe_digest // empty' "$approved")
  [[ -n "$image" && -n "$recipe" ]] || die "$approved names no project_image"
  state_set image "\"$image\""
  state_set recipe "\"$recipe\""
}

# settings_set <log name> <args...>: one settings set, logged.
settings_set() {
  local name=$1
  shift
  "$freesided" settings set -db "$db" "$@" >"$logs/settings-set-$name.json" 2>"$logs/settings-set-$name.err" || {
    tail -n 20 "$logs/settings-set-$name.err" >&2
    die "settings set $name failed; see $logs/settings-set-$name.err"
  }
}

start_approval() {
  if daemon_running; then
    say "prod runs driverless on the old records; restart it on the new ones, then rerun this command"
    printf 'approval=%s execution resume -db %s\n' "$(quote "$freesided")" "$(quote "$db")"
  else
    say "prod is stopped; start it, then rerun this command to confirm it executes"
    printf 'approval=%s\n' "$(mac_command start --timeout 30)"
  fi
  exit 3
}

# confirm: prod executes and no system_health item holds admission. An item
# whose admission the read couldn't decide counts as holding, as does a read
# whose admission gate failed.
confirm() {
  local deadline executes='' blocking line read_error
  daemon_running || start_approval
  deadline=$((SECONDS + status_wait))
  while :; do
    "$freesided" execution status -db "$db" >"$logs/execution-status.json" 2>"$logs/execution-status.err" ||
      die "execution status failed; see $logs/execution-status.err"
    executes=$(jq -r '.executes' "$logs/execution-status.json")
    [[ "$executes" != true && $SECONDS -lt $deadline ]] || break
    sleep 2
  done
  "$freesided" inspect health -db "$db" >"$logs/health.json" 2>"$logs/health.err" ||
    die "inspect health failed; see $logs/health.err"
  blocking=$(jq -r '.items[] | select(.admission == "holds" or .admission == null) |
    "\(.id): \(.health_diagnostic.code // "no diagnostic")\(if .admission == null then " (admission unknown)" else "" end)"' \
    "$logs/health.json")
  read_error=$(jq -r '.admission_error // empty | tojson' "$logs/health.json")
  if [[ "$executes" == true && -z "$blocking" && -z "$read_error" ]]; then
    say "prod executes $project"
    printf 'next=submit work: a paired client'"'"'s submit_task, or %s submit -db %s (daemon/README.md, Run The Installed Daemon From Its Settings)\n' \
      "$(quote "$freesided")" "$(quote "$db")"
    exit 0
  fi
  say "prod reports \"executes\":$executes; see $logs/execution-status.json"
  if [[ -n "$blocking" ]]; then
    say 'blocking system_health items (id: diagnostic code):'
    while IFS= read -r line; do say "  $line"; done <<<"$blocking"
  fi
  [[ -z "$read_error" ]] || say "inspect health could not read the admission gate: $read_error"
  die "prod does not execute $project; fix each card's condition (daemon/README.md, Run The Installed Daemon From Its Settings), then run freesided execution resume and rerun this command"
}

# ------------------------------------------------------------- the steps
if [[ "$(state_get .imported)" != true ]]; then
  check_volume writer "$auth_volume"
  [[ -z "$second_volume" ]] || check_volume second-writer "$second_volume"
  base_tip=$(resolve_tip) || exit 1
  render_settings
  # A digest binds the settings auth prepare read, so settings the config
  # changed since then are prepared and reviewed again: importing them under
  # the old approval would leave prod refusing its start.
  if [[ -n "$(state_get .review_configuration_digest)" && "$(state_get .prepared_settings)" != "$(prepared_fingerprint)" ]]; then
    say "the config's settings changed since auth prepare; preparing and reviewing them again"
    state_set review_configuration_digest null
    state_set approval_command null
    [[ ! -e "$approved" ]] || mv "$approved" "$dir/onboard-approved.superseded-$(date +%s).json"
  fi
  if [[ -z "$(state_get .review_configuration_digest)" ]] || ! approved_complete; then
    ! daemon_running || stop_for_daemon
  fi
  if [[ -z "$(state_get .review_configuration_digest)" ]]; then
    require_review_store
    prepare
  fi
  if ! approved_complete; then
    # A printed approval that hasn't run stops again; one that ran without
    # completing reviews again.
    [[ -z "$(state_get .approval_command)" || -e "$approved" ]] || stop_for_approval
    onboard_review
  fi
  pin_approved_image
  render_settings
  say "importing $settings (log: $logs/settings-import.json)"
  import_args=(settings import -db "$db" -settings "$settings")
  [[ -z "$container_bin" ]] || import_args+=(-container-bin "$container_bin")
  "$freesided" "${import_args[@]}" >"$logs/settings-import.json" 2>"$logs/settings-import.err" || {
    tail -n 20 "$logs/settings-import.err" >&2
    die "settings import failed; see $logs/settings-import.err"
  }
  state_set imported true
  state_set config_class "$(jq -n --arg c "$config_class" '$c')"
fi

while IFS= read -r section; do
  [[ "$(jq -r --arg s "$section" '.sections[$s] // empty' "$state")" != true ]] || continue
  settings_set "$section" -section "$section" -value "$(jq -c --arg s "$section" '.prod_onboard.instance_sections[$s]' "$config")"
  state_set sections "$(jq -c --arg s "$section" '(.sections // {}) + {($s): true}' "$state")"
done < <(jq -r '.prod_onboard.instance_sections | keys[]' "$config")
# When the config names no class, the project's class would be the cordoned
# default, which the installed daemon launches only with a cordon section.
# The script sets warded instead. This is a set rather than a rendered
# settings key so it reaches a directory already imported and moves no
# prepared fingerprint, and it runs once so an operator's later change
# stands. A class the config names was imported; one the import didn't
# carry, because the directory was imported before the config named it or
# named another, is set once, so an operator's later set stands until the
# config names another class.
if [[ -z "$config_class" && "$(state_get .writer_class)" != true ]]; then
  settings_set writer_class -project "$project" -section writer_class -value "\"$warded_class\""
  state_set writer_class true
fi
if [[ -n "$config_class" && "$(state_get .config_class)" != "$config_class" ]]; then
  settings_set writer_class -project "$project" -section writer_class -value "\"$config_class\""
  state_set config_class "$(jq -n --arg c "$config_class" '$c')"
fi
if [[ "$(state_get .switches)" != true ]]; then
  settings_set execution -section execution -value '{"enabled":true}'
  settings_set enabled -project "$project" -section enabled -value '{"enabled":true}'
  state_set switches true
fi

if [[ "$(state_get .start_requested)" != true ]]; then
  state_set start_requested true
  start_approval
fi
confirm
