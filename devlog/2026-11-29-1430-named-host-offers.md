# Cordoned Launches Offered On Named Hosts (#3784)

Chose to offer a cordoned launch on every named host whose gate the daemon
composed, reading that host's configuration live at each admission and each
start check, over filling the map of composed cordons from each host's first
hello, because a named host names its configuration while the daemon runs and
a stored copy could admit under a configuration the host no longer runs.

Source: issue #3784's contract and implementation plan. It answers the
Revisit condition of `devlog/2026-11-28-1028-cordoned-host-placement.md`.

## Decision

- **One reader for both gates.** Admission, readmission, and the start
  authority all read a named host's digest for a class from the same
  function (`namedHosts.hostConfiguration`). It yields `""` for the daemon's
  host and for a host that has named none, and `""` matches no admission.
  Uncordoned classes used it already; the cordoned class joins them.
- **The proof is read at admission, not remembered.** The daemon's own
  cordon declares its proof in memory. A named host's offer instead reads the
  newest record of that host, class, and digest, and needs it passed and at
  the class's floor. The store's mint gate and the start authority check it
  again. A named host is judged alone: the daemon's host having no cordon,
  or one below the floor, no longer refuses the launch first.
- **`unreachable` and `other_build` place an unstarted attempt again.**
  Both can last for ever and neither says when it ends. A host that is full,
  pressured, or unproven keeps its launches, because each of those ends
  while the host serves, and moving on them would let load bounce an attempt
  between hosts. The stored configuration still stands, so the recorded
  host's offer is taken out before placement; otherwise the readmission's
  "current again" rule would keep it.
- **A `lost` host's attempt is never placed again,** whatever else is
  recorded on the host, and even when its digest no longer matches (after a
  daemon restart the host has named none). Declaring a host lost is an
  operator's statement that its attempts end, and #2167 ends them before
  readmission runs. A second path that moved some of them would decide the
  same attempt twice. Until #2167 lands nothing sets `lost`. This closes the
  finding #2166's refute-first record deferred here, that a closed host
  never re-places an unstarted admission.
- **The driver decides whether an attempt moves.** Only an invocation it has
  no intent for moves. One it knows may have a writer on the host that is
  away, and one it can't answer for might. On an Inspect error the
  dispatch reservation stays too, whichever trigger brought it here:
  releasing a possibly running attempt's slot would let the usage pool run
  past its limit. Before this unit a changed digest released it, against the
  rule `refuseNotReadyReplay` already followed.
- **With no host to move to, the attempt joins no cordoned order**
  (`errHostsClosed`). It waits on a host, not on the cap. When other hosts
  are offered but full, the store's ordinary cap refusal applies and it
  waits in order.
- **A refusal on a named host holds only its invocation.** Its proof, its
  configuration, and its probe are facts about one extra host. The daemon's
  host's cordoned refusal still ends the pass. A write that places among
  several offers is classified by its offers, because it stored no admission
  to classify by.
- **A job on a named host waits on it at most a minute.** The pre-job check
  refuses while a full pass runs or the digest isn't the last pass's, and
  bounds its probe. The stage driver's lock is held meanwhile, so the bound
  is what keeps a silent host from stalling every other stage; #3806 carries
  the rest. The daemon's own host still runs a full pass when it needs one.

## Rejected

- **Filling `cordons` at the first hello.** It needs a writer, a lock, and a
  removal rule for a value the host can change at any hello.
- **Moving an attempt as soon as its host closes for any reason.** See the
  Decision bullet on `unreachable`.
- **A new Tier A file for the named offers.** They sit in `admission.go`,
  which the Tier A list already names, beside the daemon's own offer.

## Refute-First Record

Mutating each gate (the proof outcome and floor, the host the proof is read
for, the removed-host filter, the composed-host check, the away conditions,
the driver-known and Inspect-error branches, the recorded host's removal
from the offers, and each daemon's-host exception) fails a test. Three
fresh-context reviewers, each after the fixes before it, read the diff to
refute it. None found a way to run two writers of one task, or to start on a
host without that host's own proof. Their findings:

- **Confirmed, fixed: a `lost` host's attempt moved** when the host was also
  `unreachable` or `other_build`, and through the changed digest when the
  host had named none. Re-admission now reads `lost` with the other
  conditions and stops on both paths.
- **Confirmed, fixed: removing a named host between the offer and the
  placing write stopped the pass** with a bare not-found. The engine now
  reads whether an offered host is gone and holds that attempt. Uncordoned
  launches had the same window and share the fix.
- **Confirmed, fixed (second round): a silent host could free a started
  attempt's reservation.** The stage driver re-checks a started intent in the
  background, and while the host names no configuration that check answers
  every second Inspect with the mismatch, which readmission read as a reason
  to release. The attempt now keeps its place and its host's hold.
- **Allowed: the hold of an attempt with no host to move to names fewer
  hosts than a new launch's would.** It leaves out a named host with no gate
  and the recorded host's other conditions. The reason is the same, and the
  fact is display only.
- **Allowed, owned by #3791: a cordoned launch waiting on an offline named
  host can hold back newer uncordoned ones,** now that such a host is
  offered.
- **Confirmed, fixed: a start check of the superseded admission could
  answer for the fresh one.** Its refusal, classified by the new host, could
  end the pass, and a check still running could fail the loop on a spec the
  store no longer holds. It never granted a start. Checks are now kept by
  admission. Two rounds raised it, and changed digests could already reach it.
- **Allowed: a host declared lost between the read and the superseding
  write.** The attempt moves; the driver doesn't know it, so nothing runs
  twice.
- **Allowed: a wait row can outlive a replay that started on its own host.**
  It holds newer launches back only if the attempt also ends inside the
  row's five-minute lease with no placement between. The replay path is the
  store's, and out of scope.
- **Allowed by the plan: after a daemon restart an unstarted attempt can be
  placed again before its healthy host's first hello.** The driver doesn't
  know it, so nothing runs twice.

Revisit when cordoned self-checks run on named hosts (#3628): until then a
daemon with named hosts and no cordon of its own holds those checks.
