package signet

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestServedCardsWithholdCredentialsInReviewerText(t *testing.T) {
	t.Parallel()
	const withheld = "Withheld because it may contain a credential."
	leaked := "the reviewer quoted " + "gh" + "p_" + strings.Repeat("A", 36)
	proposal := func(id domain.FindingID, text string) domain.FindingAdjudicationProposal {
		return domain.FindingAdjudicationProposal{
			FindingID: id, FindingMessage: text, Rationale: text,
			Evidence: []string{text, "plain evidence"}, CitedRules: []string{"rule-1", text},
			Assumptions: []string{"plain assumption", text}, OpenQuestions: []string{text},
			OfferedAlternatives: []domain.OfferedAlternative{
				{Route: domain.RouteDefer, Consequence: text},
				{Route: domain.RouteDecline, Consequence: "plain consequence"},
			},
		}
	}
	disputed := func(id domain.FindingID, text string) domain.DisputedFinding {
		return domain.DisputedFinding{
			FindingID: id, Message: text,
			Adjudication: &domain.DisputedFindingAdjudication{Confidence: domain.ConfidenceLow, Rationale: text},
		}
	}
	card := func(text string) domain.AttentionItem {
		return domain.AttentionItem{
			ID: "card", Reason: text,
			FindingAdjudication: &domain.FindingAdjudicationBinding{
				Proposals: []domain.FindingAdjudicationProposal{proposal("quoted", text), proposal("clean", "plain finding")},
			},
			ReviewDispute: &domain.ReviewDisputeBinding{
				FindingIDs: []domain.FindingID{"quoted", "clean", "unadjudicated"},
				Findings: []domain.DisputedFinding{
					disputed("quoted", text), disputed("clean", "plain finding"),
					{FindingID: "unadjudicated", Message: text},
				},
			},
		}
	}
	encode := func(item domain.AttentionItem) string {
		t.Helper()
		body, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	serve := func(item domain.AttentionItem) domain.AttentionItem {
		return (&Service{}).itemSnapshot(item, store.Snapshot{}).Item
	}

	item := card(leaked)
	before := encode(item)
	served := serve(item)
	if want := normalizeAttentionItem(card(withheld)); !reflect.DeepEqual(served, want) {
		t.Errorf("served card = %s\nwant %s", encode(served), encode(want))
	}
	if after := encode(item); after != before {
		t.Errorf("serving changed the source item:\n%s\nwant %s", after, before)
	}

	plain := card("the reviewer wrote an ordinary sentence")
	if served, want := serve(plain), normalizeAttentionItem(plain); !reflect.DeepEqual(served, want) {
		t.Errorf("plain card = %s\nwant %s", encode(served), encode(want))
	}
}
