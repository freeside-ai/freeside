// Package contract holds reusable tests for implementations of the execution
// interfaces. Implementations call the runners from their own test packages;
// production binaries do not import this package.
//
// A harness only forwards calls to the implementation under test and exposes
// its durable readback; the runner owns every assertion. An Artifacts harness
// prepares whatever an invocation's claims need first (the store-backed
// adapter's claim row references a persisted invocation), returns
// RecordClaims errors verbatim, reports found as false when nothing was
// recorded, and recognizes its own write-once conflict.
//
// A known divergence admits one filed implementation mismatch: its case still
// runs and only the exact cited failure is skipped, a different failure in
// that case still fails, and a case that now passes fails until the stale
// allowance is removed.
//
// A driver that recovers an invocation outside the caller reports it as
// running and not live until recovery ends, so the stage runner inspects a
// recovered invocation until that answer changes, within a bound.
package contract
