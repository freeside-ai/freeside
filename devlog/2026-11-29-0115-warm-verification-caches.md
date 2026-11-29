# Seed Verification Rooms From a Trusted Warm Go Build Cache

Work unit: #3414 (Tier A: verification verdicts, destructive cleanup). It
implements plan §6, Trusted Build Caches. How it works is in
`daemon/README.md` (Seed Verification Rooms From a Build Cache) and
`daemon/internal/buildcache/doc.go`; this note records why.

## Owner Decision: One Unit

The plan estimated about 3,000 authored lines against the 1,500 budget and
proposed two units, seeding and building. The owner kept one on 2026-11-29:
"Don't split large items". One PR carries every step.

## Decisions

- **Each command unpacks its own copy from one archive,** over mounting the
  stored cache read-only or sharing one copy per verification. A room writes
  its cache, and a copy that one command wrote would carry candidate bytes
  into the next. Unpacking took 3 to 58 s, by how busy the host was.
- **A cache's digest is the SHA-256 of `record.json`,** which names the
  archive's SHA-256, over the archive's own hash as the plan had it. One
  digest then covers the commit, image, and toolchain as well as the bytes.
- **A store of its own under the state directory,** over the artifact store.
  Retention deletes caches, artifacts are never deleted, and the cordon
  denies a cordoned writer the state directory.
- **Build scratch sits under `<state dir>/verify-scratch`,** over the plan's
  upkeep directory under the seed root. The seed root can sit outside the
  state directory, where a cordoned writer runs as the daemon's account and
  could write a build's cache. The startup sweep covers both.
- **Sealing drops each test's input list and coverage profile, and the
  expiry mark is only the second layer,** over the plan's mark alone. Go
  merges a stored profile before it looks at the mark, keeps a result stored
  exactly at it, and reads a mark it can't lock as none. Without an input
  list Go looks no result up at all.
- **The mark is the last time an entry can carry,** over the plan's "now". A
  build room's clock ahead of the host's would leave results newer than
  "now".
- **Four caches per repository,** over the plan's two. A cache newer than a
  candidate's base can't serve it, and `main` often moves several times while
  a candidate is in flight. Four cost 3.9 GB at Freeside's measured size.
- **A build never waits for memory,** over joining the memory order as an
  image build does. A recorded wait of the daemon's own holds back every
  launch, which an optional build isn't worth. Like any of the daemon's own
  work, a build that finds room still runs ahead of a launch waiting for
  more; skipping then needs a store query, a contract change.
- **The report names the cache and the match key doesn't.** Same-head reuse
  accepts any cache, so a pruned or newer cache reruns nothing.
- **Only an unattended daemon builds caches.** An `attended_dev` daemon
  verifies no candidate, so it would pay for builds nothing reads.

## Refute-First Findings

One fresh-context pass ran before the first commit, and a second and a third
reviewer read the commits before the push, with tests outside the checkout.
The third found no blocker.

Confirmed and fixed:

- **A build's memory wait held back launches,** and the next build waited
  behind a reservation its predecessor had left. A build now recovers what
  one left and never waits.
- **A small, deep cache took hours to unpack,** outside the command's
  timeout. Sealing bounds depth, the entry bound is smaller, and unpacking
  has a five-minute bound that ends cold.
- **A result stored at the expiry mark was reused,** shown with Go 1.27.4.
  Sealing drops what Go would find it through.
- **Headers, padding, and the trailer escaped the byte limit,** so sealing
  could store a cache that unpacking always refused. All of them count.
- **An expired result's coverage profile was still merged,** so a coverage
  gate that fails cold could pass seeded (second reviewer, shown with Go
  1.27.4). Sealing drops input lists and profiles, which also makes the
  guarantee independent of the mark.
- **A power loss could leave a listed cache with missing bytes.** Both files
  are synced before the rename.
- **Fuzz inputs a build found were sealed** (third reviewer). A deep import
  path made the cache too deep to store, and a seeded fuzz command would
  have started from them. Sealing leaves them out.
- **A pruned directory that held a foreign file was renamed first,** so it
  stayed on disk and no longer counted (third reviewer). Pruning looks before
  it renames.
