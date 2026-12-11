# Commit Input Listing

Issue #2683 makes the project-image gates list each commit's inputs once.
Every gate read its 5 to 8 input paths through `CommitReader.ReadFile`,
one `ls-tree` per path, and read the manifests again for the lockfile and
Go module clauses. The gates decide image rebuilds and upkeep adoptions
from untrusted repository manifests, so this is Tier A. It builds on the
batch reader in `devlog/2026-11-06-0904-verify-batch-reads.md`.

## Decisions

- **One listing per commit, blob reads lazy.** Chose a `CommitFiles`
  listing that `Read` classifies and reads path by path over reading every
  blob up front. The batch reader stops after a refused object, so reading
  ahead could move today's `ErrMalformedTree` on one path into an
  `ErrGitPlumbing` fault on another. Each gate lists a commit the first
  time it reads there and reuses the listing for every later read at that
  commit; reads keep their order, limits, and wrapping.
- **The listing passes `-t`.** Without it, `ls-tree` descends into a
  requested directory when another requested path lies under it and drops
  the directory's own entry, so `vendor` would read as absent and the gate
  would stop refusing vendored Go modules. Records are matched by exact
  name; the ancestor trees `-t` adds are skipped.
- **The gate's memo owns the layout.** `observeBaseInputs` takes the
  layout from the memo that built the path set, so a read outside that set
  can't come from a second layout; it would fail with `ErrInvalidOptions`.
- **`blobAt` keeps its single-path `ls-tree`.** The verifier's recipe
  source (`source.go`) still uses it, and the issue puts the verifier's
  other readers out of scope. It shares the entry parse and read with
  `Read`.

## Refute-First Findings

- **Old and new reads agree.** Disproved by a check: a scratch comparison
  ran the old per-path `blobAt` read and the new `ListFiles` and `Read`
  over 300 generated commits with random nested trees of regular files,
  executables, symlinks, gitlinks, blob-mode entries naming a tag, and
  tree entries naming a blob, requesting random present, absent, nested,
  and duplicate paths in shuffled order at limits of 1, 3, and 64 bytes.
  Of 1,411 reads, all agreed in content, presence, error class, and error
  text, except the corrupt-tree case below.
- **A requested directory reads as absent.** Disproved: the new verify
  test reads `nested` as unreadable while `nested/file` is listed too, and
  fails when `-t` is removed.
- **A refused object changes another path's result or class.** Disproved
  by a check: the 64-byte limits refused every tag entry by size, so a
  second pass of 60 commits added a 4,096-byte limit. Its 258 reads
  included 7 `ErrMalformedTree` refusals and 3 later reads that failed
  because the batch reader had stopped, and all agreed old and new.
- **A tree that names a path twice fails the listing.** Confirmed by the
  fresh-context review and fixed: a hand-built tree can hold two entries
  with one name, and the first listing returned `ErrGitPlumbing` where
  `blobAt` read the first record. The listing now keeps the first record,
  and `TestCommitFilesReadsTheFirstOfDuplicateEntriesAsReadFileDoes`
  fails on the earlier code.
- **One commit's listing serves a read at another commit.** Disproved:
  the memo is keyed by commit, and the Go module and lockfile gate tests
  read the same paths at two commits with different content.
- **A gate refusal, its order, or its detail text changes.** Disproved:
  the projectimage tests pass unchanged apart from the pinned count and
  one test that now builds the gate's memo.
- **A corrupt tree fails the whole listing.** Allowed by the issue's
  design. When a tree entry names a non-tree object and a requested path
  lies under it, `ls-tree` fails, so every read at that commit gets the
  listing's `ErrGitPlumbing` where the old code failed only at that path.
  In the gates, every directory input is read before any manifest except
  the recipe's `.freeside`, so the only changed outcome is a commit whose
  `.freeside` entry is corrupt and whose manifest is unreadable: the old
  gate returned its unreadable-manifest decision, and the new one returns
  a plumbing error. Neither rebuilds or adopts. Reaching it needs a tree
  that `git fsck` rejects.
