package daemoncompose

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/intake"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const (
	intakeTestRepo   = "freeasinbird/freeside"
	intakeTestRepoID = int64(84958515)
	intakeTestLabel  = "freeside"
	intakeTestProj   = domain.ProjectID("project-label-intake")
)

type intakeFixture struct {
	store     *store.Store
	blobs     *signet.BlobStore
	attention *signet.Service
	engine    *engine.Engine
	now       time.Time
}

func newIntakeFixture(t *testing.T) intakeFixture {
	t.Helper()
	return openIntakeFixture(t, t.TempDir())
}

func openIntakeFixture(t *testing.T, root string) intakeFixture {
	t.Helper()
	st := storetest.Open(t, root+"/state.db", store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
	})
	blobs, err := signet.NewBlobStore(root + "/blobs")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	attention := signet.NewService(st, signet.WithBlobStore(blobs),
		signet.WithClock(func() time.Time { return now }))
	driver, err := execfake.NewStageDriverAt(root + "/driver")
	if err != nil {
		t.Fatal(err)
	}
	fetcher, err := specify.NewFetcher(st, blobs, nil)
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := engine.New(st, attention, driver, engine.WithSpecification(engine.SpecificationConfig{
		Fetcher: fetcher, Blobs: blobs, Now: func() time.Time { return now },
		PromptPackageDigest: domain.Digest(contentaddr.Sum([]byte("intake fixture prompt package"))),
	}))
	if err != nil {
		t.Fatal(err)
	}
	return intakeFixture{store: st, blobs: blobs, attention: attention, engine: workflow, now: now}
}

func (f intakeFixture) reconciler(
	initiators []IntakeInitiator, labeled []publish.LabelIssue, issueState map[int]string,
) *intakeReconciler {
	return &intakeReconciler{
		store: f.store, blobs: f.blobs, engine: f.engine, attention: f.attention,
		observeLabel: func(_ context.Context, _, _ string) (publish.LabelIssuesObservation, error) {
			return publish.LabelIssuesObservation{Issues: labeled, RepositoryID: intakeTestRepoID}, nil
		},
		observeIssue: func(_ context.Context, _ string, number int) (publish.IssueObservation, error) {
			state := issueState[number]
			if state == "" {
				state = "open"
			}
			return publish.IssueObservation{Number: number, State: state}, nil
		},
		initiators: initiators,
		now:        func() time.Time { return f.now },
	}
}

func intakePolicyKeys(t *testing.T, mode domain.InitiatorMode, modeSource domain.ProvenanceSource, wipCap int) []domain.PolicyKey {
	t.Helper()
	prov := func(source domain.ProvenanceSource) domain.KeyProvenance {
		return domain.KeyProvenance{Source: source, Digest: domain.Digest(contentaddr.Sum([]byte("intake-test-policy")))}
	}
	return []domain.PolicyKey{
		{Key: intake.PolicyRunWIPCap, Value: strconv.Itoa(wipCap), Provenance: prov(domain.ProvenancePreset)},
		{Key: intake.PolicyInitiatorMode, Value: string(mode), Provenance: prov(modeSource)},
		{Key: specify.PolicySpecApproval, Value: "true", Provenance: prov(domain.ProvenancePreset)},
		{Key: specify.PolicyMaxIterations, Value: "4", Provenance: prov(domain.ProvenancePreset)},
		{Key: specify.PolicyStageActiveTime, Value: "45m", Provenance: prov(domain.ProvenancePreset)},
		{Key: specify.PolicyResearchAllowlist, Value: "https://docs.example,https://api.github.com", Provenance: prov(domain.ProvenancePreset)},
		{Key: specify.PolicyResearchMaxBytes, Value: "1048576", Provenance: prov(domain.ProvenancePreset)},
		{Key: "paths", Value: "src/,docs/", Provenance: prov(domain.ProvenancePreset)},
	}
}

func intakeInitiatorFor(t *testing.T, mode domain.InitiatorMode, modeSource domain.ProvenanceSource, wipCap int) IntakeInitiator {
	t.Helper()
	return IntakeInitiator{
		Repo: intakeTestRepo, RepositoryID: intakeTestRepoID, Label: intakeTestLabel,
		ProjectID:         intakeTestProj,
		PolicyKeys:        intakePolicyKeys(t, mode, modeSource, wipCap),
		CommitAuthor:      engine.ProductionCommitAuthor{AppSlug: "freeside-bot", BotUserID: 12345},
		ExpectedCostUnits: 100, ComponentCount: 1,
	}
}

func labeledOpen(numbers ...int) []publish.LabelIssue {
	issues := make([]publish.LabelIssue, 0, len(numbers))
	for _, n := range numbers {
		issues = append(issues, publish.LabelIssue{Number: n, State: "open", HasLabel: true})
	}
	return issues
}

func (f intakeFixture) latestOccurrence(t *testing.T, issue int) domain.IntakeOccurrence {
	t.Helper()
	var o domain.IntakeOccurrence
	var found bool
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		o, found, err = tx.LatestIntakeOccurrence(t.Context(), intakeTestRepoID, issue, intakeTestLabel)
		return err
	}); err != nil {
		t.Fatalf("read occurrence: %v", err)
	}
	if !found {
		t.Fatalf("no occurrence for issue %d", issue)
	}
	return o
}

func (f intakeFixture) started(t *testing.T, specificationRunID domain.RunID) bool {
	t.Helper()
	present, err := engine.HasSpecificationDispatchMarker(t.Context(), f.store, specificationRunID)
	if err != nil {
		t.Fatalf("inspect marker: %v", err)
	}
	return present
}

