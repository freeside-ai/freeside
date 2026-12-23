// Package credential handles Claude setup tokens on the daemon host, without
// a container runtime.
//
// It may import neither ward nor wardstore, and both may import it. A provider
// that still runs in the ward hands its checks in as functions, so nothing
// here starts a container.
//
// Two facts about the Claude CLI shape model discovery. It answers a
// stream-json initialize control_request with its models without running a
// turn, though it still contacts the provider on startup. Its stream's
// system/init record carries no model list.
//
//   - enrollment_store.go records an enrollment: its identity, its first
//     generation's binding, and the mutation lease, in one transaction. Codex
//     enrollment shares the identity and bootstrap checks.
//   - claude_enrollment.go enrolls a setup token: it takes the lease, probes the
//     token, writes the host store, and appends the generation, in that order.
//     A refused or unconfirmed token writes nothing. An append that fails leaves
//     its host entry, which a rerun replaces.
//   - claude_probe.go judges the probe's answer and keeps a refusal that carries
//     the token out of the error.
//   - claude_model_discovery.go decodes the models the CLI lists and withholds a
//     report that carries the token.
//   - codex_model_discovery.go the Codex CLI's model/list session: the requests
//     a probe sends, and the decoder that withholds a report carrying a secret.
//   - codex_read_hold.go holds a Codex enrollment's current generation against
//     renewal while a host CLI reads with its access token. The usage reader
//     also requires the store to match the enrollment's recorded digest, which a
//     lease-held refresh leaves behind; model discovery requires the account.
//   - credential_read.go reads an enrollment's current token under a read hold
//     and returns it only when its digest matches the generation's record.
//   - integrity_probe.go checks every enrolled store against its record.
//   - codex_store_integrity.go observes one Codex store file for that check.
//   - claude_usage_collector.go serves the usage that writer turns report. It
//     holds captures in memory and makes no request.
package credential
