#!/usr/bin/env bash
# test-exit-root.sh — regression suite for exit-root.sh.
#
# Builds a synthetic repository under a temp directory holding exit-root.sh,
# its helpers and templates, and two commits whose implementer prompt differs,
# so a rerun on the second commit is a prompt-package change. A stand-in `go`
# writes a fake freesided whose subcommands agree with each other through
# files beside the root's database, as the real ones do through the store:
#   - `auth add` records a matching host token, which `auth host-tokens` lists,
#     exiting nonzero when any token it lists doesn't match.
#   - `auth prepare` emits a tree patch derived from the settings' prompt
#     package and second writer, reports a mismatch until agent_tree.commit
#     holds that tree, and records the settings' identities where `auth list`
#     reads them.
#   - `settings import` needs `-container-bin`, refuses a second import without
#     `-update` and one whose approved_recipe differs from the project's recipe
#     binding, and stores what `settings show` and `onboard` read.
#   - `onboard` refuses a call without `-no-image`, any flag it doesn't have,
#     and an approval when the recipe at a bare upstream's main isn't the
#     stored approved_recipe; an approval stores the recipe binding.
#   - `check-submission` refuses a policy without the two
#     specification-policy keys #3208's template lacked.
#   - every subcommand exit-root.sh doesn't drive fails, `deputy` among them.
# The repository checkout clones that upstream; `advance-upstream` moves its
# main, and change_recipe moves it with another .freeside/verify.json. A
# stand-in `lsof` reports the ports a case lists as listening. The synthetic
# repository's dev-instance.sh is a stand-in too, since test-dev-instance.sh
# covers the real one.
#
# The cases cover the settings rendering from the fixture template, the Claude
# and Codex enrollment stops, the tree commit on its own branch, the
# onboarding review, approval, installation intents, and what makes a review
# run again, the approved recipe before and after the binding, reruns on a new
# build, a new enrollment, or a moved tip, port selection, the seeded-routing
# overlay, the scenario pass, the refusals that create nothing, and the
# rehearsal (--rehearse).
#
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

pass=0
fail=0
CASE=''
CASE_DIR=''
OUT=''
RC=0
case_n=0

begin_case() {
  CASE=$1
  case_n=$((case_n + 1))
  CASE_DIR=$TMP/case-$case_n
  mkdir -p "$CASE_DIR"
  echo "case: $CASE"
}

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

assert_line() { # <file> <exact line>
  if grep -qxF -- "$2" "$1" 2>/dev/null; then ok; else report_failure "$(basename "$1") lacks line: $2"; fi
}

assert_eq() { # <actual> <expected> <what>
  if [[ "$1" == "$2" ]]; then ok; else report_failure "$3: expected '$2', got '$1'"; fi
}

assert_exists() {
  if [ -e "$1" ]; then ok; else report_failure "missing path: $1"; fi
}

assert_not_exists() {
  if [ -e "$1" ]; then report_failure "unexpected path exists: $1"; else ok; fi
}

# ---------------------------------------------------------------- stand-ins
STUB_BIN=$TMP/bin
mkdir -p "$STUB_BIN"
REVIEW_DIGEST="sha256:$(printf 'd%.0s' $(seq 1 64))"
APPROVAL_DIGEST="sha256:$(printf 'a%.0s' $(seq 1 64))"
export REVIEW_DIGEST APPROVAL_DIGEST

cat >"$STUB_BIN/go" <<'GO_STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s | %s\n' "$PWD" "$*" >>"${STUB_DIR:?}/go.log"
out=''
while [[ $# -gt 0 ]]; do
  [[ "$1" != -o ]] || out=$2
  shift
done
[[ "$out" == */freesided ]] || {
  echo "stand-in go: exit-root must build only freesided, not $out" >&2
  exit 1
}
cp "${FAKE_FREESIDED:?}" "$out"
chmod +x "$out"
GO_STUB

cat >"$STUB_BIN/lsof" <<'LSOF_STUB'
#!/usr/bin/env bash
port=''
for arg in "$@"; do
  case $arg in -iTCP:*) port=${arg#-iTCP:} ;; esac
done
for listening in ${FAKE_LISTENING:-}; do
  [[ "$listening" != "$port" ]] || exit 0
done
exit 1
LSOF_STUB
cat >"$STUB_BIN/advance-upstream" <<'ADVANCE_STUB'
#!/usr/bin/env bash
set -euo pipefail
next=$(git -C "${FAKE_UPSTREAM:?}" commit-tree -p refs/heads/main -m 'Land another change' 'refs/heads/main^{tree}')
git -C "$FAKE_UPSTREAM" update-ref refs/heads/main "$next"
ADVANCE_STUB
cat >"$STUB_BIN/tip-recipe" <<'RECIPE_STUB'
#!/usr/bin/env bash
set -euo pipefail
sha256=(shasum -a 256)
! command -v sha256sum >/dev/null || sha256=(sha256sum)
printf 'sha256:%s\n' "$(git -C "${FAKE_UPSTREAM:?}" show refs/heads/main:.freeside/verify.json | "${sha256[@]}" | cut -d' ' -f1)"
RECIPE_STUB
chmod +x "$STUB_BIN/go" "$STUB_BIN/lsof" "$STUB_BIN/advance-upstream" "$STUB_BIN/tip-recipe"

FAKE_FREESIDED=$TMP/fake-freesided
export FAKE_FREESIDED
cat >"$FAKE_FREESIDED" <<'FAKE'
#!/usr/bin/env bash
# A fake freesided: just enough of each subcommand exit-root.sh drives.
set -euo pipefail
cmd=${1:-}
shift || true
printf '%s\n' "$cmd" >>"${STUB_DIR:?}/calls.log"

flag() { # <name> <args...>: the value after -name
  local want=$1
  shift
  while [[ $# -gt 0 ]]; do
    [[ "$1" != "$want" ]] || { printf '%s\n' "$2"; return; }
    shift
  done
}

# expected_lineup <settings>: the tree content adoption would emit.
expected_lineup() {
  local prompt second
  prompt=$(jq -r '.prompts.prompt_package' "$1")
  second=$(jq -r '.agent_tree.second_writer.auth_identity // "none"' "$1")
  printf 'lineup %s %s\n' "$(cksum <"$prompt" | cut -d' ' -f1)" "$second"
}

tree_at_commit() { # <settings>
  git -C "$(jq -r '.agent_tree.checkout' "$1")" show "$(jq -r '.agent_tree.commit' "$1"):policy/lineup" 2>/dev/null || true
}

tree_matches() { # <settings>
  [[ "$(tree_at_commit "$1")" == "$(expected_lineup "$1")" ]]
}

stored_project() { # <db>
  cat "$(dirname "$1")/fake-project.json" 2>/dev/null || echo '{}'
}

store_project() { # <db> <jq filter> [jq arg...]
  local db=$1 filter=$2 stored
  shift 2
  stored=$(stored_project "$db" | jq "$@" "$filter")
  printf '%s\n' "$stored" >"$(dirname "$db")/fake-project.json"
}

case $cmd in
check-submission)
  # The two specification-policy keys #3208's template left out stand in
  # for every refusal the real check makes.
  printf '%s\n' "$@" >"$STUB_DIR/check-submission.args"
  policy=$(flag -policy "$@")
  for key in specification.max_iterations budgets.stage_active_time; do
    jq -e --arg k "$key" 'any(.[]; .key == $k)' "$policy" >/dev/null || {
      echo "inputs submission: validate specification policy: specification policy key is missing: $key (fake); fix: correct the task, policy, publication, or work-unit file before submission" >&2
      echo 'freesided check-submission: the submit inputs fail the check' >&2
      exit 1
    }
  done
  echo 'inputs submission: passed (fake)'
  ;;
onboard)
  n=$(find "$STUB_DIR" -name 'onboard-*.args' | wc -l | tr -d ' ')
  printf '%s\n' "$@" >"$STUB_DIR/onboard-$((n + 1)).args"
  shift
  given=("$@")
  no_image=false
  while [[ $# -gt 0 ]]; do
    case $1 in
    -no-image) no_image=true ;;
    -resume | -replace-intent) ;;
    -db | -state-dir | -registration-id | -repository-id | -account | -account-id | -installation-id | \
      -credentials-dir | -base-ref | -review-config-digest | -approve | -project) shift ;;
    *)
      echo "flag provided but not defined: $1" >&2
      exit 2
      ;;
    esac
    shift
  done
  [[ "$no_image" == true ]] || {
    echo 'freesided onboard: -no-image is required (fake)' >&2
    exit 2
  }
  set -- "${given[@]}"
  db=$(flag -db "$@")
  approve=$(flag -approve "$@")
  stored=$(stored_project "$db")
  jq -e --arg p "$(flag -project "$@")" '.repository.project == $p' <<<"$stored" >/dev/null || {
    echo 'freesided onboard: the project has no stored repository section (fake)' >&2
    exit 1
  }
  mode=${FAKE_ONBOARD_MODE:-}
  if [[ -n "$approve" && "$mode" == failed-approval ]]; then
    echo 'freesided onboard: onboard: activate the profile: fake' >&2
    exit 1
  elif [[ -n "$approve" ]]; then
    recipe=$(tip-recipe)
    if jq -e '.recipe_binding' <<<"$stored" >/dev/null; then
      echo '{"status": "complete"}'
      exit 0
    fi
    [[ "$(jq -r '.approved_recipe' <<<"$stored")" == "$recipe" ]] || {
      echo "freesided onboard: recipe $recipe differs from stored approved_recipe (fake)" >&2
      exit 1
    }
    # shellcheck disable=SC2016 # $r is jq's
    store_project "$db" '.recipe_binding = {recipe_digest: $r}' --arg r "$recipe"
    jq -n --arg r "$recipe" '{status: "complete", recipe_binding: {recipe_digest: $r}}'
  elif [[ "$mode" == carry ]]; then
    jq -n '{status: "complete", carried: true}'
  elif [[ "$mode" == review-fails ]]; then
    echo 'freesided onboard: onboard: audit workflows: fake' >&2
    exit 1
  elif [[ "$mode" == foreign ]]; then
    # Another root's intent is pending on the same App: the error names
    # -replace-intent, but replacing that intent is not this root's recovery.
    echo 'freesided onboard: onboard: an installation intent is pending; pass -resume to continue it, or -replace-intent to replace it' >&2
    exit 1
  elif [[ "$mode" == pending || "$mode" == expired ]] &&
    ! printf '%s\n' "$@" | grep -qx -- -resume; then
    jq -n '{status: "installation_pending", installation_url: "https://github.com/apps/fake/installations/new"}'
  elif [[ "$mode" == expired ]]; then
    # The resume finds the intent expired and names the recovery command.
    echo 'freesided onboard: onboard: pending installation intent revision 2 expired; open a new intent, which changes the approval digest, with: freesided onboard -replace-intent' >&2
    exit 1
  elif [[ "$mode" == pending ]]; then
    jq -n --arg a "$APPROVAL_DIGEST" \
      '{status: "review_required", approval_digest: $a, installation: {pending: {expires_at: "2026-11-20T13:00:00Z"}}}'
  else
    jq -n --arg a "$APPROVAL_DIGEST" '{status: "review_required", approval_digest: $a}'
  fi
  ;;