func (f intakeFixture) proposalItem(t *testing.T, o domain.IntakeOccurrence) domain.AttentionItem {
	t.Helper()
	var item domain.AttentionItem
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		item, err = tx.GetAttentionItem(t.Context(), domain.ItemID(o.Admission.ProposalInstanceID))
		return err
	}); err != nil {
		t.Fatalf("read proposal item: %v", err)
	}
	return item
}

func TestIntakeProposeCreatesOneProposalPerOccurrence(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)

	for pass := 0; pass < 3; pass++ {
		r.reconcile(t.Context(), nil)
	}
	o := f.latestOccurrence(t, 7)
	if o.Ordinal != 1 {
		t.Fatalf("ordinal = %d, want 1 (re-observation must not allocate a new occurrence)", o.Ordinal)
	}
	if o.Admission == nil {
		t.Fatal("occurrence was not admitted")
	}
	item := f.proposalItem(t, o)
	if item.Type != domain.AttentionTaskProposal || item.Status != domain.StatusOpen {
		t.Fatalf("proposal item = type %q status %q, want open task_proposal", item.Type, item.Status)
	}
	if f.started(t, o.Admission.Subject.SpecificationRunID) {
		t.Fatal("propose mode must not start specification")
	}
}

func TestIntakeKillRecoveryConvergesOnAdmissionKey(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)

	first := openIntakeFixture(t, root)
	first.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)
	before := first.latestOccurrence(t, 7)
	if before.Admission == nil || !first.started(t, before.Admission.Subject.SpecificationRunID) {
		t.Fatal("first run should have admitted and started")
	}
	if err := first.store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	second := openIntakeFixture(t, root)
	second.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)
	after := second.latestOccurrence(t, 7)
	if after.Ordinal != before.Ordinal ||
		after.Admission == nil ||
		after.Admission.ProposalInstanceID != before.Admission.ProposalInstanceID ||
		after.Admission.Subject.SpecificationRunID != before.Admission.Subject.SpecificationRunID {
		t.Fatalf("restart diverged: before=%+v after=%+v", before.Admission, after.Admission)
	}
}

func TestIntakeFailsClosedOnReboundRepository(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)
	r := &intakeReconciler{
		store: f.store, blobs: f.blobs, engine: f.engine, attention: f.attention,
		observeLabel: func(_ context.Context, _, _ string) (publish.LabelIssuesObservation, error) {
			return publish.LabelIssuesObservation{Issues: labeledOpen(7), RepositoryID: intakeTestRepoID + 1}, nil
		},
		observeIssue: func(_ context.Context, _ string, number int) (publish.IssueObservation, error) {
			return publish.IssueObservation{Number: number, State: "open"}, nil
		},
		initiators: []IntakeInitiator{init}, now: func() time.Time { return f.now },
	}
	r.reconcile(t.Context(), nil)

	var found bool
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, found, _ = tx.LatestIntakeOccurrence(t.Context(), intakeTestRepoID, 7, intakeTestLabel)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("a rebound repository must not allocate an occurrence")
	}
}

func TestIntakeAdmitsNoObservationThatIsNotLabeledAndOpen(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)
	observed := []publish.LabelIssue{
		{Number: 7, State: "open", HasLabel: false},
		{Number: 8, State: "closed", HasLabel: true},
	}
	f.reconciler([]IntakeInitiator{init}, observed, nil).reconcile(t.Context(), nil)

	for _, issue := range []int{7, 8} {
		var found bool
		if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			_, found, err = tx.LatestIntakeOccurrence(t.Context(), intakeTestRepoID, issue, intakeTestLabel)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if found {
			t.Fatalf("issue %d allocated an occurrence from an observation that is not labeled and open", issue)
		}
	}
}

func TestIntakeProposalDoesNotOfferStartWithChanges(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)

	item := f.proposalItem(t, f.latestOccurrence(t, 7))
	for _, action := range item.RequestedDecision {
		if action == domain.ActionStartWithChanges {
			t.Fatalf("label proposal offers start_with_changes: %v", item.RequestedDecision)
		}
	}
	if !slices.Contains(item.RequestedDecision, domain.ActionStart) ||
		!slices.Contains(item.RequestedDecision, domain.ActionDecline) {
		t.Fatalf("label proposal offered set = %v, want start + decline", item.RequestedDecision)
	}
}

func TestIntakeAutoStartUnderCapStarts(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 1)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)

	r.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	if o.Refusal != nil {
		t.Fatalf("unexpected refusal %q", o.Refusal.Reason)
	}
	if !f.started(t, o.Admission.Subject.SpecificationRunID) {
		t.Fatal("authorized auto_start under cap must start specification")
	}
	if item := f.proposalItem(t, o); item.Status != domain.StatusResolved {
		t.Fatalf("auto_start card status = %q, want resolved", item.Status)
	}
	r.reconcile(t.Context(), nil)
}

func TestIntakeAutoStartPresetDowngrades(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenancePreset, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)

	r.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	if o.Refusal == nil || o.Refusal.Reason != domain.IntakeRefusalModeNotAuthorized {
		t.Fatalf("refusal = %+v, want mode_not_authorized", o.Refusal)
	}
	if f.started(t, o.Admission.Subject.SpecificationRunID) {
		t.Fatal("a downgraded auto_start must not start")
	}
	if item := f.proposalItem(t, o); item.Status != domain.StatusOpen {
		t.Fatalf("downgraded card status = %q, want open", item.Status)
	}
}

