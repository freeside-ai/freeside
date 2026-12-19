# Compare a Saved Session Before Anything Resumes It

Work unit: #873. Tier A: it adds the rule that decides whether a successor
may resume a predecessor's provider session
(`internal/domain/session_compatibility.go`,
`internal/exec/stage/session_compatibility.go`) and changes what restart
recovery may launch (`internal/exec/stage/pipeline.go`).

## Decision

A saved session is resumable only when three things hold: both sides have
the same compatibility digest, the successor's adapter build has a passing
proof of exact resume for this launch, and the exact predecessor session is
still there. Everything else gets a named outcome and launches nothing.

- **The adapter says what its session is bound to.** It names a session
  format and any of route, model, effort, identity, and credential. The
  digest covers the adapter, that format, the launch digest, and those facts
  only. Cost owner, pricing, and an unbound credential generation can change
  without ending a session that doesn't depend on them.
- **Each fact comes from the admission.** A selection, adapter, launch, or
  route that isn't the admitted one is an error, not a difference.
- **Compatible and allowed are separate answers.** Compatibility may hold
  across invocations or selections. `ResumePrecondition` still limits a
  resume to one of each, and the launch that #408 adds keeps its own
  admission, lease, fence, and predecessor-absence checks.
- **The saved record is evidence only.** The stage intent can keep the
  digests, outcome, and reason. No code turns them back into a decision.
- **Recovery never starts an intent that continues its own session.** It
  holds the intent for an operator to stop, whatever outcome was saved.

## Rejected Options

- **Comparing the whole selection or treatment digest.** Both cover billing
  mode, pricing, or cost owner, so a change that can't affect a session would
  end it.
- **Comparing every fact for every adapter.** That refuses a session its
  harness could resume. An adapter that binds too little is caught by its
  own proof, which #408 has to supply.
- **Comparing the CLI version.** An update would end every session even when
  the format is unchanged. The adapter names the format for each side's
  build, and the proof belongs to the successor's build.
- **Treating a missing bound fact as equal to another missing one.** Two
  unknowns would then match. A side without a bound fact has no digest.
- **Calling unusable state invalid in every case.** Between two invocations
  or selections no resume needs that state, so the answer is a fresh
  invocation with the state as its reason.
- **Letting recovery launch on a saved `resume_compatible`.** The session,
  the proof, or the credential can have changed since it was saved.
- **A migration.** The record lives in the stage intent's JSON as an
  optional field. An intent without it proves nothing.

## What Stays True

- No adapter implements the session interface in production, and no writer
  adapter declares `exact_resume`. This unit changes no launch.
- A start with no continuation record recovers as it did before.
- No digest input, record, or error holds a credential or session content.
  The record names a session ID, limited to 128 characters of a fixed set.

## Rollout

The intent's JSON shape changed, so `IntentFormat` did too. An update to
this build waits for the stage runs the older build recorded.

## Refute-First Record

Confirmed and fixed:

- **A refusal raised while an intent was seeding was forgotten.** The driver
  kept a relaunch refusal only for the running phase, so Inspect would have
  reported a held seeding intent as running. The refusal now records its
  phase and is dropped when the phase moves.
- **A restart quarantined a held continuation** (found by an independent
  Gemini 4 Neon review). Startup reconciliation didn't know the refusal, so
  Inspect reported the intent as running and a Stop was refused. It now
  holds the intent, with a regression test that stops it.
- **The adapter was asked before the sides were checked** (same review). It
  could grant nothing, but an adapter error could hide an unadmitted side.
  Both sides are now validated first.
- **The record accepted a reason one selection can't give** (same review).
  A selection digest covers the adapter, model, and effort, so evidence that
  names one selection and says one of those differs is now refused.
- **One test proved less than it named.** With a route supplied, the
  treatment check hid the selection, adapter, and launch checks. The test
  now runs each mismatch without a route and keeps a separate route case.

Disproved: 21 single-condition mutations of the two gates, the recovery
refusals, and the record's validation each fail a test.

## Revisit When

- #408 adds an adapter's session contract and proof. If a harness binds a
  session to something outside the five facts, add the fact and raise
  `SessionCompatibilityEncodingVersion`.
- A resume has to cross invocations. That needs its own decision, since
  `ResumePrecondition` and recovery both assume one invocation.
