# Delete the Ward Packages

Work unit: #4631. Mandatory note: Tier A work that removes gate tests. It
deletes `internal/ward`, `internal/wardstore`, `internal/wardname`, and
`internal/macverify`, which no daemon launches and no command reaches.
The last commit that holds them is meant to carry the tag `ward-final`,
which the owner adds after the merge.

## Decision: Move Tests by What They Cover

Chose to move a test only when it was the sole cover for live code over
moving every test that touched live code, because most of the Ward suites
reached live code only on the way to Ward's own. A coverage comparison
decided it: blocks of live packages that only the four retired packages'
tests reached. Tests moved to the package that owns the code:

- **`credential`:** Codex sign-in state, enrollment, snapshot decoding,
  lease release, and model discovery. The opt-in live enrollment test moved
  too, because it needs no container.
- **`reviewstore`:** decoding, digests, and record bindings of review
  requests and outcomes.
- **`reviewjournal`:** rebuilding review instructions, a terminal failure
  over empty findings, and the prompt's input listing.
- **`runnerio`:** the Claude answer reader.
- **`publish`:** a retained worktree keeps files as raw bytes when a
  `.gitattributes` asks for a conversion.

A few direct tests are new, for refusals only a Ward test reached: a review
request with no head or a bad time, a repeated finding, each bound field of
the review instructions, a failed lease release, and canceling a cordoned run
whose pipeline detached before it settled.

## Gate Tests Deleted

Removing a Tier A gate test needs a stated reason. Each of these checked a
gate whose code is deleted in the same commit:

| Tests of | Why they go |
| --- | --- |
| Ward conformance, capability floor, launch spec, launch limits, handoff roles, and helper roles | Ward judged and built its own launches. The cordon has its own proof and launch refusals. `domain/conformance_test.go` keeps the capability ceiling per class. |
| Egress proxy and host-only network | They guarded a container's network. The cordon runs `host_open`. |
| Credential volumes: manifest, integrity, read hold, and adoption | No daemon makes or reads a credential volume. The setup token's own redaction stays covered in `runnerio/setup_token_test.go`. |
| Export, handoff journal, seed, inputs, and scratch sweep | They checked Ward's volumes and exporter. The importer's gates and tests are unchanged. |
| Recovery, cancellation, ownership, and rig names | They decided which containers Ward could delete. Nothing deletes containers now. |
| Review source and adapter | The Ward-only parts go. The live decode, digest, and binding cases moved. The cordon's review source has its own binding checks. |
| Verification rooms and the `macverify` slots, packet filter, and helper | Checks run under the cordon, and the slot helper has no command. |
| `TestCodexAuthStartReservation*` | They checked `ReserveStart` and `ReserveStartAdmission`, which held the sign-in lease while a Ward review container started. Both functions are gone. |
| Container live tests in `exec/claude`, `ward`, and `macverify` | They ran the pinned CLI or a check inside a Ward container or a slot account. `TestLiveCordonedClaudeSeverance` still checks plugins for the launch that ships. |

## What Stays, and Why

- **`internal/cordon/rules.sb` is unchanged**, though a comment in it names a
  deleted file. The cordon's configuration digest covers the file's bytes, so
  an edit would make every host prove its launches again.
- **The Ward launch code in `exec/claude`** (`HandoffSpec`,
  `ConformanceHandoff`, and `JudgeConformance`) stays with its unit tests. The
  stage driver's provider port still names it, and the scenario fakes admit a
  simulated ward. It has no live test now.
- **Store methods, tables, and settings for Ward records** stay, because
  stored records still have to read. #4633 owns them.

## Refute-First Findings

Each claim is one that would make the deletion wrong:

- **A live path still reaches a deleted package.** Disproved: no Go file
  imports one, and build and vet pass for macOS and Linux.
- **A deleted test was the only cover for live code.** Confirmed for 220
  coverage blocks before the moves, and 64 after them. Twelve of the 64 were
  in helpers this unit then deleted. The other 52 are store methods #4633
  owns, Ward launch validation, and one logger return; the PR names each
  group with its reason. A fresh reviewer showed that two gaps first written
  off as small returns were live: `publish` accepting an ordinary
  `.gitattributes`, and the reconcile step of `CancelAndConfirm`. Both have a
  test now.
- **A moved test checks less than it did.** Disproved by reading each moved
  test against its original: only constructors, fixtures, and the Ward-only
  steps changed.
- **A deletion leaves a helper with no caller.** Confirmed, and fixed by
  deleting the four the issue names, what they left, and the leaser's `Renew`,
  which only `ReserveStart` called. The `deadcode` tool reports nothing new
  against `main`, but it missed `Renew`, a method behind an interface. The
  read-hold methods of `credential.StoreLeaser` now have only test callers;
  they stay for a later unit.
