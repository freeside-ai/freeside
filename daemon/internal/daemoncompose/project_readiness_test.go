package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const readinessProject = domain.ProjectID("project-widgets")

var (
	readinessReviewDigest = domain.Digest("sha256:" + strings.Repeat("d", 64))
	// readinessRecipe is the recipe selectorImage builds from.
	readinessRecipe = domain.Digest("sha256:" + strings.Repeat("1", 64))
)

// fakeBotIdentity resolves the App bot, or fails with err.
type fakeBotIdentity struct{ err error }

func (f *fakeBotIdentity) Resolve(context.Context, string) (publish.AppBotIdentity, error) {
	return publish.AppBotIdentity{}, f.err
}

// readinessFixture is an evaluator over a store holding one image that
// serves selectorBase, with a GitHub whose answers each test sets.
type readinessFixture struct {
	t         *testing.T
	store     *store.Store
	attention *signet.Service
	now       time.Time
	tipErr    error
	fetchID   int64
	fetches   int
	bot       *fakeBotIdentity
	base      *baseInputsMemo
	// authority is what the project's settings grant, which the
	// evaluator reads live; settingsErr refuses them instead.
	authority   engine.ProjectAuthority
	settingsErr error
	agentImage  domain.ImageRef
}

func newReadinessFixture(t *testing.T) *readinessFixture {
	t.Helper()
	image := selectorImage(t, selectorBase, "a", "e")
	f := &readinessFixture{
		t: t, store: selectorStore(t, image),
		now:     time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC),
		fetchID: selectorRepositoryID, bot: &fakeBotIdentity{},
		base: selectorBaseInputs("a", nil),
		authority: engine.ProjectAuthority{
			ProjectID: readinessProject, Repo: selectorRepo, RepositoryID: selectorRepositoryID,
			BaseRef: "main", ApprovedRecipe: readinessRecipe,
		},
		agentImage: image.ImageRef,
	}
	f.attention = signet.NewService(f.store)
	f.trust(readinessReviewDigest, selectorRepositoryID)
	return f
}

// trust activates a new trust profile revision; patterns only vary its
// digest so each call records a new revision.
func (f *readinessFixture) trust(review domain.Digest, repositoryID int64, patterns ...string) {
	f.t.Helper()
	f.trustRepo(f.authority.Repo, review, repositoryID, patterns...)
}

func (f *readinessFixture) trustRepo(repo string, review domain.Digest, repositoryID int64, patterns ...string) {
	f.t.Helper()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: repositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: review},
		ProtectedPaths:             domain.ProtectedPathConfig{ExtraVerificationControlPatterns: patterns},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.WriteInternal(f.t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordTrustProfile(f.t.Context(), profile, f.now)
	}); err != nil {
		f.t.Fatal(err)
	}
}

// evaluator composes the project's evaluator. composed is the settings
// revisions of the start, nil for a settings-file composition; a store
// composition starts with its project at the composed project revision.
func (f *readinessFixture) evaluator(composed *domain.SettingsRevisions) *projectReadinessEvaluator {
	if composed != nil {
		f.authority.SettingsRevision = composed.Project
	}
	return &projectReadinessEvaluator{
		store: f.store, project: f.authority.ProjectID, composed: composed,
		authority: func(context.Context, *store.ReadTx, domain.ProjectID) (engine.ProjectAuthority, error) {
			if f.settingsErr != nil {
				return engine.ProjectAuthority{}, errors.Join(engine.ErrProjectSettingsRefused, f.settingsErr)
			}
			return f.authority, nil
		},
		agentImage: f.agentImage, reviewConfigurationDigest: readinessReviewDigest,
		github: projectReadinessGitHub{
			observeTip: func(_ context.Context, _, branch string) (string, error) {
				if f.tipErr != nil {
					return "", f.tipErr
				}
				if branch != "main" {
					return "", &publish.APIError{Status: 404, RequestPath: "/repos/owner/repo/git/ref/heads/" + branch}
				}
				return selectorBase, nil
			},
			fetchTip: func(context.Context, string, string, string, string) (int64, error) {
				f.fetches++
				return f.fetchID, nil
			},
			appBotIdentity: f.bot,
			baseInputs:     readBase(f.base),
		},
		now: func() time.Time { return f.now },
	}
}

