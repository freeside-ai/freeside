# Trusted Warm Build Caches (Plan Revision 138)

Chose a daemon-built, read-only Go build and lint cache that seeds ward
rooms over cold rooms, a shared writable cache, or reused test results,
because every verification and handoff check now compiles the daemon from
scratch at `-p=2`, and the cache can remove that cost without letting a
candidate influence a later run or a verdict.

Source: the owner's throughput assessment of 2026-11-18 (tracker #3418,
exit item "Verification runs only the steps a change can affect, starting
from a warm cache"), with the rules the owner set in #3409. #3414 implements
it for verification rooms; warded writer rooms follow.

## Decision

- **Built only from merged code.** The daemon builds a cache only from a
  default-branch commit, in a clean ward room that starts cold, by the
  approved recipe. A candidate never builds one, so the only code that can
  shape a cache is code the owner has already reviewed and merged. No cache
  is built from another, so a bad entry lives only as long as rooms seed
  from the cache that holds it, and a revert's new commit builds a fresh
  one.
- **Content-addressed and bound** to the builder's toolchain digest and the
  project image digest. A room uses only a cache whose content matches its
  digest and whose bindings match its own, so a toolchain or image bump
  can't reuse output built by another.
- **Read-only source, writable copy, no write-back.** A room copies the
  cache into its own cache directory. Nothing a writer, candidate, or
  verifier writes reaches a stored cache.
- **No test result is reused.** Go stores test results in `GOCACHE`, so a
  seeded cache would otherwise print `(cached)` passes. A cached pass is not
  a run; how test results are kept out is #3414's mechanism. Compile, vet,
  and lint output keyed by its inputs may come from the cache, as it already
  does within one run: identical inputs give the same output, while a test
  can read state its inputs don't name.
- **An unusable cache decides no verdict.** A missing, mismatched, or refused
  cache means a cold run, so cache trouble can slow verification but never
  fail, skip, or pass a check. A bad entry under a valid key is a different
  case, covered by the residual below.
- **A seeded room is still a clean room.** The cache is trusted
  control-plane input, like the image, which keeps §6's "a ward's room and
  the slot executor's are clean rooms" true.
- **Not agent continuity.** §5.8 forbids carrying state from one invocation
  to another. No invocation writes the cache and each room's copy ends with
  the room, so nothing crosses invocations through it.
- **Evidence, not a match key.** The pass proof names the cache digest, or
  that the run was cold, the way it names the base: a later cache build
  leaves the proof valid.
- **Ward rooms only.** The cordoned self-check keeps the host caches it
  shares with every run, which revision 137 already accepts as not a clean
  room, and the slot executor keeps its digest-keyed offline dependency
  cache. Only Go build and lint caches are in scope.

## Rejected

- **One cache every room shares and writes**, as the cordoned self-check's
  host caches are. A candidate's build would write entries a later run
  trusts.
- **Writing a candidate's or writer's cache back**, for the same reason, even
  after the candidate passes: a pass says the tests passed, not that the
  cache entries the run wrote are honest.
- **Reusing test results.** A cached pass is evidence that some earlier run
  passed, not that this candidate's tests ran.
- **Making the cache digest a match key.** A seeded and a cold run prove the
  same thing, so a key adds no assurance. It would also void same-head
  verification reuse (#3445) each time a new cache is built. #3414's
  acceptance line "a proof with a different cache doesn't match" should read
  as evidence only; if the owner wants a match key, this choice and §6's
  "a later cache build leaves the proof valid" flip together.
- **Building the cache by compiling and linting alone**, so no repository
  code runs while the cache is written. That narrows what merged code can do
  in the building room, but the owner set the approved-recipe rule, and the
  residual is bounded by review of merged code. This stays open if review of
  #3414 prefers it.

## Residual

Building the cache runs the recipe's tests, so merged code runs in the room
that writes it; the cache is trusted as far as the owner's review of merged
code is. A seeded run trusts Go's cache keys to reuse output only for
identical inputs. Both are in §14's Trusted build cache row.

Revisit when: a cache other than Go build and lint is proposed; cordoned
verification gains a clean room; or code can reach the default branch
without the owner's review.
