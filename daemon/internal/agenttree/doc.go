// Package agenttree reads and renders the admitted-agent tree (plan §5.4,
// §5.8): the operator-authored fragments, route model lists, lineup, and
// name-to-digest map. policy/README.md fixes the layout and the file formats.
//
// The daemon reads one revision of the tree from an exact commit (ReadCommit,
// Parse) and never writes it. The render side (Render, Migrate, Patch) only
// computes files so `freesided auth adopt` and `freesided auth migrate-tree`
// can print a patch for a human to review and commit, keeping every tree
// change under review.
//
// The text formats are line-oriented with space-separated fields, so a change
// reads as a one-line diff. Every file ends with one newline, so the patch
// renderer never needs git's no-newline marker, and carries no comments: a
// comment would be operator text the daemon reads past. A route's model list
// is operator text outside agents.lock, like the lineup, and binds at
// admission only.
//
// ReadCommit takes only a full commit object name, read through git's object
// store and never the working tree, so admission runs against one reviewed
// revision. Only plain files are read, since a symlink or submodule would
// make the content depend on something outside the reviewed commit. A whole
// load fails on any malformed file, because a partly read tree would admit
// against configuration nobody reviewed as written.
//
// Patch replaces a changed file whole, which keeps the patch a function of
// the two revisions alone. Leftover agent and offer documents, a kind the
// tree no longer has, are still read, so they reach Parse and are refused
// with the fix instead of being skipped.
package agenttree
