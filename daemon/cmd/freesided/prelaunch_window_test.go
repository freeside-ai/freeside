package main

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var prelaunchWindowChecks = []string{
	prelaunchWindowCredentialExpiry, prelaunchWindowUsage, prelaunchWindowProjectImage, prelaunchWindowMacosExecutor,
}

var prelaunchTestUntil = prelaunchTestNow.Add(8 * time.Hour)

func (f *prelaunchFixture) windowArgs(extra ...string) []string {
	return f.args(append([]string{"-no-live", "-until", prelaunchTestUntil.Format(time.RFC3339)}, extra...)...)
}

func TestPrelaunchWindowRunsOnlyWithTheFlag(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	record, body, stderr, err := f.run(t, f.windowArgs())
	if err != nil {
		t.Fatalf("prelaunch -until: %v\nstderr=%s\n%s", err, stderr, body)
	}
	if record.Until == nil || !record.Until.Equal(prelaunchTestUntil) {
		t.Fatalf("until = %v, want %s", record.Until, prelaunchTestUntil)
	}
	for _, name := range prelaunchWindowChecks {
		if got := findPrelaunchCheck(record, prelaunchGroupWindow, name).Status; got != compositionPassed {
			t.Fatalf("window %s = %q, want passed under -no-live\n%s", name, got, body)
		}
	}
	if evidence := findPrelaunchCheck(record, prelaunchGroupWindow, prelaunchWindowCredentialExpiry).Evidence; !strings.Contains(
		evidence, "not yet enrolled, which the deputy's start does from the lineup: claude-main/claude_code") {
		t.Fatalf("credential_expiry evidence %q, want the lineup's enrollments named not yet enrolled", evidence)
	}

	record, body, _, err = f.run(t, f.args("-no-live"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(`"until"`)) || bytes.Contains(body, []byte(`"window"`)) {
		t.Fatalf("a record without -until carries the window:\n%s", body)
	}
}

func TestPrelaunchWindowChecksAreNotRunOnAFreshRoot(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	if err := os.Remove(f.paths.DB); err != nil {
		t.Fatal(err)
	}
	record, body, _, _ := f.run(t, f.windowArgs())
	for _, name := range prelaunchWindowChecks {
		if got := findPrelaunchCheck(record, prelaunchGroupWindow, name).Status; got != compositionNotRun {
			t.Fatalf("window %s = %q on a fresh root, want not_run\n%s", name, got, body)
		}
	}
}

func TestPrelaunchWindowCredentialExpiry(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	tree := loadAgentTreeAt(t, f.load(t))
	if err := os.Remove(f.adopt.storePath); err != nil {
		t.Fatal(err)
	}
	const codex = domain.ClientEnrollmentID("codex-review/codex_cli")
	f.adopt.withStore(t, func(st *store.Store) {
		var expiry time.Time
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			generation, err := tx.CurrentEnrollmentGeneration(t.Context(), codex)
			if err == nil {
				expiry = *generation.TokenExpiry
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		lineup := prelaunchRunRoles(prelaunchTaskLines{tree: tree}, nil)
		writers := append(slices.Clone(lineup), prelaunchRole{
			label: "implementer", role: domain.RoleImplementer,
			selections: []domain.TaskLineSelection{{EnrollmentID: codex, ModelID: "gpt-6.1-sol"}},
		})
		const budget = time.Hour
		lastAdmission := expiry.Add(-budget - daemoncompose.AgentExpiryMargin)
		before := expiry.Add(-3 * time.Hour)
		for name, tc := range map[string]struct {
			roles      []prelaunchRole
			now, until time.Time
			status     compositionStatus
			want       []string
		}{
			"expires inside the window": {writers, before, expiry.Add(time.Hour), compositionFailed, []string{
				"codex-review/codex_cli expires " + formatPrelaunchTime(expiry),
				"before the window ends " + formatPrelaunchTime(expiry.Add(time.Hour)),
			}},
			"expires within an attempt of the window's end": {writers, before, expiry.Add(-30 * time.Minute), compositionFailed, []string{
				"codex-review/codex_cli expires " + formatPrelaunchTime(expiry) +
					", so implementer admission stops starting runs on it from " + formatPrelaunchTime(lastAdmission),
			}},
			"already past its last admission": {writers, expiry, expiry.Add(time.Hour), compositionFailed, []string{
				"implementer admission stops starting runs on it from the start",
			}},
			"outlives the window by an attempt": {writers, before, lastAdmission, compositionPassed, []string{
				"the earliest, codex-review/codex_cli, expires " + formatPrelaunchTime(expiry) +
					" and is admitted for implementer until " + formatPrelaunchTime(lastAdmission),
				"setup-token enrollments record no expiry: claude-main/claude_code",
			}},
			"a lease-refreshed reviewer": {lineup, before, expiry.Add(time.Hour), compositionPassed, []string{
				"refreshes under its lease, so review admission reads no expiry: codex-review/codex_cli",
			}},
		} {
			var record prelaunchRecord
			checkPrelaunchCredentialExpiry(t.Context(), &record, st, tc.roles, budget,
				prelaunchWindow{now: tc.now, until: tc.until})
			check := findPrelaunchCheck(record, prelaunchGroupWindow, prelaunchWindowCredentialExpiry)
			if check.Status != tc.status {
				t.Errorf("%s: credential_expiry = %+v, want %s", name, check, tc.status)
			}
			for _, want := range tc.want {
				if !strings.Contains(check.Evidence, want) {
					t.Errorf("%s: evidence %q, want %q", name, check.Evidence, want)
				}
			}
		}
	})
}

func TestPrelaunchWindowUsageWindows(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	tree := loadAgentTreeAt(t, f.load(t))
	window := prelaunchWindow{now: prelaunchTestNow, until: prelaunchTestUntil}
	inside, after := prelaunchTestNow.Add(2*time.Hour), prelaunchTestUntil.Add(time.Hour)
	routed := func(order ...domain.ClientEnrollmentID) *domain.RoutingPolicy {
		return &domain.RoutingPolicy{Roles: []domain.RoutingPolicyRole{{Role: domain.RoleReviewer, Enrollments: order}}}
	}
	const codex, claude, absent = "codex-review/codex_cli", "claude-main/claude_code", "absent/codex_cli"
	f.adopt.withStore(t, func(st *store.Store) {
		observedAt := prelaunchTestNow.Add(-time.Hour)
		for name, tc := range map[string]struct {
			resets []*time.Time
			policy *domain.RoutingPolicy
			status compositionStatus
			want   string
		}{
			"no reset":                  {[]*time.Time{nil}, nil, compositionFailed, "(weekly usage_reading) resets at no recorded time"},
			"a reset inside the window": {[]*time.Time{&inside}, nil, compositionPassed, "reviewer resumes at " + formatPrelaunchTime(inside)},
			"a reset after the window":  {[]*time.Time{&after}, nil, compositionFailed, "(weekly usage_reading) resets " + formatPrelaunchTime(after)},
			"two windows free at the later reset": {
				[]*time.Time{&inside, &after},
				nil, compositionFailed,
				"(session usage_reading, weekly usage_reading) resets " + formatPrelaunchTime(after),
			},
			"an absent enrollment is passed over": {
				[]*time.Time{&after},
				routed(absent, codex), compositionFailed,
				"reviewer: pool",
			},
			"the lineup runs when none resolves": {[]*time.Time{&after}, routed(absent), compositionFailed, "reviewer: pool"},
			"an open pool frees the role": {
				[]*time.Time{&after},
				routed(codex, claude), compositionPassed,
				"no role the run launches is held",
			},
		} {
			observedAt = observedAt.Add(time.Minute)
			recordPrelaunchUsageReading(t, st, observedAt, tc.resets...)
			var record prelaunchRecord
			checkPrelaunchUsageWindows(t.Context(), &record, st, prelaunchRunRoles(prelaunchTaskLines{tree: tree}, tc.policy), window)
			check := findPrelaunchCheck(record, prelaunchGroupWindow, prelaunchWindowUsage)
			if check.Status != tc.status || !strings.Contains(check.Evidence, tc.want) {
				t.Errorf("%s: usage_windows = %+v, want %s naming %q", name, check, tc.status, tc.want)
			}
		}
	})
}

func TestPrelaunchRunRolesFollowTheRoutingPolicy(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	tree := loadAgentTreeAt(t, f.load(t))
	pinned := domain.TaskLineSelection{EnrollmentID: "claude-main/claude_code", ModelID: "claude-opus-5-5"}
	order := []domain.ClientEnrollmentID{"claude-main/claude_code", "codex-review/codex_cli"}
	policy := &domain.RoutingPolicy{Roles: []domain.RoutingPolicyRole{
		{Role: domain.RoleReviewer, Enrollments: order},
		{Role: domain.RoleImplementer, Enrollments: order},
	}}
	find := func(roles []prelaunchRole, role domain.RoleName) []domain.TaskLineSelection {
		t.Helper()
		i := slices.IndexFunc(roles, func(r prelaunchRole) bool { return r.role == role })
		if i < 0 {
			t.Fatalf("no %s in %+v", role, roles)
		}
		return roles[i].selections
	}
	lineup := find(prelaunchRunRoles(prelaunchTaskLines{tree: tree}, nil), domain.RoleReviewer)[0]
	reviewerLine := tree.Lineup[slices.IndexFunc(tree.Lineup, func(l agenttree.LineupLine) bool {
		return l.Key == string(domain.RoleReviewer)
	})]
	tree.Lineup = append(slices.Clone(tree.Lineup),
		agenttree.LineupLine{Key: "reviewer.shadow.second", Selection: reviewerLine.Selection},
		agenttree.LineupLine{Key: "specifier.escalated.deep", Selection: reviewerLine.Selection})
	policy.Roles = append(policy.Roles, domain.RoutingPolicyRole{Role: domain.RoleSpecifier, Enrollments: order})
	roles := prelaunchRunRoles(prelaunchTaskLines{tree: tree, lines: []domain.TaskLineChoice{
		{Role: domain.RoleImplementer, Selection: &pinned},
	}}, policy)
	var want []domain.TaskLineSelection
	for _, enrollment := range order {
		selection := lineup
		selection.EnrollmentID = enrollment
		want = append(want, selection)
	}
	if got := find(roles, domain.RoleReviewer); !slices.Equal(got, want) {
		t.Errorf("routed reviewer = %+v, want %+v", got, want)
	}
	if got := find(roles, domain.RoleImplementer); !slices.Equal(got, []domain.TaskLineSelection{pinned}) {
		t.Errorf("implementer = %+v, want the task line alone", got)
	}
	labels := map[string][]domain.TaskLineSelection{}
	for _, role := range roles {
		labels[role.label] = role.selections
	}
	if _, ok := labels["reviewer.shadow.second"]; ok {
		t.Errorf("roles %+v carry the shadow line", roles)
	}
	if got := labels["specifier.escalated.deep"]; !slices.Equal(got, []domain.TaskLineSelection{lineup}) {
		t.Errorf("escalated specifier = %+v, want its own line %+v", got, lineup)
	}
}

func recordPrelaunchUsageReading(t *testing.T, st *store.Store, observedAt time.Time, resets ...*time.Time) {
	t.Helper()
	ctx := t.Context()
	const enrollment = domain.ClientEnrollmentID("codex-review/codex_cli")
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		identity, err := tx.GetAuthIdentity(ctx, "codex-review")
		if err != nil {
			return err
		}
		generation, err := tx.CurrentEnrollmentGeneration(ctx, enrollment)
		if err != nil {
			return err
		}
		var windows []domain.WindowReading
		for i, resetsAt := range slices.Backward(resets) {
			windows = append(windows, domain.WindowReading{
				Window: []string{"weekly", "session"}[i], EnrollmentID: enrollment, Generation: generation.Ordinal,
				Status: domain.WindowStatusExhausted, ResetsAt: resetsAt, ObservedAt: observedAt,
			})
		}
		return tx.RecordPoolUsageObservation(ctx, domain.PoolUsageObservation{
			Pool: identity.EffectiveUsagePool(), Collector: enrollment,
			LastAttempt: &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: observedAt},
			Windows:     windows,
		}, observedAt)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPrelaunchWindowProjectImage(t *testing.T) {
	t.Parallel()
	const tip, older = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	observedAt := prelaunchTestNow.Add(-time.Hour)
	for name, tc := range map[string]struct {
		refusedAt, branch string
		status            compositionStatus
		want              string
	}{
		"a refusal at the observed tip": {
			tip, "main", compositionFailed,
			"image upkeep refused tip " + tip + " of acme/widgets@main (repair",
		},
		"a refusal at an older tip": {older, "main", compositionPassed, "no upkeep refusal holds tip " + tip},
		"a refusal at another branch's tip": {
			tip, "release", compositionPassed,
			"the recorded tip is of acme/widgets@release, not the settings' acme/widgets@main",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPrelaunchFixture(t)
			settings := f.load(t)
			image := prelaunchProjectImage(t, settings, settings.ApprovedRecipe)
			refusal, err := domain.NewImageUpkeepRefusal(domain.ImageUpkeepRefusalInput{
				RepositoryID: 42, Repository: "acme/widgets", Harness: domain.HarnessClientClaudeCode,
				TipSHA: tc.refusedAt, MeasuredFromImageID: image.ID, Class: domain.ImageUpkeepRefusalRepair,
				Findings:   []domain.ImageUpkeepClauseFinding{{Clause: domain.RebuildRefusalUnpinnedSource, Detail: "a source is unpinned"}},
				RecordedAt: observedAt,
			})
			if err != nil {
				t.Fatal(err)
			}
			st := storetest.Open(t, f.paths.DB, store.Options{})
			if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
				if err := tx.RecordRepositoryTipObservation(t.Context(), domain.RepositoryTipObservation{
					RepositoryID: 42, Repository: "acme/widgets", Branch: tc.branch, TipSHA: tip,
					ObservedAt: observedAt, UpkeepTipSHA: tip,
				}); err != nil {
					return err
				}
				_, err := tx.RecordImageUpkeepRefusal(t.Context(), refusal)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			record, body, _, err := f.run(t, f.windowArgs())
			check := findPrelaunchCheck(record, prelaunchGroupWindow, prelaunchWindowProjectImage)
			if check.Status != tc.status || !strings.Contains(check.Evidence, tc.want) {
				t.Fatalf("project_image = %+v, want %s naming %q\n%s", check, tc.status, tc.want, body)
			}
			if tc.status == compositionFailed && (!errors.Is(err, errPrelaunchFailed) ||
				!strings.Contains(check.Evidence, "observed "+formatPrelaunchTime(observedAt))) {
				t.Fatalf("prelaunch %v, evidence %q; want a failed run naming when the tip was observed", err, check.Evidence)
			}
		})
	}
}

func TestPrelaunchWindowMacosExecutor(t *testing.T) {
	t.Parallel()
	healthy := []macverify.Finding{{Piece: "slot fvslot1", State: macverify.StatePresent}}
	for name, tc := range map[string]struct {
		findings []macverify.Finding
		outcome  domain.ConformanceOutcome
		status   compositionStatus
		want     string
	}{
		"an unhealthy piece": {
			[]macverify.Finding{{Piece: "pf anchor", State: macverify.StateMissing}},
			domain.ConformancePassed, compositionFailed, "stop every macos_host job from the start: install piece pf anchor is missing",
		},
		"a failed pass": {
			healthy, domain.ConformanceFailed, compositionFailed,
			"the latest conformance pass for this configuration failed",
		},
		"a passed pass": {healthy, domain.ConformancePassed, compositionPassed, "shows no broken piece"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPrelaunchFixture(t)
			settings := f.load(t)
			settings.MacosVerification = &domain.MacosVerificationSettings{
				Root: "/Library/Freeside/macverify", Slots: []string{"fvslot2", "fvslot1"},
				XcodeBuild: "17F42", Swift: "swiftlang-6.1.2.1.2",
			}
			backend, err := prelaunchMacverifyBackend(*settings.MacosVerification)
			if err != nil {
				t.Fatal(err)
			}
			st := storetest.Open(t, f.paths.DB, store.Options{})
			defer func() { _ = st.Close() }()
			recordHostVerificationConformance(t, st, tc.outcome, backend.ConfigurationDigest())
			var inspected []macverify.InstallSpec
			window := prelaunchWindow{
				now: prelaunchTestNow, until: prelaunchTestUntil,
				inspectExecutor: func(spec macverify.InstallSpec) ([]macverify.Finding, error) {
					inspected = append(inspected, spec)
					return tc.findings, nil
				},
			}
			var record prelaunchRecord
			checkPrelaunchMacosExecutor(t.Context(), &record, st, settings, window)
			check := findPrelaunchCheck(record, prelaunchGroupWindow, prelaunchWindowMacosExecutor)
			if check.Status != tc.status || !strings.Contains(check.Evidence, tc.want) {
				t.Fatalf("macos_executor = %+v, want %s naming %q", check, tc.status, tc.want)
			}
			if len(inspected) != 1 || inspected[0].Root != "/Library/Freeside/macverify" ||
				inspected[0].SlotPrefix != "fvslot" || inspected[0].SlotCount != 2 {
				t.Fatalf("inspected %+v, want the settings' root and two fvslot slots", inspected)
			}
		})
	}
}

