// Package forge is a loopback double of the GitHub surface the publisher
// uses, with the local-git publication transport that pushes to it. The
// integration tests script it to drive publication through every recovery
// path; the ephemeral scenario daemon serves it in-process so a scripted run
// publishes a pull request without reaching GitHub.
//
// The doubles' state is exported on purpose. Tests set faults and inspect
// effects directly, so a field like Forge.PRs is read and written under
// Forge.Mu by the caller, the way the handler itself does. The double is
// not a contract: it answers exactly the requests the publisher makes today
// and reports anything else through Config.Report.
//
// Layout:
//
//   - forge.go      Forge, its pull requests, the token source and auditor
//   - forges.go     Forges and Transports, for several repositories at once
//   - transport.go  Transport, the checkout it seals, and its re-entry fetches
//
// The double keeps the real transport's dependencies where dropping one would
// mask a defect: PushHead reads the checkout's Dir, as the real transport
// pushes from the working tree, so a review that consumed the checkout fails
// here too; branch and head come off the gate capability, so a push the
// Publisher never cleared cannot stand in; PR responses always carry Draft,
// since the forge fails closed on its absence; and the Auditor reports the
// ref it was asked for, since the handoff refuses an audit of another ref. A
// Forge request with the wrong token is answered 401 and reported. Git
// neutralizes ambient, global, and system config and fixes the identity and
// date, so a commit it writes has the same SHA on every run.
//
// The Before hooks on TokenSource, Auditor, Transport, and RoundTripper take
// no context, so a test that blocks in one is not released by the caller's
// deadline or the client's timeout.
package forge
