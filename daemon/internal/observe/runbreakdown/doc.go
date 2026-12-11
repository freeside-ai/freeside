// Package runbreakdown projects where workflow runs spend wall-clock time:
// per-run class totals, hold reasons, working splits by verification and
// admitted role, optional ordered segments for a single run, and nearest-rank
// p50/p95 summaries across a window of runs.
//
// It is pure: callers read authenticated run facts through signet and hand
// them here, and nothing in this package reaches the store or signet. The
// report is advisory (Tier B) and grants nothing.
package runbreakdown