// readBase adapts a base memo to the evaluator's per-repository reader.
func readBase(memo *baseInputsMemo) func(
	context.Context, readinessRepository, string, domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error) {
	return func(
		ctx context.Context, _ readinessRepository, baseSHA string, layout domain.ProjectImageInputLayout,
	) (domain.ProjectImageBaseInputs, error) {
		return memo.read(ctx, baseSHA, layout)
	}
}

func (f *readinessFixture) doctor() operations.Doctor {
	return operations.Doctor{
		Store: f.store, Attention: f.attention, ProjectID: "project-system",
		Now: func() time.Time { return f.now },
	}
}

// evaluate runs a full evaluation, as the doctor pass does.
func (f *readinessFixture) evaluate(e *projectReadinessEvaluator) domain.ProjectReadiness {
	f.t.Helper()
	observation, ok, err := e.observe(f.t.Context())
	if err != nil || !ok {
		f.t.Fatalf("observe: ok %v, err %v", ok, err)
	}
	readiness, err := e.commit(f.t.Context(), observation, f.doctor())
	if err != nil {
		f.t.Fatal(err)
	}
	return readiness
}

func (f *readinessFixture) refresh(e *projectReadinessEvaluator) {
	f.t.Helper()
	if err := e.refresh(f.t.Context(), f.doctor()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *readinessFixture) stored(settings *domain.SettingsRevisions) domain.ProjectReadiness {
	f.t.Helper()
	var readiness domain.ProjectReadiness
	if err := f.store.Read(f.t.Context(), func(tx *store.ReadTx) error {
		var err error
		readiness, err = tx.ProjectReadiness(f.t.Context(), f.authority.ProjectID, settings)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return readiness
}

// openCards returns the open project_not_ready cards.
func (f *readinessFixture) openCards() []domain.AttentionItem {
	f.t.Helper()
	snapshots, err := f.attention.ListAttentionItems(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	var cards []domain.AttentionItem
	for _, snapshot := range snapshots {
		item := snapshot.Item
		if item.Status == domain.StatusOpen && item.HealthDiagnostic != nil &&
			item.HealthDiagnostic.Code == operations.ProjectNotReadyCode {
			cards = append(cards, item)
		}
	}
	return cards
}

// operatingGate is the store's operating-state predicate, which holds every
// unattended admission under blocking_system_health while a card is open.
func (f *readinessFixture) operatingGate() error {
	f.t.Helper()
	return f.store.Read(f.t.Context(), func(tx *store.ReadTx) error {
		return tx.RequireUnattendedOperationOpen(f.t.Context())
	})
}

func status(t *testing.T, readiness domain.ProjectReadiness, check domain.ProjectReadinessCheck) domain.ProjectReadinessResult {
	t.Helper()
	result, ok := readiness.Result(check)
	if !ok {
		t.Fatalf("record has no %s result: %+v", check, readiness)
	}
	return result
}

// TestProjectReadinessBreakAndRepair: a broken trust profile, seen by the
// pre-dispatch refresh, opens one Advisory card naming the project and
// trust_profile, and the readiness gate refuses the project while the
// operating gate stays open (#3212); repairing it concludes the card and
// the gate passes.
func TestProjectReadinessBreakAndRepair(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	e := f.evaluator(nil)
	if readiness := f.evaluate(e); !readiness.Ready() {
		t.Fatalf("fresh project not ready: %+v", readiness.NotPassed())
	}
	if cards := f.openCards(); len(cards) != 0 {
		t.Fatalf("ready project has cards %+v", cards)
	}
	f.trust(readinessReviewDigest, selectorRepositoryID+1, "broken/**")
	f.refresh(e)
	cards := f.openCards()
	if len(cards) != 1 {
		t.Fatalf("broken profile: %d open cards, want 1", len(cards))
	}
	card := cards[0]
	if card.ProjectID != readinessProject || card.Posture == nil || *card.Posture != domain.HealthPostureAdvisory ||
		!strings.Contains(card.Reason, string(readinessProject)) ||
		!strings.Contains(card.Reason, string(domain.ProjectReadinessTrustProfile)) {
		t.Fatalf("card = %+v", card)
	}
	if err := f.operatingGate(); err != nil {
		t.Fatalf("operating gate with the card open = %v, want open", err)
	}
	if err := f.gateErr(e, readinessProject); !errors.Is(err, domain.ErrProjectNotReady) {
		t.Fatalf("readiness gate with the card open = %v, want ErrProjectNotReady", err)
	}
	f.trust(readinessReviewDigest, selectorRepositoryID, "repaired/**")
	f.refresh(e)
	if cards := f.openCards(); len(cards) != 0 {
		t.Fatalf("repaired profile left cards %+v", cards)
	}
	if err := f.gateErr(e, readinessProject); err != nil {
		t.Fatalf("readiness gate after repair = %v", err)
	}
}

// TestProjectReadinessRefilesABlockingCard: a readiness card filed Blocking
// by a daemon from before the card turned advisory is concluded and filed
// again Advisory, since a card's posture is fixed when it is filed; until
// then the open Blocking card would hold every project's admissions.
func TestProjectReadinessRefilesABlockingCard(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	f.trust(readinessReviewDigest, selectorRepositoryID+1, "broken/**")
	blocking := domain.HealthPostureBlocking
	createdAt := f.now
	old, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID:        "system-health-doctor-" + operations.ProjectNotReadyCode + "-0",
		ProjectID: readinessProject,
		Subject:   domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:      domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason:            "Doctor check project_not_ready is unhealthy: from an older daemon",
		RequestedDecision: []domain.Action{domain.ActionRunDoctor, domain.ActionAcknowledge, domain.ActionStopUnattended},
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: operations.ProjectNotReadyCode, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		},
		ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		CreatedAt: &createdAt, Posture: &blocking, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.doctor().Attention.PutItem(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	if err := f.operatingGate(); !errors.Is(err, domain.ErrBlockingSystemHealth) {
		t.Fatalf("operating gate under the old card = %v, want ErrBlockingSystemHealth", err)
	}
	f.refresh(f.evaluator(nil))
	cards := f.openCards()
	if len(cards) != 1 || cards[0].ID == old.ID || cards[0].Posture == nil ||
		*cards[0].Posture != domain.HealthPostureAdvisory {
		t.Fatalf("open cards = %+v, want one Advisory card in place of %s", cards, old.ID)
	}
	if err := f.operatingGate(); err != nil {
		t.Fatalf("operating gate after the refile = %v, want open", err)
	}
}

// TestProjectReadinessReviewConfigurationDrift: a profile approving another
// review configuration fails review_configuration only.
func TestProjectReadinessReviewConfigurationDrift(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	f.trust(domain.Digest("sha256:"+strings.Repeat("9", 64)), selectorRepositoryID, "drift/**")
	readiness := f.evaluate(f.evaluator(nil))
	if got := status(t, readiness, domain.ProjectReadinessTrustProfile); got.Status != domain.ProjectReadinessPassed {
		t.Fatalf("trust_profile = %+v", got)
	}
	if got := status(t, readiness, domain.ProjectReadinessReviewConfiguration); got.Status != domain.ProjectReadinessFailed ||
		!strings.Contains(got.Detail, string(readinessReviewDigest)) {
		t.Fatalf("review_configuration = %+v", got)
	}
}

// TestProjectReadinessOpensOneCard: evaluating a project that stays not
// ready opens no second card.
func TestProjectReadinessOpensOneCard(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	f.bot.err = errors.New("multiple GitHub Apps have authority")
	e := f.evaluator(nil)
	f.evaluate(e)
	f.now = f.now.Add(time.Hour)
	f.evaluate(e)
	f.refresh(e)
	if cards := f.openCards(); len(cards) != 1 ||
		!strings.Contains(cards[0].Reason, string(domain.ProjectReadinessPublicationAuthority)) {
		t.Fatalf("open cards = %+v, want one naming publication_authority", cards)
	}
}

// TestProjectReadinessCardConcludedByAnotherComposition: a readiness card
// is kept by a daemon evaluating its project and concluded by one that
// evaluates other projects or none, so a settings change cannot leave a
// card reporting a project not ready with nothing left to converge it.
func TestProjectReadinessCardConcludedByAnotherComposition(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	f.bot.err = errors.New("multiple GitHub Apps have authority")
	f.evaluate(f.evaluator(nil))
	if err := f.doctor().ConcludeProjectReadinessExcept(t.Context(),
		[]domain.ProjectID{"project-other", readinessProject}); err != nil {
		t.Fatal(err)
	}
	if len(f.openCards()) != 1 {
		t.Fatal("the daemon evaluating the project concluded its card")
	}
	if err := f.doctor().ConcludeProjectReadinessExcept(t.Context(), []domain.ProjectID{"project-other"}); err != nil {
		t.Fatal(err)
	}
	if cards := f.openCards(); len(cards) != 0 {
		t.Fatalf("open cards = %+v, want the other project's card concluded", cards)
	}
}

// TestProjectReadinessNewRevisionsStartNotReady: revisions no evaluation has
// recorded read as not ready, and an evaluation under them leaves the
// record of other revisions alone.
func TestProjectReadinessNewRevisionsStartNotReady(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	f.evaluate(f.evaluator(nil))
	revisions := &domain.SettingsRevisions{Instance: 2, Project: 1}
	e := f.evaluator(revisions)
	f.refresh(e)
	readiness := f.stored(revisions)
	if readiness.Ready() {
		t.Fatalf("unevaluated revisions read as ready: %+v", readiness)
	}
	for _, result := range readiness.NotPassed() {
		if result.Check.StoreLocal() || result.Status != domain.ProjectReadinessUnavailable {
			t.Fatalf("unevaluated result = %+v", result)
		}
	}
	if len(f.openCards()) != 1 {
		t.Fatal("unevaluated revisions opened no card")
	}
	if readiness := f.evaluate(e); !readiness.Ready() {
		t.Fatalf("evaluated revisions not ready: %+v", readiness.NotPassed())
	}
	if len(f.openCards()) != 0 {
		t.Fatal("evaluated revisions left the card open")
	}
	if !f.stored(nil).Ready() {
		t.Fatal("the file-settings record changed")
	}
}

// TestProjectReadinessUnreachableGitHub: a GitHub that gives no answer keeps
// an earlier pass with its time, and without one records unavailable, which
// is not ready; a GitHub that answers no fails the check.
func TestProjectReadinessUnreachableGitHub(t *testing.T) {
	t.Parallel()
	unreachable := &url.Error{Op: "Get", URL: "https://api.github.com/repos/owner/repo", Err: errors.New("connection refused")}

	f := newReadinessFixture(t)
	e := f.evaluator(nil)
	first := f.evaluate(e)
	checkedAt := status(t, first, domain.ProjectReadinessRepositoryBase).CheckedAt
	f.now = f.now.Add(time.Hour)
	f.tipErr = unreachable
	kept := f.evaluate(e)
	if got := status(t, kept, domain.ProjectReadinessRepositoryBase); got.Status != domain.ProjectReadinessPassed ||
		!got.CheckedAt.Equal(checkedAt) {
		t.Fatalf("unreachable GitHub after a pass: repository_base = %+v, want the pass from %v", got, checkedAt)
	}
	if !kept.Ready() {
		t.Fatalf("a kept pass left the project not ready: %+v", kept.NotPassed())
	}

	fresh := newReadinessFixture(t)
	fresh.tipErr = unreachable
	readiness := fresh.evaluate(fresh.evaluator(nil))
	if got := status(t, readiness, domain.ProjectReadinessRepositoryBase); got.Status != domain.ProjectReadinessUnavailable {
		t.Fatalf("unreachable GitHub with no earlier pass: repository_base = %+v", got)
	}
	if readiness.Ready() || len(fresh.openCards()) != 1 {
		t.Fatal("an unavailable check let the project read as ready")
	}

	answered := newReadinessFixture(t)
	answered.evaluate(answered.evaluator(nil))
	answered.tipErr = &publish.APIError{Status: 404, RequestPath: "/repos/owner/repo/git/ref/heads/main"}
	readiness = answered.evaluate(answered.evaluator(nil))
	if got := status(t, readiness, domain.ProjectReadinessRepositoryBase); got.Status != domain.ProjectReadinessFailed {
		t.Fatalf("GitHub answering 404: repository_base = %+v, want failed despite the earlier pass", got)
	}
}

// TestProjectReadinessRepositoryIdentity: a base whose fetch carries another
// repository id fails, and a verified tip is not fetched again.
func TestProjectReadinessRepositoryIdentity(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	e := f.evaluator(nil)
	f.evaluate(e)
	f.evaluate(e)
	if f.fetches != 1 {
		t.Fatalf("a verified tip was fetched %d times, want 1", f.fetches)
	}
	other := newReadinessFixture(t)
	other.fetchID = selectorRepositoryID + 1
	readiness := other.evaluate(other.evaluator(nil))
	if got := status(t, readiness, domain.ProjectReadinessRepositoryBase); got.Status != domain.ProjectReadinessFailed {
		t.Fatalf("foreign repository id: repository_base = %+v", got)
	}
}

// TestProjectReadinessWriterImage: writer_image fails on a recipe other than
// the approved one or a preparation that does not resolve, is unavailable on
// a base it cannot read, and passes when no image serves the base.
func TestProjectReadinessWriterImage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*readinessFixture, *projectReadinessEvaluator)
		want  domain.ProjectReadinessStatus
	}{
		{"serving image", func(*readinessFixture, *projectReadinessEvaluator) {}, domain.ProjectReadinessPassed},
		{"no image serves the base", func(f *readinessFixture, e *projectReadinessEvaluator) {
			e.github.baseInputs = readBase(selectorBaseInputs("z", nil))
		}, domain.ProjectReadinessPassed},
		{"another recipe", func(f *readinessFixture, _ *projectReadinessEvaluator) {
			f.authority.ApprovedRecipe = domain.Digest("sha256:" + strings.Repeat("2", 64))
		}, domain.ProjectReadinessFailed},
		{"unrecorded agent image", func(_ *readinessFixture, e *projectReadinessEvaluator) {
			e.agentImage = selectorImage(t, selectorBase, "a", "f").ImageRef
		}, domain.ProjectReadinessFailed},
		{"unreadable base", func(f *readinessFixture, e *projectReadinessEvaluator) {
			// The image was built at selectorBase, so only another tip makes
			// selection read the base.
			e.github.observeTip = func(context.Context, string, string) (string, error) {
				return strings.Repeat("c", 40), nil
			}
			e.github.baseInputs = readBase(selectorBaseInputs("a", errors.New("fetch exact base: unreachable")))
		}, domain.ProjectReadinessUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadinessFixture(t)
			e := f.evaluator(nil)
			tc.setup(f, e)
			got := status(t, f.evaluate(e), domain.ProjectReadinessWriterImage)
			if got.Status != tc.want {
				t.Fatalf("writer_image = %+v, want %s", got, tc.want)
			}
		})
	}
}

