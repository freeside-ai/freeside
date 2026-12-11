package runnerio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const claudeEnrollmentTestToken = "sk-ant-" + "oat01-fixture-token-value-0123456789abcdef"

func assertNoSetupToken(t *testing.T, text string) {
	t.Helper()
	for _, needle := range []string{
		claudeEnrollmentTestToken,
		fmt.Sprintf("%x", claudeEnrollmentTestToken),
		claudeEnrollmentTestToken[len(claudeEnrollmentTestToken)-16:],
	} {
		if strings.Contains(text, needle) {
			t.Fatalf("setup token leaked into %q", text)
		}
	}
	if bytes.Contains([]byte(text), []byte("fixture-token")) {
		t.Fatalf("setup token leaked into %q", text)
	}
}

func TestSetupTokenNeverRendersItsValue(t *testing.T) {
	t.Parallel()
	token, err := NewSetupToken([]byte(claudeEnrollmentTestToken))
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
		rendered := fmt.Sprintf(verb, token)
		if rendered != setupTokenPlaceholder {
			t.Fatalf("%s rendered %q", verb, rendered)
		}
	}
	wrapped := fmt.Sprintf("%+v", struct{ Token SetupToken }{token})
	assertNoSetupToken(t, wrapped)
	encoded, err := json.Marshal(struct{ Token SetupToken }{token})
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"Token":"[setup token]"}` {
		t.Fatalf("json = %s", encoded)
	}
}

func TestNewSetupTokenRefusesMalformedInputWithoutEchoingIt(t *testing.T) {
	t.Parallel()
	long := "sk-ant-oat01-" + strings.Repeat("a", MaxSetupTokenBytes)
	cases := map[string]string{
		"empty":       "",
		"short":       "sk-ant-oat01-short",
		"long":        long,
		"api key":     "sk-ant-api03-" + strings.Repeat("b", 40),
		"inner space": "sk-ant-oat01-" + strings.Repeat("c", 20) + " " + strings.Repeat("c", 20),
		"newline":     "sk-ant-oat01-" + strings.Repeat("d", 40) + "\n",
		"non-ascii":   "sk-ant-oat01-" + strings.Repeat("e", 40) + "é",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := NewSetupToken([]byte(input))
			if err == nil {
				t.Fatal("malformed token accepted")
			}
			if input != "" && strings.Contains(err.Error(), input) {
				t.Fatalf("error echoes the input: %v", err)
			}
		})
	}
}

func TestSetupTokenRevealsACopyAndTheZeroTokenNothing(t *testing.T) {
	t.Parallel()
	token, err := NewSetupToken([]byte(claudeEnrollmentTestToken))
	if err != nil {
		t.Fatal(err)
	}
	revealed := token.Reveal()
	revealed[0] = 'X'
	if got := string(token.Reveal()); got != claudeEnrollmentTestToken {
		t.Fatalf("token after its revealed bytes changed = %q, want it unchanged", got)
	}
	if zero := (SetupToken{}).Reveal(); len(zero) != 0 {
		t.Fatalf("zero token revealed %q, want nothing", zero)
	}
}
