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

func TestValidateDecisionsLimits(t *testing.T) {
	base := validDecisions()[0]
	withOptions := func(n int) domain.Decision {
		d := base
		d.Options = nil
		for i := 0; i < n; i++ {
			d.Options = append(d.Options, domain.DecisionOption{
				Label: strings.Repeat("x", i+1), Tradeoffs: "tradeoffs",
			})
		}
		d.Recommendation = "x"
		return d
	}
	repeat := func(n int) []domain.Decision {
		out := make([]domain.Decision, n)
		for i := range out {
			out[i] = base
		}
		return out
	}

	valid := [][]domain.Decision{
		repeat(1),
		repeat(domain.MaxDecisionsPerResult),
		{withOptions(domain.MinDecisionOptions)},
		{withOptions(domain.MaxDecisionOptions)},
	}
	for _, decisions := range valid {
		if err := domain.ValidateDecisions(decisions); err != nil {
			t.Errorf("ValidateDecisions(%d decisions, %d options) = %v",
				len(decisions), len(decisions[0].Options), err)
		}
	}

	over := base
	over.Question = strings.Repeat("q", domain.MaxDecisionTextBytes+1)
	untrimmed := base
	untrimmed.WhyBlocking = " leading space"
	noMatch := base
	noMatch.Recommendation = "neither"
	duplicate := withOptions(2)
	duplicate.Options[1].Label = duplicate.Options[0].Label
	duplicate.Recommendation = duplicate.Options[0].Label
	invalidUTF8 := base
	invalidUTF8.Options = []domain.DecisionOption{
		{Label: "a", Tradeoffs: "ok"}, {Label: "b", Tradeoffs: "bad \xff byte"},
	}
	invalidUTF8.Recommendation = "a"

	invalid := []struct {
		name      string
		decisions []domain.Decision
		want      error
	}{
		{"none", nil, domain.ErrDecisionInvalid},
		{"empty", []domain.Decision{}, domain.ErrDecisionInvalid},
		{"nine", repeat(domain.MaxDecisionsPerResult + 1), domain.ErrDecisionInvalid},
		{"zero options", []domain.Decision{withOptions(0)}, domain.ErrDecisionInvalid},
		{"one option", []domain.Decision{withOptions(1)}, domain.ErrDecisionInvalid},
		{"seven options", []domain.Decision{withOptions(domain.MaxDecisionOptions + 1)}, domain.ErrDecisionInvalid},
		{"recommendation matches no label", []domain.Decision{noMatch}, domain.ErrDecisionInvalid},
		{"duplicate option label", []domain.Decision{duplicate}, domain.ErrDuplicate},
		{"text over limit", []domain.Decision{over}, domain.ErrDecisionInvalid},
		{"untrimmed text", []domain.Decision{untrimmed}, domain.ErrDecisionInvalid},
		{"invalid utf-8", []domain.Decision{invalidUTF8}, domain.ErrDecisionInvalid},
	}
	for _, test := range invalid {
		if err := domain.ValidateDecisions(test.decisions); !errors.Is(err, test.want) {
			t.Errorf("%s: ValidateDecisions() = %v, want %v", test.name, err, test.want)
		}
	}
}

