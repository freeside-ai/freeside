package integration_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/advisory"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	inferencefake "github.com/freeside-ai/freeside/daemon/internal/inference/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func (p *productionPublicationHarness) configureAdjudicator(t *testing.T) *inferencefake.Driver {
	t.Helper()
	driver := inferencefake.New()
	driver.Script(inference.ClassifierSiteID, inferencefake.Script{Response: inference.Response{
		Output:       []byte(`{"materiality":"high","confidence":"high","note":"actionable"}`),
		ComputeUnits: 3,
	}})
	advisoryStore, err := advisory.Open(
		filepath.Join(t.TempDir(), "advisory.json"), 20, 16<<10,
		advisory.WithClock(func() time.Time { return p.now }),
	)
	if err != nil {
		t.Fatal(err)
	}
	limits := inference.Limits{
		Calls: 10, ComputeUnits: 100_000, AttentionItems: 10, Starvation: time.Hour,
	}
	budget := inference.Budget{
		Window: time.Hour, Site: limits, Project: limits, Global: limits,
		MaxCallsPerRoot: 10, MaxStarvationPerRoot: time.Hour,
	}
	p.judgments, err = inference.New(inference.Config{
		Logger:    p.logger,
		StatePath: filepath.Join(t.TempDir(), "ledger.json"),
		Roles:     inferencefake.Roles{Provider: "fake", Model: "adjudicator", Driver: driver},
		Sites:     []inference.Site{inference.ClassifierSite(budget), inference.AdjudicatorSite(budget)},
		Advisory:  advisoryStore, Now: func() time.Time { return p.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	return driver
}

func TestExternalReviewRejectedBatchLogsCause(t *testing.T) {
	t.Parallel()
	const marker = "UNTRUSTED-REVIEWER-AND-MODEL-TEXT"
	for _, tc := range []struct {
		name, cause   string
		lowConfidence bool
	}{
		{"missing entry", "batch_mismatch", false},
		{"low confidence", "entry_not_accepted", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			p := newProductionPublicationHarness(t, "")
			p.logger = slog.New(slog.NewTextHandler(&logs, nil))
			driver := p.configureAdjudicator(t)
			_, findings := p.startAdjudicatedExternalReview(t, marker, marker)
			p.scriptCleanReview(2, p.baseSHA, p.replay.HeadSHA)
			confidence := "high"
			if tc.lowConfidence {
				confidence = "low"
			}
			entries := []map[string]any{}
			for i, finding := range findings {
				if i > 0 && !tc.lowConfidence {
					break
				}
				entries = append(entries, map[string]any{
					"finding_id": finding.ID, "goal_relationship": "adjacent", "compatibility": nil,
					"route": "defer", "confidence": confidence, "rationale": marker,
					"evidence": []string{marker}, "cited_rules": []string{}, "assumptions": []string{},
					"alternatives": []string{}, "open_questions": []string{},
				})
			}
			output, err := json.Marshal(map[string]any{"entries": entries})
			if err != nil {
				t.Fatal(err)
			}
			driver.Script(inference.AdjudicatorSiteID, inferencefake.Script{Response: inference.Response{Output: output, ComputeUnits: 4}})
			logs.Reset()
			if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
				t.Fatalf("cycle: %+v, %v", result, err)
			}
			end := p.externalReviewEnd(t)
			if len(end.reviewItems) != 1 || end.readyItem || end.pending != 1 {
				t.Fatalf("parked cycle: %+v", end)
			}
			if strings.Contains(logs.String(), marker) {
				t.Fatal("untrusted text reached log")
			}
			if tc.lowConfidence {
				if strings.Contains(logs.String(), "finding adjudication unavailable") {
					t.Fatal("valid low-confidence answers were logged as a failed batch")
				}
				if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
					artifact, err := tx.GetFindingAdjudicationForRound(p.ctx, p.runID, 2)
					if err == nil && len(artifact.Entries) != len(findings) {
						t.Fatal("low-confidence answers were discarded")
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				for _, want := range []string{"run=" + string(p.runID), "round=2", "external_first_round=true", "cause=" + tc.cause} {
					if !strings.Contains(logs.String(), want) {
						t.Errorf("log missing %q: %s", want, logs.String())
					}
				}
				if strings.Count(logs.String(), "finding adjudication unavailable") != 1 {
					t.Fatalf("expected one refusal: %s", logs.String())
				}
			}
		})
	}
}

type adjudicatorVerdict struct {
	finding       domain.FindingID
	goal          domain.GoalRelationship
	compatibility domain.ProposedCompatibility
	route         domain.AdjudicationRoute
	confidence    string
}

func declineVerdict(id domain.FindingID) adjudicatorVerdict {
	return adjudicatorVerdict{finding: id, goal: domain.GoalContradictory, route: domain.RouteDecline}
}

func deferVerdict(id domain.FindingID) adjudicatorVerdict {
	return adjudicatorVerdict{finding: id, goal: domain.GoalAdjacent, route: domain.RouteDefer}
}

func disputeVerdict(id domain.FindingID) adjudicatorVerdict {
	return adjudicatorVerdict{finding: id, goal: domain.GoalContradictory, route: domain.RouteDispute}
}

func remediateVerdict(id domain.FindingID) adjudicatorVerdict {
	return adjudicatorVerdict{finding: id, goal: domain.GoalRequired}
}

func scriptAdjudication(t *testing.T, driver *inferencefake.Driver, verdicts ...adjudicatorVerdict) {
	t.Helper()
	type entry struct {
		FindingID        domain.FindingID              `json:"finding_id"`
		GoalRelationship domain.GoalRelationship       `json:"goal_relationship"`
		Compatibility    *domain.ProposedCompatibility `json:"compatibility"`
		Route            *domain.AdjudicationRoute     `json:"route"`
		Confidence       string                        `json:"confidence"`
		Rationale        string                        `json:"rationale"`
		Evidence         []string                      `json:"evidence"`
		CitedRules       []string                      `json:"cited_rules"`
		Assumptions      []string                      `json:"assumptions"`
		Alternatives     []string                      `json:"alternatives"`
		OpenQuestions    []string                      `json:"open_questions"`
	}
	entries := make([]entry, 0, len(verdicts))
	for _, verdict := range verdicts {
		next := entry{
			FindingID: verdict.finding, GoalRelationship: verdict.goal,
			Confidence: "high", Rationale: "judged against the approved specification",
			Evidence: []string{"README.md:1"}, CitedRules: []string{"declared scope"},
			Assumptions: []string{}, Alternatives: []string{}, OpenQuestions: []string{},
		}
		if verdict.compatibility != "" {
			next.Compatibility = &verdict.compatibility
		}
		if verdict.confidence != "" {
			next.Confidence = verdict.confidence
		}
		if verdict.route != "" {
			next.Route = &verdict.route
		}
		entries = append(entries, next)
	}
	output, err := json.Marshal(map[string]any{"entries": entries})
	if err != nil {
		t.Fatal(err)
	}
	driver.Script(inference.AdjudicatorSiteID, inferencefake.Script{Response: inference.Response{
		Output: output, ComputeUnits: 4,
	}})
}

func adjudicatorRequests(driver *inferencefake.Driver) []inference.Request {
	var out []inference.Request
	for _, request := range driver.Requests() {
		if request.SiteID == inference.AdjudicatorSiteID {
			out = append(out, request)
		}
	}
	return out
}

func (p *productionPublicationHarness) externalDispositions(t *testing.T) []domain.ExternalFindingDisposition {
	t.Helper()
	var out []domain.ExternalFindingDisposition
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		var err error
		out, err = tx.ListExternalFindingDispositions(p.ctx, p.runID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func (p *productionPublicationHarness) startAdjudicatedExternalReview(
	t *testing.T, texts ...string,
) (domain.AttentionItem, []domain.Finding) {
	t.Helper()
	first := p.publishReady(t)
	p.listExternalReviewers(t, externalMaintainer())
	findings := make([]domain.Finding, 0, len(texts))
	for index, text := range texts {
		findings = append(findings,
			p.leaveExternalFinding(t, index+1, externalMaintainer(), p.replay.HeadSHA, text))
	}
	if !p.startExternalReview(t) {
		t.Fatal("an admitted finding on the published head started no cycle")
	}
	return first, findings
}

func TestExternalReviewCycleReearnsReadinessWhenEveryFindingIsAnswered(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	first, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle", "rename this too")
	head := p.replay.HeadSHA
	pushes, body := p.transport.PushCount(), p.forge.PullRequests()[0].Body

	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(findings[0].ID), deferVerdict(findings[1].ID))
	result, err := p.reconcileLanes()
	if err != nil || result.ReadyItemsCreated != 1 || result.BlockedItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}
	p.assertReentered(t, first, 2, p.baseSHA, head)
	if p.transport.PushCount() != pushes || p.forge.PullRequests()[0].Body != body {
		t.Fatal("the cycle pushed or rewrote the pull request")
	}
	end := p.externalReviewEnd(t)
	if len(end.reviewItems) != 0 || !end.readyItem || end.pending != 0 {
		t.Fatalf("cycle end = %d review items, ready item %t, %d tasks pending",
			len(end.reviewItems), end.readyItem, end.pending)
	}

	dispositions := p.externalDispositions(t)
	if len(dispositions) != 2 {
		t.Fatalf("external dispositions = %#v, want one per admitted finding", dispositions)
	}
	want := map[domain.FindingID]domain.ReviewDisposition{
		findings[0].ID: domain.ReviewDispositionDeclined,
		findings[1].ID: domain.ReviewDispositionDeferred,
	}
	for _, disposition := range dispositions {
		if disposition.Round != 2 || disposition.Disposition != want[disposition.FindingID] ||
			disposition.AdjudicationDigest == nil || disposition.RemediationInvocationID != nil {
			t.Errorf("external disposition = %#v", disposition)
		}
		delete(want, disposition.FindingID)
	}
	if len(want) != 0 {
		t.Fatalf("findings without an outcome: %v", want)
	}

	requests := adjudicatorRequests(driver)
	if len(requests) != 1 {
		t.Fatalf("adjudicator requests = %d, want 1", len(requests))
	}
	assertExternalFindingsFramed(t, requests[0], findings)

	if p.startExternalReview(t) {
		t.Fatal("an answered finding started a second cycle")
	}
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("converged replay = %#v, %v", result, err)
	}
	if len(adjudicatorRequests(driver)) != 1 {
		t.Fatal("a converged replay adjudicated again")
	}
}

func assertExternalFindingsFramed(t *testing.T, request inference.Request, findings []domain.Finding) {
	t.Helper()
	fields := request.Fields
	var external []struct {
		FindingID     domain.FindingID `json:"finding_id"`
		ReviewerLogin string           `json:"reviewer_login"`
		ThreadID      string           `json:"thread_id"`
		HeadSHA       string           `json:"head_sha"`
		QuotedText    string           `json:"quoted_text"`
		Notice        string           `json:"notice"`
	}
	if err := json.Unmarshal([]byte(fields["external_findings"]), &external); err != nil {
		t.Fatalf("external_findings = %q: %v", fields["external_findings"], err)
	}
	if len(external) != len(findings) {
		t.Fatalf("external_findings carries %d findings, want %d", len(external), len(findings))
	}
	for index, finding := range findings {
		got := external[index]
		if got.FindingID != finding.ID || got.ReviewerLogin != finding.External.ReviewerLogin ||
			got.ThreadID != finding.External.ThreadID || got.HeadSHA != finding.External.HeadSHA ||
			got.QuotedText != `"`+finding.Message+`"` ||
			!strings.Contains(got.Notice, "quoted as data") {
			t.Errorf("external finding %d = %#v", index, got)
		}
		if strings.Contains(fields["findings"], finding.Message) ||
			strings.Contains(fields["findings"], string(finding.ID)) {
			t.Errorf("findings carries external finding %s: %s", finding.ID, fields["findings"])
		}
	}
}

func TestExternalReviewCycleDisputeNamesTheFinding(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	_, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle")
	head := p.replay.HeadSHA

	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, disputeVerdict(findings[0].ID))
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}
	end := p.externalReviewEnd(t)
	if len(end.reviewItems) != 1 || end.readyItem || end.pending != 1 {
		t.Fatalf("cycle end = %d review items, ready item %t, %d tasks pending",
			len(end.reviewItems), end.readyItem, end.pending)
	}
	item := end.reviewItems[0]
	if item.Type != domain.AttentionReviewDispute || item.PRHeadSHA != head {
		t.Fatalf("dispute item = %#v", item)
	}
	if item.ID != productionReviewItemIDForTest(p.runID, 2) ||
		!strings.Contains(item.Reason, `maintainer on review_comment/1: "this leaks the handle"`) {
		t.Errorf("dispute item %s reason:\n%s", item.ID, item.Reason)
	}
	if dispositions := p.externalDispositions(t); len(dispositions) != 0 {
		t.Fatalf("a disputed finding got an outcome: %#v", dispositions)
	}
	if p.startExternalReview(t) {
		t.Fatal("a second cycle started with the first one's item open")
	}
}

