# Clone Cached PublicationSuccessor Values in ReadTx

## Bottom Line

Chose to clone `PublicationSuccessor.Reentry` into and out of
`ReadTx.publicationSuccessorReads` and guard future non-scalar fields with a
reflection test (#4149) instead of dropping caller-mutation isolation after
#4076 deleted the false scalar comment, or changing `domain.PublicationSuccessor`
to replace the pointer with a value struct.

## Decision

The Tier A comment audit of the approvals and client-authority groups
(`devlog/2026-12-05-1430-approvals-client-authority-comment-audit.md`, #4073)
flagged the comment on `publicationReadPath` in
`daemon/internal/store/publication_successor.go` claiming
`domain.PublicationSuccessor` held only scalar fields so callers could not
mutate cached entries. `PublicationSuccessor.Reentry` is a pointer
(`*domain.PublicationSuccessorReentry`), and `(*ReadTx).GetPublicationSuccessor`
stored and returned the struct value directly, sharing that pointer across
every reader in the same `ReadTx`.

We chose a package-private `clonePublicationSuccessor` helper applied at both
cache population and cache hit, paired with a reflection test over
`domain.PublicationSuccessor` and `domain.PublicationSuccessorReentry`:

- **Why keep isolation instead of dropping the guarantee:** `PublicationSuccessor`
  is a Tier A authority record that decides which head a cycle publishes and
  which base a writer starts from. A `ReadTx` serves multiple callers across a
  single transaction, including `PublicationSuccessorChain`, which compares
  cached reads against freshly decoded rows. Relying on every caller to treat
  a returned pointer as read-only is unenforceable in Go.
- **Why clone in the cache instead of changing `domain.PublicationSuccessor`:**
  Replacing `*PublicationSuccessorReentry` with a value field and presence bit
  would alter a shared domain contract and its JSON wire shape across
  unrelated callers for a cache-local isolation concern. Cloning at the cache
  boundary costs one small struct allocation on reentry reads and keeps the
  domain contract unchanged.
- **Why pin struct fields with reflection:** Cloning only `Reentry` would
  silently drift if a later change added another pointer, slice, map, or
  non-scalar struct field to `PublicationSuccessor` or
  `PublicationSuccessorReentry`. `TestPublicationSuccessorCacheKnowsEveryNonScalarField`
  fails closed whenever a non-scalar field appears outside the known `Reentry`
  pointer.

## Refute-First Check

Each claim below was tested against `daemon/internal/store/publication_successor.go`
and `daemon/internal/store/publication_read_cache_internal_test.go`:

- **Claim: cloning only on cache hit leaves the cache exposed to the first caller.**
  Disproved by check: `GetPublicationSuccessor` clones when storing into
  `tx.publicationSuccessorReads[cacheKey]`, and phase one of
  `TestPublicationReadCacheIsolatesReentryMutation` mutates `first.Reentry`
  before reading `second` (which failed before the fix and passes after).
- **Claim: cloning only on cache store leaves the cache exposed to later callers.**
  Disproved by check: `GetPublicationSuccessor` also clones on cache hit, and
  phase two of `TestPublicationReadCacheIsolatesReentryMutation` mutates
  `second.Reentry` before reading `third` and asserts distinct pointers and
  unchanged stored values.
- **Claim: another path reads or writes `publicationSuccessorReads` without cloning.**
  Disproved by check: searching `daemon/internal/store/` confirms only
  `tx.go` (initialization in `Store.Read`) and `GetPublicationSuccessor`
  access `publicationSuccessorReads`; `WriteTx` and `InternalTx` leave it nil.
- **Claim: cloning breaks `PublicationSuccessorChain` equality or panics on nil `Reentry`.**
  Disproved by check: `clonePublicationSuccessor` preserves `nil` without
  dereferencing (checked in `TestPublicationSuccessorCacheKnowsEveryNonScalarField`),
  and `reflect.DeepEqual` in `PublicationSuccessorChain` compares pointer
  targets by value, with the `internal/store` suite passing.
- **Claim: a future non-scalar field on either struct bypasses the clone.**
  Disproved by check: `TestPublicationSuccessorCacheKnowsEveryNonScalarField`
  walks every field of `domain.PublicationSuccessor` and
  `domain.PublicationSuccessorReentry` and rejects any non-scalar kind other
  than `PublicationSuccessor.Reentry` of exact type
  `*domain.PublicationSuccessorReentry`.

## Revisit

Revisit when `domain.PublicationSuccessor` or `domain.PublicationSuccessorReentry`
gains a new non-scalar field (`TestPublicationSuccessorCacheKnowsEveryNonScalarField`
will fail and point directly to `clonePublicationSuccessor`), or if `ReadTx`
replaces per-key map caching with a different authority-caching mechanism.
