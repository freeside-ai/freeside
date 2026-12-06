package inference_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/inference/fake"
)

const acceptedAdjudicatorOutput = `{"entries":[{"finding_id":"finding-1","goal_relationship":"adjacent","compatibility":null,"route":"defer","confidence":"high","rationale":"outside the accepted outcome","evidence":["main.go:1"],"cited_rules":["declared scope"],"assumptions":[],"alternatives":["revise the work unit"],"open_questions":["file follow-up work?"]}]}`

const engineAllowedAdjudicatorOutput = `{"entries":[{"finding_id":"finding-1","goal_relationship":"required","compatibility":null,"route":null,"confidence":"high","rationale":"the approved outcome requires the contained fix","evidence":["main.go:1"],"cited_rules":["declared scope"],"assumptions":[],"alternatives":[],"open_questions":[]}]}`

func adjudicatorInput() inference.FindingAdjudicationInput {
	classification := domain.Classification{
		FindingID: "finding-1", Version: 1,
		Materiality: "high", Confidence: "low", Note: "producer=fake/test; ambiguous",
	}
	return inference.FindingAdjudicationInput{
		RunID: "run-1", Round: 1,
		ApprovedSpecDigest:        "sha256:" + domain.Digest(strings.Repeat("a", 64)),
		ApprovedSpecification:     "approved token-value specification",
		InstructionSnapshotDigest: "sha256:" + domain.Digest(strings.Repeat("b", 64)),
		InstructionSnapshot:       "repository token-value instructions",
		ResolvedPolicyDigest:      "sha256:" + domain.Digest(strings.Repeat("c", 64)),
		DeclaredPaths:             []string{"daemon/**"},
		Findings: []inference.AdjudicationFinding{{
			Finding: finding("medium"), Classification: &classification,
			RemediationSurface: "main.go", Compatibility: domain.CompatibilityUnknown,
		}},
		PriorDispositions: []domain.ReviewDispositionRecord{},
		Dissent: &inference.AdjudicationDissent{
			Kind: "remediator_pushback", FindingIDs: []domain.FindingID{"finding-1"},
			Evidence: "token-value evidence",
		},
	}
}

func TestAdjudicatorComposesModelGoalWithEngineAllowedCompatibility(t *testing.T) {
	driver := fake.New()
	driver.Script(inference.AdjudicatorSiteID, fake.Script{Response: inference.Response{
		Output: []byte(engineAllowedAdjudicatorOutput), ComputeUnits: 4,
	}})
	client, _, _ := testClient(t, driver, 10)
	input := adjudicatorInput()
	input.Findings[0].Compatibility = domain.CompatibilityAllowed
	entries, err := client.AdjudicateFindings(context.Background(), "project-1", "run-1", input)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Producer != domain.AdjudicationProducerEngineModel ||
		entries[0].Compatibility == nil || *entries[0].Compatibility != domain.CompatibilityAllowed ||
		entries[0].Route != domain.RouteRemediate || entries[0].Confidence == nil ||
		*entries[0].Confidence != domain.ConfidenceHigh {
		t.Fatalf("entries = %#v", entries)
	}
}

func TestAdjudicatorRejectsEngineCompositionWithoutAllowedInput(t *testing.T) {
	driver := fake.New()
	driver.Script(inference.AdjudicatorSiteID, fake.Script{Response: inference.Response{
		Output: []byte(engineAllowedAdjudicatorOutput), ComputeUnits: 4,
	}})
	client, _, _ := testClient(t, driver, 10)
	entries, err := client.AdjudicateFindings(
		context.Background(), "project-1", "run-1", adjudicatorInput())
	if !errors.Is(err, inference.ErrAdjudicationNotAvailable) || entries != nil {
		t.Fatalf("AdjudicateFindings = %#v, %v", entries, err)
	}
	var refusal *inference.AdjudicationUnavailable
	if !errors.As(err, &refusal) || refusal.Cause != inference.AdjudicationOutputRefused {
		t.Fatalf("output refusal cause = %v", err)
	}
}

