# Keep Tracker Projection Outside the Daemon

For #5080, use the reviewed free-skills export as the only implementation
of tracker refresh. Keep its executable release independent of the
admitted guidance channel. The integration digest deliberately omits
guidance digests. It cannot pin the exact package, so the release also
binds the entire manifest, platform, invocation, profile, and limits.
A guidance recovery cannot select another executable. Restoring one
requires an admitted build and snapshot, with the previous snapshot
available as evidence only.

Use a private pipe for the program. A temporary pathname would leave a
replacement window. The kernel launches the system sandbox with only
the four explicit descriptors. The profile permits the initial exec by
the sandbox launcher, the runtime's root directory read, and the code
descriptor. It grants no access to files below the root. The agent's
general profile would allow unrelated reads.

On Darwin build 26B131, setting address-space and data limits returned
EINVAL. A successful exit alone also cannot prove memory use stayed
within budget. Supervise resident size during execution and check the
kernel peak when reaping. Sampling can overshoot between checks. A task can
disappear from process inspection just before it becomes waitable.
Use Darwin resource accounting to distinguish a departed process from
other sampling failures and still require the exit measurement.

## Refutations

- **Package substitution.** Rebuilding from local objects and replaying
  the reviewed vectors checked the exact integration point. Mutated
  inputs and a redirected program path fail packaging. Daemon-only CI
  could miss a change to the file set, so the release test also runs
  the offline verifier.
- **Ambient authority.** A private fixture could open its file, connect
  to its loopback listener, look up its Mach service, fork, and exec
  before confinement. The same operations failed under the profile.
  Oversized, partial, memory-heavy, and nonterminating programs yielded
  no results. An enclosing sandbox prevents the dedicated profile from
  loading. The ordinary Mac suite checks that hold, and a separate
  unconfined test process supplies the positive controls.
- **Stale advice.** A different tracker or input digest failed the result
  check. Revoking during evaluation prevented delivery. Substituting an
  evaluator held the occurrence. Restoring the reviewed release with
  fresh admission reproduced the proposal without publishing anything.
- **Contradictory facts and malformed reports.** The same base could
  have conflicting states across units or disagree with the observed
  merge or the open tracker itself. A proposal could retain membership
  while changing prose elsewhere. Reject conflicts before evaluation,
  bind edits to the input and returned text, and check known holds
  against the proposed startable list and chart. Check direct revocations
  of the interpreter and integration digest alongside the snapshot pins.
- **Valid output rejected.** Raw parity alone missed CRLF border edits
  and cross-repository waits with a shared repository name prefix. Use
  the reviewed refresh results as positive inputs to the guard too.
  Only the Status chart and Units list admit their respective edits.
  A branch supplied for an open base must match its Dependencies note.

Revisit the host pin and rerun the controls when the system build,
interpreter, sandbox, or upstream behavior changes.
