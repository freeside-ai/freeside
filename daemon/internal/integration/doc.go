// Package integration holds cross-package composition tests for seams no
// single package owns, such as the candidate path that feeds the
// publication gate (plan §5.6).
//
// It carries no production code; the tests live in integration_test, so the
// daemon's real packages never depend on this one.
package integration
