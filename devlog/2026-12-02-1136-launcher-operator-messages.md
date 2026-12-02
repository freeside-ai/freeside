# Carry an Operator's Message Over the Host Launcher's Protocol

#3702 closes the gap that
`devlog/2026-11-26-1700-steer-cordoned-writer.md` (its "Host launcher"
paragraph) left open: `cordonhost.Client.SendMessage` refused every message
as `not_streamed` without dialing. It now carries the message to the
launcher's backend. This is Tier A work by path (`internal/cordonhost/`).

## Decisions

- **Chose a message frame of its own, with five refusal codes, over
  crossing a refusal as a generic error.** A message's refusal decides
  whether the daemon settles the message or offers it again, so each of
  the backend's sentinels (`ErrRunEnded`, `ErrInputClosed`,
  `ErrNotStreamed`, `ErrNotTaken`, `ErrNotStarted`) crosses as its own code
  and comes back wrapping the same sentinel, as `ErrNoRun` already did. A
  refusal that crossed as `internal` would leave a refused message recorded
  and offered at every start.
- **Chose to check the message's shape on the client, before dialing, over
  letting the backend refuse it.** The run ID, ordinal, command ID (against
  the daemon's own bound), and text (empty, oversized, or not valid UTF-8)
  are refused with plain errors that wrap no sentinel. The UTF-8 check is
  the one that matters: `json.Marshal` replaces each bad byte with U+FFFD,
  so the launcher would deliver words the operator didn't write. The
  launcher checks the command-ID bound again, since the backend checks only
  that one is present.
- **Chose to treat a dropped connection as delivery unknown, never a
  refusal.** The client's error then wraps none of the five sentinels, so
  the daemon keeps the message and offers it again. The launcher cancels
  the backend's context when its client leaves, which leaves a waiting
  message waiting, as it does for a local caller; the next offer of the
  same ordinal settles from the run's files without writing it twice.
- **Chose the cordoned backend as the message's route for every class.**
  Every class a launcher serves shares one runs root, and the inbox is per
  run, so the message goes where `Started` and `RequestCancellation` go.

## Refute-First Findings

- **Text reaches a log or an error.** Disproved by a trace: the backend's
  `SendMessage` errors name the run, ordinal, or a file, never the text;
  the launcher logs only a request's kind; `strictjson`'s errors name no
  string value. `TestServedMessageReachesTheBackend` checks the launcher's
  log and the client's refusal hold no text.
- **A sentinel crosses as another.** Disproved: the backend returns each of
  the five alone (`internal/cordon/inbox.go`), none wraps a sentinel
  `encodeError` checks first, and `TestRefusalsCrossAsTheBackendsErrors`
  shows each crosses as itself and no other.
- **The longest message overflows a frame.** Disproved: an 8 KiB text of
  JSON's six-byte escapes is about 48 KiB against a 12 MiB frame bound;
  `TestAMessageAtItsBoundsFitsAFrame` crosses one intact.

Revisit when a launcher serves classes that don't share one runs root, or
when the backend's message refusals change.
