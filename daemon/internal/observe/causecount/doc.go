// Package causecount counts how often each typed cause occurred over a period,
// so a cause that keeps coming back is visible without an analysis (issue
// #3238). It is pure: the operator command reads the stored rows through the
// store and hands them here as occurrences, and nothing in this package reaches
// the store. The counts are advisory (Tier C) and grant nothing.
package causecount
