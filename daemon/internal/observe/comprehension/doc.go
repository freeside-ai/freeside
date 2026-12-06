// Package comprehension computes the plan §9 comprehension measures from the
// telemetry the store records (issue #924). It is pure: it takes slices and
// returns typed results with explicit numerators and denominators (§9
// normalization by volume), importing only the domain vocabulary. The operator
// command fetches the rows through the store's observation-only surface and
// hands them here; nothing in this package reaches the store, so it stays
// trivially testable and structurally unable to influence policy.
//
// The non-concluding actions mirror the signet actions whose outcome sets no
// item status. A new record-only action joins that set, or it would inflate
// the override rate.
package comprehension
