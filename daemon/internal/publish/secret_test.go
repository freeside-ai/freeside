package publish_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

const secretValue = "ghs_" + "SECRETSECRETSECRETSECRET"

func TestSecretRendersRedactedEverywhere(t *testing.T) {
	t.Parallel()
	s := publish.Secret(secretValue)

	for _, verb := range []string{"%s", "%q", "%v", "%+v", "%#v", "%x", "%X", "%d"} {
		got := fmt.Sprintf(verb, s)
		if strings.Contains(got, secretValue) {
			t.Errorf("fmt.Sprintf(%q) leaked the value: %s", verb, got)
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Errorf("fmt.Sprintf(%q) = %q, want it to contain [REDACTED]", verb, got)
		}
	}

	if got := s.String(); got != "[REDACTED]" {
		t.Errorf("String() = %q, want [REDACTED]", got)
	}
	if got := s.GoString(); got != "[REDACTED]" {
		t.Errorf("GoString() = %q, want [REDACTED]", got)
	}

	j, err := json.Marshal(struct {
		Token publish.Secret `json:"token"`
	}{Token: s})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(j), secretValue) {
		t.Errorf("json.Marshal leaked the value: %s", j)
	}
	if want := `{"token":"[REDACTED]"}`; string(j) != want {
		t.Errorf("json.Marshal = %s, want %s", j, want)
	}

	txt, err := s.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText: %v", err)
	}
	if string(txt) != "[REDACTED]" {
		t.Errorf("MarshalText = %q, want [REDACTED]", txt)
	}
}

func TestSecretDecodesAndReveals(t *testing.T) {
	t.Parallel()
	var got struct {
		Token publish.Secret `json:"token"`
	}
	if err := json.Unmarshal([]byte(`{"token":"`+secretValue+`"}`), &got); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if got.Token.Reveal() != secretValue {
		t.Errorf("Reveal() = %q, want the decoded value", got.Token.Reveal())
	}
}