routing)
  printf '%s\n' "$@" >>"$STUB_DIR/routing.args"
  echo '{"recorded":true}'
  ;;
set-pool-limit)
  printf '%s\n' "$@" >>"$STUB_DIR/pool.args"
  echo '{"recorded":true}'
  ;;
auth)
  sub=${1:-}
  shift || true
  case $sub in
  list)
    db=$(flag -db "$@")
    cat "$(dirname "$db")/fake-enrollments.json"
    ;;
  add)
    printf 'auth-add\n' >>"${STUB_DIR:?}/calls.log"
    printf '%s\n' "$@" >>"$STUB_DIR/auth-add.args"
    db=$(flag -db "$@")
    for name in -auth-identity -route -cost-owner -account -auth-volume -agent-cli -agent-cli-sha256; do
      [[ -n "$(flag "$name" "$@")" ]] || {
        echo "freesided auth add: $name is required (fake)" >&2
        exit 2
      }
    done
    [[ "$(flag -state-dir "$@")" == "$(dirname "$db")" ]] || {
      echo "freesided auth add: -state-dir must be the database's directory (fake)" >&2
      exit 2
    }
    : >>"$db"
    tokens=$(dirname "$db")/fake-tokens.json
    [[ -f "$tokens" ]] || echo '{"tokens":[]}' >"$tokens"
    jq --arg id "$(flag -auth-identity "$@")/claude_code" \
      '.tokens |= map(select(.enrollment_id != $id)) + [{enrollment_id: $id, state: "matching"}]' "$tokens" >"$tokens.tmp"
    mv "$tokens.tmp" "$tokens"
    ;;
  host-tokens)
    [[ -z "${FAKE_HOST_TOKENS_FAILS:-}" ]] || {
      echo 'freesided auth host-tokens: open the token store: fake' >&2
      exit 1
    }
    tokens=$(dirname "$(flag -db "$@")")/fake-tokens.json
    [[ -f "$tokens" ]] || { echo '{"tokens":[]}'; exit 0; }
    cat "$tokens"
    jq -e 'all(.tokens[]; .state == "matching")' "$tokens" >/dev/null
    ;;
  prepare)
    printf 'auth-prepare\n' >>"${STUB_DIR:?}/calls.log"
    db=$(flag -db "$@")
    settings=$(flag -settings "$@")
    out=$(flag -out "$@")
    [[ "$(stat -c %a "$settings" 2>/dev/null || stat -f %Lp "$settings")" == 600 ]] || {
      echo "freesided auth prepare: settings mode is not 0600" >&2
      exit 1
    }
    if [[ "${FAKE_PREPARE_MODE:-}" == fail ]]; then
      echo "freesided auth prepare: fake" >&2
      exit 1
    fi
    : >"$db"
    enrollments=$(dirname "$db")/fake-enrollments.json
    [[ -f "$enrollments" ]] || echo '{"identities":[]}' >"$enrollments"
    jq --argjson ids "$(jq -c '[.agent_tree.auth_identity, (.agent_tree.second_writer.auth_identity // empty)]' "$settings")" \
      --arg now "$(date +%s)-$RANDOM" '
      .identities |= reduce $ids[] as $id (.; if any(.[]; .id == $id) then . else . + [{id: $id, enabled: true,
        enrollments: [{id: ($id + "/claude_code"), harness_client: "claude_code", route: "subscription",
          auth_method: "setup_token", credential_mode: "volume"}]}] end)
      | .identities[].enrollments[].recorded_at = $now' "$enrollments" >"$enrollments.tmp"
    mv "$enrollments.tmp" "$enrollments"
    patch=$out/agent-tree.patch
    printf 'diff --git a/policy/lineup b/policy/lineup\nnew file mode 100644\n--- /dev/null\n+++ b/policy/lineup\n@@ -0,0 +1 @@\n+%s\n' \
      "$(expected_lineup "$settings")" >"$patch"
    if tree_matches "$settings"; then
      jq -n --arg p "$patch" --arg d "${FAKE_PREPARE_DIGEST:-$REVIEW_DIGEST}" \
        '{recorded_identities: ["claude-first"], agent_tree_matches: true, patch: $p, adopt_report: "", adopt_log: "", review_configuration_digest: $d}'
    else
      jq -n --arg p "$patch" \
        '{recorded_identities: ["claude-first"], agent_tree_matches: false, patch: $p, adopt_report: "", adopt_log: ""}'
    fi
    ;;
  *)
    echo "fake freesided: no auth $sub" >&2
    exit 2
    ;;
  esac
  ;;
