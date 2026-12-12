#!/usr/bin/env bash
# test-prod-onboard.sh — regression suite for prod-onboard.sh.
#
# Builds a synthetic repository under a temp directory holding
# prod-onboard.sh, the helper it sources, and a commit with
# prompts/phase-1a, which a stand-in `plutil` names as the installed app's
# build commit. A fake installed freesided, whose subcommands agree with
# each other, stands in for prod: `drain -status` answers while a case marks
# prod running; `auth check-volume` refuses the volume a case marks empty;
# `auth prepare` refuses a held database, emits a tree patch
# derived from the settings' project, and prints a digest once
# agent_tree.commit holds that tree; `onboard` refuses a -commit that isn't
# the fetched tip of the repository checkout's origin, stops at an
# installation intent or a review, and completes on -approve or when a case
# carries the approval forward; `settings import` refuses a second import;
# `execution status` and `inspect health` print what the case sets. Every
# call is logged, and the stand-in FreesideMac only logs, so a case can
# assert the script never stops, starts, pauses, or resumes prod. No real
# daemon, credential, or network is used.
#
# The cases cover a fresh store taken to executing across its stops (the
# tree commit on its own branch, the review approval, the start, the
# confirmation), a rerun of a finished onboarding changing nothing, the stop
# for a running daemon, a held-database refusal read as that stop, the
# reviewer-enrollment stop, the installation-intent stop and its resume, a
# review that carries the approval forward, the writer credential volumes
# checked before auth prepare and an empty one stopping it, the execution
# mode set on a directory onboarded before the script set it, the resume
# approval for a
# driverless prod, the failure that names each blocking card, a resume
# refused because the agent tree no longer holds its recorded commit, and
# the refusals that create nothing.
#
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

# The script under test commits the adopted tree with the operator's own
# identity, so pin one rather than rely on the runner's git config.
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
TMP=$(cd -P "$TMP" && pwd -P)

pass=0
fail=0
CASE=''
CASE_DIR=''
OUT=''
STDOUT=''
RC=0
case_n=0

report_failure() {
  fail=$((fail + 1))
  echo "FAIL [$CASE]: $*"
  printf '%s\n' "$OUT" | sed 's/^/    | /'
}

ok() { pass=$((pass + 1)); }

assert_rc() {
  if [ "$RC" -eq "$1" ]; then ok; else report_failure "expected rc=$1, got rc=$RC"; fi
}

assert_contains() {
  case "$OUT" in
  *"$1"*) ok ;;
  *) report_failure "output does not contain: $1" ;;
  esac
}

assert_not_contains() {
  case "$OUT" in
  *"$1"*) report_failure "output contains: $1" ;;
  *) ok ;;
  esac
}

assert_eq() { # <actual> <expected> <what>
  if [[ "$1" == "$2" ]]; then ok; else report_failure "$3: expected '$2', got '$1'"; fi
}

assert_not_exists() {
  if [ -e "$1" ]; then report_failure "unexpected path exists: $1"; else ok; fi
}

# calls <pattern>: how many logged freesided calls match the pattern.
calls() {
  [[ -e "$FAKE/calls.log" ]] || { echo 0; return; }
  grep -c -E -- "$1" "$FAKE/calls.log" || true
}

# first_call <pattern>: the line of the first logged call matching the pattern.
first_call() {
  grep -n -E -- "$1" "$FAKE/calls.log" | sed -n '1s/:.*//p' || true
}

# ------------------------------------------------------------ the repository
REPO=$TMP/repo
mkdir -p "$REPO/scripts" "$REPO/prompts/phase-1a"
cp "$SCRIPT_DIR/prod-onboard.sh" "$SCRIPT_DIR/supervised-paths.sh" "$REPO/scripts/"
for package in implementer specifier remediator; do
  echo "# $package prompt" >"$REPO/prompts/phase-1a/$package.md"
done
git_quiet() { git "$@" >/dev/null; }
git_quiet -C "$REPO" init -q
git_quiet -C "$REPO" add .
git_quiet -C "$REPO" commit -q -m fixture
BUILD_COMMIT=$(git -C "$REPO" rev-parse HEAD)
# A commit with no prompts, so copying them fails inside git.
PROMPTLESS_COMMIT=$(git -C "$REPO" commit-tree "$(git -C "$REPO" hash-object -t tree -w /dev/null)" -m empty)
export BUILD_COMMIT

# ---------------------------------------------------------------- stand-ins
STUB_BIN=$TMP/bin
mkdir -p "$STUB_BIN"
cat >"$STUB_BIN/plutil" <<'PLUTIL_STUB'
#!/usr/bin/env bash
[[ "$1 $2 $3" == '-extract FreesideBuildCommit raw' ]] || exit 1
printf '%s\n' "${FAKE_PLIST_COMMIT:-$BUILD_COMMIT}"
PLUTIL_STUB
chmod +x "$STUB_BIN/plutil"

