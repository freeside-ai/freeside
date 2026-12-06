package domain_test

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestDecodeRequiredCheckFailureRefusesACanonicalRecordNamingACredential(t *testing.T) {
	t.Parallel()
	leaking := requiredCheckFailure()
	leaking.Jobs[0].Name = "ghp_" + strings.Repeat("a", 36)
	body, err := json.Marshal(leaking)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := domain.DecodeRequiredCheckFailure(body); err == nil {
		t.Fatal("a stored record naming a credential decoded")
	}
}

func TestRequiredCheckFailureKeyNamesEachWorkflowRunAttemptOnce(t *testing.T) {
	t.Parallel()
	failure := requiredCheckFailure()
	failure.Jobs[1].WorkflowRunID, failure.Jobs[1].Attempt = failure.Jobs[0].WorkflowRunID, failure.Jobs[0].Attempt
	if want := "required-check-failure/run-1/" + failure.HeadSHA + "/5.1"; failure.Key() != want {
		t.Fatalf("key %q, want %q", failure.Key(), want)
	}
}

func TestScreenCheckFailureExcerptCutsOnARuneBoundary(t *testing.T) {
	t.Parallel()
	got := domain.ScreenCheckFailureExcerpt([]byte(strings.Repeat("é", domain.MaxCheckFailureExcerptBytes) + "a"))
	if !utf8.ValidString(got) || len(got) > domain.MaxCheckFailureExcerptBytes || !strings.HasSuffix(got, "éa") {
		t.Fatalf("excerpt of %d bytes, valid UTF-8 %t, want the tail cut on a rune boundary", len(got), utf8.ValidString(got))
	}
}

func TestScreenCheckFailureExcerptBecomesTheTokenWhenAMatchSurvivesScreening(t *testing.T) {
	t.Parallel()
	log := "before AKIA" + strings.Repeat("Q", 16) + "ya29." + strings.Repeat("r", 20) + " after\n"
	if got := domain.ScreenCheckFailureExcerpt([]byte(log)); got != "[redacted]" {
		t.Fatalf("excerpt %q, want the bare token", got)
	}
}

func TestValidateCheckFailureExcerptRefusesWhatScreeningNeverProduces(t *testing.T) {
	t.Parallel()
	for name, excerpt := range map[string]string{
		"empty":         "",
		"over the cap":  strings.Repeat("a", domain.MaxCheckFailureExcerptBytes+1),
		"invalid UTF-8": "bad \xff byte",
	} {
		if domain.ValidateCheckFailureExcerpt(excerpt) == nil {
			t.Errorf("%s excerpt accepted", name)
		}
	}
}
