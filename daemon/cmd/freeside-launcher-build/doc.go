// Command freeside-launcher-build prints the deterministic build identity of
// the execution-host launcher: a sha256 digest over the union of the import
// closures of ./internal/cordonhost and ./internal/commitplancheck (which
// cordoned launches invoke through the freeside-commit-plan shim).
//
// Run from daemon/:
//
//	go run ./cmd/freeside-launcher-build
//
// The hash covers a stream version tag, every in-module package in the closure
// sorted by import path and its non-test source, native, and embedded files
// across build tags (sorted by module-relative path with path, length, and
// bytes), each external module in the closure with any replace directive, and
// go.mod's go and toolchain lines. Exit status: 0 on success, 1 on a listing,
// read, or parse error, 2 on unexpected arguments.
package main
