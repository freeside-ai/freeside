package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const blockedOutcomeDecisions = `[{"question":"q","why_blocking":"w","options":[{"label":"a","tradeoffs":"t"},{"label":"b","tradeoffs":"t"}],"recommendation":"a"}]`

func TestDecodeBlockedOutcomeIsStrict(t *testing.T) {
	valid := `{"version":"freeside.blocked-outcome/v1","kind":"owner_decision","decisions":` + blockedOutcomeDecisions + `}`
	if _, err := domain.DecodeBlockedOutcome([]byte(valid)); err != nil {
		t.Fatalf("valid body refused: %v", err)
	}
	refused := map[string]string{
		"unknown field": `{"version":"freeside.blocked-outcome/v1","kind":"owner_decision","decisions":` + blockedOutcomeDecisions + `,"extra":1}`,
		"invalid utf-8": strings.Replace(valid, `"why_blocking":"w"`, "\"why_blocking\":\"w\xff\"", 1),
		"over limit":    valid + strings.Repeat(" ", int(domain.MaxBlockedOutcomeBytes)),
	}
	for name, body := range refused {
		if _, err := domain.DecodeBlockedOutcome([]byte(body)); err == nil {
			t.Errorf("%s: DecodeBlockedOutcome accepted it", name)
		}
	}
	if _, err := domain.DecodeBlockedOutcome([]byte(refused["over limit"])); !errors.Is(err, strictjson.ErrLimitExceeded) {
		t.Errorf("over limit: %v, want ErrLimitExceeded", err)
	}
}

func TestAgentQuestionDigestAddressesEachStagesStoredPayload(t *testing.T) {
	decisions := validDecisions()
	specification := domain.AgentQuestionFacts{
		Stage: domain.StageNameSpecification, InvocationID: "inv-specify-1", Decisions: decisions,
	}
	specBody, err := json.Marshal(decisions)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := specification.ComputeDigest(); err != nil || got != domain.Digest(contentaddr.Sum(specBody)) {
		t.Errorf("specification digest = %q, %v; want the address of the decisions array", got, err)
	}

	kind := domain.BlockedKindOwnerDecision
	implementation := domain.AgentQuestionFacts{
		Stage: domain.StageNameImplementation, InvocationID: "inv-implement-1", Kind: &kind, Decisions: decisions,
	}
	implBody, err := domain.EncodeBlockedOutcome(domain.BlockedOutcome{
		Version: domain.BlockedOutcomeEncodingVersion, Kind: kind, Decisions: decisions,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := implementation.ComputeDigest(); err != nil || got != domain.Digest(contentaddr.Sum(implBody)) {
		t.Errorf("implementation digest = %q, %v; want the address of the blocked outcome", got, err)
	}
}
