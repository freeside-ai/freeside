#!/usr/bin/env bash
# test-prod-onboard.sh — regression suite for prod-onboard.sh.
#
# Builds a synthetic repository under a temp directory holding
# prod-onboard.sh, the helpers it sources, and a commit with
# prompts/phase-1a, which a stand-in `plutil` names as the installed app's
# build commit. A fake installed freesided, whose subcommands agree with
# each other through files that stand for prod's store, answers for prod:
#   - `drain -status` answers while a case marks prod running.
#   - `auth add` records a matching host token, which `auth host-tokens`
#     lists, and refuses a held database, as `auth prepare` and `onboard` do.
#   - `auth prepare` emits a tree patch derived from the settings' project,
#     and prints a digest of the settings' pinned Codex CLI once
#     agent_tree.commit holds that tree.
#   - `settings import` needs `-container-bin` and refuses a second import
#     without `-update`; `settings set` and it store what `settings show`
#     prints.
#   - `onboard` refuses a call without `-no-image`, a flag it doesn't have, a
#     project no import stored, and an approval when the recipe at origin's
#     main isn't the stored approved_recipe; an approval stores the recipe
#     binding, and can fail after it. A case can make a review complete with
#     the active approval carried forward. It refuses a review digest that
#     isn't the stored cordon's, as prod's start does.
#   - `execution status` and `inspect health` print what the case sets.
#   - every other subcommand fails, the removed image commands among them.
# Every call is logged, and the stand-in FreesideMac only logs, so a case can
# assert the script never stops, starts, pauses, or resumes prod. No real
# daemon, credential, or network is used.
#
# The cases cover a fresh store taken to executing across its stops, a rerun
# of a finished onboarding changing nothing, the stop for a running daemon and
# for a held database, the Claude and Codex enrollment stops, the
# installation-intent stop and its resume, settings or a recipe that change
# before the approval, an approval that fails after it stored the binding, the
# directories an earlier version left, the resume approval for a
# driverless prod, the failure that names each blocking card, and the refusals
# that create nothing.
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

calls() { # [-v] <pattern>
  [[ -e "$FAKE/calls.log" ]] || { echo 0; return; }
  grep -c -E "$@" "$FAKE/calls.log" || true
}

# first_call <pattern>: the line of the first logged call matching the pattern.
first_call() {
  grep -n -E -- "$1" "$FAKE/calls.log" | sed -n '1s/:.*//p' || true
}

# ------------------------------------------------------------ the repository
REPO=$TMP/repo
mkdir -p "$REPO/scripts" "$REPO/prompts/phase-1a"
cp "$SCRIPT_DIR/prod-onboard.sh" "$SCRIPT_DIR/supervised-paths.sh" "$SCRIPT_DIR/claude-enrollments.sh" \
  "$REPO/scripts/"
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

cat >"$STUB_BIN/tip-recipe" <<'RECIPE_STUB'
#!/usr/bin/env bash
set -euo pipefail
sha256=(shasum -a 256)
! command -v sha256sum >/dev/null || sha256=(sha256sum)
printf 'sha256:%s\n' "$(git -C "$FAKE/../upstream.git" show main:.freeside/verify.json | "${sha256[@]}" | cut -d' ' -f1)"
RECIPE_STUB
chmod +x "$STUB_BIN/tip-recipe"
tip_recipe() { "$STUB_BIN/tip-recipe"; }

APPROVAL_DIGEST="sha256:$(printf 'a%.0s' $(seq 1 64))"
export APPROVAL_DIGEST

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
review_digest() { # <a file holding a cordon>
  echo "sha256:$(jq -c '.cordon.codex_cli_sha256' "$1" | git hash-object --stdin)"
}
stored() { cat "$FAKE/project.json" 2>/dev/null || echo '{}'; }
store() { # <jq arg...>
  local next
  next=$(stored | jq "$@")
  printf '%s\n' "$next" >"$FAKE/project.json"
}
case "$1 ${2:-}" in
'drain -db')
  [[ ! -e "$FAKE/running" ]] || { echo '{"draining":false}'; exit 0; }
  echo "freesided: no daemon is running on $3" >&2
  exit 1
  ;;
