// Package storetest provides file-backed test stores from a migrated template.
// Tests of migrations or Open behavior must use store.Open directly instead.
//
// Open opens an existing file as it is, so reopen tests keep their rows and
// epochs; Copy writes the template only to a path that doesn't exist, so the
// code under test seeds the epoch on its first open. RecordIdentityOnPool
// records the pool before the identity, because an identity recorded alone
// creates its pool with unlimited launches. Setting a limit afterward would
// give both revisions the same instant. BindSubject gives a run-scoped item
// a minimal run parent; a test of run lineage creates its full run instead.
//
// The filing gate refuses to admit or approve a follow-up filing without a
// duplicate search, so a test that allocates a filing writes one with
// PutNewDuplicateSearch first. DispatchFollowUpFiling leaves the state a
// crash between sending a create and reading its answer leaves: an intent and
// one started attempt with no response. A repository holds one outstanding
// intent at a time, so a second seed in the same repository needs the first
// resolved with LedgerFiledFollowUpIssue.
package storetest