settings)
  sub=${1:-}
  shift || true
  case $sub in
  import)
    printf 'settings-import\n' >>"${STUB_DIR:?}/calls.log"
    printf '%s\n' "$@" >"$STUB_DIR/settings-import.args"
    db=$(flag -db "$@")
    marker=$(dirname "$db")/fake-settings-imported
    has_update=false
    if printf '%s\n' "$@" | grep -qx -- -update; then has_update=true; fi
    if [[ -f "$marker" && "$has_update" == false ]]; then
      echo "freesided settings: instance settings already have revision 1; rerun with -update" >&2
      exit 1
    fi
    settings=$(flag -settings "$@")
    [[ "$(flag -container-bin "$@")" == /* ]] || {
      echo 'freesided settings import: -container-bin must be an absolute path (fake)' >&2
      exit 2
    }
    bound=$(stored_project "$db" | jq -r '.recipe_binding.recipe_digest // empty')
    [[ -z "$bound" || "$bound" == "$(jq -r '.approved_recipe' "$settings")" ]] || {
      echo 'freesided settings: approved_recipe disagrees with the recipe binding (fake)' >&2
      exit 1
    }
    : >"$marker"
    # shellcheck disable=SC2016 # $s is jq's
    store_project "$db" '.repository = $s[0].repository | .approved_recipe = $s[0].approved_recipe' --slurpfile s "$settings"
    echo '{"instance_revision":1,"project":"fixture","project_revision":1,"changed":{"instance":[],"project":[]},"not_imported":[],"takes_effect":{"instance":"","project":[]}}'
    ;;
  show)
    printf 'settings-show\n' >>"${STUB_DIR:?}/calls.log"
    stored_project "$(flag -db "$@")" | jq --arg p "$(flag -project "$@")" \
      '{project_id: $p, revision: 1, sections: (to_entries | map({section: .key, value: .value}) | if . == [] then null else . end)}'
    ;;
  set)
    printf 'settings-set\n' >>"${STUB_DIR:?}/calls.log"
    printf '%s\n' "$@" >>"$STUB_DIR/settings-set.args"
    echo '{"revision":{"revision":1},"takes_effect":"at the daemon'\''s next start"}'
    ;;
  *)
    echo "fake freesided: no settings $sub" >&2
    exit 2
    ;;
  esac
  ;;
*)
  echo "fake freesided: no $cmd" >&2
  exit 2
  ;;
esac
FAKE
chmod +x "$FAKE_FREESIDED"

# ------------------------------------------------------- synthetic fixtures
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
git_q() { git -c init.defaultBranch=main -c commit.gpgsign=false "$@" >/dev/null; }

REPO=$TMP/repo
mkdir -p "$REPO/scripts" "$REPO/daemon/cmd/freesided" "$REPO/prompts/phase-1a"
cp "$SCRIPT_DIR/exit-root.sh" "$SCRIPT_DIR/supervised-paths.sh" "$SCRIPT_DIR/claude-enrollments.sh" \
  "$REPO/scripts/"
cp -R "$SCRIPT_DIR/exit-root" "$REPO/scripts/exit-root"
# The synthetic fixture follows the base ref's tip, as a real run's
# template does; the cases that need a required base set one on a copy.
jq 'del(.repository.base_sha)' "$SCRIPT_DIR/exit-root/passes/fixture/settings.json" \
  >"$REPO/scripts/exit-root/passes/fixture/settings.json"
cat >"$REPO/scripts/dev-instance.sh" <<'DEV'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$STUB_DIR/dev-instance.args"
root=''
while [[ $# -gt 0 ]]; do
  [[ "$1" != --root ]] || root=$2
  shift
done
mkdir "$root"
printf 'root=%s\napi_url=http://fake\ntask=task-scenario\n' "$root"
DEV
printf 'package main\n' >"$REPO/daemon/cmd/freesided/main.go"
for role in implementer specifier remediator; do printf '%s prompt v1\n' "$role" >"$REPO/prompts/phase-1a/$role.md"; done
git_q -C "$REPO" init
git_q -C "$REPO" add -A
git_q -C "$REPO" commit -m one
SHA1=$(git -C "$REPO" rev-parse HEAD)
printf 'implementer prompt v2\n' >"$REPO/prompts/phase-1a/implementer.md"
git_q -C "$REPO" commit -am two
SHA2=$(git -C "$REPO" rev-parse HEAD)

TREE=$TMP/agent-tree
git_q init "$TREE"
git_q -C "$TREE" commit --allow-empty -m 'Start the agent tree'
TREE_HEAD=$(git -C "$TREE" rev-parse HEAD)
printf 'operator work in progress\n' >"$TREE/uncommitted.txt"

# The repository checkout is a clone of a bare upstream whose main stands
# in for the base ref; the fake onboard reads its tip as the live one.
UPSTREAM=$TMP/upstream.git
FAKE_UPSTREAM=$UPSTREAM
export FAKE_UPSTREAM
git_q init --bare "$UPSTREAM"
CLONE=$TMP/fixture-clone
git clone -q "$UPSTREAM" "$CLONE" 2>/dev/null
mkdir -p "$CLONE/.freeside"
printf '{"version":"fake-recipe"}\n' >"$CLONE/.freeside/verify.json"
git_q -C "$CLONE" add -A
git_q -C "$CLONE" commit -m 'Start the fixture repository'
git -C "$CLONE" push -q origin HEAD:refs/heads/main
upstream_tip() { git -C "$UPSTREAM" rev-parse refs/heads/main; }
tip_recipe() { "$STUB_BIN/tip-recipe"; }

change_recipe() { # <version>
  local blob tree next index=$CASE_DIR/recipe-index
  blob=$(printf '{"version":"%s"}\n' "$1" | git -C "$UPSTREAM" hash-object -w --stdin)
  GIT_INDEX_FILE=$index git -C "$UPSTREAM" read-tree refs/heads/main
  GIT_INDEX_FILE=$index git -C "$UPSTREAM" update-index --add --cacheinfo "100644,$blob,.freeside/verify.json"
  tree=$(GIT_INDEX_FILE=$index git -C "$UPSTREAM" write-tree)
  next=$(git -C "$UPSTREAM" commit-tree -p refs/heads/main -m 'Change the recipe' "$tree")
  git -C "$UPSTREAM" update-ref refs/heads/main "$next"
}
# The bundled fixture's required base, the fixture repository's reset
# baseline, which the synthetic upstream never holds.
TEMPLATE_BASE=$(jq -r '.repository.base_sha' "$SCRIPT_DIR/exit-root/passes/fixture/settings.json")

# pin_template <dir> <sha>: sets the template copy's required base.
pin_template() {
  jq --arg b "$2" '.repository.base_sha = $b' "$1/settings.json" >"$1/settings.json.tmp"
  mv "$1/settings.json.tmp" "$1/settings.json"
}

REPO_SLUG=freeasinbird/freeside-review-challenge

# The reviewer's enrolled store, which every case but the enrollment stop
# finds in place.
REVIEW_INPUT=$TMP/review-input
mkdir -p "$REVIEW_INPUT"
printf '{}\n' >"$REVIEW_INPUT/auth.json"

# make_machine <file> <roots_dir> [jq filter]: the example machine file with
# the paths a case needs, then the case's own edit.
make_machine() {
  jq --arg roots "$2" --arg tree "$TREE" --arg clone "$CLONE" --arg r "$REPO_SLUG" --arg review "$REVIEW_INPUT" '
    .exit_root.roots_dir = $roots | .exit_root.listen_host = "100.64.0.9" | .exit_root.port_base = 9100
    | .exit_root.repositories[$r].checkout = $clone
    | .exit_root.second_writer.auth_identity = "claude-second"
    | .settings.agent_tree.checkout = $tree | .settings.agent_tree.auth_identity = "claude-first"
    | .settings.agent_tree.claude_account = "first-account"
    | .settings.review.input_root = $review | .settings.review.auth_snapshot = ($review + "/auth.json")
    | '"${3:-.}" "$REPO/scripts/exit-root/machine.example.json" >"$1"
}

FAKE_HOME=$TMP/home
mkdir -p "$FAKE_HOME"

# run_exit_root [arg...]: runs the script to completion with the stand-ins.
run_exit_root() {
  RC=0
  STUB_DIR=$CASE_DIR PATH="$STUB_BIN:$PATH" HOME=$FAKE_HOME \
    bash "$REPO/scripts/exit-root.sh" "$@" >"$CASE_DIR/stdout" 2>"$CASE_DIR/stderr" || RC=$?
  OUT=$(cat "$CASE_DIR/stdout" "$CASE_DIR/stderr")
}

enroll() {
  local command
  while IFS= read -r command; do
    STUB_DIR=$CASE_DIR PATH="$STUB_BIN:$PATH" bash -c "$command" </dev/null
  done < <(sed -n 's/^approval=claude_enrollment: //p' "$CASE_DIR/stdout")
}

run_enrolled() {
  run_exit_root "$@"
  enroll
  run_exit_root "$@"
}

approve() {
  local command
  command=$(sed -n 's/^approval=//p' "$CASE_DIR/stdout")
  STUB_DIR=$CASE_DIR PATH="$STUB_BIN:$PATH" bash -c "$command"
}

# The deputy settings keys (cmd/freesided/deputy_settings.go): the rendered
# fixture settings carry exactly these, so the template and the example
# machine file together leave none out.
SETTINGS_KEYS='agent_tree.auth_identity agent_tree.auth_volume agent_tree.checkout agent_tree.claude_account
agent_tree.commit agent_tree.cost_owner agent_tree.offer_not_after agent_tree.pricing_revision
agent_tree.review_auth_identity agent_tree.review_cost_owner agent_tree.review_harness agent_tree.terms_basis_date
approved_recipe build.base_build_ref build.dns build.proxy cordon.agent_cli cordon.agent_cli_sha256
cordon.codex_cli cordon.codex_cli_sha256 cordon.projects cordon.protected_roots images.agent_base images.exporter images.review
judgment.claude_bin judgment.claude_sha256 judgment.effort judgment.model judgment.publication_author_prompt
listen manual_submission_config memory_budget_mib prod.app_credentials_dir prod.app_state_dir
prod.installed_daemon prompts.prompt_package prompts.remediation_prompt_package
prompts.specification_prompt_package prompts.vendor_instructions repository.allowed_paths repository.base_ref
repository.base_sha repository.checkout repository.execution_mode repository.project repository.repo
repository.repository_id review.auth_mode review.auth_snapshot review.effort review.input_root review.instructions review.model
seed_root timeouts.writer_stall timeouts.writer_stop version writers.implementer.effort
writers.implementer.model writers.remediator.effort writers.remediator.model writers.specifier.effort
writers.specifier.model'

# -------------------------------------------------------------------- cases
ROOTS=$TMP/roots
MACHINE=$TMP/machine.json
make_machine "$MACHINE" "$ROOTS"
FIX=$ROOTS/fix

CLI='/Users/<you>/.local/bin/claude'
CLI_SHA='<sha256 of agent_cli>'
claude_command() { # <root> <build> <identity> <cost owner> <account> <entry name>
  local command arg
  command="'$1/builds/$2/freesided'"
  for arg in auth add -client claude_code -db "$1/daemon/freeside.db" -state-dir "$1/daemon" -auth-identity "$3" \
    -route anthropic_claude_subscription -cost-owner "$4" -account "$5" -auth-volume "$6" \
    -agent-cli "$CLI" -agent-cli-sha256 "$CLI_SHA" -approved-recipe "$(tip_recipe)"; do
    command+=" '$arg'"
  done
  printf '%s\n' "$command"
}

begin_case "a fresh fixture root stops for the writer's Claude enrollment and runs nothing else"
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" fix
assert_rc 3
assert_eq "$(cat "$CASE_DIR/stdout")" "root=$FIX
api_url=http://100.64.0.9:9100
client=bash $FIX/builds/$SHA1/src/scripts/dev-instance.sh --attach $FIX
approval=claude_enrollment: $(claude_command "$FIX" "$SHA1" claude-first '<writer cost owner>' \
  first-account '<writer credential volume>')" 'stdout at the enrollment stop'
assert_contains 'claude-first: not enrolled'
assert_not_exists "$CASE_DIR/calls.log"
if grep -q "main.version=$SHA1" "$CASE_DIR/go.log" && grep -q "^$FIX/builds/.partial.*/src/daemon |" "$CASE_DIR/go.log"; then
  ok
else
  report_failure "freesided not built stamped from the extracted tree: $(cat "$CASE_DIR/go.log")"
fi
enroll

begin_case "an enrolled root commits its tree and stops at the onboarding approval"
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" fix
assert_rc 3
assert_line "$CASE_DIR/stdout" "root=$FIX"
assert_line "$CASE_DIR/stdout" 'api_url=http://100.64.0.9:9100'
assert_line "$CASE_DIR/stdout" "client=bash $FIX/builds/$SHA1/src/scripts/dev-instance.sh --attach $FIX"
approval=$(sed -n 's/^approval=//p' "$CASE_DIR/stdout")
case $approval in
*" onboard $REPO_SLUG "*"-approve $APPROVAL_DIGEST > $FIX/daemon/onboard-approved.json") ok ;;
*) report_failure "approval is not the approve command: $approval" ;;
esac
if grep -qx -- -approve "$CASE_DIR"/onboard-*.args; then report_failure "the script itself passed -approve"; else ok; fi
assert_line "$CASE_DIR/onboard-1.args" "$REVIEW_DIGEST"
assert_not_exists "$FIX/daemon/composition-manifest.json"
assert_eq "$(jq -r .review_configuration_digest "$FIX/exit-root.json")" "$REVIEW_DIGEST" 'state review digest'
if grep -qx deputy "$CASE_DIR/calls.log"; then report_failure "exit-root started the deputy"; else ok; fi
assert_line "$CASE_DIR/onboard-1.args" '-no-image'
assert_line "$CASE_DIR/onboard-1.args" '-registration-id'
assert_line "$CASE_DIR/onboard-1.args" '-account-id'
assert_eq "$(jq -c .onboarded.repository_authority "$FIX/exit-root.json")" \
  "$(jq -cS '.repository | {repo, repository_id, base_ref, allowed_paths, project}' "$FIX/daemon/settings.json")" \
  'state binds the reviewed repository settings'