// TestProjectReadinessRetriesRemote: a dispatch pass re-observes a
// GitHub-side check that did not pass, unavailable or failed, at most once
// per interval, so a repair concludes the card without the daily doctor
// pass; it does not re-observe a record whose GitHub-side checks passed.
func TestProjectReadinessRetriesRemote(t *testing.T) {
	t.Parallel()
	for name, tipErr := range map[string]error{
		"unavailable": &url.Error{Op: "Get", URL: "https://api.github.com", Err: errors.New("timeout")},
		"failed":      &publish.APIError{Status: 404, RequestPath: "/repos/owner/repo/git/ref/heads/main"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newReadinessFixture(t)
			f.tipErr = tipErr
			e := f.evaluator(nil)
			if f.evaluate(e).Ready() {
				t.Fatal("a broken tip read evaluated ready")
			}
			if _, retried, err := e.retryRemote(t.Context()); err != nil || retried {
				t.Fatalf("retry inside the interval: retried %v, err %v", retried, err)
			}
			f.tipErr = nil
			f.now = f.now.Add(projectReadinessRetryInterval)
			observation, retried, err := e.retryRemote(t.Context())
			if err != nil || !retried {
				t.Fatalf("retry after the interval: retried %v, err %v", retried, err)
			}
			if readiness, err := e.commit(t.Context(), observation, f.doctor()); err != nil || !readiness.Ready() {
				t.Fatalf("retried readiness = %+v, err %v", readiness.NotPassed(), err)
			}
			if len(f.openCards()) != 0 {
				t.Fatal("a ready retry left the card open")
			}
			f.now = f.now.Add(projectReadinessRetryInterval)
			if _, retried, err := e.retryRemote(t.Context()); err != nil || retried {
				t.Fatalf("retry of a record that passed: retried %v, err %v", retried, err)
			}
		})
	}
}