FAKE_IMAGE="registry.test/project@sha256:$(printf 'b%.0s' $(seq 1 64))"
FAKE_RECIPE="sha256:$(printf 'c%.0s' $(seq 1 64))"
REVIEW_DIGEST="sha256:$(printf 'd%.0s' $(seq 1 64))"
APPROVAL_DIGEST="sha256:$(printf 'a%.0s' $(seq 1 64))"
export FAKE_IMAGE FAKE_RECIPE REVIEW_DIGEST APPROVAL_DIGEST

# The fake freesided reads its case's state from $FAKE.
FAKE_FREESIDED=$TMP/freesided
cat >"$FAKE_FREESIDED" <<'FREESIDED_STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"${FAKE:?}/calls.log"
flag() { # flag <name> <args...>: the value after -name
  local name=$1
  shift
  while [[ $# -gt 0 ]]; do
    [[ "$1" != "$name" ]] || { printf '%s\n' "$2"; return 0; }
    shift
  done
  return 1
}
held() {
  if [[ -e "$FAKE/running" || -e "$FAKE/locked" ]]; then
    echo "freesided: $1: stop the daemon first ($(flag -db "$@").daemon.lock is held)" >&2
    exit 1
  fi
}
case "$1 ${2:-}" in
'drain -db')
  [[ ! -e "$FAKE/running" ]] || { echo '{"draining":false}'; exit 0; }
  echo "freesided: no daemon is running on $3" >&2
  exit 1
  ;;
'auth check-volume')
  volume=$(flag -auth-volume "$@")
  if [[ "$volume" == "$(cat "$FAKE/empty-volume" 2>/dev/null)" ]]; then
    echo "freesided auth: credential volume \"$volume\" is absent or holds no token file; freesided auth add stores the token" >&2
    exit 1
  fi
  jq -nc --arg v "$volume" '{volume: $v, ok: true}'
  ;;
'auth prepare')
  held 'auth prepare' "$@"
  [[ ! -e "$FAKE/require-container" ]] || command -v container >/dev/null ||
    { echo 'exporter_image failed: no container on PATH' >&2; exit 1; }
  settings=$(flag -settings "$@")
  out=$(flag -out "$@")
  [[ "$(stat -c %a "$settings" 2>/dev/null || stat -f %Lp "$settings")" == 600 ]] ||
    { echo 'settings must be mode 0600' >&2; exit 1; }
  project=$(jq -r .repository.project "$settings")
  checkout=$(jq -r .agent_tree.checkout "$settings")
  commit=$(jq -r .agent_tree.commit "$settings")
  {
    echo 'diff --git a/policy/lineup/fixture.json b/policy/lineup/fixture.json'
    echo 'new file mode 100644'
    echo '--- /dev/null'
    echo '+++ b/policy/lineup/fixture.json'
    echo '@@ -0,0 +1 @@'
    printf '+{"project":"%s"}\n' "$project"
  } >"$out/agent-tree.patch"
  matches=false
  [[ "$(git -C "$checkout" cat-file -p "$commit:policy/lineup/fixture.json" 2>/dev/null)" != \
    "{\"project\":\"$project\"}" ]] || matches=true
  [[ ! -e "$FAKE/garbled" ]] || { echo 'not json'; exit 0; }
  jq -n --arg out "$out" --argjson m "$matches" --arg d "$REVIEW_DIGEST" '{recorded_identities: ["claude-1"],
    agent_tree_matches: $m, patch: ($out + "/agent-tree.patch"), adopt_report: ($out + "/auth-adopt.json"),
    adopt_log: ($out + "/auth-adopt.log")} + (if $m then {review_configuration_digest: $d} else {} end)'
  ;;
onboard*)
  held onboard "$@"
  source=$(flag -source "$@")
  [[ "$(flag -commit "$@")" == "$(git -C "$source" rev-parse FETCH_HEAD)" ]] ||
    { echo 'onboard: -commit is not the fetched tip of the base ref' >&2; exit 1; }
  [[ "$(flag -review-config-digest "$@")" == "$REVIEW_DIGEST" ]] || { echo 'onboard: wrong digest' >&2; exit 1; }
  complete() { jq -n --arg i "$FAKE_IMAGE" --arg r "$FAKE_RECIPE" '{status: "complete",
    project_image: {image_ref: $i, recipe_digest: $r}}'; }
  if flag -approve "$@" >/dev/null; then
    [[ "$(flag -approve "$@")" == "$APPROVAL_DIGEST" ]] || { echo 'onboard: stale approval' >&2; exit 1; }
    complete
  elif [[ -e "$FAKE/installation" ]]; then
    rm "$FAKE/installation"
    echo '{"status":"installation_pending","installation_url":"https://github.test/apps/install"}'
  elif [[ -e "$FAKE/forward" ]]; then
    complete
  else
    jq -n --arg d "$APPROVAL_DIGEST" '{status: "review_required", approval_digest: $d}'
  fi
  ;;
'settings import')
  [[ ! -e "$FAKE/imported" ]] || { echo 'settings import: the store already has revisions' >&2; exit 1; }
  cp "$(flag -settings "$@")" "$FAKE/imported"
  echo '{}'
  ;;
