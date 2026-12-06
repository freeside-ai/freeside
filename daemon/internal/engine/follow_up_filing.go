package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	followUpFilingFallbackTitle = "Follow up on a review finding set aside as separate work"
	followUpFilingFallbackBody  = "A review finding on this work unit was set aside as follow-up work. " +
		"Its text did not pass the issue-text screen, so it is not copied here. " +
		"Read the finding and its adjudication in the run's review record before acting on this issue."

	externalFollowUpFilingFallbackTitle = "Follow up on an external review finding set aside as separate work"
	externalFollowUpFilingFallbackBody  = "A finding a reviewer outside Freeside left on this work unit's pull request " +
		"was set aside as follow-up work. Its text did not pass the issue-text screen, so it is not copied here. " +
		"Read the finding in its review thread on the pull request before acting on this issue."

	externalFollowUpFilingTitlePrefix     = "External review finding: "
	externalFollowUpFilingTitleQuoteLimit = 160
	externalFollowUpFilingBodyQuoteLimit  = externalFindingModelTextLimit

	authoredFollowUpFilingFallbackSection = "Not drafted: the authored text for this section did not pass " +
		"the issue-text screen. Read the finding under Origin below."

	followUpFilingBatchVersion = "freeside.follow-up-filing.batch/v1"
)

var errFollowUpFilingUndeclared = errors.New("run has no work-unit declaration")

func followUpFilingBatchID(adjudication domain.Digest) domain.ProposalBatchID {
	sum := sha256.Sum256([]byte(followUpFilingBatchVersion + "\x00" + string(adjudication)))
	return domain.ProposalBatchID("batch-follow-up-filing-" + hex.EncodeToString(sum[:]))
}

func followUpFilingRefusedItemID(runID domain.RunID) domain.ItemID {
	return domain.ItemID("follow-up-filing-refused-" + string(runID))
}

func followUpFilingText(
	finding domain.Finding, entry domain.FindingAdjudicationEntry,
) (domain.ScreenedIssueText, domain.ScreenedIssueText) {
	title, body := followUpFilingDraft(finding, entry)
	fallbackTitle, fallbackBody := followUpFilingFallbackTitle, followUpFilingFallbackBody
	if finding.External != nil {
		title, body = externalFollowUpFilingDraft(finding, entry)
		fallbackTitle, fallbackBody = externalFollowUpFilingFallbackTitle, externalFollowUpFilingFallbackBody
	}
	if title == "" || publicationtext.ScreenIssueTitle(
		domain.IssueTextRulesetGitHubIssue1, title, domain.MaxFollowUpFilingTitleBytes) != nil {
		title = fallbackTitle
	}
	if body == "" || publicationtext.ScreenIssueBody(
		domain.IssueTextRulesetGitHubIssue1, body, domain.MaxFollowUpFilingBodyBytes) != nil {
		body = fallbackBody
	}
	return passedFollowUpFilingText(title), passedFollowUpFilingText(body)
}

func passedFollowUpFilingText(text string) domain.ScreenedIssueText {
	return domain.ScreenedIssueText{
		Text: text, Ruleset: domain.IssueTextRulesetGitHubIssue1, Verdict: domain.ScreeningVerdictPassed,
	}
}

func authoredFollowUpFilingText(
	finding domain.Finding, entry domain.FindingAdjudicationEntry,
	draft inference.FollowUpFilingDraft, boundIssue int,
) (domain.ScreenedIssueText, domain.ScreenedIssueText, domain.FollowUpFilingKind) {
	composedTitle, composedBody := followUpFilingText(finding, entry)
	title := composedTitle
	if strings.TrimSpace(draft.Title) != "" && publicationtext.ScreenIssueTitle(
		domain.IssueTextRulesetGitHubIssue1, draft.Title, domain.MaxFollowUpFilingTitleBytes) == nil {
		title = passedFollowUpFilingText(draft.Title)
	}
	body := renderAuthoredFollowUpFilingBody(draft, boundIssue, composedBody.Text)
	if publicationtext.ScreenIssueBody(
		domain.IssueTextRulesetGitHubIssue1, body, domain.MaxFollowUpFilingBodyBytes) != nil {
		return composedTitle, composedBody, ""
	}
	return title, passedFollowUpFilingText(body), draft.Kind
}

