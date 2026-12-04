# Write No Code Comments

## Bottom Line

The owner chose, on 2026-12-03, to ban code comments in Freeside outright,
over a comment budget by kind, an edit hook, or a CI guard, because a
comment can't be enforced, costs context on every read, and can excuse a
shortcut. What a comment would say goes where something checks it: a test
named for the reason, a name that carries the intent, or a package's
`doc.go`. Comments a tool reads survive. The rule lives in AGENTS.md (Code
Comments); the drain units on tracker #4031 delete the existing comments.

## Evidence

Measured at `78ba59f53` on production Go under `daemon/` (#4026):

- 71.8k comment lines against 288.6k code lines, 32% of bytes.
- The comment share of non-blank lines rose from 16.6% on 2026-09-08 to
  20.2% on 2026-12-02, and 23.5% of the lines added in the last 300 merges
  were comments.
- In a sample of comments that state a rule, a test already held the claim
  in most cases; a few had no test.

## Owner Decisions

- **The rule:** write no comments or docstrings.
- **Survivors:** directives a tool reads (build constraints, `//go:`
  directives, `nolint` and `#nosec` lines with their explanations, cgo
  preambles, generated-file markers, the SQL `-- drop:` line, shebangs), a
  package doc in `doc.go`, and a shell script's file header.
- **Routing:** a test named for the reason; failing that, a helper or
  constant name; failing that, the package's `doc.go`. History and issue
  numbers go in the commit body; unfinished work goes in an issue.
- **Existing comments:** delete or convert one when you change the code it
  describes; the drain units take the rest.
- **A false claim is a finding:** file it; don't write a test that passes
  around it.
- **Enforcement is the instruction alone.**
- **A proven comment-only change in a Tier A path is Tier B**, and in a
  shared package it isn't a `kind:contract` unit. The proof tool shows the
  code and kept directives are unchanged, so such a change grants, screens,
  and changes the shape of nothing. Without a passing proof the change
  keeps its path's tier.

## Rejected Options

- **A comment budget by kind**, keeping some kinds of comment. Any kind
  kept still goes unchecked, which is the rule's reason.
- **An edit hook that refuses a comment.** The owner declined it.
- **A CI guard that fails on a comment.** The owner declined it. The
  instruction is the whole enforcement, and re-running the strip tool
  clears comments that come back.

## Implementation Choices

- **gofumpt as a library over hand-coded blank-line rules.** The strip tool
  deletes comments by byte range and formats with `mvdan.cc/gofumpt`
  v0.12.0, the version golangci-lint 2.15.0 bundles, so its output is what
  the lint step's formatter accepts. Reprinting a pruned syntax tree with
  `go/printer` leaves blank lines where comment lines were.
- **Token-stream comparison over walking the syntax tree.** The proof
  compares the two versions' `go/scanner` tokens with comments skipped.
  Equal token streams parse to identical trees, the check needs no
  per-node code, and its first difference names a line.

Revisit when golangci-lint's pin moves to a release that bundles another
gofumpt: bump the module's gofumpt with it.