'settings set')
  if [[ -e "$FAKE/fail-set" ]]; then
    rm "$FAKE/fail-set"
    echo 'settings set: fixture failure' >&2
    exit 1
  fi
  echo '{}'
  ;;
'execution status') jq -n --argjson e "$(cat "$FAKE/executes" 2>/dev/null || echo false)" '{executes: $e}' ;;
'inspect health') cat "$FAKE/health" 2>/dev/null || echo '{"items":[]}' ;;
*)
  echo "fake freesided: unexpected call: $*" >&2
  exit 1
  ;;
esac
FREESIDED_STUB
chmod +x "$FAKE_FREESIDED"

# ------------------------------------------------------------------ a case
# begin_case <name>: a fresh fake prod, app, repository checkout, agent-tree
# checkout, and config built from the example, so the example's shape is the
# one every case runs on.
begin_case() {
  CASE=$1
  case_n=$((case_n + 1))
  CASE_DIR=$TMP/case-$case_n
  FAKE=$CASE_DIR/fake
  APP=$CASE_DIR/Freeside.app
  DIR=$CASE_DIR/onboard
  CONFIG=$CASE_DIR/config.json
  mkdir -p "$FAKE" "$APP/Contents/MacOS" "$CASE_DIR/state" "$CASE_DIR/review-input"
  export FAKE
  touch "$APP/Contents/Info.plist"
  printf '#!/usr/bin/env bash\nprintf "%%s\\n" "$*" >>%q\n' "$FAKE/freeside-mac.log" >"$APP/Contents/MacOS/FreesideMac"
  chmod +x "$APP/Contents/MacOS/FreesideMac"
  echo '{}' >"$CASE_DIR/review-input/auth.json"
  git_quiet init -q --bare -b main "$CASE_DIR/upstream.git"
  git_quiet clone -q "$CASE_DIR/upstream.git" "$CASE_DIR/checkout" 2>/dev/null
  git_quiet -C "$CASE_DIR/checkout" commit -q --allow-empty -m base
  git_quiet -C "$CASE_DIR/checkout" push -q origin HEAD:main
  git_quiet init -q "$CASE_DIR/agent-tree"
  git_quiet -C "$CASE_DIR/agent-tree" commit -q --allow-empty -m 'agent tree'
  TREE_HEAD=$(git -C "$CASE_DIR/agent-tree" rev-parse HEAD)
  jq --arg c "$CASE_DIR" --arg app "$APP" --arg d "$FAKE_FREESIDED" '
    .prod_onboard.app = $app |
    .prod_onboard.placeholder = {image: "registry.test/placeholder@sha256:\("e" * 64)", recipe: "sha256:\("f" * 64)"} |
    .prod_onboard.base_build_ref = "freeside-agent-base:fixture" |
    .prod_onboard.dns = ["192.0.2.53"] |
    .prod_onboard.onboard_args = ["-state-dir", ($c + "/state"), "-base-image", "registry.test/base@sha256:\("1" * 64)"] |
    .settings.repository = {repo: "owner/fixture", repository_id: "42", base_ref: "main",
      allowed_paths: ["**"], checkout: ($c + "/checkout"), project: "fixture"} |
    .settings.agent_tree.checkout = ($c + "/agent-tree") |
    .settings.review.input_root = ($c + "/review-input") |
    .settings.review.auth_snapshot = ($c + "/review-input/auth.json") |
    .settings.prod = {app_state_dir: ($c + "/state"), app_credentials_dir: ($c + "/credentials"), installed_daemon: $d}
  ' "$SCRIPT_DIR/prod-onboard/config.example.json" >"$CONFIG"
  echo "case: $CASE"
}

# edit_config <jq filter>: changes this case's config.
edit_config() {
  jq "$1" "$CONFIG" >"$CONFIG.tmp"
  mv "$CONFIG.tmp" "$CONFIG"
}

# onboard_run [env...]: runs the script on this case; OUT is stderr and
# stdout, STDOUT only stdout.
onboard_run() {
  RC=0
  env PATH="$STUB_BIN:$PATH" PROD_ONBOARD_TEMP_ROOTS='' PROD_ONBOARD_STATUS_WAIT_SECONDS=0 "$@" \
    bash "$REPO/scripts/prod-onboard.sh" --config "$CONFIG" "$DIR" >"$CASE_DIR/stdout" 2>"$CASE_DIR/stderr" || RC=$?
  STDOUT=$(cat "$CASE_DIR/stdout")
  OUT="$(cat "$CASE_DIR/stderr")
$STDOUT"
}

approval() { sed -n 's/^approval=//p' "$CASE_DIR/stdout"; }

# assert_lifecycle_untouched: the script never ran FreesideMac or a command
# that pauses or resumes execution.
assert_lifecycle_untouched() {
  assert_not_exists "$FAKE/freeside-mac.log"
  assert_eq "$(calls '^execution (pause|resume)')" 0 'execution pause or resume calls'
}

