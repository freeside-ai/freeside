# Keep Running Every Daemon Test On Pull Requests

**Recommendation: Reject reusing Go test results on PR Linux daemon shards.**
Over ten recent daemon merges, the median saving on the Linux critical path is
0 s, against the 25 s that #5055 requires. That estimate already favors the
cache, so no Linux confirmation run was made. The owner decides in #5057.

The reason is one package. `cmd/freesided` sets the critical path in eight of
the ten runs, and its test binary changed in all ten. A result is reusable
only when the whole test binary is unchanged.

| Decision rule | Result |
| --- | --- |
| Median saving of at least 25 s | **Fails:** 0 s |
| Actions cache under 8 GB | Holds if only results are saved: about 5.2 GB |
| Every invalidation case reruns or has a mechanism | Holds only with mechanisms not all built or tested here |
| Acceptable provenance risk | Holds with spot checks; the risk is close to today's |

## Hit Rates And Savings

**Method.** Each package's test binary was built at the merge and at its first
parent (`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -trimpath`) and
compared by SHA-256. A package counts as reused when the digests match.
`internal/store`, `internal/strictjson`, `internal/contentaddr`, and
`internal/strayrequest` never count here, because their tests walk `daemon/`
and every merge changed it. In all ten runs, the tested `daemon/` tree equals
the merge's, and the PR base is its first parent.

Times are measured job and step durations from attempt 1 of each PR's run.
The "after" column is an estimate: a reused package costs nothing, and the
`rest` shard still takes as long as its slowest package that must rerun.

| Merge | PR | Run | Reused / total | Large packages reused | Critical path before, after | Set by |
| --- | --- | --- | --- | --- | --- | --- |
| `fc2f76b45` | #5048 | 51892853101 | 46 / 80 | none | 202 s, 202 s | `freesided` |
| `75337b3ad` | #5044 | 51664712767 | 31 / 80 | none | 163 s, 163 s | `freesided` |
| `787b45a82` | #5043 | 51662715083 | 21 / 80 | none | 169 s, 169 s | lint |
| `a20de71c0` | #5042 | 51643988163 | 74 / 80 | engine, publish, integration | 114 s, 114 s | `freesided` |
| `64878ad94` | #5041 | 51623157118 | 48 / 80 | none | 142 s, 142 s | `freesided` |
| `150d896ce` | #5036 | 51619587701 | 72 / 80 | engine, publish | 148 s, 135 s | `rest`, then `freesided` |
| `b891fbb46` | #5038 | 51618731332 | 30 / 80 | none | 136 s, 136 s | `freesided` |
| `725912bef` | #5021 | 51536315334 | 54 / 83 | none | 149 s, 149 s | `freesided` |
| `c95b83bd9` | #5023 | 51534473614 | 63 / 83 | publish | 160 s, 160 s | `freesided` |
| `b8460c179` | #5019 | 51533650242 | 68 / 83 | publish | 170 s, 170 s | `freesided` |

Totals count packages that have tests. `cmd/freesided` and `internal/store`
were reusable in none of the ten.

Estimated saving per shard, in seconds, in the same merge order:

| Shard | Saving per merge | Median |
| --- | --- | --- |
| `rest` | 56, 58, 98, 79, 44, 83, 52, 92, 70, 41 | 64 |
| `freesided` | 0 in all ten | 0 |
| `store` | 0 in all ten | 0 |
| `engine` | 38 on #5042, 62 on #5036, otherwise 0 | 0 |
| `publish` | 54 on #5042, 39 on #5036, 47 on #5023, 66 on #5019, otherwise 0 | 0 |
| integration 1, 2, 3 | 41, 34, and 49 on #5042, otherwise 0 | 0 |

The `rest` shard would finish sooner, but nothing waits on it alone. The
answer holds under two wider checks:

- **More merges.** Comparing `cmd/freesided` binaries over the last 20 daemon
  merges found 3 unchanged. None of the three changed production Go.
