#!/usr/bin/env bash
# test-exit-root.sh — regression suite for exit-root.sh.
#
# Builds a synthetic repository under a temp directory holding exit-root.sh,
# its templates, and two commits whose implementer prompt differs, so a
# rerun on the second commit is a prompt-package change. A stand-in `go`
# writes a fake freesided whose subcommands agree with each other: `deputy`
# emits a tree patch derived from the settings' prompt package and second
# writer, reports a mismatch until agent_tree.commit holds that tree, and,
# as the real one does, writes its composition manifest before it serves
# and removes it on every stop, clean or not, and records the settings'
# identities where `auth list` reads them; `prelaunch` derives
# first_missing from the same tree, a trust marker that `onboard -approve`
# writes, and the image and recipe that approval prints;
# `check-submission` refuses a policy without the two specification-policy
# keys #3208's template lacked; `routing`, `check-submission`,
# `set-pool-limit`, and `probe-lineup` record their arguments, and
# `probe-lineup` also stamps the enrollments as model discovery does;
# `onboard` refuses a review whose -commit isn't the tip of a bare
# upstream's main, which the repository checkout clones and
# `advance-upstream` moves, and applies an approval at that tip when its
# -source checkout has fetched it, naming the tip in image_request.
# A stand-in freeside-project-image, which the `go` stand-in writes for a
# `-o .../freeside-project-image` build, records its arguments and recipe
# and prints a ProjectImage, or fails as a recipe command run as root does;
# asked to reuse, it reuses when its -db already exists.
# A stand-in `lsof` reports the ports a case lists as listening. The
# synthetic repository's dev-instance.sh is a stand-in too, since
# test-dev-instance.sh covers the real one.
#
# The cases cover the settings rendering from the fixture template (every
# fixture-table value and the machine file, nothing else), the tree commit on
# its own branch and a later one against a checkout whose policy files
# differ, the stop at the onboarding approval and the resume after it, a
# review that carries the approval forward with no stop, the
# installation-intent stop, the reviewer-enrollment stop before the first
# start and the resume once the store exists, the rerun on a new build or a
# new enrollment, the serve wait, the review at the base ref's tip fetched
# just before it (after a template pin moved to the tip, and after a deputy
# start that moved the tip), a root recorded before the template's pin was
# kept, a root whose state predates the onboarded record reviewing again,
# the base ref moving alone rendering the new tip with no review and no
# deputy start, a required base that differs from the fetched tip (at the
# start, and after a deputy start moved the tip), a failed
# fetch, a review refused at a moved tip keeping the approval, an approval
# run after the tip moved applying at the tip, the re-onboarding after a
# moved review configuration, the re-pin of a newer approval's image, the
# withheld ready while no recorded image serves the tip, the submit line,
# port selection, the seeded-routing overlay, the scenario pass, the
# refusals that create nothing, the production rig lease another root holds
# refused before the fetch while this root's own lease, a rehearsal, and a
# scenario go on, and the rehearsal (--rehearse): its exact
# call sequence, the builder's allowlisted flags and own registry port, the
# tip's recipe, the built image in the probed settings, its single-use
# root, a failed build, a failed probe, the submit-input check refusing a
# template whose policy lacks the keys submit requires (#4004) and a build
# without that check, both before any spend, the reviewer-enrollment and
# reviewer-renewal stops before the image build, a reviewer check that
# fails otherwise, image reuse from the rehearsal catalog (a second
# rehearsal reusing, a builder-source change getting a new catalog, and
# --rebuild-image), and its refusals that create nothing.
#
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
# No case reads the real account's production rig lease.
export EXIT_ROOT_RIG_LEASE_ROOT=$TMP/rig-locks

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
FAKE_IMAGE="registry.test/fixture@sha256:$(printf 'b%.0s' $(seq 1 64))"
FAKE_IMAGE2="registry.test/fixture@sha256:$(printf '9%.0s' $(seq 1 64))"
FAKE_RECIPE="sha256:$(printf 'c%.0s' $(seq 1 64))"
FAKE_RECIPE2="sha256:$(printf '8%.0s' $(seq 1 64))"
REVIEW_DIGEST="sha256:$(printf 'd%.0s' $(seq 1 64))"
APPROVAL_DIGEST="sha256:$(printf 'a%.0s' $(seq 1 64))"
export FAKE_IMAGE FAKE_IMAGE2 FAKE_RECIPE FAKE_RECIPE2 REVIEW_DIGEST APPROVAL_DIGEST

cat >"$STUB_BIN/go" <<'GO_STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s | %s\n' "$PWD" "$*" >>"${STUB_DIR:?}/go.log"
out=''
while [[ $# -gt 0 ]]; do
  [[ "$1" != -o ]] || out=$2
  shift
done
case $out in
*/freeside-project-image) cp "${FAKE_PROJECT_IMAGE:?}" "$out" ;;
*) cp "${FAKE_FREESIDED:?}" "$out" ;;
esac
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
# advance-upstream: merges another change into the upstream's main, as a
# PR landing on the real base ref does.
cat >"$STUB_BIN/advance-upstream" <<'ADVANCE_STUB'
#!/usr/bin/env bash
set -euo pipefail
next=$(git -C "${FAKE_UPSTREAM:?}" commit-tree -p refs/heads/main -m 'Land another change' 'refs/heads/main^{tree}')
git -C "$FAKE_UPSTREAM" update-ref refs/heads/main "$next"
ADVANCE_STUB
chmod +x "$STUB_BIN/go" "$STUB_BIN/lsof" "$STUB_BIN/advance-upstream"

FAKE_FREESIDED=$TMP/fake-freesided
export FAKE_FREESIDED
# A fake freeside-project-image: records its arguments and the recipe it was
# given, fails as a recipe command run as root does when a case asks, and
# otherwise prints a ProjectImage naming FAKE_REHEARSAL_IMAGE. With
# -reuse-if-admissible it ends stderr with image_source=reused when its -db
# exists, as a catalog an earlier rehearsal recorded in, and with
# image_source=built otherwise; every success creates the -db.
FAKE_PROJECT_IMAGE=$TMP/fake-project-image
FAKE_REHEARSAL_IMAGE="127.0.0.1:5099/freeside-project@sha256:$(printf '7%.0s' $(seq 1 64))"
export FAKE_PROJECT_IMAGE FAKE_REHEARSAL_IMAGE
cat >"$FAKE_PROJECT_IMAGE" <<'FAKE_BUILDER'
#!/usr/bin/env bash
set -euo pipefail
printf 'freeside-project-image\n' >>"${STUB_DIR:?}/calls.log"
printf '%s\n' "$@" >"$STUB_DIR/project-image.args"
recipe=''
db=''
reuse=false
while [[ $# -gt 0 ]]; do
  case $1 in
  -recipe) recipe=$2 ;;
  -db) db=$2 ;;
  -reuse-if-admissible) reuse=true ;;
  esac
  shift
done
cp "$recipe" "$STUB_DIR/project-image.recipe"
if [[ -n "${FAKE_BUILD_FAILS:-}" ]]; then
  echo 'project image: recipe command "go test ./..." failed as root: fake HOME-dependent test' >&2
  exit 1
fi
jq -n --arg i "$FAKE_REHEARSAL_IMAGE" '{image_ref: $i, recipe_digest: "sha256:fake"}'
if [[ "$reuse" == true && -e "$db" ]]; then
  echo 'image_source=reused' >&2
  exit 0
fi
touch "$db"
[[ "$reuse" == false ]] || echo 'image_source=built' >&2
FAKE_BUILDER
chmod +x "$FAKE_PROJECT_IMAGE"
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

# prelaunch_tree_ok <root>: what the real prelaunch checks, the commit
# against the patch the last deputy start wrote, not against the settings,
# so a prompt change since that start goes unseen.
prelaunch_tree_ok() {
  local have patch=$1/daemon/agent-tree.patch
  have=$(tree_at_commit "$1/daemon/settings.json")
  [[ -n "$have" ]] || return 1
  [[ ! -f "$patch" ]] || [[ "$(sed -n 's/^+lineup/lineup/p' "$patch")" == "$have" ]]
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
prelaunch)
  root=$(flag -root "$@")
  settings=$root/daemon/settings.json
  printf '%s\n' "$@" >"$STUB_DIR/prelaunch.args"
  missing=null
  if ! prelaunch_tree_ok "$root" || [[ ! -f "$root/daemon/freeside.db" ]]; then
    missing=agent_tree
  elif [[ "$(cat "$root/daemon/fake-trust" 2>/dev/null)" != "$REVIEW_DIGEST" ]]; then
    missing=trust_profile
  elif [[ "$(jq -r '.images.agent' "$settings")" != "$FAKE_IMAGE" &&
    "$(jq -r '.images.agent' "$settings")" != "$FAKE_IMAGE2" ]]; then
    # Either approved image passes, so a stale one goes unseen, as a real
    # image that still exists does.
    missing=project_image
  elif [[ "$(jq -r '.approved_recipe' "$settings")" != "$FAKE_RECIPE" &&
    "$(jq -r '.approved_recipe' "$settings")" != "$FAKE_RECIPE2" ]]; then
    missing=approved_recipe
  fi
  # A deputy-owned card holds admission until the case's deputy has
  # started FAKE_CARD_STARTS times, as a start whose checks pass closes it.
  card=false
  if [[ "$missing" == null && "${FAKE_PRELAUNCH_MODE:-}" == deputy-card ]] &&
    (($(grep -cx deputy "$STUB_DIR/calls.log" || true) < FAKE_CARD_STARTS)); then
    card=true
  fi
  passed=false
  [[ "$missing" != null || "${FAKE_PRELAUNCH_MODE:-}" == fail || "$card" == true ]] || passed=true
  # Mode image-pending passes, as readiness does, with preflight's
  # implementer_image wording for a base no recorded image serves.
  pending=false
  [[ "${FAKE_PRELAUNCH_MODE:-}" != image-pending ]] || pending=true
  jq -n --arg m "$missing" --argjson passed "$passed" --argjson card "$card" --argjson pending "$pending" \
    --arg base "$(jq -r '.repository.base_sha' "$settings")" '{
    passed: $passed,
    first_missing: (if $m == "null" then null else {prerequisite: $m, evidence: "fake", fix: "fake"} end),
    checks: (if $passed and $pending then
      [{group: "composition", name: "implementer_image", status: "passed",
        evidence: ("implementer image resolved exact digest sha256:fake and passed required tool probes; no recorded image serves base "
          + $base + ", so a daemon whose observed tip is that base starts ward on the admitted image, and writer attempts will hold under image_upkeep_pending until image upkeep records an image for the base")}]
    elif $passed then [] elif $card then
      [{group: "state", name: "system_health", status: "failed", evidence: "open items hold unattended admission"}]
    else [{group: "rig", name: "rig", status: "failed", evidence: "fake failure"}] end),
    health_items: (if $card then [{id: "system-health-deputy-preflight-7", requested_decision: ["acknowledge"],
      operator_stop: false, closes_on_deputy_start: true}] else [] end)
  }' | tee "$root/daemon/prelaunch.json"
  [[ "$passed" == true ]] || exit 1
  ;;
