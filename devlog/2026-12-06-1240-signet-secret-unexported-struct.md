# Enforce `Reveal()` as the Only Accessor on `signet.Secret`

## Bottom Line

Chose to change `signet.Secret` (`daemon/internal/signet/secret.go`) from
`type Secret string` to `type Secret struct { value string }` with an
explicit `NewSecret(value string) Secret` constructor over dropping the
accessor claim (#4118). Making `Secret` an unexported-field struct lets Go's
type system refuse `string(s)` and `[]byte(s)` conversions at compile time,
so external callers must call `Reveal()` to read the credential while
keeping every redaction method (`String`, `GoString`, `Format`, and
`MarshalText`) intact on value receivers.

## Why the Representation Changed

The Tier A comment audit (#4073,
`devlog/2026-12-05-1430-approvals-client-authority-comment-audit.md`) found
that `daemon/internal/signet/secret.go` claimed `Reveal()` was the only
accessor and that any leak required a visible `Reveal()` call. Because
`Secret` was declared as `type Secret string`, any caller could bypass
`Reveal()` with `string(s)` or `[]byte(s)`. The comment drain (#4076)
removed the comments, and #4118 closes the underlying defect.

Switching `Secret` to `struct { value string }` with `NewSecret`:

- Enforces at compile time that callers outside `daemon/internal/signet`
  cannot convert `Secret` to `string` or `[]byte` or read `value` directly.
- Preserves value-receiver `String`, `GoString`, `Format`, and `MarshalText`
  redaction to `[REDACTED]`, including pointer formatting (`&s`), wrapped
  structs with exported `Secret` fields (`%+v` and `%#v`, such as
  `NtfyConfig.Token`), direct and wrapped `json.Marshal`, and `slog` text
  and JSON handlers.
- Preserves zero-value semantics (`(signet.Secret{}).Reveal() == ""`) and
  `(*Secret).UnmarshalText([]byte) error` copying input bytes into a new
  `string` so later slice mutations cannot alter the stored credential.
- Requires no production caller changes because `NtfyConfig.Token` already
  reads through `Reveal()` and no caller outside `daemon/internal/signet`
  constructs `signet.Secret`.

## Rejected Options

- **Drop the accessor guarantee and keep `type Secret string`.** Rejected
  because a defined string type lets any package extract the credential via
  `string(s)` or `[]byte(s)` without a grep-visible `Reveal()` call,
  weakening auditability on a Tier A client-authority credential surface.
- **Add `json.Unmarshaler` alongside `encoding.TextUnmarshaler`.** Rejected
  as unnecessary and explicitly out of scope for #4118. Empirical testing
  confirmed `encoding/json` routes `Secret` through `TextUnmarshaler` before
  struct decoding and rejects non-string JSON tokens identically to
  `type Secret string`.
- **Change `publish.Secret` or `inference.Secret` in the same unit.**
  Rejected as out of scope; both live in separate packages and stay
  unchanged under #4118's contract.

## Refute-First Check

Compared the prior `type Secret string` (from `895d498d`) against the new
`type Secret struct { value string }` across empty, ASCII, whitespace,
format-verb, quoted, UTF-8, NUL-byte, and 4 KiB inputs, nil pointers, and
JSON tokens (`"hello"`, `""`, `null`, `{}`, `{"value":"leak"}`, `[]`, `123`,
and `true`), plus verified test assertions in
`daemon/internal/signet/secret_test.go`:

- **Direct conversion or exported field escape:** Disproved by check.
  `TestSecretExposesValueOnlyThroughReveal` verifies `reflect.Struct`, zero
  exported fields, `!ConvertibleTo(string)`, `!ConvertibleTo([]byte)`, and
  the exact exported method sets on `Secret` and `*Secret`.
- **Struct `%#v`, `%+v`, pointer, JSON, or `slog` redaction leak:**
  Disproved by check. Zero rendering or nil-pointer diffs against the prior
  implementation; `TestSecretRendersRedactedEverywhere` pins all eight `fmt`
  verbs on `Secret`, `*Secret`, and a wrapping struct, direct and wrapped
  `json.Marshal`, `MarshalText`, and `slog` text and JSON handlers.
- **Struct `json.Unmarshal` silently accepting `{}` or `{"value":"leak"}`:**
  Disproved by check. Because `*Secret` implements
  `encoding.TextUnmarshaler`, `encoding/json` rejects objects, arrays,
  numbers, and booleans with a type error (`JSON value must be string type`),
  matching the prior `type Secret string` behavior identically.
- **`UnmarshalText` retaining a reference to mutable caller bytes:**
  Disproved by check. `Secret{value: string(b)}` copies the byte slice,
  pinned by `TestSecretDecodesAndReveals`.
- **In-process `reflect` or `unsafe` field reads:** Allowed by Go's runtime
  model; no Go type prevents `unsafe` or `reflect.Value.Field(0).String()`
  reads within the same process, and the guarantee is compile-time
  enforcement against ordinary conversions and field access.

## Fresh-Context Review

An independent fresh-context review (Codex `gpt-6.2-sol`) found no blocking
defects and raised three non-blocking edge cases:

- **Formatting structs with unexported fields holding a `Secret` (such as
  `ntfyChannel.cfg`):** Confirmed as a Go `fmt` limit (`fmt` skips
  `Format`/`GoString`/`String` on unexported struct fields because they
  cannot be interfaced). Unchanged from `type Secret string`, with no
  caller formatting `ntfyChannel`; this note now scopes the wrapped-struct
  redaction claim to exported fields.
- **Zero-value `json:",omitempty"` behavior:** Confirmed that `encoding/json`
  omitted `""` under `type Secret string` whereas a struct emits
  `"[REDACTED]"` under `omitempty`. Declined to add JSON omission hooks
  because no caller tags a `Secret` field with `omitempty` and wire-format
  changes are out of scope for #4118.
- **JSON map-key collisions on `map[Secret]T`:** Pre-existing behavior of
  `MarshalText` returning `[REDACTED]`, with no caller using `Secret` as a
  map key; declined.

Revisit when `signet.Secret` is decoded from untrusted non-string payloads
needing custom JSON error shaping, when any caller adds `omitempty` JSON
marshaling on a `Secret` field, or if `publish.Secret` and
`inference.Secret` are unified onto a shared secret type.
