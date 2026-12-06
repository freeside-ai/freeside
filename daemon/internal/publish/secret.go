package publish

import (
	"fmt"
	"io"
)

const redacted = "[REDACTED]"

type Secret string

func (s Secret) Reveal() string { return string(s) }

func (Secret) String() string { return redacted }

func (Secret) GoString() string { return redacted }

func (Secret) Format(f fmt.State, _ rune) {
	io.WriteString(f, redacted) //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

func (s *Secret) UnmarshalText(b []byte) error {
	*s = Secret(b)
	return nil
}
