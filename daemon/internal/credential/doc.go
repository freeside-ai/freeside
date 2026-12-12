// Package credential handles Claude setup tokens on the daemon host, without
// a container runtime.
//
// It may import neither ward nor wardstore, and both may import it. A provider
// that still runs in the ward hands its checks in as functions, so nothing
// here starts a container.
//
//   - enrollment_store.go records an enrollment: its identity, its first
//     generation's binding, and the mutation lease, in one transaction. Codex
//     enrollment shares the identity and bootstrap checks.
//   - credential_read.go reads an enrollment's current token under a read hold
//     and returns it only when its digest matches the generation's record.
//   - integrity_probe.go checks every enrolled store against its record.
//   - claude_usage_collector.go serves the usage that writer turns report. It
//     holds captures in memory and makes no request.
package credential
