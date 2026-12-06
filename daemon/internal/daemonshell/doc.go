// Package daemonshell runs the freesided process that package main
// composes. A Shell serves the API on its listener and the loopback twin,
// serves and closes pairing control, tracks every long-running goroutine
// (Go), supervises their exits (ComponentExited), publishes the readiness
// record, and tears the process down (Close). The listener functions here
// decide which addresses the daemon may bind: loopback, or an address
// Tailscale reports as its own.
//
// Exit supervision classifies each ComponentKind once. An HTTP or pairing
// control failure ends the process for a restart; a workflow-side failure
// records a durable stop that keeps the API up and unattended admission
// closed until an operator resumes it after a fresh start
// (EnableDurableStopRecovery); a panic stays a panic.
//
// Pairing control sits behind the PairingControl interface, Serve and
// Close only, because its configuration and control routes live in package
// main's Tier A pairing files and stay there. For the same reason the
// order of cleanup on a failed start stays in run(): it stops signal
// handling first and then calls AbortStart, and it alone closes the store
// and lock on a start that fails before the shell exists.
//
// Facts about macOS and Tailscale the listener checks rely on: tailscaled
// serves its local API at /var/run/tailscaled.socket when it runs as a root
// system daemon (Homebrew's and Tailscale's open-source tailscaled, after
// `tailscaled install-system-daemon`); the Tailscale app serves no socket
// there. The app's bundle (App Store or standalone) holds its CLI, and
// Tailscale's own installer links a CLI into /usr/local/bin; root installs
// both. Homebrew's /opt/homebrew/bin is writable by the owner's account. The
// kernel's peer credentials on a Unix socket name whoever created the
// listening socket, and launchd creates a user agent's listening socket as
// root and gives the file to the agent's account. macOS's /var/run is
// root-owned and writable only by root and group daemon. Darwin's
// local-socket credential ABI reports XUCRED_VERSION 0.
//
// Close imposes no deadline on the credential-bearing session teardown: plan
// §5.2 closes the stop-wait fork on the unlimited side, because any finite
// grace recreates SIGKILL mid-lease, and the supervisor's exit timeout is
// effectively unlimited to match. The wait cannot be indefinite by accident:
// each subprocess site is bounded by internal/procbound, and Serve restores
// signal disposition before it closes, so a second SIGTERM ends the process.
// Abandoning a lease is then a human's deliberate choice, which is the
// distinction §5.2 draws. Close releases the App authority writer lock only
// after the sessions and workers that use it have stopped.
// ServerShutdownBudget, by contrast, bounds only the HTTP drain, which holds
// no credential lease and loses nothing durable when a slow request is
// abandoned.
//
// A primary bound to a Tailscale-owned address always gets a loopback twin at
// its port, IPv6 primaries included, so a same-host client has a path a host
// VPN cannot drop; the daemon never runs reachable only over Tailscale. The
// readiness file's same-host reader uses that loopback URL, while stdout and
// pairing keep the primary URL for remote devices (plan §5.2 Reachability).
// ConnectionModeOf has only loopback and tailscale, the two addresses the
// listener admits; a relay mode arrives with the §5.19 relay. A requested
// restart exits with status 0, and the LaunchAgent's KeepAlive starts the
// daemon again, which reads its stored state afresh.
package daemonshell