deputy)
  root=$(flag -root "$@")
  settings=$root/daemon/settings.json
  [[ "$(stat -c %a "$settings" 2>/dev/null || stat -f %Lp "$settings")" == 600 ]] || {
    echo "freesided deputy: settings mode is not 0600" >&2
    exit 2
  }
  echo "freesided deputy: build fake" >&2
  case ${FAKE_DEPUTY_MODE:-} in
  crash)
    echo "freesided deputy: fake crash" >&2
    exit 1
    ;;
  silent)
    trap 'exit 0' TERM
    while :; do sleep 0.1; done
    ;;
  slow)
    # Longer than the case's stall limit in all, but never still for it.
    for _ in $(seq 1 15); do
      echo "freesided deputy: still checking" >&2
      sleep 0.2
    done
    ;;
  esac
  manifest=$root/daemon/composition-manifest.json
  rm -f "$manifest"
  # stop <status>: the real deputy's lease release removes the manifest
  # on every stop, so it binds nothing once the run is gone.
  stop() {
    rm -f "$manifest"
    exit "$1"
  }
  : >"$root/daemon/freeside.db"
  # Records the settings' identities as the real start does, keeping any
  # other enrollment (an enroll-codex) and stamping a time each start
  # changes, which adoption doesn't read.
  enrollments=$root/daemon/fake-enrollments.json
  [[ -f "$enrollments" ]] || echo '{"identities":[]}' >"$enrollments"
  jq --argjson ids "$(jq -c '[.agent_tree.auth_identity, (.agent_tree.second_writer.auth_identity // empty)]' "$settings")" \
    --arg now "$(date +%s)-$RANDOM" '
    .identities |= reduce $ids[] as $id (.; if any(.[]; .id == $id) then . else . + [{id: $id, enabled: true,
      enrollments: [{id: ($id + "/claude_code"), harness_client: "claude_code", route: "subscription",
        auth_method: "setup_token", credential_mode: "volume"}]}] end)
    | .identities[].enrollments[].recorded_at = $now' "$enrollments" >"$enrollments.tmp"
  mv "$enrollments.tmp" "$enrollments"
  if [[ "${FAKE_DEPUTY_MODE:-}" == exporter ]]; then
    echo "freesided deputy: exporter_image failed; execution stays disabled (fake)" >&2
    trap 'stop 0' TERM
    echo '{"api_url":"http://x"}'
    for _ in $(seq 1 300); do sleep 0.1; done
    stop 0
  fi
  printf 'diff --git a/policy/lineup b/policy/lineup\nnew file mode 100644\n--- /dev/null\n+++ b/policy/lineup\n@@ -0,0 +1 @@\n+%s\n' \
    "$(expected_lineup "$settings")" >"$root/daemon/agent-tree.patch"
  if ! tree_matches "$settings"; then
    echo "freesided deputy: agent_tree failed; execution stays disabled (fake mismatch)" >&2
  else
    # FAKE_MANIFEST_DIGEST moves the review configuration without moving
    # the trust marker prelaunch checks, as a new exporter image does.
    jq -n --arg d "${FAKE_MANIFEST_DIGEST:-$REVIEW_DIGEST}" '{review_configuration_digest: $d}' >"$manifest"
    if [[ "$(cat "$root/daemon/fake-trust" 2>/dev/null)" != "$REVIEW_DIGEST" ]]; then
      echo "freesided deputy: trust_profile failed; execution stays disabled (fake)" >&2
    else
      echo "freesided deputy: composition passed; manifest x" >&2
    fi
  fi
  if [[ "${FAKE_DEPUTY_MODE:-}" == dirty-exit ]]; then
    trap 'stop 1' TERM
  else
    trap 'stop 0' TERM
  fi
  # The base ref moves while the start runs, as #3518 and #3519 did.
  [[ -z "${FAKE_DEPUTY_ADVANCES_TIP:-}" ]] || advance-upstream
  printf '{"api_url":"http://%s","pairing_code":"ABCD","environment":"ephemeral","run_id":"r1"}\n' \
    "$(jq -r '.listen' "$settings")"
  for _ in $(seq 1 300); do sleep 0.1; done
  stop 0
  ;;
onboard)
  n=$(find "$STUB_DIR" -name 'onboard-*.args' | wc -l | tr -d ' ')
  printf '%s\n' "$@" >"$STUB_DIR/onboard-$((n + 1)).args"
  db=$(flag -db "$@")
  # The workflow audit covers only the live tip, so a review at a -commit
  # the base ref has moved past is refused; mode moves lands a change just
  # before the check, as a merge between exit-root's fetch and the audit
  # does. An approval applies at the tip, as the real one does when nothing
  # it covers changed there, but only from a -source that has fetched it.
  [[ "${FAKE_ONBOARD_MODE:-}" != moves ]] || advance-upstream
  live=$(git -C "${FAKE_UPSTREAM:?}" rev-parse refs/heads/main)
  if [[ "$(flag -commit "$@")" != "$live" && -z "$(flag -approve "$@")" ]]; then
    echo "onboard: the base ref's live tip is $live, not -commit $(flag -commit "$@"); the workflow audit covers only the live tip" >&2
    exit 1
  fi
  if [[ -n "$(flag -approve "$@")" ]] && ! git -C "$(flag -source "$@")" cat-file -e "$live^{commit}" 2>/dev/null; then
    echo "onboard: cannot read the verification recipe at the tip $live" >&2
    exit 1
  fi
  if [[ -n "$(flag -approve "$@")" && "${FAKE_ONBOARD_MODE:-}" == failed-approval ]]; then
    # The approval promoted the installation, then its build failed.
    echo 'freesided onboard: onboard: build project image: build failed' >&2
    exit 1
  elif [[ -n "$(flag -approve "$@")" ]]; then
    # The trust marker stays REVIEW_DIGEST: prelaunch keeps passing the
    # profile after the review configuration moves.
    printf '%s\n' "$REVIEW_DIGEST" >"$(dirname "$db")/fake-trust"
    jq -n --arg i "${FAKE_APPROVE_IMAGE:-$FAKE_IMAGE}" --arg r "${FAKE_APPROVE_RECIPE:-$FAKE_RECIPE}" --arg c "$live" \
      '{status: "complete", image_request: {commit_sha: $c}, project_image: {image_ref: $i, recipe_digest: $r}}'
  elif [[ "${FAKE_ONBOARD_MODE:-}" == carry ]]; then
    # Nothing the active approval trusts changed: the review completes.
    jq -n --arg i "${FAKE_APPROVE_IMAGE:-$FAKE_IMAGE}" --arg r "${FAKE_APPROVE_RECIPE:-$FAKE_RECIPE}" \
      '{status: "complete", carried: true, project_image: {image_ref: $i, recipe_digest: $r}}'
  elif [[ "${FAKE_ONBOARD_MODE:-}" == foreign ]]; then
    # Another root's intent is pending on the same App: the error names
    # -replace-intent, but replacing that intent is not this root's recovery.
    echo 'freesided onboard: onboard: an installation intent is pending; pass -resume to continue it, or -replace-intent to replace it' >&2
    exit 1
  elif [[ "${FAKE_ONBOARD_MODE:-}" == pending || "${FAKE_ONBOARD_MODE:-}" == expired ]] &&
    ! printf '%s\n' "$@" | grep -qx -- -resume; then
    jq -n '{status: "installation_pending", installation_url: "https://github.com/apps/fake/installations/new"}'
  elif [[ "${FAKE_ONBOARD_MODE:-}" == expired ]]; then
    # The resume finds the intent expired and names the recovery command.
    echo 'freesided onboard: onboard: pending installation intent revision 2 expired; open a new intent, which changes the approval digest, with: freesided onboard -replace-intent' >&2
    exit 1
  elif [[ "${FAKE_ONBOARD_MODE:-}" == pending ]]; then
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
probe-lineup)
  # The rehearsal's credential check (#3967) reads only the reviewer's
  # store: it writes nothing under daemon/, and its arguments go to their
  # own file so probe.args stays the full probe's.
  if printf '%s\n' "$@" | grep -qx -- -review-credential-only; then
    printf '%s\n' "$@" >"$STUB_DIR/review-credential.args"
    if [[ -n "${FAKE_REVIEW_CREDENTIAL_SHORT:-}" ]]; then
      echo 'freesided probe-lineup: reviewer access token in /review/auth.json expires at 2026-11-20T12:30:00Z, under the lifetime floor of 1h0m0s: fake; run freesided renew-codex first (fake)' >&2
      exit 1
    fi
    if [[ -n "${FAKE_REVIEW_CREDENTIAL_BROKEN:-}" ]]; then
      echo 'freesided probe-lineup: reviewer credential /review/auth.json is not usable: input root is not a private directory (fake)' >&2
      exit 1
    fi
    echo '{"checked":true}'
    exit 0
  fi
  printf '%s\n' "$@" >"$STUB_DIR/probe.args"
  # The images the probe ran on, as the real record names them.
  jq -n --arg i "$(jq -r '.images.agent' "$(flag -root "$@")/daemon/settings.json")" \
    --argjson passed "$([[ -n "${FAKE_PROBE_FAILS:-}" ]] && echo false || echo true)" \
    '{passed: $passed, calls: [{image: $i}]}' >"$(flag -root "$@")/daemon/lineup-probe.json"
  if [[ -n "${FAKE_PROBE_FAILS:-}" ]]; then
    echo 'error [implementer]: model "claude-haiku-5-5" at effort "low" (sent "low") on unknown: export stalled (fake)' >&2
    echo 'freesided probe-lineup: 1 of 1 lineup calls failed; see lineup-probe.json' >&2
    exit 1
  fi
  # Model discovery updates what auth list shows without changing what
  # adoption reads.
  enrollments=$(flag -root "$@")/daemon/fake-enrollments.json
  if [[ -f "$enrollments" ]]; then
    jq --arg now "$(date +%s)-$RANDOM" '.identities[].enrollments[].model_catalog = {observed_at: $now}' \
      "$enrollments" >"$enrollments.tmp"
    mv "$enrollments.tmp" "$enrollments"
  fi
  echo '{}'
  ;;