func TestIntakeAutoStartWIPCapRefusesBeyondAndSerializes(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 1)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7, 8), nil)

	r.reconcile(t.Context(), nil)
	first := f.latestOccurrence(t, 7)
	second := f.latestOccurrence(t, 8)
	if !f.started(t, first.Admission.Subject.SpecificationRunID) {
		t.Fatal("first occurrence should have taken the single WIP slot")
	}
	if second.Refusal == nil || second.Refusal.Reason != domain.IntakeRefusalWIPCapExhausted {
		t.Fatalf("second refusal = %+v, want wip_cap_exhausted", second.Refusal)
	}
	if f.started(t, second.Admission.Subject.SpecificationRunID) {
		t.Fatal("second occurrence must not start beyond the WIP cap")
	}
	if item := f.proposalItem(t, second); item.Status != domain.StatusOpen {
		t.Fatalf("refused card status = %q, want open (left an ordinary proposal)", item.Status)
	}
}

func TestIntakeAutoStartReleasesWIPWhenDecisionDoesNotTake(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	if o.Admission == nil {
		t.Fatal("occurrence was not admitted")
	}
	f.reconciler([]IntakeInitiator{init}, nil, map[int]string{7: "open"}).reconcile(t.Context(), nil)
	superseded := f.latestOccurrence(t, 7)
	if item := f.proposalItem(t, superseded); item.Status == domain.StatusOpen {
		t.Fatal("proposal card should have been superseded by the departure")
	}

	runID := superseded.Admission.Subject.SpecificationRunID
	var policy intake.IntakePolicy
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		resolved, err := tx.GetResolvedPolicy(t.Context(), runID)
		if err != nil {
			return err
		}
		policy, err = intake.ParseIntakePolicy(resolved)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := f.reconciler([]IntakeInitiator{init}, nil, map[int]string{7: "open"})
	if err := r.autoStart(t.Context(), init, superseded, policy); err != nil {
		t.Fatalf("autoStart: %v", err)
	}

	if f.started(t, runID) {
		t.Fatal("a superseded proposal must not launch a run")
	}
	var kinds []domain.TaskLifecycleFactKind
	var wip int
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		run, err := tx.GetRun(t.Context(), runID)
		if err != nil {
			return err
		}
		task, err := tx.GetTask(t.Context(), run.TaskID)
		if err != nil {
			return err
		}
		for _, fact := range task.LifecycleFacts {
			kinds = append(kinds, fact.Kind)
		}
		wip, err = countProjectWIPTasks(t.Context(), tx, intakeTestProj, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if wip != 0 {
		t.Fatalf("WIP tasks = %d, want 0 (the stranded start must be released)", wip)
	}
	if !slices.Equal(kinds, []domain.TaskLifecycleFactKind{domain.TaskLifecycleStarted, domain.TaskLifecycleAbandoned}) {
		t.Fatalf("lifecycle facts = %v, want started then abandoned (start recorded, then released)", kinds)
	}
}

func intakeRepoFiling() storetest.FollowUpFiling {
	return storetest.FollowUpFiling{
		ProjectID: "project-follow-up-filing", Repo: intakeTestRepo, RepositoryID: intakeTestRepoID,
	}
}

func (f intakeFixture) assertOriginDemoted(t *testing.T, issue int) domain.IntakeOccurrence {
	t.Helper()
	o := f.latestOccurrence(t, issue)
	if o.Admission == nil {
		t.Fatalf("issue %d was not admitted", issue)
	}
	if o.Refusal == nil || o.Refusal.Reason != domain.IntakeRefusalModeNotAuthorized {
		t.Fatalf("issue %d refusal = %+v, want mode_not_authorized", issue, o.Refusal)
	}
	if f.started(t, o.Admission.Subject.SpecificationRunID) {
		t.Fatalf("issue %d auto-started in a repository the daemon may have filed in", issue)
	}
	if item := f.proposalItem(t, o); item.Type != domain.AttentionTaskProposal || item.Status != domain.StatusOpen {
		t.Fatalf("issue %d card = type %q status %q, want an open task_proposal", issue, item.Type, item.Status)
	}
	return o
}

func TestIntakeNeverAutoStartsDaemonFiledIssue(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	storetest.LedgerFiledFollowUpIssue(t, f.store, intakeRepoFiling(), 7)
	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)
	present := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)

	present.reconcile(t.Context(), nil)
	first := f.assertOriginDemoted(t, 7)
	if first.Ordinal != 1 {
		t.Fatalf("first occurrence ordinal = %d, want 1", first.Ordinal)
	}

	f.reconciler([]IntakeInitiator{init}, nil, map[int]string{7: "open"}).reconcile(t.Context(), nil)
	if departed := f.latestOccurrence(t, 7); departed.State != domain.IntakeOccurrenceAbsent {
		t.Fatalf("occurrence state after the label left = %q, want %q", departed.State, domain.IntakeOccurrenceAbsent)
	}
	present.reconcile(t.Context(), nil)
	second := f.assertOriginDemoted(t, 7)
	if second.Ordinal != 2 {
		t.Fatalf("relabel occurrence ordinal = %d, want 2 (a new occurrence)", second.Ordinal)
	}
	if f.started(t, first.Admission.Subject.SpecificationRunID) {
		t.Fatal("the relabel started the first occurrence's run")
	}
}

func TestIntakeDemotesEveryIssueWhereDaemonMayHaveFiled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		file func(t *testing.T, st *store.Store)
	}{
		{"another issue is ledgered", func(t *testing.T, st *store.Store) {
			storetest.LedgerFiledFollowUpIssue(t, st, intakeRepoFiling(), 41)
		}},
		{"a create may have committed", func(t *testing.T, st *store.Store) {
			storetest.DispatchFollowUpFiling(t, st, intakeRepoFiling())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newIntakeFixture(t)
			tc.file(t, f.store)
			init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)
			r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)

			r.reconcile(t.Context(), nil)
			f.assertOriginDemoted(t, 7)
			r.reconcile(t.Context(), nil)
			f.assertOriginDemoted(t, 7)
		})
	}
}