'auth host-tokens')
  [[ ! -e "$FAKE/tokens-unreadable" ]] || { echo 'auth host-tokens: open the token store: fake' >&2; exit 1; }
  cat "$FAKE/tokens.json" 2>/dev/null || echo '{"tokens":[]}'
  [[ ! -e "$FAKE/tokens.json" ]] || jq -e 'all(.tokens[]; .state == "matching")' "$FAKE/tokens.json" >/dev/null
  ;;
'auth add')
  held 'auth add' "$@"
  : >>"$(flag -db "$@")"
  [[ -e "$FAKE/tokens.json" ]] || echo '{"tokens":[]}' >"$FAKE/tokens.json"
  jq --arg id "$(flag -auth-identity "$@")/claude_code" \
    '.tokens |= map(select(.enrollment_id != $id)) + [{enrollment_id: $id, state: "matching"}]' \
    "$FAKE/tokens.json" >"$FAKE/tokens.json.tmp"
  mv "$FAKE/tokens.json.tmp" "$FAKE/tokens.json"
  ;;
'auth prepare')
  held 'auth prepare' "$@"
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
  jq -n --arg out "$out" --argjson m "$matches" --arg d "$(review_digest "$settings")" '{recorded_identities: ["claude-1"],
    agent_tree_matches: $m, patch: ($out + "/agent-tree.patch"), adopt_report: ($out + "/auth-adopt.json"),
    adopt_log: ($out + "/auth-adopt.log")} + (if $m then {review_configuration_digest: $d} else {} end)'
  ;;
onboard*)
  held onboard "$@"
  shift
  given=("$@")
  no_image=false
  while [[ $# -gt 0 ]]; do
    case $1 in
    -no-image) no_image=true ;;
    -resume) ;;
    -db | -state-dir | -registration-id | -repository-id | -account | -account-id | -installation-id | \
      -credentials-dir | -base-ref | -review-config-digest | -approve | -project) shift ;;
    -*)
      echo "flag provided but not defined: $1" >&2
      exit 2
      ;;
    esac
    shift
  done
  [[ "$no_image" == true ]] || { echo 'onboard: -no-image is required (fake)' >&2; exit 2; }
  set -- "${given[@]}"
  [[ "$(stored | jq -r '.repository.project')" == "$(flag -project "$@")" ]] ||
    { echo 'onboard: no import stored the project' >&2; exit 1; }
  [[ "$(stored | jq -r '.execution_mode // .repository.execution_mode')" != ward ]] ||
    { echo 'onboard: a recipe binding needs a cordoned project' >&2; exit 1; }
  [[ "$(flag -review-config-digest "$@")" == "$(review_digest "$FAKE/instance.json")" ]] ||
    { echo 'onboard: the review digest is not the stored cordon'"'"'s' >&2; exit 1; }
  if flag -approve "$@" >/dev/null; then
    [[ "$(flag -approve "$@")" == "$APPROVAL_DIGEST" ]] || { echo 'onboard: stale approval' >&2; exit 1; }
    recipe=$(tip-recipe)
    bound=$(stored | jq -r '.recipe_binding.recipe_digest // empty')
    [[ -n "$bound" || "$(stored | jq -r .approved_recipe)" == "$recipe" ]] ||
      { echo "onboard: recipe $recipe differs from stored approved_recipe" >&2; exit 1; }
    # shellcheck disable=SC2016 # $r is jq's
    store --arg r "$recipe" '.recipe_binding //= {recipe_digest: $r}'
    if [[ -e "$FAKE/fail-approval" ]]; then
      rm "$FAKE/fail-approval"
      echo 'onboard: activate: fixture failure' >&2
      exit 1
    fi
    jq -n --arg r "$recipe" '{status: "complete", recipe_binding: {recipe_digest: $r}}'
  elif [[ -e "$FAKE/installation" ]]; then
    rm "$FAKE/installation"
    echo '{"status":"installation_pending","installation_url":"https://github.test/apps/install"}'
  elif [[ -e "$FAKE/carried" ]]; then
    echo '{"status":"complete","carried":true}'
  else
    jq -n --arg d "$APPROVAL_DIGEST" '{status: "review_required", approval_digest: $d}'
  fi
  ;;
