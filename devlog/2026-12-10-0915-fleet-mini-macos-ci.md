# Route Approved, Handed-Back, and `main` macOS CI Jobs to `fleet-mini`

GitHub-hosted `xcode-27` runner queues blocked merging approved PRs. As an
emergency measure, the owner authorized running Freeside's macOS CI jobs for
landing and rework on the two Mac minis in `fleet` (`fleet-mini`, under the
existing `ci` account) after tightening the repository's fork-PR approval
policy.

## Owner Decisions (2026-12-10)

- **Hardened fork-PR approval policy first:** Changed `freeside-ai/freeside`
  `approval_policy` from `first_time_contributors` to
  `all_external_contributors` before registering any self-hosted runner.
- **Route `approved`, `needs-rework`, and `push` to `main` macOS jobs to
  `fleet-mini`:** In-repo PRs carrying `approved` (for `land-approved-prs`) or
  `needs-rework` (for `fix-handed-back-prs`) run their macOS jobs on
  `fleet-mini`; unapproved PRs and fork PRs default to `xcode-27`. Post-merge
  `push` to `main` macOS jobs (`daemon-ci`'s `macos-main` and `app-ci`'s
  `swift-build-cache`) also run on `fleet-mini`.

## Decisions

- **Chose `all_external_contributors` as the fork security boundary rather than
  relying on workflow label checks alone.** On `pull_request` events, GitHub
  executes the PR branch's workflow file, so a fork PR can remove any `if:`
  label or environment check. GitHub has no native per-label permission to
  restrict `approved`, and `freeside-ai` is on the Free org plan (no
  `restricted_to_workflows` runner-group policy). Today `bennelsonweiss` is the
  only collaborator and org member, so `all_external_contributors` prevents any
  outside fork PR from running any workflow without an explicit maintainer
  click.
- **Chose to keep `pull-request.yml` triggered on `opened, synchronize,
  reopened` (omitting `labeled`).** Including `labeled` would flood the two
  minis with stale pre-rebase runs whenever multiple PRs are bulk-labeled
  `approved` before a landing batch, and would force a redundant CI run on
  PRs that are already green on `main`'s tip. Every PR `land-approved-prs`
  rebases and every rework `fix-handed-back-prs` pushes fires `synchronize`,
  dedicating both minis to one PR at a time. A single PR already on `main`'s
  tip with a stuck hosted run can be switched to `fleet-mini` by closing and
  reopening it (preserving its head OID and approval).
- **Chose to include `needs-rework` beside `approved`.** `fix-handed-back-prs`
  pushes reworked commits while `needs-rework` is set and `approved` is absent,
  waiting for green required checks before re-adding `approved`. Only a
  collaborator with triage or higher can apply either label, and `select`
  requires `head.repo.full_name == github.repository`.
- **Chose self-hosted compatibility fallbacks that preserve `xcode-27`
  behavior:** `DEVELOPER_DIR` selects `/Applications/Xcode.app` on `fleet-mini`
  and `/Applications/Xcode_27.2.app` on `xcode-27`; `Turn Spotlight off` skips
  `sudo mdutil` when `runner.environment == 'self-hosted'`; `Resolve the Swift
  build key` derives `self-hosted-macos-<productVersion>` when `ImageOS` is
  unset on a self-hosted runner (keeping `convergence` and `swift-build-cache`
  byte-for-byte equal and separating self-hosted caches from hosted caches);
  `Restore the SwiftPM mirror` and `Link the SwiftPM mirror into SwiftPM's
  cache` skip on self-hosted runners so Freeside does not overwrite `ci`'s
  shared `~/Library/Caches/org.swift.swiftpm/repositories` path while
  Straylight builds run on the same box; and `FREESIDE_SCREENSHOT_OUTPUT`
  scopes screenshot mismatch dumps into `${{ runner.temp }}` so persistent
  runners never upload renders left behind by an earlier job.

## Review

Round 1, Codex gpt-6.2-sol at high effort, told to refute both diffs:

- **Fixed: persistent `ci` temp dir leaked older screenshot dumps into mismatch
  artifacts.** Scoped `FREESIDE_SCREENSHOT_OUTPUT` and the artifact upload path
  to `${{ runner.temp }}/freeside-screenshot-regressions`.
- **Fixed: SwiftPM mirror symlink under `~/Library/Caches/org.swift.swiftpm`
  could race or leave a dangling symlink for Straylight jobs sharing `ci`.**
  Skipped both mirror restore and symlink steps when
  `runner.environment == 'self-hosted'`, using `ci`'s persistent SwiftPM cache.
- **Declined: omitting `labeled` leaves an already-up-to-date PR on `xcode-27`
  until reopened.** Deliberate tradeoff to avoid flooding two minis on bulk
  approval and re-running CI on already-green PRs; closing and reopening the
  single affected PR (or landing any behind-`main` PR first) switches it to
  `fleet-mini` without changing its head OID.

## Live Proof Findings (2026-12-10)

Running `#4489` live on `fleet-mini` passed `convergence` (Swift tests,
screenshot regressions, and `swift-format`), `app / apps` (`xcodebuild`), and
`scripts / Mac installer`, and exposed two persistent/headless LaunchDaemon
issues that were fixed on `#4489`:

- **Go module cache tar extraction failed on read-only `0555` directories:**
  `actions/cache@v4` on `GOMODCACHE` logged `Can't unlink already-existing
  object: Permission denied` against `/Users/ci/go/pkg/mod`. Skipped `Cache Go
  modules` when `runner.environment == 'self-hosted'` in `daemon-ci.yml` and
  `convergence-ci.yml` so `fleet-mini` uses `ci`'s persistent module cache.
- **`/usr/bin/nohup` exits 127 inside a headless `LaunchDaemon`:** Apple's
  `/usr/bin/nohup` calls `_vprocmgr_detach_from_console(0)` before `execvp` and
  exits 127 (`can't detach from console`) when running under `ci`'s `system`
  LaunchDaemon (`DesktopSession: false`, `Console: false`). That caused
  `TestHostLaunchThatDiedWhileTheDaemonWasDownEndsLost` to see a dead zombie
  `nohup` before killing `supervisor` or `agent`. `spawnSurvivors()` in
  `daemon/internal/cordon/fakeagent_darwin_test.go` now probes
  `/usr/bin/nohup /usr/bin/true` and falls back to `/bin/sh -c "trap '' HUP;
  exec /bin/sleep 600"` only when stderr reports `"can't detach from console"`,
  preserving `/usr/bin/nohup` on GUI hosts and all three live-survivor
  assertions everywhere.

## Revisit When

- Any collaborator with triage, write, or admin access is added to
  `freeside-ai/freeside` or the `freeside-ai` organization.
- GitHub-hosted `xcode-27` queues recover enough to return macOS CI to hosted
  runners, or self-hosted runners become permanent and move to an isolated
  account or ephemeral VM.