func renderAuthoredFollowUpFilingBody(draft inference.FollowUpFilingDraft, boundIssue int, origin string) string {
	sections := []struct{ heading, text string }{
		{"Objective", authoredFollowUpFilingSection(draft.Objective, domain.MaxFollowUpFilingObjectiveBytes)},
		{"Non-goals", authoredFollowUpFilingSection(draft.NonGoals, domain.MaxFollowUpFilingNonGoalsBytes)},
		{"Affected interfaces/contracts", authoredFollowUpFilingSection(
			draft.AffectedContracts, domain.MaxFollowUpFilingAffectedContractsBytes)},
		{"Acceptance", authoredFollowUpFilingSection(draft.Acceptance, domain.MaxFollowUpFilingAcceptanceBytes)},
		{"Scope / declared paths", authoredFollowUpFilingSection(draft.Scope, domain.MaxFollowUpFilingScopeBytes)},
		{"Dependencies", followUpFilingDependencies(boundIssue)},
		{"Origin", strings.TrimSpace(boundValidText(
			escapeFollowUpFilingHeadings(origin), domain.MaxFollowUpFilingOriginBytes))},
	}
	parts := make([]string, 0, len(sections))
	for _, section := range sections {
		parts = append(parts, "### "+section.heading+"\n\n"+section.text)
	}
	return strings.Join(parts, "\n\n")
}

func authoredFollowUpFilingSection(text string, maxBytes int) string {
	text = strings.TrimSpace(text)
	if text == "" || opensFollowUpFilingBlock(text) || publicationtext.ScreenIssueBody(
		domain.IssueTextRulesetGitHubIssue1, text, maxBytes) != nil {
		return authoredFollowUpFilingFallbackSection
	}
	return text
}

func opensFollowUpFilingBlock(text string) bool {
	if followUpFilingHTMLRe.MatchString(text) {
		return true
	}
	for _, line := range strings.Split(text, "\n") {
		if atxHeadingRe.MatchString(line) || setextUnderlineRe.MatchString(line) ||
			publicationtext.FenceOpener(line) != "" {
			return true
		}
	}
	return false
}

var (
	followUpFilingHTMLRe = regexp.MustCompile(`<[A-Za-z/!?]`)
	setextUnderlineRe    = regexp.MustCompile(`^ {0,3}(=+|-+)[ \t]*$`)
)