# The one call that sets the project's execution mode.
EXECUTION_MODE_SET='^settings set .* -project fixture -section execution_mode -value "ward"$'

# ------------------------------------------------------------------- cases
begin_case 'a fresh store reaches executing across its stops'
onboard_run
assert_rc 3
assert_contains 'committed'
assert_eq "$(approval | grep -c -- "-approve $APPROVAL_DIGEST")" 1 'approval command'
assert_eq "$(calls '^auth prepare')" 2 'auth prepare runs (mismatch, then match)'
settings=$DIR/settings.json
assert_eq "$(stat -c %a "$settings" 2>/dev/null || stat -f %Lp "$settings")" 600 'settings mode'
assert_eq "$(jq -r .seed_root "$settings")" "$DIR/seed" 'seed_root'
assert_eq "$(jq -r .prompts.specification_prompt_package "$settings")" "$DIR/prompts/$BUILD_COMMIT/specifier.md" 'prompt path'
assert_eq "$(cat "$DIR/prompts/$BUILD_COMMIT/remediator.md")" '# remediator prompt' 'copied prompt'
assert_eq "$(jq -r .build.base_build_ref "$settings")" 'freeside-agent-base:fixture' 'build.base_build_ref'
assert_eq "$(jq -c .build.dns "$settings")" '["192.0.2.53"]' 'build.dns'
assert_eq "$(calls '-base-build-ref freeside-agent-base:fixture -dns 192.0.2.53')" 1 'onboard gets the same build values'
branch=$(git -C "$CASE_DIR/agent-tree" rev-parse refs/heads/prod-onboard/fixture)
assert_eq "$(jq -r .agent_tree.commit "$settings")" "$branch" 'agent_tree.commit'
assert_eq "$(git -C "$CASE_DIR/agent-tree" show "$branch:policy/lineup/fixture.json")" '{"project":"fixture"}' 'adopted tree'
assert_eq "$(git -C "$CASE_DIR/agent-tree" rev-parse HEAD)" "$TREE_HEAD" 'agent-tree checkout HEAD'
assert_eq "$(git -C "$CASE_DIR/agent-tree" status --porcelain)" '' 'agent-tree working tree'
onboard_run
assert_rc 3
assert_eq "$(calls '^onboard')" 1 'a printed approval that has not run stops again without a review'
(cd "$CASE_DIR" && PATH="$STUB_BIN:$PATH" bash -c "$(approval)")
onboard_run
assert_rc 3
assert_contains "FreesideMac daemon start --timeout 30"
assert_eq "$(jq -r '.images.agent' "$FAKE/imported")" "$FAKE_IMAGE" 'imported images.agent'
assert_eq "$(jq -r '.approved_recipe' "$FAKE/imported")" "$FAKE_RECIPE" 'imported approved_recipe'
assert_eq "$(calls '^settings set .* -section image_builds -value \{"max_concurrent":1\}$')" 1 'image_builds set'
assert_eq "$(calls '^settings set .* -section execution -value \{"enabled":true\}$')" 1 'execution switch'
assert_eq "$(calls '^settings set .* -project fixture -section enabled -value \{"enabled":true\}$')" 1 'project switch'
assert_eq "$(calls "$EXECUTION_MODE_SET")" 1 'execution mode set'
assert_eq "$(jq -r .execution_mode "$DIR/prod-onboard.json")" true 'execution mode state key'
# A rendered key would move the fingerprint of a directory already prepared.
assert_eq "$(jq '.repository | has("execution_mode")' "$settings")" false 'execution mode in the rendered settings'
import_line=$(first_call '^settings import')
mode_line=$(first_call "$EXECUTION_MODE_SET")
switch_line=$(first_call '^settings set .* -section enabled ')
if [[ -n "$mode_line" && "$import_line" -lt "$mode_line" && "$mode_line" -lt "$switch_line" ]]; then ok; else
  report_failure "execution mode set at call '$mode_line', not between the import ($import_line) and the enabled switch ($switch_line)"
fi
onboard_run
assert_rc 3
assert_contains "FreesideMac daemon start --timeout 30"
touch "$FAKE/running"
echo true >"$FAKE/executes"
onboard_run
assert_rc 0
assert_contains 'next=submit work'
onboard_run
assert_rc 0
assert_eq "$(calls '^settings import')" 1 'imports'
assert_eq "$(calls '^settings set')" 4 'settings sets'
assert_eq "$(calls '^auth prepare')" 2 'auth prepare runs'
assert_lifecycle_untouched

begin_case 'an empty instance_sections sets no section'
edit_config '.prod_onboard.instance_sections = {}'
onboard_run
assert_rc 3
assert_contains 'committed'
(cd "$CASE_DIR" && PATH="$STUB_BIN:$PATH" bash -c "$(approval)")
onboard_run
assert_rc 3
assert_eq "$(calls '^settings set .* -section image_builds')" 0 'image_builds set'
assert_eq "$(calls '^settings set .* -section execution -value \{"enabled":true\}$')" 1 'execution switch'