func TestIntakeAutoStartsWhereDaemonNeverFiled(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	storetest.LedgerFiledFollowUpIssue(t, f.store, storetest.FollowUpFiling{
		ProjectID: "project-follow-up-filing", Repo: "freeasinbird/elsewhere", RepositoryID: intakeTestRepoID + 1,
	}, 7)
	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)

	f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	if o.Refusal != nil {
		t.Fatalf("unexpected refusal %q in a repository the daemon never filed in", o.Refusal.Reason)
	}
	if !f.started(t, o.Admission.Subject.SpecificationRunID) {
		t.Fatal("a filing in another repository must not stop auto_start here")
	}
}

func TestIntakeOperatorStartLaunchesDemotedCard(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	storetest.LedgerFiledFollowUpIssue(t, f.store, intakeRepoFiling(), 7)
	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	o := f.assertOriginDemoted(t, 7)

	started, err := f.attention.StartTaskProposalUnattended(t.Context(),
		domain.ItemID(o.Admission.ProposalInstanceID), "operator-start-7")
	if err != nil || !started {
		t.Fatalf("operator start on the demoted card: started = %v, err = %v", started, err)
	}
	r.reconcile(t.Context(), nil)
	if !f.started(t, o.Admission.Subject.SpecificationRunID) {
		t.Fatal("an operator start on a demoted card must launch on the next pass")
	}
}

func TestIntakeOriginGateRunsInTheStartWrite(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	if o.Admission == nil || o.Refusal != nil {
		t.Fatalf("occurrence = admission %v, refusal %+v; want admitted and unrefused", o.Admission != nil, o.Refusal)
	}

	storetest.LedgerFiledFollowUpIssue(t, f.store, intakeRepoFiling(), 41)
	authorized := intake.IntakePolicy{
		WIPCap: 5, Mode: domain.InitiatorModeAutoStart, ModeProvenance: domain.ProvenanceOverride,
	}
	if err := r.autoStart(t.Context(), init, o, authorized); err != nil {
		t.Fatalf("autoStart: %v", err)
	}
	f.assertOriginDemoted(t, 7)
	var wip int
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		wip, err = countProjectWIPTasks(t.Context(), tx, intakeTestProj, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if wip != 0 {
		t.Fatalf("WIP tasks = %d, want 0 (a demoted occurrence records no start)", wip)
	}
}

func TestIntakeOriginGateFailsClosedOnUnreadableLedger(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	f := openIntakeFixture(t, root)
	instance := storetest.DispatchFollowUpFiling(t, f.store, intakeRepoFiling())
	raw, err := sql.Open("sqlite", root+"/state.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	var approvedDigest string
	if err := raw.QueryRowContext(t.Context(),
		`SELECT selected_digest FROM effect_proposal_decisions WHERE instance_id = ?`, instance,
	).Scan(&approvedDigest); err != nil {
		t.Fatal(err)
	}
	rewrite := func(action string, selected any) {
		t.Helper()
		result, err := raw.ExecContext(t.Context(),
			`UPDATE effect_proposal_decisions SET action = ?, selected_digest = ? WHERE instance_id = ?`,
			action, selected, instance)
		if err != nil {
			t.Fatal(err)
		}
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			t.Fatalf("rewrite the filing decision to %s changed %d rows, %v", action, changed, err)
		}
	}
	rewrite(string(domain.ActionDecline), nil)

	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	if o.Admission == nil {
		t.Fatal("occurrence was not admitted")
	}
	if o.Refusal != nil {
		t.Fatalf("an unreadable ledger recorded refusal %q; the pass must record nothing", o.Refusal.Reason)
	}
	if f.started(t, o.Admission.Subject.SpecificationRunID) {
		t.Fatal("an unreadable ledger must not auto-start")
	}
	if err := r.decide(t.Context(), init, o); !errors.Is(err, store.ErrRowInconsistent) {
		t.Fatalf("decide over an unreadable ledger: err = %v, want %v", err, store.ErrRowInconsistent)
	}

	rewrite(string(domain.ActionApprove), approvedDigest)
	r.reconcile(t.Context(), nil)
	f.assertOriginDemoted(t, 7)
}

func TestCountProjectWIPTasksCountsTasksNotRuns(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	ctx := t.Context()
	ts := time.Date(2026, 9, 12, 12, 0, 0, 0, time.UTC)
	source := func(issue int) domain.SpecificationSource {
		return domain.SpecificationSource{Kind: domain.SpecificationSourceIssueSubject, IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: issue}}
	}
	var wipTask domain.TaskID
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		task, err := tx.GetOrCreateTask(ctx, "project", source(1))
		if err != nil {
			return err
		}
		wipTask = task.ID
		for _, run := range []domain.RunID{"run-a", "run-b"} {
			if err := tx.PutRun(ctx, domain.Run{
				ID: run, ProjectID: "project", TaskID: task.ID,
				SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{},
			}); err != nil {
				return err
			}
			if err := tx.RecordTaskLifecycleFact(ctx, task.ID, domain.TaskLifecycleFact{
				Kind: domain.TaskLifecycleStarted, RunID: run, SourceID: "start:" + string(run), RecordedAt: ts,
			}); err != nil {
				return err
			}
		}
		_, err = tx.GetOrCreateTask(ctx, "project", source(2))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var all, excludingWIP int
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if all, err = countProjectWIPTasks(ctx, tx, "project", ""); err != nil {
			return err
		}
		excludingWIP, err = countProjectWIPTasks(ctx, tx, "project", wipTask)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if all != 1 {
		t.Fatalf("WIP tasks = %d, want 1 (two runs of one task use one slot)", all)
	}
	if excludingWIP != 0 {
		t.Fatalf("WIP tasks excluding the admitted task = %d, want 0", excludingWIP)
	}

	recordHold := func(hold domain.RunHoldObservation) int {
		t.Helper()
		hold.RunID, hold.FirstObservedAt, hold.LastObservedAt = "run-b", ts, ts
		if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.RecordRunHold(ctx, hold)
		}); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			count, err = countProjectWIPTasks(ctx, tx, "project", "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if waiting := recordHold(domain.RunHoldObservation{
		Reason:        domain.HoldPrerequisitesUnmerged,
		Prerequisites: &domain.PrerequisiteHold{Issues: []domain.UnmergedPrerequisite{{IssueNumber: 1}}},
	}); waiting != 0 {
		t.Fatalf("WIP tasks while one waits for a prerequisite = %d, want 0", waiting)
	}
	if held := recordHold(domain.RunHoldObservation{Reason: domain.HoldUpdateDrain}); held != 1 {
		t.Fatalf("WIP tasks under another hold = %d, want 1", held)
	}
}

