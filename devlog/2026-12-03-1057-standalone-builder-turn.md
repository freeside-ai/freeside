# Every Project-Image Build Takes the Builder Turn (#3982)

Chose to have every `appleBackend.Build` take the builder turn
(`builder.lock`) for its `container build`, managed or not, over keeping the
turn to managed builds only, because a managed build's proved stop ends any
build running in the one per-user `buildkit` VM. An operator's rehearsal
(`scripts/exit-root.sh --rehearse`, through `freeside-project-image`) or
standalone `freesided onboard` build lost up to about 27 minutes each time
`prod`'s image upkeep or a publication rebuild finished beside it.

Source: issue #3982's contract and implementation plan. Related to #3660
(how the publication lane answers a held turn); no code dependency.

## Reversed Rationale

`acquireBuilderTurn`'s comment said a build that leaves the VM alone takes
no turn, "so a managed build's stop can still end that build's builder, as
it could before the turn." That kept operator builds unblocked by daemon
builds, at the cost of the daemon ending them. Waiting is cheaper than a
lost build, so the trade is reversed: an operator's build now waits for a
managed build's turn and holds the turn against one.

## Decision

- **Turn covers `container build` only.** `Build` takes the turn before
  `container build` and releases it when it returns. `CheckProvenance`,
  `proveOffline`, and `Publish` run after, outside the turn, as before.
- **VM lifecycle stays with managed builds.** `startBuilder` and
  `stopBuilder` still run only under `ManageBuilder: true`; an operator's
  build never starts or stops the VM. The stop is deferred after the turn's
  release, so it runs first and is proved before the turn is let go.
- **A waiting build says so.** An operator's build has no `TurnBusy` of its
  own and could wait a managed build's whole one-hour bound in silence, so
  `Build` wraps the caller's `TurnBusy` to write one line to the build
  step's output before it waits. A `TurnBusy` that gives up writes nothing.
  Managed builds whose `TurnBusy` waits (upkeep, project rebuilds) write the
  same line, which is accurate there too.
- **Step timing includes the wait.** The "container build" step starts
  before `Build`, so its recorded time includes any turn wait. Accepted; the
  waiting line explains a long step.

## Effect on `WithTurnBusy` Callers

No caller's answer changes; they meet a held turn more often:

- **Publication lane:** gets `ErrProjectImageBuilderBusy` while an
  operator's `container build` runs, and the task stays queued for a later
  pass (#3660).
- **Agent-base upkeep and project rebuilds:** pause their build bound while
  they wait.
- **Daemon start recovery:** logs and waits. The comment at
  `daemoncompose/daemon_memory.go:61-63` still names only another daemon's
  or a deputy's build; its log text ("another build on this host") stays
  correct.

## Still Unprotected

A hand-run `container build` takes no turn, and neither does
`cmd/freeside-image-build`, which the `scripts/build-*-image.sh` operator
image builders call. A managed build's stop can still end either.
Follow-up: #3989.

## Refute-First Record

- **Missed path (disproved):** `appleBackend.Build` is the only
  `container build` in `internal/projectimage`; `agent_base.go` and
  `builder.go` reach it through `backend.Build`. `freeside-image-build`
  is outside it (Still Unprotected).
- **Deadlock from a nested lease (disproved):** only `Build` and
  `RecoverBuild` take the turn, neither under the other, and the registry
  port lease is taken in `Publish`, after `Build` returns.
- **Notice on give-up (disproved by test):**
  `TestAWaitingOperatorsBuildSaysSo` checks a giving-up `TurnBusy` writes
  nothing and a waiting build writes exactly one line before it runs
  anything.
- **Tests catch the regression (checked):** with the old `apple.go`,
  `TestBuildsAndRecoveryTakeTurnsOnTheBuilder` (now with an operator actor
  per round), `TestAnOperatorsBuildHoldsTheTurnForItsBuild`, and
  `TestAWaitingOperatorsBuildSaysSo` all fail; with the new one they pass.

Revisit when Apple container gives each build its own builder, or lets a
stop wait for running builds; the turn would then be unnecessary for
operator builds.
