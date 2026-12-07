// Package publicationtext screens publication prose before inference audit
// storage and again when the engine reconstructs an authored artifact.
//
// GitHub renders the lines inside a fenced code block as code: it autolinks
// nothing there, and a close keyword inside a fence closes nothing. This
// package holds the one fence definition both the authored-prose renderer and
// the publisher use.
//
// Every screen is a pure function of the text and the ruleset version, and a
// refusal names the failing check, never the text or a nested error. The
// Markdown screen approximates GitHub's visible text by applying every
// character-dropping reduction the renderer performs (links and images to
// their text, backslash escapes, code spans to their rendered content, and
// the * emphasis delimiter) inside a fixpoint that also HTML-unescapes, so a
// token split only by one of them cannot pass the raw scan and reappear once
// GitHub renders it. It strips every *, which is never a secret character and
// so can only join fragments, but never _, which is a secret character
// (ghp_...) and which GitHub treats as emphasis only at word boundaries. A
// link the link patterns miss stays inert: its URL is code-wrapped and its
// brackets escaped.
//
// SourceReferenceHeading is reserved and never rendered: an author section
// with that heading would sit directly under the unheaded publisher lead and
// read as the publisher's close reference.
//
// Ruleset github-issue/1 protects webhook bots that read the raw issue body,
// where inert rendering protects nothing. On top of the shared screens, it
// also refuses:
//
//   - every @name token (over-approximating email addresses as well),
//   - every line opening with a / command (over-approximating absolute paths
//     at a line start), and
//   - U+2028 and U+2029, which some raw readers treat as line terminators
//     while this screen's line splitting does not.
package publicationtext