assert_line "$CASE_DIR/settings-import.args" /usr/local/bin/container
assert_not_exists "$CASE_DIR/go.log"
settings=$FIX/daemon/settings.json
mode=$(stat -c %a "$settings" 2>/dev/null || stat -f %Lp "$settings" 2>/dev/null || true)
assert_eq "$mode" 600 'settings mode'
tip=$(git -C "$TREE" rev-parse --verify --quiet refs/heads/exit-root/fixture || true)
assert_eq "$(jq -r .tree_commit "$FIX/exit-root.json")" "$tip" 'state tree commit is the branch tip'
assert_eq "$(git -C "$TREE" rev-parse "$tip^")" "$TREE_HEAD" 'tree commit parent'
assert_eq "$(git -C "$TREE" show "$tip:policy/lineup")" \
  "lineup $(cksum <"$FIX/builds/$SHA1/src/prompts/phase-1a/implementer.md" | cut -d' ' -f1) none" 'tree holds the patch'
assert_eq "$(git -C "$TREE" rev-parse HEAD)" "$TREE_HEAD" 'agent-tree HEAD unchanged'
assert_eq "$(git -C "$TREE" symbolic-ref --short HEAD)" main 'agent-tree branch unchanged'
assert_eq "$(git -C "$TREE" status --porcelain)" '?? uncommitted.txt' 'agent-tree working tree unchanged'
prompts=$FIX/builds/$SHA1/src/prompts/phase-1a
expected=$(jq -S -n --slurpfile m "$MACHINE" --slurpfile t "$REPO/scripts/exit-root/passes/fixture/settings.json" \
  --arg root "$FIX" --arg p "$prompts" --arg clone "$CLONE" --arg tip "$tip" --arg base "$(upstream_tip)" \
  --arg recipe "$(tip_recipe)" '
  $m[0].settings * $t[0] * {
    version: "freeside-deputy-settings-v1", listen: "100.64.0.9:9100", seed_root: ($root + "/seed"),
    prompts: {prompt_package: ($p + "/implementer.md"), specification_prompt_package: ($p + "/specifier.md"),
      remediation_prompt_package: ($p + "/remediator.md")},
    repository: {checkout: $clone, base_sha: $base}, agent_tree: {commit: $tip},
    approved_recipe: $recipe}')
assert_eq "$(jq -S . "$settings")" "$expected" 'rendered settings'
keys=$(jq -r '[paths(type != "object") | select(all(.[]; type == "string")) | join(".")] | sort | join(" ")' "$settings")
assert_eq "$keys" "$(tr -s ' \n' '\n' <<<"$SETTINGS_KEYS" | sort | tr '\n' ' ' | sed 's/ $//')" 'settings key set'
assert_eq "$(jq -r .commit_author.app_slug "$FIX/inputs/publication.json")" '<prod App slug>' 'publication commit author'
assert_eq "$(cat "$FIX/inputs/task.md")" 'https://github.com/freeasinbird/freeside-review-challenge/issues/2' 'task input'
FIX_APPROVAL_DIR=$CASE_DIR

begin_case "after the approval, a rerun turns both switches on and is ready"
CASE_DIR_SAVED=$CASE_DIR
CASE_DIR=$FIX_APPROVAL_DIR approve
CASE_DIR=$CASE_DIR_SAVED
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" fix
assert_rc 0
if grep -q '^approval=' "$CASE_DIR/stdout"; then report_failure "ready root printed an approval"; else ok; fi
assert_eq "$(jq -r .recipe_binding.recipe_digest "$FIX/daemon/fake-project.json")" "$(tip_recipe)" 'bound recipe'
if grep -qx auth-prepare "$CASE_DIR/calls.log"; then report_failure "the rerun after the approval ran auth prepare"; else ok; fi
assert_not_exists "$CASE_DIR/routing.args"
assert_not_exists "$CASE_DIR/go.log"
assert_not_exists "$CASE_DIR/onboard-1.args"
assert_line "$CASE_DIR/check-submission.args" "$FIX/inputs/policy.json"
assert_line "$CASE_DIR/stdout" "submit=$FIX/builds/$SHA1/freesided submit -db $FIX/daemon/freeside.db \
-project fixture -task $FIX/inputs/task.md -policy $FIX/inputs/policy.json -publication $FIX/inputs/publication.json \
-work-unit $FIX/inputs/work-unit.json"
assert_contains "ready: start the deputy with $FIX/builds/$SHA1/freesided deputy -root $FIX -listen 100.64.0.9:9100 -prod-daemon /Users/<you>/Applications/Freeside.app/Contents/Resources/freesided -memory-budget-mib 16384, attach a client with the client= command, then run the submit= command once the deputy logs 'ready for submissions'"
assert_line "$CASE_DIR/settings-import.args" "$FIX/daemon/settings.json"
assert_line "$CASE_DIR/settings-import.args" '-update'
assert_line "$CASE_DIR/settings-set.args" 'execution'
assert_line "$CASE_DIR/settings-set.args" 'enabled'

begin_case "a rerun on a new build rebuilds, re-adopts, updates stored settings, and keeps the root, database, and port"
old_tip=$(git -C "$TREE" rev-parse exit-root/fixture)
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
if grep -q "main.version=$SHA2" "$CASE_DIR/go.log"; then ok; else report_failure "no rebuild at the new SHA"; fi
new_tip=$(git -C "$TREE" rev-parse exit-root/fixture)
if [[ "$new_tip" != "$old_tip" && "$(git -C "$TREE" rev-parse "$new_tip^")" == "$old_tip" ]]; then ok; else report_failure "tree not re-adopted on the branch"; fi
assert_eq "$(jq -r '.port, .build, .tree_commit' "$FIX/exit-root.json" | tr '\n' ' ')" "9100 $SHA2 $new_tip " 'state after the rebuild'
assert_eq "$(jq -r .prompts.prompt_package "$FIX/daemon/settings.json")" "$FIX/builds/$SHA2/src/prompts/phase-1a/implementer.md" 'new prompt package'
if [[ -f "$FIX/daemon/freeside.db" ]]; then ok; else report_failure "database gone"; fi
assert_not_exists "$CASE_DIR/onboard-1.args"
assert_line "$CASE_DIR/settings-import.args" '-update'
assert_not_exists "$CASE_DIR/settings-set.args"
assert_line "$CASE_DIR/stdout" 'api_url=http://100.64.0.9:9100'

begin_case "a rerun with nothing changed runs no auth prepare and commits nothing"
old_tip=$(git -C "$TREE" rev-parse exit-root/fixture)
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
if grep -qx auth-prepare "$CASE_DIR/calls.log"; then report_failure "an unchanged rerun ran auth prepare"; else ok; fi
assert_eq "$(git -C "$TREE" rev-parse exit-root/fixture)" "$old_tip" 'tree branch unchanged'
assert_not_exists "$CASE_DIR/go.log"

begin_case "a rerun for another project turns that project's switch on"
jq '.switched_on_project = "earlier-project"' "$FIX/exit-root.json" >"$CASE_DIR/state.json"
cp "$CASE_DIR/state.json" "$FIX/exit-root.json"
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
assert_line "$CASE_DIR/settings-set.args" 'enabled'
assert_line "$CASE_DIR/settings-set.args" 'fixture'
assert_eq "$(jq -r .switched_on_project "$FIX/exit-root.json")" 'fixture' 'switched-on project'

begin_case "a new enrollment runs auth prepare once"
jq '.identities[0].enrollments += [{id: "claude-first/codex", harness_client: "codex", route: "subscription",
  auth_method: "chatgpt", credential_mode: "volume", recorded_at: "enrolled"}]' "$FIX/daemon/fake-enrollments.json" \
  >"$CASE_DIR/enrollments.json"