// gateErr runs the readiness gate of a daemon evaluating e for project in a
// read.
func (f *readinessFixture) gateErr(e *projectReadinessEvaluator, project domain.ProjectID) error {
	f.t.Helper()
	return gateErrOf(f.t, f.store, &projectReadinessSet{evaluators: []*projectReadinessEvaluator{e}}, project)
}

func gateErrOf(t *testing.T, st *store.Store, set *projectReadinessSet, project domain.ProjectID) error {
	t.Helper()
	var gateErr error
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		gateErr = set.gate(t.Context(), tx, project)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return gateErr
}

// TestProjectReadinessGate: the gate fails closed on a missing record and
// on another project's, refuses a record that is not ready by naming its
// checks, re-runs the store-local checks against the current store even
// when the record passed them, and passes a ready project.
func TestProjectReadinessGate(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	e := f.evaluator(nil)
	refusal := func(err error) *domain.ProjectNotReadyError {
		t.Helper()
		var notReady *domain.ProjectNotReadyError
		if !errors.As(err, &notReady) || !errors.Is(err, domain.ErrProjectNotReady) {
			t.Fatalf("gate = %v, want a project-not-ready refusal", err)
		}
		return notReady
	}

	if missing := refusal(f.gateErr(e, readinessProject)); missing.Reason == "" {
		t.Fatalf("missing record refusal names no reason: %+v", missing)
	}
	f.evaluate(e)
	if err := f.gateErr(e, readinessProject); err != nil {
		t.Fatalf("ready project refused: %v", err)
	}
	if other := refusal(f.gateErr(e, "project-other")); other.Reason == "" {
		t.Fatalf("another project's refusal names no reason: %+v", other)
	}
	revised := f.evaluator(&domain.SettingsRevisions{Instance: 1, Project: 1})
	if refusal(f.gateErr(revised, readinessProject)).Reason == "" {
		t.Fatal("a record under other settings was read as this daemon's")
	}

	// The record still says trust_profile passed; the gate reads the store.
	f.trust(readinessReviewDigest, selectorRepositoryID+1, "broken/**")
	broken := refusal(f.gateErr(e, readinessProject))
	if broken.Reason != "" || len(broken.NotPassed) == 0 ||
		broken.NotPassed[0].Check != domain.ProjectReadinessTrustProfile {
		t.Fatalf("broken profile refusal = %+v, want trust_profile named", broken)
	}
	f.trust(readinessReviewDigest, selectorRepositoryID, "repaired/**")

	f.tipErr = &publish.APIError{Status: 404, RequestPath: "/repos/owner/repo/git/ref/heads/main"}
	f.evaluate(e)
	if failed := refusal(f.gateErr(e, readinessProject)); !failed.OnlyNotPassed(domain.ProjectReadinessRepositoryBase) {
		t.Fatalf("missing base refusal = %+v, want repository_base alone", failed)
	}
}

