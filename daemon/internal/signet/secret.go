package signet

import (
	"fmt"
	"io"
)

const redactedSecret = "[REDACTED]"

type Secret struct {
	value string
}

func NewSecret(value string) Secret {
	return Secret{value: value}
}

func (s Secret) Reveal() string { return s.value }

func (Secret) String() string { return redactedSecret }

func (Secret) GoString() string { return redactedSecret }

func (Secret) Format(f fmt.State, _ rune) {
	io.WriteString(f, redactedSecret) //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (Secret) MarshalText() ([]byte, error) { return []byte(redactedSecret), nil }

func (s *Secret) UnmarshalText(b []byte) error {
	*s = Secret{value: string(b)}
	return nil
}