- **A faster `freesided` shard.** If that shard took no time at all, the
  median saving would be 2.5 s. Lint and the other shards then set the path,
  so splitting `cmd/freesided` (#5054) doesn't rescue the idea.

Two known errors favor the cache. Other packages also walk `daemon/` source
(`internal/domain`, `internal/procbound`, and `internal/doclayout`, for
example) but were counted as reusable, and restore time is ignored. CI's own
binaries may be built with cgo on; that wasn't checked, because the result
isn't close.

One known error goes the other way. Go can also match on a binary's content
without its debug data, so a differing digest could still be a hit. Relinking
without that data gave the same answer for `cmd/freesided`,
`internal/daemoncompose`, `internal/store`, `internal/engine`,
`internal/publish`, and `internal/integration` in all ten merges. Smaller
packages weren't checked, so the reused counts could be slightly low. The
critical path can't change, because `cmd/freesided` or lint still sets it.

## Invalidation

Measured on macOS with Go 1.27.5, on real daemon tests except where stated.
Each case first reached `(cached)`, then took the change, then ran again with
`-count=1` for the true result.

| Change | Go's answer | True result | What would prevent a stale pass |
| --- | --- | --- | --- |
| New modification times only (`cmd/freesided/main.go`) | Reran in all four | Pass | Not needed; it only costs hits |
| `cmd/freesided/main.go`, violating edit, new time; `store` card-producer test | Reran, failed | Fail | Not needed |
| Same edit; `strictjson`, `contentaddr`, and `strayrequest` ratchets | Reran, failed | Fail | Not needed |
| Same edit, same size and time, all four tests | **Stale pass** | Fail | Times derived from git object IDs |
| `api/openapi.yaml`; `internal/signet` digest test | **Stale pass** | Fail | Outside-files stamp |
| `scripts/check-migration-history.sh`; `internal/verify` | **Stale pass** | Fail | Outside-files stamp |
| `prompts/phase-1a/implementer.md` removed; `internal/exec` | **Stale pass** | Fail | Outside-files stamp |
| A file only a child process reads (scratch module) | **Stale pass** | Fail | Always run such packages with `-count=1` |

- **Derived times work.** Setting each tracked file's and directory's time
  from its blob or tree ID let a second fresh clone at the same path reuse all
  74 `rest` packages with tests. The committed same-size edit then reran and
  failed in all four tests.
- **The outside-files stamp works.** It compares the git IDs of
  `api/openapi.yaml`, `prompts/`, and `scripts/` with those saved beside the
  results, and runs `go clean -testcache` when any differ. Derived times alone
  still gave a stale pass for `api/openapi.yaml`; with the stamp, the test
  reran and failed.
- **Any edit under `daemon/` can force a rerun.** Go also checks the entries
  of a directory a test lists: editing only `daemon/README.md` reran the three
  ratchet packages.
- **No Go file outside `daemon/` matters.** `internal/publish/publishtest`
  walks only `daemon/`; a forbidden import added under `docs/spikes/` passed
  with `-count=1` too.
- **No daemon test isolates the child-process case.** The `internal/domain`
  and `internal/export` tests that run `go list` have that shape, but the
  package sources it reads also feed the test binary.
- **Two mechanisms are named but untested.** Running child-process packages
  with `-count=1` first needs a list of them, which this work didn't make.
  Programs from the runner image, such as `git` and `bash`, aren't tracked
  either, so the stamp would also need the image version.

## Accounting

- **A reused package looks almost normal.** `go test -json` replays its `run`,
  `output`, and `pass` events. The only sign is the package's
  `ok … (cached)` output line and a package time near 0.
- **The current checks accept it.** With `-count=1` removed in a scratch
  clone, a repeated `rest` run reused all 74 packages and accounted for the
  same 12,258 cases, through `run_inventory()` and `account()`.
  `verify --shards darwin` passed on a fully reused 750-case shard. Nothing
  reports that no test ran.
- **`verify` would need two additions.** It would list reused packages by
  parsing those output lines, and rerun a sample with `-count=1`, requiring
  the same cases and outcomes.
- **`weights` would go wrong.** It scales by event times, which a replay
  compresses to almost nothing, so it must skip reused packages.

## Cache Size

- **Measured:** the `rest` shard's results are 60 MB raw and 2.1 MB with
  `zstd`. All files its test run added, including compiler output, are 80 MB
  and 6.2 MB.
- **Estimated:** scaled by `tests.jsonl` size (35.8 MB for all eight shards in
  run 51892853101, 18.0 MB of it `rest`), every shard's results come to 4 to
  12 MB per `main` push. With three generations kept, as now, the total stays
  near 5.2 GB: 5.19 GB in 34 entries today, 2.54 GB of it `daemon-build-v2`.
- **Six shards save nothing today:** `freesided`, `store`, `engine`,
  `publish`, and integration 2 and 3. They would need a results-only entry. If
  each instead saved its whole build cache at today's entry sizes (224 MB and
  87 MB), three generations would add about 3.2 GB and pass the 8 GB limit.

## Provenance

**A PR could plant a false pass, but it already can.** `actions/cache` looks
in a PR's own scope before `main`'s, the gap recorded in
`2026-10-24-1753-swift-build-cache.md`. Anyone who can run a changed workflow
on their PR could save an entry there, then revert the change. Other PRs and
`main` never read it.

- **Today's exposure is real.** PRs already restore compiled Go output from
  the same scopes, and `-count=1` doesn't protect it. In a scratch module,
  pointing one cache entry at a passing build of the package made a failing
  test pass under `-count=1`.
- **Reused results lower the effort, not the bar.** A false result is a text
  edit rather than a swapped object file, and leaves no test execution behind.
- **`main`-only trust** would need an `actions: read` check that the PR's
  scope holds no entry for the key. Applied to both caches, it would close both
  gaps.
- **Spot checks** with `-count=1` catch a planted or stale result only for the
  sampled packages, and only if they don't use planted compiled output.
- **`main` would have to change too.** `-count=1` stops Go saving results, so
  `main` would run `go clean -testcache` and then test without that flag.

## Revisit When

- `cmd/freesided`'s tests move into packages that few changes touch, so that
  the slowest shard is often reusable, and lint takes well under the tests'
  time. Reusing every test in these ten runs would have saved a median of
  54 s, so the ceiling is worth having only if the hit rate changes.
- The goal becomes runner minutes instead of PR wait time. The `rest` shard
  alone would save a median of about 64 s of its own time per PR.