const (
	otherReadinessProject      = domain.ProjectID("project-gadgets")
	otherReadinessRepo         = "owner/gadgets"
	otherReadinessRepositoryID = int64(43)
)

// secondProject is a fixture for another project on another repository in
// f's store, with its own image, trust profile, and GitHub answers.
func (f *readinessFixture) secondProject() *readinessFixture {
	f.t.Helper()
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: otherReadinessRepo, RepositoryID: otherReadinessRepositoryID, CommitSHA: selectorBase,
		RecipeDigest:       readinessRecipe,
		PreparationCommand: []string{projectimage.PreparationPath},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/gadgets@sha256:" + strings.Repeat("e", 64)),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: strings.Repeat("a", 64), PackageLockSHA256: strings.Repeat("a", 64),
			PreparationDigest: projectimage.PreparationDigest(),
		},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.WriteInternal(f.t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordProjectImage(f.t.Context(), image)
	}); err != nil {
		f.t.Fatal(err)
	}
	if err := seedAdmittedImagePointer(f.t.Context(), f.store, image, f.now, slog.New(slog.DiscardHandler)); err != nil {
		f.t.Fatal(err)
	}
	g := &readinessFixture{
		t: f.t, store: f.store, attention: f.attention, now: f.now,
		fetchID: otherReadinessRepositoryID, bot: &fakeBotIdentity{}, base: selectorBaseInputs("a", nil),
		authority: engine.ProjectAuthority{
			ProjectID: otherReadinessProject, Repo: otherReadinessRepo, RepositoryID: otherReadinessRepositoryID,
			BaseRef: "main", ApprovedRecipe: readinessRecipe,
		},
		agentImage: image.ImageRef,
	}
	g.trust(readinessReviewDigest, otherReadinessRepositoryID)
	return g
}

