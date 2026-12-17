// Package clicontract checks, offline and with no credential, how a vendor
// CLI build treats its state before the daemon trusts a new version of it.
//
// Check starts the CLI the way a cordoned launch does, inside a sandbox that
// reaches only a stand-in provider on one loopback port and writes only its
// own configuration and temporary directories. Every prompt, instruction
// file, and planted file carries its own random marker, so what the CLI sent
// to the stand-in shows what it read. A build passes when:
//
//   - A turn finishes with only those directories writable.
//   - Nothing planted in the checkout or the home directory (instruction
//     files, settings, hooks, MCP servers) reaches a request or runs.
//   - A resumed session sends its predecessor's turn, and resuming a session
//     that doesn't exist fails with the CLI's typed reason instead of
//     starting fresh (Claude only: a cordoned Codex review is ephemeral).
//   - A fresh session never sends an earlier session's text.
//   - After a kill before or during an answer, the next fresh turn works,
//     and a resume either keeps the killed turn or fails with the typed
//     reason.
//   - Two sessions answered at once finish and stay apart.
//
// The stand-in answers the two vendors' streaming protocols with a fixed
// reply, so the check proves the CLI's own behavior and nothing about a
// model. ErrBroken marks a build that failed a check; any other error means
// the check itself couldn't run.
package clicontract