func escapeFollowUpFilingHeadings(text string) string {
	lines := strings.Split(text, "\n")
	var fence string
	for i, line := range lines {
		if fence != "" {
			if publicationtext.ClosesFence(line, fence) {
				fence = ""
			}
			continue
		}
		if opener := publicationtext.FenceOpener(line); opener != "" {
			fence = opener
			continue
		}
		if atxHeadingRe.MatchString(line) {
			hash := strings.IndexByte(line, '#')
			lines[i] = line[:hash] + `\` + line[hash:]
		}
	}
	return strings.Join(lines, "\n")
}

func followUpFilingDependencies(boundIssue int) string {
	if boundIssue <= 0 {
		return "none"
	}
	return fmt.Sprintf("starts-after #%d: set aside during the review of #%d; the planner confirms the relationship",
		boundIssue, boundIssue)
}

func followUpFilingDraft(finding domain.Finding, entry domain.FindingAdjudicationEntry) (string, string) {
	title := strings.TrimSpace(boundValidText(followUpFilingFirstLine(finding.Message), domain.MaxFollowUpFilingTitleBytes))
	var parts []string
	if message := strings.TrimSpace(finding.Message); message != "" {
		parts = append(parts, message)
	}
	parts = append(parts, followUpFilingContext(finding, entry)...)
	body := strings.TrimSpace(boundValidText(strings.Join(parts, "\n\n"), domain.MaxFollowUpFilingBodyBytes))
	return title, body
}

func externalFollowUpFilingDraft(finding domain.Finding, entry domain.FindingAdjudicationEntry) (string, string) {
	message := strings.TrimSpace(finding.Message)
	if message == "" {
		return "", ""
	}
	title := externalFollowUpFilingTitlePrefix +
		quotedWithin(followUpFilingFirstLine(message), externalFollowUpFilingTitleQuoteLimit)
	lead := fmt.Sprintf("A reviewer outside Freeside, %s, left this finding on the work unit's pull request. "+
		"The quoted text is the reviewer's words, cut to at most %d bytes; Freeside did not write it.",
		strconv.Quote(finding.External.ReviewerLogin), externalFollowUpFilingBodyQuoteLimit)
	parts := []string{lead, "Reviewer's words: " + quotedCodeSpan(message, externalFollowUpFilingBodyQuoteLimit)}
	parts = append(parts, followUpFilingContext(finding, entry)...)
	return title, strings.Join(parts, "\n\n")
}

func quotedCodeSpan(text string, limit int) string {
	quoted := quotedWithin(text, limit)
	longest, run := 0, 0
	for _, r := range quoted {
		if r != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	fence := strings.Repeat("`", longest+1)
	return fence + quoted + fence
}

func followUpFilingFirstLine(text string) string {
	for line := range strings.Lines(text) {
		if fields := strings.Fields(line); len(fields) > 0 {
			return strings.Join(fields, " ")
		}
	}
	return ""
}

func followUpFilingContext(finding domain.Finding, entry domain.FindingAdjudicationEntry) []string {
	var parts []string
	if finding.Location != nil {
		parts = append(parts, "Location: "+finding.Location.String())
	}
	if rationale := strings.TrimSpace(entry.Rationale); rationale != "" {
		parts = append(parts, "Adjudication rationale: "+rationale)
	}
	return parts
}

func followUpFilingRoute(kind domain.FollowUpSourceKind) domain.AdjudicationRoute {
	switch kind {
	case domain.FollowUpSourceDeferredDisposition:
		return domain.RouteDefer
	case domain.FollowUpSourceSeparateWorkVerdict:
		return domain.RouteParkSeparateWork
	}
	return ""
}

type followUpFilingEntry struct {
	ordinal int
	entry   domain.FindingAdjudicationEntry
}

func followUpFilingEntries(
	artifact domain.FindingAdjudication,
	routes map[domain.FindingID]domain.AdjudicationRoute,
	kind domain.FollowUpSourceKind,
) []followUpFilingEntry {
	route := followUpFilingRoute(kind)
	var entries []followUpFilingEntry
	for index, entry := range artifact.Entries {
		if entry.Route == route && routes[entry.FindingID] == route {
			entries = append(entries, followUpFilingEntry{ordinal: index + 1, entry: entry})
		}
	}
	return entries
}

type followUpFilingPlan struct {
	pending       []followUpFilingEntry
	handle        domain.OpaqueSubjectHandle
	policy        domain.ResolvedPolicy
	target        domain.FollowUpFilingTarget
	boundIssue    int
	declaredPaths []string
}

func planFollowUpFilings(
	ctx context.Context,
	tx *store.ReadTx,
	artifact domain.FindingAdjudication,
	entries []followUpFilingEntry,
) (followUpFilingPlan, error) {
	existing, err := tx.ListProposalBatch(ctx, followUpFilingBatchID(artifact.Digest))
	if err != nil {
		return followUpFilingPlan{}, err
	}
	proposed := make(map[int]bool, len(existing))
	for _, instance := range existing {
		proposed[instance.Admission.EmissionOrdinal] = true
	}
	var plan followUpFilingPlan
	for _, candidate := range entries {
		if proposed[candidate.ordinal] {
			continue
		}
		plan.pending = append(plan.pending, candidate)
	}
	if len(plan.pending) == 0 {
		return plan, nil
	}
	plan.handle = domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(artifact.RunID))
	declaration, policy, err := tx.ResolveProposalSubject(ctx, plan.handle)
	if errors.Is(err, store.ErrNotFound) {
		return followUpFilingPlan{}, fmt.Errorf("follow-up filing for run %q: %w",
			artifact.RunID, errFollowUpFilingUndeclared)
	}
	if err != nil {
		return followUpFilingPlan{}, err
	}
	project, err := tx.GetProject(ctx, declaration.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return followUpFilingPlan{}, fmt.Errorf("follow-up filing project %q: %w",
			declaration.ProjectID, store.ErrProjectAuthorityMissing)
	}
	if err != nil {
		return followUpFilingPlan{}, err
	}
	plan.policy, plan.declaredPaths = policy, declaration.DeclaredPaths
	if declaration.BoundIssue != nil {
		plan.boundIssue = *declaration.BoundIssue
	}
	plan.target, err = domain.DeriveFollowUpFilingTarget(project, policy)
	return plan, err
}

func (w *productionPublicationWorkflow) proposeFollowUpFilings(
	ctx context.Context,
	tx *store.WriteTx,
	projectID domain.ProjectID,
	artifact domain.FindingAdjudication,
	routes map[domain.FindingID]domain.AdjudicationRoute,
	kind domain.FollowUpSourceKind,
	drafts followUpFilingDrafts,
) error {
	entries := followUpFilingEntries(artifact, routes, kind)
	if len(entries) == 0 {
		return nil
	}
	plan, err := planFollowUpFilings(ctx, &tx.ReadTx, artifact, entries)
	if class, refused := followUpFilingRefusalClass(err); refused {
		return w.recordFollowUpFilingRefused(ctx, tx, projectID, artifact.RunID, class)
	}
	if err != nil {
		return err
	}
	fresh, duplicates, err := splitSearchedFollowUps(ctx, &tx.ReadTx, artifact, plan.pending)
	if err != nil {
		return err
	}
	plan.pending = fresh
	if err := w.allocateFollowUpFilings(ctx, tx, projectID, artifact, kind, plan, drafts); err != nil {
		return err
	}
	return w.proposeIssueComments(ctx, tx, projectID, artifact, plan, duplicates)
}

func (w *productionPublicationWorkflow) proposeSeparateWorkFilings(
	ctx context.Context,
	task productionPublicationTask,
	artifact domain.FindingAdjudication,
	routes map[domain.FindingID]domain.AdjudicationRoute,
) error {
	kind := domain.FollowUpSourceSeparateWorkVerdict
	entries := followUpFilingEntries(artifact, routes, kind)
	if len(entries) == 0 {
		return nil
	}
	drafts, err := w.prepareFollowUpFilings(ctx, task.ProjectID, artifact, routes, kind)
	if err != nil {
		return err
	}
	settled := false
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		plan, err := planFollowUpFilings(ctx, tx, artifact, entries)
		if _, refused := followUpFilingRefusalClass(err); refused {
			_, err = tx.GetAttentionItem(ctx, followUpFilingRefusedItemID(artifact.RunID))
			settled = err == nil
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
		if err != nil {
			return err
		}
		fresh, duplicates, err := splitSearchedFollowUps(ctx, tx, artifact, plan.pending)
		if err != nil || len(fresh) > 0 {
			return err
		}
		settled, err = issueCommentsSettled(ctx, tx, artifact, plan, duplicates)
		return err
	}); err != nil || settled {
		return err
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		return w.proposeFollowUpFilings(ctx, tx, task.ProjectID, artifact, routes, kind, drafts)
	})
}

