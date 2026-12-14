# Let An Extra Execution Host Run CI

Found during the #4617 cutover. Plan revision 167.

## Decision

**The owner chose to keep the `fleet-mini` CI runners and change the plan to
allow their limited use**, over taking the runner off `mini-m6-24-01`.

Revision 137 said no execution host may be a self-hosted Actions runner for a
managed repository, because each run's provider token passes through the host.
On 2026-12-10 #4489 sent some of Freeside's macOS jobs to the two minis
(`2026-12-10-0915-fleet-mini-macos-ci.md`), and that note didn't mention the
rule. `mini-m6-24-01` is also a named execution host on `prod`, so the two
conflicted. The conflict surfaced when onboarding for the cutover printed
`allow_self_hosted_ci: false -> true`.

## Why The Narrower Rule Is Enough

- **The token passes through the run account, not the whole host.** Runs use
  `agent`. The runners use `ci`, a standard account that fleet creates so a
  job can't read what `agent` holds. The plan now forbids a runner on the run
  account, and any runner on the daemon's host, where the App key and the
  owner's credentials also sit.
- **Few Freeside jobs go there.** `pull-request.yml` sends a pull request's
  macOS jobs to `fleet-mini` only with the `approved` or `needs-rework`
  label, and `push` jobs on `main` go there too. The same `ci` account also
  runs jobs for two of the owner's other repositories, fleet and straylight,
  with no label check.
- **Outside forks can't start a job alone.** The fork policy is
  `all_external_contributors`, read back from GitHub on 2026-12-14.

## What The Owner Accepts

The label check is routing, not a wall. Code on a branch of the repository can
run on a mini as `ci` before the owner reviews it, in three ways:

- **A workflow edit.** GitHub runs the pull request's own workflow files, so a
  branch can ask for `fleet-mini` itself. Freeside's profile is `advisory`, so
  its candidates may make such an edit, and so may a hand-run agent session.
- **A push while labeled.** The check reads only whether the label is there.
  For `needs-rework`, running reworked commits is the point.
- **A job that adds the label.** An edited workflow can ask for a token that
  pushes commits or adds `approved`. The lander checks who added the label,
  but `pull-request.yml` doesn't.

Both notes that allowed candidate workflow edits
(`2026-11-12-0840-advisory-automation-control.md` and
`2026-11-12-0908-freeside-unprotected-paths.md`) said to revisit the choice
when a self-hosted runner is added. This note is that review: the owner keeps
workflow edits publishing.

What such a job could reach is in plan section 14, CI privilege crossing. The
separation between `ci` and `agent` was read from fleet's documentation, not
tested here.

## Rejected

- **Take the runner off `mini-m6-24-01`.** It keeps revision 137 whole, but
  halves the runners that clear approved pull requests.
- **Hold every workflow edit Freeside makes.** It closes one of the three
  early-run paths, and reverses revision 118 to do it.

## Revisit When

- A workflow edit the owner hasn't reviewed runs a job on an execution host.
- Anyone but the owner gains triage, write, or admin access to the repository,
  or joins the organization.
- A runner can be limited to chosen workflows, or moves to a machine that
  isn't an execution host.