begin_case 'a running daemon stops the run before any stopped-only step'
touch "$FAKE/running"
onboard_run
assert_rc 3
assert_eq "$STDOUT" "approval=$APP/Contents/MacOS/FreesideMac daemon stop" 'stop approval'
assert_eq "$(calls '^auth prepare')" 0 'auth prepare runs'
assert_lifecycle_untouched

begin_case 'a held-database refusal is the stop, printed on stdout'
touch "$FAKE/locked"
onboard_run
assert_rc 3
assert_eq "$STDOUT" "approval=$APP/Contents/MacOS/FreesideMac daemon stop" 'stop approval'

begin_case 'a Codex reviewer with no store stops for enrollment'
rm "$CASE_DIR/review-input/auth.json"
onboard_run
assert_rc 3
assert_contains 'approval=codex_enrollment: '
assert_contains "enroll-codex -db $CASE_DIR/state/freeside.db -project fixture"
assert_eq "$(calls '^auth prepare')" 0 'auth prepare runs'

begin_case 'an installation intent stops, and the rerun resumes it'
touch "$FAKE/installation"
onboard_run
assert_rc 3
assert_contains 'approval=complete the GitHub App installation for owner/fixture at https://github.test/apps/install'
onboard_run
assert_rc 3
assert_eq "$(calls '^onboard .* -resume$')" 1 'resumed review'
assert_contains "-approve $APPROVAL_DIGEST"

begin_case 'a review that carries the approval forward needs no approval stop'
touch "$FAKE/forward"
onboard_run
assert_rc 3
assert_contains "FreesideMac daemon start --timeout 30"
assert_eq "$(calls '^settings import')" 1 'imports'

begin_case 'a directory finished before the script set the execution mode gets it once'
touch "$FAKE/forward"
onboard_run
assert_rc 3
touch "$FAKE/running"
echo true >"$FAKE/executes"
jq 'del(.execution_mode)' "$DIR/prod-onboard.json" >"$DIR/prod-onboard.json.tmp"
mv "$DIR/prod-onboard.json.tmp" "$DIR/prod-onboard.json"
cp "$DIR/settings.json" "$CASE_DIR/settings.before"
rm "$FAKE/calls.log"
onboard_run
assert_rc 0
assert_eq "$STDOUT" "$(printf '%s\n' "$STDOUT" | grep '^next=submit work')" 'stdout, with no approval'
assert_eq "$(calls "$EXECUTION_MODE_SET")" 1 'execution mode set'
assert_eq "$(calls '^settings set')" 1 'settings sets'
assert_eq "$(calls '^(auth prepare|onboard|settings import)')" 0 'repeated onboarding steps'
if cmp -s "$CASE_DIR/settings.before" "$DIR/settings.json"; then ok; else report_failure 'settings.json changed'; fi
onboard_run
assert_rc 0
assert_eq "$(calls "$EXECUTION_MODE_SET")" 1 'execution mode sets after another run'
assert_lifecycle_untouched

begin_case 'a directory that set the mode under its old state key does not set it again'
touch "$FAKE/forward"
onboard_run
assert_rc 3
touch "$FAKE/running"
echo true >"$FAKE/executes"
jq 'del(.execution_mode) | .writer_class = true' "$DIR/prod-onboard.json" >"$DIR/prod-onboard.json.tmp"
mv "$DIR/prod-onboard.json.tmp" "$DIR/prod-onboard.json"
rm "$FAKE/calls.log"
onboard_run
assert_rc 0
assert_eq "$(calls '^settings set')" 0 'settings sets'

begin_case 'a prod started before the switches gets the resume approval'
touch "$FAKE/forward" "$FAKE/fail-set"
onboard_run
assert_rc 1
assert_eq "$(calls '^settings import')" 1 'imports'
touch "$FAKE/running"
onboard_run
assert_rc 3
assert_eq "$(calls '^settings import')" 1 'imports after the rerun'
assert_eq "$(calls '^settings set .* -section image_builds')" 2 'image_builds attempts'
assert_eq "$STDOUT" "approval=$FAKE_FREESIDED execution resume -db $CASE_DIR/state/freeside.db" 'resume approval'
assert_lifecycle_untouched

begin_case 'prod that does not execute fails naming each blocking card'
touch "$FAKE/forward"
onboard_run
touch "$FAKE/running"
echo '{"items":[{"id":"item-1","posture":"blocking","admission":"holds","health_diagnostic":{"code":"writer_image_missing"}},
  {"id":"item-2","posture":"advisory","admission":"advisory","health_diagnostic":{"code":"usage_stale"}},
  {"id":"item-3","posture":"blocking","admission":null,"health_diagnostic":{"code":"settings_refused"}}]}' >"$FAKE/health"
onboard_run
assert_rc 1
assert_contains 'item-1: writer_image_missing'
assert_contains 'item-3: settings_refused (admission unknown)'
assert_not_contains 'item-2'
assert_contains '"executes":false'