func TestBlockedOutcomeDecode(t *testing.T) {
	for _, kind := range domain.AllBlockedKinds {
		body, err := domain.EncodeBlockedOutcome(domain.BlockedOutcome{
			Version: domain.BlockedOutcomeEncodingVersion, Kind: kind, Decisions: validDecisions(),
		})
		if err != nil {
			t.Fatalf("encode %s: %v", kind, err)
		}
		decoded, err := domain.DecodeBlockedOutcome(body)
		if err != nil {
			t.Fatalf("decode %s: %v", kind, err)
		}
		if decoded.Kind != kind || len(decoded.Decisions) != 1 {
			t.Fatalf("decode %s = %+v", kind, decoded)
		}
	}

	invalid := []struct {
		name string
		body string
		want error
	}{
		{"unknown kind", `{"version":"freeside.blocked-outcome/v1","kind":"tired","decisions":[{"question":"q","why_blocking":"w","options":[{"label":"a","tradeoffs":"t"},{"label":"b","tradeoffs":"t"}],"recommendation":"a"}]}`, domain.ErrInvalidBlockedKind},
		{"wrong version", `{"version":"freeside.blocked-outcome/v2","kind":"owner_decision","decisions":[{"question":"q","why_blocking":"w","options":[{"label":"a","tradeoffs":"t"},{"label":"b","tradeoffs":"t"}],"recommendation":"a"}]}`, domain.ErrBlockedOutcomeInvalid},
		{"no decisions", `{"version":"freeside.blocked-outcome/v1","kind":"owner_decision","decisions":[]}`, domain.ErrDecisionInvalid},
		{"unknown field", `{"version":"freeside.blocked-outcome/v1","kind":"owner_decision","decisions":[],"extra":1}`, nil},
	}
	for _, test := range invalid {
		_, err := domain.DecodeBlockedOutcome([]byte(test.body))
		if err == nil || (test.want != nil && !errors.Is(err, test.want)) {
			t.Errorf("%s: DecodeBlockedOutcome() = %v, want %v", test.name, err, test.want)
		}
	}
}

func TestBlockedOutcomeEncodeRejectsCanonicalBodyOverLimit(t *testing.T) {
	decisions := validDecisions()
	decisions[0].Options = []domain.DecisionOption{
		{Label: "a", Tradeoffs: strings.Repeat("&", domain.MaxDecisionTextBytes)},
		{Label: "b", Tradeoffs: strings.Repeat("&", domain.MaxDecisionTextBytes)},
		{Label: "c", Tradeoffs: strings.Repeat("&", domain.MaxDecisionTextBytes)},
	}
	decisions[0].Recommendation = "a"
	_, err := domain.EncodeBlockedOutcome(domain.BlockedOutcome{
		Version: domain.BlockedOutcomeEncodingVersion,
		Kind:    domain.BlockedKindOwnerDecision, Decisions: decisions,
	})
	if !errors.Is(err, strictjson.ErrLimitExceeded) {
		t.Fatalf("EncodeBlockedOutcome() = %v, want %v", err, strictjson.ErrLimitExceeded)
	}
}

