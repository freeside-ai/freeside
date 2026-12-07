// Package gocomment strips comments from Go source and proves that a change
// removed nothing but comments. Freeside writes no code comments (AGENTS.md,
// Code Comments); the strip and proof commands built on this package let a
// unit delete a package's existing comments and show the deletion changed
// nothing else.
//
// A survivor is a comment a tool reads, which strip keeps and compare checks:
//
//   - A Go directive, by the rule go/ast uses to keep directives out of doc
//     text: "//line ", "//extern ", "//export ", or "//" followed directly by
//     [a-z0-9]+:[a-z0-9]. This covers //go:build, //go:embed, and //nolint,
//     each kept as its whole comment, so a "//nolint:x // reason" keeps its
//     reason. The block form "/*line " is kept too.
//   - A comment golangci-lint reads as a nolint: after leading slashes and
//     spaces are trimmed, its text starts with "nolint" followed by a space,
//     a colon, or nothing. This keeps "// /nolint:x", which nolintlint
//     can't see, and "// nolint:x" and a bare "// nolint", which it flags.
//   - A "// +build" constraint, which go/build still reads in a file with no
//     //go:build line.
//   - A comment in which a line starts with #nosec, block comments included,
//     and every comment after it in its group, because gosec reads a
//     suppression's rule list from the rest of the group.
//   - The cgo preamble: the comment group cgo reads for import "C", on the
//     import declaration when it has one spec, parenthesized or not, or on
//     the spec.
//   - The whole package doc of a file named doc.go.
//
// Every other comment is removed, including a prose line grouped with a
// directive (other than one after a #nosec), a package doc outside doc.go,
// and prose that mentions a directive mid-sentence. A generated file, by
// [ast.IsGenerated], is left alone.
//
// Strip removes each comment by byte range and then formats the result with
// gofumpt as a library, the way golangci-lint's gofumpt formatter does, so
// the output passes the lint step's format check. Reprinting a pruned syntax
// tree instead would leave a blank line wherever removed comment lines left
// a gap in positions. The gofumpt version in go.mod must be the one the
// golangci-lint release pinned by GOLANGCI_LINT_PIN in scripts/check.sh
// bundles (go version -m on that binary shows it); bump the two together.
//
// Compare accepts a change when both versions parse, their token streams
// with comments skipped are equal (automatic and explicit semicolons alike),
// and their survivors are equal: the same raw bytes, before the same token,
// in the same place on their line (after code, first on the line with the
// same indentation, or after another comment), with a blank line on the same
// sides. Tools decide what a directive applies to from that place: gosec
// finds a #nosec through ast.CommentMap, which attaches a comment by blank
// lines, and a //line directive works only in column 1. Lines are counted
// in the raw file, never as a //line directive remaps them. Equal token
// streams parse to identical syntax trees, so this is at least as strict as
// comparing the trees with comments removed. A file that is generated in
// either version must be byte-identical. A file with a carriage return is
// refused, because the scanner drops it from comment text and would hide
// the bytes after it from the compare. Because compare uses the same survivor rule as
// strip, a directive form the rule misses would be stripped, or added, and
// still pass. Lint and the build catch a lost //nolint, #nosec, //go:build,
// or //go:embed, but nothing catches an added one in a form the rule
// misses, so a new form a tool reads joins the rule.
//
// CompareWithOptions accepts a CompareOptions struct. Setting AllowPackageDoc
// permits prose edits in a doc.go file's package doc by omitting that comment
// group from whole-group survivors, while keeping token, tool-directive
// (including directives and #nosec groups inside doc.go's package doc), cgo
// preamble, generated-file, and carriage-return checks intact. Default Compare
// passes CompareOptions{}, keeping a doc.go file's package doc as a survivor
// so comment-strip runs cannot drop package docs.
package gocomment