begin_case 'a blocking card that no longer holds admission does not fail an executing prod'
touch "$FAKE/forward"
onboard_run
touch "$FAKE/running"
echo true >"$FAKE/executes"
echo '{"items":[{"id":"item-1","posture":"blocking","admission":"superseded","health_diagnostic":{"code":"writer_image_missing"}},
  {"id":"item-2","posture":"blocking","admission":"workflow_closed","health_diagnostic":{"code":"settings_refused"}}]}' >"$FAKE/health"
onboard_run
assert_rc 0
assert_contains 'next=submit work'

begin_case 'settings changed after auth prepare are prepared and reviewed again'
onboard_run
assert_rc 3
assert_eq "$(calls '^auth prepare')" 2 'auth prepare runs before the edit'
edit_config '.settings.review.model = "another-review-model"'
onboard_run
assert_rc 3
assert_contains 'changed since auth prepare'
assert_eq "$(calls '^auth prepare')" 3 'auth prepare runs after the edit'
assert_eq "$(calls '^onboard')" 2 'reviews'
onboard_run
assert_rc 3
assert_eq "$(calls '^auth prepare')" 3 'auth prepare runs on an unchanged rerun'

begin_case 'a configured container CLI is on PATH for auth prepare'
mkdir -p "$CASE_DIR/tools"
printf '#!/usr/bin/env bash\n' >"$CASE_DIR/tools/container"
chmod +x "$CASE_DIR/tools/container"
touch "$FAKE/require-container"
edit_config ".prod_onboard.container_bin = \"$CASE_DIR/tools/container\""
onboard_run
assert_rc 3
assert_contains "-approve $APPROVAL_DIGEST"
assert_eq "$(calls "^auth check-volume .* -container-bin $CASE_DIR/tools/container\$")" 1 'volume check gets the container CLI'

begin_case 'an empty writer credential volume stops before auth prepare'
jq -r .settings.agent_tree.auth_volume "$CONFIG" >"$FAKE/empty-volume"
onboard_run
assert_rc 1
assert_contains 'auth add stores the token'
assert_contains 'Enroll An Agent Credential'
assert_eq "$(calls '^auth prepare')" 0 'auth prepare runs'
assert_eq "$(calls '^onboard')" 0 'onboard runs'
assert_not_exists "$DIR/settings.json"

begin_case 'a second writer volume is checked too, and stops when empty'
edit_config '.settings.agent_tree.second_writer.auth_volume = "freeside-second-writer"'
echo freeside-second-writer >"$FAKE/empty-volume"
onboard_run
assert_rc 1
assert_contains 'refused the second-writer credential freeside-second-writer'
writer_volume=$(jq -r .settings.agent_tree.auth_volume "$CONFIG")
state_dir=$(jq -r .settings.prod.app_state_dir "$CONFIG")
assert_eq "$(calls "^auth check-volume -state-dir $state_dir -exporter-image .* -auth-volume $writer_volume\$")" 1 'writer volume checks'
assert_eq "$(calls "^auth check-volume -state-dir $state_dir .* -auth-volume freeside-second-writer\$")" 1 'second writer volume checks'
assert_eq "$(calls '^auth prepare')" 0 'auth prepare runs'

begin_case 'a failure no step names exits 1'
edit_config ".prod_onboard.prompt_commit = \"$PROMPTLESS_COMMIT\""
onboard_run
assert_rc 1
assert_contains 'could not copy prompts/phase-1a'

begin_case 'a malformed auth prepare result exits 1'
touch "$FAKE/garbled"
onboard_run
assert_rc 1

# ----------------------------------------------------------------- refusals
# assert_refused: exit 2, nothing created, and no freesided call.
assert_refused() {
  assert_rc 2
  assert_not_exists "$DIR"
  assert_eq "$(calls .)" 0 'freesided calls'
}

begin_case 'a relative DIR is refused'
DIR=relative/onboard
onboard_run
assert_rc 2
assert_contains 'must be an absolute, clean path'

begin_case 'a DIR under a temporary root is refused'
onboard_run PROD_ONBOARD_TEMP_ROOTS="$TMP"
assert_refused
assert_contains 'temporary root'

begin_case 'a non-empty DIR without a state file is refused'
mkdir -p "$DIR"
touch "$DIR/other"
onboard_run
assert_rc 2
assert_contains 'holds files but no prod-onboard.json'

begin_case 'a config that sets a computed key is refused'
edit_config '.settings.build.dns = ["192.0.2.1"]'
onboard_run
assert_refused
assert_contains 'set keys this script computes: build.dns'

begin_case 'onboard_args carrying -approve is refused'
edit_config '.prod_onboard.onboard_args += ["-approve", "sha256:x"]'
onboard_run
assert_refused
assert_contains 'onboard_args'

begin_case 'instance_sections with the retired cordoned_launches is refused'
edit_config '.prod_onboard.instance_sections = {cordoned_launches: {max_concurrent: 1}}'
onboard_run
assert_refused
assert_contains 'execution-host-count'

