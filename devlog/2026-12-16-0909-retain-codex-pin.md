# Retain the Approved Codex Executable

Homebrew removed the daemon's pinned Codex version during #4794. A later
check lost the host's conformance proof even though the approved binary
had worked minutes earlier. The owner asked for automatic recovery.

Chose a digest-addressed copy inside the protected daemon directory over
automatically adopting whatever version replaced it. The path in settings
supplies bytes, while the configured SHA-256 still decides which executable
can receive a review credential. Conformance and review use the same copy.
The cordon grants read access only to that file within the tools directory.

The recovery test challenges a missing source across restart, damaged
retained bytes, and a different executable found on PATH. A matching
replacement can repair the copy. A changed digest cannot authorize itself.
No cleanup runs during rotation because an earlier process may still use
its copy.

Review found that attended launches can ask programs about approvals
without a full conformance pass. They now check the managed pin before
those questions, including after a failed recovery.
The staging file gets its executable mode before the atomic rename so
concurrent repairs cannot expose a non-executable replacement.