func TestPrelaunchExpiryRuleTakesTheMarginAloneForAWardlessRole(t *testing.T) {
	t.Parallel()
	const budget = time.Hour
	enrollment := domain.ClientEnrollment{RefreshStrategy: domain.RefreshOnDemand}
	added, margin, checked := prelaunchExpiryRule(domain.RoleTaskNamer, enrollment, budget)
	if added != 0 || margin != daemoncompose.AgentExpiryMargin || !checked {
		t.Errorf("wardless rule = %s, %s, %t; want no added time and the agent margin", added, margin, checked)
	}
	added, margin, checked = prelaunchExpiryRule(domain.RoleImplementer, enrollment, budget)
	if added != budget || margin != daemoncompose.AgentExpiryMargin || !checked {
		t.Errorf("writer rule = %s, %s, %t; want the attempt budget and the agent margin", added, margin, checked)
	}
	added, margin, checked = prelaunchExpiryRule(domain.RoleReviewer,
		domain.ClientEnrollment{RefreshStrategy: domain.RefreshExternal}, budget)
	if added != 0 || margin != 0 || !checked {
		t.Errorf("externally refreshed reviewer rule = %s, %s, %t; want an expiry read with nothing added", added, margin, checked)
	}
}

func TestPrelaunchUsageWindowsResumeAtAKnownResetBeforeAnUnknownOne(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	tree := loadAgentTreeAt(t, f.load(t))
	window := prelaunchWindow{now: prelaunchTestNow, until: prelaunchTestUntil}
	inside := prelaunchTestNow.Add(2 * time.Hour)
	const codex, claude = "codex-review/codex_cli", "claude-main/claude_code"
	policy := &domain.RoutingPolicy{Roles: []domain.RoutingPolicyRole{{
		Role: domain.RoleReviewer, Enrollments: []domain.ClientEnrollmentID{claude, codex},
	}}}
	f.adopt.withStore(t, func(st *store.Store) {
		observedAt := prelaunchTestNow.Add(-time.Hour)
		recordPrelaunchUsageReading(t, st, observedAt, &inside)
		if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
			identity, err := tx.GetAuthIdentity(t.Context(), "claude-main")
			if err != nil {
				return err
			}
			generation, err := tx.CurrentEnrollmentGeneration(t.Context(), claude)
			if err != nil {
				return err
			}
			return tx.RecordPoolUsageObservation(t.Context(), domain.PoolUsageObservation{
				Pool: identity.EffectiveUsagePool(), Collector: claude,
				LastAttempt: &domain.CollectionAttempt{Status: domain.CollectionAttemptSucceeded, At: observedAt},
				Windows: []domain.WindowReading{{
					Window: "weekly", EnrollmentID: claude, Generation: generation.Ordinal,
					Status: domain.WindowStatusExhausted, ObservedAt: observedAt,
				}},
			}, observedAt)
		}); err != nil {
			t.Fatal(err)
		}
		var record prelaunchRecord
		reviewer := slices.DeleteFunc(prelaunchRunRoles(prelaunchTaskLines{tree: tree}, policy), func(role prelaunchRole) bool {
			return role.label != string(domain.RoleReviewer)
		})
		checkPrelaunchUsageWindows(t.Context(), &record, st, reviewer, window)
		check := findPrelaunchCheck(record, prelaunchGroupWindow, prelaunchWindowUsage)
		if check.Status != compositionPassed || !strings.Contains(check.Evidence, "reviewer resumes at "+formatPrelaunchTime(inside)) {
			t.Errorf("usage_windows = %+v, want the reviewer resuming at the codex pool's known reset", check)
		}
	})
}

