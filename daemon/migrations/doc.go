// Package migrations holds the daemon's ordered schema migrations, embedded
// into the binary so a deployed daemon carries its own schema history (plan
// §5.2: single static binary). It is spine shared-contract territory: schema
// changes land only through kind:contract work units.
//
// Files are named NNNN_description.sql with NNNN contiguous from the first
// file's version. The store applies pending files in order, one transaction
// per file, recording each version in schema_migrations (see
// daemon/internal/store). Migration files must not contain BEGIN/COMMIT (the
// store owns the transaction) and are immutable once merged: fixing a
// migration means adding a new one.
//
// The first file is a baseline: 0120_baseline.sql squashes migrations 0001
// through 0120 into one generated file, which a new database applies as
// version 120. squashed_history.txt lists one "version name digest" line for
// each replaced migration so existing databases still open; the store refuses
// any database whose history stops below the baseline. See daemon/README.md
// (Squashing Migrations) for the squash rule.
//
// Contiguous numbering prevents silent parallel authorship. If two branches
// claim the same next number, contiguity and digest checks fail once one
// lands instead of leaving an ambiguous order; the second branch renames its
// file behind the first at rebase. Every migration must also declare each
// schema name it removes on a "-- drop: <kind> <name>" line, which the store's
// declared-drop test checks. See daemon/README.md (Adding a Migration) for
// the steps.
package migrations
