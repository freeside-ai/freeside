// Package contentaddr owns the repo's canonical content-address form: exactly
// "sha256:" followed by 64 lowercase hex digits. It is a neutral leaf,
// depending only on the standard library, so every lane that gates a
// filesystem path, a credential field, or an untrusted returned object on that
// form shares one decision instead of maintaining its own copy.
//
// The accepted set is deliberately narrow: no case folding, no whitespace
// tolerance, no alternate algorithms, and the empty string is rejected. Each
// caller keeps its own named type, sentinel error, error context, and any
// package-specific policy around the call; this package only parses, checks,
// and builds the form.
package contentaddr
