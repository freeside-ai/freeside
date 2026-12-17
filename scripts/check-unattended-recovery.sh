#!/usr/bin/env bash
# check-unattended-recovery.sh: run the unattended recovery scenarios and
# show each one's outcome on this revision.
#
# Usage: bash scripts/check-unattended-recovery.sh
#
# Every scenario is a set of focused daemon tests that run once, uncached,
# through `scripts/check.sh daemon test`, so they keep that harness's run
# limit, sandbox, and decoy. They use temporary roots, fake executables and
# drivers, and no live host, provider, or database. A scenario's tests assert
# the behavior its outcome names, so a passing run confirms that outcome:
#
#   keeps_serving       the approved build stays available through the fault; the
#                       fixture launches no agent from it
#   recovers_unaided    the held work goes on by itself once the prerequisite
#                       returns, with no operator action
#   retries_unaided     the daemon starts again by itself once the prerequisite
#                       returns; the fixture ends before agents run again
#   needs_intervention  the fault names an operator action, and nothing in the
#                       fixture clears it without one
#   holds               the negative control: nothing dispatches while an
#                       operator stop is in force, even after the fault clears
#
# A needs_intervention outcome is a finding about the revision, not a failed
# check. A scenario whose tests fail, or whose tests the run never reports
# passing (a renamed or removed test), prints "unconfirmed" and fails the
# script. daemon/README.md (Measure Unattended Availability) records the
# baseline.
#
# Exit codes:
#   0  every scenario's tests passed, whatever outcomes they confirm
#   1  a scenario is unconfirmed, or the test harness failed
#   2  usage error

set -euo pipefail

if [ "$#" -ne 0 ]; then
  echo "usage: bash scripts/check-unattended-recovery.sh" >&2
  exit 2
fi

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

SCENARIOS=(
  "package_removal|keeps_serving|the cordon still accepts the approved Claude and Codex builds, from retained copies, after their vendor removes them; an unapproved replacement is refused|TestClaudePinSurvivesItsVendorRemovingTheApprovedBuild TestClaudePinRepairsOnlyFromApprovedBytes TestCodexPinSurvivesPackageRemovalAndRejectsUnapprovedRecovery"
  "failed_candidate|needs_intervention|an agent CLI that is missing or changed, with no approved bytes left, fails the cordon's proof but not the start; freesided settings refresh-cordon saves the installed build|TestAnUnavailablePinComposesTheCordonWithAFailedProof TestRefreshCordonSavesOnlyTheConfirmedInstalledBuilds"
  "restored_tool|retries_unaided|a daemon refused for a missing container CLI starts again by itself once the CLI answers; the fixture then fails the next start check|TestAMissingContainerCLIStartsAgainOnceItReturns"
  "restored_host|recovers_unaided|a held attempt starts on its host once the condition clears, or moves to a healthy host; one notice per host condition|TestReadmissionWaitsWhenNoOtherHostIsOpen TestReadmissionMovesAnAttemptOffAHostThatIsAway TestHostTroubleLifecycle"
  "stop_control|holds|no dispatch while stopped, including a held admission whose fault cleared; the held work starts after resume|TestStopUnattendedHoldsDispatchUntilResume TestStopHoldsAReplayedRecordedAdmission"
)
PACKAGES=(./internal/cordon/ ./internal/daemoncompose/ ./cmd/freesided/ ./internal/engine/ ./internal/integration/)

names=()
for scenario in "${SCENARIOS[@]}"; do
  IFS='|' read -r _ _ _ tests <<<"$scenario"
  read -r -a scenario_tests <<<"$tests"
  names+=("${scenario_tests[@]}")
done
pattern="^($(IFS='|'; echo "${names[*]}"))\$"

log=$(mktemp "${TMPDIR:-/tmp}/check-unattended-recovery.XXXXXX")
trap 'rm -f "$log"' EXIT

harness=0
bash "$ROOT/scripts/check.sh" daemon test -- -count=1 -v -run "$pattern" "${PACKAGES[@]}" >"$log" 2>&1 || harness=$?

unconfirmed=0
printf '%-18s %-20s %s\n' scenario outcome note
for scenario in "${SCENARIOS[@]}"; do
  IFS='|' read -r name outcome note tests <<<"$scenario"
  read -r -a scenario_tests <<<"$tests"
  shown=$outcome
  for test in "${scenario_tests[@]}"; do
    if ! grep -Eq "^--- PASS: ${test} " "$log"; then
      shown="unconfirmed"
      note="${test} did not pass"
      break
    fi
  done
  [ "$shown" != unconfirmed ] || unconfirmed=1
  printf '%-18s %-20s %s\n' "$name" "$shown" "$note"
done

if [ "$harness" -ne 0 ] || [ "$unconfirmed" -ne 0 ]; then
  echo "check-unattended-recovery: daemon test exited $harness; its log ends:" >&2
  tail -n 40 "$log" >&2
  exit 1
fi