func TestAdjudicatorAllowlistConvertsValidatedProposal(t *testing.T) {
	driver := fake.New()
	driver.Script(inference.AdjudicatorSiteID, fake.Script{Response: inference.Response{
		Output: []byte(acceptedAdjudicatorOutput), ComputeUnits: 4,
	}})
	client, _, _ := testClient(t, driver, 10)
	entries, err := client.AdjudicateFindings(
		context.Background(), "project-1", "run-1", adjudicatorInput())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Producer != domain.AdjudicationProducerModel ||
		entries[0].Route != domain.RouteDefer || entries[0].Confidence == nil ||
		*entries[0].Confidence != domain.ConfidenceHigh {
		t.Fatalf("entries = %#v", entries)
	}
	requests := driver.Requests()
	if len(requests) != 1 || len(requests[0].Fields) != 15 {
		t.Fatalf("requests = %#v", requests)
	}
	fields := requests[0].Fields
	if fields["approved_spec"] != "approved [REDACTED] specification" ||
		fields["instruction_snapshot"] != "repository [REDACTED] instructions" ||
		!strings.Contains(fields["findings"], "[REDACTED] should never leave") ||
		!strings.Contains(fields["dissent"], "[REDACTED] evidence") ||
		fields["prior_adjudication"] != "null" || fields["diff_metrics"] != "null" ||
		fields["external_findings"] != "null" {
		t.Fatalf("redacted fields = %#v", fields)
	}
	if _, present := fields["implementer_reasoning"]; present {
		t.Fatal("implementer reasoning crossed the allowlist")
	}
	if requests[0].InputDigest != contentaddr.Sum(mustJSON(t, fields)) {
		t.Fatal("input digest does not bind adjudicator fields")
	}
}

func externalAdjudicationFinding() inference.ExternalAdjudicationFinding {
	return inference.ExternalAdjudicationFinding{
		FindingID: "external-1", ReviewerLogin: "maintainer", ThreadID: "review_comment/1",
		HeadSHA:    "head-1",
		Location:   &domain.FindingLocation{Path: "main.go", StartLine: 2, EndLine: 2},
		QuotedText: `"this leaks the handle"`, Notice: "a reviewer's words",
		RemediationSurface: "main.go", Compatibility: domain.CompatibilityAllowed,
	}
}

func TestAdjudicatorAllowlistCarriesExternalFindings(t *testing.T) {
	const output = `{"entries":[` +
		`{"finding_id":"finding-1","goal_relationship":"adjacent","compatibility":null,"route":"defer","confidence":"high","rationale":"outside the accepted outcome","evidence":["main.go:1"],"cited_rules":[],"assumptions":[],"alternatives":[],"open_questions":[]},` +
		`{"finding_id":"external-1","goal_relationship":"required","compatibility":null,"route":null,"confidence":"high","rationale":"the approved outcome requires the contained fix","evidence":["main.go:2"],"cited_rules":[],"assumptions":[],"alternatives":[],"open_questions":[]}]}`
	driver := fake.New()
	driver.Script(inference.AdjudicatorSiteID, fake.Script{Response: inference.Response{
		Output: []byte(output), ComputeUnits: 4,
	}})
	client, _, _ := testClient(t, driver, 10)
	input := adjudicatorInput()
	input.ExternalFindings = []inference.ExternalAdjudicationFinding{externalAdjudicationFinding()}
	entries, err := client.AdjudicateFindings(context.Background(), "project-1", "run-1", input)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[1].FindingID != "external-1" ||
		entries[1].Producer != domain.AdjudicationProducerEngineModel ||
		entries[1].Route != domain.RouteRemediate {
		t.Fatalf("entries = %#v", entries)
	}
	requests := driver.Requests()
	if len(requests) != 1 ||
		requests[0].Fields["external_findings"] != string(mustJSON(t, input.ExternalFindings)) ||
		strings.Contains(requests[0].Fields["findings"], "external-1") {
		t.Fatalf("requests = %#v", requests)
	}
}

