// Package repotemplate copies small, test-owned repository fixtures from memory.
//
// Every copy of a cached fixture shares its metadata, so the metadata must be
// immutable. A build function must finish all its writes before it returns,
// turn off git's automatic maintenance, and leave no absolute path in the
// tree, including git alternates and worktree links: a plain git init fixture
// works, and a local clone or git worktree does not.
package repotemplate
