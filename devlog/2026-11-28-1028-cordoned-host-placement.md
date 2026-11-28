# Cordoned Launches Placed By Host (#2166)

Chose to place each cordoned launch on one execution host inside the
transaction that records its admission, from per-host offers the engine
builds, over choosing the host in the engine before the write, because the
choice depends on running counts, host conditions, and current proofs that
only the admitting transaction reads race-free. Each host now runs at most
its own cordoned count, 4 by default, and the instance-wide
`cordoned_launches` cap is retired.

Source: issue #2166's contract and implementation plan; plan §5.7
(Placement) and §5.4 (the 4-writer evidence).

## Decision

- **The engine offers, the store places.** For a cordoned writer the engine
  builds one admission per host whose composed cordon clears the class's
  floor, each content-addressed with that host's id, configuration digest,
  and declared capabilities, and names the hosts it found closed with what
  closes each (`store.AdmissionOffers`). The store chooses among them where
  the old cap gate ran, so the hold and gate order is unchanged. Every class
  that runs outside the cordon makes one offer, on the daemon's host.
- **Uncordoned launches are placed the same way** (#3775 landed during this
  unit). #3629's contract left choosing among several hosts by worktree or
  load to #2166, so the engine offers every host open to the launch and the
  store chooses. An uncordoned launch counts against its host, which settles
  #3774's question of which count it takes; #3774's hold classification
  stays open.
- **An uncordoned launch that isn't placed joins no cordoned order**
  (`store.ErrUncordonedUnplaced`), so a full host of its own can't delay a
  cordoned launch another host has room for (#3629 acceptance 4). It still
  waits behind an older cordoned launch, which a wait records no hosts to
  tell apart. The old acceptance 5, a per-wait record of usable hosts, moved
  to #3629 and didn't land with it; #3791 carries it.
- **`prod-onboard.sh` drops the retired section** (#3776 landed during this
  unit). It required and set `cordoned_launches`, which `settings set` now
  refuses, so every onboarding would have failed there. It refuses a config
  that still carries the key before it changes anything.
- **A failed cordon proof closes the host to attended launches too.** It
  sets `proof_not_current`, which closes every launch (#2166 acceptance 2),
  so an attended cordoned launch holds where main admitted it. This fails
  closed.
- **Placement grants nothing by itself.** It runs the mint conformance check
  only to decide eligibility; the chosen offer still passes every admission
  gate, the conformance gate among them, against its own recorded host. A
  wrong choice can only be refused, so placement and the count command stay
  Tier B, and no file joins the Tier A list.
- **Order:** the host of the task's latest cordoned admission (its
  worktree), if open with room, then fewest running, then lowest id. The
  daemon's host gets no preference.
- **No proven offer at all holds under `backend_not_conformant`, not the cap
  hold.** When no offered host's proof covers its offer, the store returns
  the first offer uncapped and the conformance gate refuses it as before
  placement existed. Holding under `cordoned_launch_cap` would tell the
  operator to wait for a place that can never free; the action is to prove
  a cordon. When at least one host is proven, the cap fact names each
  unproven host as `proof_not_current`.
- **A launch that already holds a place keeps its host while that host is
  offered, proven, and open,** under a count lowered since. Otherwise it is
  placed again with its own place left out of the counts. A readmission
  (#3433) supersedes a stale admission that still holds its dispatch slot,
  so keeping the host unconditionally would have pinned an attempt to a
  host whose configuration moved, and it would never start.
- **The start authority and readmission check the recorded host.** Both
  compute the running digest for the admission's class on its recorded
  host. The ward and the cordon yield `""` off the daemon's host, and an
  uncordoned class yields `""` everywhere until #3630 and #3631 compose one.
  `""` matches no admission, so a record on an unexpected host fails
  closed.
- **The retired setting is refused in `settings set`, not the settings
  gate.** The loader re-runs the gate over every stored section, so a gate
  refusal would fail closed on every daemon that holds an old
  `cordoned_launches` revision. The command refuses a value, naming
  `freesided execution-host-count`, and still clears a stale one; stored
  revisions keep folding, and import still tolerates them.

## Rejected

- **Engine-side choice from a separate read.** Two admissions in one pass,
  or two passes, could each see the same free place.
- **One admission recording every candidate host.** The admission is
  content-addressed and bound to one host's digest and capabilities, so the
  stored record must be the chosen host's own.
- **Keeping `cordoned_launches` as a global ceiling over the per-host
  counts.** Two limits on one resource give the operator two answers to
  "why is this waiting"; the plan names per-host counts only.

## Refute-First Record

One fresh-context reviewer read the full diff and found no blocker. It
checked and found sound: an attended admission still counts, the fact's
hosts come out in id order, ties go to the lowest id, every conformance
refusal marks one host `proof_not_current` instead of failing placement,
a capped readmission gives up its slot and waits in task order, and no
admission off the daemon's host can start. Its six non-blocking claims:

- **Allowed, deferred to #3784: a closed host never
  re-places an unstarted admission.** Readmission fires only on a digest change, so an attempt
  on a host that turns `lost` or `unreachable` with its digest unchanged
  holds until the host returns. Only the daemon's host is composed, so no
  admission can sit on another host today.
- **Allowed by the plan: a host with no cordon reads as `unreachable`.**
  The implementation plan chose it; #3784's wiring removes the gap.
- **Allowed by decision: no proven offer drops the per-host fact.** See
  the Decision bullet on `backend_not_conformant`; it is a PR departure.
- **Disproved by trace: offers may disagree on fields other than host.**
  The engine's one caller builds every offer from one input that varies
  only by host (`admitAttemptIn`), so mismatched offers can't reach
  placement.
- **Allowed: the worktree host may name an admission that never
  started.** It only orders hosts; every gate still applies to the choice.
- **Allowed by decision: the refusal sits in `settings set`.** See the
  Decision bullet; it is a PR departure.

A second fresh-context reviewer read the diff after the merge with #3775
and #3776, and found no blocker. Fixed: a dropped start-authority case, the
admission recording no host, is back for the cordon and the ward; the
stale "launch cap" wording; and this note. Declined or left:

- **Allowed: an older cordoned wait holds back an uncordoned launch from
  an idle host.** Main's single cap did the same; #3791 carries it.
- **Allowed: the store doesn't recheck `no_simulator` or
  `no_desktop_control` set between the engine's read and the write.** Main
  had the same window, and no production writer sets either.
- **Allowed: a refused start's replay runs no count gate,** so a host can
  briefly exceed its count. Already so on main; partly traced, not run.
- **Owner-decided: no off switch.** An instance with `cordoned_launches`
  unset or at 1 goes to 4 on update, and the count can't be 0.

Revisit when named hosts are offered (#3784, filed once #3625 landed
first): the offers then span more
than the daemon's host, the worktree preference starts deciding real
placements, and a host that closes under an unstarted admission needs a
re-placement trigger.
