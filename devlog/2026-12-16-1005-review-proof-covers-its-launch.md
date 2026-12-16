# Judge the Claude Review Proof by What Review Admission Requires

Chose to judge the cordoned Claude review proof, at the candidate loop,
the standing-row check, the reuse binding, and `ProveHeld`, by the
capabilities review admission requires, over keeping the adapter's whole
cordon-provable set, because the review launch can never show
`mutation_tools` and the old expectation made a valid review look failed
on every start (#4787). Tier A: this decides whether a proof stands and
runs again; admission itself is unchanged.

## What Was Wrong

The Claude review proof runs the Claude adapter that writers use. Its
judge observes `read_tools`, `instruction_delivery`, `structured_output`,
and `context_severance`. `CheckCordonedReviewCoverage` requires exactly
those four (the review launch's required set under the cordon, less the
`auxiliary_inference_control` waiver review admission already grants).
The proof loop and `adapterProofRowStands` instead expected every
capability the adapter declares, which for the Claude adapter includes
`mutation_tools`. So a complete review proof:

- recorded a pass that covered admission,
- logged "fell short ... missing=[mutation_tools]" and "failed on every
  subscription; admission ... held" through the package logger,
- tried every substitute subscription first,
- wrote no standing binding, so every start and every `ProveHeld` pass
  launched it again.

A startup fixture with a daemon-host cordon, the Claude reviewer, and no
Ward image reproduced both quoted warnings and the repeat launches. The
Ward class-wide proof was not the source.

The 2026-12-10 reuse note says the standing check is "the same check
`ProveHeld` and admission already use". For writers that was close; for
review it was false, and this note supersedes that clause.

## Decisions

- **Review only.** `AdapterProof.expected` returns the review launch's
  `RequiredCapabilitiesUnder` the proof class, less the review waiver, for
  a proof whose launch is `review`, and the adapter's provable set for
  every other proof. Writer launches keep the stricter provable set
  (which also asks for `read_tools`), and Ward keeps its class-wide set.
  Rejected: switching writers to their admission set too. It would relax
  a check this issue had no evidence against. The Codex review proof's
  expectation is unchanged in practice: its adapter's provable set is
  already those four.
- **One waiver list.** The review waiver lives in `launchWaivers`, used by
  the proof expectation, the hold check, and `selectForLaunch`.
  `review_admission.go` still names the same capability itself; moving it
  into `domain` would be a contract change this unit doesn't need.
- **"Held" means coverage fails.** A log record says admission is held
  only after checking the recorded row with
  `ValidateAdapterLaunchCoverage`, using the launch and waivers admission
  uses, for each launch the proof admits (Ward: `implementation` and
  `specification`). A row short of the provable set but covering
  admission logs that it still covers admission.
- **The configured logger.** `ProveSelectedAdapter` and the Ward proof
  path take the daemon's logger and scope it with `runner_class`,
  `launch` (`class-wide` for Ward), and `vendor`.
- **`inspect modes` lists real holds.** `held_launches` reads the newest
  row for each Claude proof a resolved project mode uses and applies the
  same coverage check. It never infers a hold from a log, a missing
  binding, or the outcome bit alone. Rejected: a new route or command; the
  modes reader already answers "why is my project's work not running".
  Without the agent tree, a stopped reader can't see which reviewer is
  configured, so a cordoned class always lists the Claude `review`
  launch; the daemon proves it whenever its host has a cordon. A cordoned
  project not yet moved also counts the Ward class, because its
  specifier still runs there; a per-task `ward` setting doesn't, since
  the reader is project-scoped.

## Refute-First Pass

A fresh-context reviewer read the diff against engine admission.

- **Confirmed and fixed:** `held_launches` left out the Ward class-wide
  proof for a cordoned project not yet moved, whose specifier still runs
  in Ward (`cordonsTheSpecifier`). The modes test now asserts the Ward
  entries before the move and none after it.
- **Allowed:** a per-task `ward` setting or an earlier Ward admission in
  a moved cordoned project isn't reflected; the field is project-scoped
  and display-only, and the README says so. A cordoned project with a
  Codex reviewer still lists a held Claude `review` launch, labeled
  `vendor: claude`, as stated above.
- **Disproved:** a review row standing while admission refuses it (the
  expected set equals `CheckCordonedReviewCoverage`'s), a weaker
  expectation for writers, specification, or Ward, a standing binding
  answering for another launch (keyed by launch and vendor, and checked
  against generation, digest, proof time, and host configuration), and a
  default `slog` call left on the proof paths.

Revisit when the review launch's required set or waiver changes, when a
review adapter other than Claude's or Codex's gets a cordoned proof, or
when the agent tree becomes readable from the store, so `held_launches`
can follow the configured reviewer.
