// Command freeside-comment-proof proves that the changes between two
// revisions touch nothing but comments. It is the check that makes a
// comment-only change to a Tier A path Tier B (AGENTS.md, Assurance Tiers).
//
// Run it inside the repository; flags precede <base> <head>, paths are git
// pathspecs relative to the working directory, and no path means the whole
// tree:
//
//	freeside-comment-proof [--allow-package-doc] <base> <head> [<path>...]
//
// Every changed file is compared. An added, deleted, or non-Go file differs.
// A modified Go file passes when internal/gocomment's CompareWithOptions
// accepts its two versions: the same code with comments skipped, and the same
// comments a tool reads, in the same places. Passing --allow-package-doc sets
// AllowPackageDoc so prose edits inside a doc.go file's package doc pass while
// keeping every other check (code tokens, tool directives including directives
// inside doc.go's package doc, cgo preambles, generated files, carriage
// returns, and file status) intact. Each differing file prints as `path: reason`
// on stdout, followed by a count line. A run with no changed file proves
// nothing, so it fails. Exit status: 0 when every file passes, 1 when any
// differs, 2 when no file changed or on a usage or git error.
package main
