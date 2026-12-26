package publish

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/keyedrun"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	followUpFilingAttemptBound     = 3
	followUpFilingRateWindow       = 24 * time.Hour
	followUpFilingListingBound     = 3
	followUpFilingClockSkew        = 5 * time.Minute
	followUpFilingStallNoticeAfter = 15 * time.Minute
	followUpFilingRetryBackoff     = time.Minute
)

const (
	followUpFilingAmbiguousCode       = "follow_up_filing_ambiguous"
	followUpFilingRefusedCode         = "follow_up_filing_refused"
	followUpFilingCappedCode          = "follow_up_filing_capped"
	followUpFilingWaitingCode         = "follow_up_filing_waiting"
	followUpFilingStalledCode         = "follow_up_filing_stalled"
	followUpFilingUnreadableCode      = "follow_up_filing_unreadable"
	followUpFilingFiledCode           = "follow_up_filing_filed"
	followUpFilingAutonomyRefusedCode = "follow_up_filing_autonomy_refused"
)

type FollowUpFilingCardOpener func(
	ctx context.Context, tx *store.WriteTx, instanceID domain.ProposalInstanceID, now time.Time,
) error

type FollowUpFilingIdentitySource interface {
	Resolve(ctx context.Context, repo string) (AppBotIdentity, error)
}

type FollowUpFiler struct {
	store    *store.Store
	forge    *forge
	identity FollowUpFilingIdentitySource
	auditor  WorkflowAuditor
	openCard FollowUpFilingCardOpener
	now      func() time.Time
	wake     chan struct{}

	repositories keyedrun.Group[int64]
	failures     *proposalFailures
	notices      *proposalNotices
}

var transientFilingNoticeCodes = []string{
	followUpFilingWaitingCode, followUpFilingStalledCode, followUpFilingUnreadableCode,
}

const followUpFilingItemPrefix = "follow-up-filing/"

func NewFollowUpFiler(
	s *store.Store, tokens TokenSource, client *http.Client, baseURL string,
	identity FollowUpFilingIdentitySource, auditor WorkflowAuditor,
	openCard FollowUpFilingCardOpener, now func() time.Time,
) (*FollowUpFiler, error) {
	if s == nil || tokens == nil || client == nil || strings.TrimSpace(baseURL) == "" ||
		identity == nil || auditor == nil || openCard == nil || now == nil {
		return nil, errors.New("follow-up filer: nil or empty dependency")
	}
	return &FollowUpFiler{
		store: s, forge: newForge(tokens, client, strings.TrimRight(baseURL, "/")),
		identity: identity, auditor: auditor, openCard: openCard, now: now, wake: make(chan struct{}, 1),
		failures: newProposalFailures(),
		notices: newProposalNotices(followUpFilingItemPrefix, transientFilingNoticeCodes,
			"Resolved when the condition holding the follow-up filing cleared.", now),
	}, nil
}

func (f *FollowUpFiler) Wake() {
	if f == nil {
		return
	}
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *FollowUpFiler) Run(ctx context.Context, interval time.Duration, report func(error)) error {
	if interval <= 0 {
		return errors.New("follow-up filer: sweep interval is not positive")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var passes sync.WaitGroup
	defer passes.Wait()
	for {
		passes.Go(func() {
			if err := f.Pass(ctx); err != nil && ctx.Err() == nil && report != nil {
				report(err)
			}
		})
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-f.wake:
		}
	}
}

func (f *FollowUpFiler) Pass(ctx context.Context) error {
	filings, pending, unreadable, err := f.discover(ctx)
	if err != nil {
		return fmt.Errorf("follow-up filing: %w", err)
	}
	present := map[domain.ProposalInstanceID]bool{}
	for _, ref := range unreadable {
		present[ref.instanceID] = true
	}
	for _, filing := range filings {
		present[filing.instanceID] = true
	}
	for _, p := range pending {
		present[p.instanceID] = true
	}
	f.notices.startPass(present)
	var errs []error
	for _, ref := range unreadable {
		f.notices.begin(ref.instanceID)
		errs = append(errs, f.reportUnreadable(ctx, ref.filingRef, ref.err))
		f.notices.finish(ref.instanceID)
	}
	type repositoryWork struct {
		repositoryID int64
		approved     *approvedFiling
		pending      *pendingFiling
	}
	work := make([]repositoryWork, 0, len(pending)+len(filings))
	for i := range pending {
		work = append(work, repositoryWork{repositoryID: pending[i].repositoryID, pending: &pending[i]})
	}
	for i := range filings {
		work = append(work, repositoryWork{repositoryID: filings[i].repositoryID, approved: &filings[i]})
	}
	parts := keyedrun.Partition(work, func(item repositoryWork) int64 { return item.repositoryID })
	errs = append(errs, keyedrun.Run(&f.repositories, parts, func(items []repositoryWork) error {
		var repoPending []pendingFiling
		var repoFilings []approvedFiling
		for _, item := range items {
			if item.pending != nil {
				repoPending = append(repoPending, *item.pending)
			} else if item.approved != nil {
				repoFilings = append(repoFilings, *item.approved)
			}
		}
		return f.driveRepository(ctx, repoPending, repoFilings, filings)
	}))
	if ctx.Err() != nil {
		return errors.Join(append(errs, ctx.Err())...)
	}
	errs = append(errs, f.notices.resolveCleared(ctx, f.store))
	return errors.Join(errs...)
}

