# Run The Codex Reviewer Only On The Cordon

Chose one Codex reviewer per installation, decided by its settings: when the
review auth mode is `subscription` and the cordon pins a Codex CLI, the
reviewer is the daemon host's cordoned launch and nothing else. Rejected
keeping the container reviewer beside it as a fallback. The owner's contract
(#4905) rules a fallback out and accepts a gap if the ward retires first. The
agent chose the rules below within that contract.

## The Approval Names The Launch, Not An Image

Chose a new configuration digest over the pinned build, the launch arguments
and relay configuration, the prompt, the model, the native effort, the
sign-in, and the payer. Rejected reusing the container reviewer's digest,
since an approval given for an image would then cover a host process nobody
approved. The digest comes from settings only, so a project's move to cordoned
mode can't change what the owner approved.

Accepted cost: every Codex CLI pin change needs a new owner approval, and so
does an automatic update. Adoption therefore waits until each repository's
trust profile approves the new build's digest. Rejected leaving the build out
of the digest, because the build decides what the launch arguments mean.
Between that approval and the saved pin, the running build's reviews hold. If
the daemon restarts in between, it has no driver until the owner approves the
running build again or pins the approved one. A failed update whose approval
has moved on can't fall back, and ends unserved.

## Containers Are Off Only On Positive Evidence

Chose to decide once per start whether the installation needs containers, and
to skip their checks only when the database and settings show it doesn't: a
pinned subscription reviewer, no shadow image, every served project moved and
without an image, no ward launch, review, reservation, workspace, or proof
left, no task that can still be stopped with past container work, and every
current Claude setup token on the host. A read error or a
mixed state keeps the checks. Rejected skipping the checks when the container
executable is missing, which would turn a broken ward installation into a
silent one. Rejected deciding live, because a composed driver can't gain a
ward later. A project that hasn't moved still needs containers, since a
running daemon records the move.

## Discovery Trusts Only An Accepted Request

Measured with Codex 0.177.4 offline: the CLI answers `model/list` from a
bundled list when the provider's request fails, so a well-formed answer proves
nothing about the enrollment. Chose to keep an answer only when the relay saw
the provider return 200, and to keep the last catalog otherwise. Discovery
reads the store under the usage reader's hold and never refreshes it. It
checks the generation and the enrolled account, not the recorded store digest,
because a lease-held refresh rewrites the store without adding a generation.
Whether the provider accepts this CLI's request with a real sign-in is
unmeasured; #4907 owns the real run.

## Refutation Findings

Confirmed and fixed:

- **A recovered review carried the wrong configuration.** A detached run
  outlives the daemon. If the pin changed before the next start, the result of
  the old build was stored under the new digest. Each run now records the
  digest it started under, and a result from another digest, or from none, is
  discarded as a transient failure.
- **An update could strand the reviewer.** Adoption would have saved a pin
  whose reviews were all refused. It now checks the approval first, for a
  fallback too.
- **The proof could read another sign-in.** The adapter proof read whatever
  store was current. It now reads the enrollment and generation it records.
- **A start without containers still opened the container CLI.** Found by the
  independent review. The ward backend hashes that executable when it is
  built, after the point the installed-start test reaches. With containers
  off it no longer does, and no stored ward proof can match such a backend.
- **A mixed installation still needed the reviewer's image.** Found by the
  independent review. The host checks asked for an image no review would run.
- **An open task couldn't be stopped.** Found by the independent review. The
  proof of a stop lists containers for every past ward run and container
  verification, even a closed one. Such a task now keeps containers on.
- **A damaged Claude token went unreported.** Found by the independent review.
  With containers off, the integrity check skipped a damaged host token
  because it couldn't read the volume. It now judges the host token alone.
- **Preflight accepted a Codex file nothing can run.** Found by the
  independent review. It now checks that the file is executable.
- **Discovery read the configured CLI path.** An upgrade in place stopped
  discovery even though the retained copy was intact. It now reads that copy.

Disproved by a check:

- An installation without containers shouldn't have to set
  `images.agent_base`. Every admission record requires an image reference, so
  dropping the check at start would only fail the first task instead. The
  image itself doesn't have to exist.
- An approval of the container reviewer, or of another CLI build, starts the
  cordoned one. Both are refused at start.
- A catalog or a refresh lets a review run. Admission reads the approval, the
  host's proof, and the adapter row, and none reads the catalog.
- A restart reruns an uncertain review, or serves its answer early. Recovery
  waits for the run's proved end and release, and launches nothing.
- Starting without containers drops outstanding ward work. Each kind of
  leftover work keeps the checks on.

Allowed:

- An older daemon can't read the run record of a review started after this
  change, so a downgrade leaves that review held. The earlier additions to
  the record behave the same way.
- The relay's address is visible to the run
  (`devlog/2026-12-17-1954-codex-snapshot-closure.md`).

Revisit when the ward is gone (#4634) and the container rule has nothing left
to decide, or when approving each Codex build costs the owner more than it
protects.
