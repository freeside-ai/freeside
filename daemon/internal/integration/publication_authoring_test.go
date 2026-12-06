package integration_test

import (
	"encoding/json"
	"errors"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/advisory"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	inferencefake "github.com/freeside-ai/freeside/daemon/internal/inference/fake"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const authoredExplainOutput = `{"title":"Authored PR title","body":"Authored body prose from the recipe v2 author.","reviewer_notes":null,"evidence_refs":[],"outcome_summary":"All required checks passed."}`

func newPublicV2MetadataHarness(t *testing.T) *productionPublicationHarness {
	t.Helper()
	metadata := productionPublicationMetadata()
	metadata.Title, metadata.Body = "", ""
	metadata.Recipe = "freeside.client-publication/v2"
	metadata.SourceIssue = "https://github.com/example/project/issues/82"
	return newAuthoredMetadataHarness(t, metadata, nil)
}

func newAuthoredMetadataHarness(
	t *testing.T, metadata engine.ProductionPublication, extraKeys []domain.PolicyKey,
) *productionPublicationHarness {
	t.Helper()
	return newAuthoredMetadataHarnessFromBase(t, newPublicationHarness(t), metadata, extraKeys, nil)
}

func newAuthoredMetadataHarnessFromBase(
	t *testing.T, base *publicationHarness, metadata engine.ProductionPublication, extraKeys []domain.PolicyKey,
	candidateFiles map[string]string,
) *productionPublicationHarness {
	t.Helper()
	p := newProductionPublicationHarnessWithMetadata(t, base, "", extraKeys, nil, candidateFiles, metadata, nil)
	declaredPaths := []string{"README.md"}
	for path := range candidateFiles {
		declaredPaths = append(declaredPaths, path)
	}
	slices.Sort(declaredPaths)
	declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
		CompletionCriterion: domain.CompletionBoundPRMerged, DeclaredPaths: declaredPaths,
	}, p.runID, p.projectID, p.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.store.WriteInternal(p.ctx, func(tx *store.InternalTx) error {
		return tx.RecordWorkUnitDeclaration(p.ctx, declaration)
	}); err != nil {
		t.Fatal(err)
	}
	p.declaration = &declaration
	return p
}

func TestPublicationAuthorOversizedRuntimeInputReasonsSurviveRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		humanGate bool
	}{
		{name: "default policy"},
		{name: "human gate", humanGate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testOversizedRuntimeInputReasonsSurviveRestart(t, tc.humanGate)
		})
	}
}

