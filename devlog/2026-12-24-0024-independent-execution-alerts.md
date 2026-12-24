# Alert on Lost Execution and Blocked Review From Outside the Daemon

Work unit: #5016. Mandatory note: Tier A (notification credentials, installer
cleanup, and the execution control boundary).

`prod` could answer `/health` with 200 and a stable `started_at` while it had
no driver, or while no required review could start. The liveness probe saw
nothing wrong. It was also a single LaunchAgent, so nothing reported its own
end.

## Decision: Ask the Running Daemon a Closed Question

Chose a new read-only control route and `freesided execution monitor` over
widening `/health` or parsing `execution status`. `/health` is unauthenticated
and carries no operational state by design. `execution status` serves the pause
handover, and its `executes` field doesn't say whether a gate is closed or a
review can start.

- **Fixed words only.** The answer is a version, one of six execution words,
  and one of four review words. No cause, name, or path leaves the daemon, so
  the probe can log the answer and a notice can't leak it.
- **No fallback to the database.** Every other outcome is an error with no
  output, which the probe counts as unknown coverage. The command never takes
  the daemon lock.
- **Deliberate states come first.** A pause or operator stop reads `stopped`
  even while a gate is also closed. A crash-loop hold outranks an update
  drain, because the drain can't finish under it.

## Decision: Judge Review by the Reviewer's Own Current Proof

The check repeats what decides whether a review may launch: the served
provider's cordoned launch, the reviewer role's agent in the tree, and the
latest conformance record of that exact review adapter, with every capability
it needs, the reviewer's sign-in, and the daemon host's last cordon proof. A
writer's pass, another adapter's pass, or the host's proof alone doesn't count.
It stops short of admitting a task, starting a proof, or touching a credential,
so it says a review may start, not that one will succeed.

The execution word likewise runs the live credential and adapter check of each
writer role, because a credential that expires after start-up refuses every
attempt without closing a gate.

## Decision: Give Start-Up and Updates Separate Limits

The plan proposed one 10-minute grace. Start-up keeps it. An update drain waits
for running attempts, which may take 60 minutes, and a CLI adoption may then
take 30 minutes to confirm, so 10 minutes would alarm on ordinary updates. An
update gets 2 hours, and each has its own alarm and config key.

## Decision: Two Jobs That Watch Each Other

Chose a second LaunchAgent with its own script copy, config, state, and log
over a check inside the first job, which can't report its own absence.

- **Heartbeats are counted, not dated.** Each completed scheduled poll writes
  a new token. The other job counts its own polls since the token last
  changed, from its install on, so a clock change, an old file, or a job that
  never ran can't look healthy.
- **A poll that can't deliver a notice writes no heartbeat.** The observer
  then reports the probe through its own config.
- **Recovery needs a good answer.** An unknown answer, a pause, or an
  unreachable daemon leaves a raised alarm raised.
- **The observer's config is a copy, made once.** Reading the probe's config
  would let one bad file silence both.

- **A job that can't keep its state says so.** Both jobs lose their state
  together on a full disk, and neither could then count the other's polls.
  Without state a notice can't be deduplicated, so it's limited to the first
  two polls of each clock hour.

## Limits Kept

- **A failed host proof shows only as a blocked review.** Writers may run on a
  named host, so the daemon host's failed cordon proof doesn't make execution
  `unavailable`. A named host's failed proof isn't reported.
- **A `prod` with nothing to run alarms.** No enabled project or no execution
  settings reads as `unavailable`, because the daemon can't tell a deliberate
  one from a lost one. A pause silences it.
- **A deputy run without a pause alarms.** A `prod` that lost the App
  authority without a pause can't be told from one that failed to get it.
- **A partly refused routing order reads as unknown.** The router ranks by
  usage and doesn't skip a refused subscription, so the next task may start or
  not. Repeating its ranking here would drift from it, and either plain answer
  could be wrong. Unknown raises "checks incomplete" and never clears an
  outage.
- **Credential files and project settings aren't read.** An unreadable Codex
  sign-in file shows only after a launch fails, and a project that hasn't moved
  to cordoned mode has its reviews refused without an alarm.
- **Both jobs share one host and one ntfy service.** Either failing is silent.

## Refute-First Findings

A pass that tried to break the change, and a fresh-context review, found these.

- **Fixed:** a failed daemon-host cordon proof read as fully available.
- **Fixed:** a writer credential refused after start-up read as available.
- **Fixed:** a Codex sign-in that needs re-enrollment, or an Antigravity one
  without a live review approval, read as available, because its card is
  advisory and closes no gate.
- **Fixed:** a Codex writer with no pinned Codex CLI, or a Codex reviewer on an
  API key, read as available, though the launch refuses both.
- **Fixed:** the check judged the lineup's default subscription even when a
  routing policy sent work to another, so either answer could be wrong.
- **Fixed:** a Codex reviewer routed to an identity whose credential the review
  source doesn't hold read as available.
- **Fixed:** a review blocked while execution read as unknown raised no alarm of
  its own.
- **Fixed:** a passing reviewer announced that review could start while a stop,
  a closed gate, or an update still held it.
- **Fixed:** an answer that isn't valid UTF-8 ended the poll early.
- **Fixed:** ordinary updates outlasted the shared 10-minute grace.
- **Fixed:** two unusable alarm states silenced both jobs.
- **Fixed:** a closed or busy store read as a blocked review, not as unknown.
- **Disproved:** a stale, reordered, or oversized diagnostic answer, a clock
  change, or a corrupt heartbeat clearing an alarm; a secret reaching an
  argument, log, plist, state, or notice; and uninstall removing a file it
  didn't create.
- **Allowed:** a scheduled cordon pass briefly blocks review. It takes about a
  second, and the alarm needs three polls.
- **Allowed:** an observer that can't deliver still writes its heartbeat. It
  sends only when the probe has stopped, so withholding the heartbeat would
  tell nobody.
- **Allowed:** two refused configs are silent, since neither job then has an
  address to send to.