func (f *FollowUpFiler) driveRepository(
	ctx context.Context, pending []pendingFiling, filings, all []approvedFiling,
) error {
	var errs []error
	allForRepo := all
	if len(pending) > 0 {
		allForRepo = slices.Clone(all)
		for _, p := range pending {
			allForRepo = append(allForRepo, approvedFiling{
				filingRef: p.filingRef, handle: p.handle, repositoryID: p.repositoryID, createdAt: p.createdAt,
			})
		}
	}
	minutes := int(followUpFilingStallNoticeAfter.Minutes())
	for _, p := range pending {
		if ctx.Err() != nil {
			return errors.Join(errs...)
		}
		f.notices.begin(p.instanceID)
		approved, err := f.evaluatePending(ctx, p)
		if err == nil {
			f.failures.passed(p.instanceID)
		} else {
			errs = append(errs, fmt.Errorf("follow-up filing %q: %w", p.instanceID, err))
			if ctx.Err() == nil && !errors.Is(err, errFollowUpFilingUnreadable) {
				errs = append(errs, f.noteStall(ctx, p.filingRef, pendingFilingStallReason(p.instanceID, minutes)))
			}
		}
		f.notices.finish(p.instanceID)
		if approved != nil {
			filings = append(filings, *approved)
		}
	}
	if len(pending) > 0 && len(filings) > 1 {
		slices.SortFunc(filings, func(a, b approvedFiling) int {
			return cmp.Or(a.createdAt.Compare(b.createdAt), cmp.Compare(a.instanceID, b.instanceID))
		})
	}
	for _, filing := range filings {
		if ctx.Err() != nil {
			return errors.Join(errs...)
		}
		f.notices.begin(filing.instanceID)
		hasIntent, err := f.drive(ctx, filing, allForRepo)
		if err == nil {
			f.failures.passed(filing.instanceID)
		} else {
			errs = append(errs, fmt.Errorf("follow-up filing %q: %w", filing.instanceID, err))
			if ctx.Err() == nil && !errors.Is(err, errFollowUpFilingUnreadable) {
				errs = append(errs, f.noteStall(ctx, filing.filingRef, approvedFilingStallReason(filing.instanceID, minutes, hasIntent)))
			}
		}
		f.notices.finish(filing.instanceID)
	}
	return errors.Join(errs...)
}

func (f *FollowUpFiler) evaluatePending(ctx context.Context, p pendingFiling) (*approvedFiling, error) {
	fenceErr := f.store.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireRunWorkflowOpen(ctx, p.runID)
	})
	if errors.Is(fenceErr, store.ErrTaskWorkflowClosed) {
		return nil, nil
	}
	if fenceErr != nil {
		return nil, fenceErr
	}
	repo, err := parseRepo(p.repo)
	if err != nil {
		return nil, f.refusePendingAutonomy(ctx, p)
	}
	liveRepoID, defaultBranch, err := f.forge.getRepositoryDefaultBranch(ctx, repo)
	if err != nil {
		var precondition *filingPreconditionError
		if errors.As(classifyTargetError(err), &precondition) {
			return nil, f.refusePendingAutonomy(ctx, p)
		}
		return nil, err
	}
	if liveRepoID != p.repositoryID {
		return nil, f.refusePendingAutonomy(ctx, p)
	}
	refusal, err := f.recheckWorkflows(ctx, p.repo, p.repositoryID, defaultBranch)
	if err != nil {
		return nil, err
	}
	if refusal != "" {
		return nil, f.refusePendingAutonomy(ctx, p)
	}
	err = f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordPolicyFollowUpFilingApproval(ctx, p.instanceID, f.now())
	})
	switch {
	case errors.Is(err, store.ErrTaskWorkflowClosed),
		errors.Is(err, store.ErrFollowUpFilingApprovalActorConflict),
		errors.Is(err, store.ErrFollowUpFilingGateOn),
		errors.Is(err, domain.ErrFollowUpFilingSourceStale):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return &approvedFiling{
		filingRef: p.filingRef, handle: p.handle, repositoryID: p.repositoryID, createdAt: p.createdAt,
	}, nil
}

func (f *FollowUpFiler) refusePendingAutonomy(ctx context.Context, p pendingFiling) error {
	err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RequireProposalWorkflowOpen(ctx, p.instanceID); err != nil {
			return err
		}
		if err := tx.RequireFollowUpFilingSourceCurrent(ctx, p.instanceID); err != nil {
			return err
		}
		if err := f.openCard(ctx, tx, p.instanceID, f.now()); err != nil {
			return err
		}
		return f.recordAutonomyRefused(ctx, tx, p.projectID, p.runID, p.repo)
	})
	if errors.Is(err, store.ErrTaskWorkflowClosed) ||
		errors.Is(err, domain.ErrFollowUpFilingSourceStale) ||
		errors.Is(err, store.ErrFollowUpFilingApprovalActorConflict) {
		return nil
	}
	return err
}

func FollowUpFilingAutonomyRefusedItemID(runID domain.RunID) domain.ItemID {
	return domain.ItemID("follow-up-filing-autonomy-refused-" + string(runID))
}

func FollowUpFilingAutonomyRefusedReason(runID domain.RunID, repo string) string {
	return fmt.Sprintf(
		"A follow-up issue for run %s waits for your approval, although gates.follow_up_filing is off. Freeside files one without a card only when it can read and verify %s and the repository's trust profile accepts its current audited issues workflows, which an issue Freeside opens would start. Every filing that did not meet that has its card.",
		runID, repo)
}