auth)
  [[ "${1:-}" == list ]] || {
    echo "fake freesided: no auth ${1:-}" >&2
    exit 2
  }
  shift
  db=$(flag -db "$@")
  cat "$(dirname "$db")/fake-enrollments.json"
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
cp "$SCRIPT_DIR/exit-root.sh" "$SCRIPT_DIR/supervised-paths.sh" "$REPO/scripts/"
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
# The rehearsal reads the build's dispatch for its input-check verb.
printf 'package main\n\n// case "check-submission":\n' >"$REPO/daemon/cmd/freesided/main.go"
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
git_q -C "$CLONE" commit --allow-empty -m 'Start the fixture repository'
git -C "$CLONE" push -q origin HEAD:refs/heads/main
upstream_tip() { git -C "$UPSTREAM" rev-parse refs/heads/main; }
# The bundled fixture's required base, the fixture repository's reset
# baseline, which the synthetic upstream never holds.
TEMPLATE_BASE=$(jq -r '.repository.base_sha' "$SCRIPT_DIR/exit-root/passes/fixture/settings.json")

# pin_template <dir> <sha>: sets the template copy's required base.
pin_template() {
  jq --arg b "$2" '.repository.base_sha = $b' "$1/settings.json" >"$1/settings.json.tmp"
  mv "$1/settings.json.tmp" "$1/settings.json"
}

# deputy_calls_before_review: how many deputy starts the case's run logged
# before its first onboard call.
deputy_calls_before_review() { sed '/^onboard$/q' "$CASE_DIR/calls.log" | grep -cx deputy || true; }
REPO_SLUG=freeasinbird/freeside-review-challenge

# The reviewer's enrolled store, which every case but the enrollment stop
# finds in place.
REVIEW_INPUT=$TMP/review-input
mkdir -p "$REVIEW_INPUT"
printf '{}\n' >"$REVIEW_INPUT/auth.json"

# make_machine <file> <roots_dir> [jq filter]: the example machine file with
# the paths a case needs, then the case's own edit.
make_machine() {
  jq --arg roots "$2" --arg tree "$TREE" --arg clone "$CLONE" --arg r "$REPO_SLUG" --arg review "$REVIEW_INPUT" \
    --arg image "registry.test/placeholder@sha256:$(printf 'e%.0s' $(seq 1 64))" \
    --arg recipe "sha256:$(printf 'f%.0s' $(seq 1 64))" '
    .exit_root.roots_dir = $roots | .exit_root.listen_host = "100.64.0.9" | .exit_root.port_base = 9100
    | .exit_root.placeholder = {image: $image, recipe: $recipe}
    | .exit_root.repositories[$r].checkout = $clone
    | .exit_root.second_writer.auth_identity = "claude-second"
    | .settings.agent_tree.checkout = $tree | .settings.agent_tree.auth_identity = "claude-first"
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

# approve: runs the approval= command the last run printed, as the operator.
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
approved_recipe build.base_build_ref build.dns build.proxy images.agent images.exporter images.review
judgment.claude_bin judgment.claude_sha256 judgment.effort judgment.model judgment.publication_author_prompt
listen manual_submission_config memory_budget_mib prod.app_credentials_dir prod.app_state_dir
prod.installed_daemon prompts.prompt_package prompts.remediation_prompt_package
prompts.specification_prompt_package prompts.vendor_instructions repository.allowed_paths repository.base_ref
repository.base_sha repository.checkout repository.project repository.repo repository.repository_id
repository.writer_class review.auth_mode review.auth_snapshot review.effort review.input_root review.instructions review.model
seed_root timeouts.writer_stall timeouts.writer_stop version writers.implementer.effort
writers.implementer.model writers.remediator.effort writers.remediator.model writers.specifier.effort
writers.specifier.model'

# -------------------------------------------------------------------- cases
ROOTS=$TMP/roots
MACHINE=$TMP/machine.json
make_machine "$MACHINE" "$ROOTS"
FIX=$ROOTS/fix

begin_case "a fresh fixture root commits its tree and stops at the onboarding approval"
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
mode=$(stat -c %a "$FIX/logs/composition-manifest.json" 2>/dev/null || stat -f %Lp "$FIX/logs/composition-manifest.json" 2>/dev/null || true)
assert_eq "$mode" 600 'manifest copy mode'
assert_line "$CASE_DIR/onboard-1.args" "$CLONE"
# The review runs at the base ref's tip.
assert_line "$CASE_DIR/onboard-1.args" "$(upstream_tip)"
assert_eq "$(jq -r '[.onboarded.base_sha, .onboarded.template_base_sha] | join(",")' "$FIX/exit-root.json")" \
  "$(upstream_tip)," 'state binds the reviewed tip and no template pin'
assert_line "$CASE_DIR/onboard-1.args" '-image-name'
assert_line "$CASE_DIR/onboard-1.args" '-registration-id'
if grep -q "main.version=$SHA1" "$CASE_DIR/go.log" && grep -q "^$FIX/builds/.partial.*/src/daemon |" "$CASE_DIR/go.log"; then
  ok
else
  report_failure "freesided not built stamped from the extracted tree: $(cat "$CASE_DIR/go.log")"
fi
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
  --arg root "$FIX" --arg p "$prompts" --arg clone "$CLONE" --arg tip "$tip" --arg base "$(upstream_tip)" '
  $m[0].settings * $t[0] * {
    version: "freeside-deputy-settings-v1", listen: "100.64.0.9:9100", seed_root: ($root + "/seed"),
    prompts: {prompt_package: ($p + "/implementer.md"), specification_prompt_package: ($p + "/specifier.md"),
      remediation_prompt_package: ($p + "/remediator.md")},
    repository: {checkout: $clone, base_sha: $base}, agent_tree: {commit: $tip},
    images: {agent: $m[0].exit_root.placeholder.image}, approved_recipe: $m[0].exit_root.placeholder.recipe}')
assert_eq "$(jq -S . "$settings")" "$expected" 'rendered settings'
assert_eq "$(jq -r '.repository.base_sha, .writers.implementer.model, .review.model, .repository.project, .repository.writer_class' "$settings" | tr '\n' ' ')" \
  "$(upstream_tip) claude-haiku-5-5 gpt-6-luna fixture fresh_vm_read_only_volume_handoff " \
  'fixture-table values, with the fetched tip as the base'
keys=$(jq -r '[paths(type != "object") | select(all(.[]; type == "string")) | join(".")] | sort | join(" ")' "$settings")
assert_eq "$keys" "$(tr -s ' \n' '\n' <<<"$SETTINGS_KEYS" | sort | tr '\n' ' ' | sed 's/ $//')" 'settings key set'
assert_eq "$(jq -r .commit_author.app_slug "$FIX/inputs/publication.json")" '<prod App slug>' 'publication commit author'
assert_eq "$(cat "$FIX/inputs/task.md")" 'https://github.com/freeasinbird/freeside-review-challenge/issues/2' 'task input'
FIX_APPROVAL_DIR=$CASE_DIR

begin_case "after the approval, a rerun sets the image and recipe, probes, and is ready"
CASE_DIR_SAVED=$CASE_DIR
CASE_DIR=$FIX_APPROVAL_DIR approve
CASE_DIR=$CASE_DIR_SAVED
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" fix
assert_rc 0
assert_line "$CASE_DIR/stdout" "root=$FIX"
assert_line "$CASE_DIR/stdout" 'api_url=http://100.64.0.9:9100'
if grep -q '^approval=' "$CASE_DIR/stdout"; then report_failure "ready root printed an approval"; else ok; fi
assert_eq "$(jq -r '.images.agent, .approved_recipe' "$FIX/daemon/settings.json" | tr '\n' ' ')" \
  "$FAKE_IMAGE $FAKE_RECIPE " 'image and recipe from the approval'
assert_line "$CASE_DIR/probe.args" "$FIX"
assert_not_exists "$CASE_DIR/routing.args"
assert_not_exists "$CASE_DIR/go.log"
assert_not_exists "$CASE_DIR/onboard-1.args"
assert_line "$CASE_DIR/prelaunch.args" '-no-live'
assert_line "$CASE_DIR/prelaunch.args" "$FIX/inputs/policy.json"
assert_line "$CASE_DIR/stdout" "submit=$FIX/builds/$SHA1/freesided submit -db $FIX/daemon/freeside.db -require-composition \
-project fixture -task $FIX/inputs/task.md -policy $FIX/inputs/policy.json -publication $FIX/inputs/publication.json \
-work-unit $FIX/inputs/work-unit.json"

begin_case "a rerun on a new build rebuilds, re-adopts, and keeps the root, database, and port"
old_tip=$(git -C "$TREE" rev-parse exit-root/fixture)
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
if grep -q "main.version=$SHA2" "$CASE_DIR/go.log"; then ok; else report_failure "no rebuild at the new SHA"; fi
new_tip=$(git -C "$TREE" rev-parse exit-root/fixture)
if [[ "$new_tip" != "$old_tip" && "$(git -C "$TREE" rev-parse "$new_tip^")" == "$old_tip" ]]; then ok; else report_failure "tree not re-adopted on the branch"; fi
assert_eq "$(jq -r '.port, .build, .tree_commit' "$FIX/exit-root.json" | tr '\n' ' ')" "9100 $SHA2 $new_tip " 'state after the rebuild'
assert_eq "$(jq -r .prompts.prompt_package "$FIX/daemon/settings.json")" "$FIX/builds/$SHA2/src/prompts/phase-1a/implementer.md" 'new prompt package'
assert_eq "$(jq -r .images.agent "$FIX/daemon/settings.json")" "$FAKE_IMAGE" 'image kept'
if [[ -f "$FIX/daemon/freeside.db" ]]; then ok; else report_failure "database gone"; fi
assert_not_exists "$CASE_DIR/onboard-1.args"
assert_line "$CASE_DIR/stdout" 'api_url=http://100.64.0.9:9100'

begin_case "a rerun with nothing changed starts no deputy and commits nothing"
old_tip=$(git -C "$TREE" rev-parse exit-root/fixture)
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
if grep -qx deputy "$CASE_DIR/calls.log"; then report_failure "an unchanged rerun started the deputy"; else ok; fi
assert_eq "$(git -C "$TREE" rev-parse exit-root/fixture)" "$old_tip" 'tree branch unchanged'
assert_not_exists "$CASE_DIR/go.log"

begin_case "a new enrollment starts the deputy once, and the rerun after it starts none"
jq '.identities[0].enrollments += [{id: "claude-first/codex", harness_client: "codex", route: "subscription",
  auth_method: "chatgpt", credential_mode: "volume", recorded_at: "enrolled"}]' "$FIX/daemon/fake-enrollments.json" \
  >"$CASE_DIR/enrollments.json"
