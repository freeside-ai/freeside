// Package domaintest builds domain values that tests in several packages
// need and production code never constructs this way.
//
// Each builder returns the value behind one golden in
// internal/domain/golden_test.go, and TestGolden takes its fixtures from
// them, so "valid" has one definition. An option edits the value, or for a
// constructed type the constructor's input, before validation. A builder
// panics when its options produce an invalid value, which is a broken
// fixture, not a case under test; a test that needs an invalid value changes
// the returned value instead. The review record's admission snapshot names
// the run and invocation, so an option that changes either also replaces
// Admission. The golden execution admission lists its capabilities unsorted
// to exercise the constructor's canonicalization.
//
// MustConclude gives a closed item the conclusion its close records, so a
// fixture that closes an item by hand passes the store's transition gate: an
// item with decided_at gets a decision conclusion at that instant, a
// dismissed item without one is decided at ConcludedAt, since only a decision
// dismisses, and any other closed item gets the daemon cause its status
// implies. An item that already carries a conclusion is returned unchanged,
// and an item no close produces, such as an open one, panics.
package domaintest