func (f *FollowUpFiler) recordAutonomyRefused(
	ctx context.Context, tx *store.WriteTx, projectID domain.ProjectID, runID domain.RunID, repo string,
) error {
	itemID := FollowUpFilingAutonomyRefusedItemID(runID)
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
	createdAt := f.now().UTC()
	advisory := domain.HealthPostureAdvisory
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: itemID, ProjectID: projectID, Subject: subject,
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
		Reason:            FollowUpFilingAutonomyRefusedReason(runID, repo),
		RequestedDecision: []domain.Action{domain.ActionAcknowledge},
		HealthDiagnostic:  &domain.HealthDiagnostic{Code: followUpFilingAutonomyRefusedCode, Impairs: domain.ImpairedCapabilityNone},
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt, DisplayNames: names, Status: domain.StatusOpen, Posture: &advisory,
	}, nil)
	if err != nil {
		return err
	}
	return tx.PutAttentionItem(ctx, item)
}

var errFollowUpFilingUnreadable = errors.New("follow-up filing does not read")

func (f *FollowUpFiler) noteStall(ctx context.Context, ref filingRef, reason string) error {
	f.notices.hold(ref.instanceID, followUpFilingStalledCode)
	since, failing := f.failures.failing(ref.instanceID, f.now())
	if !failing {
		return nil
	}
	if f.now().Before(since.Add(followUpFilingStallNoticeAfter)) {
		return nil
	}
	return f.store.Write(ctx, func(tx *store.WriteTx) error {
		return f.notices.put(ctx, tx, ref, followUpFilingStalledCode, reason)
	})
}

func pendingFilingStallReason(id domain.ProposalInstanceID, minutes int) string {
	return fmt.Sprintf(
		"Follow-up issue filing for proposal instance %s could not check whether it may file without a card for %d minutes. Nothing was filed and no approval card opened. It is retried automatically. The daemon log carries the error.",
		id, minutes)
}

func approvedFilingStallReason(id domain.ProposalInstanceID, minutes int, hasIntent bool) string {
	if hasIntent {
		return fmt.Sprintf(
			"Follow-up issue filing for proposal instance %s has failed on every attempt for %d minutes and is not finished. It is retried automatically, and later filings in the same repository wait behind it. The daemon log carries the error.",
			id, minutes)
	}
	return fmt.Sprintf(
		"Follow-up issue filing for proposal instance %s has failed on every attempt for %d minutes and is not finished. It is retried automatically. The daemon log carries the error.",
		id, minutes)
}

type approvedFiling struct {
	filingRef
	handle       domain.OpaqueSubjectHandle
	repositoryID int64
	createdAt    time.Time
}

type pendingFiling struct {
	filingRef
	runID        domain.RunID
	handle       domain.OpaqueSubjectHandle
	repositoryID int64
	repo         string
	createdAt    time.Time
}

type unreadableFiling struct {
	filingRef
	err error
}

func (f *FollowUpFiler) discover(ctx context.Context) ([]approvedFiling, []pendingFiling, []unreadableFiling, error) {
	var filings []approvedFiling
	var pending []pendingFiling
	var unreadable []unreadableFiling
	err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		commands, err := tx.ListCommandsForActions(ctx, domain.ActionApprove)
		if err != nil {
			return err
		}
		seen := map[domain.ItemID]bool{}
		for _, command := range commands {
			if seen[command.ItemID] {
				continue
			}
			seen[command.ItemID] = true
			item, err := tx.GetAttentionItemRecord(ctx, command.ItemID)
			if err != nil {
				return err
			}
			if item.Type != domain.AttentionEffectProposal || item.Status != domain.StatusResolved {
				continue
			}
			ref := filingRef{
				instanceID: domain.ProposalInstanceID(strings.TrimSuffix(string(item.ID), "/effect")),
				projectID:  item.ProjectID, subject: item.Subject,
			}
			merge, err := tx.ProspectiveMergeForItem(ctx, item.ID)
			if err != nil {
				unreadable = append(unreadable, unreadableFiling{ref, err})
				continue
			}
			if merge != nil {
				continue
			}
			instance, proposal, err := tx.ProposalForItem(ctx, item.ID)
			if err != nil {
				unreadable = append(unreadable, unreadableFiling{ref, err})
				continue
			}
			if proposal.Kind != domain.EffectFollowUpFiling || proposal.FilingProposal == nil {
				continue
			}
			ref.instanceID = instance.ID
			filings = append(filings, approvedFiling{
				filingRef: ref, handle: proposal.FilingProposal.SubjectHandle,
				repositoryID: proposal.FilingProposal.Repository.RepositoryID,
				createdAt:    instance.CreatedAt,
			})
		}
		policyApproved, err := tx.ListPolicyApprovedFollowUpFilings(ctx)
		if err != nil {
			return err
		}
		for _, approved := range policyApproved {
			ref := filingRef{
				instanceID: approved.InstanceID, projectID: approved.ProjectID,
				subject: domain.Subject{
					Type: domain.SubjectProposalBatch, ID: domain.SubjectID(approved.ProposalBatchID),
				},
			}
			if approved.Err != nil {
				unreadable = append(unreadable, unreadableFiling{ref, approved.Err})
				continue
			}
			filings = append(filings, approvedFiling{
				filingRef: ref, handle: approved.Handle, repositoryID: approved.RepositoryID,
				createdAt: approved.CreatedAt,
			})
		}
		listedPending, err := tx.ListPendingFollowUpFilings(ctx)
		if err != nil {
			return err
		}
		for _, p := range listedPending {
			ref := filingRef{
				instanceID: p.InstanceID, projectID: p.ProjectID,
				subject: domain.Subject{
					Type: domain.SubjectProposalBatch, ID: domain.SubjectID(p.ProposalBatchID),
				},
			}
			if p.Err != nil {
				unreadable = append(unreadable, unreadableFiling{ref, p.Err})
				continue
			}
			pending = append(pending, pendingFiling{
				filingRef: ref, runID: p.RunID, handle: p.Handle,
				repositoryID: p.RepositoryID, repo: p.Repo, createdAt: p.CreatedAt,
			})
		}
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	slices.SortFunc(filings, func(a, b approvedFiling) int {
		return cmp.Or(a.createdAt.Compare(b.createdAt), cmp.Compare(a.instanceID, b.instanceID))
	})
	slices.SortFunc(pending, func(a, b pendingFiling) int {
		return cmp.Or(a.createdAt.Compare(b.createdAt), cmp.Compare(a.instanceID, b.instanceID))
	})
	return filings, pending, unreadable, nil
}