cp "$CASE_DIR/enrollments.json" "$FIX/daemon/fake-enrollments.json"
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
assert_eq "$(grep -cx auth-prepare "$CASE_DIR/calls.log")" 1 'auth prepare calls after the enrollment'

begin_case "a rerun is refused while something listens on the root's port"
FAKE_LISTENING=9100 run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 2
assert_contains "port 9100 of $FIX is in use"
assert_not_exists "$CASE_DIR/calls.log"

begin_case "a root made for another pass is refused"
run_exit_root --pass seeded-routing --build "$SHA2" --machine "$MACHINE" fix
assert_rc 2
assert_contains 'was made for the "fixture" pass'

begin_case "a root an older version made is refused and left alone"
for edit in 'del(.version)' '.version = "exit-root-v1"'; do
  mkdir -p "$CASE_DIR/roots/old"
  jq "$edit" "$FIX/exit-root.json" >"$CASE_DIR/roots/old/exit-root.json"
  cp "$CASE_DIR/roots/old/exit-root.json" "$CASE_DIR/state-before.json"
  make_machine "$CASE_DIR/machine.json" "$CASE_DIR/roots"
  run_exit_root --pass fixture --build "$SHA2" --machine "$CASE_DIR/machine.json" old
  assert_rc 2
  assert_contains "$CASE_DIR/roots/old was made by an older exit-root.sh"
  if cmp -s "$CASE_DIR/roots/old/exit-root.json" "$CASE_DIR/state-before.json"; then ok; else report_failure "the refused run changed the root"; fi
done
assert_not_exists "$CASE_DIR/calls.log"

begin_case "a new root skips a listening port and a port another root claims"
FAKE_LISTENING=9101 run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" fix-ports
assert_rc 3
assert_eq "$(jq -r .port "$ROOTS/fix-ports/exit-root.json")" 9102 'chosen port'
assert_line "$CASE_DIR/stdout" 'api_url=http://100.64.0.9:9102'

begin_case "a key the template and the machine file both set is refused before the root is created"
M=$CASE_DIR/machine.json
make_machine "$M" "$CASE_DIR/roots" '.settings.repository = {base_ref: "other"}'
run_exit_root --pass fixture --build "$SHA1" --machine "$M" clash
assert_rc 2
assert_contains 'both set: repository.base_ref'
assert_not_exists "$CASE_DIR/roots"
assert_not_exists "$CASE_DIR/go.log"

begin_case "a computed key in the machine file is refused before the root is created"
M=$CASE_DIR/machine.json
make_machine "$M" "$CASE_DIR/roots" '.settings.listen = "127.0.0.1:1"'
run_exit_root --pass fixture --build "$SHA1" --machine "$M" computed
assert_rc 2
assert_contains 'sets keys this script computes: listen'
assert_not_exists "$CASE_DIR/roots"

begin_case "an onboard flag the script sets, or one retired with project images, is refused in every spelling"
M=$CASE_DIR/machine.json
while IFS=$'\t' read -r edit message; do
  make_machine "$M" "$CASE_DIR/roots" "$edit"
  run_exit_root --pass fixture --build "$SHA1" --machine "$M" flags
  assert_rc 2
  assert_contains "$message"
done <<'FLAGS'
.exit_root.onboard_args += ["-approve", "x"]	.exit_root.onboard_args has -approve, which this script sets
.exit_root.onboard_args += ["--no-image=true"]	.exit_root.onboard_args has -no-image, which this script sets
.exit_root.onboard_args += ["-allowed-path", "src/**"]	.exit_root.onboard_args has -allowed-path, which this script sets
.exit_root.onboard_args += ["-base-image", "x"]	.exit_root.onboard_args has -base-image, which retired with project images
.exit_root.onboard_args += ["--dns=192.0.2.1"]	.exit_root.onboard_args has -dns, which retired with project images
.exit_root.repositories[$r].onboard_args += ["-image-name", "x"]	onboard_args has -image-name, which retired with project images
FLAGS
assert_not_exists "$CASE_DIR/roots"
assert_not_exists "$CASE_DIR/go.log"

begin_case "a configuration still set up for project images is refused by name before the root is created"
M=$CASE_DIR/machine.json
while IFS=$'\t' read -r edit message; do
  make_machine "$M" "$CASE_DIR/roots" "$edit"
  run_exit_root --pass fixture --build "$SHA1" --machine "$M" retired
  assert_rc 2
  assert_contains "$message"
done <<'RETIRED'
.exit_root.placeholder = {}	retired with project images: exit_root.placeholder; remove them
.exit_root.rehearsal = {local_registry_port: "5099"}	retired with project images: exit_root.rehearsal; remove them
.settings.images.agent = "x"	retired with project images: images.agent; remove them
.settings.retained_recipes = []	retired with project images: retained_recipes; remove them
del(.settings.cordon)	has a cordon section with agent_cli, agent_cli_sha256, and projects
del(.settings.cordon.projects)	has a cordon section with agent_cli, agent_cli_sha256, and projects
del(.settings.cordon.codex_cli_sha256)	the cordon section must name codex_cli and codex_cli_sha256
del(.settings.images.agent_base)	sets images.agent_base
RETIRED
TPL=$CASE_DIR/ward
cp -R "$REPO/scripts/exit-root/passes/fixture" "$TPL"
jq '.repository.execution_mode = "ward"' "$REPO/scripts/exit-root/passes/fixture/settings.json" >"$TPL/settings.json"
make_machine "$M" "$CASE_DIR/roots"
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$M" ward
assert_rc 2
assert_contains 'repository.execution_mode is "ward"'
jq '.agent_tree.review_harness = ""' "$REPO/scripts/exit-root/passes/fixture/settings.json" >"$TPL/settings.json"
make_machine "$M" "$CASE_DIR/roots" 'del(.settings.cordon.codex_cli)'
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$M" ward
assert_rc 2
assert_contains 'the cordon section must name codex_cli and codex_cli_sha256'
assert_not_exists "$CASE_DIR/roots"
assert_not_exists "$CASE_DIR/go.log"

