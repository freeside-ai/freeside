# Runner Types Leave Ward Before Ward Does

Chose to move Ward's runner-neutral declarations into a new
`internal/runnerio` package, behind aliases Ward keeps in one file, over
rewriting Ward's own files or moving review parsing in the same unit, for
#4623. Ward is being retired (tracker #4634), and Cordon, the export scan,
and the units after this one need those types without importing a VM
runner.

## The Split

- **`runnerio` holds what any runner is given and reports:** inputs and the
  prompt file, the Claude instruction composer, the redacting `SetupToken`
  and `CodexAccessSnapshot`, run reports and their sentinel errors, recovery
  outcomes, the handoff shape, and launch sizes. It imports only `domain`,
  `contentaddr`, `export`, `exec`, and `strictjson`.
- **`reviewjournal` starts with one string,** `ReviewFindingsJSONSchema`,
  because `cordon` uses it. The review records, parsers, journal interface,
  and retained-review decode go there in #4689.
- **`strictjson` takes `RejectDuplicateJSONKeys`,** since it is a strict
  decoding rule like the rest of that package.

## The Owner Split the Review Part Out

The owner chose on 2026-12-11 to land the `runnerio` part alone and file the
review part as #4689, which starts after this unit, with #4629 starting
after #4689. The plan had proposed the split for order and safety: #4624 and
#4627 need only `runnerio`, only #4629 needs the review part, and the review
part splits the 25-method review provider interface, which reshapes code
instead of moving it. Landing the pure move first keeps that reshaping in a
diff of its own.

## Aliases Instead of Rewriting Ward

Ward keeps every moved name in `internal/ward/moved.go` as a type alias,
constant, variable, or one-line forward, so its other files and tests change
only where a lowercase method on a moved type became a Ward function or a
lowercase helper became exported. Rewriting Ward's 200 files to the new
names would have buried the move in churn for a package #4631 deletes. A
moved helper Ward still calls (`failf`, `walkRoot`, `cleanAbs`, and their
kind) is exported from `runnerio`; Ward reads a `SetupToken`'s bytes through
the existing `Reveal` and a snapshot's expiry through `Expires`, so no field
was exported and no new accessor was added.

## Refute-First Pass

The unit moves a credential type and the instruction composer, so it got
the refute-first pass before the first commit. A move is behavior-preserving
when the moved code is the same code, so the pass compared code, not runs:

- **Every moved declaration matches its original.** A Go AST comparison,
  comments stripped, of each declaration in `runnerio`, `reviewjournal`,
  and `strictjson` against the same declaration in Ward at the base commit:
  182 identical, 48 differ only by the 31 export renames `moved.go`
  forwards, and the schema string is byte-identical to the literal behind
  Ward's old alias.
- **Every method that became a Ward function has the same body** (the five
  leased-credential accessors, `registrySetDigest`,
  `codexAuthProviderEndpoints`, and `sameStallState`).
- **Files outside Ward and the new packages change only qualifiers.** With
  imports dropped and `runnerio.`, `reviewjournal.`, and the moved
  `strictjson` name mapped back to `ward.`, every one of the 172 files
  matches its base, apart from one line-length rewrap.
- **`token.value` to `token.Reveal()` is the same bytes.** `Reveal` returns
  `bytes.Clone(value)`, and Ward's five call sites only measure, hash, trim,
  or write those bytes.
- **Every base test survives with its assertions.** All 1306 test functions
  in Ward and `strictjson` at the base exist after the change. The moved
  instruction tests call the bundle composer that Ward's
  `composeClaudeInstructions` wrapped in one line, with the same arguments.

## Fresh-Context Review

One reviewer in a fresh context, briefed to refute, found no blocker: no
body or literal changed, every sentinel error is the same value through its
alias, every alias is an alias, the redacting types keep their `String`,
`GoString`, `Format`, and `MarshalText`, and every removed test reappears
by name. Its three other findings:

- **Stale references, fixed.** Four live docs and script comments named a
  moved symbol's or file's old Ward home. The dated records in `devlog/`
  and `docs/spikes/` keep theirs.
- **The exported Codex auth parser, declined.** `InspectCodexHostAuth` now
  returns the parsed `auth.json`, raw tokens included, to any package. It
  creates no new source: a caller must already hold the file's bytes, and
  Ward's forward is the only caller. The exposure to watch is a future
  caller printing the parsed struct.
- **`reviewjournal` is not on the Tier A list, deferred to #4689.** It
  holds one schema string that constrains a model's output and grants
  nothing; the parsers that judge findings stay in Ward, which is listed.
  #4689's contract already adds the package when those parsers arrive.

## Revisit When

- #4689 lands: `reviewjournal` should then hold the review part, and this
  note's one-constant package is gone.
- #4631 deletes Ward: the tests of moved code that stayed in Ward (they need
  Ward's runtime, fakes, or CLI decoders, such as the duplicate-key decoder
  tests) die with it, so that unit must move or replace each one it still
  needs.
- `HandoffSpec` and `LaunchBound` lose their last builder in #4624, #4627,
  or #4629: they are Ward-shaped, and only those units decide whether they
  stay in `runnerio`.
