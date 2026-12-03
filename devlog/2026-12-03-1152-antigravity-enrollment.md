# Antigravity Enrollment Without Reading the Sign-In

Decision scope: #3945 on tracker #3937. Evidence: the
[spike note](2026-12-02-1100-antigravity-spike.md), the
[third-harness note](2026-12-02-1149-antigravity-third-harness.md), and the
[vocabulary note](2026-12-03-0846-antigravity-vocabulary.md). The agent
chose the mechanisms below while implementing the owner-approved plan on
#3945; the owner can veto any of them before the PR lands.

The Antigravity CLI keeps its Google sign-in in a home volume Freeside
creates. Freeside enrolls, re-signs in, adopts, and checks that home
without reading a byte of it: every guest runs a fixed command on the
digest-pinned agy image, and the runtime calls that read a container's
files (root-filesystem export, copy-in, exec) are never made on these
paths. A test plants a marker in a stand-in home and shows it reaches no
output, error, or store row.

## The Decisions

**The account binding comes from the operator.** No `agy` interface names
the signed-in account (spike item 3), so `-account` is the operator's
label, recorded as the identity's binding. Chose this over reading the
token's claims or a Google API because either would read the credential,
which the third-harness note forbids. The cost: Freeside can't tell when
the operator signs in a different account under the same label.
Re-sign-in refuses a different label, so the label stays one account's
name as far as Freeside can enforce.

**One Antigravity account per installation, by count, in the enrolling
write.** `RecordClientEnrollment` refuses a second `antigravity_cli`
enrollment whatever its label, and an identical replay still converges.
Chose a count over a uniqueness constraint on the label because the label
is operator text and two labels can name one account. The count lives in
one function; any future writer of an enrollment row has to go through it.

**The sign-in check is `agy models`, read by exit status.** Exit 0 is
signed in; exit 1 with the CLI's sign-in message is signed out; anything
else is inconclusive and never reads as signed in. Chose this over
`agy -p`, which waits for a code, and over reading the home's files. The
check runs only inside the operator's enroll and re-sign-in commands. The
integrity probe gains a hook for it under the same read hold and
generation recheck, records no mark from it, and skips Antigravity
enrollments with `sign_in_check_off` while the hook is unset, which
production leaves it until #3946 grants a standing approval for calls no
person starts.

**The guest's exit status, not a status line.** The plan asked the guests
to print a status line, on the assumption that an attached `container
start` might not pass the guest's status through. Apple `container` 1.1.0's
`start --attach` exits with the guest's status, so `StartAttached` returns
it. Only 0 is guaranteed to come from the guest (the runtime CLI can fail
with any other code), so every guest's success is exit 0, and every other
reading is inconclusive or a refusal that grants nothing. The trust guest
uses 3 (a trusted workspace) and 4 (unreadable settings), neither of
which the container CLI's own failures use (1 and 64), and either refuses. Keeping both a status line
and an exit code was rejected as two sources of truth.

**A 512 MB home.** The spike's home held a 578-byte token, settings, a
29-byte auth state, and the CLI's logs, crash files, and plugin
registries, which grow with use. 512 MB leaves that room on a sparse
volume that costs only what it holds.

**A failed enroll deletes the home, even after a successful sign-in.** A
trusted workspace, an inconclusive check, or a failed append after the
sign-in discards that sign-in, so the owner signs in again. This keeps the
Claude flow's rule that a failed enrollment leaves no store. Keeping the
home was rejected because a home with a trusted workspace or an unknown
state would then sit under a recorded enrollment with no generation, and a
rerun would refuse the existing volume.

**A failed re-sign-in keeps the previous generation, not the previous
home.** `agy acp --login` writes the home before the checks run, so a
failed re-sign-in can still have changed it. Restoring the old home would
mean copying it, which reads it. The records keep the previous generation
current, and the operator reruns the command.

**Adoption checks only that the volume exists.** `auth adopt` runs no
guest on an existing home: adoption is the path for a home the owner
already signed in, often on a stopped deputy root, and a guest would spend
a provider call no person started. A home that turns out signed out is
caught by the next re-enroll or, after #3946, the probe.

## Refute-First Results

A fresh-context reviewer tried to prove the change wrong before commit.

**Confirmed and fixed:**

- **Adoption could take another identity's credential volume as the
  home.** A later re-sign-in would then mount it writable under the Google
  identity's lease, which never fences the other identity's readers.
  `auth adopt` now refuses a volume another identity names as its interim
  volume or its current generation's store.
- **The tier read hid a guest left behind.** A tier guest whose teardown
  couldn't prove it gone may still mount the home, and its error was
  dropped with the tier. That error now fails the command with the removal
  instructions; any other tier failure still leaves the tier empty, and
  the command now says the tier couldn't be read.
- **The re-sign-in port had no real-store test.** A store test now covers
  its binding, its `cli_held` refusal, and its refusal under a read hold.

**Allowed by decision:** adoption runs no trust guest, so an adopted home
can carry a `trustedWorkspaces` entry that enroll and re-sign-in would
refuse. Checking would need an agy image on `auth adopt` and a container
start on a path that otherwise runs none; the owner signs adopted homes in
by hand and can re-enroll to get the check. #3947, which first mounts the
home into runs, is where an unchecked trust list starts to matter.

**Disproved by a check:**

- **Guest output reaching Freeside surfaces.** The trust guest's streams
  are discarded; the check guest's output is matched against one fixed
  phrase and dropped; the tier guest's stdout is decoded only for the
  message id, the error code, and the tier name, and every failure is a
  fixed error. No path calls export, copy-in, exec-read, or a logger.
- **A failed enroll deleting a volume it didn't make.** It deletes only a
  volume it created after proving none of that name existed, under the
  no-daemon lock, as the Claude flow does.
- **Other cleanup deleting the home.** Run-scoped cleanup deletes only
  labeled or manifest-recorded rig names, and the home's name is refused
  inside the rig namespaces.
- **Bypassing the one-account count.** `RecordClientEnrollment` is the
  only insert path for an enrollment, and it counts inside the write.
- **Re-signing in the wrong enrollment or account.** The domain ties
  `antigravity_cli` to `cli_held`, the label is compared after the lease is
  taken and the lease is released on refusal, and the append re-checks the
  binding's volume and generation.
- **A non-zero status granting anything.** Only 0 grants; 3 and 4 refuse;
  a deadline or signal is an error, never a status.
- **The lease running out mid-flow.** The 20-minute sign-in and three short
  guests fit in the 30-minute lease, and an append after expiry fails
  closed.

## Revisit When

- A real sign-in under #3954 shows the terminal relay fails (raw mode,
  window size, or Ctrl-C not reaching the guest), or that `agy acp
  --login` never exits on its own after a sign-in.
- Apple `container` stops passing the guest's exit status through
  `start --attach`.
- A second Antigravity account becomes a goal; the count rule is the one
  place to change.