func TestAttentionItemAgentQuestionFacts(t *testing.T) {
	kind := domain.BlockedKindOwnerDecision
	implementation := validItemInput(domain.AttentionAgentQuestion)
	implementation.AgentQuestion = &domain.AgentQuestionFacts{
		Stage: domain.StageNameImplementation, InvocationID: "inv-implementation-1",
		Kind: &kind, Decisions: validDecisions(),
	}
	implementation.AgentClaims = []domain.AgentClaim{agentQuestionClaim(implementation.AgentQuestion)}
	for _, in := range []domain.AttentionItemInput{validItemInput(domain.AttentionAgentQuestion), implementation} {
		if _, err := domain.NewAttentionItem(in, nil); err != nil {
			t.Errorf("valid %s agent question rejected: %v", in.AgentQuestion.Stage, err)
		}
	}

	missing := validItemInput(domain.AttentionAgentQuestion)
	missing.AgentQuestion = nil
	elsewhere := validItemInput(domain.AttentionSpecApproval)
	elsewhere.AgentQuestion = validItemInput(domain.AttentionAgentQuestion).AgentQuestion
	specKind := validItemInput(domain.AttentionAgentQuestion)
	specKind.AgentQuestion.Kind = &kind
	implNoKind := implementation
	implNoKind.AgentQuestion = &domain.AgentQuestionFacts{
		Stage: domain.StageNameImplementation, InvocationID: "inv-implementation-1",
		Decisions: validDecisions(),
	}
	reviewStage := validItemInput(domain.AttentionAgentQuestion)
	reviewStage.AgentQuestion.Stage = domain.StageNameReview
	noClaim := validItemInput(domain.AttentionAgentQuestion)
	noClaim.AgentClaims = nil
	otherInvocation := validItemInput(domain.AttentionAgentQuestion)
	otherFacts := *otherInvocation.AgentQuestion
	otherFacts.InvocationID = "inv-other"
	otherInvocation.AgentClaims = []domain.AgentClaim{agentQuestionClaim(&otherFacts)}
	twoClaims := validItemInput(domain.AttentionAgentQuestion)
	twoClaims.AgentClaims = append(twoClaims.AgentClaims, agentQuestionClaim(twoClaims.AgentQuestion))
	twoClaims.AgentClaims[1].Artifact = "decisions-other"
	noRun := validItemInput(domain.AttentionAgentQuestion)
	noRun.Subject.RunID = nil
	badDecision := validItemInput(domain.AttentionAgentQuestion)
	badDecision.AgentQuestion.Decisions = nil
	tamperedDecisions := validItemInput(domain.AttentionAgentQuestion)
	tamperedDecisions.AgentQuestion.Decisions[0].Recommendation = "1 year"
	label, note, blank := "1 year", "Keep them for 90 days.", " "
	unknownLabel := "6 months"
	withPrevious := func(previous ...domain.PreviousAnswer) domain.AttentionItemInput {
		in := validItemInput(domain.AttentionAgentQuestion)
		in.AgentQuestion.PreviousAnswers = previous
		return in
	}
	implPrevious := implementation
	implPrevious.AgentQuestion = &domain.AgentQuestionFacts{
		Stage: domain.StageNameImplementation, InvocationID: "inv-implementation-1",
		Kind: &kind, Decisions: validDecisions(),
		PreviousAnswers: []domain.PreviousAnswer{{DecisionIndex: 0, OptionLabel: &label, ItemID: "earlier"}},
	}
	for _, in := range []domain.AttentionItemInput{
		withPrevious(domain.PreviousAnswer{DecisionIndex: 0, OptionLabel: &label, ItemID: "earlier"}),
		withPrevious(domain.PreviousAnswer{DecisionIndex: 0, Note: &note, ItemID: "earlier"}),
	} {
		if _, err := domain.NewAttentionItem(in, nil); err != nil {
			t.Errorf("valid previous answer %+v rejected: %v", in.AgentQuestion.PreviousAnswers, err)
		}
	}
	tamperedKind := implementation
	otherKind := domain.BlockedKindCapabilityUnavailable
	tamperedKind.AgentQuestion = &domain.AgentQuestionFacts{
		Stage: domain.StageNameImplementation, InvocationID: "inv-implementation-1",
		Kind: &otherKind, Decisions: validDecisions(),
	}

	invalid := []struct {
		name string
		in   domain.AttentionItemInput
		want error
	}{
		{"facts missing", missing, domain.ErrCardFactInconsistent},
		{"facts on another type", elsewhere, domain.ErrCardFactOutsideItem},
		{"kind on specification stage", specKind, domain.ErrCardFactInconsistent},
		{"no kind on implementation stage", implNoKind, domain.ErrCardFactInconsistent},
		{"review stage", reviewStage, domain.ErrCardFactInconsistent},
		{"no question claim", noClaim, domain.ErrCardFactInconsistent},
		{"claim from another invocation", otherInvocation, domain.ErrCardFactInconsistent},
		{"two question claims", twoClaims, domain.ErrCardFactInconsistent},
		{"no run subject", noRun, domain.ErrCardFactInconsistent},
		{"invalid decisions", badDecision, domain.ErrDecisionInvalid},
		{"decisions disagree with claim digest", tamperedDecisions, domain.ErrCardFactInconsistent},
		{"blocked kind disagrees with claim digest", tamperedKind, domain.ErrCardFactInconsistent},
		{"previous answer on implementation stage", implPrevious, domain.ErrCardFactInconsistent},
		{"previous answer index out of range", withPrevious(domain.PreviousAnswer{DecisionIndex: 1, OptionLabel: &label, ItemID: "earlier"}), domain.ErrCardFactInconsistent},
		{"previous answer index repeated", withPrevious(
			domain.PreviousAnswer{DecisionIndex: 0, OptionLabel: &label, ItemID: "earlier"},
			domain.PreviousAnswer{DecisionIndex: 0, Note: &note, ItemID: "earlier"}), domain.ErrCardFactInconsistent},
		{"previous answer names no item", withPrevious(domain.PreviousAnswer{DecisionIndex: 0, OptionLabel: &label}), domain.ErrCardFactInconsistent},
		{"previous answer label the decision lacks", withPrevious(domain.PreviousAnswer{DecisionIndex: 0, OptionLabel: &unknownLabel, ItemID: "earlier"}), domain.ErrCardFactInconsistent},
		{"previous answer with label and note", withPrevious(domain.PreviousAnswer{DecisionIndex: 0, OptionLabel: &label, Note: &note, ItemID: "earlier"}), domain.ErrCardFactInconsistent},
		{"previous answer with neither", withPrevious(domain.PreviousAnswer{DecisionIndex: 0, ItemID: "earlier"}), domain.ErrCardFactInconsistent},
		{"previous answer blank note", withPrevious(domain.PreviousAnswer{DecisionIndex: 0, Note: &blank, ItemID: "earlier"}), domain.ErrCardFactInconsistent},
		{"previous answer note over an answer note's bound", withPrevious(domain.PreviousAnswer{DecisionIndex: 0, Note: new(strings.Repeat("x", domain.MaxQuestionAnswerNoteBytes+1)), ItemID: "earlier"}), domain.ErrCardFactInconsistent},
	}
	for _, test := range invalid {
		if _, err := domain.NewAttentionItem(test.in, nil); !errors.Is(err, test.want) {
			t.Errorf("%s: NewAttentionItem() = %v, want %v", test.name, err, test.want)
		}
	}

	first := mustItem(t, validItemInput(domain.AttentionAgentQuestion))
	changedInput := validItemInput(domain.AttentionAgentQuestion)
	changedInput.ItemVersion = 2
	changedInput.AgentQuestion.Decisions[0].Recommendation = "1 year"
	changedInput.AgentClaims = []domain.AgentClaim{agentQuestionClaim(changedInput.AgentQuestion)}
	changed := mustItem(t, changedInput)
	if err := domain.ValidateAttentionItemTransition(first, changed); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("changing agent question facts = %v, want ErrImmutableTransition", err)
	}
	detachedInput := validItemInput(domain.AttentionAgentQuestion)
	detached := mustItem(t, detachedInput)
	detachedInput.AgentQuestion.Decisions[0].Options[0].Label = "mutated"
	if detached.AgentQuestion.Decisions[0].Options[0].Label == "mutated" {
		t.Fatal("agent question decisions remained caller-owned")
	}
}

func TestDecisionValidateRefusesEmptyText(t *testing.T) {
	for name, mutate := range map[string]func(*domain.Decision){
		"question":     func(d *domain.Decision) { d.Question = "" },
		"why_blocking": func(d *domain.Decision) { d.WhyBlocking = "" },
		"option label": func(d *domain.Decision) { d.Options[1].Label = "" },
		"tradeoffs":    func(d *domain.Decision) { d.Options[0].Tradeoffs = "" },
	} {
		decision := validDecisions()[0]
		decision.Options = append([]domain.DecisionOption(nil), decision.Options...)
		mutate(&decision)
		if err := decision.Validate(); !errors.Is(err, domain.ErrDecisionInvalid) {
			t.Errorf("empty %s: Validate() = %v, want %v", name, err, domain.ErrDecisionInvalid)
		}
	}
}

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

const blockedOutcomeDecisions = `[{"question":"q","why_blocking":"w","options":[{"label":"a","tradeoffs":"t"},{"label":"b","tradeoffs":"t"}],"recommendation":"a"}]`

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
