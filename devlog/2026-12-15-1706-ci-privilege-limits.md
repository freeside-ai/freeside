# Publication Checks CI Privilege Limits

Chose to gate publication on whether the default branch's CI would give a
pull request's code a privilege the trust profile doesn't allow, over the
digest-equality "trust drift" check, because any workflow edit on `main`
blocked every Freeside pull request until the owner re-ran onboarding. Owner
decision on #4790; plan revision 170.

## Owner Position

The default branch can't freeze for Freeside. The profile was re-approved
three times in a week (December 8, 9, and 14), and on December 15 the #4617
cutover proof passed specification, implementation, verification, and review,
then blocked at publication on `trust_profile_drift` after two routine CI
commits on `main`. #3140's post-merge acceptance doesn't fix this: it
accepts only workflow changes a Freeside-published pull request carried, and
most CI changes here come from sessions the owner runs by hand.

## Which Jobs The Limits Describe

The analysis used to count only `pull_request`, `pull_request_target`, and
`workflow_call` jobs, and the digest caught any new workflow on another
trigger. With the digest gone, every trigger that runs a Freeside branch's
code counts: pull-request review and review-comment events, `merge_group`,
`create` (Freeside creates its branch), `deployment` and
`deployment_status` (a preview deployment of Freeside's branch runs that
commit's code and workflow file), `workflow_run` (chained from the
candidate's own CI, the other privileged trigger GitHub warns about beside
`pull_request_target`), and `push` unless its branch filter
lists only the target branch or only tags. Chose that over matching
Freeside's branch names against the filter, because Freeside also pushes a
handed-back pull request's head to the branch a person named, and a pattern
that misses today can match a branch a later naming change creates. The PR
body's checks line keeps its own rule (`pushReachesBranches`), which treats
any literal name as missing. A
repository whose approved profile has a push-to-any-branch workflow holding
secrets now refuses until the owner raises the limit; Freeside's own
workflows filter `push` to `[main]` and are unaffected.

Events that run default-branch code (`issue_comment`, check, and status
events) still count only for artifact consumption. A job there
that checks out a pull request's head runs it with whatever the job holds.
Chose to leave them out over counting them, because counting them would
refuse every comment bot or deploy job that holds a secret and never
touches candidate code; whether a job checks out the head is a property of
the job's steps, the same class of gap as a script a workflow runs.

## The Four Gaps And Their Narrow Checks

The digest covered four things the yes/no limits don't describe. Each is
repository settings or platform state, never a commit on `main`, so each gets
its own check against the evidence of the audit the owner reviewed (the one
`workflow_audit_digest` names):

- **Platform workflows.** GitHub's `dynamic/` workflows (Dependabot, CodeQL
  default setup) have no readable content, so the audit derives no privilege
  from them. A `dynamic/` workflow active now that wasn't active in the
  reviewed audit refuses. That includes one the reviewed audit listed as
  disabled, which is stricter than "not listed": the owner reviewed it off.
  One that goes away or is disabled passes.
- **Environment protection, only while `allow_environment_secrets` is
  true.** The limit says pull-request jobs may reach environment secrets; it
  doesn't record the protection rules or branch policy that guard them. Any
  added, removed, or changed environment refuses while the key is true.
  While it's false, the limit already refuses any pull-request job that
  reaches an environment with secrets.
- **Runner inventory, only while `allow_self_hosted_ci` is true.** The limit
  says pull-request jobs may run on self-hosted runners; it doesn't record
  which. A runner (by name and labels) the reviewed audit didn't list
  refuses while the key is true.
- **Required workflows.** A ruleset's `workflows` rule makes GitHub run a
  workflow, possibly from another repository, on every pull request, and the
  analysis reads only this repository's workflow files. A `workflows` rule
  the reviewed audit's rulesets didn't contain, under the same enforcement,
  target, and branch conditions, refuses, so turning on a disabled ruleset
  or pointing it at the default branch counts. Disabled rulesets and other
  ruleset rules pass.

Publication fails closed when the reviewed audit's evidence can't be read,
because these checks have nothing to compare against without it.

## Gaps Never Covered

The digest pinned YAML text and local action files. It never covered what a
script a workflow runs does, or what a remote action's mutable ref resolves
to. Dropping the freeze loses nothing there, and the plan keeps naming both
as accepted gaps.

## Settings No Longer Pinned

These are still in the audit's evidence and digest, but a change to them no
longer stops publication:

- **Branch protection and rulesets other than required workflows.** They
  govern merging and required checks. Pull-request code acts only through its job's token, and whether
  that token can write is the token-permissions limit. Under a profile that
  allows write tokens, looser branch rules widen what that token can merge;
  the owner accepted write tokens there, and the plan's §14 advisory
  residual already names it. The PR body's checks line reads branch rules,
  and it now reads from the fresh audit, so it stays accurate.
- **The Actions policy** (allowed actions, SHA pinning). It decides which
  actions a workflow may name; every action runs with its job's authority,
  which the limits gate.
- **Whether Actions may approve pull requests.** Approving needs
  `pull-requests: write`, which only a write token holds, so the
  token-permissions limit gates it.
- **Default workflow permissions.** The analysis folds the repository
  default into each job that inherits it, and a crossing names the setting.

## The Issue-Automation Sets Stay