func TestIntakeWorkItemCarriesNoIssueContent(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)

	o := f.latestOccurrence(t, 7)
	doc := string(intakeWorkItemDocument(o))
	if !strings.Contains(doc, "issue: 7") || !strings.Contains(doc, "initiator_label: freeside") {
		t.Fatalf("work-item document missing coordinates: %q", doc)
	}
	var run domain.Run
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(t.Context(), o.Admission.Subject.SpecificationRunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if run.SpecDigest != domain.Digest(contentaddr.Sum(intakeWorkItemDocument(o))) {
		t.Fatal("reserved run spec digest is not the coordinate work-item digest")
	}
	wantCampaign, err := engine.ProductionCampaignIDForImplementation(intakeImplementationRunID(o))
	if err != nil {
		t.Fatal(err)
	}
	if run.CampaignID != wantCampaign || run.AttemptNumber != 1 {
		t.Fatalf("reserved run lineage = %q/%d, want %q/1", run.CampaignID, run.AttemptNumber, wantCampaign)
	}
}

func TestIntakeSupersedesDepartedProposal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		state      string
		wantState  domain.IntakeOccurrenceState
		wantReason domain.IntakeSupersessionReason
	}{
		{"label removed", "open", domain.IntakeOccurrenceAbsent, domain.IntakeSupersededLabelRemoved},
		{"issue closed", "closed", domain.IntakeOccurrenceClosed, domain.IntakeSupersededIssueClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newIntakeFixture(t)
			init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
			present := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
			present.reconcile(t.Context(), nil)
			before := f.latestOccurrence(t, 7)
			if before.Admission == nil {
				t.Fatal("occurrence was not admitted")
			}
			departed := f.reconciler([]IntakeInitiator{init}, nil, map[int]string{7: tc.state})
			departed.reconcile(t.Context(), nil)
			after := f.latestOccurrence(t, 7)
			if after.State != tc.wantState {
				t.Fatalf("state = %q, want %q", after.State, tc.wantState)
			}
			if after.Supersession == nil || after.Supersession.Reason != tc.wantReason {
				t.Fatalf("supersession = %+v, want %q", after.Supersession, tc.wantReason)
			}
			if item := f.proposalItem(t, after); item.Status != domain.StatusSuperseded {
				t.Fatalf("card status = %q, want superseded", item.Status)
			}
		})
	}
}

func TestIntakeDoesNotSupersedeDecidedProposal(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)
	present := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	present.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	if !f.started(t, o.Admission.Subject.SpecificationRunID) {
		t.Fatal("occurrence should have auto-started")
	}
	departed := f.reconciler([]IntakeInitiator{init}, nil, map[int]string{7: "open"})
	departed.reconcile(t.Context(), nil)
	after := f.latestOccurrence(t, 7)
	if after.Supersession != nil {
		t.Fatalf("a decided proposal must not be superseded, got %+v", after.Supersession)
	}
}

func TestIntakeLaunchesDepartedDecidedStart(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)

	if _, err := f.attention.StartTaskProposalUnattended(t.Context(),
		domain.ItemID(o.Admission.ProposalInstanceID), "operator-start-7"); err != nil {
		t.Fatal(err)
	}
	if f.started(t, o.Admission.Subject.SpecificationRunID) {
		t.Fatal("recording the decision must not itself launch")
	}

	f.reconciler([]IntakeInitiator{init}, nil, map[int]string{7: "open"}).reconcile(t.Context(), nil)
	after := f.latestOccurrence(t, 7)
	if !f.started(t, after.Admission.Subject.SpecificationRunID) {
		t.Fatal("a departed decided start must launch before the occurrence retires")
	}
	if after.State == domain.IntakeOccurrencePresent {
		t.Fatalf("occurrence should have retired, state = %q", after.State)
	}
}

func TestIntakeDefersDepartureUntilDecidedStartLaunches(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)

	if _, err := f.attention.StartTaskProposalUnattended(t.Context(),
		domain.ItemID(o.Admission.ProposalInstanceID), "op-7"); err != nil {
		t.Fatal(err)
	}
	r := f.reconciler([]IntakeInitiator{init}, nil, map[int]string{7: "open"})
	if err := r.advanceDeparture(t.Context(), o); !errors.Is(err, errIntakeDeferDepartureRetire) {
		t.Fatalf("advanceDeparture on a decided-but-unstarted proposal: err = %v, want defer", err)
	}
	if after := f.latestOccurrence(t, 7); after.State != domain.IntakeOccurrencePresent {
		t.Fatalf("deferred occurrence must stay present, state = %q", after.State)
	}
}