begin_case 'a cordoned execution mode without a cordon section is refused'
edit_config '.settings.repository.execution_mode = "cordoned"'
onboard_run
assert_refused
assert_contains 'settings.repository.execution_mode'
assert_contains 'prod_onboard.instance_sections.cordon'

begin_case 'a cordon in the settings file is refused, pointing at instance_sections'
edit_config '.settings.cordon = {agent_cli: "/opt/claude", agent_cli_sha256: ("c" * 64), projects: "/projects"}'
onboard_run
assert_refused
assert_contains 'settings.cordon is set: name it under prod_onboard.instance_sections.cordon'

begin_case 'a cordoned execution mode with a cordon section is imported and not set to ward'
edit_config '.settings.repository.execution_mode = "cordoned" |
  .prod_onboard.instance_sections.cordon = {agent_cli: "/opt/claude", agent_cli_sha256: ("c" * 64), projects: "/projects"} |
  .prod_onboard.instance_sections.execution_host_launcher = {socket: "/var/run/launcher.sock"}'
onboard_run
assert_rc 3
assert_contains "-approve $APPROVAL_DIGEST"
(cd "$CASE_DIR" && PATH="$STUB_BIN:$PATH" bash -c "$(approval)")
onboard_run
assert_rc 3
assert_contains "FreesideMac daemon start --timeout 30"
assert_eq "$(jq -r .repository.execution_mode "$FAKE/imported")" cordoned 'imported execution mode'
assert_eq "$(calls '^settings set .* -section execution_mode')" 0 'execution mode sets'
assert_eq "$(calls '^settings set .* -section cordon -value \{"agent_cli":"/opt/claude",')" 1 'cordon set'
assert_eq "$(calls '^settings set .* -section execution_host_launcher -value \{"socket":"/var/run/launcher.sock"\}$')" 1 \
  'execution_host_launcher set'
assert_eq "$(jq 'has("cordon") or has("execution_host_launcher")' "$DIR/settings.json")" false 'cordon keys in the rendered settings'
onboard_run
assert_rc 3
assert_eq "$(calls '^settings set .* -section cordon ')" 1 'cordon sets after another run'

begin_case 'a null instance section, which a set would clear, is refused'
edit_config '.settings.repository.execution_mode = "cordoned" | .prod_onboard.instance_sections.cordon = null'
onboard_run
assert_refused
assert_contains 'prod_onboard.instance_sections must be an object'

begin_case 'a mode the config names after the import is set once'
touch "$FAKE/forward"
onboard_run
assert_rc 3
touch "$FAKE/running"
echo true >"$FAKE/executes"
edit_config '.settings.repository.execution_mode = "cordoned" |
  .prod_onboard.instance_sections.cordon = {agent_cli: "/opt/claude", agent_cli_sha256: ("c" * 64), projects: "/projects"}'
rm "$FAKE/calls.log"
onboard_run
assert_rc 0
assert_eq "$(calls '^settings set .* -project fixture -section execution_mode -value "cordoned"$')" 1 'cordoned mode set'
assert_eq "$(calls '^settings set .* -section cordon ')" 1 'cordon set'
assert_eq "$(calls '^(auth prepare|onboard|settings import)')" 0 'repeated onboarding steps'
onboard_run
assert_rc 0
assert_eq "$(calls '^settings set .* -section execution_mode')" 1 'execution mode sets after another run'

begin_case 'a mode the directory imported as a class under the old config key is not set again'
touch "$FAKE/forward"
onboard_run
assert_rc 3
touch "$FAKE/running"
echo true >"$FAKE/executes"
jq 'del(.config_mode) | .config_class = "fresh_vm_read_only_volume_handoff"' "$DIR/prod-onboard.json" >"$DIR/prod-onboard.json.tmp"
mv "$DIR/prod-onboard.json.tmp" "$DIR/prod-onboard.json"
edit_config '.settings.repository.execution_mode = "ward"'
rm "$FAKE/calls.log"
onboard_run
assert_rc 0
assert_eq "$(calls '^settings set .* -section execution_mode')" 0 'execution mode sets'

begin_case 'a null execution mode, which the settings file cannot hold, is refused'
edit_config '.settings.repository.execution_mode = null'
onboard_run
assert_refused
assert_contains 'settings.repository.execution_mode'

begin_case 'a ward execution mode is accepted'
edit_config '.settings.repository.execution_mode = "ward"'
onboard_run
assert_rc 3
assert_contains "-approve $APPROVAL_DIGEST"

begin_case 'an empty execution mode is accepted'
edit_config '.settings.repository.execution_mode = ""'
onboard_run
assert_rc 3
assert_contains "-approve $APPROVAL_DIGEST"

begin_case 'a container_bin not named container is refused'
edit_config '.prod_onboard.container_bin = "/opt/tools/podman"'
onboard_run
assert_refused

begin_case 'a project that is not a ref segment is refused'
edit_config '.settings.repository.project = "a/b"'
onboard_run
assert_refused

