// Package gitrun owns the hardened baseline and shared process seam for
// daemon-local git plumbing. Callers retain their lane-specific config,
// environment, validation, and error-class sentinels.
//
// Two git facts shape the baseline. A -c override outranks repository-local
// config, so the baseline holds even in a repository whose own config sets
// the same keys; the base environment switches user and system config off.
// Modern git (about 2.46 and later) starts a detached "git maintenance run
// --auto --detach" child after a commit and other commands, which keeps
// changing .git after the foreground command returns; maintenance.auto=false
// stops it, and gc.auto=0 covers older git.
package gitrun