// cardsOf is the open readiness cards filed under project.
func (f *readinessFixture) cardsOf(project domain.ProjectID) []domain.AttentionItem {
	f.t.Helper()
	var cards []domain.AttentionItem
	for _, card := range f.openCards() {
		if card.ProjectID == project {
			cards = append(cards, card)
		}
	}
	return cards
}

// TestProjectReadinessPerProject: with two projects evaluated, breaking one
// project's trust profile and then its base refuses only that project's
// work, naming the check, and opens a card under that project alone; the
// other project's gate passes throughout, and repair releases the first.
func TestProjectReadinessPerProject(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	g := f.secondProject()
	widgets, gadgets := f.evaluator(nil), g.evaluator(nil)
	set := &projectReadinessSet{evaluators: []*projectReadinessEvaluator{widgets, gadgets}}
	f.evaluate(widgets)
	if readiness := g.evaluate(gadgets); !readiness.Ready() {
		t.Fatalf("second project not ready: %+v", readiness.NotPassed())
	}
	assertGates := func(stage string, broken domain.ProjectReadinessCheck) {
		t.Helper()
		if err := gateErrOf(t, f.store, set, readinessProject); err != nil {
			t.Fatalf("%s: the ready project was refused: %v", stage, err)
		}
		err := gateErrOf(t, f.store, set, otherReadinessProject)
		var notReady *domain.ProjectNotReadyError
		if !errors.As(err, &notReady) || notReady.ProjectID != otherReadinessProject ||
			len(notReady.NotPassed) == 0 || notReady.NotPassed[0].Check != broken {
			t.Fatalf("%s: broken project gate = %v, want %s named", stage, err, broken)
		}
		if cards := f.cardsOf(otherReadinessProject); len(cards) != 1 ||
			!strings.Contains(cards[0].Reason, string(otherReadinessProject)) ||
			!strings.Contains(cards[0].Reason, string(broken)) {
			t.Fatalf("%s: broken project cards = %+v", stage, cards)
		}
		if cards := f.cardsOf(readinessProject); len(cards) != 0 {
			t.Fatalf("%s: the ready project has cards %+v", stage, cards)
		}
	}

	g.trust(readinessReviewDigest, otherReadinessRepositoryID+1, "broken/**")
	if err := set.refresh(t.Context(), f.doctor()); err != nil {
		t.Fatal(err)
	}
	assertGates("broken trust profile", domain.ProjectReadinessTrustProfile)

	g.trust(readinessReviewDigest, otherReadinessRepositoryID, "repaired/**")
	g.tipErr = &publish.APIError{Status: 404, RequestPath: "/repos/owner/gadgets/git/ref/heads/main"}
	g.evaluate(gadgets)
	assertGates("missing base", domain.ProjectReadinessRepositoryBase)

	g.tipErr = nil
	g.evaluate(gadgets)
	if err := gateErrOf(t, f.store, set, otherReadinessProject); err != nil {
		t.Fatalf("repaired project refused: %v", err)
	}
	if cards := f.openCards(); len(cards) != 0 {
		t.Fatalf("repair left cards %+v", cards)
	}
}

