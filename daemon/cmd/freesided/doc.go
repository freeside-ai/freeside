// Command freesided serves the local control plane. Agent execution is disabled
// until a driver is selected; the permanent fake is an explicit demo/test mode.
//
// Two GitHub facts shape prelaunch's issue read. GitHub answers 404, not
// a 200 with the pull request, when an installation token granted issues
// but not pull requests reads a number that names a pull request, so
// prelaunch reports such a target as not found. GitHub caps an issue body at 65536 characters, so
// prelaunch reads the answer under a larger byte bound and never truncates
// a real issue.
//
// A host firewall can drop a machine's traffic to its own non-loopback
// address instead of refusing it; Mullvad does this to the Tailscale range,
// so a dial to the daemon's own Tailscale listen address times out whether
// or not anything listens. Binding sends no packets, so the rig's occupancy
// probe falls back to binding the exact address, which a live daemon holds.
//
// macOS gives a Unix socket address a 104-byte sun_path buffer, and Go keeps
// one of those bytes for the terminating NUL, so the longest path
// net.ListenUnix accepts there is 103 bytes. A state root or even
// os.TempDir() can exceed that, so the pairing control socket lives in a
// short, private runtime directory under cordon.ControlSocketParent rather
// than under the state root.
//
// Three macOS and OpenSSH facts shape the cordon and execution-host verbs.
// macOS charges a program started through a disclaimed launch to that
// program, not to the binary that started it, so the cordon's disclaim verb
// starts a launch without lending it this binary's privacy approvals. The
// cordon's sandbox matches resolved paths, not the symlinks that lead to
// them, so the launcher's suite probes the resolved binary, plist, and
// socket. ssh-keyscan reads no account file it needs, so add runs it with an
// empty directory as HOME.
package main