- **A `.DS_Store` kept a cache from ever being pruned,** since it made the
  directory hold more than a cache does. macOS writes one into any directory
  Finder shows, and this host's state directory held 14. It goes with its
  cache; any other extra file still keeps the directory whole.
- **Removal took a cache's two files before it refused a directory that held
  more.** It now looks first, and such a directory stays whole.

Allowed:

- **A cache whose record can't be read is never pruned.** Nothing then shows
  the store wrote it, and deleting narrowly matters more than the disk. A
  change to the record's format must remove the older ones.
- **A crash's left build makes the next start take the image builder's
  turn,** because the reservation's kind is an image build's. Start already
  waits for that and logs it, and a kind of its own is a contract change.
- **A damaged archive whose record is whole is still chosen,** so commands
  run cold and that tip isn't rebuilt until another replaces it. It costs
  time, never a verdict.
- **A build that started its recipe isn't retried for that tip and image,**
  even after a host fault, until a restart. The next tip builds.
- **With no memory budget, a crash orphans a build's container,** as it does
  an image proof's. The reservation's label is what recovery finds it by.
- **A merged commit's own code can poison what it caches.** Merged code is
  what the plan trusts. It can affect verifications of candidates whose
  nearest cached ancestor is that commit.
- **golangci-lint's analysis results are reused.** They are not test results,
  and they too come from merged code.

Disproved:

- **Links, devices, swaps, and case folding at sealing:** each entry is
  opened without following a link and must be the file that was listed. The
  mark overwrites a planted file under any case.
- **A build room that outlives its command:** an unproven end is an error,
  and an error stores nothing.
- **An unmerged tip, another repository, or an unapproved recipe:** the fetch,
  the repository identity, and the approval each refuse it before a command
  runs.
- **A prune during an unpack:** the archive stays readable through its open
  file, and one gone before it opens is a cold run.
- **Unconfirmed: a runtime that refuses the second mount would fail the
  command rather than run it cold.** The measurement ran with the mount, and
  the workspace's own mount has the same shape.

## Findings

- **Freeside's own recipe fails in its project-image room on `main`.** Three
  tests assume a host the room isn't (#3835). A failed command stores no
  cache, so none is built for Freeside until that is fixed. The measurement
  therefore used a base and a candidate from before them.
- **Seeding saved no wall time that the host's load didn't blur.** Real
  ward room, 4 CPUs and 2048 MiB, container CLI 1.1.0, base `a498c3c69` and
  candidate `a78a421f7` (#3768), the cache filled from the two daemon
  commands only. CPU is user plus system time of the shell's children (bash
  `times`). The host was shared: its one-minute load ran from 17 to 147 over
  the repeats, which are the second and later rows of each command and ran
  seeded before cold. No run printed a `(cached)` result.

  | Command | Cold wall / CPU | Seeded wall / CPU |
  | --- | --- | --- |
  | `check.sh daemon vet lint` | 5m23s / 13m05s | 2m58s / 6m44s |
  | `check.sh daemon vet lint` | 4m55s / 10m49s | 8m07s / 11m04s |
  | `check.sh daemon build test` | 8m06s / 18m46s | 8m43s / 16m04s |
  | `check.sh daemon build test` | 17m25s / 23m10s | 11m45s / 17m36s (failed) |
  | `check.sh daemon build test` | 7m43s / 16m25s | 8m52s / 18m31s (failed) |

  The two failures are `TestStoredCorpusResumesAfterProfileEncodingBump`, the
  open flake #3494, whose stuck subtest waits three minutes. It also failed
  with no build cache mounted, on the host, the same night. Two of three
  seeded runs against none of three cold ones is too few to rule a link to
  seeding in or out. Sealing took 4 to 5 s. The store as first measured held
  1,174,310,400 bytes; without input lists and profiles it holds 981,865,984.

## Revisit When

- Go changes how it reads a past test run back.
  `TestUnpackedCacheReusesNoTestResult` fails then.
- Unpacking costs more than it saves: unpack once per verification and clone
  the copy for each command.