func parkVerdict(id domain.FindingID) adjudicatorVerdict {
	return adjudicatorVerdict{
		finding: id, goal: domain.GoalRequired,
		compatibility: domain.ProposedSeparateWork, route: domain.RouteParkSeparateWork,
	}
}

func (p *productionPublicationHarness) decideAdjudicationCard(
	t *testing.T, item domain.AttentionItem, action domain.Action,
) {
	t.Helper()
	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: "command-external-card", DeviceID: "device-1",
		ItemID: item.ID, ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
		ArtifactDigests: item.ArtifactDigests, Action: action,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		if err := tx.PutCommand(p.ctx, command); err != nil {
			return err
		}
		concluded, err := item.WithDecidedAt(p.now.UTC())
		if err != nil {
			return err
		}
		concluded.Status = domain.StatusResolved
		concluded.ItemVersion++
		concluded = domaintest.MustConclude(concluded)
		return tx.PutAttentionItem(p.ctx, concluded)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExternalReviewCycleCardNamesTheFinding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		action  domain.Action
		handoff bool
	}{
		{"accepted", domain.ActionAcceptRecommendedRoute, true},
		{"stopped", domain.ActionStop, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarness(t, "")
			driver := p.configureAdjudicator(t)
			_, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle")
			head := p.replay.HeadSHA

			p.scriptCleanReview(2, p.baseSHA, head)
			scriptAdjudication(t, driver, parkVerdict(findings[0].ID))
			if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
				t.Fatalf("cycle result = %#v, %v", result, err)
			}
			var card domain.AttentionItem
			if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
				var err error
				card, err = tx.GetAttentionItem(p.ctx, productionReviewItemIDForTest(p.runID, 2))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if card.Type != domain.AttentionFindingAdjudication || card.Status != domain.StatusOpen ||
				card.PRHeadSHA != head {
				t.Fatalf("adjudication card = %#v", card)
			}
			for _, want := range []string{
				string(findings[0].ID), "external finding, maintainer on review_comment/1",
				`the reviewer wrote "this leaks the handle"`,
				"Accepting fixes nothing and records no outcome",
				"a new item hands the findings to a person.",
			} {
				if !strings.Contains(card.Reason, want) {
					t.Errorf("card reason lacks %q:\n%s", want, card.Reason)
				}
			}
			if waiting := p.externalReviewEnd(t); len(waiting.reviewItems) != 0 || waiting.readyItem ||
				waiting.pending != 1 {
				t.Fatalf("waiting cycle = %#v", waiting)
			}
			if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
				t.Fatalf("waiting replay = %#v, %v", result, err)
			}
			if len(adjudicatorRequests(driver)) != 1 {
				t.Fatal("a waiting cycle adjudicated again")
			}

			p.decideAdjudicationCard(t, card, tc.action)
			if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
				t.Fatalf("decided cycle = %#v, %v", result, err)
			}
			end := p.externalReviewEnd(t)
			if end.readyItem || end.pending != 0 {
				t.Fatalf("decided cycle end = ready item %t, %d tasks pending", end.readyItem, end.pending)
			}
			if !tc.handoff {
				if len(end.reviewItems) != 0 {
					t.Fatalf("a stopped card raised %#v", end.reviewItems)
				}
				return
			}
			if len(end.reviewItems) != 1 ||
				end.reviewItems[0].ID != domain.ItemID("production-external-review-handoff-"+string(p.runID)+"-2") {
				t.Fatalf("decided cycle items = %#v", end.reviewItems)
			}
			for _, want := range []string{
				"Adjudication left a finding that is neither declined, deferred, nor fixed in this pull request.",
				`maintainer on review_comment/1: "this leaks the handle"`,
			} {
				if !strings.Contains(end.reviewItems[0].Reason, want) {
					t.Errorf("handoff item reason lacks %q:\n%s", want, end.reviewItems[0].Reason)
				}
			}
			if dispositions := p.externalDispositions(t); len(dispositions) != 0 {
				t.Fatalf("a parked finding got an outcome: %#v", dispositions)
			}
		})
	}
}

