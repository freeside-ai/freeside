// Package specify owns the unit-local contract between the specifier and
// the daemon. It deliberately stays outside domain: these bytes are one
// workflow's stage output, not shared persisted vocabulary.
//
// A FetchRequest's URL stays untrusted until Fetcher applies the security
// policy, and an Addressal is agent-authored presentation, never proof that
// the human comment was met.
//
// OutputJSONSchema steers the model and decides nothing: DecodeOutput still
// gates every byte, and the one-form rule, sizes, and identifier checks live
// only in Validate. It uses only type, properties, required, items, and
// additionalProperties, which every schema validator enforces alike. The
// launch command inlines it and recovery rebuilds that command byte for byte,
// so a change to it needs a new stage.PromptDelivery member.
//
// DecodeOutput tolerates three model presentation defects that would
// otherwise cost a full specification execution: one Markdown fence around
// the whole object, surrounding whitespace on prose fields, and a backslash
// before a backtick inside a JSON string. Trimming happens at the decode
// boundary, so every stored specification, reply, and addressal is the
// trimmed text and its digest is stable. Identifiers (fetch URLs, comment
// IDs) stay strict: a repair never gives an identifier authority as a
// different URL or comment ID. A body of headings alone is refused because it
// is the placeholder a specifier sends after its real answer was refused;
// that is not a quality check, and one line of any content passes.
//
// MaxTranscriptRecordBytes leaves room for a schema-constrained result
// record, which carries the output twice: as structured_output and escaped in
// result. Assistant records and the StageResult summary are not output
// channels.
package specify