type filingView struct {
	params   domain.FollowUpFilingParameters
	project  domain.Project
	runID    domain.RunID
	byPolicy bool
	caps     followUpFilingCaps
	capsErr  error
	intent   *domain.FollowUpFilingIntent
}

func (f *FollowUpFiler) view(ctx context.Context, id domain.ProposalInstanceID) (filingView, error) {
	var view filingView
	err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		intent, err := tx.GetFollowUpFilingIntent(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		default:
			view.intent = &intent
		}
		instance, err := tx.GetProposalInstance(ctx, id)
		if err != nil {
			return err
		}
		if instance.Proposal.Kind != domain.EffectFollowUpFiling || instance.Proposal.FilingProposal == nil {
			return fmt.Errorf("proposal instance is not a follow-up filing: %w", domain.ErrFollowUpFilingNotApproved)
		}
		approved, err := tx.ApprovedFollowUpFiling(ctx, id)
		if err != nil {
			return err
		}
		view.byPolicy = approved.ByPolicy
		view.params = *instance.Proposal.FilingProposal
		declaration, policy, err := tx.ResolveProposalSubject(ctx, view.params.SubjectHandle)
		if err != nil {
			return err
		}
		view.runID = declaration.RunID
		view.project, err = tx.GetProject(ctx, declaration.ProjectID)
		if err != nil {
			return err
		}
		view.caps, view.capsErr = parseFollowUpFilingCaps(policy)
		return nil
	})
	return view, err
}

func (f *FollowUpFiler) drive(ctx context.Context, filing approvedFiling, all []approvedFiling) (bool, error) {
	hasIntent, err := f.driveWorkflow(ctx, filing, all)
	if errors.Is(err, store.ErrTaskWorkflowClosed) {
		return hasIntent, nil
	}
	return hasIntent, err
}

func (f *FollowUpFiler) driveWorkflow(ctx context.Context, filing approvedFiling, all []approvedFiling) (bool, error) {
	view, err := f.view(ctx, filing.instanceID)
	if errors.Is(err, domain.ErrFollowUpFilingNotApproved) {
		return false, nil
	}
	if err != nil {
		return false, f.reportUnreadable(ctx, filing.filingRef, err)
	}
	hasIntent := view.intent != nil && view.intent.Terminal == nil
	fenceErr := f.store.Read(ctx, func(tx *store.ReadTx) error {
		return tx.RequireRunWorkflowOpen(ctx, view.runID)
	})
	closed := errors.Is(fenceErr, store.ErrTaskWorkflowClosed)
	if fenceErr != nil && !closed {
		return hasIntent, fenceErr
	}
	if closed {
		if view.intent == nil {
			return false, nil
		}
		retired, err := f.retireClosed(ctx, filing.instanceID)
		if err != nil || retired {
			return hasIntent, err
		}
	}
	if view.intent == nil {
		intent, opened, err := f.open(ctx, filing, view, all)
		if err != nil {
			f.notices.hold(filing.instanceID, followUpFilingWaitingCode)
			return false, err
		}
		if !opened {
			return false, nil
		}
		view.intent = &intent
	}
	intent := *view.intent
	if intent.Terminal != nil {
		return false, nil
	}
	if len(intent.Attempts) == 0 {
		return true, f.dispatch(ctx, filing, view, all)
	}
	last := intent.Attempts[len(intent.Attempts)-1]
	class, at := domain.FollowUpFilingResponseUnproven, last.DispatchStartedAt
	if last.Response != nil {
		class, at = last.Response.Class, last.Response.RecordedAt
	}
	switch class {
	case domain.FollowUpFilingResponseSuccess, domain.FollowUpFilingResponseUnproven:
		return true, f.settle(ctx, filing, view, at)
	case domain.FollowUpFilingResponseDefiniteRejection:
		return true, f.refuse(ctx, filing, domain.FollowUpFilingRefusalDefiniteRejection, followUpFilingRefusedCode,
			"GitHub rejected the create request", nil)
	case domain.FollowUpFilingResponseTransientRejection:
		if len(intent.Attempts) >= followUpFilingAttemptBound {
			return true, f.refuse(ctx, filing, domain.FollowUpFilingRefusalRetryBoundSpent, followUpFilingRefusedCode,
				retryBoundSpentReason, nil)
		}
		if f.now().Before(at.Add(followUpFilingRetryBackoff)) {
			return true, nil
		}
		return true, f.dispatch(ctx, filing, view, all)
	}
	return true, fmt.Errorf("attempt response class %q is not registered", class)
}

func (f *FollowUpFiler) retireClosed(ctx context.Context, id domain.ProposalInstanceID) (bool, error) {
	var retired bool
	err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RequireProposalWorkflowOpen(ctx, id); !errors.Is(err, store.ErrTaskWorkflowClosed) {
			return err
		}
		intent, err := tx.GetFollowUpFilingIntent(ctx, id)
		if err != nil {
			return err
		}
		if intent.Terminal != nil {
			retired = true
			return nil
		}
		reason := domain.FollowUpFilingRefusalPreconditionFailed
		if len(intent.Attempts) != 0 {
			last := intent.Attempts[len(intent.Attempts)-1]
			if last.Response == nil {
				return nil
			}
			switch last.Response.Class {
			case domain.FollowUpFilingResponseDefiniteRejection:
				reason = domain.FollowUpFilingRefusalDefiniteRejection
			case domain.FollowUpFilingResponseTransientRejection:
			case domain.FollowUpFilingResponseSuccess, domain.FollowUpFilingResponseUnproven:
				return nil
			}
		}
		_, err = tx.RefuseFollowUpFiling(ctx, id, reason, f.now())
		retired = err == nil
		return err
	})
	return retired, err
}

