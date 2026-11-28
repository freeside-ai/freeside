# Steer a Running Writer From the Clients (#3633)

Work unit: #3633. Scope: `app/` and this note. Tier B: an operator
command through the paired-device check, and a display of the operator's
own input.

## Decisions

- **No device-side ledger for a sent message.** `move_parked_task` and
  `set_routing_policy` save their command on the device before sending,
  so a relaunch can find and settle one whose answer was lost. Chose to
  keep an unanswered `send_writer_message` in memory only, for an
  explicit Retry that resends it unchanged, because the daemon's record
  already does that job: it is idempotent by `command_id`, and the
  transcript read returns every message in `operator_messages`, so a
  message sent before a crash shows again, with its state, when the
  sheet next opens. A message is also only worth resending while the run
  runs, which a saved command can't know after a relaunch. Once the read
  returns an unanswered send's record, the send is settled as its answer
  would have settled it, so a field edited afterwards can't send the
  writer a second copy; an edit before that makes it a new message.
- **Messages show after the agent's records, not among them.** The live
  stream carries no times, so nothing places a message at its point in
  the conversation. Chose a fixed place after the records (and after the
  ending on a finished or failed sheet) over interleaving by a guessed
  position. They also show under the waiting or withheld notice, since a
  cordoned writer serves no live records until #3709, and a withheld
  transcript withholds no messages.
- **The composer is offered only where the daemon takes a message.** The
  client mirrors `requireCordonedWriter` and `recordedWriter`: an
  invocation the run timeline observes live and running, an attempt of an
  implementation stage, and an execution admission naming
  `cordoned_host_process`. A refusal the client can't foresee, such as
  `not_streamed` from a run on the host launcher (#3702), still shows as
  any other refusal.

Revisit when the API adds a time to the live records or to a message,
which would let messages sit among the records, or when the daemon's
cordoned-writer rule changes.
