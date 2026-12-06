// Package diffscope is the deterministic diff-overlap check behind the review
// finding contract (plan §5.13): it parses a unified diff into per-path
// new-side changed line ranges and reports whether a finding's structured
// location resolves into the reviewed diff. It executes no git and holds no
// I/O; the engine feeds it the already-produced diff text (that wiring is
// #840's). A finding whose location does not overlap the reviewed diff is a
// contradiction the caller rejects, so the check fails closed on anything it
// cannot resolve: a nil location, a path absent from the diff, or a line range
// that touches no changed new-side line.
//
// Parse takes the `git diff -U0` form, so a hunk's new-side span is exactly
// its added lines and Overlaps can treat the whole span as changed; a context
// line would break that, so it is refused. Every parse doubt fails closed,
// because a validator that under-reads the diff would wave findings through.
//
// MergeNameStatusZ takes `git diff --name-status -z --no-renames` over the
// same base and head. git emits no file headers for a header-only change (a
// mode change, a binary change, or an empty-file add or delete), so without
// it a whole-file finding on such a path would read as a false contradiction.
// A header-only path gets no range, so only a whole-file finding resolves on
// it.
package diffscope
