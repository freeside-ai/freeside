package runnerio

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

const (
	MinSetupTokenBytes = 32
	MaxSetupTokenBytes = 4096
	SetupTokenPrefix   = "sk-ant-oat" //nolint:gosec // G101: a public token-format prefix, not a credential
)

type SetupToken struct{ value []byte }

func (t SetupToken) Reveal() []byte { return bytes.Clone(t.value) }

func NewSetupToken(value []byte) (SetupToken, error) {
	if len(value) < MinSetupTokenBytes || len(value) > MaxSetupTokenBytes {
		return SetupToken{}, fmt.Errorf("setup token must be %d to %d bytes",
			MinSetupTokenBytes, MaxSetupTokenBytes)
	}
	for _, c := range value {
		if c < 0x21 || c > 0x7e {
			return SetupToken{}, errors.New("setup token must be one line of printable ASCII")
		}
	}
	if !bytes.HasPrefix(value, []byte(SetupTokenPrefix)) {
		return SetupToken{}, errors.New("input is not a Claude setup token (claude setup-token prints one)")
	}
	return SetupToken{value: bytes.Clone(value)}, nil
}

const setupTokenPlaceholder = "[setup token]"

func (SetupToken) String() string   { return setupTokenPlaceholder }
func (SetupToken) GoString() string { return setupTokenPlaceholder }

func (SetupToken) Format(f fmt.State, _ rune) {
	io.WriteString(f, setupTokenPlaceholder) //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (SetupToken) MarshalText() ([]byte, error) { return []byte(setupTokenPlaceholder), nil }
