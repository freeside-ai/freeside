// Package strictjson centralizes the daemon's single-value JSON decoding
// contract. It accepts exactly one JSON value, optionally rejects invalid
// UTF-8 before the decoder can replace it with U+FFFD, optionally rejects
// unknown object members, and enforces the caller's explicit byte limit.
// Under RejectInvalidUTF8 the decoder also refuses an escaped lone surrogate,
// which the byte check cannot see; that error is a jsontext.SyntacticError,
// not ErrInvalidUTF8.
//
// Decoding rejects duplicate object member names, including names that
// differ only in case but match one struct field. It runs on
// encoding/json/v2 with v1's options for name matching, merging, and
// encodings, and v2's error reporting, which stops at the first error and
// may leave the destination partly written. Boundaries that require
// canonical bytes keep that stronger gate around this package. The package
// is a standard-library-only leaf so every daemon lane can share the same
// delimiting decision without importing another lane's policy.
//
// Decision record: devlog/2026-11-08-1212-json-v2-strict-decoding.md.
package strictjson