func TestExternalReviewCycleJudgesFreesideFindingsWithExternalOnes(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	driver.Script(inference.ClassifierSiteID)
	first, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle")
	head := p.replay.HeadSHA

	own := domain.Finding{
		ID: "external-cycle-own-finding", RunID: p.runID, Source: "codex_local",
		Severity: domain.FindingSeverityP2,
		Location: &domain.FindingLocation{Path: "README.md", StartLine: 1, EndLine: 1},
		Message:  "a note for later", RawText: "a note for later", CreatedAt: p.now,
	}
	p.reviewer.Script(engine.ProductionReviewInvocationID(p.runID, 2), fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.ReviewResult{
			BaseSHA: p.baseSHA, HeadSHA: head,
			CompletedAt: p.now, CompletionEvidence: productionDigest([]byte("mixed cycle findings")),
			Findings: []domain.Finding{own},
		},
	})
	scriptAdjudication(t, driver, deferVerdict(own.ID), declineVerdict(findings[0].ID))
	result, err := p.reconcileLanes()
	if err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}
	if ready := p.currentReadyItem(t); ready.ID == first.ID || ready.Status != domain.StatusOpen ||
		ready.PRHeadSHA != head {
		t.Fatalf("ready item = %#v", ready)
	}
	requests := adjudicatorRequests(driver)
	if len(requests) != 1 {
		t.Fatalf("adjudicator requests = %d, want 1", len(requests))
	}
	assertExternalFindingsFramed(t, requests[0], findings)
	if !strings.Contains(requests[0].Fields["findings"], string(own.ID)) {
		t.Fatalf("findings lacks the record's finding: %s", requests[0].Fields["findings"])
	}
	external := p.externalDispositions(t)
	if len(external) != 1 || external[0].FindingID != findings[0].ID ||
		external[0].Disposition != domain.ReviewDispositionDeclined || external[0].Round != 2 {
		t.Fatalf("external dispositions = %#v", external)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		disposition, err := tx.GetFindingDisposition(p.ctx, own.ID, 2)
		if err != nil {
			return err
		}
		if disposition.Disposition != domain.ReviewDispositionDeferred {
			t.Errorf("record finding disposition = %#v", disposition)
		}
		if _, err := tx.GetFindingDisposition(p.ctx, findings[0].ID, 2); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("external finding review disposition = %v, want none", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExternalReviewCycleEndsOnAPersonAfterAFailedFirstReview(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	_, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle")
	head := p.replay.HeadSHA

	p.scriptCleanReview(2, p.baseSHA, head)
	p.scriptCleanReview(3, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(findings[0].ID))
	p.reviewSource = &faultReviewSource{
		ReviewSource: p.reviewer, failPollAt: 1,
		failPollWith: errors.Join(exec.ErrNoResult, &exec.ReviewSourceFailure{
			Class: domain.ReviewFailureTransient, Err: errors.New("connection reset"),
		}),
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	for range 6 {
		if _, err := p.reconcileLanes(); err != nil {
			t.Fatal(err)
		}
		if end := p.externalReviewEnd(t); len(end.reviewItems) != 0 || end.readyItem {
			break
		}
		p.now = p.now.Add(2 * time.Second)
	}
	end := p.externalReviewEnd(t)
	if len(end.reviewItems) != 1 || end.readyItem || end.pending != 0 {
		t.Fatalf("cycle end = %d review items, ready item %t, %d tasks pending",
			len(end.reviewItems), end.readyItem, end.pending)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		review, err := tx.LatestReviewRecord(p.ctx, p.runID)
		if err != nil {
			return err
		}
		if review.Round != 3 || end.successor.ReviewRound != 2 {
			t.Fatalf("review round = %d under authority round %d, want 3 under 2",
				review.Round, end.successor.ReviewRound)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	item := end.reviewItems[0]
	if item.Type != domain.AttentionReviewDispute ||
		!strings.Contains(item.Reason, `maintainer on review_comment/1: "this leaks the handle"`) {
		t.Fatalf("item = %s: %s", item.Type, item.Reason)
	}
	if len(adjudicatorRequests(driver)) != 0 || len(p.externalDispositions(t)) != 0 {
		t.Fatal("a cycle whose first review is off the authority's round adjudicated")
	}
}

func TestExternalReviewOutcomesSurviveAnAllowlistEdit(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	_, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle")
	head := p.replay.HeadSHA
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(findings[0].ID))
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}
	ready := p.currentReadyItem(t)
	read := func() (domain.FindingAdjudication, []domain.ExternalFindingDisposition) {
		t.Helper()
		var adjudication domain.FindingAdjudication
		if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
			var err error
			adjudication, err = tx.GetFindingAdjudicationForRound(p.ctx, p.runID, 2)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return adjudication, p.externalDispositions(t)
	}
	adjudication, dispositions := read()
	if len(adjudication.Entries) != 1 || adjudication.Entries[0].FindingID != findings[0].ID ||
		len(dispositions) != 1 {
		t.Fatalf("round 2 = %#v, %#v", adjudication, dispositions)
	}

	p.listExternalReviewers(t)
	after, afterDispositions := read()
	if after.Digest != adjudication.Digest || len(afterDispositions) != 1 ||
		afterDispositions[0] != dispositions[0] && *afterDispositions[0].AdjudicationDigest != *dispositions[0].AdjudicationDigest {
		t.Fatalf("round 2 after the allowlist edit = %#v, %#v", after, afterDispositions)
	}
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 || result.BlockedItemsCreated != 0 {
		t.Fatalf("pass after the allowlist edit = %#v, %v", result, err)
	}
	if again := p.currentReadyItem(t); again.ID != ready.ID || again.Status != domain.StatusOpen {
		t.Fatalf("ready item after the allowlist edit = %#v", again)
	}
	if p.startExternalReview(t) {
		t.Fatal("an answered finding started a cycle after the allowlist edit")
	}
}

func TestExternalReviewCycleSkipsFindingsAnEarlierCycleAnswered(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	_, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle")
	head := p.replay.HeadSHA
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(findings[0].ID))
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 1 {
		t.Fatalf("first cycle result = %#v, %v", result, err)
	}

	later := p.leaveExternalFinding(t, 2, externalMaintainer(), head, "and this one races")
	if !p.startExternalReview(t) {
		t.Fatal("a new finding on the published head started no cycle")
	}
	if successor := p.externalReviewEnd(t).successor; successor.ExternalFindingID != later.ID ||
		successor.ReviewRound != 3 {
		t.Fatalf("second cycle authority = %#v", successor)
	}
	p.scriptCleanReview(3, p.baseSHA, head)
	scriptAdjudication(t, driver, disputeVerdict(later.ID))
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("second cycle result = %#v, %v", result, err)
	}
	requests := adjudicatorRequests(driver)
	if len(requests) != 2 {
		t.Fatalf("adjudicator requests = %d, want 2", len(requests))
	}
	assertExternalFindingsFramed(t, requests[1], []domain.Finding{later})
	if strings.Contains(requests[1].Fields["external_findings"], string(findings[0].ID)) {
		t.Fatalf("the second cycle judged an answered finding again: %s", requests[1].Fields["external_findings"])
	}
	end := p.externalReviewEnd(t)
	if len(end.reviewItems) != 1 || end.readyItem {
		t.Fatalf("second cycle end = %#v", end)
	}
	reason := end.reviewItems[0].Reason
	for _, want := range []string{
		`"and this one races"`,
		"Already answered in an earlier cycle and not judged again:",
		`maintainer on review_comment/1: "this leaks the handle"`,
	} {
		if !strings.Contains(reason, want) {
			t.Errorf("second cycle item reason lacks %q:\n%s", want, reason)
		}
	}
	if dispositions := p.externalDispositions(t); len(dispositions) != 1 ||
		dispositions[0].FindingID != findings[0].ID || dispositions[0].Round != 2 {
		t.Fatalf("external dispositions = %#v", dispositions)
	}
}

func TestExternalReviewStartsNoCycleUnderAnUnfinishedTask(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	_, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle")
	head := p.replay.HeadSHA
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(findings[0].ID))
	p.workflow = p.newEngine(t, productionCrashSeams{
		afterReady: func() error { return errors.New("injected process loss") },
	}, true)
	if _, err := p.reconcileLanes(); err == nil {
		t.Fatal("the cycle was not interrupted after its ready item")
	}
	if end := p.externalReviewEnd(t); !end.readyItem || end.pending != 1 {
		t.Fatalf("interrupted cycle = ready item %t, %d tasks pending", end.readyItem, end.pending)
	}

	later := p.leaveExternalFinding(t, 2, externalMaintainer(), head, "and this one races")
	if p.startExternalReview(t) {
		t.Fatal("a cycle started under a task that had not ended")
	}

	p.restartDurableState(t)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	if end := p.externalReviewEnd(t); !end.readyItem || end.pending != 0 || len(end.reviewItems) != 0 {
		t.Fatalf("healed cycle = %#v", end)
	}
	if !p.startExternalReview(t) {
		t.Fatal("the later finding started no cycle once the task ended")
	}
	if successor := p.externalReviewEnd(t).successor; successor.ExternalFindingID != later.ID {
		t.Fatalf("second cycle authority = %#v", successor)
	}
}