cp "$CASE_DIR/enrollments.json" "$FIX/daemon/fake-enrollments.json"
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
assert_eq "$(grep -cx deputy "$CASE_DIR/calls.log")" 1 'deputy starts after the enrollment'
mv "$CASE_DIR/calls.log" "$CASE_DIR/calls-1.log"
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
if grep -qx deputy "$CASE_DIR/calls.log"; then report_failure "the rerun after the enrollment started the deputy"; else ok; fi

begin_case "a rerun is refused while something listens on the root's port"
FAKE_LISTENING=9100 run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 2
assert_contains "port 9100 of $FIX is in use"
assert_not_exists "$CASE_DIR/calls.log"

begin_case "a root made for another pass is refused"
run_exit_root --pass seeded-routing --build "$SHA2" --machine "$MACHINE" fix
assert_rc 2
assert_contains 'was made for the "fixture" pass'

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

begin_case "an onboard flag the script sets is refused in the machine file"
M=$CASE_DIR/machine.json
make_machine "$M" "$CASE_DIR/roots" '.exit_root.onboard_args += ["-approve", "x"]'
run_exit_root --pass fixture --build "$SHA1" --machine "$M" approve
assert_rc 2
assert_contains 'without a flag the script sets or -approve'
assert_not_exists "$CASE_DIR/roots"

begin_case "a root under a supervised state root is refused and nothing is created"
M=$CASE_DIR/machine.json
SUPERVISED="$FAKE_HOME/Library/Application Support/Freeside Dev/roots"
make_machine "$M" "$SUPERVISED"
run_exit_root --pass fixture --build "$SHA1" --machine "$M" sup
assert_rc 2
assert_contains 'refusing exit root'
assert_contains 'resolves under the dev state root'
assert_not_exists "$FAKE_HOME/Library"
assert_not_exists "$CASE_DIR/go.log"

begin_case "an installation intent stops for the installation, then resumes with -resume"
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" pending
assert_rc 3
assert_contains 'approval=complete the GitHub App installation for freeasinbird/freeside-review-challenge at https://github.com/apps/fake/installations/new'
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" pending
assert_rc 3
assert_line "$CASE_DIR/onboard-2.args" '-resume'
assert_line "$CASE_DIR/onboard-2.args" "$REVIEW_DIGEST"
assert_not_contains 'starting the deputy'
case $(sed -n 's/^approval=//p' "$CASE_DIR/stdout") in
*" -resume -approve $APPROVAL_DIGEST "*) ok ;;
*) report_failure "the approve command lacks -resume" ;;
esac
assert_contains 'approve before the installation intent expires at 2026-11-20T13:00:00Z'
# Once a review is recorded, a rerun stops for its approval without
# reviewing, but --replace-intent reviews again under a new intent.
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" --replace-intent pending
assert_rc 3
assert_line "$CASE_DIR/onboard-3.args" '-replace-intent'
assert_contains 'reviewing again under a new installation intent'
assert_contains 'rerun this command without --replace-intent'
# The new intent voided the recorded review, so a plain rerun reviews again
# rather than reprinting the old approval.
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" pending
assert_rc 3
assert_line "$CASE_DIR/onboard-4.args" '-resume'

begin_case "an approval that ran but did not complete reviews again instead of reprinting it"
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" failed
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" failed
assert_rc 3
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" failed
assert_rc 3
assert_not_exists "$CASE_DIR/onboard-3.args"
if FAKE_ONBOARD_MODE=failed-approval approve >/dev/null 2>&1; then
  report_failure "the failed approval succeeded"
else
  ok
fi
FAKE_ONBOARD_MODE=pending run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" failed
assert_rc 3
assert_contains 'the approval command ran but did not complete; reviewing again'
assert_line "$CASE_DIR/onboard-4.args" '-resume'

begin_case "an expired intent's failed resume names --replace-intent, which opens a new intent"
FAKE_ONBOARD_MODE=expired run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" expired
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
assert_contains 'approval=complete the GitHub App installation'
FAKE_ONBOARD_MODE=expired run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" expired
assert_line "$CASE_DIR/onboard-4.args" '-resume'

begin_case "another root's pending intent names -replace-intent without the --replace-intent hint"
FAKE_ONBOARD_MODE=foreign run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" foreign
assert_rc 1
assert_not_contains 'rerun this command with --replace-intent'

begin_case "a missing reviewer store stops before the first start with the enrollment commands, then resumes"
M=$CASE_DIR/machine.json
UNENROLLED=$CASE_DIR/review-input
make_machine "$M" "$CASE_DIR/roots" '.settings.review.input_root = "'"$UNENROLLED"'"
  | .settings.review.auth_snapshot = "'"$UNENROLLED/auth.json"'"'
run_exit_root --pass fixture --build "$SHA1" --machine "$M" unenrolled
assert_rc 3
UNROOT=$CASE_DIR/roots/unenrolled
assert_line "$CASE_DIR/stdout" "root=$UNROOT"
approval=$(sed -n 's/^approval=codex_enrollment: //p' "$CASE_DIR/stdout")
case $approval in
*"CODEX_HOME=$UNROOT/codex-login codex login"*"enroll-codex -db $UNROOT/daemon/freeside.db -project fixture "*"-input-file $UNROOT/codex-login/auth.json -auth-store-root $UNENROLLED -auth-store $UNENROLLED/auth.json "*) ok ;;
*) report_failure "approval is not the enrollment commands: $(cat "$CASE_DIR/stdout")" ;;
esac
assert_not_contains 'approved-recipe'
assert_contains 'never put a raw codex login at'
if grep -qx deputy "$CASE_DIR/calls.log" 2>/dev/null; then report_failure "the stop started the deputy"; else ok; fi
assert_not_exists "$UNENROLLED/auth.json"
mkdir -p "$UNENROLLED"
printf '{}\n' >"$UNENROLLED/auth.json"
run_exit_root --pass fixture --build "$SHA1" --machine "$M" unenrolled
assert_rc 3
if grep -qx deputy "$CASE_DIR/calls.log"; then ok; else report_failure "the rerun with the store did not start the deputy"; fi
assert_not_contains 'codex_enrollment'
case $(sed -n 's/^approval=//p' "$CASE_DIR/stdout") in
*" onboard $REPO_SLUG "*"-approve $APPROVAL_DIGEST "*) ok ;;
*) report_failure "the rerun did not go on to the onboarding approval: $(cat "$CASE_DIR/stdout")" ;;
esac

begin_case "a deputy that does not exit 0 fails with the rig-recover hint"
FAKE_DEPUTY_MODE=dirty-exit run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" dirty
assert_rc 1
assert_contains 'the deputy exited 1; it may have left the rig lease'
assert_contains "rig recover -state-root $ROOTS/dirty/daemon -confirm"

begin_case "a start that stops before the tree comparison names its failure"
FAKE_DEPUTY_MODE=exporter run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" exporter
assert_rc 1
assert_contains 'stopped before its tree comparison: freesided deputy: exporter_image failed'
assert_not_exists "$CASE_DIR/onboard-1.args"

