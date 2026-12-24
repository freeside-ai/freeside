# Hand Over Local Updates and Reuse Janitor Tokens

Work unit: #5025 (tracker #5032). Plan revision 180 (`docs/plan.md` Sections
5.2, 5.7, 10, and 13). On 2026-12-24 the owner made four decisions that replace
drain-wait as the default local update model, separate post-start writer prompt
trust from template re-rendering, let interruptible daemon-side work exit
promptly during a drain, and let the installation janitor reuse its in-memory
read-only token under a three-strike exposure cap.

These decisions revise plan revisions 116
([graceful updates note](2026-11-11-1630-graceful-updates-and-version-skew.md)),
162 ([cordoned runs outlive update](2026-12-11-0941-cordoned-runs-outlive-update.md)),
and 174 ([intent format stamp](2026-12-17-0823-intent-format-stamp.md)), and
revise the 2026-10-13
([janitor token holds](2026-10-13-1015-janitor-token-holds.md)) and 2026-10-14
([durable mint holds](2026-10-14-1254-durable-mint-holds.md)) janitor-hold
decisions. Implementation is tracked in #5027, #5028, and #5029; until those
units merge, the shipped build keeps its current behavior.

## Changed Assumptions

Two assumptions behind the earlier decisions no longer hold:

- **Ward is retired, and cordoned runs already run under out-of-process
  supervisors.** Revision 116 (2026-11-11) assumed in-process Ward sessions
  that daemon shutdown canceled (`Driver.Close` waited for Ward teardown), so
  waiting for every launch was the only non-destructive path. Since Ward
  retirement (revision 163), every cordoned writer and cordoned review runs
  under its own per-run supervisor (`freesided cordon supervise`), which
  outlives a daemon restart. Revisions 162 and 174 kept running cordoned
  writers only when both `launcher_build` and `IntentFormat` matched verbatim,
  a conservative shortcut that falls back to waiting whenever any file in the
  launcher source closure or any prompt wording changes.
- **Per-pass janitor minting opens 2,880 fault windows per installation every
  day.** At the 30-second default cadence (`defaultJanitorInterval = 30 *
  time.Second` in `daemon/internal/daemoncompose/startup.go`), per-pass mint
  and immediate revocation in `daemon/internal/publish/janitor.go` runs 2,880
  mint/revoke cycles per installation per day. Under the 2026-10-13 and
  2026-10-14 single-strike hold, one transient network drop, 5xx response, or
  shutdown race during any of those windows locks out production execution for
  69 minutes on a read-only `metadata: read` enumeration token.

## Decisions

Each choice below is the owner's, of 2026-12-24:

1. **Chose versioned handover as the default local update model over
   drain-wait or exact source-stamp equality** (Follow-up: #5028, #5029).
   Local updates keep the drain as the admission barrier (accepting
   submissions, starting no new launches) and hand eligible running cordoned
   writers and eligible cordoned reviews on the daemon's host over to the
   replacement build under their existing supervisors whenever both builds can
   exchange the versioned records and controls those runs need. Exact equality
   of `launcher_build` and `IntentFormat` is a poor proxy for local
   compatibility: source hashes move on unrelated edits that leave the record
   wire format compatible. Drain-wait stays the fallback whenever
   compatibility is missing, unknown, or broken (such as a breaking format
   change that drops reader compatibility), for non-handoverable runs (such as
   uncordoned Simulator or desktop-control launches), and for running launches
   on an extra execution host whenever `launcher_build` changes, because
   remote hosts reject control, collection, export, and cancel RPCs across a
   launcher-build mismatch (`ErrBuildMismatch`) and cannot replace their
   launcher while holding a launch. `--force` stays an explicit escape hatch.
   This change covers only which work must finish before a local swap: remote
   execution-host control, collection, and admission keep their exact
   `launcher_build` rule (revisions 137, 159, and 173; tracked separately on
   #3113), and #5017 owns the startup execution-readiness and rollback
   boundary.
2. **Chose authenticating the launch-time rendered prompt across post-start
   phases over re-rendering from the new build's template** (Follow-up:
   #5028). Today `daemon/internal/exec/stage/state.go:648-661` re-renders the
   prompt from admitted inputs on every read and quarantines the run on any
   mismatch, so a harmless template wording change breaks handover for
   in-flight writers. Once a cordoned writer launch has actually started,
   collection, export, pending import, and commit authenticate the launch-time
   rendered prompt bound to that launch; a tampered or unauthenticated prompt
   still fails closed. Unstarted attempts and fresh relaunches keep current
   admission, policy, and prompt rendering checks. Because
   `daemon/internal/exec/stage/cordon.go:121-125` records `phaseRunning`
   before `port.Launch`, the phase alone cannot prove a writer started; the
   implementing unit (#5028) must distinguish started launches from pre-launch
   state while preserving run-end proof, per-run isolation, export gates,
   delivery rules, outcome checks, and single-writer authority.
3. **Chose prompt exit and idempotent re-run or resume for interruptible
   daemon-side work over waiting minutes or preserving check processes**
   (Follow-up: #5029). Daemon-side verification waits and host checks,
   background probes, and publication passes exit promptly during an update
   drain instead of blocking the swap for minutes. On the replacement build
   (or after a canceled drain), interrupted verification and host checks run
   again cleanly against the immutable imported commit, probes repeat, and
   publication resumes from durable intent (`docs/plan.md` Section 5.9)
   without duplicating external effects, never losing agent work or completed
   reviews. Credential mutation leases, CLI sign-in leases, janitor pre-swap
   quiesce, and launches that cannot hand over remain non-interruptible and
   still hold the swap.
4. **Chose in-memory janitor token reuse, a three-strike durable exposure
   budget, and pre-swap quiescing over per-pass mint-and-revoke with a
   one-strike 69-minute lockout** (Follow-up: #5027).
   - **In-memory reuse:** The janitor reuses one validated `metadata: read`
     installation token per installation in daemon memory for grant
     enumeration only. Pre-token installation checks,
     `repository_selection: selected`, minimum read scope, complete pagination
     before trusting returned pages, and the ban on logging, persisting, or
     exposing the token to workers remain unchanged. Reuse never extends stale
     grant authority because every pass still checks live installation state
     and full paginated grants against current trusted bindings.
   - **Three-strike exposure budget:** Replace the single-hold lockout with a
     durable per-installation budget of at most three unexpired exposure
     records within the conservative 69-minute expiry window (GitHub's
     60-minute installation token lifetime plus the 9-minute clock-skew
     allowance). Preserving the 2026-10-14 write-before-mint invariant, the
     janitor commits a durable exposure record with its 69-minute deadline
     before each mint request leaves (never storing any token on disk) and
     keeps that record active for the lifetime of the potentially live token,
     whether it is cached in memory for reuse, ended with an uncertain mint
     outcome, or failed revocation. A record is released only on a proven
     refusal or unsent request, on proven revocation (including idle-token
     revocation during pre-swap quiesce), or once it passes its 69-minute
     expiry deadline. Under normal operation one live reused token holds one
     active record; a single transient network drop, failed revocation, or
     crash leaves one unresolved record and lets the next pass mint a fresh
     token (two active records) instead of halting production execution for 69
     minutes. Once three unexpired exposure records exist for an installation
     (for example, two unresolved faults plus one live reused token, or three
     unresolved faults after crashes), further minting for that installation
     is blocked until active exposure falls below three (because a retained
     token's revocation succeeds or an older record passes its 69-minute
     deadline), strictly capping exposure at three potentially live
     `metadata: read` tokens per installation even across crash loops and
     update rollbacks (coordinated with #5017 so restoring a pre-swap
     checkpoint does not erase active exposure records).
   - **Pre-swap quiesce:** During a planned update drain, before reporting
     ready to swap, the janitor prevents new passes, settles any active pass,
     and revokes idle in-memory tokens, so planned updates leave zero idle
     tokens and zero stranded holds. If the drain is canceled, janitor checks
     resume normally.

## Rejected Options

- **Checkpoint-and-resume for running agent sessions across updates.**
  Snapshotting and restoring live CLI sessions across builds is fragile and
  provider-specific, and out-of-process cordon supervisors already let running
  writers and reviews outlive daemon restarts without pausing or restarting
  the agent.
- **Preserving and adopting interrupted verification checks across a swap.**
  Keeping verification processes alive across a build swap adds supervision
  and compatibility surface for work that is deterministic and cheap to run
  again against an immutable imported commit without losing agent work.
- **Keeping exact source-hash (`launcher_build` / `IntentFormat`) or template
  re-rendering equality as the handover test.** Any unrelated edit in the
  launcher closure or prompt template forces a full drain-wait or quarantines
  a healthy in-flight writer, defeating fast local updates.
- **Keeping single-strike 69-minute lockouts or per-pass mint-and-revoke.**
  Per-pass revocation multiplies fault exposure to 2,880 windows per
  installation per day, and a single transient failure halts production
  coverage for an hour even though the token carries `metadata: read` only.
- **Dropping durable mint tracking or persisting janitor tokens to disk.**
  Dropping durable tracking would allow unbounded token minting across crash
  loops or rollbacks; persisting tokens violates the memory-only credential
  boundary.

## Scope Boundaries

- **Tracked follow-ups:** #5027 (janitor token reuse, 3-strike durable budget,
  and pre-swap quiesce), #5028 (versioned handover and launch-time prompt
  authentication for writers), #5029 (cordoned review handover and short
  drain for interruptible work), #5026 (LaunchAgent survival and fast drain
  polling), #5017 (startup execution-readiness proof before rollback ends),
  and #5031 (live sub-5s handover proof).
- **Out of scope:** Remote execution-host rollout and signed release feeds
  (#3113: #2939, #4635, #4637, #4806) and automatic daemon updates remain
  unchanged.

## Revisit When

- Out-of-process cordon supervisor survival across macOS LaunchAgent restarts
  fails or requires a different supervision boundary.
- Versioned handover compatibility breaks often enough in practice that local
  updates routinely fall back to drain-wait.
- GitHub changes the installation-token lifetime, clock-skew margin, or
  revocation semantics for `metadata: read` tokens.
- The janitor's enumeration token ever widens beyond `metadata: read`, which
  would invalidate the three-potentially-live-token per-installation cap.
