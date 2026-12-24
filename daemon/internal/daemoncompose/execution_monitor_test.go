package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func monitorOf(st *store.Store, claude *ClaudeComposition) *ExecutionMonitor {
	monitor := &ExecutionMonitor{
		store: st, now: func() time.Time { return pauseEpoch }, bindings: &StartupBindings{},
		hostProof: func(context.Context) error { return nil },
	}
	if claude != nil {
		monitor.bindings.claude.Store(claude)
	}
	return monitor
}

func gateOnlyComposition(st *store.Store) *ClaudeComposition {
	return &ClaudeComposition{selectionGate: newAgentSelectionGate(st, nil)}
}

func systemHealthItem(t *testing.T, id domain.ItemID, code string, action domain.Action) domain.AttentionItem {
	t.Helper()
	posture := domain.HealthPostureBlocking
	at := pauseEpoch
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: id, ProjectID: "project-system", Subject: domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type: domain.AttentionSystemHealth, Priority: domain.PriorityHigh, Reason: code, ItemVersion: 1,
		RequestedDecision: []domain.Action{action}, Posture: &posture, CreatedAt: &at,
		HealthDiagnostic: &domain.HealthDiagnostic{
			Code: code, Impairs: domain.ImpairedCapabilityUnattendedAdmission,
		},
		InterruptionClass: domain.InterruptionExceptional, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func stopUnattended(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	item := systemHealthItem(t, "stop-item", "stop", domain.ActionStopUnattended)
	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: "stop-1", DeviceID: "device-1", ItemID: item.ID, ItemVersion: 1, Action: domain.ActionStopUnattended,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return errors.Join(tx.PutAttentionItem(ctx, item), tx.PutCommand(ctx, command),
			tx.RecordUnattendedOperationTransition(ctx, domain.UnattendedOperationTransition{
				State: domain.UnattendedStopped, CommandID: &command.CommandID,
				Reason: "stopped", OccurredAt: pauseEpoch,
			}))
	}); err != nil {
		t.Fatal(err)
	}
}

func holdCrashLoop(t *testing.T, st *store.Store) {
	t.Helper()
	item := systemHealthItem(t, "crash-loop", domain.CrashLoopCode, domain.ActionResumeUnattended)
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(t.Context(), item)
	}); err != nil {
		t.Fatal(err)
	}
}

func closeUnattendedGate(t *testing.T, st *store.Store) {
	t.Helper()
	if err := ActivateAgentSelection(t.Context(), st,
		&RoleAdmissionError{Role: domain.RoleImplementer, Err: errors.New("no lineup line")}, pauseEpoch); err != nil {
		t.Fatal(err)
	}
}