begin_case "prelaunch failures with nothing left to onboard fail before the probe"
FAKE_PRELAUNCH_MODE=fail run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 1
assert_contains 'prelaunch failed with nothing left to onboard'
assert_contains 'rig rig: fake failure'
assert_not_exists "$CASE_DIR/probe.args"

begin_case "a deputy-owned card gets one deputy start, then prelaunch passes"
FAKE_PRELAUNCH_MODE=deputy-card FAKE_CARD_STARTS=1 run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
assert_contains 'system-health-deputy-preflight-7 close on the next deputy start'
assert_eq "$(grep -cx deputy "$CASE_DIR/calls.log")" 1 'deputy starts'
if [[ -f "$CASE_DIR/probe.args" ]]; then ok; else report_failure "the run stopped before the probe"; fi

begin_case "a deputy-owned card one start does not clear stops after that start"
FAKE_PRELAUNCH_MODE=deputy-card FAKE_CARD_STARTS=2 run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 1
assert_contains 'one deputy start did not clear system-health-deputy-preflight-7'
assert_eq "$(grep -cx deputy "$CASE_DIR/calls.log")" 1 'deputy starts'
assert_not_exists "$CASE_DIR/probe.args"

begin_case "the seeded-routing overlay adds the second writer, routing, and pool limits"
run_exit_root --pass seeded-routing --build "$SHA1" --machine "$MACHINE" seeded
assert_rc 3
SEEDED=$ROOTS/seeded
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

begin_case "a deputy whose log keeps growing is waited for past the stall limit"
# The limit counts whole seconds, so 2 allows the fake's short silent steps
# while its 3 s of logging still outlasts it.
FAKE_DEPUTY_MODE=slow EXIT_ROOT_SERVE_STALL_SECONDS=2 run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" slow
assert_rc 3
assert_line "$CASE_DIR/stdout" "root=$ROOTS/slow"
assert_not_contains 'timed out'

begin_case "a deputy whose log stays still times out with its own message"
FAKE_DEPUTY_MODE=silent EXIT_ROOT_SERVE_STALL_SECONDS=1 run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" silent
assert_rc 1
assert_contains 'the deputy timed out after'
assert_contains "its log $ROOTS/silent/logs/deputy-setup.err stayed still for 1 s"
assert_not_contains 'exited'

begin_case "a deputy that exits before it serves says so, with its status"
FAKE_DEPUTY_MODE=crash run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" crash
assert_rc 1
assert_contains 'the deputy exited before it served (status 1)'
assert_not_contains 'timed out'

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
run_exit_root --pass fixture --build "$SHA1" --machine "$M" optree
assert_rc 3
run_exit_root --pass fixture --build "$SHA2" --machine "$M" optree
assert_rc 3
tip=$(git -C "$OP_TREE" rev-parse --verify --quiet refs/heads/exit-root/fixture || true)
assert_eq "$(git -C "$OP_TREE" log --format=%s exit-root/fixture | grep -c 'Adopt the fixture exit-root tree')" 2 'adopt commits'
assert_eq "$(jq -r .tree_commit "$ROOTS/optree/exit-root.json")" "$tip" 'state tree commit follows the branch'
assert_eq "$(git -C "$OP_TREE" show "$tip:policy/lineup")" \
  "lineup $(cksum <"$ROOTS/optree/builds/$SHA2/src/prompts/phase-1a/implementer.md" | cut -d' ' -f1) none" 'tree holds the second patch'
assert_eq "$(git -C "$OP_TREE" status --porcelain)" ' M policy/lineup' 'operator checkout unchanged'

begin_case "a moved template pin reviews the tip before any deputy start, and a rerun before its approval stops for it"
TPL=$TMP/moves-template
cp -R "$REPO/scripts/exit-root/passes/fixture" "$TPL"
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 3
approve
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 0
# The base ref moves, and the template requires the new tip.
"$STUB_BIN/advance-upstream"
NEW_BASE=$(upstream_tip)
pin_template "$TPL" "$NEW_BASE"
mv "$CASE_DIR/calls.log" "$CASE_DIR/calls-settle.log"
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 3
assert_contains "repository.base_sha moved from none to $NEW_BASE"
# onboard-1 is the first review and onboard-2 the operator's approval.
assert_line "$CASE_DIR/onboard-3.args" "$(upstream_tip)"
assert_eq "$(deputy_calls_before_review)" 0 'deputy starts before the review'
assert_eq "$(jq -r .repository.base_sha "$ROOTS/moves/daemon/settings.json")" "$(upstream_tip)" 'rendered base is the fetched tip'
assert_eq "$(jq -r '.onboarded.base_sha, .onboarded.template_base_sha' "$ROOTS/moves/exit-root.json" | tr '\n' ' ')" \
  "$(upstream_tip) $NEW_BASE " 'state binds the reviewed tip and the new pin'
first_approval=$(sed -n 's/^approval=//p' "$CASE_DIR/stdout")
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 3
assert_not_exists "$CASE_DIR/onboard-4.args"
assert_eq "$(sed -n 's/^approval=//p' "$CASE_DIR/stdout")" "$first_approval" 'stored approval command'
MOVES_DIR=$CASE_DIR

begin_case "a moved base whose review carries the approval forward goes on without an approval"
TPL=$TMP/carry-template
cp -R "$REPO/scripts/exit-root/passes/fixture" "$TPL"
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" carry
assert_rc 3
approve
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" carry
assert_rc 0
NEW_BASE=$(upstream_tip)
pin_template "$TPL" "$NEW_BASE"
FAKE_ONBOARD_MODE=carry FAKE_APPROVE_IMAGE=$FAKE_IMAGE2 \
  run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" carry
assert_rc 0
assert_contains 'carried the active approval forward'
if grep -q '^approval=' "$CASE_DIR/stdout"; then report_failure "a carried review printed an approval"; else ok; fi
# onboard-1 is the first review and onboard-2 the operator's approval.
assert_line "$CASE_DIR/onboard-3.args" "$(upstream_tip)"
if grep -qx -- -approve "$CASE_DIR/onboard-3.args"; then report_failure "the script itself passed -approve"; else ok; fi
assert_eq "$(jq -r .status "$ROOTS/carry/daemon/onboard-approved.json")" complete 'carried review is the approval'
assert_eq "$(jq -r .images.agent "$ROOTS/carry/daemon/settings.json")" "$FAKE_IMAGE2" 'image from the carried review'
assert_eq "$(jq -r '.onboarded.base_sha, .onboarded.template_base_sha' "$ROOTS/carry/exit-root.json" | tr '\n' ' ')" \
  "$(upstream_tip) $NEW_BASE " 'carried review bound the tip and answered the new pin'
assert_eq "$(jq -r .repository.base_sha "$ROOTS/carry/daemon/settings.json")" "$(upstream_tip)" 'carried tip is the rendered base'

begin_case "an approval that names a new image is pinned though prelaunch passes on the old one"
CASE_DIR=$MOVES_DIR FAKE_APPROVE_IMAGE=$FAKE_IMAGE2 FAKE_APPROVE_RECIPE=$FAKE_RECIPE2 approve
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 0
assert_eq "$(jq -r .images.agent "$ROOTS/moves/daemon/settings.json")" "$FAKE_IMAGE2" 'image from the new approval'
# The replaced recipe stays approved, so evidence stored under it still
# reads (#3556).
assert_eq "$(jq -r '.approved_recipe, (.retained_recipes | join(","))' "$ROOTS/moves/daemon/settings.json" | tr '\n' ' ')" \
  "$FAKE_RECIPE2 $FAKE_RECIPE " 'new recipe approved and the replaced one retained'
assert_eq "$(grep -cx deputy "$CASE_DIR/calls.log")" 1 'deputy starts for the new image'

begin_case "a moved review configuration re-onboards with the new digest"
NEW_DIGEST="sha256:$(printf '7%.0s' $(seq 1 64))"
jq '.writers.implementer.effort = "medium"' "$TPL/settings.json" >"$CASE_DIR/t.json"
mv "$CASE_DIR/t.json" "$TPL/settings.json"
FAKE_MANIFEST_DIGEST=$NEW_DIGEST run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" moves
assert_rc 3
assert_contains "the review configuration moved from $REVIEW_DIGEST to $NEW_DIGEST"
assert_line "$CASE_DIR/onboard-1.args" "$NEW_DIGEST"

begin_case "a tip that moves during the first deputy start is the tip the first review covers"
before=$(upstream_tip)
FAKE_DEPUTY_ADVANCES_TIP=1 run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" racing
assert_rc 3
assert_not_contains "live tip is"
if [[ "$(upstream_tip)" != "$before" ]]; then ok; else report_failure "the deputy start did not move the tip"; fi
assert_line "$CASE_DIR/onboard-1.args" "$(upstream_tip)"

begin_case "a root recorded before the template pin was kept reads its reviewed base as that pin"
TPL=$CASE_DIR/template
cp -R "$REPO/scripts/exit-root/passes/fixture" "$TPL"
pin_template "$TPL" "$(upstream_tip)"
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" legacy
assert_rc 3
approve
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" legacy
assert_rc 0
# Such a root's onboarded record has no template_base_sha, and its base_sha
# is the template's pin, which the review then ran at.
jq --arg b "$(upstream_tip)" '.onboarded = {review_configuration_digest: .onboarded.review_configuration_digest, base_sha: $b}' \
  "$ROOTS/legacy/exit-root.json" >"$CASE_DIR/state.json"
cp "$CASE_DIR/state.json" "$ROOTS/legacy/exit-root.json"
mv "$CASE_DIR/calls.log" "$CASE_DIR/calls-settle.log"
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" legacy
assert_rc 0
assert_not_contains 'moved from'
if grep -qx onboard "$CASE_DIR/calls.log"; then report_failure "an unchanged legacy root reviewed again"; else ok; fi