func TestExternalReviewCycleStoppedByTheReviewPolicyEndsOnAPerson(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarnessWithPolicyKeys(t, "", []domain.PolicyKey{{
		Key: "review.low_value_streak_before_attention", Value: "1",
		Provenance: domain.KeyProvenance{
			Source: domain.ProvenanceOverride,
			Digest: submissionDigest("run-production-publication", "review-low-value-streak"),
		},
	}})
	driver := p.configureAdjudicator(t)
	driver.Script(inference.ClassifierSiteID)
	_, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle")
	head := p.replay.HeadSHA
	own := domain.Finding{
		ID: "external-cycle-low-value-finding", RunID: p.runID, Source: "codex_local",
		Severity: domain.FindingSeverityP2,
		Location: &domain.FindingLocation{Path: "README.md", StartLine: 1, EndLine: 1},
		Message:  "a note for later", RawText: "a note for later", CreatedAt: p.now,
	}
	p.reviewer.Script(engine.ProductionReviewInvocationID(p.runID, 2), fake.ReviewScript{
		Outcome: fake.OutcomeComplete,
		Result: exec.ReviewResult{
			BaseSHA: p.baseSHA, HeadSHA: head,
			CompletedAt: p.now, CompletionEvidence: productionDigest([]byte("low value cycle findings")),
			Findings: []domain.Finding{own},
		},
	})
	scriptAdjudication(t, driver, deferVerdict(own.ID), declineVerdict(findings[0].ID))
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}
	end := p.externalReviewEnd(t)
	if len(end.reviewItems) != 1 || end.readyItem || end.pending != 0 {
		t.Fatalf("cycle end = %d review items, ready item %t, %d tasks pending",
			len(end.reviewItems), end.readyItem, end.pending)
	}
	item := end.reviewItems[0]
	if item.Type != domain.AttentionReviewDispute ||
		item.ID != domain.ItemID("production-external-review-handoff-"+string(p.runID)+"-2") {
		t.Fatalf("cycle item = %s %s", item.Type, item.ID)
	}
	for _, want := range []string{
		"The review policy stops this run at this round",
		`maintainer on review_comment/1: "this leaks the handle"`,
	} {
		if !strings.Contains(item.Reason, want) {
			t.Errorf("cycle item reason lacks %q:\n%s", want, item.Reason)
		}
	}
}