begin_case "a root under a supervised state root is refused and nothing is created"
M=$CASE_DIR/machine.json
SUPERVISED="$FAKE_HOME/Library/Application Support/Freeside Dev/roots"
make_machine "$M" "$SUPERVISED"
run_exit_root --pass fixture --build "$SHA1" --machine "$M" sup
assert_rc 2
assert_contains 'resolves under the dev state root'
assert_not_exists "$FAKE_HOME/Library"
assert_not_exists "$CASE_DIR/go.log"

begin_case "an installation intent stops for the installation, then resumes with -resume"
FAKE_ONBOARD_MODE=pending run_enrolled --pass fixture --build "$SHA1" --machine "$MACHINE" pending
assert_rc 3
assert_contains 'approval=complete the GitHub App installation for freeasinbird/freeside-review-challenge at https://github.com/apps/fake/installations/new'
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" pending
assert_rc 3
assert_line "$CASE_DIR/onboard-2.args" '-resume'
assert_line "$CASE_DIR/onboard-2.args" "$REVIEW_DIGEST"
case $(sed -n 's/^approval=//p' "$CASE_DIR/stdout") in
*" -resume -approve $APPROVAL_DIGEST "*) ok ;;
*) report_failure "the approve command lacks -resume" ;;
esac
# Once a review is recorded, a rerun stops for its approval without
# reviewing, but --replace-intent reviews again under a new intent.
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" --replace-intent pending
assert_rc 3
assert_line "$CASE_DIR/onboard-3.args" '-replace-intent'
assert_contains 'rerun this command without --replace-intent'
# The new intent voided the recorded review, so a plain rerun reviews again
# rather than reprinting the old approval.
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" pending
assert_rc 3
assert_line "$CASE_DIR/onboard-4.args" '-resume'

begin_case "an approval that ran but did not complete reviews again instead of reprinting it"
FAKE_ONBOARD_MODE=pending run_enrolled --pass fixture --build "$SHA1" --machine "$MACHINE" failed
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" failed
assert_rc 3
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" failed
assert_rc 3
assert_not_exists "$CASE_DIR/onboard-3.args"
FAKE_ONBOARD_MODE=failed-approval approve >/dev/null 2>&1 || true
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" failed
assert_rc 3
assert_line "$CASE_DIR/onboard-4.args" '-resume'

begin_case "an expired intent's failed resume names --replace-intent, which opens a new intent"
FAKE_ONBOARD_MODE=expired run_enrolled --pass fixture --build "$SHA1" --machine "$MACHINE" expired
assert_rc 3
FAKE_ONBOARD_MODE=expired run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" expired
assert_rc 1
assert_line "$CASE_DIR/onboard-2.args" '-resume'
assert_contains 'rerun this command with --replace-intent'
FAKE_ONBOARD_MODE=expired run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" --replace-intent expired
assert_rc 3
assert_line "$CASE_DIR/onboard-3.args" '-replace-intent'
if grep -qx -- -resume "$CASE_DIR/onboard-3.args"; then
  report_failure "--replace-intent still passed -resume"
else
  ok
fi

begin_case "another root's pending intent names -replace-intent without the --replace-intent hint"
FAKE_ONBOARD_MODE=foreign run_enrolled --pass fixture --build "$SHA1" --machine "$MACHINE" foreign
assert_rc 1
assert_not_contains 'rerun this command with --replace-intent'

begin_case "a missing reviewer store stops before the first start with the enrollment commands, then resumes"
M=$CASE_DIR/machine.json
UNENROLLED=$CASE_DIR/review-input
make_machine "$M" "$CASE_DIR/roots" '.settings.review.input_root = "'"$UNENROLLED"'"
  | .settings.review.auth_snapshot = "'"$UNENROLLED/auth.json"'"'
run_enrolled --pass fixture --build "$SHA1" --machine "$M" unenrolled
assert_rc 3
UNROOT=$CASE_DIR/roots/unenrolled
assert_line "$CASE_DIR/stdout" "root=$UNROOT"
approval=$(sed -n 's/^approval=codex_enrollment: //p' "$CASE_DIR/stdout")
case $approval in
*"CODEX_HOME=$UNROOT/codex-login codex login"*"enroll-codex -db $UNROOT/daemon/freeside.db -project fixture "*"-input-file $UNROOT/codex-login/auth.json -auth-store-root $UNENROLLED -auth-store $UNENROLLED/auth.json "*) ok ;;
*) report_failure "approval is not the enrollment commands: $(cat "$CASE_DIR/stdout")" ;;
esac
assert_not_contains 'approved-recipe'
if grep -qx auth-prepare "$CASE_DIR/calls.log" 2>/dev/null; then report_failure "the stop ran auth prepare"; else ok; fi
assert_not_exists "$UNENROLLED/auth.json"
mkdir -p "$UNENROLLED"
printf '{}\n' >"$UNENROLLED/auth.json"
run_exit_root --pass fixture --build "$SHA1" --machine "$M" unenrolled
assert_rc 3
if grep -qx auth-prepare "$CASE_DIR/calls.log"; then ok; else report_failure "the rerun with the store did not run auth prepare"; fi
assert_not_contains 'codex_enrollment'
case $(sed -n 's/^approval=//p' "$CASE_DIR/stdout") in
*" onboard $REPO_SLUG "*"-approve $APPROVAL_DIGEST "*) ok ;;
*) report_failure "the rerun did not go on to the onboarding approval: $(cat "$CASE_DIR/stdout")" ;;
esac

begin_case "a failed auth prepare stops before onboarding"
FAKE_PREPARE_MODE=fail run_enrolled --pass fixture --build "$SHA1" --machine "$MACHINE" prepare-fails
assert_rc 1
assert_contains 'auth prepare failed'
assert_not_exists "$CASE_DIR/onboard-1.args"

begin_case "a stored token that doesn't match, and a Claude reviewer on its own identity, stop for enrollment"
TPL=$CASE_DIR/claude-review
cp -R "$REPO/scripts/exit-root/passes/fixture" "$TPL"
jq '.agent_tree.review_harness = "claude_code"' "$REPO/scripts/exit-root/passes/fixture/settings.json" >"$TPL/settings.json"
M=$CASE_DIR/machine.json
make_machine "$M" "$ROOTS" '.settings.agent_tree.review_auth_identity = "claude-review"
  | .settings.review.auth_snapshot = "/nonexistent/auth.json"'
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$M" tokens
assert_rc 3
TOKENS=$ROOTS/tokens
assert_line "$CASE_DIR/stdout" "approval=claude_enrollment: $(claude_command "$TOKENS" "$SHA1" claude-review '<review cost owner>' \
  '<review account>' '<host entry name>')"
assert_eq "$(grep -c '^approval=claude_enrollment: ' "$CASE_DIR/stdout")" 2 'one approval per login'
enroll
jq '.tokens |= map(if .enrollment_id == "claude-first/claude_code" then .state = "not_matching" else . end)' \
  "$TOKENS/daemon/fake-tokens.json" >"$CASE_DIR/tokens.json"
cp "$CASE_DIR/tokens.json" "$TOKENS/daemon/fake-tokens.json"
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$M" tokens
assert_rc 3
assert_contains 'claude-first: not_matching'
assert_eq "$(grep -c '^approval=' "$CASE_DIR/stdout")" 1 'only the login that needs it'
assert_not_contains 'codex_enrollment'
if grep -qx auth-prepare "$CASE_DIR/calls.log"; then report_failure "the stop ran auth prepare"; else ok; fi
enroll
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$M" tokens
assert_rc 3
assert_not_contains 'claude_enrollment'
assert_contains " onboard $REPO_SLUG "

begin_case "a token store that can't be read fails and asks for no enrollment"
FAKE_HOST_TOKENS_FAILS=1 run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 1
assert_contains 'open the token store: fake'
assert_not_contains 'approval='

begin_case "the seeded-routing overlay adds the second writer, routing, and pool limits"
run_exit_root --pass seeded-routing --build "$SHA1" --machine "$MACHINE" seeded
assert_rc 3
SEEDED=$ROOTS/seeded
assert_contains 'claude-first: not enrolled'
assert_contains 'claude-second: not enrolled'
enroll
run_exit_root --pass seeded-routing --build "$SHA1" --machine "$MACHINE" seeded
assert_rc 3
assert_eq "$(jq -c .agent_tree.second_writer "$SEEDED/daemon/settings.json")" "$(jq -c .exit_root.second_writer "$MACHINE")" 'second writer'
assert_eq "$(jq -r .repository.project "$SEEDED/daemon/settings.json")" fixture 'fixture settings inherited'
if git -C "$TREE" rev-parse --verify --quiet exit-root/seeded-routing >/dev/null; then ok; else report_failure "no seeded-routing tree branch"; fi
approve
run_exit_root --pass seeded-routing --build "$SHA1" --machine "$MACHINE" seeded
assert_rc 0
assert_line "$CASE_DIR/routing.args" 'specifier=claude-second/claude_code,claude-first/claude_code'
assert_line "$CASE_DIR/routing.args" 'implementer=claude-second/claude_code,claude-first/claude_code'
assert_line "$CASE_DIR/routing.args" "$(jq -r .tree_commit "$SEEDED/exit-root.json")"
assert_line "$CASE_DIR/pool.args" 'identity:claude-first'
assert_line "$CASE_DIR/pool.args" 'identity:claude-second'
next=$(sed -n 's/^next=//p' "$CASE_DIR/stdout")
case $next in
*"auth seed-exhausted -db $SEEDED/daemon/freeside.db -pool identity:claude-second -window five_hour -model claude-haiku-5-5 -resets-at"*) ok ;;
*) report_failure "next is not the seed command: $next" ;;
esac