begin_case "a root whose state predates the onboarded record reviews again and records it"
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" older
assert_rc 3
approve
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" older
assert_rc 0
jq 'del(.onboarded)' "$ROOTS/older/exit-root.json" >"$CASE_DIR/state.json"
cp "$CASE_DIR/state.json" "$ROOTS/older/exit-root.json"
"$STUB_BIN/advance-upstream"
mv "$CASE_DIR/calls.log" "$CASE_DIR/calls-settle.log"
rm -f "$CASE_DIR"/onboard-*.args
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" older
assert_rc 3
assert_contains "the root's onboarding predates the record of what its review bound"
assert_line "$CASE_DIR/onboard-1.args" "$(upstream_tip)"
assert_eq "$(jq -r .onboarded.base_sha "$ROOTS/older/exit-root.json")" "$(upstream_tip)" 'the review recorded what it bound'

begin_case "the base ref moving after a review renders the new tip with no review and no deputy start"
# Settle the root at the current tip, then move only the tip.
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
"$STUB_BIN/advance-upstream"
mv "$CASE_DIR/calls.log" "$CASE_DIR/calls-settle.log"
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
assert_not_exists "$CASE_DIR/onboard-1.args"
if grep -qx deputy "$CASE_DIR/calls.log"; then report_failure "a moved tip alone started the deputy"; else ok; fi
assert_eq "$(jq -r .repository.base_sha "$FIX/daemon/settings.json")" "$(upstream_tip)" 'deputy renders the fetched tip'
if git -C "$CLONE" cat-file -e "$(upstream_tip)^{commit}" 2>/dev/null; then ok; else report_failure "the checkout lacks the fetched tip"; fi

begin_case "a review refused because the tip moved keeps the approval, and a rerun reviews at once"
# Settle the template edits the cases above made, at a pin on the current
# tip, so the run below changes only the pin.
TPL=$TMP/carry-template
pin_template "$TPL" "$(upstream_tip)"
FAKE_ONBOARD_MODE=carry run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" carry
assert_rc 0
mv "$CASE_DIR/calls.log" "$CASE_DIR/calls-settle.log"
rm -f "$CASE_DIR"/onboard-*.args
APPROVED=$ROOTS/carry/daemon/onboard-approved.json
cp "$APPROVED" "$CASE_DIR/approved-before.json"
superseded() { find "$ROOTS/carry/daemon" -name 'onboard-approved.superseded-*' | wc -l | tr -d ' '; }
superseded_before=$(superseded)
# Dropping the template's pin, as a real run's template does, asks for one
# review, which the tip moving refuses.
jq 'del(.repository.base_sha)' "$TPL/settings.json" >"$CASE_DIR/t.json"
mv "$CASE_DIR/t.json" "$TPL/settings.json"
FAKE_ONBOARD_MODE=moves run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" carry
assert_rc 1
assert_contains "the base ref's live tip is $(upstream_tip)"
assert_contains 'the completed approval, if any, stays in place'
if cmp -s "$APPROVED" "$CASE_DIR/approved-before.json"; then ok; else report_failure "the refused review moved or changed the approval"; fi
assert_eq "$(superseded)" "$superseded_before" 'superseded approvals after a refusal'
if grep -qx deputy "$CASE_DIR/calls.log"; then report_failure "the refused run started the deputy"; else ok; fi
mv "$CASE_DIR/calls.log" "$CASE_DIR/calls-refused.log"
FAKE_ONBOARD_MODE=carry run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" carry
assert_rc 0
assert_line "$CASE_DIR/onboard-2.args" "$(upstream_tip)"
assert_eq "$(deputy_calls_before_review)" 0 'deputy starts before the rerun review'
assert_eq "$(jq -r .onboarded.template_base_sha "$ROOTS/carry/exit-root.json")" '' 'rerun answered the dropped pin'

begin_case "an approval run after the tip moved applies at the tip, and the state binds it"
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" late
assert_rc 3
approval=$(sed -n 's/^approval=//p' "$CASE_DIR/stdout")
case $approval in
"git -C $CLONE fetch --quiet --no-tags origin main && "*" onboard $REPO_SLUG "*"-approve $APPROVAL_DIGEST > $ROOTS/late/daemon/onboard-approved.json") ok ;;
*) report_failure "approval does not fetch the base ref first: $approval" ;;
esac
reviewed=$(upstream_tip)
"$STUB_BIN/advance-upstream"
if approve >"$CASE_DIR/approve.out" 2>&1; then ok; else report_failure "the approval after the tip moved failed: $(cat "$CASE_DIR/approve.out")"; fi
assert_eq "$(jq -r .image_request.commit_sha "$ROOTS/late/daemon/onboard-approved.json")" "$(upstream_tip)" 'approval applied at the tip'
mv "$CASE_DIR/calls.log" "$CASE_DIR/calls-review.log"
run_exit_root --pass fixture --build "$SHA1" --machine "$MACHINE" late
assert_rc 0
assert_contains "the approval applied at $(upstream_tip), the base ref's tip after the review at $reviewed"
assert_eq "$(jq -r .repository.base_sha "$ROOTS/late/daemon/settings.json")" "$(upstream_tip)" 'rendered base is the approval commit'
assert_eq "$(jq -r .onboarded.base_sha "$ROOTS/late/exit-root.json")" "$(upstream_tip)" 'state binds the approval commit'
if grep -qx onboard "$CASE_DIR/calls.log"; then report_failure "the approved root reviewed again"; else ok; fi

begin_case "a required base that differs from the fetched tip is refused, on a new root and a rerun"
# The bundled fixture, unreset: its required base isn't the upstream's tip.
TPL=$CASE_DIR/unreset
cp -R "$SCRIPT_DIR/exit-root/passes/fixture" "$TPL"
run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" unreset
assert_rc 2
assert_contains "requires repository.base_sha $TEMPLATE_BASE, but main's tip in $CLONE is $(upstream_tip)"
assert_contains 'drop repository.base_sha from the template or machine file'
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

begin_case "a required base the tip moves past during the first deputy start is refused before the review"
TPL=$CASE_DIR/pinned
cp -R "$REPO/scripts/exit-root/passes/fixture" "$TPL"
pin_template "$TPL" "$(upstream_tip)"
FAKE_DEPUTY_ADVANCES_TIP=1 run_exit_root --pass fixture --template "$TPL" --build "$SHA1" --machine "$MACHINE" pinned-race
assert_rc 2
assert_contains "but main moved to $(upstream_tip) before the onboarding review"
if grep -qx onboard "$CASE_DIR/calls.log"; then report_failure "the refused run reviewed"; else ok; fi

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

# write_rig_manifest <state_root>: a production rig manifest, as the daemon
# writes it, for the root at <state_root>.
RIG_MANIFEST=$EXIT_ROOT_RIG_LEASE_ROOT/production-rig.json
write_rig_manifest() {
  mkdir -p "$EXIT_ROOT_RIG_LEASE_ROOT"
  jq -n --arg s "$1" '{version: 3, owner: {user: "operator", host: "mini", pid: 4242},
    acquired_at: "2026-11-30T09:15:00Z", resources: {state_root: $s}, token_sha256: "secret-digest"}' >"$RIG_MANIFEST"
}

begin_case "a rig lease another root holds is refused before the fetch, and nothing is created"
write_rig_manifest /elsewhere/daemon
BROKEN=$CASE_DIR/broken-clone
git clone -q "$UPSTREAM" "$BROKEN" 2>/dev/null
git -C "$BROKEN" remote set-url origin "$CASE_DIR/missing.git"
M=$CASE_DIR/machine.json
make_machine "$M" "$CASE_DIR/roots" ".exit_root.repositories[\"$REPO_SLUG\"].checkout = \"$BROKEN\""
run_exit_root --pass fixture --build "$SHA1" --machine "$M" leased
assert_rc 2
assert_contains "production rig lease at $RIG_MANIFEST belongs to /elsewhere/daemon"
assert_contains 'operator@mini pid=4242'
assert_contains 'freesided rig recover -state-root /elsewhere/daemon'
assert_not_contains 'could not fetch'
assert_not_contains 'secret-digest'
assert_not_exists "$CASE_DIR/roots"
assert_not_exists "$CASE_DIR/go.log"
rm -f "$RIG_MANIFEST"

begin_case "an unreadable rig manifest is refused, naming its path, and nothing is created"
M=$CASE_DIR/machine.json
make_machine "$M" "$CASE_DIR/roots"
mkdir -p "$EXIT_ROOT_RIG_LEASE_ROOT"
for body in 'not json' '{}' '{"resources":{"state_root":7}}' dangling; do
  rm -f "$RIG_MANIFEST"
  if [[ "$body" == dangling ]]; then
    ln -s "$CASE_DIR/gone.json" "$RIG_MANIFEST"
  else
    printf '%s\n' "$body" >"$RIG_MANIFEST"
  fi
  run_exit_root --pass fixture --build "$SHA1" --machine "$M" unreadable
  assert_rc 2
  assert_contains "the production rig manifest at $RIG_MANIFEST can't be read"
done
assert_not_exists "$CASE_DIR/roots"
assert_not_exists "$CASE_DIR/go.log"
rm -f "$RIG_MANIFEST"

begin_case "this root's own rig lease goes on, for the deputy to recover"
M=$CASE_DIR/machine.json
make_machine "$M" "$CASE_DIR/roots"
# The daemon records the state root with symlinks resolved, as macOS's
# /var -> /private/var temp paths are.
write_rig_manifest "$(cd -P "$CASE_DIR" && pwd -P)/roots/own/daemon"
run_exit_root --pass fixture --build "$SHA1" --machine "$M" own
assert_rc 3
assert_contains 'this root holds the production rig lease'
assert_line "$CASE_DIR/stdout" "root=$CASE_DIR/roots/own"
rm -f "$RIG_MANIFEST"