var retryBoundSpentReason = fmt.Sprintf(
	"GitHub rate-limited the create request %d times", followUpFilingAttemptBound)

func (f *FollowUpFiler) open(
	ctx context.Context, filing approvedFiling, view filingView, all []approvedFiling,
) (domain.FollowUpFilingIntent, bool, error) {
	if view.capsErr == nil {
		recent, err := f.countFilings(ctx, filing, all,
			func(other approvedFiling) bool { return other.repositoryID == filing.repositoryID },
			func(intent domain.FollowUpFilingIntent) bool {
				return lastCreateSentAt(intent).After(f.now().Add(-followUpFilingRateWindow))
			})
		if err != nil {
			return domain.FollowUpFilingIntent{}, false, err
		}
		if recent >= view.caps.MaxPerDay {
			f.notices.hold(filing.instanceID, followUpFilingWaitingCode)
			return domain.FollowUpFilingIntent{}, false, f.store.Write(ctx, func(tx *store.WriteTx) error {
				return f.notices.put(ctx, tx, filing.filingRef, followUpFilingWaitingCode, fmt.Sprintf(
					"Follow-up issue filing for proposal instance %s in %s is waiting: %d filings there in the last 24 hours reach the %s cap of %d. It files when the window frees.",
					filing.instanceID, view.project.Repo, recent, policyFollowUpFilingMaxPerDay, view.caps.MaxPerDay))
			})
		}
		if view.byPolicy {
			var busy bool
			if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
				outstanding, err := tx.OutstandingFollowUpFilingIntent(ctx, filing.repositoryID)
				if err != nil {
					return err
				}
				busy = outstanding != nil && outstanding.InstanceID != filing.instanceID
				return nil
			}); err != nil {
				return domain.FollowUpFilingIntent{}, false, err
			}
			if busy {
				return domain.FollowUpFilingIntent{}, false, nil
			}
			if err := f.ensureWorkflowAuditCompletes(ctx, view); err != nil {
				return domain.FollowUpFilingIntent{}, false, err
			}
		}
	}
	var intent domain.FollowUpFilingIntent
	err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		intent, err = tx.OpenFollowUpFilingIntent(ctx, filing.instanceID, f.now())
		return err
	})
	switch {
	case errors.Is(err, domain.ErrFollowUpFilingNotApproved), errors.Is(err, domain.ErrFollowUpFilingRepositoryBusy):
		return domain.FollowUpFilingIntent{}, false, nil
	case err != nil:
		return domain.FollowUpFilingIntent{}, false, err
	}
	return intent, true, nil
}

func (f *FollowUpFiler) ensureWorkflowAuditCompletes(ctx context.Context, view filingView) error {
	repo, err := parseRepo(view.project.Repo)
	if err != nil {
		return nil
	}
	liveRepoID, defaultBranch, err := f.forge.getRepositoryDefaultBranch(ctx, repo)
	if err != nil {
		var precondition *filingPreconditionError
		if errors.As(classifyTargetError(err), &precondition) {
			return nil
		}
		return err
	}
	if liveRepoID != view.params.Repository.RepositoryID {
		return nil
	}
	_, err = f.recheckWorkflows(ctx, view.project.Repo, view.params.Repository.RepositoryID, defaultBranch)
	return err
}

func lastCreateSentAt(intent domain.FollowUpFilingIntent) time.Time {
	if len(intent.Attempts) == 0 {
		return intent.OpenedAt
	}
	return intent.Attempts[len(intent.Attempts)-1].DispatchStartedAt
}

func runCapReason(
	ctx context.Context, tx *store.ReadTx, handle domain.OpaqueSubjectHandle, exclude domain.ProposalInstanceID, maxPerRun int,
) (string, error) {
	perRun, err := tx.RunPostsMayHaveCreated(ctx, handle, exclude)
	if err != nil || perRun < maxPerRun {
		return "", err
	}
	return fmt.Sprintf("its run already has %d filings and comments, the %s cap of %d",
		perRun, policyFollowUpFilingMaxPerRun, maxPerRun), nil
}

func (f *FollowUpFiler) countFilings(
	ctx context.Context, self approvedFiling, all []approvedFiling,
	inScope func(approvedFiling) bool, match func(domain.FollowUpFilingIntent) bool,
) (int, error) {
	count := 0
	err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		for _, other := range all {
			if other.instanceID == self.instanceID || !inScope(other) {
				continue
			}
			intent, err := tx.GetFollowUpFilingIntent(ctx, other.instanceID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if intent.MayHaveCreated() && match(intent) {
				count++
			}
		}
		return nil
	})
	return count, err
}

func (f *FollowUpFiler) filingDepth(ctx context.Context, runID domain.RunID, limit int) (int, error) {
	depth := 1
	err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		for depth <= limit {
			declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, runID)
			if err != nil {
				return err
			}
			if declaration.BoundIssue == nil {
				return nil
			}
			project, err := tx.GetProject(ctx, declaration.ProjectID)
			if err != nil {
				return err
			}
			filed, err := tx.FiledFollowUpIssue(ctx, project.RepositoryID, *declaration.BoundIssue)
			if err != nil {
				return err
			}
			if filed == nil {
				return nil
			}
			depth++
			runID = filed.Origin.RunID
		}
		return nil
	})
	return depth, err
}