begin_case "a tree branch checked out in a worktree is refused, not moved"
git -C "$TREE" worktree add -q "$TMP/seeded-worktree" exit-root/seeded-routing
held_tip=$(git -C "$TREE" rev-parse exit-root/seeded-routing)
run_exit_root --pass seeded-routing --build "$SHA2" --machine "$MACHINE" seeded
assert_rc 2
assert_contains 'exit-root/seeded-routing is checked out in a worktree'
assert_eq "$(git -C "$TREE" rev-parse exit-root/seeded-routing)" "$held_tip" 'checked-out branch kept'
git -C "$TREE" worktree remove "$TMP/seeded-worktree"

begin_case "a scenario pass runs the build's dev-instance.sh on a retained root and a picked port"
run_exit_root --pass scenario:quota-park --build "$SHA1" --machine "$MACHINE" park
assert_rc 0
SCEN=$ROOTS/park
port=$(jq -r .port "$SCEN/exit-root.json")
assert_line "$CASE_DIR/dev-instance.args" '--daemon-only'
assert_line "$CASE_DIR/dev-instance.args" 'quota-park'
assert_line "$CASE_DIR/dev-instance.args" "$SCEN/instance"
assert_line "$CASE_DIR/dev-instance.args" "100.64.0.9:$port"
assert_line "$CASE_DIR/stdout" "root=$SCEN/instance"
assert_contains "approval=approve the quota-park scenario's specification in a paired client"
assert_not_exists "$CASE_DIR/go.log"
if [[ "$port" != 9100 ]]; then ok; else report_failure "scenario took a claimed port"; fi
run_exit_root --pass scenario:quota-park --build "$SHA1" --machine "$MACHINE" park
assert_rc 2
assert_contains 'single-use'

begin_case "a second tree commit succeeds when the checkout's HEAD and working tree hold other policy files"
OP_TREE=$TMP/operator-tree
git_q init "$OP_TREE"
mkdir -p "$OP_TREE/policy"
printf 'operator lineup\n' >"$OP_TREE/policy/lineup"
git_q -C "$OP_TREE" add -A
git_q -C "$OP_TREE" commit -m 'Operator lineup'
printf 'operator lineup, edited\n' >"$OP_TREE/policy/lineup"
M=$CASE_DIR/machine.json
make_machine "$M" "$ROOTS" ".settings.agent_tree.checkout = \"$OP_TREE\""
run_enrolled --pass fixture --build "$SHA1" --machine "$M" optree
assert_rc 3
run_exit_root --pass fixture --build "$SHA2" --machine "$M" optree
assert_rc 3
tip=$(git -C "$OP_TREE" rev-parse --verify --quiet refs/heads/exit-root/fixture || true)
assert_eq "$(git -C "$OP_TREE" log --format=%s exit-root/fixture | grep -c 'Adopt the fixture exit-root tree')" 2 'adopt commits'
assert_eq "$(jq -r .tree_commit "$ROOTS/optree/exit-root.json")" "$tip" 'state tree commit follows the branch'
assert_eq "$(git -C "$OP_TREE" show "$tip:policy/lineup")" \
  "lineup $(cksum <"$ROOTS/optree/builds/$SHA2/src/prompts/phase-1a/implementer.md" | cut -d' ' -f1) none" 'tree holds the second patch'
assert_eq "$(git -C "$OP_TREE" status --porcelain)" ' M policy/lineup' 'operator checkout unchanged'

begin_case "a moved review configuration re-onboards with the new digest, and a rerun before its approval stops for it"
TPL=$TMP/moves-template
cp -R "$REPO/scripts/exit-root/passes/fixture" "$TPL"
run_enrolled --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 3
approve
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 0
NEW_DIGEST="sha256:$(printf '7%.0s' $(seq 1 64))"
edit_template() { # <jq filter>
  jq "$1" "$TPL/settings.json" >"$CASE_DIR/t.json"
  mv "$CASE_DIR/t.json" "$TPL/settings.json"
}
edit_template '.writers.implementer.effort = "medium"'
export FAKE_PREPARE_DIGEST=$NEW_DIGEST
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 3
assert_contains 'the review configuration changed since the last review'
assert_line "$CASE_DIR/onboard-3.args" "$NEW_DIGEST"
assert_not_exists "$ROOTS/moves/daemon/onboard-approved.json"
first_approval=$(sed -n 's/^approval=//p' "$CASE_DIR/stdout")
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 3
assert_not_exists "$CASE_DIR/onboard-4.args"
assert_eq "$(sed -n 's/^approval=//p' "$CASE_DIR/stdout")" "$first_approval" 'stored approval command'
approve
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 0

begin_case "a changed allowed path reviews again"
edit_template '.repository.allowed_paths += ["docs/**"]'
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 3
assert_contains "the project's repository settings changed since the last review"
assert_exists "$CASE_DIR/onboard-1.args"
approve
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 0

begin_case "a failed review keeps the approval, and a rerun reviews at once"
APPROVED=$ROOTS/moves/daemon/onboard-approved.json
cp "$APPROVED" "$CASE_DIR/approved-before.json"
superseded() { find "$ROOTS/moves/daemon" -name 'onboard-approved.superseded-*' | wc -l | tr -d ' '; }
superseded_before=$(superseded)
edit_template '.repository.allowed_paths += ["lib/**"]'
FAKE_ONBOARD_MODE=review-fails run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 1
assert_contains 'audit workflows: fake'
if cmp -s "$APPROVED" "$CASE_DIR/approved-before.json"; then ok; else report_failure "the failed review moved or changed the approval"; fi
assert_eq "$(superseded)" "$superseded_before" 'superseded approvals after a failed review'

begin_case "a review that carries the approval forward goes on without an approval"
FAKE_ONBOARD_MODE=carry run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 0
if grep -q '^approval=' "$CASE_DIR/stdout"; then report_failure "a carried review printed an approval"; else ok; fi
if grep -qx -- -approve "$CASE_DIR/onboard-1.args"; then report_failure "the script itself passed -approve"; else ok; fi
assert_eq "$(jq -r .carried "$APPROVED")" true 'carried review is the approval'
rm "$CASE_DIR/onboard-1.args"
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 0
assert_not_exists "$CASE_DIR/onboard-1.args"

unset FAKE_PREPARE_DIGEST

begin_case "a recipe that changes before the approval refuses it, and a rerun imports the new one and reviews again"
run_enrolled --pass fixture --build "$SHA1" --machine "$MACHINE" late
assert_rc 3
OLD_RECIPE=$(tip_recipe)
change_recipe before-approval
if approve >"$CASE_DIR/approve.out" 2>&1; then report_failure "the approval bound a recipe no import stored"; else ok; fi
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" late
assert_rc 3
assert_contains 'the approval command ran but did not complete'
assert_eq "$(jq -r .approved_recipe "$ROOTS/late/daemon/settings.json")" "$(tip_recipe)" "approved recipe follows the tip's"
if [[ "$(tip_recipe)" != "$OLD_RECIPE" ]]; then ok; else report_failure "the recipe did not change"; fi
approve
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" late
assert_rc 0

begin_case "the base ref and its recipe moving after an approval renders the new tip with no review and no auth prepare"
# Settle the root at the current tip, then move only the tip.
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
"$STUB_BIN/advance-upstream"
BOUND_RECIPE=$(jq -r .recipe_binding.recipe_digest "$FIX/daemon/fake-project.json")
change_recipe after-approval
mv "$CASE_DIR/calls.log" "$CASE_DIR/calls-settle.log"
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
assert_not_exists "$CASE_DIR/onboard-1.args"
if grep -qx auth-prepare "$CASE_DIR/calls.log"; then report_failure "a moved tip alone ran auth prepare"; else ok; fi
assert_eq "$(jq -r .repository.base_sha "$FIX/daemon/settings.json")" "$(upstream_tip)" 'deputy renders the fetched tip'
assert_eq "$(jq -r .approved_recipe "$FIX/daemon/settings.json")" "$BOUND_RECIPE" 'the bound recipe stays approved'
if [[ "$(tip_recipe)" != "$BOUND_RECIPE" ]]; then ok; else report_failure "the tip's recipe did not change"; fi
if git -C "$CLONE" cat-file -e "$(upstream_tip)^{commit}" 2>/dev/null; then ok; else report_failure "the checkout lacks the fetched tip"; fi

