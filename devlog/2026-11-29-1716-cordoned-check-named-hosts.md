# Cordoned Checks Offered On Named Hosts (#3863)

Chose to judge each host alone before the placing write and to hold a
verification no host can take under `cordoned_launch_cap`, over the writer's
`backend_not_conformant` hold, because only the cap's hold can name every host
and what closes it, which is what an operator needs to act on.

Source: issue #3863's contract and implementation plan. It answers the Revisit
line of `devlog/2026-11-29-1430-named-host-offers.md`, "Revisit when cordoned
self-checks run on named hosts (#3628)". That line names the wrong unit: #3628
built uncordoned checks, and this unit, #3863, is the one that lets a daemon
with named hosts and no cordon of its own run a cordoned candidate's checks.

## Decision

- **A host that fails its own check is closed, never a refusal.** The daemon's
  host with no cordon, no check port, or a cordon below the floor leaves every
  named host open, and the reverse. Named offers come from the function a
  cordoned writer uses, so a check and a writer agree on which configuration
  and proof open a host.
- **A daemon with no named host changes nothing.** It keeps #3627's refusals,
  their order, and their wording.
- **With no host to offer, the verification joins no launch order.** It waits
  on a host, not on the cap. To make that hold whatever closed each host, a
  daemon with named hosts also reads the recorded conditions that close every
  launch, and the daemon host's own durable proof, before it offers. A full
  host or one under memory pressure stays offered, because the store's count
  and order decide those.
- **A held place waits for a host that closes.** A place whose host carries a
  closing condition isn't offered its host, so the verification holds and the
  place stays. Without named hosts a held place is still returned whatever the
  record says, as before.
- **A removed host is a hold.** The store answers an offer naming a host with
  no record with `ErrNotFound`, which every pass reads as a state
  contradiction. The gate re-reads the hosts and, when an offered one is gone,
  returns a refusal that doesn't wrap that error. Any other `ErrNotFound` is
  still loud.
- **A held place admitted under `attended_dev` needs the proof once the daemon
  runs `unattended`.** The trace: `AdmitCheckOffers` returned a held row after
  checking that row's own mode, so an attended row skipped the proof, and the
  verification went on under `unattended` with a place no proof had opened.
  The gate at the port (`cordonGate.Check`) still required the proof before
  each check started, so no unproven check ran; what was missing was the
  store's own re-check and its hold. It now runs on the current offer as well
  when the stored mode isn't `unattended`. The row keeps its mode and digest:
  rewriting them would claim an admission that was never made.

## Rejected

- **Treating the stored row as `unattended`.** An attended row on a named
  host binds no configuration, so its own digest can't be proven. The current
  offer names the configuration the check would run on.
- **Leaving recorded conditions to the store alone.** The store's refusal
  joins the launch order, so a verification waiting on hosts that are all off
  would hold a place in line ahead of launches that could run.
- **A new host condition for "no cordon".** It would be a contract change. The
  hold says `unreachable`, as the store already does for a recorded host
  nobody offers.
- **Wrapping `ErrNotFound` beside the retryable refusal.** A contradiction
  anywhere in the chain wins, so the verification would stop instead of hold.

## Refute-First Record

Each of these was mutated and fails a test: the held-place check and the
admission it judges, the daemon host's floor, its port, and its durable proof,
the recorded conditions and which of them close, the label of an unoffered
host, the host-closed mark that keeps the launch order clear, the closed hosts
passed to the store, the named offers, the mode and digest an offer binds, and
the removed-host hold in both directions, including wrapping `ErrNotFound`.

- **Confirmed, fixed: no test failed when the gate dropped the closed hosts
  it passes to the store.** A hold on a full named host would have shown the
  daemon's as `unreachable` instead of `proof_not_current`.
- **Checked: the pre-job refusal.** The plan read it as retryable and hadn't
  run it. The integration test runs a refusal through the publication pass:
  the pass returns no error, no verdict is recorded, and the next attempt
  verifies.
- **Accepted: `!found` in the daemon proof check is redundant.** A missing
  proof declares nothing, so the capability comparison already closes the
  host. It stays so an empty declaration can't pass.

A fresh-context review found no blocker and three smaller defects:

- **Confirmed, fixed: a failed re-read made a removed host a contradiction.**
  The gate joined the read's error to the `ErrNotFound` it was explaining. It
  now returns the read's error alone, which is retried. No test reaches it: it
  needs the read to fail right after the write did.
- **Confirmed, fixed: the README named one hold for a place held since
  `attended_dev`.** A daemon with named hosts closes the unproven host first,
  so it holds under `cordoned_launch_cap`. A test now pins that hold.
- **Confirmed by trace, deferred to #3892: an unattended place can wait until a
  Stop.** A held row answers for the configuration it was admitted on. When
  that one's proof fails and the host moves to another, every pass is refused
  and nothing settles the place. The rule is #3627's, it fails closed, and
  #3855 decides the same question for a run.

Revisit when a real extra host runs a cordoned check. Every host here is a
stand-in: fake check ports, recorded hosts, and recorded proofs.
