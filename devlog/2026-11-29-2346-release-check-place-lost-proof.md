# A Check Place Whose Configuration Lost Its Proof Is Released (#3892)

Chose to release a held unattended check place once its own host proves that
every check it covers ended, over reading the place under the host's current
proof, because the place names a configuration whose proof failed and no
command may run under that row.

Source: issue #3892's contract and implementation plan. It answers the
"deferred to #3892" line of
`devlog/2026-11-29-1716-cordoned-check-named-hosts.md`.

## Decision

- **The store says which refusal this is.** `AdmitCheckOffers` joins
  `ErrCordonedCheckProofLost` to the proof's refusal only when the place is
  held and its own stored row fails the proof. A new admission, a place
  admitted under `attended_dev`, a place whose host isn't offered, and a
  proof that couldn't be read are refused as before.
- **The engine releases and still refuses.** On that refusal `admitChecks`
  runs the release every other caller runs, which asks the place's own host
  alone. The pass holds under `backend_not_conformant`, and the next one
  admits afresh under the ordinary gate.
- **A release grants nothing.** It reuses no result of the old checks, and no
  command runs until a new admission passes the gate.
- **The proof's refusal is the trigger, not its cause.** An unfinished marker
  and a declaration beyond what the admitted configuration proved release the
  place too. A pass that begins between the gate's read of the host's proof
  and the admitting write leaves a marker that may clear by itself, so an
  ended place can free that would have been kept. That costs the verification
  its place in the count and nothing else.
- **A check that still runs slows each refused pass.** The release waits for
  it up to `ward.VerificationCleanupTimeout`, two minutes, with the task's
  publication lock and memory reservation held, where the refusal used to
  return at once. A refused uncordoned check already paid this. The wait never
  cancels the check.

## Rejected

- **Reading the place under the host's current proof.** The verification's
  new commands would run under a row that names the failed configuration.
  #3863 refused to rewrite a held row, because that claims an admission that
  was never made. #3855 also refuses while the admitted configuration's own
  proof is failed, so its rule would leave this wait in place.
- **Giving back every refused cordoned place.** It would undo #3863's rule
  that a held place waits for a host that closes.
- **Asking for the host's current proof before believing its answer about an
  end,** as #3855 does for a run. A run's recovery reuses its result and a
  release doesn't, and no release path asks for one. Under `unattended`, on a
  daemon with named hosts, the refusal only happens on an offered host, whose
  current proof the gate read as passed moments before. Asking for it belongs in `releaseCordonedChecks`
  for every caller, if anywhere.

## Refute-First Record

Thirteen mutations of the store's marker, the engine's condition, the release
call, and the error chain between them were run. Two survived at first:

- **Confirmed, fixed: releasing on any conformance refusal failed no test.**
  It would have released a place held since `attended_dev`. A test now pins
  that such a place is kept and its host isn't asked.
- **Accepted: marking a proof that couldn't be read failed no test.** The
  engine releases only after a refusal it maps to
  `errCordonedCheckUnavailable`, and a failed read isn't one, so the marker
  alone releases nothing. The store's check stays, so the error means what
  its name says.

Each claim below was checked by reading the code:

- **Disproved: the release can race a check of the same verification.** A
  verification's pass and the end-of-task release each hold the run, so
  neither runs beside this one.
- **Disproved: a place moves to another host.** The old admission ends on a
  proven end first, and the new one is placed by the ordinary rule.
- **Disproved: a switch back to `attended_dev` lets the new admission run with
  no proof.** An attended daemon publishes under `HoldOnly`, whose pass returns
  before any verification or release.
- **Allowed, older than this unit: a host that answers "no such run" is
  believed.** A host whose runs root moved would say so about a run that is
  still alive, and a new check could then run beside it. The runs root is part
  of the configuration digest, so that move is one of the moves that leads
  here. But every release, and every settle before a check whose place still
  passes, already rests on that answer (`stage.ErrCordonNoRun`), and what a
  release asks of a host is outside #3892.

A fresh-context review read the change, prompted to refute it, and ran no
tests. It found no blocker. It corrected this note in four places: when a
marker frees a place, what the offered host's proof shows, the attended case,
and the wait, which the note had left out.

Revisit when a real extra host runs a cordoned check. Every host here is a
stand-in: fake check ports, recorded hosts, and recorded proofs.