begin_case "a required base that differs from the fetched tip is refused, on a new root and a rerun"
# The bundled fixture, unreset: its required base isn't the upstream's tip.
TPL=$CASE_DIR/unreset
cp -R "$SCRIPT_DIR/exit-root/passes/fixture" "$TPL"
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" unreset
assert_rc 2
assert_contains "requires repository.base_sha $TEMPLATE_BASE, but main's tip in $CLONE is $(upstream_tip)"
assert_not_exists "$ROOTS/unreset"
assert_not_exists "$CASE_DIR/go.log"
pin_template "$TPL" 1111111111111111111111111111111111111111
cp "$FIX/daemon/settings.json" "$CASE_DIR/settings-before.json"
cp "$FIX/exit-root.json" "$CASE_DIR/state-before.json"
run_exit_root --pass fixture --template "$TPL" --build "$SHA2" --machine "$MACHINE" fix
assert_rc 2
assert_contains "requires repository.base_sha 1111111111111111111111111111111111111111, but main's tip"
if cmp -s "$FIX/daemon/settings.json" "$CASE_DIR/settings-before.json" &&
  cmp -s "$FIX/exit-root.json" "$CASE_DIR/state-before.json"; then ok; else report_failure "the refused rerun changed the root"; fi
assert_not_exists "$CASE_DIR/calls.log"

begin_case "a failed fetch of the base ref stops with git's error and creates no root"
BROKEN=$CASE_DIR/broken-clone
git clone -q "$UPSTREAM" "$BROKEN" 2>/dev/null
git -C "$BROKEN" remote set-url origin "$CASE_DIR/missing.git"
M=$CASE_DIR/machine.json
make_machine "$M" "$CASE_DIR/roots" ".exit_root.repositories[\"$REPO_SLUG\"].checkout = \"$BROKEN\""
run_exit_root --pass fixture --build "$SHA1" --machine "$M" nofetch
assert_rc 1
assert_contains "could not fetch main from origin in $BROKEN"
assert_contains 'missing.git'
assert_not_exists "$CASE_DIR/roots"
assert_not_exists "$CASE_DIR/go.log"

begin_case "a base tip with no verification recipe stops and creates no root"
BARE=$CASE_DIR/no-recipe.git
git_q init --bare "$BARE"
git clone -q "$BARE" "$CASE_DIR/no-recipe" 2>/dev/null
git_q -C "$CASE_DIR/no-recipe" commit --allow-empty -m 'Start with no recipe'
git -C "$CASE_DIR/no-recipe" push -q origin HEAD:refs/heads/main
M=$CASE_DIR/machine.json
make_machine "$M" "$CASE_DIR/roots" ".exit_root.repositories[\"$REPO_SLUG\"].checkout = \"$CASE_DIR/no-recipe\""
run_exit_root --pass fixture --build "$SHA1" --machine "$M" norecipe
assert_rc 1
assert_contains 'has no readable .freeside/verify.json'
assert_not_exists "$CASE_DIR/roots"
assert_not_exists "$CASE_DIR/go.log"

begin_case "usage errors and an unknown pass create nothing"
run_exit_root --pass fixture --machine "$MACHINE" nobuild
assert_rc 2
assert_contains 'usage: exit-root.sh'
run_exit_root --pass nope --build "$SHA1" --machine "$MACHINE" nope
assert_rc 2
assert_contains 'no pass directory'
assert_not_exists "$ROOTS/nope"
run_exit_root --pass fixture --build deadbeef --machine "$MACHINE" badsha
assert_rc 2
assert_contains 'is not a commit'
assert_not_exists "$ROOTS/badsha"

# --------------------------------------------------------------- rehearsal
REAL_TPL=$TMP/real-template
cp -R "$REPO/scripts/exit-root/passes/fixture" "$REAL_TPL"
RROOTS=$TMP/rehearsal-roots
RMACHINE=$TMP/rehearsal-machine.json
make_machine "$RMACHINE" "$RROOTS"
run_rehearsal() { # <name> [machine] [extra arg...]
  local n=$1 m=${2:-$RMACHINE}
  shift
  [[ $# -eq 0 ]] || shift
  run_exit_root --rehearse --pass real --template "$REAL_TPL" --build "$SHA1" --machine "$m" "$@" "$n"
}

begin_case "a rehearsal checks the submit inputs on the rendered settings and runs nothing else"
run_rehearsal rh
assert_rc 0
RH=$RROOTS/rh
assert_eq "$(cat "$CASE_DIR/stdout")" "root=$RH
rehearsal=passed" 'rehearsal stdout'
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/calls.log")" 'check-submission ' 'rehearsal calls'
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/check-submission.args")" "-root $RH -task $RH/inputs/task.md \
-policy $RH/inputs/policy.json -publication $RH/inputs/publication.json -work-unit $RH/inputs/work-unit.json " \
  'the input check reads the rendered inputs'
assert_eq "$(jq -r '.writers.implementer.model, .review.model, .repository.base_sha, .approved_recipe' "$RH/daemon/settings.json" | tr '\n' ' ')" \
  "claude-haiku-5-5 gpt-6-luna $(upstream_tip) $(tip_recipe) " 'the template lineup at the fetched tip'
assert_eq "$(jq -r .rehearsal "$RH/exit-root.json")" true 'state records the rehearsal'
assert_not_exists "$RH/daemon/freeside.db"

begin_case "a rehearsal root is single-use, and no deputy pass resumes it"
cp "$RH/exit-root.json" "$CASE_DIR/state-before.json"
run_rehearsal rh
assert_rc 2
assert_contains 'a rehearsal root is single-use, so name a new root'
run_exit_root --pass real --template "$REAL_TPL" --build "$SHA1" --machine "$RMACHINE" rh
assert_rc 2
assert_contains "$RH is a rehearsal root, which is single-use"
if cmp -s "$RH/exit-root.json" "$CASE_DIR/state-before.json"; then ok; else report_failure "a refused run changed the rehearsal root"; fi
assert_not_exists "$CASE_DIR/calls.log"
assert_not_exists "$CASE_DIR/go.log"

begin_case "a template whose policy submit would refuse fails the rehearsal"
BAD_TPL=$CASE_DIR/incomplete-template
cp -R "$REAL_TPL" "$BAD_TPL"
jq '[.[] | select(.key != "specification.max_iterations" and .key != "budgets.stage_active_time")]' \
  "$REAL_TPL/policy.json" >"$BAD_TPL/policy.json"
run_exit_root --rehearse --pass real --template "$BAD_TPL" --build "$SHA1" --machine "$RMACHINE" rh-bad-inputs
assert_rc 2
assert_contains 'specification policy key is missing: specification.max_iterations'
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/calls.log")" 'check-submission ' 'calls after refused inputs'
assert_not_contains 'rehearsal=passed'

begin_case "a missing Codex reviewer store stops the rehearsal with the enrollment commands"
M=$CASE_DIR/machine.json
# shellcheck disable=SC2016 # $review is jq's
make_machine "$M" "$RROOTS" '.settings.review.auth_snapshot = ($review + "/missing.json")'
run_rehearsal rh-no-review "$M"
assert_rc 3
assert_contains 'approval=codex_enrollment: '
assert_not_contains 'rehearsal=passed'
assert_eq "$(grep -c '^root=' "$CASE_DIR/stdout" || true)" 1 'root= lines'
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/calls.log")" 'check-submission ' 'calls after the enrollment stop'

begin_case "rehearsal refusals exit 2 and create nothing"
run_exit_root --rehearse --pass real --build "$SHA1" --machine "$RMACHINE" rh-no-template
assert_rc 2
assert_contains '--rehearse needs --template'
run_exit_root --rehearse --pass scenario:review-challenge --build "$SHA1" --machine "$RMACHINE" rh-scenario
assert_rc 2
assert_contains '--rehearse does not apply to a scenario pass'
run_rehearsal rh-replace "$RMACHINE" --replace-intent
assert_rc 2
assert_contains '--replace-intent does not apply'
for n in rh-no-template rh-scenario rh-replace; do
  assert_not_exists "$RROOTS/$n"
  assert_not_exists "$ROOTS/$n"
done
assert_not_exists "$CASE_DIR/go.log"
assert_not_exists "$CASE_DIR/calls.log"

echo
echo "passed $pass assertion(s), failed $fail"
if [ "$fail" -gt 0 ]; then
  exit 1
fi