The `issue_comment` and `issues` sets keep their per-workflow content
digests. Those workflows run from the default branch with the repository's
secrets, and Freeside's text (partly agent-written) is their input. Whether
a workflow acts on that text is a property of its script, which no
privilege limit describes. Their drift never blocks publication: it pauses
the specification comment, refuses conversation replies, and sends
follow-up filings to a person.

## Keeping The Field Name

`workflow_audit_digest` stays in the profile and now means the audit the
owner reviewed, which the narrow checks compare against and onboarding's
review diff shows. Renaming it would change every stored profile's digest
and force a re-approval for a change that grants nothing.

## Owner-Approved Split

On December 16 the owner chose to close both safety gaps in the gate and
move steps 8–10 to #4796. Granting a privilege from a paired device needs
its own authority review. For now the refusal carries the detail and
raising a limit requires profile review. #3140 retains the advisory list
of non-PR jobs. Direct privilege checks supersede its merge attribution.

## Refute-First Results

Five fresh-context review rounds tried to break the three claims the change
rests on.

- **A privilege reaches pull-request code without the digest: confirmed,
  fixed.** A new `on: push` workflow with secrets ran on Freeside's pushed
  branch and set no fact; in round two, a new `workflow_run` job checking
  out the candidate's head did the same, and a ruleset could add a required
  workflow; in round three, a `deployment_status` job on a preview
  deployment of Freeside's branch did the same; in round four, a push
  workflow filtered to the literal branch of a handed-back pull request,
  and a disabled ruleset's required workflow turned on, did the same. The
  trigger widening and the required-workflows check close them.
- **Attribution names the wrong job: disproved.** Every fact goes through
  one grant that keeps the first source per axis, workflows are visited by
  path and jobs by name, and a local action's grant names its calling job.
- **The reviewed-evidence read fails open: disproved.** A missing lookup
  (a trust source without the reviewed read), a missing row, a read error,
  a binding mismatch, a decode failure, and a fresh audit without evidence
  each refuse, on the store-backed prepare and outcome repair, the non-store
  publisher, and the drain.
- **The named commit can be unrelated: confirmed, fixed.** The lookup reads
  the workflow file's history, so a crossing a setting causes now names no
  commit, and the refusal says "workflow last changed in commit", which
  stays true when a local action or environment caused the crossing.
- **The convergence CI line comes from a stale audit: confirmed, fixed.**
  Reading the newest audit no later than the intent's creation took the
  run's reservation time, which can be hours before the publication
  audited. Convergence now reads the repository's newest audit, which is
  the publication's own or a later observation of the same default branch;
  the worst case is one edit of the PR body's checks line when CI changed
  since. Storing the audit's ID with the intent would pin the
  publication's own, but it changes the intent's payload, which a retry
  must reproduce byte for byte.
- **A pushed branch runs its own base's workflows, confirmed (#4791).**
  A safe tip masked an unsafe, unreadable, or mismatched base on prepare
  and repair. A moved handoff can change the candidate's target without
  changing the files it carries. Read the content-bound authorization's
  base and check that tree as well as the tip when they differ. The
  additional GitHub reads buy coverage for jobs that run from the pushed
  commit. Keep the tip as the stored observation for the PR checks line.
  Look up a crossing's workflow history at the tree that failed.
- **The tip can advance during the second audit, confirmed and fixed.**
  Re-read the branch after collecting the base and refuse if it moved.
  Unknown workflow states could also hide a job or comment trigger. The
  auditor now rejects them and counts a file still present in the pinned
  tree even when the live workflow list reports it deleted.
- **Review replies reach unreviewed workflows, confirmed (#4792).**
  Review summaries and conversation replies post through issue comments.
  Recheck the live default branch before dispatch, including retries, and
  check the profile again when claiming the send. An unreadable audit
  leaves the intent pending. Drift refuses it. Inline replies go to a
  different endpoint and never fire this event.
  The reply fixture needed explicit approval of the empty set. With that
  approval, matching replies post and adding a workflow refuses them.
- **A new default branch can escape the reply audit, confirmed and fixed.**
  The old branch can stay put while GitHub changes the default. Verify
  repository identity and default branch again after the audit. A change
  leaves the reply pending for a fresh check on the next sweep.
- **The target can differ from the live default, confirmed and fixed.**
  A repository can keep its old branch or configure a release branch as
  the target. A privileged `workflow_run` on the live default could then
  escape both tree checks. Audit that branch too when it differs, keeping
  the configured target usable. A switch during the reply audit also
  invalidates a refusal observed on the previous default.
- **A target-only push could run the candidate, disproved.** A declared
  branch and a hand-back successor both reject a head equal to the PR
  target. A different default branch can be the hand-back head. Keep
  counting its push jobs on the candidate tree. The earlier wording
  assumed the configured target was always the default.
- **Environment comparison refuses on response changes GitHub makes:
  allowed.** The check compares each environment's recorded JSON, so a new
  field in GitHub's response refuses while `allow_environment_secrets` is
  true. That fails closed and costs a profile review.
- **An environment's branch policy loosens under OIDC alone: allowed.**
  With `allow_oidc` true and `allow_environment_secrets` false, a looser
  branch policy lets a pull-request job mint an identity token carrying
  that environment's claim. The owner allowed identity tokens, and a cloud
  trust policy that keys on the environment claim is the owner's to scope.

Revisit when a privilege appears that pull-request code can reach through a
setting none of the limits or narrow checks describes.