'settings import')
  printf '%s\n' "$@" | grep -qx -- -update || [[ ! -e "$FAKE/imported" ]] ||
    { echo 'settings import: the store already has revisions' >&2; exit 1; }
  [[ "$(flag -container-bin "$@")" == /* ]] ||
    { echo 'settings import: -container-bin must be an absolute path' >&2; exit 2; }
  cp "$(flag -settings "$@")" "$FAKE/imported"
  if jq -e .cordon "$FAKE/imported" >/dev/null; then jq '{cordon}' "$FAKE/imported" >"$FAKE/instance.json"; fi
  : >>"$(flag -db "$@")"
  # shellcheck disable=SC2016 # $s is jq's
  store --slurpfile s "$FAKE/imported" '.repository = $s[0].repository |
    .execution_mode = $s[0].repository.execution_mode | .approved_recipe = $s[0].approved_recipe'
  echo '{}'
  ;;
'settings show')
  stored | jq '{sections: (to_entries | map({section: .key, value: .value}) | if . == [] then null else . end)}'
  ;;
'settings set')
  if [[ -e "$FAKE/fail-set" ]]; then
    rm "$FAKE/fail-set"
    echo 'settings set: fixture failure' >&2
    exit 1
  fi
  if [[ "$(flag -section "$@")" == cordon ]]; then
    jq -n --argjson v "$(flag -value "$@")" '{cordon: $v}' >"$FAKE/instance.json"
  elif flag -project "$@" >/dev/null; then
    # shellcheck disable=SC2016 # $k and $v are jq's
    store --arg k "$(flag -section "$@")" --argjson v "$(flag -value "$@")" '.[$k] = $v'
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
  git_quiet -C "$CASE_DIR/checkout" commit -q --allow-empty -m empty
  change_recipe base
  git_quiet init -q "$CASE_DIR/agent-tree"
  git_quiet -C "$CASE_DIR/agent-tree" commit -q --allow-empty -m 'agent tree'
  TREE_HEAD=$(git -C "$CASE_DIR/agent-tree" rev-parse HEAD)
  jq --arg c "$CASE_DIR" --arg app "$APP" --arg d "$FAKE_FREESIDED" '
    .prod_onboard.app = $app |
    .prod_onboard.onboard_args = ["-state-dir", ($c + "/state")] |
    .settings.agent_tree.auth_identity = "claude-first" | .settings.agent_tree.claude_account = "first-account" |
    .settings.repository = {repo: "owner/fixture", repository_id: "42", base_ref: "main",
      allowed_paths: ["**"], checkout: ($c + "/checkout"), project: "fixture"} |
    .settings.agent_tree.checkout = ($c + "/agent-tree") |
    .settings.review.input_root = ($c + "/review-input") |
    .settings.review.auth_snapshot = ($c + "/review-input/auth.json") |
    .settings.prod = {app_state_dir: ($c + "/state"), app_credentials_dir: ($c + "/credentials"), installed_daemon: $d}
  ' "$SCRIPT_DIR/prod-onboard/config.example.json" >"$CONFIG"
  echo "case: $CASE"
}

change_recipe() { # <version>
  mkdir -p "$CASE_DIR/checkout/.freeside"
  printf '{"version":"%s"}\n' "$1" >"$CASE_DIR/checkout/.freeside/verify.json"
  git_quiet -C "$CASE_DIR/checkout" add .freeside
  git_quiet -C "$CASE_DIR/checkout" commit -q -m "recipe $1"
  git_quiet -C "$CASE_DIR/checkout" push -q origin HEAD:main
}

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

run_approval() { (cd "$CASE_DIR" && PATH="$STUB_BIN:$PATH" bash -c "$(approval)" </dev/null); }

enroll() {
  local command
  while IFS= read -r command; do
    PATH="$STUB_BIN:$PATH" bash -c "$command" </dev/null
  done < <(sed -n 's/^approval=claude_enrollment: //p' "$CASE_DIR/stdout")
}

enrolled_run() {
  onboard_run
  enroll
  onboard_run
}

finish_onboarding() {
  enrolled_run
  run_approval
  onboard_run
}

edit_state() { # <jq filter>
  jq "$1" "$DIR/prod-onboard.json" >"$DIR/prod-onboard.json.tmp"
  mv "$DIR/prod-onboard.json.tmp" "$DIR/prod-onboard.json"
}

edit_stored() { # <jq filter>
  jq "$1" "$FAKE/project.json" >"$FAKE/project.json.tmp"
  mv "$FAKE/project.json.tmp" "$FAKE/project.json"
}

# assert_lifecycle_untouched: the script never ran FreesideMac or a command
# that pauses or resumes execution.
assert_lifecycle_untouched() {
  assert_not_exists "$FAKE/freeside-mac.log"
  assert_eq "$(calls '^execution (pause|resume)')" 0 'execution pause or resume calls'
}

EXECUTION_MODE_SET='^settings set .* -project fixture -section execution_mode -value "cordoned"$'

# ------------------------------------------------------------------- cases
begin_case 'a fresh store reaches executing across its stops'
onboard_run
assert_rc 3
CLI=$(jq -r .prod_onboard.instance_sections.cordon.agent_cli "$CONFIG")
CLI_SHA=$(jq -r .prod_onboard.instance_sections.cordon.agent_cli_sha256 "$CONFIG")
assert_eq "$STDOUT" "approval=claude_enrollment: '$FAKE_FREESIDED' 'auth' 'add' '-client' 'claude_code' \
'-db' '$CASE_DIR/state/freeside.db' '-state-dir' '$CASE_DIR/state' '-auth-identity' 'claude-first' \
'-route' 'anthropic_claude_subscription' '-cost-owner' '<writer cost owner>' '-account' 'first-account' \
'-auth-volume' '<writer credential volume>' '-agent-cli' '$CLI' '-agent-cli-sha256' '$CLI_SHA' \
'-approved-recipe' '$(tip_recipe)'" 'enrollment approval'
assert_eq "$(calls '^(auth|settings|onboard)')" 0 'freesided calls before the enrollment'
enroll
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
assert_eq "$(jq -c .build "$settings")" '{"proxy":"","base_build_ref":"","dns":[]}' 'build'
assert_eq "$(jq -r '.images | has("agent")' "$settings")" false 'images.agent in the rendered settings'
assert_eq "$(jq -r '.approved_recipe, .repository.execution_mode' "$FAKE/imported" | tr '\n' ' ')" \
  "$(tip_recipe) cordoned " 'imported recipe and mode'
if [[ "$(first_call '^settings import')" -lt "$(first_call '^onboard')" ]]; then ok; else
  report_failure 'the review ran before the import it reads'
fi
branch=$(git -C "$CASE_DIR/agent-tree" rev-parse refs/heads/prod-onboard/fixture)
assert_eq "$(jq -r .agent_tree.commit "$settings")" "$branch" 'agent_tree.commit'
assert_eq "$(git -C "$CASE_DIR/agent-tree" show "$branch:policy/lineup/fixture.json")" '{"project":"fixture"}' 'adopted tree'
assert_eq "$(git -C "$CASE_DIR/agent-tree" rev-parse HEAD)" "$TREE_HEAD" 'agent-tree checkout HEAD'
assert_eq "$(git -C "$CASE_DIR/agent-tree" status --porcelain)" '' 'agent-tree working tree'
onboard_run
assert_rc 3
assert_eq "$(calls '^onboard')" 1 'a printed approval that has not run stops again without a review'
run_approval
onboard_run
assert_rc 3
assert_contains "FreesideMac daemon start --timeout 30"
assert_eq "$(jq -r .recipe_binding.recipe_digest "$FAKE/project.json")" "$(tip_recipe)" 'bound recipe'
assert_eq "$(jq -r .cordon.agent_cli "$FAKE/instance.json")" "$CLI" 'stored cordon'
assert_eq "$(calls '^settings set .* -section cordon ')" 0 'cordon sets beside the import'
assert_eq "$(calls '^settings set .* -section execution -value \{"enabled":true\}$')" 1 'execution switch'
assert_eq "$(calls '^settings set .* -project fixture -section enabled -value \{"enabled":true\}$')" 1 'project switch'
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
assert_eq "$(calls '^settings set')" 2 'settings sets'
assert_eq "$(calls '^auth prepare')" 2 'auth prepare runs'
assert_lifecycle_untouched

begin_case 'a running daemon stops the run before any stopped-only step'
touch "$FAKE/running"
onboard_run
assert_rc 3
assert_eq "$STDOUT" "approval=$APP/Contents/MacOS/FreesideMac daemon stop" 'stop approval'
assert_eq "$(calls '^auth prepare')" 0 'auth prepare runs'
assert_lifecycle_untouched

begin_case 'a held-database refusal is the stop, printed on stdout'
onboard_run
enroll
touch "$FAKE/locked"
onboard_run
assert_rc 3
assert_eq "$STDOUT" "approval=$APP/Contents/MacOS/FreesideMac daemon stop" 'stop approval'

begin_case 'a Codex reviewer with no store stops for enrollment'
rm "$CASE_DIR/review-input/auth.json"
enrolled_run
assert_rc 3
assert_contains 'approval=codex_enrollment: '
assert_contains "enroll-codex -db $CASE_DIR/state/freeside.db -project fixture"
assert_eq "$(calls '^auth prepare')" 0 'auth prepare runs'

begin_case 'an installation intent stops, and the rerun resumes it'
touch "$FAKE/installation"
enrolled_run
assert_rc 3
assert_contains 'approval=complete the GitHub App installation for owner/fixture at https://github.test/apps/install'
onboard_run
assert_rc 3
assert_eq "$(calls '^onboard .* -resume$')" 1 'resumed review'
assert_contains "-approve $APPROVAL_DIGEST"

begin_case 'a finished directory that last stored another mode gets the cordoned one once'
for edit in 'del(.config_mode)' 'del(.config_mode) | .execution_mode = true' 'del(.config_mode) | .writer_class = true' \
  '.config_mode = "ward"' 'del(.config_mode) | .config_class = "fresh_vm_read_only_volume_handoff"'; do
  rm -rf "$DIR" "$FAKE"
  mkdir -p "$FAKE"
  finish_onboarding
  assert_rc 3
  touch "$FAKE/running"
  echo true >"$FAKE/executes"
  edit_state "$edit"
  cp "$DIR/settings.json" "$CASE_DIR/settings.before"
  rm "$FAKE/calls.log"
  onboard_run
  assert_rc 0
  assert_eq "$STDOUT" "$(printf '%s\n' "$STDOUT" | grep '^next=submit work')" 'stdout, with no approval'
  assert_eq "$(calls "$EXECUTION_MODE_SET")" 1 "mode sets after $edit"
  assert_eq "$(calls '^settings set')" 1 'settings sets'
  assert_eq "$(calls '^(auth|onboard|settings import)')" 0 'repeated onboarding steps'
  if cmp -s "$CASE_DIR/settings.before" "$DIR/settings.json"; then ok; else report_failure 'settings.json changed'; fi
  onboard_run
  assert_rc 0
  assert_eq "$(calls "$EXECUTION_MODE_SET")" 1 'mode sets after another run'
done
assert_lifecycle_untouched

begin_case 'a directory whose cordoned mode an earlier version recorded does not set it again'
finish_onboarding
edit_state 'del(.config_mode) | .config_class = "cordoned_host_process"'
rm "$FAKE/calls.log"
onboard_run
assert_rc 3
assert_eq "$(calls '^settings set')" 0 'settings sets'

begin_case 'a project that still has a project image stops, pointing at the cutover'
finish_onboarding
edit_stored 'del(.recipe_binding) | .agent_image = "registry.test/a@sha256:old"'
cp "$DIR/prod-onboard.json" "$CASE_DIR/state.before"
rm "$FAKE/calls.log"
onboard_run
assert_rc 2
assert_contains 'Cut Freeside Over To No Project Image'
assert_eq "$(calls -v '^settings show')" 0 'calls other than the read'
if cmp -s "$CASE_DIR/state.before" "$DIR/prod-onboard.json"; then ok; else report_failure 'the state file changed'; fi

begin_case 'an unfinished directory an earlier version imported is refused, never imported again'
for missing in binding cordon; do
  rm -rf "$DIR" "$FAKE"
  mkdir -p "$FAKE"
  finish_onboarding
  edit_state 'del(.imported_settings)'
  if [[ "$missing" == binding ]]; then edit_stored 'del(.recipe_binding)'; else edit_state 'del(.sections)'; fi
  cp "$FAKE/project.json" "$CASE_DIR/stored.before"
  rm "$FAKE/calls.log"
  onboard_run
  assert_rc 2
  assert_contains 'finish by hand'
  assert_eq "$(calls '^(auth|onboard|settings (import|set))')" 0 "calls that change prod with no $missing"
  if cmp -s "$CASE_DIR/stored.before" "$FAKE/project.json"; then ok; else report_failure 'the stored settings changed'; fi
done

begin_case 'a prod started before the switches gets the resume approval'
enrolled_run
run_approval
touch "$FAKE/fail-set"
onboard_run
assert_rc 1
assert_eq "$(calls '^settings import')" 1 'imports'
touch "$FAKE/running"
onboard_run
assert_rc 3
assert_eq "$(calls '^settings import')" 1 'imports after the rerun'
assert_eq "$(calls '^settings set .* -section execution ')" 2 'execution switch attempts'
assert_eq "$STDOUT" "approval=$FAKE_FREESIDED execution resume -db $CASE_DIR/state/freeside.db" 'resume approval'
assert_lifecycle_untouched

begin_case 'prod that does not execute fails naming each blocking card'
finish_onboarding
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
finish_onboarding
touch "$FAKE/running"
echo true >"$FAKE/executes"
echo '{"items":[{"id":"item-1","posture":"blocking","admission":"superseded","health_diagnostic":{"code":"writer_image_missing"}},
  {"id":"item-2","posture":"blocking","admission":"workflow_closed","health_diagnostic":{"code":"settings_refused"}}]}' >"$FAKE/health"
onboard_run
assert_rc 0
assert_contains 'next=submit work'

begin_case 'settings changed after auth prepare are prepared and reviewed again'
enrolled_run
assert_rc 3
assert_eq "$(calls '^auth prepare')" 2 'auth prepare runs before the edit'
edit_config '.settings.review.model = "another-review-model"'
onboard_run
assert_rc 3
assert_contains 'changed since auth prepare'
assert_eq "$(calls '^settings import -update ')" 1 'updating imports'
assert_eq "$(jq -r .review.model "$FAKE/imported")" another-review-model 'stored review model'
assert_eq "$(calls '^auth prepare')" 3 'auth prepare runs after the edit'
assert_eq "$(calls '^onboard')" 2 'reviews'
onboard_run
assert_rc 3
assert_eq "$(calls '^auth prepare')" 3 'auth prepare runs on an unchanged rerun'
assert_eq "$(calls '^settings import')" 2 'imports after an unchanged rerun'

begin_case 'a recipe that changes before the approval refuses it, and a rerun stores the new one and reviews again'
enrolled_run
change_recipe newer
if run_approval >"$CASE_DIR/approve.out" 2>&1; then report_failure 'the approval bound a recipe the store lacks'; else ok; fi
onboard_run
assert_rc 3
assert_eq "$(calls "^settings set .* -project fixture -section approved_recipe -value \"$(tip_recipe)\"\$")" 1 'recipe set'
assert_eq "$(calls '^settings import')" 1 'imports'
assert_eq "$(calls '^auth prepare')" 2 'auth prepare runs'
run_approval
change_recipe newest
onboard_run
assert_rc 3
assert_contains "FreesideMac daemon start --timeout 30"
assert_eq "$(calls '^settings set .* -section approved_recipe ')" 1 'recipe sets once bound'

begin_case 'an approval that fails after storing the binding is reviewed again, never taken as finished'
for next in approve carry; do
  rm -rf "$DIR" "$FAKE"
  mkdir -p "$FAKE"
  enrolled_run
  touch "$FAKE/fail-approval"
  if run_approval 2>/dev/null; then report_failure 'the approval did not fail'; else ok; fi
  bound_digest=$(tip_recipe)
  change_recipe "moved-$next"
  [[ "$next" != carry ]] || touch "$FAKE/carried"
  onboard_run
  assert_rc 3
  assert_eq "$(calls '^onboard .* -approve ')" 1 'approvals'
  assert_eq "$(calls '^onboard')" 3 'reviews and approvals'
  if [[ "$next" == approve ]]; then
    assert_contains "-approve $APPROVAL_DIGEST"
    onboard_run
    assert_rc 3
    assert_contains "-approve $APPROVAL_DIGEST"
    assert_eq "$(calls '^settings set .* -section (execution|enabled) ')" 0 'switches before the approval completes'
    run_approval
    onboard_run
    assert_rc 3
  fi
  assert_contains "FreesideMac daemon start --timeout 30"
  assert_eq "$(calls '^settings set .* -section (execution|enabled) ')" 2 'switches'
  assert_eq "$(calls '^settings set .* -section approved_recipe ')" 0 'recipe sets'
  assert_eq "$(jq -r .approved_recipe "$DIR/settings.json")" "$bound_digest" 'rendered recipe'
done
assert_lifecycle_untouched

begin_case 'a second writer and a stale token stop for their enrollments'
edit_config '.settings.agent_tree.second_writer = {auth_identity: "claude-second", auth_volume: "second-entry",
  claude_account: "second-account", cost_owner: "owner"} | .settings.retained_recipes = ["sha256:retained"]'
onboard_run
assert_rc 3
assert_eq "$(printf '%s\n' "$STDOUT" | grep -c '^approval=claude_enrollment: ')" 2 'enrollment approvals'
assert_contains "'-auth-identity' 'claude-second'"
assert_contains "'-approved-recipe' '$(tip_recipe)' '-approved-recipe' 'sha256:retained'"
enroll
jq '.tokens[0].state = "damaged"' "$FAKE/tokens.json" >"$FAKE/tokens.json.tmp"
mv "$FAKE/tokens.json.tmp" "$FAKE/tokens.json"
onboard_run
assert_rc 3
assert_contains 'claude-first: damaged'
assert_eq "$(printf '%s\n' "$STDOUT" | grep -c .)" 1 'approvals after one token went stale'
assert_eq "$(calls '^auth prepare')" 0 'auth prepare runs'

begin_case 'a token store that cannot be read fails and asks for no enrollment'
onboard_run
enroll
touch "$FAKE/tokens-unreadable"
onboard_run
assert_rc 1
assert_contains 'open the token store: fake'
assert_eq "$STDOUT" '' 'stdout'

begin_case 'a failure no step names exits 1'
edit_config ".prod_onboard.prompt_commit = \"$PROMPTLESS_COMMIT\""
onboard_run
assert_rc 1
assert_contains 'could not copy prompts/phase-1a'

begin_case 'a malformed auth prepare result exits 1'
touch "$FAKE/garbled"
enrolled_run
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

begin_case 'an onboard flag the script sets, or one retired with project images, is refused in every spelling'
while read -r flag why; do
  edit_config ".prod_onboard.onboard_args = [\"$flag\"]"
  onboard_run
  assert_refused
  assert_contains "$why"
done <<'FLAGS'
-approve has -approve, which this script sets
--no-image=true has -no-image, which this script sets
-allowed-path has -allowed-path, which this script sets
-base-image has -base-image, which retired with project images
--local-registry-port=5000 has -local-registry-port, which retired with project images
FLAGS

begin_case 'each retired key is refused by name'
cp "$CONFIG" "$CASE_DIR/config.before"
while IFS=$'\t' read -r key value; do
  cp "$CASE_DIR/config.before" "$CONFIG"
  edit_config ".$key = $value"
  onboard_run
  assert_refused
  assert_contains "the config has retired keys: $key; remove them"
done <<'RETIRED'
prod_onboard.placeholder	{}
prod_onboard.base_build_ref	"x"
prod_onboard.dns	[]
prod_onboard.container_bin	"/opt/container"
prod_onboard.instance_sections.image_builds	{"max_concurrent": 1}
prod_onboard.instance_sections.agent_base	{}
prod_onboard.instance_sections.cordoned_launches	{}
settings.images.agent	"x"
RETIRED

begin_case 'a config with no cordon section, a partial one, or no agent base is refused'
cp "$CONFIG" "$CASE_DIR/config.before"
while IFS=$'\t' read -r edit message; do
  cp "$CASE_DIR/config.before" "$CONFIG"
  edit_config "$edit"
  onboard_run
  assert_refused
  assert_contains "$message"
done <<'MISSING'
del(.prod_onboard.instance_sections)	prod_onboard.instance_sections must hold a cordon object
.prod_onboard.instance_sections = {}	prod_onboard.instance_sections must hold a cordon object
.prod_onboard.instance_sections.cordon = null	prod_onboard.instance_sections must hold a cordon object
del(.prod_onboard.instance_sections.cordon.projects)	prod_onboard.instance_sections must hold a cordon object
del(.prod_onboard.instance_sections.cordon.codex_cli)	cordon must name codex_cli and codex_cli_sha256
del(.prod_onboard.instance_sections.cordon.codex_cli) | .settings.agent_tree.review_harness = ""	cordon must name codex_cli and codex_cli_sha256
.prod_onboard.instance_sections.execution = {"enabled": true}	prod_onboard.instance_sections must hold a cordon object
del(.settings.images.agent_base)	settings.images.agent_base is required
MISSING

begin_case 'a cordon in the settings file is refused, pointing at instance_sections'
edit_config '.settings.cordon = {agent_cli: "/opt/claude", agent_cli_sha256: ("c" * 64), projects: "/projects"}'
onboard_run
assert_refused
assert_contains 'settings.cordon is set: name it under prod_onboard.instance_sections.cordon'

begin_case 'both instance sections are rendered for the prepare and stored by the import'
edit_config '.settings.repository.execution_mode = "cordoned" |
  .prod_onboard.instance_sections.execution_host_launcher = {socket: "/var/run/launcher.sock"}'
finish_onboarding
assert_rc 3
assert_contains "FreesideMac daemon start --timeout 30"
assert_eq "$(calls '^settings set .* -section (execution_mode|cordon|execution_host_launcher) ')" 0 'sets beside the import'
assert_eq "$(jq -cS '{cordon, execution_host_launcher}' "$FAKE/imported")" \
  "$(jq -cS .prod_onboard.instance_sections "$CONFIG")" 'imported sections'

begin_case 'a corrected Codex pin is prepared, stored, and reviewed again before the approval'
enrolled_run
edit_config '.prod_onboard.instance_sections.cordon.codex_cli_sha256 = "corrected"'
onboard_run
assert_rc 3
assert_contains 'changed since auth prepare'
assert_eq "$(jq -r .cordon.codex_cli_sha256 "$FAKE/instance.json")" corrected 'stored pin'
assert_eq "$(calls '^onboard')" 2 'reviews'
run_approval
onboard_run
assert_rc 3
assert_contains "FreesideMac daemon start --timeout 30"

begin_case 'a null execution mode, which the settings file cannot hold, is refused'
edit_config '.settings.repository.execution_mode = null'
onboard_run
assert_refused
assert_contains 'settings.repository.execution_mode'

begin_case 'a ward execution mode is refused'
edit_config '.settings.repository.execution_mode = "ward"'
onboard_run
assert_refused
assert_contains 'settings.repository.execution_mode'
assert_contains 'ward is retired'

begin_case 'an empty execution mode is accepted'
edit_config '.settings.repository.execution_mode = ""'
enrolled_run
assert_rc 3
assert_contains "-approve $APPROVAL_DIGEST"

begin_case 'a project that is not a ref segment is refused'
edit_config '.settings.repository.project = "a/b"'
onboard_run
assert_refused

begin_case 'a missing agent-tree checkout is refused'
edit_config '.settings.agent_tree.checkout = "'"$CASE_DIR"'/no-such-tree"'
onboard_run
assert_refused
assert_contains 'settings.agent_tree.checkout'

begin_case 'a base tip with no verification recipe fails before any freesided call'
git_quiet -C "$CASE_DIR/checkout" rm -q .freeside/verify.json
git_quiet -C "$CASE_DIR/checkout" commit -q -m 'drop the recipe'
git_quiet -C "$CASE_DIR/checkout" push -q origin HEAD:main
onboard_run
assert_rc 1
assert_contains 'has no readable .freeside/verify.json'
assert_eq "$(calls .)" 0 'freesided calls'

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
enrolled_run
assert_rc 2
assert_contains 'is checked out in a worktree'
assert_eq "$(git -C "$CASE_DIR/agent-tree" rev-parse refs/heads/prod-onboard/fixture)" "$before" 'branch tip'

echo
echo "passed: $pass, failed: $fail"
[ "$fail" -eq 0 ]
