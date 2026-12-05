// Package nodetest gives _test.go files the node on PATH, checked to run.
//
// A version manager's node shim can sit on PATH and still exit nonzero: a
// mise shim does with no version set, or with a HOME that doesn't hold its
// install, such as the throwaway HOME scripts/check.sh gives a test run on
// macOS. exec.LookPath finds such a shim, so a test that ran it would fail
// with errors that never name node. Path fails the test naming the node it
// found and what that node printed.
//
// Usage (from any _test.go):
//
//	node := nodetest.Path(t)
package nodetest
