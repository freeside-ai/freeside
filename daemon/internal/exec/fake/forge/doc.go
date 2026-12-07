// Package forge is a loopback double of the GitHub surface the publisher
// uses, paired with the local-git publication transport that pushes to it.
// Integration tests script it across recovery paths; the ephemeral scenario
// daemon serves it in-process so scripted runs publish PRs without GitHub.
//
// State is exported on purpose: tests set faults and inspect effects directly
// (reading and writing fields like Forge.PRs under Forge.Mu as the handler
// does). The double is not a contract: it answers only the requests the
// publisher makes today and reports anything else through Config.Report.
//
// Layout:
//
//   - forge.go      Forge, pull requests, token source, and auditor
//   - forges.go     Forges and Transports for several repositories
//   - transport.go  Transport, its sealed checkout, and re-entry fetches
//
// Kept dependencies (dropping any would mask a defect):
//
//   - PushHead reads the checkout's Dir (as the real transport pushes from the
//     working tree), so a review that consumed the checkout fails here too.
//   - Branch and head come from the gate capability, so a push the Publisher
//     never cleared cannot stand in.
//   - PR responses always carry Draft, because the forge fails closed on its
//     absence.
//   - Auditor reports the requested ref, because the handoff refuses any other.
//
// Wrong tokens receive 401 and are reported through Config.Report. Git clears
// ambient, global, and system config and pins identity and date so commits
// produce identical SHAs across runs.
//
// Before hooks on TokenSource, Auditor, Transport, and RoundTripper take no
// context, so a blocking test hook is not released by deadlines or timeouts.
package forge