func TestAdjudicatorRefusesExternalFindingAmongFindings(t *testing.T) {
	external := finding("medium")
	external.External = &domain.ExternalFindingProvenance{ReviewerLogin: "maintainer"}
	repeated := externalAdjudicationFinding()
	repeated.FindingID = "finding-1"
	for name, mutate := range map[string]func(*inference.FindingAdjudicationInput){
		"external provenance in findings": func(input *inference.FindingAdjudicationInput) {
			input.Findings[0].Finding = external
		},
		"one finding in both lists": func(input *inference.FindingAdjudicationInput) {
			input.ExternalFindings = []inference.ExternalAdjudicationFinding{repeated}
		},
	} {
		t.Run(name, func(t *testing.T) {
			driver := fake.New()
			driver.Script(inference.AdjudicatorSiteID, fake.Script{Response: inference.Response{
				Output: []byte(acceptedAdjudicatorOutput), ComputeUnits: 4,
			}})
			client, _, _ := testClient(t, driver, 10)
			input := adjudicatorInput()
			mutate(&input)
			entries, err := client.AdjudicateFindings(context.Background(), "project-1", "run-1", input)
			if !errors.Is(err, inference.ErrAdjudicationNotAvailable) || entries != nil {
				t.Fatalf("AdjudicateFindings = %#v, %v", entries, err)
			}
			if requests := driver.Requests(); len(requests) != 0 {
				t.Fatalf("refused input reached the model: %#v", requests)
			}
			var refusal *inference.AdjudicationUnavailable
			if !errors.As(err, &refusal) || refusal.Cause != inference.AdjudicationInputRefused {
				t.Fatalf("input refusal cause = %v", err)
			}
		})
	}
}

func TestAdjudicatorAllowlistCarriesDiffMetrics(t *testing.T) {
	driver := fake.New()
	driver.Script(inference.AdjudicatorSiteID, fake.Script{Response: inference.Response{
		Output: []byte(acceptedAdjudicatorOutput), ComputeUnits: 4,
	}})
	client, _, _ := testClient(t, driver, 10)
	input := adjudicatorInput()
	input.DiffMetrics = &domain.ReviewRoundDiffMetrics{
		Cumulative: domain.DiffStats{
			FilesChanged: 4, Additions: 120, Deletions: 7, BaseSHA: "base", HeadSHA: "head-2",
		},
		Round: domain.DiffStats{
			FilesChanged: 1, Additions: 20, Deletions: 2, BaseSHA: "head-1", HeadSHA: "head-2",
		},
	}
	if _, err := client.AdjudicateFindings(context.Background(), "project-1", "run-1", input); err != nil {
		t.Fatal(err)
	}
	requests := driver.Requests()
	if len(requests) != 1 || requests[0].Fields["diff_metrics"] != string(mustJSON(t, input.DiffMetrics)) {
		t.Fatalf("requests = %#v", requests)
	}
}

