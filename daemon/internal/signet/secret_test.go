package signet_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

const secretValue = "tk_SECRETSECRETSECRETSECRET"

func TestSecretExposesValueOnlyThroughReveal(t *testing.T) {
	t.Parallel()
	var zero signet.Secret
	typ := reflect.TypeOf(zero)
	ptrTyp := reflect.TypeOf(&zero)

	if typ.Kind() != reflect.Struct {
		t.Errorf("Secret kind = %v, want %v", typ.Kind(), reflect.Struct)
	}
	if typ.ConvertibleTo(reflect.TypeOf("")) {
		t.Errorf("Secret is convertible to string, want conversion forbidden")
	}
	if typ.ConvertibleTo(reflect.TypeOf([]byte(nil))) {
		t.Errorf("Secret is convertible to []byte, want conversion forbidden")
	}
	if typ.Kind() == reflect.Struct {
		for i := range typ.NumField() {
			if f := typ.Field(i); f.IsExported() {
				t.Errorf("Secret exports field %q, want zero exported fields", f.Name)
			}
		}
	}

	methodNames := func(rt reflect.Type) []string {
		names := make([]string, 0, rt.NumMethod())
		for i := range rt.NumMethod() {
			names = append(names, rt.Method(i).Name)
		}
		return names
	}
	wantValueMethods := []string{"Format", "GoString", "MarshalText", "Reveal", "String"}
	if got := methodNames(typ); !slices.Equal(got, wantValueMethods) {
		t.Errorf("Secret methods = %v, want %v", got, wantValueMethods)
	}
	wantPtrMethods := []string{"Format", "GoString", "MarshalText", "Reveal", "String", "UnmarshalText"}
	if got := methodNames(ptrTyp); !slices.Equal(got, wantPtrMethods) {
		t.Errorf("*Secret methods = %v, want %v", got, wantPtrMethods)
	}
}

func TestSecretRendersRedactedEverywhere(t *testing.T) {
	t.Parallel()
	s := signet.NewSecret(secretValue)
	wrapped := struct {
		Token signet.Secret `json:"token"`
	}{Token: s}

	targets := []struct {
		name  string
		value any
	}{
		{name: "value", value: s},
		{name: "pointer", value: &s},
		{name: "wrapped", value: wrapped},
	}
	for _, target := range targets {
		for _, verb := range []string{"%s", "%q", "%v", "%+v", "%#v", "%x", "%X", "%d"} {
			got := fmt.Sprintf(verb, target.value)
			if strings.Contains(got, secretValue) {
				t.Errorf("fmt.Sprintf(%q, %s) leaked the value: %s", verb, target.name, got)
			}
			if !strings.Contains(got, "[REDACTED]") {
				t.Errorf("fmt.Sprintf(%q, %s) = %q, want it to contain [REDACTED]", verb, target.name, got)
			}
		}
	}

	if got := s.String(); got != "[REDACTED]" {
		t.Errorf("String() = %q, want [REDACTED]", got)
	}
	if got := s.GoString(); got != "[REDACTED]" {
		t.Errorf("GoString() = %q, want [REDACTED]", got)
	}

	directJSON, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("json.Marshal(s): %v", err)
	}
	if strings.Contains(string(directJSON), secretValue) {
		t.Errorf("json.Marshal(s) leaked the value: %s", directJSON)
	}
	if want := `"[REDACTED]"`; string(directJSON) != want {
		t.Errorf("json.Marshal(s) = %s, want %s", directJSON, want)
	}

	wrappedJSON, err := json.Marshal(wrapped)
	if err != nil {
		t.Fatalf("json.Marshal(wrapped): %v", err)
	}
	if strings.Contains(string(wrappedJSON), secretValue) {
		t.Errorf("json.Marshal(wrapped) leaked the value: %s", wrappedJSON)
	}
	if want := `{"token":"[REDACTED]"}`; string(wrappedJSON) != want {
		t.Errorf("json.Marshal(wrapped) = %s, want %s", wrappedJSON, want)
	}

	txt, err := s.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText: %v", err)
	}
	if string(txt) != "[REDACTED]" {
		t.Errorf("MarshalText = %q, want [REDACTED]", txt)
	}

	logHandlers := []struct {
		name string
		new  func(*bytes.Buffer) slog.Handler
	}{
		{name: "text", new: func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) }},
		{name: "json", new: func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) }},
	}
	for _, h := range logHandlers {
		var buf bytes.Buffer
		logger := slog.New(h.new(&buf))
		logger.Info("check",
			slog.Any("token", s),
			slog.Any("token_ptr", &s),
			slog.Any("cfg", wrapped),
		)
		got := buf.String()
		if strings.Contains(got, secretValue) {
			t.Errorf("slog %s handler leaked the value: %s", h.name, got)
		}
		if count := strings.Count(got, "[REDACTED]"); count != 3 {
			t.Errorf("slog %s handler = %q, want 3 [REDACTED] occurrences, got %d", h.name, got, count)
		}
	}
}

func TestSecretDecodesAndReveals(t *testing.T) {
	t.Parallel()
	if got := signet.NewSecret(secretValue).Reveal(); got != secretValue {
		t.Errorf("NewSecret.Reveal() = %q, want %q", got, secretValue)
	}
	if got := (signet.Secret{}).Reveal(); got != "" {
		t.Errorf("zero Secret.Reveal() = %q, want empty string", got)
	}

	var got struct {
		Token signet.Secret `json:"token"`
	}
	if err := json.Unmarshal([]byte(`{"token":"`+secretValue+`"}`), &got); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if got.Token.Reveal() != secretValue {
		t.Errorf("Reveal() = %q, want the decoded value", got.Token.Reveal())
	}

	buf := []byte(secretValue)
	var unmarshaled signet.Secret
	if err := unmarshaled.UnmarshalText(buf); err != nil {
		t.Fatalf("UnmarshalText: %v", err)
	}
	for i := range buf {
		buf[i] = 'X'
	}
	if got := unmarshaled.Reveal(); got != secretValue {
		t.Errorf("UnmarshalText Reveal() after mutating input = %q, want %q", got, secretValue)
	}
}