func testOversizedRuntimeInputReasonsSurviveRestart(t *testing.T, humanGate bool) {
	metadata := productionPublicationMetadata()
	metadata.Title, metadata.Body = "", ""
	metadata.Recipe = "freeside.client-publication/v2"
	metadata.SourceIssue = "https://github.com/" + fakePublicationRepo + "/issues/82"
	var keys []domain.PolicyKey
	if humanGate {
		keys = []domain.PolicyKey{{
			Key: "gates.source_issue_closure", Value: "true", Provenance: domain.KeyProvenance{
				Source: domain.ProvenanceOverride, Digest: submissionDigest("closure-gate", "policy-source"),
			},
		}}
	}
	longRules := strings.Repeat("a", 256<<10)
	base := newPublicationHarnessWithBaseFiles(t,
		[]byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}`),
		map[string]string{"AGENTS.md": longRules},
	)
	p := newAuthoredMetadataHarnessFromBase(t, base, metadata, keys, map[string]string{"AGENTS.md": "candidate rules\n"})
	p.replay = withPublicAccount(t, p, p.replay, publicAccount)
	driver := scriptPublicationSites(t, p,
		inferencefake.Script{Response: inference.Response{Output: []byte(authoredExplainOutput), ComputeUnits: 5}},
		&inferencefake.Script{Response: inference.Response{Output: []byte(`{"resolves":true}`), ComputeUnits: 1}},
	)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	prs := p.forge.PullRequests()
	if len(prs) != 1 || strings.Contains(prs[0].Body, "Closes #82") == humanGate || len(driver.Requests()) != 0 {
		t.Fatalf("oversized input: prs=%d calls=%d, want one PR, Closes only under the default, no driver calls",
			len(prs), len(driver.Requests()))
	}
	authorKey := "production-authoring/" + string(p.runID) + "/" + prs[0].HeadSHA + "/" + p.baseSHA
	keysWithReason := []string{authorKey}
	if humanGate {
		keysWithReason = append(keysWithReason, "production-closure/"+string(p.runID)+"/publish-production-"+string(p.runID))
	} else {
		assertClosureOrigin(t, p, domain.ClosureFlagOriginPolicyDefault)
	}
	assertReasons := func() {
		t.Helper()
		for _, key := range keysWithReason {
			var reason string
			if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
				entry, err := tx.GetInbox(p.ctx, key)
				if err != nil {
					return err
				}
				var row struct {
					Reason string `json:"reason"`
				}
				if err := json.Unmarshal(entry.Payload, &row); err != nil {
					return err
				}
				reason = row.Reason
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(reason, "instruction_snapshot:") || !strings.Contains(reason, "limit 262144") || strings.Contains(reason, "aaaa") {
				t.Fatalf("checkpoint %q reason = %q", key, reason)
			}
		}
	}
	assertReasons()
	p.restartDurableState(t)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	assertReasons()
	if len(driver.Requests()) != 0 {
		t.Fatal("restart called an author site after a durable input refusal")
	}
}

func TestPublicationAuthorStoresTextAndPolicyApprovedClose(t *testing.T) {
	t.Parallel()
	metadata := productionPublicationMetadata()
	metadata.Title, metadata.Body = "", ""
	metadata.Recipe = "freeside.client-publication/v2"
	metadata.SourceIssue = "https://github.com/" + fakePublicationRepo + "/issues/82"
	template, err := os.ReadFile("../publicationtext/testdata/gh-imgup-template.md")
	if err != nil {
		t.Fatal(err)
	}
	base := newPublicationHarnessWithBaseFiles(t,
		[]byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}`),
		map[string]string{".github/pull_request_template.md": string(template)},
	)
	p := newAuthoredMetadataHarnessFromBase(t, base, metadata, nil,
		map[string]string{".github/pull_request_template.md": string(template)})
	const reviewNotes = "Watch the empty-input boundary."
	const body = "## Why\n\nAuthored body prose from the recipe v2 author.\n\n## What\n\n- Handle empty input.\n\n## Review Notes\n\n" + reviewNotes
	output, err := json.Marshal(map[string]any{"title": "Authored PR title", "body": body, "reviewer_notes": nil, "evidence_refs": []string{}, "outcome_summary": "Reported checks passed."})
	if err != nil {
		t.Fatal(err)
	}
	p.replay = withPublicAccount(t, p, p.replay, publicAccount)
	driver := scriptPublicationSites(t, p,
		inferencefake.Script{Response: inference.Response{Output: output, ComputeUnits: 5}},
		&inferencefake.Script{Response: inference.Response{Output: []byte(`{"resolves":true}`), ComputeUnits: 1}},
	)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	if body := assertAuthoredMetadata(t, p); !strings.Contains(body, "Closes #82") {
		t.Fatal("publisher omitted the policy-approved close reference")
	}
	rendered := p.forge.PullRequests()[0].Body
	if strings.Count(rendered, "## Verification") != 1 || !strings.Contains(rendered, html.EscapeString(reviewNotes)) {
		t.Fatal("publisher ownership or authored Review Notes lost")
	}
	for _, request := range driver.Requests() {
		if request.Fields["pr_template"] != string(template) {
			t.Fatal("trusted template was changed before the author call")
		}
	}
	authorKey := "production-authoring/" + string(p.runID) + "/" + p.forge.PullRequests()[0].HeadSHA + "/" + p.baseSHA
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(p.ctx, authorKey)
		if err != nil {
			return err
		}
		var cp struct {
			ArtifactDigest domain.Digest `json:"artifact_digest"`
		}
		if err := json.Unmarshal(entry.Payload, &cp); err != nil {
			return err
		}
		artifact, err := tx.GetPublicationAuthoring(p.ctx, cp.ArtifactDigest)
		if err != nil {
			return err
		}
		if artifact.Body != body {
			t.Fatal("stored authoring differs from the compatible fragment")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if p.forge.PullRequests()[0].Draft || authorCallCount(driver) != 1 || proposeCallCount(driver) != 0 {
		t.Fatal("valid inputs did not reach the explain site alone and publish a ready PR")
	}
	key := "production-closure/" + string(p.runID) + "/publish-production-" + string(p.runID)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(p.ctx, key)
		if err != nil {
			return err
		}
		var checkpoint struct {
			InstanceID domain.ProposalInstanceID `json:"instance_id"`
		}
		if err := json.Unmarshal(entry.Payload, &checkpoint); err != nil {
			return err
		}
		approval, err := tx.ClosureApprovalForInstance(p.ctx, checkpoint.InstanceID)
		if err != nil {
			return err
		}
		if approval == nil || approval.Actor != domain.ClosureApprovalActorPolicy {
			t.Fatalf("closure approval = %+v, want policy actor", approval)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClientSubmissionPublishesPolicyApprovedClose(t *testing.T) {
	t.Parallel()
	source := engine.ProductionPublication{SourceIssue: "https://github.com/" + fakePublicationRepo + "/issues/82"}
	p := newProductionPublicationHarnessWithMetadata(t, newPublicationHarness(t), "", nil, nil, nil, source, nil, "")
	output, err := json.Marshal(map[string]any{
		"title": "Authored PR title", "body": "## Why\n\nAuthored body prose.\n\n## What\n\n- Handle empty input.",
		"reviewer_notes": nil, "evidence_refs": []string{}, "outcome_summary": "Reported checks passed.",
	})
	if err != nil {
		t.Fatal(err)
	}
	p.replay = withPublicAccount(t, p, p.replay, publicAccount)
	scriptPublicationSites(t, p,
		inferencefake.Script{Response: inference.Response{Output: output, ComputeUnits: 5}},
		&inferencefake.Script{Response: inference.Response{Output: []byte(`{"resolves":true}`), ComputeUnits: 1}},
	)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	prs := p.forge.PullRequests()
	if len(prs) != 1 || !strings.Contains(prs[0].Body, "Closes #82") {
		t.Fatalf("client submission did not publish the policy-approved close reference: %d PRs", len(prs))
	}
	key := "production-closure/" + string(p.runID) + "/publish-production-" + string(p.runID)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(p.ctx, key)
		if err != nil {
			return err
		}
		var checkpoint struct {
			HasProposal bool                      `json:"has_proposal"`
			InstanceID  domain.ProposalInstanceID `json:"instance_id"`
		}
		if err := json.Unmarshal(entry.Payload, &checkpoint); err != nil {
			return err
		}
		if !checkpoint.HasProposal {
			t.Fatal("closure checkpoint recorded no proposal")
		}
		approval, err := tx.ClosureApprovalForInstance(p.ctx, checkpoint.InstanceID)
		if err != nil {
			return err
		}
		if approval == nil || approval.Actor != domain.ClosureApprovalActorPolicy {
			t.Fatalf("closure approval = %+v, want policy actor", approval)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type cliPublicationSubmission struct {
	workUnit bool
}

func submitCLIForPublication(t *testing.T, h *publicationHarness, project domain.ProjectID, source string, keys []domain.PolicyKey, submissionID string) domain.RunID {
	t.Helper()
	publication := engine.ProductionPublication{
		Recipe: "freeside.client-publication/v2", SourceIssue: source,
		CommitAuthor: productionPublicationMetadata().CommitAuthor,
	}
	publicationBytes, err := json.Marshal(publication)
	if err != nil {
		t.Fatal(err)
	}
	sourceDigest := productionDigest([]byte(source))
	putProductionBlob(t, h, sourceDigest, []byte(source))
	keysDigest, err := (domain.ResolvedPolicy{Keys: keys}).ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	var (
		workUnit       *domain.WorkUnitDeclarationInput
		workUnitDigest domain.Digest
	)
	if h.cliSubmission.workUnit {
		workUnit = &domain.WorkUnitDeclarationInput{
			CompletionCriterion: domain.CompletionBoundPRMerged, DeclaredPaths: engine.DeclaredPathScope(keys),
		}
		workUnitDigest = productionDigest([]byte(`{"completion_criterion":"` + string(domain.CompletionBoundPRMerged) + `"}`))
	}
	identity := "cli:" + submissionID
	implementationRunID := engine.ManualSubmissionRunID(
		identity, project, sourceDigest, keysDigest, productionDigest(publicationBytes), workUnitDigest)
	specificationRunID, err := engine.SpecificationRunIDForImplementation(implementationRunID)
	if err != nil {
		t.Fatal(err)
	}
	campaignID, err := engine.ProductionCampaignIDForImplementation(implementationRunID)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := domain.NewResolvedPolicy(specificationRunID, keys)
	if err != nil {
		t.Fatal(err)
	}
	policyBytes, err := json.Marshal(resolved.Keys)
	if err != nil {
		t.Fatal(err)
	}
	putProductionBlob(t, h, resolved.Digest, policyBytes)
	sourceArtifact, err := engine.SubmissionArtifact(
		domain.ArtifactKindSpecification, sourceDigest, domain.EvidenceMediaTextMarkdown, int64(len(source)))
	if err != nil {
		t.Fatal(err)
	}
	policyArtifact, err := engine.SubmissionArtifact(
		domain.ArtifactKindPolicy, resolved.Digest, domain.EvidenceMediaApplicationJSON, int64(len(policyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.Write(h.ctx, func(tx *store.WriteTx) error {
		if err := engine.RegisterSubmissionArtifact(h.ctx, tx, sourceArtifact); err != nil {
			return err
		}
		if err := engine.RegisterSubmissionArtifact(h.ctx, tx, policyArtifact); err != nil {
			return err
		}
		_, err := engine.SubmitSpecificationRunTx(h.ctx, tx, engine.SpecificationRunSpec{
			ManualSubmission: &domain.ManualSubmission{
				Identity: identity, ProjectID: project, SourceArtifactID: sourceArtifact.ID, SourceDigest: sourceDigest,
				RequestDigest: productionDigest([]byte(identity)), ImplementationRunID: implementationRunID,
			},
			SpecificationRunID: specificationRunID, ImplementationRunID: implementationRunID,
			ProjectID: project, SourceArtifactID: sourceArtifact.ID, SourceBytes: []byte(source),
			PolicyArtifactID: policyArtifact.ID, ResolvedPolicy: resolved, Publication: publication,
			PublicationDigest: productionDigest(publicationBytes),
			WorkUnit:          workUnit, CampaignID: campaignID, AttemptNumber: 1,
		}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return specificationRunID
}

func TestCLISubmissionPublishesDeclaredSourceIssue(t *testing.T) {
	t.Parallel()
	const issue = "https://github.com/" + fakePublicationRepo + "/issues/82"
	for _, tc := range []struct {
		name     string
		workUnit bool
		lead     string
	}{
		{"work-unit declaration", true, "Closes #82\n"},
		{"no declaration", false, "Source issue: " + issue + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPublicationHarness(t)
			h.cliSubmission = &cliPublicationSubmission{workUnit: tc.workUnit}
			p := newProductionPublicationHarnessWithMetadata(t, h, "", nil, nil, nil,
				engine.ProductionPublication{SourceIssue: issue}, nil, "", "publication")
			p.replay = withPublicAccount(t, p, p.replay, publicAccount)
			scriptPublicationSites(t, p,
				inferencefake.Script{Response: inference.Response{Output: []byte(authoredExplainOutput), ComputeUnits: 5}},
				&inferencefake.Script{Response: inference.Response{Output: []byte(`{"resolves":true}`), ComputeUnits: 1}},
			)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			p.startAndRecordExport(t)
			if _, err := p.reconcileLanes(); err != nil {
				t.Fatal(err)
			}
			prs := p.forge.PullRequests()
			lead := "<!-- " + publicationtext.SourceReferenceMarkerName + " -->\n\n" + tc.lead
			if len(prs) != 1 || prs[0].Draft || !strings.HasPrefix(prs[0].Body, lead) {
				t.Fatalf("CLI submission PRs = %+v, want one ready PR led by %q", prs, tc.lead)
			}
			if !tc.workUnit && (strings.Contains(prs[0].Body, "Closes #82") || strings.Contains(prs[0].Body, "Refs #82")) {
				t.Fatal("undeclared CLI submission published a closing or tracking reference")
			}
			if waits := pendingClosureWaits(t, p); len(waits) != 0 {
				t.Fatalf("pending closure waits = %d, want 0", len(waits))
			}
			key := "production-closure/" + string(p.runID) + "/publish-production-" + string(p.runID)
			if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
				submission, err := tx.GetManualSubmission(p.ctx, "cli:publication")
				if err != nil {
					return err
				}
				if submission.ImplementationRunID != p.runID {
					t.Fatalf("published run %q is not the CLI submission's %q", p.runID, submission.ImplementationRunID)
				}
				entry, err := tx.GetInbox(p.ctx, key)
				if err != nil {
					return err
				}
				var checkpoint struct {
					HasProposal bool `json:"has_proposal"`
				}
				if err := json.Unmarshal(entry.Payload, &checkpoint); err != nil {
					return err
				}
				if checkpoint.HasProposal != tc.workUnit {
					t.Fatalf("closure proposal recorded = %t, want %t", checkpoint.HasProposal, tc.workUnit)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPublicationAuthorScreenFailureKeepsIndependentClosure(t *testing.T) {
	secret := "ghp_" + strings.Repeat("x", 36)
	for _, tc := range []struct {
		name, body, reason string
		providerErr        error
	}{
		{"closing directive", "Closes #82", "publication author body: message_rules", nil},
		{"provider error", "", "author returned a fallback", errors.New(secret)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			metadata := productionPublicationMetadata()
			metadata.Title, metadata.Body = "", ""
			metadata.Recipe = "freeside.client-publication/v2"
			metadata.SourceIssue = "https://github.com/" + fakePublicationRepo + "/issues/82"
			p := newAuthoredMetadataHarness(t, metadata, nil)
			p.replay = withPublicAccount(t, p, p.replay, publicAccount)
			output, err := json.Marshal(map[string]any{"title": "Authored PR title", "body": tc.body, "reviewer_notes": nil, "evidence_refs": []string{}, "outcome_summary": "Done"})
			if err != nil {
				t.Fatal(err)
			}
			driver := scriptPublicationSites(t, p,
				inferencefake.Script{Response: inference.Response{Output: output, ComputeUnits: 5}, Err: tc.providerErr},
				&inferencefake.Script{Response: inference.Response{Output: []byte(`{"resolves":true}`), ComputeUnits: 1}},
			)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			p.startAndRecordExport(t)
			if _, err := p.reconcileLanes(); err != nil {
				t.Fatal(err)
			}
			prs := p.forge.PullRequests()
			if len(prs) != 1 || !strings.Contains(prs[0].Body, "## Agent-reported implementation (claim)") ||
				!strings.Contains(prs[0].Body, "Closes #82") || authorCallCount(driver) != 1 || proposeCallCount(driver) != 0 {
				t.Fatalf("screen fallback suppressed separately approved closure: prs=%d calls=%d", len(prs), len(driver.Requests()))
			}
			authorKey := "production-authoring/" + string(p.runID) + "/" + prs[0].HeadSHA + "/" + p.baseSHA
			assertCheckpoint := func() {
				t.Helper()
				if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
					entry, err := tx.GetInbox(p.ctx, authorKey)
					if err != nil {
						return err
					}
					var cp struct {
						Fallback       bool   `json:"fallback"`
						Reason         string `json:"reason"`
						ArtifactDigest string `json:"artifact_digest"`
					}
					if err := json.Unmarshal(entry.Payload, &cp); err != nil {
						return err
					}
					if !cp.Fallback || cp.ArtifactDigest != "" || cp.Reason != tc.reason {
						t.Fatalf("unexpected durable refusal: %+v", cp)
					}
					if strings.Contains(string(entry.Payload), secret) {
						t.Fatal("checkpoint retained a secret")
					}
					closure, err := tx.GetInbox(p.ctx, "production-closure/"+string(p.runID)+"/publish-production-"+string(p.runID))
					if err != nil {
						return err
					}
					var row struct {
						InstanceID domain.ProposalInstanceID `json:"instance_id"`
					}
					if err := json.Unmarshal(closure.Payload, &row); err != nil {
						return err
					}
					approval, err := tx.ClosureApprovalForInstance(p.ctx, row.InstanceID)
					if err != nil {
						return err
					}
					if approval == nil || approval.Actor != domain.ClosureApprovalActorPolicy {
						t.Fatal("independent policy approval missing")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			assertCheckpoint()
			p.restartDurableState(t)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			if _, err := p.reconcileLanes(); err != nil {
				t.Fatal(err)
			}
			assertCheckpoint()
			if len(driver.Requests()) != 1 || p.forge.PullRequests()[0].Body != prs[0].Body {
				t.Fatal("restart re-authored or changed the fallback")
			}
		})
	}
}

func scriptPublicationAuthor(t *testing.T, p *productionPublicationHarness, script inferencefake.Script) *inferencefake.Driver {
	t.Helper()
	return scriptPublicationSites(t, p, script, nil)
}

func scriptPublicationSites(
	t *testing.T, p *productionPublicationHarness, explain inferencefake.Script, propose *inferencefake.Script,
) *inferencefake.Driver {
	t.Helper()
	driver := inferencefake.New()
	driver.Script(inference.PublicationAuthorExplainSiteID, explain)
	advisoryStore, err := advisory.Open(
		filepath.Join(t.TempDir(), "advisory.json"), 20, 16<<10,
		advisory.WithClock(func() time.Time { return p.now }),
	)
	if err != nil {
		t.Fatal(err)
	}
	limits := inference.Limits{Calls: 10, ComputeUnits: 100_000, AttentionItems: 10, Starvation: time.Hour}
	budget := inference.Budget{
		Window: time.Hour, Site: limits, Project: limits, Global: limits,
		MaxCallsPerRoot: 10, MaxStarvationPerRoot: time.Hour,
	}
	sites := []inference.Site{inference.PublicationAuthorExplainSite(budget)}
	if propose != nil {
		driver.Script(inference.PublicationAuthorProposeSiteID, *propose)
		sites = append(sites, inference.PublicationAuthorProposeSite(budget))
	}
	client, err := inference.New(inference.Config{
		StatePath: filepath.Join(t.TempDir(), "ledger.json"),
		Roles:     inferencefake.Roles{Provider: "fake", Model: "author", Driver: driver},
		Sites:     sites,
		Advisory:  advisoryStore, Now: func() time.Time { return p.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	p.judgments = client
	return driver
}

func authorCallCount(d *inferencefake.Driver) int {
	return siteCallCount(d, inference.PublicationAuthorExplainSiteID)
}

func proposeCallCount(d *inferencefake.Driver) int {
	return siteCallCount(d, inference.PublicationAuthorProposeSiteID)
}

func siteCallCount(d *inferencefake.Driver, site string) int {
	n := 0
	for _, req := range d.Requests() {
		if req.SiteID == site {
			n++
		}
	}
	return n
}

func assertClosureOrigin(t *testing.T, p *productionPublicationHarness, origin domain.ClosureFlagOrigin) {
	t.Helper()
	key := "production-closure/" + string(p.runID) + "/publish-production-" + string(p.runID)
	if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(p.ctx, key)
		if err != nil {
			return err
		}
		var row struct {
			HasProposal bool                     `json:"has_proposal"`
			Origin      domain.ClosureFlagOrigin `json:"origin"`
			Reason      string                   `json:"reason"`
		}
		if err := json.Unmarshal(entry.Payload, &row); err != nil {
			return err
		}
		if !row.HasProposal || row.Origin != origin || row.Reason != "" {
			t.Fatalf("closure checkpoint = %+v, want a %q proposal with no cause", row, origin)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func assertAuthoredMetadata(t *testing.T, p *productionPublicationHarness) string {
	t.Helper()
	return assertAuthoredMetadataFor(t, p, "freeside.client-publication/v2")
}

func assertAuthoredMetadataFor(t *testing.T, p *productionPublicationHarness, recipe string) string {
	t.Helper()
	if refs, count := p.forge.Counts(); refs != 1 || count != 1 {
		t.Fatalf("effects: refs=%d PRs=%d", refs, count)
	}
	prs := p.forge.PullRequests()
	if prs[0].Title != "Authored PR title" {
		t.Fatalf("title = %q", prs[0].Title)
	}
	body := prs[0].Body
	for _, want := range []string{
		"Authored body prose from the recipe v2 author.",
		"## Verification", "<!-- freeside:publication-identity=",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q", want)
		}
	}
	footer := recipe == "freeside.client-publication/v2" || recipe == "freeside.intake-publication/v1"
	if strings.Contains(body, "Produced by the") != footer {
		t.Fatalf("recipe %s: producer footer present = %t, want %t", recipe, !footer, footer)
	}
	if strings.Contains(body, "## Agent-reported implementation (claim)") {
		t.Fatal("recipe v2 render fell back to the v1 claim")
	}
	if strings.Contains(body, "Private operational context") {
		t.Fatal("body leaked forbidden content")
	}
	return body
}

func TestPublicationAuthorStoresAndReplays(t *testing.T) {
	t.Parallel()
	p := newPublicV2MetadataHarness(t)
	p.replay = withPublicAccount(t, p, p.replay, publicAccount)
	driver := scriptPublicationAuthor(t, p, inferencefake.Script{Response: inference.Response{
		Output: []byte(authoredExplainOutput), ComputeUnits: 5,
	}})
	p.workflow = p.newEngine(t, productionCrashSeams{afterReady: func() error {
		return errors.New("interrupt after ready")
	}}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err == nil {
		t.Fatal("ready crash seam did not fire")
	}
	want := assertAuthoredMetadata(t, p)
	if got := authorCallCount(driver); got != 1 {
		t.Fatalf("author call count after first publication = %d", got)
	}

	p.forge.Mu.Lock()
	p.forge.PRs[0].Title = "external title"
	p.forge.PRs[0].Body = strings.Replace(p.forge.PRs[0].Body, "Authored body prose", "Externally changed prose", 1)
	p.forge.Mu.Unlock()
	p.restartDurableState(t)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	if got := assertAuthoredMetadata(t, p); got != want {
		t.Fatal("drift repair changed the authored rendering")
	}
	if got := authorCallCount(driver); got != 1 {
		t.Fatalf("author called again on drift repair: count = %d", got)
	}
}

func TestPublicationAuthorReplayToleratesVisibilityReadFailure(t *testing.T) {
	t.Parallel()
	p := newPublicV2MetadataHarness(t)
	p.replay = withPublicAccount(t, p, p.replay, publicAccount)
	scriptPublicationAuthor(t, p, inferencefake.Script{Response: inference.Response{
		Output: []byte(authoredExplainOutput), ComputeUnits: 5,
	}})
	p.workflow = p.newEngine(t, productionCrashSeams{afterReady: func() error {
		return errors.New("interrupt after ready")
	}}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err == nil {
		t.Fatal("ready crash seam did not fire")
	}
	want := assertAuthoredMetadata(t, p)

	p.forge.Mu.Lock()
	p.forge.PRs[0].Body = strings.Replace(p.forge.PRs[0].Body, "Authored body prose", "Externally changed prose", 1)
	p.forge.FailRepoRead = true
	p.forge.Mu.Unlock()
	p.restartDurableState(t)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	if got := assertAuthoredMetadata(t, p); got != want {
		t.Fatal("transient visibility read failure flipped the authored rendering")
	}
}

func TestPublicationAuthorFallsBackToV1(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unavailable", "screen failure", "multiline title"} {
		t.Run(mode, func(t *testing.T) {
			p := newPublicV2MetadataHarness(t)
			p.replay = withPublicAccount(t, p, p.replay, publicAccount)
			var script inferencefake.Script
			switch mode {
			case "unavailable":
				script = inferencefake.Script{Err: errors.New("provider unavailable")}
			case "screen failure":
				script = inferencefake.Script{Response: inference.Response{
					Output:       []byte(`{"title":"Authored PR title","body":"Body prose. Closes #82 on merge.","reviewer_notes":null,"evidence_refs":[],"outcome_summary":"Done."}`),
					ComputeUnits: 5,
				}}
			case "multiline title":
				script = inferencefake.Script{Response: inference.Response{
					Output:       []byte(`{"title":"Authored PR title\nsecond line","body":"Authored body prose from the recipe v2 author.","reviewer_notes":null,"evidence_refs":[],"outcome_summary":"All required checks passed."}`),
					ComputeUnits: 5,
				}}
			}
			driver := scriptPublicationAuthor(t, p, script)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			p.startAndRecordExport(t)
			if _, err := p.reconcileLanes(); err != nil {
				t.Fatal(err)
			}
			want := assertPublicMetadata(t, p)
			calls := authorCallCount(driver)
			if calls != 1 {
				t.Fatalf("author calls = %d, want 1", calls)
			}
			p.restartDurableState(t)
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			if _, err := p.reconcileLanes(); err != nil {
				t.Fatal(err)
			}
			if got := assertPublicMetadata(t, p); got != want {
				t.Fatal("retry after fallback changed the v1 rendering")
			}
			if got := authorCallCount(driver); got != calls {
				t.Fatalf("author re-called after recorded fallback: %d then %d", calls, got)
			}
		})
	}
}

func TestPublicationAuthorTargetClassOpens(t *testing.T) {
	t.Parallel()
	p := newPublicV2MetadataHarness(t)
	p.replay = withPublicAccount(t, p, p.replay, publicAccount)
	p.forge.Mu.Lock()
	p.forge.Visibility = "private"
	p.forge.Mu.Unlock()
	scriptPublicationAuthor(t, p, inferencefake.Script{Response: inference.Response{
		Output: []byte(authoredExplainOutput), ComputeUnits: 5,
	}})
	p.workflow = p.newEngine(t, productionCrashSeams{afterReady: func() error {
		return errors.New("interrupt after ready")
	}}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err == nil {
		t.Fatal("ready crash seam did not fire")
	}
	assertAuthoredMetadata(t, p)

	p.forge.Mu.Lock()
	p.forge.Visibility = "public"
	p.forge.Mu.Unlock()
	p.restartDurableState(t)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	assertPublicMetadata(t, p)
}

func TestPublicationAuthorFailsClosedOnUnknownVisibility(t *testing.T) {
	t.Parallel()
	p := newPublicV2MetadataHarness(t)
	p.replay = withPublicAccount(t, p, p.replay, publicAccount)
	p.forge.Mu.Lock()
	p.forge.Visibility = "private"
	p.forge.Mu.Unlock()
	scriptPublicationAuthor(t, p, inferencefake.Script{Response: inference.Response{
		Output: []byte(authoredExplainOutput), ComputeUnits: 5,
	}})
	p.workflow = p.newEngine(t, productionCrashSeams{afterReady: func() error {
		return errors.New("interrupt after ready")
	}}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err == nil {
		t.Fatal("ready crash seam did not fire")
	}
	assertAuthoredMetadata(t, p)

	p.forge.Mu.Lock()
	p.forge.FailRepoRead = true
	p.forge.Mu.Unlock()
	p.restartDurableState(t)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if _, err := p.reconcileLanes(); err != nil {
		t.Fatal(err)
	}
	assertPublicMetadata(t, p)
}