type filingTarget struct {
	repo          repoRef
	repositoryID  int64
	defaultBranch string
	bot           AppBotIdentity
	milestone     *int
}

type filingPreconditionError struct{ reason string }

func (e *filingPreconditionError) Error() string { return e.reason }

func classifyTargetError(err error) error {
	if refusedForMissingCoverage(err) {
		return err
	}
	var api *APIError
	switch {
	case errors.Is(err, ErrGrantMismatch),
		errors.As(err, &api) && api.Status == http.StatusUnprocessableEntity &&
			strings.HasSuffix(api.RequestPath, "/access_tokens"):
		return &filingPreconditionError{
			"the GitHub App installation does not grant the issues: write permission filing needs",
		}
	case errors.Is(err, errMilestoneUnresolved):
		return &filingPreconditionError{"the target milestone title does not name exactly one milestone in the repository"}
	case errors.As(err, &api) && (api.Status == http.StatusNotFound || api.Status == http.StatusGone):
		return &filingPreconditionError{"the target repository is gone or no longer visible to the GitHub App"}
	}
	return err
}

func (f *FollowUpFiler) resolveTarget(ctx context.Context, view filingView, withMilestone bool) (filingTarget, error) {
	repo, err := parseRepo(view.project.Repo)
	if err != nil {
		return filingTarget{}, &filingPreconditionError{"the project names no owner/name repository"}
	}
	target := filingTarget{repo: repo}
	target.repositoryID, target.defaultBranch, err = f.forge.getRepositoryDefaultBranch(ctx, repo)
	if err != nil {
		return filingTarget{}, classifyTargetError(err)
	}
	if target.repositoryID != view.params.Repository.RepositoryID {
		return filingTarget{}, &filingPreconditionError{"the repository name now resolves to a different repository"}
	}
	target.bot, err = f.identity.Resolve(ctx, repo.path())
	if err != nil {
		return filingTarget{}, classifyTargetError(err)
	}
	if target.bot.BotUserID <= 0 || target.bot.AppSlug == "" {
		return filingTarget{}, errors.New("resolve App bot identity: incomplete identity")
	}
	if withMilestone && view.params.Milestone != nil {
		number, err := f.forge.getMilestoneNumber(ctx, repo, *view.params.Milestone)
		if err != nil {
			return filingTarget{}, classifyTargetError(err)
		}
		target.milestone = &number
	}
	return target, nil
}

func admits(issue filedIssue, bot AppBotIdentity, intent domain.FollowUpFilingIntent) bool {
	return !issue.PullRequest && authoredBy(issue, bot) &&
		!issue.CreatedAt.Before(candidateWindowStart(intent)) &&
		(intent.PreDispatch == nil || !slices.Contains(intent.PreDispatch.IssueNumbers, issue.Number))
}

func authoredBy(issue filedIssue, bot AppBotIdentity) bool {
	return issue.AuthorID == bot.BotUserID && issue.AuthorType == "Bot"
}

func candidateWindowStart(intent domain.FollowUpFilingIntent) time.Time {
	return intent.OpenedAt.Add(-followUpFilingClockSkew)
}

func dispatchIdentityFault(set *domain.FollowUpFilingPreDispatchSet, bot AppBotIdentity) string {
	if fault := dispatchIdentityMissing(set); fault != "" {
		return fault
	}
	if *set.BotUserID != bot.BotUserID {
		return fmt.Sprintf(
			"the GitHub App that listed the repository's issues before dispatch (bot user ID %d) is not the one registered for it now (bot user ID %d)",
			*set.BotUserID, bot.BotUserID)
	}
	return ""
}

func dispatchIdentityMissing(set *domain.FollowUpFilingPreDispatchSet) string {
	if set == nil || set.BotUserID == nil {
		return "its ledger entry does not record which GitHub App listed the repository's issues before dispatch"
	}
	return ""
}

func (f *FollowUpFiler) listBotIssues(
	ctx context.Context, target filingTarget, intent domain.FollowUpFilingIntent,
) ([]filedIssue, error) {
	issues, err := f.forge.listIssuesCreatedBy(ctx, target.repo, target.repositoryID, target.bot.AppSlug+"[bot]", candidateWindowStart(intent))
	if err != nil {
		return nil, err
	}
	slices.SortFunc(issues, func(a, b filedIssue) int { return cmp.Compare(a.Number, b.Number) })
	return slices.CompactFunc(issues, func(a, b filedIssue) bool { return a.Number == b.Number }), nil
}