func TestExternalReviewCardOutlivesARestartWithoutAnAdjudicator(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	_, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle")
	p.scriptCleanReview(2, p.baseSHA, p.replay.HeadSHA)
	scriptAdjudication(t, driver, parkVerdict(findings[0].ID))
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}

	p.restartDurableState(t)
	p.judgments = nil
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("pass without an adjudicator = %#v, %v", result, err)
	}
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		card, err := tx.GetAttentionItem(p.ctx, productionReviewItemIDForTest(p.runID, 2))
		if err != nil {
			return err
		}
		if card.Type != domain.AttentionFindingAdjudication || card.Status != domain.StatusOpen {
			t.Errorf("adjudication card = %#v", card)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if waiting := p.externalReviewEnd(t); len(waiting.reviewItems) != 0 || waiting.readyItem ||
		waiting.pending != 1 {
		t.Fatalf("waiting cycle = %#v", waiting)
	}
}

func TestExternalReviewCycleNeverDismissesAnUnratedFindingAlone(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	driver := p.configureAdjudicator(t)
	p.publishReady(t)
	head := p.replay.HeadSHA
	p.listExternalReviewers(t, externalMaintainer())
	maintainer := externalMaintainer()
	finding, err := domain.NewExternalFinding(domain.ExternalFindingInput{
		RunID: p.runID, Forge: maintainer.Forge,
		ReviewerAccountID: maintainer.AccountID, ReviewerLogin: maintainer.Login,
		ThreadID: "review_comment/1", HeadSHA: head,
		Location: &domain.FindingLocation{Path: "README.md", StartLine: 1, EndLine: 1},
		Message:  "this leaks the handle", RawText: "this leaks the handle",
		CreatedAt: p.now.UTC().Add(time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if finding.Severity != "" {
		t.Fatalf("unrated finding severity = %q", finding.Severity)
	}
	if err := p.store.Write(p.ctx, func(tx *store.WriteTx) error {
		return tx.PutExternalFinding(p.ctx, finding)
	}); err != nil {
		t.Fatal(err)
	}
	if !p.startExternalReview(t) {
		t.Fatal("an admitted finding started no cycle")
	}
	p.scriptCleanReview(2, p.baseSHA, head)
	scriptAdjudication(t, driver, declineVerdict(finding.ID))
	if result, err := p.reconcileLanes(); err != nil || result.ReadyItemsCreated != 0 {
		t.Fatalf("cycle result = %#v, %v", result, err)
	}
	end := p.externalReviewEnd(t)
	if len(end.reviewItems) != 1 || end.readyItem || end.pending != 1 {
		t.Fatalf("cycle end = %d review items, ready item %t, %d tasks pending",
			len(end.reviewItems), end.readyItem, end.pending)
	}
	if item := end.reviewItems[0]; item.Type != domain.AttentionReviewDispute ||
		!strings.Contains(item.Reason, "requires a second decision") ||
		!strings.Contains(item.Reason, `maintainer on review_comment/1: "this leaks the handle"`) {
		t.Fatalf("item %s: %s", item.Type, item.Reason)
	}
	if dispositions := p.externalDispositions(t); len(dispositions) != 0 {
		t.Fatalf("an unrated finding was dismissed without a person: %#v", dispositions)
	}
	command := p.externalDisputeCommand(t, end.reviewItems[0], externalChoice(finding.ID, domain.RouteDecline))
	if _, err := p.attention.Submit(p.ctx, command); err != nil {
		t.Fatal(err)
	}
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	if decided := p.externalReviewEnd(t); !decided.readyItem || decided.pending != 0 || len(decided.reviewItems) != 0 {
		t.Fatalf("human decline did not conclude the second decision: %#v", decided)
	}
}

func TestAdjudicatedExternalReviewCycleConvergesAcrossRestarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		at                      int
		recorded, adjudications int
	}{
		{"before the judgment", 1, 0, 2},
		{"after the judgment", 2, 0, 1},
		{"before the outcomes", 3, 0, 1},
		{"after the outcomes", 4, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarness(t, "")
			driver := p.configureAdjudicator(t)
			first, findings := p.startAdjudicatedExternalReview(t, "this leaks the handle", "rename this too")
			head := p.replay.HeadSHA
			p.scriptCleanReview(2, p.baseSHA, head)
			verdicts := []adjudicatorVerdict{declineVerdict(findings[0].ID), deferVerdict(findings[1].ID)}
			scriptAdjudication(t, driver, verdicts...)
			fired := 0
			p.workflow = p.newEngine(t, productionCrashSeams{
				transitionHook: func(got engine.DurableTransition, _ engine.DurableTransitionSide) error {
					if got != engine.DurableTransitionFindingAdjudication {
						return nil
					}
					if fired++; fired == tc.at {
						return errors.New("injected process loss")
					}
					return nil
				},
			}, true)
			if _, err := p.reconcileLanes(); err == nil || fired != tc.at {
				t.Fatalf("firing %d did not interrupt the cycle (fired %d): %v", tc.at, fired, err)
			}
			if recorded := p.externalDispositions(t); len(recorded) != tc.recorded {
				t.Fatalf("outcomes at the interruption = %d, want %d", len(recorded), tc.recorded)
			}

			p.restartDurableState(t)
			p.scriptCleanReview(2, p.baseSHA, head)
			scriptAdjudication(t, driver, verdicts...)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			ready := 0
			for pass := 1; pass <= 3 && ready == 0; pass++ {
				result, err := p.reconcileLanes()
				if err != nil {
					t.Fatalf("pass %d after the restart: %v", pass, err)
				}
				ready += result.ReadyItemsCreated
			}
			if ready != 1 {
				t.Fatalf("ready items after the restart = %d, want 1", ready)
			}
			p.assertReentered(t, first, 2, p.baseSHA, head)
			if recorded := p.externalDispositions(t); len(recorded) != 2 {
				t.Fatalf("outcomes after the restart = %#v", recorded)
			}
			if got := len(adjudicatorRequests(driver)); got != tc.adjudications {
				t.Fatalf("adjudicator requests = %d, want %d", got, tc.adjudications)
			}
			if end := p.externalReviewEnd(t); len(end.reviewItems) != 0 || end.pending != 0 {
				t.Fatalf("cycle end = %#v", end)
			}
		})
	}
}
