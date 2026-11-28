# Tell the Operator About a Held Re-Check

After #3381, a restarted intent whose current-policy re-check fails
retryably is held until the check gets an answer. The hold ran before
recovery, so neither recovery's grace (#1181) nor its notice (#3428) saw
it, and it could last forever with only a Debug log. #3654 times the hold
and raises the existing `stage_recovery_stalled` notice after
`RecoveryNoticeAfter`. The work is Tier A by path
(`internal/exec/stage/driver.go` and `pipeline.go`).

## Decisions

- **Chose a notice over abandoning the hold after the grace.** Abandoning
  would mark a finished agent run failed because GitHub was down for half
  an hour, and a person would have to retry it. The slot it frees can't
  start production work in the same outage, because a new start needs the
  same GitHub answer. The issue's planning made this choice.
- **Left `commitAuthorUnavailable` alone.** A DNS not-found error is also
  what an offline machine reports, and a certificate failure can come from
  a captive portal or a wrong clock. Quarantining those would bring back
  the #3381 defect. The timed notice covers every cause without a list of
  error types, so a permanent cause is named to the operator instead of
  being classified.
- **The hold has its own clock.** Sharing `deferred` would let a long hold
  make recovery's first retryable failure abandon the export at once.
- **Each notice is matched to the source that raised it, departing from the
  plan.** The plan resolved a notice only when its invocation had neither a
  deferral nor a hold. An exported intent can carry an unnoticed deferral
  into a hold. Under the plan's rule, the hold's "never abandons the wait"
  notice would then stay open after the hold passed, while the deferral's
  grace could abandon the run. Acceptance 4 forbids that.
- **A raise keeps its check running until the hook returns.** The hook
  writes to the store, so it runs with the driver's lock released. The
  plan's order let an intent turn terminal and resolve before the raise
  landed, which would leave the item open for good. The hold now stays
  while its raise is in flight, and the raise resolves it afterward when
  the intent ended meanwhile.
- **A resolve that raced a new stall makes that stall raise again.** The
  resolve also runs with the lock released. One delayed past a new stall's
  raise closes the new notice, and the hold made that window milliseconds
  wide where it had needed a fresh five-minute deferral. When the stall is
  no longer ended after the resolve, its noticed mark is cleared; the store
  files nothing while a notice is open, so an extra raise is harmless.

## Costs Accepted

- **One open notice per invocation.** If a deferral's notice is already
  open when a hold reaches its bound, the operator keeps the deferral's
  text, which says the run is abandoned after the grace. The review
  reproduced this. The contract keeps the notice's resolve rule, so the
  hold doesn't replace it.
- **A deferral's clock keeps running through a later hold.** An export that
  failed recovery once, then was held past the grace, is abandoned at its
  next retryable recovery failure. Recovery's grace is a non-goal, and this
  is unchanged.
- **Two waits stay untimed**, both by contract: startup `Reconcile`'s one
  held check, and the locked re-check that `Inspect` runs after a check
  passed. The review showed the second can repeat with no notice while it
  keeps failing. In production the authority's cached author usually
  answers it.
- **A duplicate resolve is possible** when two callers see the same ended
  hold. The store's resolve is idempotent.
- **Three rare notice errors stay.** The review reproduced each with probe
  tests, and each misleads an advisory notice without changing what runs.
  A resolve forgets a newer stall that is raised and ends between the
  resolve's store commit and its next lock. Two failed resolves followed by
  a successful export raise leave the hold's text open. And a hold that
  starts while recovery runs can outlive a live session and report its
  length too; that needs the check to miss the cached author or a store
  lookup to fail then. The guards for these would add more state than the
  harm warrants.

## Refute-First Record

The lead's checks and a fresh-context reviewer each tried to prove the
change wrong:

- The notice printing a credential: disproved by trace.
  `publish.APIError` prints only the path and status, the token and the App
  JWT travel only in headers, and decode errors are fixed text. A probe of
  Go's `http.Client` failures (refused dial, URL userinfo, bad header, TLS,
  bad scheme, proxies with passwords) printed no secret.
- A hold turning into a pass: disproved by reading and by mutation. Only a
  nil error on a live context records a passed check.
- The hook running under the driver's lock: disproved by reading every
  call; each one releases `mu` first.
- The clock not running because the engine stops inspecting: disproved by
  trace. The engine inspects a held invocation on every pass, and a stopped
  task's until it settles, so a hold that ends there resolves too.
- A raise landing after its hold ended, and a stale resolve closing a newer
  notice: both real, found by the lead and the reviewer. Both are fixed
  with channel-ordered tests that fail without the fix.
- The tests passing without the change: the reviewer tried 27 mutations of
  the stage code. Four survived, and each of those now fails a test. A
  second review of the fixed revision tried 27 more and found no blocker;
  its one survivor, the raise ignoring the check's context, also fails a
  test now.
- Data races: none under `go test -race` of the stage package.

The trace also found that a keystore file error counts as unreachable, so
it holds where #3381's note says it is refused. The classifier is out of
scope here. Follow-up: #3811.

## Revisit When

- A held re-check is seen lasting past its notice for a cause the operator
  can't fix, or the notice proves too noisy during ordinary outages.
- The deferral and hold notices are seen overlapping often enough that the
  one-open-notice rule misleads an operator.
- `StageRecoveryNotice` stops deduplicating by invocation. Raising again
  after a raced resolve relies on it.