func requestUpdateDrain(t *testing.T, st *store.Store) {
	t.Helper()
	drain := engine.UpdateDrain{
		Store: st, Build: domain.Digest("sha256:" + strings.Repeat("d", 64)),
		Now: func() time.Time { return pauseEpoch },
	}
	if _, err := drain.Request(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionMonitorTellsAFaultFromADeliberateStop(t *testing.T) {
	t.Parallel()
	pause := func(t *testing.T, st *store.Store) {
		t.Helper()
		if err := RequestExecutionPause(t.Context(), st, "cli:operator", pauseEpoch); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		driverless bool
		checking   bool
		failure    *RoleAdmissionError
		setup      []func(*testing.T, *store.Store)
		want       MonitoredExecution
	}{
		"a composed driver with no hold":   {want: MonitoredExecutionAvailable},
		"no driver and no pause":           {driverless: true, want: MonitoredExecutionUnavailable},
		"a blocking health item":           {setup: []func(*testing.T, *store.Store){closeUnattendedGate}, want: MonitoredExecutionUnavailable},
		"a refused writer selection":       {failure: &RoleAdmissionError{Role: domain.RoleImplementer, Err: errors.New("refused")}, want: MonitoredExecutionUnavailable},
		"a marked writer credential":       {setup: []func(*testing.T, *store.Store){markWriterCredential}, want: MonitoredExecutionUnavailable},
		"a failed writer adapter proof":    {setup: []func(*testing.T, *store.Store){failWriterProof}, want: MonitoredExecutionUnavailable},
		"start-up checks running":          {checking: true, driverless: true, want: MonitoredExecutionStarting},
		"an update drain":                  {setup: []func(*testing.T, *store.Store){requestUpdateDrain}, want: MonitoredExecutionUpdating},
		"a crash-loop hold beside a drain": {setup: []func(*testing.T, *store.Store){holdCrashLoop, requestUpdateDrain}, want: MonitoredExecutionUnavailable},
		"a pause on a driverless prod":     {driverless: true, setup: []func(*testing.T, *store.Store){pause}, want: MonitoredExecutionStopped},
		"an operator stop":                 {setup: []func(*testing.T, *store.Store){stopUnattended}, want: MonitoredExecutionStopped},
		"a pause beside a blocking item":   {setup: []func(*testing.T, *store.Store){closeUnattendedGate, pause}, want: MonitoredExecutionStopped},
		"a store that can't be read":       {setup: []func(*testing.T, *store.Store){closeStore}, want: MonitoredExecutionUnknown},
		"an unreadable, driverless store":  {driverless: true, setup: []func(*testing.T, *store.Store){closeStore}, want: MonitoredExecutionUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := openPauseStore(t)
			var claude *ClaudeComposition
			if !tc.driverless {
				claude = composedDriver(t, st)
				claude.selectionGate = newAgentSelectionGate(st, tc.failure)
			}
			for _, setup := range tc.setup {
				setup(t, st)
			}
			monitor := monitorOf(st, claude)
			monitor.bindings.checks.running.Store(tc.checking)
			report := monitor.Report(t.Context())
			if report.Execution != tc.want || report.Review != MonitoredReviewNotChecked {
				t.Fatalf("report = %+v, want execution %s and no review check", report, tc.want)
			}
			if err := report.Validate(pauseEpoch); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func closeStore(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

func seedCodexSubscription(
	ctx context.Context, tx *store.WriteTx, id domain.AuthIdentityID, at time.Time,
) (domain.ClientEnrollment, error) {
	identity := domain.AuthIdentity{
		ID: id, Provider: domain.AuthProviderOpenAI, AccountBinding: "acct-" + string(id),
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: "/var/" + string(id) + "/auth.json", RefreshStrategy: domain.RefreshOnDemand,
		},
	}
	enrollment := domain.ClientEnrollment{
		ID: domain.ClientEnrollmentID(id + "/codex_cli"), AuthIdentityID: id,
		HarnessClient: domain.HarnessClientCodexCLI, Route: agentbaseline.DefaultCodexRoute,
		AuthMethod: domain.AuthMethodOAuth, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: identity.AccountBinding,
	}
	if err := errors.Join(tx.RecordAuthIdentity(ctx, identity, at),
		tx.RecordClientEnrollment(ctx, enrollment, at)); err != nil {
		return enrollment, err
	}
	manifest, expiry := domain.Digest("sha256:"+strings.Repeat("b", 64)), pauseEpoch.Add(48*time.Hour)
	lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, id, domain.InvocationID("adopt-"+string(id)),
		&domain.LeaseGenerationBinding{
			EnrollmentID: enrollment.ID, AuthStoreVolume: identity.Interim.AuthStoreVolume,
			StoreManifestDigest: &manifest,
		}, at, at.Add(time.Minute))
	if err != nil {
		return enrollment, err
	}
	_, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
		EnrollmentID: enrollment.ID, AuthStoreVolume: identity.Interim.AuthStoreVolume,
		StoreManifestDigest: &manifest, LeaseFence: lease.Fence, TokenExpiry: &expiry,
		AccountBinding: identity.AccountBinding, RecordedAt: at,
	}, at)
	return enrollment, err
}

func composedDriver(t *testing.T, st *store.Store) *ClaudeComposition {
	t.Helper()
	ctx := t.Context()
	claude := Scenario{}.Subscriptions()[0]
	var codexEnrollment domain.ClientEnrollment
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		at := pauseEpoch.Add(-time.Hour)
		if _, err := seedScenarioSubscription(ctx, tx, claude, 1, at); err != nil {
			return err
		}
		var err error
		codexEnrollment, err = seedCodexSubscription(ctx, tx, "codex-main", at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	prompt := agentbaseline.Prompt{Name: "writer", Digest: domain.Digest("sha256:" + strings.Repeat("1", 64))}
	reviewPrompt, reviewDigest := reviewjournal.ProductionReviewPromptIdentity()
	writer := agentbaseline.Selection{Model: "claude-sonnet-4-6", Effort: domain.EffortHigh}
	tree, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment: claude.Enrollment, CodexEnrollment: &codexEnrollment,
		ReviewModel: "gpt-5.6-sol", ReviewEffort: domain.EffortHigh,
		Writers: map[domain.RoleName]agentbaseline.Selection{
			domain.RoleSpecifier: writer, domain.RoleImplementer: writer, domain.RoleRemediator: writer,
		},
		TermsBasisDate: "2026-08-01",
		Prompts: map[domain.RoleName]agentbaseline.Prompt{
			domain.RoleSpecifier: prompt, domain.RoleImplementer: prompt, domain.RoleRemediator: prompt,
			domain.RoleReviewer: {Name: reviewPrompt, Digest: reviewDigest},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	files, err := agenttree.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	if tree, err = agenttree.Parse(files); err != nil {
		t.Fatal(err)
	}
	provider, found := reviewjournal.LookupRoutedReviewProvider(domain.HarnessClientCodexCLI)
	if !found {
		t.Fatal("no Codex review provider")
	}
	for _, role := range []domain.RoleName{domain.RoleSpecifier, domain.RoleImplementer, domain.RoleRemediator} {
		recordWriterProof(t, st, tree, role, domain.ConformancePassed)
	}
	return &ClaudeComposition{
		served:        ClaudeDriverConfig{ReviewProvider: provider, ReviewAuthMode: runnerio.CodexAuthSubscription, ReviewAuthIdentityID: "codex-main"},
		selectionGate: newAgentSelectionGate(st, nil),
		env: engine.AdmissionEnvironment{
			PromptPackageDigest: prompt.Digest,
			Agents: &engine.AgentSelection{
				Tree: tree, LineupRevision: domain.Digest("sha256:" + strings.Repeat("a", 64)),
				Launch: agentbaseline.RoleLaunch, EffectiveEgress: []string{"api.anthropic.com:443"},
				AttemptBudget: time.Hour,
			},
		},
		specificationPromptPackage: prompt.Digest, remediationPromptPackage: prompt.Digest,
	}
}

func recordWriterProof(
	t *testing.T, st *store.Store, tree agenttree.Tree, role domain.RoleName, outcome domain.ConformanceOutcome,
) {
	t.Helper()
	launch, err := agentbaseline.RoleLaunch(role)
	if err != nil {
		t.Fatal(err)
	}
	recordLaunchProof(t, st, func() (domain.AdapterFragment, error) {
		return tree.AdapterForLaunch(domain.HarnessClientClaudeCode, launch, string(domain.EffortHigh))
	}, launch.Stage, outcome, "")
}

func failWriterProof(t *testing.T, st *store.Store) {
	t.Helper()
	recordLaunchProof(t, st, agentbaseline.ClaudeWardAdapter, domain.StageNameImplementation, domain.ConformanceFailed, "")
}

func markWriterCredential(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.RecordGenerationIntegrityMark(t.Context(), domain.GenerationIntegrityMark{
			EnrollmentID: Scenario{}.Subscriptions()[0].Enrollment.ID, Ordinal: 1,
			Finding: domain.CredentialIntegrityTruncation, ObservedAt: pauseEpoch.Add(-time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func expireCodexSignIn(t *testing.T, st *store.Store) {
	t.Helper()
	marker, err := store.NewCodexReenrollmentMarker("codex-main", 1, "project-system", 1, domain.StatusOpen, nil)
	if err != nil {
		t.Fatal(err)
	}
	at := pauseEpoch
	marker.CreatedAt = &at
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutAttentionItem(t.Context(), marker)
	}); err != nil {
		t.Fatal(err)
	}
}

func codexReview(t *testing.T, st *store.Store) requiredReview {
	t.Helper()
	required := requiredReviewOf(composedDriver(t, st), func(context.Context) error { return nil })
	required.clis.codex = true
	return required
}

func recordLaunchProof(
	t *testing.T, st *store.Store, adapter func() (domain.AdapterFragment, error), launch domain.StageName,
	outcome domain.ConformanceOutcome, missing domain.LaunchCapability,
) {
	t.Helper()
	fragment, err := adapter()
	if err != nil {
		t.Fatal(err)
	}
	input := domain.AdapterConformanceInput{
		AdapterDigest: fragment.Digest, RunnerClass: domain.BackendCordonedHostProcess, Launch: &launch,
		Outcome: outcome, ProvedAt: pauseEpoch.Add(-time.Minute),
	}
	if outcome == domain.ConformancePassed {
		for _, capability := range domain.LaunchCapabilitiesProvableUnder(
			domain.BackendCordonedHostProcess, fragment.LaunchCapabilities) {
			if capability != missing {
				input.ProvedCapabilities = append(input.ProvedCapabilities, capability)
			}
		}
	}
	record, err := domain.NewAdapterConformance(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.RecordAdapterConformance(t.Context(), record)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionMonitorReviewNeedsTheReviewersOwnCurrentCoverage(t *testing.T) {
	t.Parallel()
	const review, implementation = domain.StageNameReview, domain.StageNameImplementation
	codex := func(outcome domain.ConformanceOutcome, missing domain.LaunchCapability) func(*testing.T, *store.Store) {
		return func(t *testing.T, st *store.Store) {
			t.Helper()
			recordLaunchProof(t, st, agentbaseline.CodexReviewAdapter, review, outcome, missing)
		}
	}
	passed := codex(domain.ConformancePassed, "")
	for name, tc := range map[string]struct {
		noCodexCLI bool
		wrongLine  bool
		authMode   runnerio.CodexAuthMode
		proofs     []func(*testing.T, *store.Store)
		want       MonitoredReview
	}{
		"no proof": {want: MonitoredReviewBlocked},
		"only writer and other-adapter passes": {
			proofs: []func(*testing.T, *store.Store){func(t *testing.T, st *store.Store) {
				t.Helper()
				recordLaunchProof(t, st, agentbaseline.ClaudeWardAdapter, implementation, domain.ConformancePassed, "")
				recordLaunchProof(t, st, agentbaseline.ClaudeWardAdapter, review, domain.ConformancePassed, "")
				recordLaunchProof(t, st, agentbaseline.CodexImplementationAdapter, implementation, domain.ConformancePassed, "")
			}},
			want: MonitoredReviewBlocked,
		},
		"a failure after a pass": {
			proofs: []func(*testing.T, *store.Store){passed, codex(domain.ConformanceFailed, "")}, want: MonitoredReviewBlocked,
		},
		"a superseded pass": {
			proofs: []func(*testing.T, *store.Store){passed, codex(domain.ConformanceSuperseded, "")}, want: MonitoredReviewBlocked,
		},
		"a pass without read_tools": {
			proofs: []func(*testing.T, *store.Store){codex(domain.ConformancePassed, domain.LaunchCapReadTools)},
			want:   MonitoredReviewBlocked,
		},
		"a pass after a failure": {
			proofs: []func(*testing.T, *store.Store){codex(domain.ConformanceFailed, ""), passed}, want: MonitoredReviewAvailable,
		},
		"a pass with no available Codex launch": {
			noCodexCLI: true, proofs: []func(*testing.T, *store.Store){passed}, want: MonitoredReviewBlocked,
		},
		"a pass while the served provider isn't the selected one": {
			wrongLine: true, proofs: []func(*testing.T, *store.Store){passed}, want: MonitoredReviewBlocked,
		},
		"a pass while review runs on an API key": {
			authMode: runnerio.CodexAuthAPIKey, proofs: []func(*testing.T, *store.Store){passed}, want: MonitoredReviewBlocked,
		},
		"a pass while the Codex sign-in needs re-enrollment": {
			proofs: []func(*testing.T, *store.Store){passed, expireCodexSignIn}, want: MonitoredReviewBlocked,
		},
		"a pass that can't be read": {
			proofs: []func(*testing.T, *store.Store){passed, closeStore}, want: MonitoredReviewUnknown,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
			required := codexReview(t, st)
			required.clis.codex = !tc.noCodexCLI
			if tc.authMode != "" {
				required.authMode = tc.authMode
			}
			if tc.wrongLine {
				required.provider = ShadowReviewProvider()
			}
			for _, record := range tc.proofs {
				record(t, st)
			}
			if got := required.check(t.Context(), st, pauseEpoch); got != tc.want {
				t.Fatalf("review = %s (%v), want %s", got, required.admissible(t.Context(), st, pauseEpoch), tc.want)
			}
		})
	}
}

func TestExecutionMonitorReportsABlockedReviewBesideWorkingWriters(t *testing.T) {
	t.Parallel()
	st := openPauseStore(t)
	cfg, account, state := cordonFixture(t)
	config, err := cordon.NewConfig(cfg, account, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	config.CodexCLI, config.CodexCLISHA256 = config.AgentCLI, config.AgentCLISHA256
	backend, err := cordon.New(config, refusingSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	claude := composedDriver(t, st)
	claude.served.OperatingMode = domain.ModeUnattended
	claude.cordon = &ComposedCordon{Backend: backend}
	monitor := monitorOf(st, claude)
	require := func(when string, want MonitoredReview) {
		t.Helper()
		report := monitor.Report(t.Context())
		if report.Execution != MonitoredExecutionAvailable || report.Review != want {
			t.Fatalf("%s: report = %+v, want available execution and %s review", when, report, want)
		}
	}
	require("before the reviewer's proof", MonitoredReviewBlocked)
	recordLaunchProof(t, st, agentbaseline.CodexReviewAdapter, domain.StageNameReview, domain.ConformancePassed, "")
	require("after it", MonitoredReviewAvailable)
	monitor.hostProof = func(context.Context) error { return errors.New("the last cordon pass failed") }
	require("with a failed cordon proof", MonitoredReviewBlocked)
}

func TestExecutionMonitorRefusesACodexWriterItCannotLaunch(t *testing.T) {
	t.Parallel()
	st := openPauseStore(t)
	composedDriver(t, st)
	const codex = "codex-main/codex_cli"
	if err := codexWriterLaunchable(t.Context(), st, codex, true); err != nil {
		t.Fatalf("a signed-in Codex writer = %v", err)
	}
	if err := codexWriterLaunchable(t.Context(), st, codex, false); err == nil {
		t.Fatal("a Codex writer with no pinned Codex CLI was accepted")
	}
	expireCodexSignIn(t, st)
	if err := codexWriterLaunchable(t.Context(), st, codex, true); err == nil {
		t.Fatal("a Codex writer that needs re-enrollment was accepted")
	}
	if err := codexWriterLaunchable(
		t.Context(), st, Scenario{}.Subscriptions()[0].Enrollment.ID, false); err != nil {
		t.Fatalf("a Claude writer beside it = %v", err)
	}
}

func routeRoles(
	t *testing.T, st *store.Store, enrollments []domain.ClientEnrollmentID, roles ...domain.RoleName,
) {
	t.Helper()
	var ordered []domain.RoutingPolicyRole
	for _, role := range roles {
		ordered = append(ordered, domain.RoutingPolicyRole{Role: role, Enrollments: enrollments})
	}
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AppendRoutingPolicy(t.Context(), domain.RoutingPolicyInput{
			Roles: ordered, Source: domain.RoutingPolicySourceCLISet, SetBy: "operator",
			LineupRevision: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		}, pauseEpoch)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func setIdentityEnabled(t *testing.T, st *store.Store, identity domain.AuthIdentity, enabled bool, at time.Time) {
	t.Helper()
	identity.Enabled = enabled
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(t.Context(), identity, at)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionMonitorJudgesTheSubscriptionsWorkIsRoutedTo(t *testing.T) {
	t.Parallel()
	st := openPauseStore(t)
	monitor := monitorOf(st, composedDriver(t, st))
	subscriptions := Scenario{SecondSubscription: true}.Subscriptions()
	first, second := subscriptions[0], subscriptions[1]
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := seedScenarioSubscription(t.Context(), tx, second, 1, pauseEpoch.Add(-time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	routeWriters := func(enrollments ...domain.ClientEnrollmentID) {
		t.Helper()
		routeRoles(t, st, enrollments, domain.RoleSpecifier, domain.RoleImplementer, domain.RoleRemediator)
	}
	require := func(when string, want MonitoredExecution) {
		t.Helper()
		if got := monitor.Report(t.Context()).Execution; got != want {
			t.Fatalf("%s: execution = %s, want %s", when, got, want)
		}
	}
	routeWriters(second.Enrollment.ID)
	setIdentityEnabled(t, st, second.Identity, false, pauseEpoch.Add(-2*time.Minute))
	require("with the routed subscription disabled, which leaves the lineup's", MonitoredExecutionAvailable)
	setIdentityEnabled(t, st, second.Identity, true, pauseEpoch.Add(-time.Minute))
	routeWriters(first.Enrollment.ID, second.Enrollment.ID)
	require("with work routed to two usable subscriptions", MonitoredExecutionAvailable)
	markWriterCredential(t, st)
	routeWriters(first.Enrollment.ID, second.Enrollment.ID)
	require("with work routed to a marked and an unmarked subscription", MonitoredExecutionUnknown)
	routeRoles(t, st, []domain.ClientEnrollmentID{first.Enrollment.ID, second.Enrollment.ID}, domain.RoleImplementer)
	require("with the other roles left on the marked one", MonitoredExecutionUnavailable)
	routeWriters(first.Enrollment.ID)
	require("with work routed to the marked one alone", MonitoredExecutionUnavailable)
	routeWriters(second.Enrollment.ID)
	require("with work routed away from the marked one", MonitoredExecutionAvailable)
}

func TestExecutionMonitorSkipsARoutedSubscriptionThatCannotServeTheLineup(t *testing.T) {
	t.Parallel()
	st := openPauseStore(t)
	monitor := monitorOf(st, composedDriver(t, st))
	second := Scenario{SecondSubscription: true}.Subscriptions()[1].Enrollment.ID
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := seedScenarioSubscription(t.Context(), tx,
			Scenario{SecondSubscription: true}.Subscriptions()[1], 1, pauseEpoch.Add(-time.Hour))
		return errors.Join(err, tx.RecordDiscoveredModelCatalog(t.Context(), domain.DiscoveredModelCatalog{
			EnrollmentID: second, HarnessBuild: "2.1.0", ObservedAt: pauseEpoch.Add(-time.Minute),
			Models: []domain.DiscoveredModel{{
				ID: "claude-other", DisplayName: "Other", EffortLevels: []string{string(domain.EffortHigh)},
			}},
		}))
	}); err != nil {
		t.Fatal(err)
	}
	routeRoles(t, st, []domain.ClientEnrollmentID{second},
		domain.RoleSpecifier, domain.RoleImplementer, domain.RoleRemediator)
	if got := monitor.Report(t.Context()).Execution; got != MonitoredExecutionAvailable {
		t.Fatalf("execution = %s, want the lineup's own subscription judged", got)
	}
}

func TestExecutionMonitorReviewRefusesARoutedCodexIdentityItsSourceDoesNotHold(t *testing.T) {
	t.Parallel()
	st := openPauseStore(t)
	required := codexReview(t, st)
	recordLaunchProof(t, st, agentbaseline.CodexReviewAdapter, domain.StageNameReview, domain.ConformancePassed, "")
	var other domain.ClientEnrollment
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		var err error
		other, err = seedCodexSubscription(t.Context(), tx, "codex-two", pauseEpoch.Add(-time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	require := func(want MonitoredReview, enrollments ...domain.ClientEnrollmentID) {
		t.Helper()
		routeRoles(t, st, enrollments, domain.RoleReviewer)
		if got := required.check(t.Context(), st, pauseEpoch); got != want {
			t.Fatalf("review routed to %v = %s, want %s", enrollments, got, want)
		}
	}
	require(MonitoredReviewAvailable, "codex-main/codex_cli")
	require(MonitoredReviewBlocked, other.ID)
	require(MonitoredReviewUnknown, "codex-main/codex_cli", other.ID)
	required.hostProof = func(context.Context) error { return errors.New("the last cordon pass failed") }
	require(MonitoredReviewBlocked, "codex-main/codex_cli", other.ID)
}

func TestExecutionMonitorReviewNeedsALiveAntigravityReviewApproval(t *testing.T) {
	t.Parallel()
	signedIn := func(f *antigravityCallFixture) error {
		return requiredReview{}.signedIn(t.Context(), f.st, engine.RoleAgent{
			Identity: domain.AuthIdentity{ID: antigravityTestIdentity},
			Enrollment: domain.ClientEnrollment{
				ID: antigravityTestEnrollment, HarnessClient: domain.HarnessClientAntigravityCLI,
				AuthMethod: domain.AuthMethodCLIHeld,
			},
			Generation: domain.EnrollmentGeneration{Ordinal: 1},
		})
	}
	if err := signedIn(newAntigravityCallFixture(t, domain.AntigravityCallModelList)); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("a sign-in with no review approval = %v", err)
	}
	f := newAntigravityCallFixture(t, domain.AntigravityCallReview)
	if err := signedIn(f); err != nil {
		t.Fatalf("an approved sign-in = %v", err)
	}
	f.withdraw(t)
	if err := signedIn(f); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("a withdrawn approval = %v", err)
	}
}

func TestExecutionMonitorReviewIsUnknownPastItsDeadline(t *testing.T) {
	t.Parallel()
	st := openPauseStore(t)
	required := codexReview(t, st)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := required.check(ctx, st, pauseEpoch); got != MonitoredReviewUnknown {
		t.Fatalf("review past its deadline = %s, want unknown", got)
	}
}

func TestExecutionMonitorReportRefusesAnythingButACurrentKnownValue(t *testing.T) {
	t.Parallel()
	good := ExecutionMonitorReport{
		Version: ExecutionMonitorVersion, AsOf: pauseEpoch,
		Execution: MonitoredExecutionAvailable, Review: MonitoredReviewAvailable,
	}
	if err := good.Validate(pauseEpoch.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*ExecutionMonitorReport){
		"another version":   func(r *ExecutionMonitorReport) { r.Version = "freeside-execution-monitor-v2" },
		"no execution":      func(r *ExecutionMonitorReport) { r.Execution = "" },
		"unknown execution": func(r *ExecutionMonitorReport) { r.Execution = "fine" },
		"no review":         func(r *ExecutionMonitorReport) { r.Review = "" },
		"no time":           func(r *ExecutionMonitorReport) { r.AsOf = time.Time{} },
		"a stale time":      func(r *ExecutionMonitorReport) { r.AsOf = pauseEpoch.Add(-time.Hour) },
		"a future time":     func(r *ExecutionMonitorReport) { r.AsOf = pauseEpoch.Add(time.Hour) },
	} {
		report := good
		change(&report)
		if err := report.Validate(pauseEpoch); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	body, err := json.Marshal(good)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":"freeside-execution-monitor-v1","as_of":"2026-11-16T09:00:00Z","execution":"available","review":"available"}`
	if string(body) != want {
		t.Errorf("report = %s, want %s", body, want)
	}
}

func TestExecutionMonitorReportsACLIAdoptionThatHoldsWorkAsAnUpdate(t *testing.T) {
	t.Parallel()
	h := newAdoptionHost(t, domain.AgentVendorClaude)
	h.install(domain.AgentVendorClaude, "second", "signed 2.1.4")
	h.step()
	h.requireEnd(domain.CordonAdoptionDraining, "")
	report := monitorOf(h.store, gateOnlyComposition(h.store)).Report(t.Context())
	if report.Execution != MonitoredExecutionUpdating {
		t.Fatalf("report = %+v, want an update", report)
	}
}