begin_case "a scenario pass ignores another root's rig lease"
M=$CASE_DIR/machine.json
make_machine "$M" "$CASE_DIR/roots"
write_rig_manifest /elsewhere/daemon
run_exit_root --pass scenario:quota-park --build "$SHA1" --machine "$M" park
assert_rc 0
assert_line "$CASE_DIR/dev-instance.args" 'quota-park'
assert_not_contains 'rig lease'
rm -f "$RIG_MANIFEST"

begin_case "a tip no recorded image serves withholds ready, and a rerun once it does is ready"
FAKE_PRELAUNCH_MODE=image-pending run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 1
assert_contains "no recorded image serves main's tip $(upstream_tip) yet, so a submit now would hold under image_upkeep_pending"
assert_contains 'wait for its image upkeep to record the tip'"'"'s image'
if grep -q '^submit=' "$CASE_DIR/stdout"; then report_failure "a root with no image for its tip printed submit="; else ok; fi
assert_not_contains 'ready:'
assert_not_exists "$CASE_DIR/probe.args"
run_exit_root --pass fixture --build "$SHA2" --machine "$MACHINE" fix
assert_rc 0
if grep -q '^submit=' "$CASE_DIR/stdout"; then ok; else report_failure "the rerun with an image printed no submit="; fi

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
# The real run's base carries a verification recipe, as a real project's
# does; the rehearsal reads it at the fetched tip.
RECIPE_CLONE=$TMP/recipe-clone
git clone -q "$UPSTREAM" "$RECIPE_CLONE" 2>/dev/null
mkdir -p "$RECIPE_CLONE/.freeside"
printf '{"version":"fake-recipe","steps":["go test ./..."]}\n' >"$RECIPE_CLONE/.freeside/verify.json"
git_q -C "$RECIPE_CLONE" add .freeside/verify.json
git_q -C "$RECIPE_CLONE" commit -m 'Add the verification recipe'
git -C "$RECIPE_CLONE" push -q origin HEAD:refs/heads/main
REAL_TPL=$TMP/real-template
cp -R "$REPO/scripts/exit-root/passes/fixture" "$REAL_TPL"
RROOTS=$TMP/rehearsal-roots
RMACHINE=$TMP/rehearsal-machine.json
# The repository's list also holds an App-only -registry and a -flag=value
# builder flag, so the allowlist and both spellings are exercised.
# shellcheck disable=SC2016 # $r and $review are jq's
make_machine "$RMACHINE" "$RROOTS" '.exit_root.rehearsal.local_registry_port = "5099"
  | .exit_root.repositories[$r].onboard_args += ["-registry", "registry.example/shared", "-container=/opt/container"]'
# run_rehearsal <name> [machine] [extra arg...]; REHEARSAL_BUILD overrides
# the build.
run_rehearsal() {
  local n=$1 m=${2:-$RMACHINE}
  shift
  [[ $# -eq 0 ]] || shift
  run_exit_root --rehearse --pass real --template "$REAL_TPL" --build "${REHEARSAL_BUILD:-$SHA1}" --machine "$m" "$@" "$n"
}
# catalog_db <sha>: the rehearsal image catalog database exit-root.sh names
# for a build, from the builder and proof sources' tree at it.
catalog_db() {
  local fp
  fp=$(git -C "$REPO" ls-tree -r "$1" -- daemon/internal/projectimage daemon/cmd/freeside-project-image \
    daemon/internal/verify daemon/internal/ward/verification_room.go daemon/internal/domain/project_image.go images \
    daemon/migrations |
    git -C "$REPO" hash-object --stdin)
  printf '%s\n' "$RROOTS/.rehearsal-images/$fp/freeside.db"
}

begin_case "a rehearsal builds the tip's image, probes the lineup on it, and runs nothing else"
run_rehearsal rh
assert_rc 0
RH=$RROOTS/rh
assert_eq "$(cat "$CASE_DIR/stdout")" "root=$RH
image=$FAKE_REHEARSAL_IMAGE
image_source=built
probe=$RH/daemon/lineup-probe.json
rehearsal=passed" 'rehearsal stdout'
# The exact sequence: no onboard, prelaunch, deputy, submit, routing,
# set-pool-limit, or auth call.
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/calls.log")" 'check-submission probe-lineup freeside-project-image probe-lineup ' 'rehearsal calls'
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/check-submission.args")" "-root $RH -task $RH/inputs/task.md \
-policy $RH/inputs/policy.json -publication $RH/inputs/publication.json -work-unit $RH/inputs/work-unit.json " \
  'the input check reads the rendered inputs'
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/review-credential.args")" "-root $RH -review-credential-only " \
  'the reviewer credential check comes first'
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/probe.args")" "-root $RH " 'probe args, with no rig token'
CATALOG1=$(catalog_db "$SHA1")
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/project-image.args")" "-db $CATALOG1 -repository $REPO_SLUG \
-repository-id 1363494422 -commit $(upstream_tip) -recipe $RH/rehearsal/verify.json -local-registry-port 5099 \
-base-image <digest-pinned agent base image> -base-build-ref <local tag matching -base-image> -dns <build DNS server> \
-image-name freeside-project-review-challenge -container /opt/container -reuse-if-admissible -source $CLONE " \
  'builder args: only image flags, the rehearsal port, the catalog, and reuse from the checkout'
assert_eq "$({ stat -c %a "$RROOTS/.rehearsal-images" "$(dirname "$CATALOG1")" 2>/dev/null ||
  stat -f %Lp "$RROOTS/.rehearsal-images" "$(dirname "$CATALOG1")"; } | tr '\n' ' ')" "700 700 " 'catalog directory modes'
for app_flag in -state-dir -credentials-dir -registration-id -installation-id -account -account-id -registry; do
  if grep -qx -- "$app_flag" "$CASE_DIR/project-image.args"; then report_failure "the builder got $app_flag"; else ok; fi
done
if cmp -s "$CASE_DIR/project-image.recipe" "$RECIPE_CLONE/.freeside/verify.json"; then ok; else
  report_failure "the builder did not get the tip's .freeside/verify.json"
fi
assert_eq "$(jq -r '.images.agent' "$RH/daemon/settings.json")" "$FAKE_REHEARSAL_IMAGE" 'rendered images.agent'
assert_eq "$(jq -r '.calls[0].image' "$RH/daemon/lineup-probe.json")" "$FAKE_REHEARSAL_IMAGE" 'the probe ran on the built image'
assert_eq "$(jq -r '.writers.implementer.model, .review.model, .repository.base_sha' "$RH/daemon/settings.json" | tr '\n' ' ')" \
  "claude-haiku-5-5 gpt-6-luna $(upstream_tip) " 'the template lineup at the fetched tip'
assert_eq "$(jq -r '.rehearsal, .image, .image_source' "$RH/exit-root.json" | tr '\n' ' ')" \
  "true $FAKE_REHEARSAL_IMAGE built " 'state records the rehearsal'
assert_not_exists "$RH/daemon/freeside.db"
if grep -q '/cmd/freeside-project-image' "$CASE_DIR/go.log"; then ok; else report_failure "freeside-project-image was not built"; fi

begin_case "a rehearsal ignores another root's rig lease"
write_rig_manifest /elsewhere/daemon
run_rehearsal rh-leased
assert_rc 0
assert_line "$CASE_DIR/stdout" 'rehearsal=passed'
assert_not_contains 'rig lease'
rm -f "$RIG_MANIFEST"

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

begin_case "a second rehearsal whose builder sources are unchanged reuses the catalog's image and still probes"
# SHA2 moves only a prompt, so its builder sources match SHA1's.
REHEARSAL_BUILD=$SHA2 run_rehearsal rh-reuse
assert_rc 0
RH2=$RROOTS/rh-reuse
assert_eq "$(cat "$CASE_DIR/stdout")" "root=$RH2
image=$FAKE_REHEARSAL_IMAGE
image_source=reused
probe=$RH2/daemon/lineup-probe.json
rehearsal=passed" 'reusing rehearsal stdout'
assert_eq "$(catalog_db "$SHA2")" "$CATALOG1" 'catalog for unchanged builder sources'
assert_line "$CASE_DIR/project-image.args" "$CATALOG1"
assert_line "$CASE_DIR/project-image.args" -reuse-if-admissible
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/calls.log")" 'check-submission probe-lineup freeside-project-image probe-lineup ' 'reusing rehearsal calls'
assert_eq "$(jq -r '.image, .image_source' "$RH2/exit-root.json" | tr '\n' ' ')" "$FAKE_REHEARSAL_IMAGE reused " 'state records the reuse'
assert_exists "$RH2/logs/project-image.err"

begin_case "a build whose builder sources changed gets a new catalog and builds"
# A side commit, so REPO's HEAD, which other cases read, stays put.
blob=$(printf 'package projectimage\n' | git -C "$REPO" hash-object -w --stdin)
GIT_INDEX_FILE=$CASE_DIR/index git -C "$REPO" read-tree "$SHA1"
GIT_INDEX_FILE=$CASE_DIR/index git -C "$REPO" update-index --add --cacheinfo "100644,$blob,daemon/internal/projectimage/new.go"
tree=$(GIT_INDEX_FILE=$CASE_DIR/index git -C "$REPO" write-tree)
SHA_BUILDER=$(git -C "$REPO" commit-tree "$tree" -p "$SHA1" -m 'Change the builder')
git -C "$REPO" update-ref refs/heads/builder-change "$SHA_BUILDER"
CATALOG_BUILDER=$(catalog_db "$SHA_BUILDER")
if [[ "$CATALOG_BUILDER" != "$CATALOG1" ]]; then ok; else report_failure "a builder-source change kept the catalog"; fi
REHEARSAL_BUILD=$SHA_BUILDER run_rehearsal rh-builder-change
assert_rc 0
assert_line "$CASE_DIR/stdout" 'image_source=built'
assert_line "$CASE_DIR/project-image.args" "$CATALOG_BUILDER"
assert_exists "$CATALOG_BUILDER"

