// Command freeside-comment-strip removes the comments from the named Go
// files, keeping only the comments a tool reads (internal/gocomment), and
// rewrites each file in place in gofumpt's format.
//
// It takes file paths, not directories, so a drain unit chooses its files;
// for example, from daemon/:
//
//	go run ./cmd/freeside-comment-strip $(git ls-files 'internal/scheduler/*.go' ':!:internal/scheduler/*_test.go')
//
// Each file's gofumpt options come from the nearest go.mod above it. A
// rewritten file prints on stdout and a skipped generated file on stderr. A
// file whose bytes would not change is left alone. Exit status: 0 on
// success, 2 when a path isn't a .go file or a file can't be read, parsed,
// or written.
package main
