# Give the Cordon's Launch Proof Its Own Launcher Binary

Issue #3814. Tier A: the change alters what a gate test feeds the gate.

## Decision

`TestFullProvesEveryDenialInARealLaunch` names a read-only file it makes
under the fixture's protected root as the launcher's binary, in place of
`/bin/ls`. The probe counts only a permission refusal of the launch's
write, from either the rule file or the file's own owner and mode
(`writeDenied` in `daemon/internal/cordon/probe.go`). The stand-in gets
both on every host: the protected-root denial covers it, since it sits
outside the launch's own directory, and its mode refuses the account,
which also meets the suite's control.

`/bin/ls` sits on the sealed system volume, and which error a write to it
gets depends on the host. The owner's Mac answers `EPERM`; GitHub's macOS
runner answers `EROFS`, which the suite doesn't count. System Integrity
Protection refusing the open first on the owner's Mac is the likely reason
they differ; nobody checked the runner's setting.

## Rejected

- **Accepting `EROFS` in the probe.** A read-only volume is neither the
  rule file's denial nor the install's ownership and mode, so counting it
  would accept a refusal that proves neither.
- **A root-owned system file such as `/etc/shells`.** It would work the way
  `/etc/hosts` does as the plist, but its refusal rests on the host's own
  files. The stand-in's rests on the fixture.

## Limit

The test doesn't prove the rule file alone for this path: pointing the
binary at a read-only file outside the protected root still passes, because
its mode refuses the launch too. That is the probe's documented contract,
not a gap this change opens: no rule denied `/bin/ls` either.

## Refute-First

One fresh-context reviewer found no code defect. Two claims about wording
were confirmed and corrected here and in the test's comment: that the
refusal must come from the rule file (the mode counts too), and that the
rule file denies every write under a protected root (it reopens the
launch's own directory). Checks disproved that the edit weakens the proof:
a writable stand-in fails the suite's control, and a write to a mode-`0400`
file under a denied path gets the sandbox's `EPERM`.

Revisit when the probe changes to tell the rule file's refusal from the
file mode's.