func (f *FollowUpFiler) dispatch(ctx context.Context, filing approvedFiling, view filingView, all []approvedFiling) error {
	intent := *view.intent
	refusePrecondition := func(code, reason string) error {
		return f.refuse(ctx, filing, domain.FollowUpFilingRefusalPreconditionFailed, code, reason, nil)
	}
	if intent.PreDispatch != nil {
		if fault := dispatchIdentityMissing(intent.PreDispatch); fault != "" {
			return refusePrecondition(followUpFilingRefusedCode, fault)
		}
	}
	if view.capsErr != nil {
		return refusePrecondition(followUpFilingRefusedCode, "its policy carries a malformed cap ("+view.capsErr.Error()+")")
	}
	depth, err := f.filingDepth(ctx, view.runID, view.caps.MaxDepth)
	if err != nil {
		return err
	}
	if depth > view.caps.MaxDepth {
		return refusePrecondition(followUpFilingCappedCode, fmt.Sprintf(
			"the new issue would sit deeper in Freeside-filed ancestry than the %s cap of %d",
			policyFollowUpFilingMaxDepth, view.caps.MaxDepth))
	}
	var capped string
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		capped, err = runCapReason(ctx, tx, filing.handle, filing.instanceID, view.caps.MaxPerRun)
		return err
	}); err != nil {
		return err
	}
	if capped != "" {
		return refusePrecondition(followUpFilingCappedCode, capped)
	}
	target, err := f.resolveTarget(ctx, view, true)
	var precondition *filingPreconditionError
	if errors.As(err, &precondition) {
		return refusePrecondition(followUpFilingRefusedCode, precondition.reason)
	}
	if err != nil {
		return err
	}
	if intent.PreDispatch == nil {
		issues, err := f.listBotIssues(ctx, target, intent)
		if err != nil {
			return err
		}
		var numbers []int
		for _, issue := range issues {
			if !issue.PullRequest && authoredBy(issue, target.bot) {
				numbers = append(numbers, issue.Number)
			}
		}
		if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			var err error
			intent, err = tx.RecordFollowUpFilingPreDispatch(
				ctx, filing.instanceID, numbers, target.bot.BotUserID, f.now())
			return err
		}); err != nil {
			return err
		}
	}
	if view.byPolicy {
		if refusal, err := f.recheckWorkflows(ctx, view.project.Repo, view.params.Repository.RepositoryID, target.defaultBranch); err != nil || refusal != "" {
			if refusal != "" {
				return refusePrecondition(followUpFilingRefusedCode, refusal)
			}
			return err
		}
	}
	request, err := f.forge.newCreateIssueRequest(
		ctx, target.repo, view.params.Title.Text, view.params.Body.Text, view.params.Labels, target.milestone)
	if err != nil {
		return err
	}
	target.bot, err = f.identity.Resolve(ctx, target.repo.path())
	if err != nil {
		return err
	}
	if fault := dispatchIdentityFault(intent.PreDispatch, target.bot); fault != "" {
		return refusePrecondition(followUpFilingRefusedCode, fault)
	}
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		if capped, err = runCapReason(ctx, &tx.ReadTx, filing.handle, filing.instanceID,
			view.caps.MaxPerRun); err != nil || capped != "" {
			return err
		}
		intent, err = tx.StartFollowUpFilingAttempt(ctx, filing.instanceID, f.now())
		return err
	}); err != nil {
		return err
	}
	if capped != "" {
		return refusePrecondition(followUpFilingCappedCode, capped)
	}
	result, sendErr := f.forge.sendCreateIssue(request, target.repo)
	class := classifyFollowUpFilingCreate(result, sendErr)
	if class == domain.FollowUpFilingResponseSuccess && !admits(*result.Issue, target.bot, intent) {
		class = domain.FollowUpFilingResponseUnproven
	}
	switch class {
	case domain.FollowUpFilingResponseSuccess:
		return f.recordFiled(ctx, filing, view, result.Issue.Number, func(tx *store.InternalTx) error {
			_, err := tx.LedgerFollowUpFilingSuccess(ctx, filing.instanceID, result.Issue.Number, f.now())
			return err
		})
	case domain.FollowUpFilingResponseDefiniteRejection:
		return f.refuse(ctx, filing, domain.FollowUpFilingRefusalDefiniteRejection, followUpFilingRefusedCode,
			fmt.Sprintf("GitHub rejected the create request (HTTP %d)", result.Status), &class)
	case domain.FollowUpFilingResponseTransientRejection:
		if len(intent.Attempts) >= followUpFilingAttemptBound {
			return f.refuse(ctx, filing, domain.FollowUpFilingRefusalRetryBoundSpent, followUpFilingRefusedCode,
				retryBoundSpentReason, &class)
		}
		return f.recordResponse(ctx, filing.instanceID, class)
	case domain.FollowUpFilingResponseUnproven:
		return f.recordResponse(ctx, filing.instanceID, class)
	}
	return fmt.Errorf("attempt response class %q is not registered", class)
}

func (f *FollowUpFiler) recheckWorkflows(
	ctx context.Context, repo string, repositoryID int64, defaultBranch string,
) (string, error) {
	var profile domain.AutomationTrustProfile
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		profile, err = tx.LatestTrustProfile(ctx, repo)
		return err
	}); err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrTrustProfileUnreadable) {
			return "the repository's latest trust profile does not read", nil
		}
		return "", err
	}
	if err := profile.Validate(); err != nil {
		return "the repository's latest trust profile does not validate", nil
	}
	if profile.RepositoryID != repositoryID {
		return "the repository's latest trust profile names another repository", nil
	}
	err := RecheckIssueWorkflows(ctx, f.auditor, profile, defaultBranch)
	if errors.Is(err, domain.ErrIssueWorkflowsNotApproved) {
		return fmt.Sprintf(
			"the issues workflows on %s are no longer the set the repository's trust profile accepted",
			defaultBranch), nil
	}
	return "", err
}

func (f *FollowUpFiler) recordResponse(
	ctx context.Context, id domain.ProposalInstanceID, class domain.FollowUpFilingResponseClass,
) error {
	return f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordFollowUpFilingResponse(ctx, id, class, f.now())
		return err
	})
}

