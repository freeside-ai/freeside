// Package golden is the daemon's shared golden-file test helper: a
// single Assert function and a package-level -update flag, so every
// lane's golden tests share one shape and one regeneration switch.
//
// Usage (from any _test.go):
//
//	golden.Assert(t, "case-name", got)
//
// which compares got against testdata/case-name.golden. Run the test
// with -update to (re)write the golden file from the produced value:
//
//	go test ./internal/foo -run TestBar -update
//
// Assert uses a case's name verbatim as its golden file's stem, so the name
// must be a stable, filesystem-safe identifier.
package golden