func issueWorkflowsAccepted(ctx context.Context, tx *store.ReadTx, target domain.FollowUpFilingTarget) (bool, error) {
	profile, err := tx.LatestTrustProfile(ctx, target.Repo)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		return false, nil
	}
	return profile.Validate() == nil && profile.RepositoryID == target.RepositoryID &&
		profile.AllowIssueWorkflows, nil
}

func (w *productionPublicationWorkflow) allocateFollowUpFilings(
	ctx context.Context,
	tx *store.WriteTx,
	projectID domain.ProjectID,
	artifact domain.FindingAdjudication,
	kind domain.FollowUpSourceKind,
	plan followUpFilingPlan,
	drafts followUpFilingDrafts,
) error {
	if len(plan.pending) == 0 {
		return nil
	}
	batchID := followUpFilingBatchID(artifact.Digest)
	now := w.attentionCreatedAt()
	gated := domain.EffectGateOn(plan.policy, domain.WorkflowGateFollowUpFiling)
	accepted := false
	if !gated {
		var err error
		accepted, err = issueWorkflowsAccepted(ctx, &tx.ReadTx, plan.target)
		if err != nil {
			return err
		}
	}
	for _, candidate := range plan.pending {
		finding, err := tx.GetFinding(ctx, candidate.entry.FindingID)
		if err != nil {
			return err
		}
		title, body := followUpFilingText(finding, candidate.entry)
		var workKind domain.FollowUpFilingKind
		if draft, ok := drafts[candidate.entry.FindingID]; ok {
			title, body, workKind = authoredFollowUpFilingText(finding, candidate.entry, draft, plan.boundIssue)
		}
		if len(plan.target.Labels) >= domain.MaxFollowUpFilingLabels {
			workKind = ""
		}
		proposal, err := domain.NewEffectProposal(domain.EffectFollowUpFiling, domain.FollowUpFilingInput{
			SubjectHandle: plan.handle, Target: plan.target,
			Source: domain.FollowUpFilingSource{
				FindingID: candidate.entry.FindingID, AdjudicationDigest: artifact.Digest, Kind: kind,
			},
			Title: title, Body: body, Kind: workKind,
		}, plan.policy)
		if err != nil {
			return err
		}
		instance, inserted, err := tx.AllocateProposalInstance(ctx, domain.ProposalAdmissionKey{
			Source: domain.ProposalSourceRunEmission, ExportIdentity: artifact.Digest,
			EmissionOrdinal: candidate.ordinal,
		}, batchID, proposal, now)
		if errors.Is(err, domain.ErrFollowUpFilingSourceStale) {
			continue
		}
		if err != nil {
			return err
		}
		if !inserted {
			continue
		}
		if !gated && accepted {
			continue
		}
		if _, err := signet.OpenFollowUpFilingItem(ctx, tx, w.artifacts, instance.ID, now); err != nil {
			return err
		}
		if !gated {
			if err := w.recordFollowUpFilingAutonomyRefused(ctx, tx, projectID, artifact.RunID, plan.target.Repo); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *productionPublicationWorkflow) recordFollowUpFilingAutonomyRefused(
	ctx context.Context, tx *store.WriteTx, projectID domain.ProjectID, runID domain.RunID, repo string,
) error {
	return w.recordRunProposalNotice(ctx, tx, projectID, runID,
		publish.FollowUpFilingAutonomyRefusedItemID(runID), "follow_up_filing_autonomy_refused",
		publish.FollowUpFilingAutonomyRefusedReason(runID, repo))
}

func followUpFilingRefusalClass(err error) (string, bool) {
	switch {
	case errors.Is(err, errFollowUpFilingUndeclared):
		return "work_unit_undeclared", true
	case errors.Is(err, store.ErrProjectAuthorityMissing):
		return "project_missing", true
	case errors.Is(err, domain.ErrFollowUpFilingPolicyInvalid):
		return "policy_invalid", true
	}
	return "", false
}

func (w *productionPublicationWorkflow) recordFollowUpFilingRefused(
	ctx context.Context,
	tx *store.WriteTx,
	projectID domain.ProjectID,
	runID domain.RunID,
	class string,
) error {
	return w.recordRunProposalNotice(ctx, tx, projectID, runID,
		followUpFilingRefusedItemID(runID), "follow_up_filing_refused", fmt.Sprintf(
			"Follow-up issues cannot be proposed for run %s (%s). Its deferred and separate-work findings have no filing proposal.",
			runID, class))
}

func (w *productionPublicationWorkflow) recordRunProposalNotice(
	ctx context.Context,
	tx *store.WriteTx,
	projectID domain.ProjectID,
	runID domain.RunID,
	itemID domain.ItemID,
	code, reason string,
) error {
	existing, err := tx.GetAttentionItem(ctx, itemID)
	if err == nil {
		validSubject := existing.Subject.Type == domain.SubjectRun &&
			existing.Subject.ID == domain.SubjectID(runID) &&
			existing.Subject.RunID != nil && *existing.Subject.RunID == runID
		if existing.Type != domain.AttentionSystemHealth || existing.ProjectID != projectID || !validSubject {
			return fmt.Errorf("run proposal notice %q disagrees with run %q: %w",
				itemID, runID, domain.ErrParentKeyMismatch)
		}
		return nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	subject := domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID}
	names, err := tx.DisplayNamesFor(ctx, projectID, subject)
	if err != nil {
		return err
	}
	createdAt := w.attentionCreatedAt()
	advisory := domain.HealthPostureAdvisory
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: itemID, ProjectID: projectID,
		Subject: subject, Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason:            reason,
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic:  &domain.HealthDiagnostic{Code: code, Impairs: domain.ImpairedCapabilityNone},
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt, DisplayNames: names, Status: domain.StatusOpen, Posture: &advisory,
	}, w.operatorRecipes)
	if err != nil {
		return err
	}
	return tx.PutAttentionItem(ctx, item)
}