begin_case 'a missing agent-tree checkout is refused'
edit_config '.settings.agent_tree.checkout = "'"$CASE_DIR"'/no-such-tree"'
onboard_run
assert_refused
assert_contains 'settings.agent_tree.checkout'

begin_case 'an agent-tree checkout with no commit is refused'
rm -rf "$CASE_DIR/agent-tree"
git_quiet init -q "$CASE_DIR/agent-tree"
onboard_run
assert_refused
assert_contains 'has no commit'

begin_case 'a resume whose recorded tree commit the checkout lacks is refused'
onboard_run
assert_rc 3
rm -rf "$CASE_DIR/agent-tree"
git_quiet init -q "$CASE_DIR/agent-tree"
git_quiet -C "$CASE_DIR/agent-tree" commit -q --allow-empty -m 'another tree'
recorded_tree=$(jq -r .tree_commit "$DIR/prod-onboard.json")
rm "$FAKE/calls.log"
onboard_run
assert_rc 2
assert_contains "$recorded_tree"
assert_eq "$(calls .)" 0 'freesided calls'
assert_eq "$(jq -r .tree_commit "$DIR/prod-onboard.json")" "$recorded_tree" 'recorded tree commit'

begin_case 'a template placeholder image is refused'
edit_config '.prod_onboard.placeholder.image = "<any digest-pinned agent image; the onboarding approval replaces it>"'
onboard_run
assert_refused
assert_contains 'prod_onboard.placeholder.image'

begin_case 'a template placeholder recipe is refused'
edit_config '.prod_onboard.placeholder.recipe = "<any sha256 recipe digest; the onboarding approval replaces it>"'
onboard_run
assert_refused
assert_contains 'prod_onboard.placeholder.recipe'

# Each malformed placeholder: a short digest, uppercase hex, a tag with no
# digest, template brackets around a valid digest, a space or tab in the
# name, and a trailing newline; for the recipe a short digest, uppercase
# hex, and a trailing newline; and a placeholder that isn't an object.
for filter in \
  '.prod_onboard.placeholder.image = "registry.test/a\tb@sha256:\("e" * 64)"' \
  '.prod_onboard.placeholder.image = "registry.test/a@sha256:\("e" * 64)\n"' \
  '.prod_onboard.placeholder = "registry.test/a@sha256:\("e" * 64)"' \
  '.prod_onboard.placeholder.image = "registry.test/a@sha256:\("e" * 63)"' \
  '.prod_onboard.placeholder.image = "registry.test/a@sha256:\("E" * 64)"' \
  '.prod_onboard.placeholder.image = "registry.test/a:latest"' \
  '.prod_onboard.placeholder.image = "<registry>/a@sha256:\("e" * 64)"' \
  '.prod_onboard.placeholder.image = "registry.test/a b@sha256:\("e" * 64)"' \
  '.prod_onboard.placeholder.recipe = "sha256:\("f" * 63)"' \
  '.prod_onboard.placeholder.recipe = "sha256:\("F" * 64)"' \
  '.prod_onboard.placeholder.recipe = "sha256:\("f" * 64)\n"'; do
  begin_case "a malformed placeholder is refused: $filter"
  edit_config "$filter"
  onboard_run
  assert_refused
  assert_contains 'prod_onboard.placeholder'
done

begin_case 'a digest-pinned placeholder image with a registry port and path is accepted'
edit_config '.prod_onboard.placeholder.image = "registry.test:5000/team/agent@sha256:\("e" * 64)"'
onboard_run
assert_rc 3
assert_contains "-approve $APPROVAL_DIGEST"

begin_case 'a -dirty app build is refused without prompt_commit'
onboard_run FAKE_PLIST_COMMIT="$BUILD_COMMIT-dirty"
assert_rc 2
assert_contains 'is not a clean full commit'
assert_not_exists "$DIR/prompts/$BUILD_COMMIT"
assert_eq "$(calls .)" 0 'freesided calls'

begin_case 'prompt_commit overrides a -dirty app build'
edit_config ".prod_onboard.prompt_commit = \"$BUILD_COMMIT\""
onboard_run FAKE_PLIST_COMMIT="$BUILD_COMMIT-dirty"
assert_rc 3
assert_eq "$(jq -r .prompt_commit "$DIR/prod-onboard.json")" "$BUILD_COMMIT" 'prompt commit'

begin_case 'a checked-out prod-onboard branch is never moved'
git_quiet -C "$CASE_DIR/agent-tree" worktree add -q -b prod-onboard/fixture "$CASE_DIR/tree-worktree"
before=$(git -C "$CASE_DIR/agent-tree" rev-parse refs/heads/prod-onboard/fixture)
onboard_run
assert_rc 2
assert_contains 'is checked out in a worktree'
assert_eq "$(git -C "$CASE_DIR/agent-tree" rev-parse refs/heads/prod-onboard/fixture)" "$before" 'branch tip'

echo
echo "passed: $pass, failed: $fail"
[ "$fail" -eq 0 ]