func TestIntakeRequiresForgeHostInAllowlist(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	for i := range init.PolicyKeys {
		if init.PolicyKeys[i].Key == specify.PolicyResearchAllowlist {
			init.PolicyKeys[i].Value = "https://docs.example"
		}
	}
	f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)

	var found bool
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		o, ok, err := tx.LatestIntakeOccurrence(t.Context(), intakeTestRepoID, 7, intakeTestLabel)
		found = ok && o.Admission != nil
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("an allowlist omitting the forge host must not admit")
	}
}

func TestIntakeCrossRepoProjectRefusedAtMint(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	foreign, err := domain.NewProject(intakeTestProj, "someone/other", 99999999)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RegisterProject(t.Context(), foreign)
	}); err != nil {
		t.Fatal(err)
	}
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	if o.Admission != nil {
		t.Fatal("a cross-repo project must not admit an occurrence")
	}
}

func TestIntakeUnadmittedDepartureAdvances(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	foreign, err := domain.NewProject(intakeTestProj, "someone/other", 99999999)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RegisterProject(t.Context(), foreign)
	}); err != nil {
		t.Fatal(err)
	}
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)
	before := f.latestOccurrence(t, 7)
	if before.Admission != nil {
		t.Fatal("a cross-repo project must not admit the occurrence")
	}
	if before.State != domain.IntakeOccurrencePresent {
		t.Fatalf("unadmitted occurrence state = %q, want present", before.State)
	}
	f.reconciler([]IntakeInitiator{init}, nil, map[int]string{7: "open"}).reconcile(t.Context(), nil)
	after := f.latestOccurrence(t, 7)
	if after.State != domain.IntakeOccurrenceAbsent {
		t.Fatalf("departed unadmitted occurrence state = %q, want absent", after.State)
	}
	f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)
	relabeled := f.latestOccurrence(t, 7)
	if relabeled.Ordinal != before.Ordinal+1 {
		t.Fatalf("re-label ordinal = %d, want %d (a fresh occurrence)", relabeled.Ordinal, before.Ordinal+1)
	}
}

func TestIntakeRegistersOwnProjectAndAdmits(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	if o.Admission == nil {
		t.Fatal("the loop should register the occurrence's own project and admit")
	}
	var project domain.Project
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		project, err = tx.GetProject(t.Context(), intakeTestProj)
		return err
	}); err != nil {
		t.Fatalf("project authority was not registered: %v", err)
	}
	if project.RepositoryID != intakeTestRepoID {
		t.Fatalf("project repository = %d, want %d", project.RepositoryID, intakeTestRepoID)
	}
}

func authorizedAutoStart(wipCap int) intake.IntakePolicy {
	return intake.IntakePolicy{WIPCap: wipCap, Mode: domain.InitiatorModeAutoStart, ModeProvenance: domain.ProvenanceOverride}
}

func (f intakeFixture) holdsSlot(t *testing.T, o domain.IntakeOccurrence) bool {
	t.Helper()
	var wip bool
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		run, err := tx.GetRun(t.Context(), o.Admission.Subject.SpecificationRunID)
		if err != nil {
			return err
		}
		task, err := tx.GetTask(t.Context(), run.TaskID)
		wip = domain.TaskWIP(task)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return wip
}

func (f intakeFixture) strandStart(t *testing.T, o domain.IntakeOccurrence) {
	t.Helper()
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.AdmitTaskStart(t.Context(), o.Admission.Subject.SpecificationRunID, f.now, 5)
	}); err != nil {
		t.Fatal(err)
	}
	if !f.holdsSlot(t, o) {
		t.Fatal("the stranded start should hold a slot")
	}
}

func (f intakeFixture) operatorStartLaunches(t *testing.T, r *intakeReconciler, o domain.IntakeOccurrence) {
	t.Helper()
	started, err := f.attention.StartTaskProposalUnattended(t.Context(),
		domain.ItemID(o.Admission.ProposalInstanceID), "operator-start-"+strconv.Itoa(o.IssueNumber))
	if err != nil || !started {
		t.Fatalf("operator start on the released card: started = %v, err = %v", started, err)
	}
	r.reconcile(t.Context(), nil)
	if !f.started(t, o.Admission.Subject.SpecificationRunID) {
		t.Fatal("an operator start on a released card must launch on the next pass")
	}
	if !f.holdsSlot(t, o) {
		t.Fatal("the launched run must hold its slot")
	}
}

func TestIntakeReleasesStrandedStartOnOriginDemotion(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	f.strandStart(t, o)

	storetest.LedgerFiledFollowUpIssue(t, f.store, intakeRepoFiling(), 7)
	if err := r.autoStart(t.Context(), init, o, authorizedAutoStart(5)); err != nil {
		t.Fatalf("autoStart: %v", err)
	}
	f.assertOriginDemoted(t, 7)
	if f.holdsSlot(t, o) {
		t.Fatal("a demoted retry must release the stranded start")
	}
	f.operatorStartLaunches(t, r, o)
}

func TestIntakeReleasesStrandedStartOnWIPCapRefusal(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7, 8), nil)
	r.reconcile(t.Context(), nil)
	stranded, other := f.latestOccurrence(t, 7), f.latestOccurrence(t, 8)
	f.strandStart(t, other)
	f.strandStart(t, stranded)

	if err := r.autoStart(t.Context(), init, stranded, authorizedAutoStart(1)); err != nil {
		t.Fatalf("autoStart: %v", err)
	}
	if o := f.latestOccurrence(t, 7); o.Refusal == nil || o.Refusal.Reason != domain.IntakeRefusalWIPCapExhausted {
		t.Fatalf("refusal = %+v, want wip_cap_exhausted", o.Refusal)
	}
	if f.holdsSlot(t, stranded) {
		t.Fatal("a cap-refused retry must release the stranded start")
	}
	if !f.holdsSlot(t, other) {
		t.Fatal("the other task's slot must stay held")
	}
}