func (f *FollowUpFiler) settle(ctx context.Context, filing approvedFiling, view filingView, since time.Time) error {
	intent := *view.intent
	if fault := dispatchIdentityMissing(intent.PreDispatch); fault != "" {
		return f.recordAmbiguous(ctx, filing, view, fault)
	}
	var repositoryAmbiguous bool
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		repositoryAmbiguous, err = tx.FollowUpFilingRepositoryAmbiguous(ctx, intent.RepositoryID)
		return err
	}); err != nil {
		return err
	}
	if repositoryAmbiguous {
		return f.recordAmbiguous(ctx, filing, view,
			"an earlier filing in the repository is ambiguous, so no issue there can be confirmed as this one")
	}
	if view.capsErr != nil {
		return view.capsErr
	}
	if f.now().Before(since.Add(view.caps.SettleInterval)) {
		return nil
	}
	target, err := f.resolveTarget(ctx, view, false)
	var candidates []int
	if err == nil {
		if fault := dispatchIdentityFault(intent.PreDispatch, target.bot); fault != "" {
			f.failures.listingSettled(filing.instanceID)
			return f.recordAmbiguous(ctx, filing, view, fault)
		}
		candidates, err = f.candidates(ctx, view, target)
	}
	if err != nil {
		if refusedForMissingCoverage(err) ||
			f.failures.listingFailed(filing.instanceID) < followUpFilingListingBound {
			return err
		}
		f.failures.listingSettled(filing.instanceID)
		return f.recordAmbiguous(ctx, filing, view, fmt.Sprintf(
			"the listing of the App's issues could not complete in %d tries", followUpFilingListingBound))
	}
	f.failures.listingSettled(filing.instanceID)
	if len(candidates) != 1 {
		return f.recordAmbiguous(ctx, filing, view, fmt.Sprintf(
			"%d issues could be the one this filing created", len(candidates)))
	}
	err = f.recordFiled(ctx, filing, view, candidates[0], func(tx *store.InternalTx) error {
		_, err := tx.AdoptFollowUpFilingCandidate(ctx, filing.instanceID, candidates[0], f.now())
		return err
	})
	if errors.Is(err, domain.ErrFollowUpFilingAdoptionRefused) || errors.Is(err, domain.ErrFollowUpFilingIssueLedgered) {
		return f.recordAmbiguous(ctx, filing, view, "the ledger refused the only issue that could be this filing's")
	}
	return err
}

func (f *FollowUpFiler) recordFiled(
	ctx context.Context, filing approvedFiling, view filingView, issueNumber int,
	ledger func(tx *store.InternalTx) error,
) error {
	if !view.byPolicy {
		return f.store.WriteInternal(ctx, ledger)
	}
	return f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := ledger(&tx.InternalTx); err != nil {
			return err
		}
		return f.notices.observe(ctx, tx, filing.filingRef, followUpFilingFiledCode, fmt.Sprintf(
			"Freeside filed %s#%d without asking, because gates.follow_up_filing is off for its run: https://github.com/%s/issues/%d (proposal instance %s).",
			view.project.Repo, issueNumber, view.project.Repo, issueNumber, filing.instanceID))
	})
}

func (f *FollowUpFiler) candidates(ctx context.Context, view filingView, target filingTarget) ([]int, error) {
	intent := *view.intent
	issues, err := f.listBotIssues(ctx, target, intent)
	if err != nil {
		return nil, err
	}
	var numbers []int
	err = f.store.Read(ctx, func(tx *store.ReadTx) error {
		for _, issue := range issues {
			if !admits(issue, target.bot, intent) {
				continue
			}
			filed, err := tx.FiledFollowUpIssue(ctx, intent.RepositoryID, issue.Number)
			if err != nil {
				return err
			}
			if filed == nil {
				numbers = append(numbers, issue.Number)
			}
		}
		return nil
	})
	return numbers, err
}

func (f *FollowUpFiler) refuse(
	ctx context.Context, filing approvedFiling, reason domain.FollowUpFilingRefusalReason,
	code, why string, response *domain.FollowUpFilingResponseClass,
) error {
	return f.store.Write(ctx, func(tx *store.WriteTx) error {
		if response != nil {
			if _, err := tx.RecordFollowUpFilingResponse(ctx, filing.instanceID, *response, f.now()); err != nil {
				return err
			}
		}
		if _, err := tx.RefuseFollowUpFiling(ctx, filing.instanceID, reason, f.now()); err != nil {
			return err
		}
		return f.notices.put(ctx, tx, filing.filingRef, code, fmt.Sprintf(
			"Follow-up issue for proposal instance %s was not filed: %s. No issue was created, and this proposal will not be retried.",
			filing.instanceID, why))
	})
}

func (f *FollowUpFiler) recordAmbiguous(ctx context.Context, filing approvedFiling, view filingView, why string) error {
	return f.store.Write(ctx, func(tx *store.WriteTx) error {
		if _, err := tx.RecordFollowUpFilingAmbiguous(ctx, filing.instanceID, f.now()); err != nil {
			return err
		}
		return f.notices.put(ctx, tx, filing.filingRef, followUpFilingAmbiguousCode, fmt.Sprintf(
			"Follow-up issue filing for proposal instance %s in repository %s (ID %d) is ambiguous: %s. The create request may have committed, so no issue is recorded for this proposal and it will not be retried. Later filings in this repository record an issue only from a confirmed create response.",
			filing.instanceID, view.project.Repo, view.intent.RepositoryID, why))
	})
}

func (f *FollowUpFiler) reportUnreadable(ctx context.Context, ref filingRef, cause error) error {
	failed := fmt.Errorf("%w: %q: %w", errFollowUpFilingUnreadable, ref.instanceID, cause)
	if ref.projectID == "" {
		return failed
	}
	f.notices.hold(ref.instanceID, followUpFilingUnreadableCode)
	err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return f.notices.put(ctx, tx, ref, followUpFilingUnreadableCode, fmt.Sprintf(
			"Follow-up issue filing for proposal instance %s is stopped: its stored proposal, approval, or ledger rows no longer pass validation, so nothing more is sent to GitHub for it. If a create request had already been sent, its outcome is not recorded and the issue may exist; check the repository before filing it by hand. If it had begun filing, later filings in the same repository wait until its rows are repaired.",
			ref.instanceID))
	})
	return errors.Join(failed, err)
}
