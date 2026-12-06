# Tie `AllEvidenceProducerClasses` to `EvidenceProducerClass.valid`

## Bottom Line

Chose to keep `EvidenceProducerClass.valid` in
`daemon/internal/export/evidence.go` as a compile-time `switch` with
`default: return false`, rather than reading the exported mutable
`AllEvidenceProducerClasses` slice at runtime, and enforced bidirectional
agreement through internal and external tests (#4131). Adding tests that
guard a Tier A refusal gate in `daemon/internal/export/` is Tier A work
(`AGENTS.md`, Assurance Tiers, Classification).

## Context

The Tier A comment audit (#4072) flagged a false claim in
`daemon/internal/export/evidence.go` stating that `AllEvidenceProducerClasses`
defined the single-member contract for the agent evidence channel. Commit
`59b955a7d` (#4076) removed the comment under the no-code-comments rule, but
the registration gap remained: nothing in `daemon/` read
`AllEvidenceProducerClasses`, and no test asserted that
`AllEvidenceProducerClasses`, the declared `EvidenceProducerClass` constants,
and `EvidenceProducerClass.valid` accept the exact same set.

## Decision and Rejected Option

Chose test-enforced bidirectional coupling over changing
`EvidenceProducerClass.valid` to scan `AllEvidenceProducerClasses` at runtime
because:

- **No mutable runtime gate:** `AllEvidenceProducerClasses` is an exported
  package-level slice. A Tier A validation gate must not read a mutable
  exported slice at runtime when a compile-time `switch` with
  `default: return false` already matches the project's enum convention
  (`AGENTS.md`, Daemon Coding Conventions, Switches over enums).
- **Bidirectional enforcement in `export_internal_test.go`:**
  `TestAllEvidenceProducerClassesMatchesValid` checks both runtime state
  (`AllEvidenceProducerClasses` equals `[]EvidenceProducerClass{EvidenceProducerAgent}`,
  every member passes `valid()`, and `EvidenceProducerClass("").valid()` is
  `false`) and static structure across active non-test `daemon/internal/export/*.go`
  files using `go/parser`, `go/ast`, and `go/types`. It resolves every
  declared `EvidenceProducerClass` constant (including type aliases,
  conversions, and builtin calls such as `max`), verifies
  `AllEvidenceProducerClasses` is a composite literal of unique identifiers
  matching those constants, and verifies `func (c EvidenceProducerClass) valid() bool`
  consists solely of a `switch` on its receiver whose non-default cases are
  unique identifiers returning universe `true` for that exact set and whose
  `default` clause returns universe `false`.
- **Cross-package coverage in `evidence_test.go`:** Because
  `daemon/internal/domain/scope_conflict.go` imports `daemon/internal/export`,
  the external test package `export_test` runs
  `TestEvidenceProvenanceValidateMatchesDomainProducerClasses` over every
  member of `domain.AllProducerClasses`, asserting `EvidenceProvenance.Validate()`
  returns `nil` if and only if the class is in
  `export.AllEvidenceProducerClasses` and `export.ErrInvalidEvidenceProducer`
  otherwise.

## Verification and Review (Tier A)

- **Refute-first mutation checks:** Temporarily mutating
  `daemon/internal/export/evidence.go` and reverting after each check
  confirmed the tests fail on all nine drift modes and pass once restored:
  1. Widening `AllEvidenceProducerClasses` to include `"verifier"` failed both
     the internal runtime and AST checks and the external
     `domain.AllProducerClasses` test.
  2. Adding `case "verifier":` to `EvidenceProducerClass.valid` failed both
     the internal AST check and the external test.
  3. Adding `case "custom":` to `EvidenceProducerClass.valid` failed the
     internal AST check.
  4. Declaring an unregistered typed `EvidenceProducerClass` constant failed
     the internal constant-set check.
  5. Declaring an unregistered constant via `EvidenceProducerClass("extra")`
     failed the internal constant-set check.
  6. Rewriting `valid()` as `return c == EvidenceProducerAgent` without a
     `switch` failed the internal AST shape check.
  7. Declaring an unregistered constant via `max(EvidenceProducerAgent, "worker")`
     failed the internal `go/types` constant-set check.
  8. Declaring an unregistered constant through a Go type alias
     (`type producerAlias = EvidenceProducerClass`) failed the internal
     `go/types` constant-set check.
  9. Declaring a blank `const _ EvidenceProducerClass = "blank"` failed the
     internal blank-constant check.
- **Fresh-context review (round 1):** An independent cross-provider read-only
  reviewer (`codex`, `gpt-6.2-astra`) found one blocking gap in the initial
  syntax-only constant collector: it missed typed constants produced by
  builtin `max(EvidenceProducerAgent, "worker")` and constants declared
  through a Go type alias. Fixed by switching constant, receiver, and boolean
  resolution to `go/types` with `types.Unalias` (following
  `daemon/internal/domain/enum_registration_test.go`), and confirmed by
  mutations 7 and 8 above.
- **Fresh-context review (round 2):** A fresh cross-provider review on the
  revised diff found no blockers. It noted one non-blocking edge case: under
  `go test -overlay`, `parser.ParseFile` reads on-disk files rather than the
  overlay. Declined because Freeside builds and tests on-disk checkouts and
  never runs `go test -overlay`, matching `domain/enum_registration_test.go`
  and `importer/guarantees_test.go`.

## Revisit When

Revisit this decision if the agent evidence channel intentionally widens
`EvidenceProducerClass` beyond `EvidenceProducerAgent` (which will fail the
sole-member runtime check and require updating the channel contract), or if
Freeside adopts `go test -overlay` in CI.
