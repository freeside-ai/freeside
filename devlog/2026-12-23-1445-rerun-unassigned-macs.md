# Rerun Mac Jobs GitHub Never Placed, From Outside CI

Chose a script that an agent or person runs against one unapproved pull
request over a workflow that reruns by itself, because the workflow would make
Freeside refuse to publish until the owner widened a trust limit. The agent
made this choice while handling #4822; the owner can revise it.

## What Fails

GitHub runs short of hosted Macs and drops a job it can't place after about 15
minutes. Measured over 702 `pull-request.yml` and `swift-build-cache.yml`
runs from 2026-12-09 to 2026-12-23:

- **GitHub says so.** 144 `xcode-27` jobs carry the annotation "not acquired
  by Runner of type hosted even after multiple attempts". A GitHub product
  manager for Actions confirmed capacity peaks on 2026-12-13, and expects
  service roughly back to normal over January and February, in
  <https://github.com/orgs/community/discussions/211885>.
- **Our own concurrency isn't the cause.** While 134 of the 144 waited, there
  was a moment with no hosted Mac job of ours running.
- **The older image is no refuge.** 44 `macos-26` jobs failed the same way.
- **Reruns work.** 86 pull-request jobs were dropped at least once. 75 got a
  Mac later in the same run: 50 after one loss, 17 after two, and 8 after
  three to six, which is why the script allows 10 reruns. The other 11 got
  none in the attempts their runs had.
- **Losses follow the working day.** None fell between 00:00 and 13:00 UTC.

## Rejected

- **A `workflow_run` workflow that reruns failed jobs.** It is the usual fix
  and it works elsewhere, but it needs `actions: write`. The publish audit
  counts `workflow_run` as a job a Freeside branch can start, so
  `EvaluateTrustLimits` refuses every publication while the profile's
  `pr_github_token_permissions` is `read_only`. Raising that limit covers all
  pull-request jobs, not just this one, for a shortage expected to pass.
- **The same rerun on a schedule.** The audit allows it, but GitHub starts our
  four-hourly schedule about every six hours, with gaps up to 12.
- **Retry jobs inside the run.** They need no write token, but the dropped job
  stays `cancelled` beside a green `required`. The landing engine and the
  check watchers count any cancelled check as red.
- **Unapproved work on `fleet-mini`, or a label added to get there.** The
  issue rules both out, and `2026-12-14-1025-ci-runners-on-extra-hosts.md`
  limits what those hosts accept.
- **Paid `xcode-27-xlarge` runners.** Spending is the owner's call.

## Revisit When

- The script often exits 3, or people keep forgetting to start it.
- GitHub's hosted Macs are placed reliably again; then the script can go.
- The trust audit can tell a rerun-only token from a general write token.
