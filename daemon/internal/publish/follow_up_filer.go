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

// Follow-up filing dispatch (plan §5.17, issue #1634). The #1626 ledger owns
// the evidence rule: every store write below is one transition it accepts or
// refuses. This file only decides which transition to ask for next, from the
// intent's durable state and what GitHub answers, so a crash at any point
// resumes from the ledger and never from memory.

const (
	// followUpFilingAttemptBound is how many create requests one filing may
	// send. Only a transient rejection permits another, so the bound caps the
	// retries of a rate-limited create.
	followUpFilingAttemptBound = 3
	// followUpFilingRateWindow is the trailing window max_per_day counts over.
	followUpFilingRateWindow = 24 * time.Hour
	// followUpFilingListingBound is how many passes may fail to complete the
	// settle listing before the filing ends ambiguous. The count is held in
	// memory, so a restart grants a fresh bound; it bounds a persistent
	// failure, not the total across restarts.
	followUpFilingListingBound = 3
	// followUpFilingClockSkew is how far before the intent opened an issue's
	// creation time may fall and still be the filing's own. GitHub stamps
	// creation with its clock and the intent opens on the daemon's, so a
	// daemon clock that runs ahead would otherwise put the filing's own issue
	// before its window and end a successful create ambiguous. The allowance
	// admits no older issue: every issue already in the window when the
	// create is sent is in the pre-dispatch set.
	followUpFilingClockSkew = 5 * time.Minute
	// followUpFilingStallNoticeAfter is how long a filing may fail pass after
	// pass before a notice says so. The filing is still retried; the notice
	// only makes a filing that blocks its repository visible outside the log.
	followUpFilingStallNoticeAfter = 15 * time.Minute
	// followUpFilingRetryBackoff is the least wait after a transient
	// rejection before the next create. It reads from the recorded response
	// time, so it holds across restarts and whatever the sweep interval is.
	followUpFilingRetryBackoff = time.Minute
)

// Health diagnostic codes for the filer's system_health items.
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

// FollowUpFilingCardOpener opens the effect_proposal card for one stored
// follow-up filing instance inside tx when autonomous filing is refused at
// the filer's first issues-workflow recheck. Supplied by daemoncompose so
// publish does not import signet.
type FollowUpFilingCardOpener func(
	ctx context.Context, tx *store.WriteTx, instanceID domain.ProposalInstanceID, now time.Time,
) error

// FollowUpFilingIdentitySource resolves the App bot account that authors
// issues in a repository. Candidate validation compares its numeric user ID,
// never issue text.
type FollowUpFilingIdentitySource interface {
	Resolve(ctx context.Context, repo string) (AppBotIdentity, error)
}

// FollowUpFiler files the follow-up issues a human or the policy actor
// approved, exactly once each, rechecks pending autonomous filings before
// recording policy approval, and recovers a filing a crash interrupted.
type FollowUpFiler struct {
	store    *store.Store
	forge    *forge
	identity FollowUpFilingIdentitySource
	auditor  WorkflowAuditor
	openCard FollowUpFilingCardOpener
	now      func() time.Time
	wake     chan struct{}

	// repositories runs each target repository's filings apart, so one
	// repository's stalled GitHub call holds up only its own filings
	// (#3215). It keys by repository, not project, because the rate cap and
	// the one-outstanding-filing rule count a repository's filings, and one
	// goroutine per repository keeps those checks from racing. A filing
	// belongs to one repository, so overlapping passes never drive one
	// intent from two goroutines.
	repositories keyedrun.Group[int64]
	failures     *proposalFailures
	notices      *proposalNotices
}

// transientFilingNoticeCodes are the notices that describe a condition a
// filing can leave. The others record a terminal outcome and stay open.
var transientFilingNoticeCodes = []string{
	followUpFilingWaitingCode, followUpFilingStalledCode, followUpFilingUnreadableCode,
}

const followUpFilingItemPrefix = "follow-up-filing/"

// NewFollowUpFiler wires a filer. tokens must mint the filing permission set
// (issues: write, metadata: read); auditor reads workflow files for the issues
// workflow recheck on its own read token; openCard opens a filing's card when
// autonomy is refused at the first recheck. The filer holds no other credential.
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