begin_case "--rebuild-image builds without trying reuse and records in the same catalog"
run_rehearsal rh-rebuild "$RMACHINE" --rebuild-image
assert_rc 0
assert_line "$CASE_DIR/stdout" 'image_source=built'
assert_line "$CASE_DIR/project-image.args" "$CATALOG1"
for reuse_flag in -reuse-if-admissible -source; do
  if grep -qx -- "$reuse_flag" "$CASE_DIR/project-image.args"; then report_failure "--rebuild-image passed $reuse_flag"; else ok; fi
done
assert_eq "$(jq -r '.image_source' "$RROOTS/rh-rebuild/exit-root.json")" built 'state records the rebuild'
assert_line "$CASE_DIR/stdout" 'rehearsal=passed'

begin_case "a failed image build or recipe proof exits 1 with the build log's tail and runs no probe"
FAKE_BUILD_FAILS=1 run_rehearsal rh-build-fails
assert_rc 1
assert_contains 'failed as root: fake HOME-dependent test'
assert_contains "if $REPO_SLUG is private, its image can't build without the App's token"
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/calls.log")" 'check-submission probe-lineup freeside-project-image ' 'calls after a failed build'
assert_not_exists "$CASE_DIR/probe.args"
assert_eq "$(grep -c '^image=\|^rehearsal=' "$CASE_DIR/stdout" || true)" 0 'image= and rehearsal= lines after a failed build'
assert_line "$CASE_DIR/stdout" "root=$RROOTS/rh-build-fails"

begin_case "a template whose policy submit would refuse stops at the input check before any spend (#4004)"
# #3208's template: a policy without the two specification-policy keys
# the submit parser requires.
BAD_TPL=$CASE_DIR/incomplete-template
cp -R "$REAL_TPL" "$BAD_TPL"
jq '[.[] | select(.key != "specification.max_iterations" and .key != "budgets.stage_active_time")]' \
  "$REAL_TPL/policy.json" >"$BAD_TPL/policy.json"
run_exit_root --rehearse --pass real --template "$BAD_TPL" --build "$SHA1" --machine "$RMACHINE" rh-bad-inputs
assert_rc 2
assert_contains 'specification policy key is missing: specification.max_iterations'
assert_contains 'rehearse again on a new root'
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/calls.log")" 'check-submission ' 'calls after refused inputs'
assert_not_exists "$CASE_DIR/review-credential.args"
assert_not_exists "$RROOTS/rh-bad-inputs/logs/project-image.err"
assert_eq "$(grep -c '^image=\|^rehearsal=' "$CASE_DIR/stdout" || true)" 0 'image= and rehearsal= lines after refused inputs'

begin_case "a build without the input check can't be rehearsed and runs nothing"
# A side commit whose dispatch has no check-submission, as a build from
# before #4004; REPO's HEAD stays put.
blob=$(printf 'package main\n' | git -C "$REPO" hash-object -w --stdin)
GIT_INDEX_FILE=$CASE_DIR/index git -C "$REPO" read-tree "$SHA1"
GIT_INDEX_FILE=$CASE_DIR/index git -C "$REPO" update-index --cacheinfo "100644,$blob,daemon/cmd/freesided/main.go"
tree=$(GIT_INDEX_FILE=$CASE_DIR/index git -C "$REPO" write-tree)
SHA_OLD=$(git -C "$REPO" commit-tree "$tree" -p "$SHA1" -m 'A build before the input check')
git -C "$REPO" update-ref refs/heads/old-build "$SHA_OLD"
REHEARSAL_BUILD=$SHA_OLD run_rehearsal rh-old-build
assert_rc 1
assert_contains "the build at $SHA_OLD has no freesided check-submission"
assert_not_exists "$CASE_DIR/calls.log"
assert_not_exists "$RROOTS/rh-old-build/logs/project-image.err"

begin_case "a failed probe exits 1 with the failed calls' lines and does not pass"
FAKE_PROBE_FAILS=1 run_rehearsal rh-probe-fails
assert_rc 1
assert_contains 'export stalled (fake)'
assert_contains "see $RROOTS/rh-probe-fails/logs/probe-lineup.err"
assert_not_contains 'rehearsal=passed'
assert_not_contains 'probe='

begin_case "a missing Codex reviewer store stops before the image build with the enrollment commands"
M=$CASE_DIR/machine.json
# shellcheck disable=SC2016 # $r and $review are jq's
make_machine "$M" "$RROOTS" '.exit_root.rehearsal.local_registry_port = "5099"
  | .settings.review.auth_snapshot = ($review + "/missing.json")'
run_rehearsal rh-no-review "$M"
assert_rc 3
assert_contains 'approval=codex_enrollment: '
assert_contains 'rehearse again on a new root'
assert_not_contains 'rehearsal=passed'
assert_eq "$(grep -c '^root=' "$CASE_DIR/stdout" || true)" 1 'root= lines'
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/calls.log")" 'check-submission ' 'calls after the enrollment stop'
assert_not_exists "$RROOTS/rh-no-review/logs/project-image.err"

begin_case "a reviewer token under an hour from expiry stops before the image build with the renewal command"
FAKE_REVIEW_CREDENTIAL_SHORT=1 run_rehearsal rh-short-review
assert_rc 3
assert_contains 'under the lifetime floor of 1h0m0s: fake; run freesided renew-codex first (fake)'
assert_contains 'rehearse again on a new root'
assert_contains 'Recover Expired Reviewer Credentials'
# The script shell-quotes each value the settings give.
rh_setting() { printf '%q' "$(jq -r "$1" "$RROOTS/rh-short-review/daemon/settings.json")"; }
assert_eq "$(grep '^approval=' "$CASE_DIR/stdout")" \
  "approval=codex_renewal: freesided renew-codex -db <root>/daemon/freeside.db \
-auth-identity $(rh_setting .agent_tree.review_auth_identity) -auth-store-root $(rh_setting .review.input_root) \
-auth-store $(rh_setting .review.auth_snapshot) -approved-recipe <approved_recipe>" 'the renewal command'
assert_not_contains 'rehearsal=passed'
assert_eq "$(grep -c '^root=\|^image=' "$CASE_DIR/stdout" || true)" 1 'root= and image= lines'
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/calls.log")" 'check-submission probe-lineup ' 'calls after the renewal stop'
assert_not_exists "$CASE_DIR/probe.args"
assert_not_exists "$RROOTS/rh-short-review/logs/project-image.err"

begin_case "a reviewer credential the check can't read fails before the image build with no renewal line"
FAKE_REVIEW_CREDENTIAL_BROKEN=1 run_rehearsal rh-broken-review
assert_rc 1
assert_contains 'input root is not a private directory (fake)'
assert_contains "see $RROOTS/rh-broken-review/logs/review-credential.err"
assert_not_contains 'approval='
assert_eq "$(tr '\n' ' ' <"$CASE_DIR/calls.log")" 'check-submission probe-lineup ' 'calls after the failed check'
assert_not_exists "$RROOTS/rh-broken-review/logs/project-image.err"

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
# The example machine file's port is a placeholder, and a missing key is
# refused alike.
run_rehearsal rh-placeholder-port "$MACHINE"
assert_rc 2
assert_contains 'a rehearsal needs exit_root.rehearsal.local_registry_port'
M=$CASE_DIR/no-port.json
make_machine "$M" "$RROOTS" 'del(.exit_root.rehearsal)'
run_rehearsal rh-no-port "$M"
assert_rc 2
assert_contains 'a rehearsal needs exit_root.rehearsal.local_registry_port'
M=$CASE_DIR/string-rehearsal.json
make_machine "$M" "$RROOTS" '.exit_root.rehearsal = "5099"'
run_rehearsal rh-string-port "$M"
assert_rc 2
assert_contains 'a rehearsal needs exit_root.rehearsal.local_registry_port'
M=$CASE_DIR/same-port.json
# shellcheck disable=SC2016 # $r and $review are jq's
make_machine "$M" "$RROOTS" '.exit_root.rehearsal.local_registry_port = 5000
  | .exit_root.repositories[$r].onboard_args += ["--local-registry-port=5000"]'
run_rehearsal rh-same-port "$M"
assert_rc 2
assert_contains "local_registry_port 5000 is onboarding's -local-registry-port"
run_exit_root --pass real --template "$REAL_TPL" --build "$SHA1" --machine "$RMACHINE" --rebuild-image rh-rebuild-no-rehearse
assert_rc 2
assert_contains '--rebuild-image applies only to --rehearse'
cp -R "$RROOTS/.rehearsal-images" "$CASE_DIR/catalog-before"
run_rehearsal .rehearsal-images
assert_rc 2
assert_contains 'a root may not be named .rehearsal-images'
if diff -r "$RROOTS/.rehearsal-images" "$CASE_DIR/catalog-before" >/dev/null; then ok; else
  report_failure "a refused .rehearsal-images root changed the catalog"
fi
assert_not_exists "$RROOTS/.rehearsal-images/exit-root.json"
M=$CASE_DIR/dangling.json
make_machine "$M" "$RROOTS" '.exit_root.rehearsal.local_registry_port = "5099" | .exit_root.onboard_args += ["-dns"]'
run_rehearsal rh-dangling "$M"
assert_rc 2
assert_contains 'must hold flags with values'
for n in rh-no-template rh-scenario rh-replace rh-placeholder-port rh-no-port rh-string-port rh-same-port rh-dangling \
  rh-rebuild-no-rehearse; do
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
