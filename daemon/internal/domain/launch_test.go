package domain_test

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestDecodeLaunchSpecRejects(t *testing.T) {
	l := launchSpec(t)
	l.OutputContract = "review-findings/�"
	digest, err := l.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	l.Digest = digest
	body, err := l.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := domain.DecodeLaunchSpec(body); err != nil {
		t.Fatalf("decode of valid body: %v", err)
	}
	for name, payload := range map[string]string{
		"unknown field": strings.Replace(string(body), `"stage":`, `"unexpected":"x","stage":`, 1),
		"trailing data": string(body) + "{}",
		"over the cap":  strings.Repeat(" ", domain.MaxAgentFragmentBytes) + string(body),
		"invalid utf8":  strings.Replace(string(body), "�", "\xff", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := domain.DecodeLaunchSpec([]byte(payload)); err == nil {
				t.Fatal("DecodeLaunchSpec() = nil error, want a refusal")
			}
		})
	}
}