// Wake asks for a pass now. It never blocks: a wake that arrives while one is
// already pending is the same request.
func (f *FollowUpFiler) Wake() {
	if f == nil {
		return
	}
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// Run sweeps once at start, then on every tick and every wake, and returns
// nil when ctx ends. The start sweep is the crash recovery: it finds an
// approved filing with no intent and an intent with no terminal outcome
// alike. report receives each pass's error; a failed pass never stops the
// loop.
func (f *FollowUpFiler) Run(ctx context.Context, interval time.Duration, report func(error)) error {
	if interval <= 0 {
		return errors.New("follow-up filer: sweep interval is not positive")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// Each pass runs on its own goroutine, so a pass waiting on a stalled
	// repository never delays the next tick or wake; that pass skips the busy
	// repository.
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

// Pass drives every pending and approved filing one step at a time, oldest
// first within each repository, one goroutine per repository, and returns once
// the repositories it started finish. A repository whose previous run has not
// returned is skipped. An error on one filing is collected and does not stop
// the pass.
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
	// An unreadable filing has no repository to wait on, and reporting it
	// is a store write, so it runs inline.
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

// driveRepository evaluates one repository's pending autonomous filings and
// drives its approved filings in order. Each filing's notice holds count from
// its begin to its finish.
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

// evaluatePending runs the filer's first issues-workflow recheck for a
// cardless filing under a gate-off run policy. Accepted records a policy
// approval and returns the filing ready to drive; a definite refusal opens its
// card and raises the run's one follow_up_filing_autonomy_refused notice; an
// audit failure approves nothing and opens no card so the next pass retries.
// A closed workflow gets neither.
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

// refusePendingAutonomy opens the filing's card and raises the run's one
// follow_up_filing_autonomy_refused notice in a single write transaction. It
// rechecks under the write lock that the workflow is open and the filing's
// source is still current so a stale pending filing never gets a card.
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

// FollowUpFilingAutonomyRefusedItemID identifies the one notice a run raises
// when gates.follow_up_filing is off and a filing takes its card instead of
// filing without one. Both the engine and the filer use it so a run gets at
// most one notice.
func FollowUpFilingAutonomyRefusedItemID(runID domain.RunID) domain.ItemID {
	return domain.ItemID("follow-up-filing-autonomy-refused-" + string(runID))
}

// FollowUpFilingAutonomyRefusedReason is the operator-facing text of the
// follow_up_filing_autonomy_refused notice, shared by the engine and the filer.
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

// errFollowUpFilingUnreadable marks a pass error whose filing already has
// the unreadable notice.
var errFollowUpFilingUnreadable = errors.New("follow-up filing does not read")

// noteStall raises the stall notice once a filing has failed every pass for
// followUpFilingStallNoticeAfter. The run of failures is held in memory, so a
// restart starts it again.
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

// discover lists the filings whose proposal card a human approved, the filings
// the policy actor approved, and the cardless gate-off filings waiting for
// their first issues-workflow recheck. It is a pre-filter only: the store
// re-derives the approval when the intent opens and on every view, so a card
// that was not an approved filing opens nothing.
//
// It walks the accepted approve commands and reads each item's record, never
// the gated item listing: that listing fails as a whole when one item's
// proposal no longer passes its gate, which would let one tampered instance
// stop every other filing. The record read trusts none of the item's
// evidence; the instance read behind it is the gate.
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
			// A closure card binds a prospective merge and a filing card
			// binds none. The binding read runs no proposal gate, so a
			// closure whose gate now refuses is never mistaken for a filing.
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

// filingView is one filing's durable state, read in one transaction. Every
// read here re-runs the store's gates, so nothing in it is a decoded trust
// bit.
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
		// Read any open intent before ApprovedFollowUpFiling: once an intent
		// exists, an approval that stopped reading comes back from
		// GetFollowUpFilingIntent as errRowInconsistent and raises
		// follow_up_filing_unreadable instead of stopping silently.
		intent, err := tx.GetFollowUpFilingIntent(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		default:
			view.intent = &intent
		}
		// The instance gate re-screens the title and body under the ruleset
		// the proposal records, so this read is the screen re-run before
		// every create.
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

// drive advances one filing as far as its durable state and GitHub's answers
// allow in this pass, and reports whether the filing holds an outstanding
// creation intent.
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
		// discover is a pre-filter; the store's approval read is the gate,
		// and a card it does not find approved files nothing.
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
			// An uncertain cap or intent result cannot clear an existing notice.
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
	// An attempt whose response was never recorded was dispatched: the crash
	// fell between the marker and the response, so its create is unproven.
	last := intent.Attempts[len(intent.Attempts)-1]
	class, at := domain.FollowUpFilingResponseUnproven, last.DispatchStartedAt
	if last.Response != nil {
		class, at = last.Response.Class, last.Response.RecordedAt
	}
	switch class {
	case domain.FollowUpFilingResponseSuccess, domain.FollowUpFilingResponseUnproven:
		// A recorded success always carries its ledgered outcome, so an
		// outstanding intent never shows one; if it did, settling is the
		// reading that creates nothing.
		return true, f.settle(ctx, filing, view, at)
	case domain.FollowUpFilingResponseDefiniteRejection:
		// The crash fell between the response and its refusal.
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

// retireClosed releases only proven-unsent reservations. Closure and the
// latest attempt are re-read under the writer lock, so a winning dispatch
// claim cannot be mistaken for the earlier unstarted intent.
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

// open opens the creation intent unless the repository's rate cap holds the
// filing, another filing there is still outstanding, or a policy-approved
// filing's issues-workflow audit cannot complete. Rate-cap and busy holds are
// not errors: the next pass asks again. An incomplete audit returns its error
// without opening an intent so no repository slot is held.
func (f *FollowUpFiler) open(
	ctx context.Context, filing approvedFiling, view filingView, all []approvedFiling,
) (domain.FollowUpFilingIntent, bool, error) {
	// A malformed cap cannot hold a filing open-ended; the intent opens so
	// the dispatch step can refuse it with a terminal outcome.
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

// ensureWorkflowAuditCompletes confirms that the issues-workflow audit at the
// default-branch tip completes before a policy-approved filing opens its
// intent and takes the repository's only filing slot. A definite target error
// or an audit that completes with a refusal returns nil so the intent opens
// and dispatch ends the filing refused; a transient target read or incomplete
// audit returns its error without holding the slot.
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

// lastCreateSentAt is the latest time a create under this intent can have
// reached GitHub. The rate window reads it and not the intent's opening time:
// an intent can wait open through an outage longer than the window, and its
// create still counts from when it was sent.
func lastCreateSentAt(intent domain.FollowUpFilingIntent) time.Time {
	if len(intent.Attempts) == 0 {
		return intent.OpenedAt
	}
	return intent.Attempts[len(intent.Attempts)-1].DispatchStartedAt
}

// runCapReason returns why the run's other filings and comments that may
// have reached GitHub leave no room under the per-run cap, or "" when one
// more fits. The filer and the comment dispatcher both call it, and each
// calls it again in the write that starts its attempt, so two posts started
// together cannot both pass on the same count.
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

// countFilings counts the other discovered filings in scope whose intent may
// have created an issue and that match. An intent in scope that does not read
// fails the count: a cap that cannot be evaluated does not pass. Filings out
// of scope are never read, so one that does not read holds back only the
// repository or run it belongs to.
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

// filingDepth is the new issue's depth in Freeside-filed ancestry: one more
// than the number of ledgered follow-up issues above the origin run's bound
// issue. The walk stops once the depth passes limit, which also bounds a
// cycle the ledger should never hold.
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

// filingTarget is the live GitHub state one create or listing needs, each
// field read through the filing token and checked against the stored target.
type filingTarget struct {
	repo          repoRef
	repositoryID  int64
	defaultBranch string
	bot           AppBotIdentity
	milestone     *int
}

// filingPreconditionError marks a precondition failure no retry changes. Its
// message is operator-facing and carries no forge response content.
type filingPreconditionError struct{ reason string }

func (e *filingPreconditionError) Error() string { return e.reason }

// classifyTargetError turns a definite forge target error (missing filing
// permission, unresolved milestone, or missing repository) into a
// *filingPreconditionError; every other error returns unchanged as transient.
func classifyTargetError(err error) error {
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

// resolveTarget reads the live target. A definite failure returns
// *filingPreconditionError; anything else is a transient read failure.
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
	// A name rebound to another repository is detectable only by ID.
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

// admits reports whether an issue can be this intent's create. It reads the
// author's numeric identity, the creation time, and the pre-dispatch set,
// never issue text. The forge decoder has already proved repository membership;
// resolveTarget binds that requested repository to the intent's numeric ID.
func admits(issue filedIssue, bot AppBotIdentity, intent domain.FollowUpFilingIntent) bool {
	return !issue.PullRequest && authoredBy(issue, bot) &&
		!issue.CreatedAt.Before(candidateWindowStart(intent)) &&
		(intent.PreDispatch == nil || !slices.Contains(intent.PreDispatch.IssueNumbers, issue.Number))
}

func authoredBy(issue filedIssue, bot AppBotIdentity) bool {
	return issue.AuthorID == bot.BotUserID && issue.AuthorType == "Bot"
}

// candidateWindowStart is the earliest creation time, on GitHub's clock, an
// issue this intent created can carry.
func candidateWindowStart(intent domain.FollowUpFilingIntent) time.Time {
	return intent.OpenedAt.Add(-followUpFilingClockSkew)
}

// dispatchIdentityFault says why bot cannot stand for the intent whose
// pre-dispatch set is given, or "" when the set was listed under bot. The set
// lists one App's issues and every create is sent as that App, so each step
// that sends a create or adopts a candidate holds the repository's current
// identity to the recorded one (issue #1777). The App registered for a
// repository can change between steps; without this check a settle after the
// change would list the new App's issues against the old App's set and adopt
// an issue this filing never created.
//
// The comparison is by bot user ID, so the same App under new credentials is
// the same identity.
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

// dispatchIdentityMissing is the fault of a set that names no dispatching
// identity, or "" when it names one. Such a set predates the identity's
// recording (migration 0093) and matches no App, so the filing's outcome is
// fixed by the ledger alone. A step asks this before anything else: a
// repository or App that cannot be read would otherwise hold a filing whose
// outcome no answer can change, and hold the repository's later filings
// behind it.
func dispatchIdentityMissing(set *domain.FollowUpFilingPreDispatchSet) string {
	if set == nil || set.BotUserID == nil {
		return "its ledger entry does not record which GitHub App listed the repository's issues before dispatch"
	}
	return ""
}

// listBotIssues lists what the App's bot account created in the intent's
// window, one entry per issue number: a listing that shifts between pages can
// return an issue twice, and a repeat is not a second candidate.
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

// dispatch checks the preconditions, records the pre-dispatch set if none is
// recorded, and sends one create request. A set already recorded was listed
// under one App, and a create under any other is refused: nothing was sent
// under the new one, and the set says nothing about its issues.
func (f *FollowUpFiler) dispatch(ctx context.Context, filing approvedFiling, view filingView, all []approvedFiling) error {
	intent := *view.intent
	refusePrecondition := func(code, reason string) error {
		return f.refuse(ctx, filing, domain.FollowUpFilingRefusalPreconditionFailed, code, reason, nil)
	}
	// A set recorded without an identity is refused first, on the ledger
	// alone; a filing with no set yet records both below.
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
	// The per-run cap counts the run's issue comments with its filings
	// (issue #3147), so it reads every intent under the run's subject, not
	// only the filings this pass discovered. This read skips the forge work
	// below for a run already at the cap; the attempt's write decides.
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
	// For a policy-approved filing, recheck the issues workflows at the
	// current default-branch tip immediately before each create (plan §5.5,
	// §5.17). A card-approved filing skips this check.
	if view.byPolicy {
		if refusal, err := f.recheckWorkflows(ctx, view.project.Repo, view.params.Repository.RepositoryID, target.defaultBranch); err != nil || refusal != "" {
			if refusal != "" {
				return refusePrecondition(followUpFilingRefusedCode, refusal)
			}
			return err
		}
	}
	// Build the request, token included, before the dispatch marker: once the
	// marker is durable the only thing left that can fail is the send, and a
	// failed send is unproven by rule.
	request, err := f.forge.newCreateIssueRequest(
		ctx, target.repo, view.params.Title.Text, view.params.Body.Text, view.params.Labels, target.milestone)
	if err != nil {
		return err
	}
	// The identity is read after the request holds its token, not taken from
	// the target: the token is minted separately, so a registration that
	// changed while the target was resolved or the set was listed would
	// otherwise send this create as the new App.
	target.bot, err = f.identity.Resolve(ctx, target.repo.path())
	if err != nil {
		return err
	}
	if fault := dispatchIdentityFault(intent.PreDispatch, target.bot); fault != "" {
		return refusePrecondition(followUpFilingRefusedCode, fault)
	}
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		// Counted again under the writer lock: the comment dispatcher
		// starts attempts against the same cap from its own goroutine.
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
	// Returned-object boundary: a 201 is ledgered only when its issue would
	// also pass as a candidate. One that would not is unproven, and the
	// settled listing decides.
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

// recheckWorkflows reruns the trust profile's issues workflow check against a
// fresh audit at the default-branch tip. It returns a refusal reason for a
// definite answer (no profile, an unreadable or invalid profile, a profile for
// another repository, missing acceptance, or drift) and an error for a store
// fault or an audit that could not complete, which the next pass retries.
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

// settle resolves an unproven create: it waits the settle interval, lists
// the App's issues, and adopts the single candidate or records residual
// ambiguity. It never sends another create. When the ledger does not name
// the App the create was sent as, or the repository's App is no longer that
// one, no listing can find that create's issue, so the filing ends ambiguous
// without one.
func (f *FollowUpFiler) settle(ctx context.Context, filing approvedFiling, view filingView, since time.Time) error {
	intent := *view.intent
	// No listing can be held to an identity the ledger does not name, so this
	// outcome waits on neither the settle interval nor the live target.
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
		// A definite answer, not a listing failure: it does not wait out the
		// listing bound.
		if fault := dispatchIdentityFault(intent.PreDispatch, target.bot); fault != "" {
			f.failures.listingSettled(filing.instanceID)
			return f.recordAmbiguous(ctx, filing, view, fault)
		}
		candidates, err = f.candidates(ctx, view, target)
	}
	if err != nil {
		if f.failures.listingFailed(filing.instanceID) < followUpFilingListingBound {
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

// recordFiled runs the ledger write that records a filed issue. For a
// policy-approved filing it raises the filed notice in the same transaction,
// so the notice exists exactly when the issue is recorded and a crash cannot
// leave one without the other. The notice is raised even when the run's
// workflow closed while the create was in flight, because the issue is public
// either way.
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

// candidates lists the issues that could be this intent's create: authored
// by the App's bot account in the target repository, created in the intent's
// window, outside the pre-dispatch set, and not ledgered to another filing.
// target is the live target, which the caller has held to the intent's
// dispatching identity.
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

// refuse records a terminal refusal and its item in one transaction, so a
// refused filing never exists without the notice that explains it. response,
// when set, is the rejection the dispatched attempt just observed.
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

// recordAmbiguous records residual ambiguity and raises its item in one
// transaction (plan §5.17: the outcome and the item are one step).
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

// reportUnreadable raises the notice for a filing whose durable rows no
// longer pass the store's gates, and returns the read error. Nothing more is
// sent for such a filing: every ledger write re-runs the same gates. The
// notice does not say whether a create was sent before, because the intent
// that would say so is behind the same gates and does not read.
func (f *FollowUpFiler) reportUnreadable(ctx context.Context, ref filingRef, cause error) error {
	failed := fmt.Errorf("%w: %q: %w", errFollowUpFilingUnreadable, ref.instanceID, cause)
	if ref.projectID == "" {
		// A policy-approved or pending filing whose subject does not resolve
		// has no project to raise a notice in; the pass error carries it to
		// the log.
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
