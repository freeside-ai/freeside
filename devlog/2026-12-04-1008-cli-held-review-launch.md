# Launching a Review on a CLI-Held Home

Decision scope: #3947 on tracker #3937. Evidence: the
[enrollment note](2026-12-03-1152-antigravity-enrollment.md) and the
[call-approval note](2026-12-03-2109-antigravity-call-approval.md). The
owner made the three choices under Owner Decisions on 2026-12-04; the agent
chose the mechanisms under Mechanisms while implementing the plan on
#3947, and the owner can veto any of them before the PR lands.

A CLI-held sign-in (method `cli_held`, the Antigravity CLI's) lives in a
home volume Freeside never reads. A review or lineup probe on it can't be
handed a credential the way a Claude or Codex run is, so it runs on the
home itself.

## The Rules

**Mount rule: read-only, nothing copied in.** A run mounts the home
read-only at the CLI's `HOME`, and nothing is copied into a container that
mounts it. A review's result is collected as every review's is: from the
stopped container's root filesystem, which a mounted volume is not part of
(a Codex review's credential already reaches it as a symlink into its
snapshot volume on the same footing), reading only the named result files.
A lineup probe exports nothing and reads its call's output from the
attached streams, so no archive of a probe exists at all. A review's
snapshot volume holds the instruction file alone, and its observer's proof
names no credential digest, so a proof that names one is refused.

**Sharing rule: many readers, one writer that runs alone.** Any number of
runs read one home at once. A sign-in, the only writer, never runs beside
them. A launch's store gate opens a read hold on the identity's store in
the same transaction as its approval and generation checks, so a sign-in's
mutation lease and a launch exclude each other up to the start. Under the
hold, the launch refuses a home any container mounts writable and runs a
networkless, read-only guest over `settings.json`. Once the run's
container exists and before it starts, one read checks the approval,
generation, and identity again and that the hold is still live, so an
approval the owner withdraws during preparation stops the start, and a
hold that lapsed before the container existed (when a sign-in could have
begun with no container for its in-use check to see) refuses it.

**What admission records instead of a digest.** The admission agent
binding records the generation's home volume (`auth_store_volume`) and no
store manifest digest. `domain.AdmissionStoreBinding` is the one
derivation: the engine builds the binding with it, and the closure recheck
and the admission write check against it through
`CheckAdmissionStoreBinding`. The review's journal binding records the enrollment, generation, and
home volume, mounted read-only, with no auth digest, no expiry, no mutation
lease, and the provider's endpoints reachable. The launch gate holds the
run to that generation and volume, so a re-sign-in between admission and
launch refuses the launch with `ErrCLIHeldHomeMoved`.

## Owner Decisions

**The contract change rides with its first consumer.** The binding change
is a `kind:contract` change carried in this unit, not a separate PR.
Chose this over a contract-only PR because the field's meaning is set by
the launch that reads it, and a contract PR alone would merge a field
nothing uses.

**`auth_store_volume` is set only on a CLI-held binding.** A Claude or
Codex binding keeps its JSON bytes and its content-addressed id, so no
stored row or golden moves. Chose this over recording the volume on every
binding, which would have changed every existing binding's id for a fact
those methods already pin through the digest.

**The read hold ends once the container runs.** Chose this over holding it
for the run's life because a hold that outlives the launch blocks every
re-sign-in until the longest review ends, and a lapsed sign-in is what a
re-sign-in fixes. From the start on, a sign-in's check that no container
mounts the home keeps it out, and the daemon lock keeps one out of a live
daemon.

## Mechanisms

**Credits are refused, beside the trust check.** The settings guest exits
3 for `trustedWorkspaces`, 5 for `useG1Credits`, and 4 for a settings path
that is not a readable file, and the launch refuses on each. The plan
proposed 3 for credits; 3 already means a trusted workspace in the trust
script this guest extends, so credits took 5, which the container CLI's
own failures don't use either. Presence of the key is enough: the CLI drops
a key left at its default, which is off. The guest checks trust again
because an adopted home was never checked.

**A read-only foreign mount is not a volume-lease conflict.** The review
volume leaser's recovery treated any volume it doesn't lease as foreign
and refused. It now tolerates a foreign volume mounted read-only, since
the shared home is one; a writable foreign mount still refuses.

**The start deadline is mapped onto the process clock.** The hold's window
is on the lease clock. The start's context deadline takes what remains of
that window from the process clock sampled first, as the Codex guard does,
so a lease clock that differs from the process clock can't stretch or
cancel the start.

**No refresh.** Freeside never refreshes a CLI-held sign-in; the owner
signs in again with `auth re-enroll`.

**Callers wait for the provider.** `freesided probe-lineup` and the
adapter proof don't take the home yet, and a launch that fails for the
sign-in doesn't yet raise the re-sign-in state: neither the probe command
nor a sign-in failure's output exists before the provider (#3952).
Follow-up: #4042.

## Refute-First Findings

From the author's refute pass and one fresh-context review, each recorded
as confirmed, disproved by a check, or allowed by a decision.

- **Confirmed and fixed: the start deadline used the lease clock.** A
  review's start deadline took the hold's expiry, on the injected lease
  clock, as a process-clock instant. It now maps what remains of the
  window onto the process clock (Mechanisms).
- **Confirmed and fixed: a probe never rechecked its hold.** A probe whose
  hold lapsed between the settings guest and its own container could start
  on a home a sign-in had begun writing. The probe now rechecks once its
  container exists and before it starts;
  `TestProbeLineupHomeRefusesOnceItsHoldEnds` fails without the check.
- **Confirmed and fixed: a withdrawn approval didn't stop a launch.** The
  approval was checked only when the hold was taken, so an approval the
  owner withdrew during up to 30 minutes of preparation still let the
  container start. The pre-start check now re-runs the approval,
  generation, and identity checks with the hold read
  (`GetCLIHeldHomeRead`).
- **Allowed: review collection exports a container that mounted the
  home.** The export is the stopped container's root filesystem, which a
  mounted volume isn't part of, and collection reads only the named result
  files. A Codex review's credential already relies on this, reaching its
  container as a symlink into the snapshot volume. The docs first claimed
  no such container is ever exported; they now say this instead.
- **Allowed: volume-lease recovery tolerates any read-only foreign volume,
  for every provider.** Only ward creates a container carrying the
  launch's random ownership label, and no Claude or Codex spec mounts a
  volume outside its leased set, so nothing reaches the looser case.
  Tolerating exactly the home would mean journaling it in the launch
  intent, a stored-format change for a state no path produces.
- **Allowed: the settings guest isn't granted through the runtime resource
  authorizer.** The sign-in, check, tier, and trust guests aren't either.
  Its name is in the `freeside-agy-` rig namespace (`wardname.AgySettings`),
  so rig cleanup covers a guest a crash leaves.
- **Allowed: a container removed between the list and its inspect refuses
  the launch.** The writable-mount scan fails closed on an inspect error,
  as the sign-in's in-use check does, and the runtime has no not-found
  error to tell removal apart from a failure. The window is one list and
  one inspect.
- **Disproved by a check: the home's bytes reaching output or records.**
  The test settings guest prints the whole home. The launch tests check
  that no refusal, journal binding, or admission record carries the home's
  marker, that no container mounting the home is copied into or read
  through exec, and that only the settings guest and the review mount it,
  read-only.

## Revisit When

- Anything weakens the runtime's in-use check or the daemon lock, since
  together they replace the read hold for a run's life.
- A runtime call that reads a container's files gains a caller on a path
  that mounts the home, or a runtime's root-filesystem export starts
  carrying mounted volumes.
- The CLI writes what it reads from the home into its root filesystem
  under a path review collection reads.