func TestIntakeReleasesStrandedStartOnSubjectInputRefusal(t *testing.T) {
	t.Parallel()
	for _, reason := range []domain.IntakeStartRefusalReason{
		domain.IntakeRefusalSubjectInputMissing, domain.IntakeRefusalSubjectInputStale,
	} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()
			f := newIntakeFixture(t)
			init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
			r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
			r.reconcile(t.Context(), nil)
			o := f.latestOccurrence(t, 7)
			f.strandStart(t, o)

			if err := r.refuse(t.Context(), o, reason); err != nil {
				t.Fatalf("refuse: %v", err)
			}
			if after := f.latestOccurrence(t, 7); after.Refusal == nil || after.Refusal.Reason != reason {
				t.Fatalf("refusal = %+v, want %q", after.Refusal, reason)
			}
			if f.holdsSlot(t, o) {
				t.Fatal("a subject-input refusal must release the stranded start")
			}
		})
	}
}

func TestIntakeReleasesStrandedStartOnDeparture(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"open", "closed"} {
		t.Run("issue "+state, func(t *testing.T) {
			t.Parallel()
			f := newIntakeFixture(t)
			init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
			f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil).reconcile(t.Context(), nil)
			o := f.latestOccurrence(t, 7)
			f.strandStart(t, o)

			f.reconciler([]IntakeInitiator{init}, nil, map[int]string{7: state}).reconcile(t.Context(), nil)
			after := f.latestOccurrence(t, 7)
			if after.State == domain.IntakeOccurrencePresent || after.Supersession == nil {
				t.Fatalf("occurrence = state %q, supersession %+v; want departed and superseded", after.State, after.Supersession)
			}
			if f.holdsSlot(t, o) {
				t.Fatal("a departure must release the stranded start")
			}
		})
	}
}

func TestIntakeReleasesStrandedStartRefusedBeforeTheFix(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	f.strandStart(t, o)
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.RecordIntakeRefusal(t.Context(), o.RepositoryID, o.IssueNumber, o.Label, o.Ordinal,
			domain.IntakeRefusalModeNotAuthorized, f.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	r.reconcile(t.Context(), nil)
	if f.holdsSlot(t, o) {
		t.Fatal("the next pass must release a stranded start refused before the fix")
	}
	r.reconcile(t.Context(), nil)
	var kinds []domain.TaskLifecycleFactKind
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		run, err := tx.GetRun(t.Context(), o.Admission.Subject.SpecificationRunID)
		if err != nil {
			return err
		}
		task, err := tx.GetTask(t.Context(), run.TaskID)
		for _, fact := range task.LifecycleFacts {
			kinds = append(kinds, fact.Kind)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kinds, []domain.TaskLifecycleFactKind{domain.TaskLifecycleStarted, domain.TaskLifecycleAbandoned}) {
		t.Fatalf("lifecycle facts = %v, want one start and its release", kinds)
	}
	f.operatorStartLaunches(t, r, o)
}

func TestIntakeKeepsDecidedStartSlot(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	f.strandStart(t, o)
	if _, err := f.attention.StartTaskProposalUnattended(t.Context(),
		domain.ItemID(o.Admission.ProposalInstanceID), "operator-start-7"); err != nil {
		t.Fatal(err)
	}

	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return r.releaseStrandedStart(t.Context(), tx, o)
	}); err != nil {
		t.Fatalf("releaseStrandedStart: %v", err)
	}
	if !f.holdsSlot(t, o) {
		t.Fatal("a refusal's release must not touch a decided start")
	}
	departed := f.reconciler([]IntakeInitiator{init}, nil, map[int]string{7: "open"})
	if err := departed.advanceDeparture(t.Context(), o); !errors.Is(err, errIntakeDeferDepartureRetire) {
		t.Fatalf("advanceDeparture: err = %v, want defer", err)
	}
	if !f.holdsSlot(t, o) {
		t.Fatal("a departure must not release a decided start")
	}
	r.reconcile(t.Context(), nil)
	if !f.started(t, o.Admission.Subject.SpecificationRunID) || !f.holdsSlot(t, o) {
		t.Fatal("the decided start must launch and keep its slot")
	}
}

func TestIntakeOperatorAbandonedDecidedStartStaysDown(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	o := f.latestOccurrence(t, 7)
	f.strandStart(t, o)
	if _, err := f.attention.StartTaskProposalUnattended(t.Context(),
		domain.ItemID(o.Admission.ProposalInstanceID), "operator-start-7"); err != nil {
		t.Fatal(err)
	}
	runID := o.Admission.Subject.SpecificationRunID
	var taskID domain.TaskID
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		run, err := tx.GetRun(t.Context(), runID)
		if err != nil {
			return err
		}
		taskID = run.TaskID
		_, err = tx.AbandonTask(t.Context(), taskID, f.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	r.reconcile(t.Context(), nil)
	if f.started(t, runID) {
		t.Fatal("an operator-abandoned start must not relaunch")
	}
	var kinds []domain.TaskLifecycleFactKind
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		task, err := tx.GetTask(t.Context(), taskID)
		for _, fact := range task.LifecycleFacts {
			kinds = append(kinds, fact.Kind)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kinds, []domain.TaskLifecycleFactKind{domain.TaskLifecycleStarted, domain.TaskLifecycleAbandoned}) {
		t.Fatalf("lifecycle facts = %v, want the start and its operator abandonment only", kinds)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, _, err := tx.CloseTaskWorkflow(t.Context(), taskID, 1, f.now)
		return err
	}); err != nil {
		t.Fatalf("close the abandoned episode: %v", err)
	}
}

