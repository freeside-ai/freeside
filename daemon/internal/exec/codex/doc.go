// Package codex builds the cordoned Codex review launch's arguments and
// judges the proof run that decides which launch capabilities its adapter
// conformance row covers.
//
// The launch keeps the warded review's flags with Codex's own sandbox off
// (-s danger-full-access): Codex's read-only sandbox is a Seatbelt profile,
// and a second profile under the cordon's fails with sandbox_apply, so the
// cordon is the launch's only confinement. The prompt arrives on stdin (the
// cordon appends "-"), and the daemon reads the final agent message from the
// --json stream on stdout, so the launch writes no result file.
//
// Facts about the Codex CLI measured on 0.172.0 that no test here can check:
// --json prints one JSON object per line (thread.started, turn.started,
// item.completed carrying agent_message text or command_execution output,
// turn.completed with usage, and turn.failed with a top-level error); the
// final agent_message holds the whole --output-schema answer; the stream
// names no MCP server and no project doc; and project_doc_max_bytes=0 keeps
// a checkout's AGENTS.md out of the context while CODEX_HOME's AGENTS.md is
// still delivered.
//
// The judge grants context_severance only from the stream, never from the
// arguments: one thread and one turn, and a decoy AGENTS.md committed to the
// proof checkout whose token appears nowhere in the stream while the
// delivered instruction token does.
//
// ModelLister reads the model list through the same isolated home, sandbox,
// and relay the usage reader uses. Facts measured on 0.177.4: with
// openai_base_url pointed at the relay, the app-server asks for the list once
// with GET <base>/models?client_version=<version>, works when its other
// ChatGPT requests are refused, and exits when stdin closes; with only
// chatgpt_base_url set it goes to chatgpt.com directly. When that request
// fails it answers model/list from its built-in list without an error, so the
// relay refuses the session unless the provider answered 200.
//
// Each usage read and model list stages its access snapshot in its own
// directory under ScratchParent and holds an flock on that directory until the
// directory is gone. The kernel drops the lock when the daemon dies, and the
// CLI never inherits it, so an unlocked directory has no live read.
// RecoverUsageSnapshots removes those directories at the daemon's start.
package codex