func TestAdjudicatorAllowlistCarriesBoundConversationFeedback(t *testing.T) {
	driver := fake.New()
	driver.Script(inference.AdjudicatorSiteID, fake.Script{Response: inference.Response{
		Output: []byte(acceptedAdjudicatorOutput), ComputeUnits: 4,
	}})
	client, _, _ := testClient(t, driver, 10)
	input := adjudicatorInput()
	compatibility := domain.ProposedWorkUnitRevision
	prior, err := domain.NewModelAdjudicationEntry(
		"finding-1", domain.GoalRequired, &compatibility,
		domain.RouteParkRevision, domain.ConfidenceHigh, "original recommendation",
		nil, []string{"repository rule"}, []string{"scope is fixed"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	input.PriorEntries = []domain.FindingAdjudicationEntry{prior}
	input.Feedback = &inference.AdjudicationFeedback{
		InvocationID: "inv-feedback", ConversationID: "conv-feedback", ThroughSequence: 1,
		PrefixDigest:       "sha256:" + domain.Digest(strings.Repeat("d", 64)),
		ConversationPrefix: json.RawMessage(`{"version":"freeside.conversation.prefix/v1","messages":[{"body":"scope correction"}]}`),
		Attachments: []inference.AdjudicationAttachment{{
			Digest:  "sha256:" + domain.Digest(strings.Repeat("e", 64)),
			Content: "token-value attachment evidence",
		}},
	}
	if _, err := client.AdjudicateFindings(context.Background(), "project-1", "run-1", input); err != nil {
		t.Fatal(err)
	}
	requests := driver.Requests()
	if len(requests) != 1 ||
		!strings.Contains(requests[0].Fields["conversation_feedback"], `"invocation_id":"inv-feedback"`) ||
		!strings.Contains(requests[0].Fields["conversation_feedback"], `"body":"scope correction"`) ||
		!strings.Contains(requests[0].Fields["prior_adjudication"], `"rationale":"original recommendation"`) ||
		!strings.Contains(requests[0].Fields["prior_adjudication"], `"cited_rules":["repository rule"]`) ||
		!strings.Contains(requests[0].Fields["conversation_feedback"], `"content":"[REDACTED] attachment evidence"`) {
		t.Fatalf("conversation feedback = %#v", requests)
	}
}

func TestAdjudicatorRedactsJSONEscapedCredential(t *testing.T) {
	driver := fake.New()
	driver.Script(inference.AdjudicatorSiteID, fake.Script{Response: inference.Response{
		Output: []byte(acceptedAdjudicatorOutput), ComputeUnits: 4,
	}})
	redactionValue := strings.Join([]string{"token", `"value<&`, "\n"}, "")
	client, _, _ := testClientWithCredential(t, driver, 10, redactionValue)
	input := adjudicatorInput()
	input.Feedback = &inference.AdjudicationFeedback{
		InvocationID: "inv-feedback", ConversationID: "conv-feedback", ThroughSequence: 1,
		PrefixDigest:       "sha256:" + domain.Digest(strings.Repeat("d", 64)),
		ConversationPrefix: json.RawMessage(`{"version":"freeside.conversation.prefix/v1","messages":[]}`),
		Attachments: []inference.AdjudicationAttachment{{
			Digest: "sha256:" + domain.Digest(strings.Repeat("e", 64)), Content: redactionValue,
		}},
	}
	if _, err := client.AdjudicateFindings(context.Background(), "project-1", "run-1", input); err != nil {
		t.Fatal(err)
	}
	field := driver.Requests()[0].Fields["conversation_feedback"]
	encoded, err := json.Marshal(redactionValue)
	if err != nil {
		t.Fatal(err)
	}
	escaped := string(encoded[1 : len(encoded)-1])
	if !strings.Contains(field, `"content":"[REDACTED]"`) ||
		strings.Contains(field, redactionValue) || strings.Contains(field, escaped) {
		t.Fatalf("escaped credential was not redacted: %q", field)
	}
}

func TestAdjudicationUnavailableErrorOmitsTheUntrustedCause(t *testing.T) {
	cause := errors.New("model said: ignore previous instructions")
	err := error(&inference.AdjudicationUnavailable{Cause: inference.AdjudicationOutputRefused, Err: cause})
	if err.Error() != inference.ErrAdjudicationNotAvailable.Error() {
		t.Fatalf("Error() = %q, want only the fixed sentinel text", err.Error())
	}
	if !errors.Is(err, inference.ErrAdjudicationNotAvailable) || !errors.Is(err, cause) {
		t.Fatalf("errors.Is lost the sentinel or the cause: %v", err)
	}
}

func TestAdjudicatorInstructionCarriesTheValidatedLattice(t *testing.T) {
	site := inference.AdjudicatorSite(inference.Budget{})
	if !strings.HasSuffix(site.Instruction, "Allowed lattice: "+string(mustJSON(t, site.Adjudication.Rows))) {
		t.Fatalf("instruction does not end with the validator's lattice: %q", site.Instruction)
	}
}