func TestIntakeReleaseLeavesAnotherOccurrencesStart(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	auto := intakeInitiatorFor(t, domain.InitiatorModeAutoStart, domain.ProvenanceOverride, 5)
	f.reconciler([]IntakeInitiator{auto}, labeledOpen(7), nil).reconcile(t.Context(), nil)
	first := f.latestOccurrence(t, 7)
	if !f.started(t, first.Admission.Subject.SpecificationRunID) {
		t.Fatal("the first occurrence should have auto-started")
	}
	f.reconciler([]IntakeInitiator{auto}, nil, map[int]string{7: "open"}).reconcile(t.Context(), nil)
	propose := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{propose}, labeledOpen(7), nil)
	r.reconcile(t.Context(), nil)
	second := f.latestOccurrence(t, 7)
	if second.Ordinal != 2 || second.Admission == nil {
		t.Fatalf("relabel occurrence = ordinal %d, admitted %v; want an admitted second occurrence", second.Ordinal, second.Admission != nil)
	}
	if !f.holdsSlot(t, first) {
		t.Fatal("the first occurrence's launched run should hold the task's slot")
	}

	if err := r.refuse(t.Context(), second, domain.IntakeRefusalSubjectInputMissing); err != nil {
		t.Fatalf("refuse: %v", err)
	}
	if err := r.advanceDeparture(t.Context(), second); err != nil {
		t.Fatalf("advanceDeparture: %v", err)
	}
	if !f.holdsSlot(t, first) {
		t.Fatal("releasing the second occurrence must not end the first occurrence's episode")
	}
}

func TestIntakeDefersOccurrenceWhileProjectNotReady(t *testing.T) {
	t.Parallel()
	f := newIntakeFixture(t)
	init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
	r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
	r.gate = func(_ context.Context, _ *store.ReadTx, project domain.ProjectID) error {
		return &domain.ProjectNotReadyError{ProjectID: project, NotPassed: []domain.ProjectReadinessResult{{
			Check: domain.ProjectReadinessRepositoryBase, Status: domain.ProjectReadinessFailed, Detail: "no default branch",
		}}}
	}

	if err := r.reconcilePresent(t.Context(), init, 7); !errors.Is(err, domain.ErrProjectNotReady) {
		t.Fatalf("reconcile = %v, want ErrProjectNotReady", err)
	}
	if o := f.latestOccurrence(t, 7); o.Admission != nil {
		t.Fatalf("occurrence admitted while the project was not ready: %+v", o.Admission)
	}

	r.gate = nil
	if err := r.reconcilePresent(t.Context(), init, 7); err != nil {
		t.Fatalf("reconcile once ready: %v", err)
	}
	o := f.latestOccurrence(t, 7)
	if o.Ordinal != 1 || o.Admission == nil {
		t.Fatalf("occurrence = ordinal %d admission %+v, want the first occurrence admitted", o.Ordinal, o.Admission)
	}
}

func TestIntakeDefersOccurrenceWhileIssueClaimed(t *testing.T) {
	t.Parallel()
	expires := time.Date(2026, 12, 6, 18, 30, 0, 0, time.UTC)
	for name, refusal := range map[string]error{
		"claimed":   &signet.IssueClaimedError{Issue: "issue 7", Holder: "hand-run session", ExpiresAt: &expires},
		"unchecked": &signet.IssueClaimUncheckedError{Issue: "issue 7", Cause: errors.New("GitHub is down")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIntakeFixture(t)
			init := intakeInitiatorFor(t, domain.InitiatorModePropose, domain.ProvenanceOverride, 5)
			r := f.reconciler([]IntakeInitiator{init}, labeledOpen(7), nil)
			r.checkClaim = func(_ context.Context, issue domain.IssueSubjectRef) error {
				if issue != (domain.IssueSubjectRef{Repo: init.Repo, RepositoryID: init.RepositoryID, IssueNumber: 7}) {
					t.Errorf("checked issue = %+v", issue)
				}
				return refusal
			}

			if err := r.reconcilePresent(t.Context(), init, 7); !errors.Is(err, refusal) {
				t.Fatalf("reconcile = %v, want %v", err, refusal)
			}
			if o := f.latestOccurrence(t, 7); o.Admission != nil {
				t.Fatalf("occurrence admitted while the issue's claim held it: %+v", o.Admission)
			}
			var logged bytes.Buffer
			if err := r.reconcileInitiator(t.Context(), init, slog.New(slog.NewTextHandler(&logged, nil))); err != nil {
				t.Fatalf("reconcile initiator: %v", err)
			}
			if got := logged.String(); !strings.Contains(got, "level=INFO msg=\"label-intake occurrence deferred\"") ||
				!strings.Contains(got, refusal.Error()) || strings.Contains(got, "level=ERROR") {
				t.Fatalf("log = %s, want one deferral naming the claim", got)
			}

			r.checkClaim = func(context.Context, domain.IssueSubjectRef) error { return nil }
			if err := r.reconcilePresent(t.Context(), init, 7); err != nil {
				t.Fatalf("reconcile once released: %v", err)
			}
			if o := f.latestOccurrence(t, 7); o.Ordinal != 1 || o.Admission == nil {
				t.Fatalf("occurrence = ordinal %d admission %+v, want the first occurrence admitted", o.Ordinal, o.Admission)
			}
		})
	}
}
