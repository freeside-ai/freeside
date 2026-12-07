// Package specify owns the unit-local contract between the specifier and the
// daemon. It stays outside domain because these bytes are one workflow's stage
// output, not shared persisted vocabulary.
//
// A FetchRequest URL stays untrusted until Fetcher applies the security
// policy. An Addressal is agent-authored presentation, never proof that a
// human comment was met.
//
// OutputJSONSchema steers the model and decides nothing: DecodeOutput still
// gates every byte, and Validate alone enforces the one-form rule, size
// bounds, and identifier checks. The schema uses only type, properties,
// required, items, and additionalProperties so every validator enforces it
// alike. Because the launch command inlines the schema and recovery rebuilds
// that command byte for byte, changing OutputJSONSchema requires a new
// stage.PromptDelivery member.
//
// DecodeOutput repairs three presentation quirks that would otherwise force a
// full specification rerun: one Markdown fence around the whole object,
// surrounding whitespace on prose fields, and a backslash before a backtick
// inside a JSON string. Trimming at the decode boundary keeps stored
// specifications, replies, addressals, and their digests stable. Identifiers
// (fetch URLs and comment IDs) stay strict so a repair never rewrites one
// target into another. A headings-only body is rejected because specifiers
// emit it as a placeholder after their real answer is refused; this is not a
// quality check, and any single line of content passes.
//
// MaxTranscriptRecordBytes leaves room for a schema-constrained result record,
// which carries the output twice (in structured_output and escaped in result).
// Assistant records and the StageResult summary are not output channels.
package specify