func TestPrelaunchMacverifySpecRefusesSlotsAnInstallDoesNotName(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		slots []string
		ok    bool
	}{
		"numbered from one":      {[]string{"fvslot2", "fvslot1"}, true},
		"a gap in the numbering": {[]string{"fvslot1", "fvslot3"}, false},
		"no prefix":              {[]string{"1", "2"}, false},
		"mixed prefixes":         {[]string{"fvslot1", "other2"}, false},
	} {
		section := domain.MacosVerificationSettings{
			Root: "/Library/Freeside/macverify", Slots: tc.slots, XcodeBuild: "17F42", Swift: "swiftlang-6.1.2.1.2",
		}
		if _, ok := prelaunchMacverifySpec(section); ok != tc.ok {
			t.Errorf("%s: spec for %v inspectable = %t, want %t", name, tc.slots, ok, tc.ok)
		}
	}
}

func TestPrelaunchMacverifyBackendMatchesTheDeputyComposition(t *testing.T) {
	t.Parallel()
	section := domain.MacosVerificationSettings{
		Root: "/Library/Freeside/macverify", Slots: []string{"fvslot2", "fvslot1"},
		XcodeBuild: "17F42", Swift: "swiftlang-6.1.2.1.2",
	}
	prelaunch, err := prelaunchMacverifyBackend(section)
	if err != nil {
		t.Fatal(err)
	}
	composed, err := daemoncompose.ComposeHostVerificationExecutor(t.Context(), openDeputyTestStore(t),
		daemoncompose.NewMacverifyExecutorConfig(&section, 0), false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := prelaunch.ConfigurationDigest(), composed.ConfigurationDigest(); got != want {
		t.Errorf("prelaunch digest %s, want the deputy's %s", got, want)
	}
}