// TestProjectReadinessFollowsSettings: a store composition keys the record
// by the project's current settings revision, so a corrected base ref is
// evaluated without a restart. A new revision refuses as not yet evaluated
// until it is observed, then passes under the new key; a refused settings
// record refuses and writes nothing.
func TestProjectReadinessFollowsSettings(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	f.authority.BaseRef = "mian"
	e := f.evaluator(&domain.SettingsRevisions{Instance: 1, Project: 1})
	if f.evaluate(e).Ready() {
		t.Fatal("a misspelled base ref evaluated ready")
	}
	if err := f.gateErr(e, readinessProject); !errors.Is(err, domain.ErrProjectNotReady) {
		t.Fatalf("gate with the misspelled base = %v", err)
	}

	f.authority.BaseRef, f.authority.SettingsRevision = "main", 2
	var notReady *domain.ProjectNotReadyError
	if err := f.gateErr(e, readinessProject); !errors.As(err, &notReady) || notReady.Reason == "" {
		t.Fatalf("gate under an unevaluated revision = %v, want not yet evaluated", err)
	}
	if readiness := f.evaluate(e); !readiness.Ready() ||
		!domain.SameSettings(readiness.Settings, &domain.SettingsRevisions{Instance: 1, Project: 2}) {
		t.Fatalf("corrected settings evaluated %+v", readiness)
	}
	if err := f.gateErr(e, readinessProject); err != nil {
		t.Fatalf("gate after the correction = %v", err)
	}
	if cards := f.openCards(); len(cards) != 0 {
		t.Fatalf("the correction left cards %+v", cards)
	}
	if f.stored(&domain.SettingsRevisions{Instance: 1, Project: 1}).Ready() {
		t.Fatal("the earlier revision's record changed")
	}

	f.settingsErr = errors.New("allowed_paths is empty")
	if err := f.gateErr(e, readinessProject); !errors.As(err, &notReady) ||
		!strings.Contains(notReady.Reason, "allowed_paths is empty") {
		t.Fatalf("gate with refused settings = %v", err)
	}
	if _, ok, err := e.observe(t.Context()); err != nil || ok {
		t.Fatalf("observe with refused settings: ok %v, err %v", ok, err)
	}
	f.refresh(e)
}

// TestProjectReadinessFetchesAMovedRepository: a verified tip is fetched
// again once the settings name another repository.
func TestProjectReadinessFetchesAMovedRepository(t *testing.T) {
	t.Parallel()
	f := newReadinessFixture(t)
	e := f.evaluator(nil)
	f.evaluate(e)
	f.authority.Repo = "owner/renamed"
	f.trust(readinessReviewDigest, selectorRepositoryID)
	f.evaluate(e)
	if f.fetches != 2 {
		t.Fatalf("fetches = %d, want the moved repository fetched again", f.fetches)
	}
}
