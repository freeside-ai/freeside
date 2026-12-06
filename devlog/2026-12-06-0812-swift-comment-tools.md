# Swift Comment Strip and Proof Tools

## Bottom Line

Chose to build the Swift comment strip and proof (#4083) on swift-syntax in
a standalone SwiftPM package, `app/CommentTools/`, over a hand-written Swift
lexer and over adding swift-syntax to `app/Package.swift`. The tools follow
the Go tools' contract (`daemon/internal/gocomment/doc.go`) with four named
differences, listed in `app/CommentTools/README.md`. The owner decided on
2026-12-05 that `// MARK:` doesn't survive. The Swift drain (#4084) uses
these tools.

## Dependency Choice

- **Chose swift-syntax, pinned exact at 604.0.0.** It is the parser the
  Swift toolchain and swift-format use, so a file it parses without errors
  is the file the compiler sees, and its trivia model separates line, block,
  and doc comments.
- **Rejected a hand-written lexer.** Nested block comments, raw strings with
  any number of `#`, multiline strings, and interpolations that contain
  comments or string literals are where a lexer goes wrong, and a mistake
  there deletes code or keeps a comment. A proof built on the same lexer
  would share the mistake.
- **Rejected adding swift-syntax to `app/Package.swift`.** Every app build,
  every Xcode package resolve, and the Linux CI job's mirror cache would
  carry a large package only these tools use. The standalone package keeps
  its own `Package.resolved`, and the app's resolved files don't change.

## Design Decisions

- **Survivors are what a tool reads.** swift-format's ignore directives in
  exactly the forms swift-format 6.4 reads (read from its source at
  `swift-6.4.3-RELEASE`: the rule-mask regex for line comments, and the
  pretty printer's exact block form), and a manifest's
  `swift-tools-version` line. Doc comments go.
- **`// MARK:` goes** (owner decision, #4083). Xcode's jump bar shows it,
  but no build, lint, or format result depends on it.
- **Strip doesn't format.** The Go strip formats with gofumpt as a library.
  Doing the same here would mean a swift-format package at exactly the
  toolchain's version, 6.4.4, which no swift-format tag carries. The drain
  runs the toolchain's `swift-format format` after the strip, and the proof
  rejects any token that pass changes.
- **Strip proves its own output.** Each strip runs the proof's compare
  against the input and refuses a result that fails, so a removal rule that
  joins tokens or moves a directive stops the strip instead of reaching a
  commit.
- **Compare checks the trivia-free tree, not only tokens.** In Go, equal
  token streams parse to equal trees. In Swift, whitespace decides whether
  an operator is prefix, postfix, or infix, so compare also checks node
  kinds.
- **A directive's place ignores blank lines.** Go's compare matches blank
  lines around a survivor because gosec groups comments by blank lines.
  swift-format reads a directive from the next token's leading trivia
  whatever the blank lines, and removing a doc comment above a directive
  (the app's common shape) changes them. Requiring them to match would fail
  every such strip for no tool's sake. The directive's next token, its
  position on the line, and its indentation still must match.

## Evidence

At `cb55fe551`, a dry run parsed all 382 non-generated app Swift files
without a syntax error and counted 19,211 removable lines. Stripping every
one in a scratch clone, then running swift-format's rewrite and
`app format`'s lint, left a lint-clean tree, and the proof passed on every
changed file; one changed numeric literal made it fail.

The issue named two generated forms. Review found a third:
`app/Sources/FreesideAPI/ContractDigest.swift` opens with Go's
`// Code generated ... DO NOT EDIT.` header, and `app generate` checks it
for drift, so the rule treats that header as generated too.

## Revisit When

- The app's swift-format pin moves to a version whose ignore-directive forms
  differ, or a new tool starts reading a comment form.
- The Swift toolchain gains syntax swift-syntax 604 can't parse; the strip
  then refuses the file, and the pin moves.
