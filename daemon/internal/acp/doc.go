// Package acp is Freeside's client for an Agent Client Protocol session with
// the Antigravity CLI (`agy acp`), which a cordoned launch relays
// (internal/cordon, antigravity_acp.go). The agent is untrusted: every frame
// it sends is checked before it changes anything, and nothing it sends can
// make a turn read as completed when it wasn't.
//
// # Wire
//
// Frames are newline-delimited JSON-RPC 2.0, at most MaxFrameBytes each, so a
// transcript record stays within MaxRecordBytes, the live view's record limit.
// The relay encodes without HTML escaping, so a prompt of MaxPromptBytes (the
// most Sendable accepts) can't grow past that limit either. A frame that is
// too long, not one JSON value, repeats a member name, lacks "jsonrpc": "2.0",
// carries an id that is neither an integer nor a short string, or answers an
// id the relay never sent fails the relay. Its text never reaches an error.
// One goroutine reads; writes are serialized, and each is recorded before it
// is sent. The transcript holds one JSON line per frame, {"dir": "in"|"out",
// "msg": <frame>}, in the order the relay saw or sent them, and an answer to a
// permission request also carries "policy", the decision's fixed reason. A
// transcript write that fails fails the relay.
//
// # Session
//
// Start sends initialize (protocol version 1, no file system or terminal
// capability), session/new with the workspace and no MCP servers, and
// session/set_model with the chosen model, before any prompt. Error -32000 on
// session/new is ErrSignedOut, any other is ErrSession, and any error on
// set_model is ErrModel; each fails the relay, so no prompt follows. The
// agent's own requests for file system or terminal methods get "method not
// found".
//
// # Permission
//
// Each session/request_permission is answered once, with the offered
// allow_once or reject_once option, never a standing one, as the session's
// Policy decides. ReadOnlyPolicy allows a call only when its kind is "read",
// its name is "read_file", it carries no diff or terminal content, every path
// it names (in locations and in the string fields of rawInput and args whose
// names say path, file, or dir) is the same file inside the workspace, every
// other field of rawInput and args holds a number, boolean, or null, its title
// is empty, its name, or its name with that path in parentheses, and every
// component of that path, looked up through an os.Root on the workspace, is a
// real directory or, last, a regular file. A path that starts with "~" or
// holds "$" is rejected, since the agent might expand it to another file.
//
// EditPolicy, a writer's, allows those reads and one kind of edit: kind "edit",
// name "write_file", exactly one diff and no other content, the whole new text
// in "content", and the path rules above, the diff's path included, except that
// the file and its last directories may not exist yet. Replacing the diff's old
// text once in the file on disk must give exactly that new text, and the
// caller's own refusal (the cordon's, for configuration and protected paths)
// must pass. Everything the agent may do to a file is one of these edits, so a
// delete, a move, and a command are rejected.
//
// Everything else is rejected. A request that doesn't decode, names no plain
// tool call id, or offers no single once-only option of the kind wanted is
// answered "cancelled"; one that names another session also fails the relay. A
// tool call id asked about before is rejected, so no answer is replayed. The
// real agent's tool names and title format beyond read_file and write_file
// were not measured, so other reads and edits are refused.
//
// # Turns
//
// Each Prompt is one turn, answered by the response to its own request id, so
// a late reply is never credited to another turn. A prompt sent while a turn
// runs marks the earlier turn superseded at once, or failed when a call that
// broke the rules below was already seen in it; its reply, usage included,
// is recorded and otherwise ignored. A rejected or cancelled permission marks
// the turn then running refused, and so does one that arrives while a
// superseded turn's reply is outstanding, since it can't be attributed
// safely. A turn ends:
//
//   - completed: stopReason end_turn and nothing refused.
//   - refused: something was refused, or stopReason refusal; a cancellation
//     nobody asked for after a refusal is still refused.
//   - cancelled: stopReason cancelled after Cancel sent session/cancel.
//   - failed: an error reply, another stop reason, a cancellation nobody
//     asked for, a refused call later reported completed, or a call reported
//     completed that the Policy, judging the asked call merged with its later
//     updates, would not accept, unless nobody was asked about it and every
//     update named it a search or think call. A completed edit is accepted
//     only when the relay allowed that call and it still names the approved
//     file and text. A call reported completed outside any turn fails the
//     relay. A prompt the relay won't send is recorded as a failed turn of its
//     own and leaves the running turn running. Error -32000 on a prompt has a
//     detail of its own, and Result.SignedOut reads it as it reads
//     ErrSignedOut.
//   - lost: the agent's output ended first; failed instead when the relay
//     failed first.
//
// A Result with a Failure vouches for none of its turns: the relay can fail
// after a turn reads completed, for a call reported outside any turn.
//
// A turn records its stop reason only when it is one the protocol defines;
// any other is recorded as "other", so the agent can't write free text into
// the result. Slash commands (text whose first non-space character is "/")
// are never sent, since the agent hands them to the model.
//
// # A Carried Result
//
// result.go judges a Result that crossed a file or a host boundary. Validate
// takes turns in order, at most MaxTurns of them, with known outcomes, stop
// reasons, and details, and no negative usage. A completed turn must have ended
// with end_turn, and a superseded one carries no stop reason, detail, or usage,
// as a relay writes them. Succeeded is
// the one rule for a whole conversation that did its work: no Failure, a
// completed last turn, and before it only completed or superseded turns.
//
// TranscriptUsage (transcript.go) reads the usage each prompt's own answer
// reported from a kept transcript, once per prompt, under the prompt's ordinal.
// A line that isn't a record, or an answer to a prompt with no usable result,
// refuses the whole transcript.
package acp
