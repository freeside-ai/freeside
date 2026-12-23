package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/publish/publishtest"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

var prelaunchTestNow = time.Date(2026, 10, 24, 15, 0, 0, 0, time.UTC)

const prelaunchTestIssue = "https://github.com/acme/widgets/issues/7"

type prelaunchFixture struct {
	root                                string
	paths                               deputyPaths
	settings                            map[string]any
	host                                prelaunchHost
	preflight                           *fakePreflightEnvironment
	prober                              *fakeLineupProber
	task, policy, publication, workUnit string
	issue                               prelaunchIssueObservation
	issueErr                            error
	issueReads                          []string
	adopt                               *authAdoptFixture
}

func newPrelaunchFixture(t *testing.T) *prelaunchFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &prelaunchFixture{root: filepath.Join(base, "root")}
	f.paths = newDeputyPaths(filepath.Join(f.root, "daemon"))
	leaseRoot := filepath.Join(base, "rig-locks")
	for _, dir := range []string{leaseRoot, f.paths.StateRoot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	adopt := newAuthAdoptFixture(t)
	f.adopt = adopt
	_, patch, err := adopt.run(t, adopt.args("-terms-basis-date", "2026-10-24", "-pricing-revision", "2026-10",
		"-offer-not-after", "2027-10-24T00:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	checkout, commit := commitAdoptedPatch(t, patch)
	f.settings = deputySettingsFixture(t)
	tree := f.settings["agent_tree"].(map[string]any)
	tree["checkout"], tree["commit"] = checkout, commit
	tree["auth_identity"], tree["review_auth_identity"] = "claude-main", "codex-review"
	tree["auth_volume"] = adoptClaudeVolume
	f.settings["review"].(map[string]any)["auth_snapshot"] = adopt.storePath
	f.settings["repository"].(map[string]any)["allowed_paths"] = []string{"daemon/**"}
	f.settings["seed_root"] = filepath.Join(base, "seed")
	f.writeSettings(t)

	f.task, f.policy, f.publication = writeSubmissionInputs(t, base)
	f.writeIssueTask(t, prelaunchTestIssue)
	f.workUnit = declaredWorkUnit(t)

	settings := f.load(t)
	identities, err := deputyIdentities(settings)
	if err != nil {
		t.Fatal(err)
	}
	f.withStore(t, func(tx *store.WriteTx) error {
		for _, identity := range identities {
			if err := tx.RecordAuthIdentity(t.Context(), identity, prelaunchTestNow.Add(time.Hour)); err != nil {
				return err
			}
		}
		if err := tx.RecordTrustProfile(t.Context(), testPrelaunchTrustProfile(t), prelaunchTestNow); err != nil {
			return err
		}
		return appendPrelaunchProjectSection(t, tx, prelaunchOnboardedSection)
	})

	_, f.preflight = preflightFixture(t)
	f.preflight.rig.Resources = daemonlock.RigResources{
		StateRoot: f.paths.StateRoot, DatabasePath: f.paths.DB, ListenAddress: settings.Listen,
		SeedRoot: settings.SeedRoot, LeaseRoot: leaseRoot,
	}
	f.preflight.database.ProfileRepo, f.preflight.database.ProfileRepositoryID = "acme/widgets", 42
	f.preflight.database.ReviewAuthStoreVolume = adopt.storePath
	f.prober = passingLineupProber()
	f.host = prelaunchHost{
		authorityLock: func(string) (*publish.AuthorityWriterLock, error) {
			return publish.AcquireAuthorityWriterLock(base)
		},
		rig: &fakeRigHost{}, preflight: f.preflight, leaseRoot: leaseRoot,
		now: func() time.Time { return prelaunchTestNow }, build: "2dce6570ee23",
		preLease: func(loadedDeputySettings, deputyPaths) (deputyHomes, error) {
			home := filepath.Join(base, "home")
			return deputyHomes{home: home, account: home}, nil
		},
		prodAuthority: func(context.Context, deputyHomes, loadedDeputySettings, string, string) error { return nil },
		prober: func(*loadedDeputySettings, string, string) (lineupProber, error) {
			return f.prober, nil
		},
		inspectImage: func(context.Context, string) error { return nil },
		readIssue: func(_ context.Context, cfg preflightConfig, _ time.Time, number int) (prelaunchIssueObservation, error) {
			f.issueReads = append(f.issueReads, fmt.Sprintf("%s#%d repository %d db %s", cfg.Repo, number, cfg.RepositoryID, cfg.DBPath))
			return f.issue, f.issueErr
		},
	}
	f.issue = prelaunchIssueObservation{Status: http.StatusOK, State: "open"}
	return f
}

func (f *prelaunchFixture) writeIssueTask(t *testing.T, issueURL string) {
	t.Helper()
	if err := os.WriteFile(f.task, []byte(issueURL+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	publication := `{"recipe":"freeside.client-publication/v2","source_issue":"` + issueURL +
		`","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`
	if err := os.WriteFile(f.publication, []byte(publication), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *prelaunchFixture) writeSettings(t *testing.T) {
	t.Helper()
	f.settings["writers"] = map[string]any{
		"specifier":   map[string]any{"model": "claude-fable-5-1", "effort": "high"},
		"implementer": map[string]any{"model": "claude-opus-5-5", "effort": "max"},
		"remediator":  map[string]any{"model": "claude-opus-5-5", "effort": "max"},
	}
	f.settings["review"].(map[string]any)["model"] = "gpt-6.1-sol"
	f.settings["review"].(map[string]any)["effort"] = "max"
	body, err := json.Marshal(f.settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.paths.Settings, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *prelaunchFixture) load(t *testing.T) loadedDeputySettings {
	t.Helper()
	settings, err := loadDeputySettings(f.paths.Settings)
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

func (f *prelaunchFixture) withStore(t *testing.T, write func(*store.WriteTx) error) {
	t.Helper()
	st := storetest.Open(t, f.paths.DB, store.Options{})
	if err := st.Write(t.Context(), write); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

func (f *prelaunchFixture) args(extra ...string) []string {
	return append([]string{
		"-root", f.root, "-task", f.task, "-policy", f.policy, "-publication", f.publication,
		"-work-unit", f.workUnit,
	}, extra...)
}

func (f *prelaunchFixture) run(t *testing.T, args []string) (prelaunchRecord, []byte, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := runPrelaunchCommand(t.Context(), args, &stdout, &stderr, f.host)
	var record prelaunchRecord
	if stdout.Len() != 0 {
		if jsonErr := json.Unmarshal(stdout.Bytes(), &record); jsonErr != nil {
			t.Fatalf("stdout is not a record: %v\n%s", jsonErr, stdout.String())
		}
	}
	return record, stdout.Bytes(), stderr.String(), err
}

func testPrelaunchTrustProfile(t *testing.T) domain.AutomationTrustProfile {
	t.Helper()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: "acme/widgets", RepositoryID: 42,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        approveShadowReviewDigest("1"),
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: approveShadowReviewDigest("2"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func findPrelaunchCheck(record prelaunchRecord, group prelaunchGroup, name string) prelaunchCheck {
	for _, check := range record.Checks {
		if check.Group == group && check.Name == name {
			return check
		}
	}
	return prelaunchCheck{}
}

func TestPrelaunchPassesOnAReadyRoot(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	record, body, stderr, err := f.run(t, f.args())
	if err != nil {
		t.Fatalf("prelaunch: %v\nstderr=%s\n%s", err, stderr, body)
	}
	if !record.Passed || record.FirstMissing != nil || record.ManifestDigest == nil {
		t.Fatalf("record %s", body)
	}
	written, err := os.ReadFile(filepath.Join(f.paths.StateRoot, prelaunchRecordName))
	if err != nil || !bytes.Equal(written, body) {
		t.Fatalf("prelaunch.json %q, %v; want the printed bytes", written, err)
	}
}

func putLegacyDeputyPreflightCard(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		state, err := tx.ServerState(ctx)
		if err != nil {
			return err
		}
		subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
		names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
		if err != nil {
			return err
		}
		createdAt := deputyTestNow().UTC()
		posture := domain.HealthPostureBlocking
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID:        domain.ItemID(fmt.Sprintf("%s%d", deputyPreflightItemPrefix, state.Revision+1)),
			ProjectID: "project-system", Subject: subject,
			Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
			Reason:            "The deputy's start-up checks failed, so agent execution stays disabled: images. pull the images. This card closes on the next deputy start whose start-up checks pass; Acknowledge leaves it open.",
			RequestedDecision: []domain.Action{domain.ActionAcknowledge},
			HealthDiagnostic:  &domain.HealthDiagnostic{Code: deputyPreflightFailedCode, Impairs: domain.ImpairedCapabilityUnattendedAdmission},
			DisplayNames:      names, ItemVersion: 1,
			InterruptionClass: domain.InterruptionExceptional,
			CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
		}, nil)
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPrelaunchRecordGolden(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	st := storetest.Open(t, f.paths.DB, store.Options{})
	putLegacyDeputyPreflightCard(t, st)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	record, body, stderr, err := f.run(t, f.args())
	if err == nil || record.ManifestDigest == nil {
		t.Fatalf("prelaunch over an open card: %v\nstderr=%s", err, stderr)
	}
	settings := f.load(t)
	normalized := strings.NewReplacer(
		string(settings.Digest), "sha256:<settings>",
		string(*record.ManifestDigest), "sha256:<manifest>",
		settings.AgentTree.Commit, "<agent-tree-commit>",
	).Replace(string(body))
	golden.Assert(t, "prelaunch_record", []byte(normalized))
}

func TestPrelaunchSaysWhichHealthItemsADeputyStartCloses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openDeputyTestStore(t)
	putLegacyDeputyPreflightCard(t, st)
	role := &daemoncompose.RoleAdmissionError{Role: domain.RoleSpecifier, Err: errors.New("adapter proof timed out")}
	if err := daemoncompose.ReportRoleFailure(ctx, st, role, deputyTestNow()); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	check := func(name string, wantFix string, wantOwned map[string]bool) {
		t.Helper()
		var record prelaunchRecord
		checkPrelaunchHealth(ctx, &record, st)
		got := map[string]bool{}
		for _, item := range record.HealthItems {
			for prefix := range wantOwned {
				if strings.HasPrefix(string(item.ID), prefix) {
					got[prefix] = item.ClosesOnDeputyStart
				}
			}
		}
		if !reflect.DeepEqual(got, wantOwned) || len(record.HealthItems) != len(wantOwned) {
			t.Errorf("%s: closes_on_deputy_start by prefix %v over %d items, want %v", name, got, len(record.HealthItems), wantOwned)
		}
		if health := findPrelaunchCheck(record, prelaunchGroupState, "system_health"); health.Status != compositionFailed ||
			!strings.Contains(health.Fix, wantFix) {
			t.Errorf("%s: system_health %+v, want a fix naming %q", name, health, wantFix)
		}
	}

	for _, state := range []daemoncompose.ExecutionState{
		daemoncompose.ExecutionNotConfigured,
		daemoncompose.ExecutionSettingsRefused,
		daemoncompose.ExecutionCompositionFailed,
		daemoncompose.ExecutionHostCheckFailed,
		daemoncompose.ExecutionNoEnabledProject,
	} {
		if err := daemoncompose.ConvergeStoredState(ctx, st, state, "detail", nil, deputyTestNow, logger); err != nil {
			t.Fatal(err)
		}
		check("every item deputy-owned ("+string(state)+")",
			"start `freesided deputy -root <root> -listen <host:port> -prod-daemon <path>` once on this root",
			map[string]bool{
				deputyPreflightItemPrefix:                                              true,
				daemoncompose.ExecutionConfigurationItemPrefix:                         true,
				daemoncompose.AgentSelectionItemPrefix + daemoncompose.RoleCausePrefix: true,
			})
	}

	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		subject := domain.Subject{Type: domain.SubjectSystem, ID: "daemon"}
		names, err := tx.DisplayNamesFor(ctx, "project-system", subject)
		if err != nil {
			return err
		}
		createdAt := deputyTestNow().UTC()
		posture := domain.HealthPostureBlocking
		item, err := domain.NewAttentionItem(domain.AttentionItemInput{
			ID:        domain.ItemID(daemoncompose.AgentSelectionItemPrefix + "retired-claude-main"),
			ProjectID: "project-system", Subject: subject,
			Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal,
			Reason:            "Retired identity still has open tasks.",
			RequestedDecision: []domain.Action{domain.ActionAcknowledge},
			HealthDiagnostic:  &domain.HealthDiagnostic{Code: "agent_selection_inactive", Impairs: domain.ImpairedCapabilityUnattendedAdmission},
			DisplayNames:      names, ItemVersion: 1,
			InterruptionClass: domain.InterruptionExceptional,
			CreatedAt:         &createdAt, Posture: &posture, Status: domain.StatusOpen,
		}, nil)
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, item)
	}); err != nil {
		t.Fatal(err)
	}
	check("one item client-resolved", "resolve it in a paired client", map[string]bool{
		deputyPreflightItemPrefix:                                              true,
		daemoncompose.ExecutionConfigurationItemPrefix:                         true,
		daemoncompose.AgentSelectionItemPrefix + daemoncompose.RoleCausePrefix: true,
		daemoncompose.AgentSelectionItemPrefix + "retired-":                    false,
	})
}

func TestPrelaunchNamesTheFirstMissingPrerequisite(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		edit func(*testing.T, *prelaunchFixture)
		want prelaunchPrerequisite
		fix  string
	}{
		"fresh root": {func(t *testing.T, f *prelaunchFixture) {
			if err := os.Remove(f.paths.DB); err != nil {
				t.Fatal(err)
			}
		}, prelaunchNeedsAgentTree, "The First Start"},
		"commit not in the checkout": {func(t *testing.T, f *prelaunchFixture) {
			f.settings["agent_tree"].(map[string]any)["commit"] = strings.Repeat("d", 40)
			f.writeSettings(t)
		}, prelaunchNeedsAgentTree, "The First Start"},
		"no trust profile": {func(t *testing.T, f *prelaunchFixture) {
			f.resetStore(t, false, &prelaunchOnboardedSection)
		}, prelaunchNeedsTrustProfile, "freesided onboard acme/widgets -db "},
		"project never onboarded": {func(t *testing.T, f *prelaunchFixture) {
			f.resetStore(t, true, nil)
		}, prelaunchNeedsNoImage, "freesided onboard acme/widgets -no-image -project project-widgets"},
		"project on a project image": {func(t *testing.T, f *prelaunchFixture) {
			f.resetStore(t, true, &domain.ProjectSettingsInput{
				Section: domain.ProjectSectionAgentImage,
				Value:   json.RawMessage(`"registry.local/agent@sha256:` + strings.Repeat("a", 64) + `"`),
			})
		}, prelaunchNeedsNoImage, daemoncompose.ImageProjectFix("project-widgets", "acme/widgets")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPrelaunchFixture(t)
			tc.edit(t, f)
			record, body, stderr, err := f.run(t, f.args("-no-live"))
			if !errors.Is(err, errPrelaunchFailed) {
				t.Fatalf("err %v, want a failed prelaunch\n%s", err, body)
			}
			missing := record.FirstMissing
			if missing == nil || missing.Prerequisite != tc.want || !strings.Contains(missing.Fix, tc.fix) {
				t.Fatalf("first missing %+v, want %s with a fix naming %q", missing, tc.want, tc.fix)
			}
			if !strings.Contains(stderr, "first missing: "+string(tc.want)) {
				t.Fatalf("stderr %q does not name the first missing prerequisite", stderr)
			}
			for _, check := range []struct {
				group prelaunchGroup
				name  string
			}{
				{prelaunchGroupSettings, "settings"},
				{prelaunchGroupInputs, "submission"},
				{prelaunchGroupRig, "rig_lease"},
				{prelaunchGroupRig, "installed_daemon"},
			} {
				if got := findPrelaunchCheck(record, check.group, check.name).Status; got != compositionPassed {
					t.Fatalf("%s %s = %q, want passed\n%s", check.group, check.name, got, body)
				}
			}
			if record.ManifestDigest == nil {
				t.Fatalf("composition did not run\n%s", body)
			}
		})
	}
}

var prelaunchOnboardedSection = domain.ProjectSettingsInput{
	Section: domain.ProjectSectionRecipeBinding,
	Value: json.RawMessage(`{"repository":"acme/widgets","repository_id":42,"commit_sha":"` +
		strings.Repeat("c", 40) + `","recipe_digest":"sha256:` + strings.Repeat("b", 64) + `"}`),
}

func appendPrelaunchProjectSection(t *testing.T, tx *store.WriteTx, section domain.ProjectSettingsInput) error {
	t.Helper()
	section.ProjectID, section.SetBy = "project-widgets", "cli:test"
	_, err := tx.AppendProjectSettingsRevision(t.Context(), section, prelaunchTestNow)
	return err
}

func (f *prelaunchFixture) resetStore(t *testing.T, profile bool, section *domain.ProjectSettingsInput) {
	t.Helper()
	for _, path := range []string{f.paths.DB, f.paths.DB + "-wal", f.paths.DB + "-shm"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	settings := f.load(t)
	identities, err := deputyIdentities(settings)
	if err != nil {
		t.Fatal(err)
	}
	f.withStore(t, func(tx *store.WriteTx) error {
		for _, identity := range identities {
			if err := tx.RecordAuthIdentity(t.Context(), identity, prelaunchTestNow.Add(time.Hour)); err != nil {
				return err
			}
		}
		if profile {
			if err := tx.RecordTrustProfile(t.Context(), testPrelaunchTrustProfile(t), prelaunchTestNow); err != nil {
				return err
			}
		}
		if section != nil {
			return appendPrelaunchProjectSection(t, tx, *section)
		}
		return nil
	})
}

func TestPrelaunchFreshRootSkipsTheStateChecks(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	if err := os.Remove(f.paths.DB); err != nil {
		t.Fatal(err)
	}
	record, body, _, _ := f.run(t, f.args())
	for _, name := range []string{"state_database", "system_health", "routing_policy", "identities"} {
		if got := findPrelaunchCheck(record, prelaunchGroupState, name).Status; got != compositionNotRun {
			t.Fatalf("state %s = %q, want not_run\n%s", name, got, body)
		}
	}
	if record.RoutingPolicy != nil {
		t.Fatalf("routing_policy = %+v on a fresh root, want null", record.RoutingPolicy)
	}
	if _, err := os.Stat(f.paths.DB); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prelaunch created the database: %v", err)
	}
}

func TestPrelaunchRecordsTheRoutingPolicy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newRoutingFixture(t)
	check := func() prelaunchRecord {
		t.Helper()
		st, err := store.OpenReadOnly(ctx, f.dbPath, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		record := prelaunchRecord{Checks: []prelaunchCheck{}}
		checkPrelaunchRouting(ctx, &record, st)
		return record
	}

	unset := check()
	if got := findPrelaunchCheck(unset, prelaunchGroupState, "routing_policy"); got.Status != compositionPassed ||
		got.Evidence != "no routing policy is set; the router uses the lineup" || unset.RoutingPolicy != nil {
		t.Fatalf("before any set: check %+v, routing_policy %+v", got, unset.RoutingPolicy)
	}

	enrollment := string(f.lineup(t, domain.RoleImplementer).EnrollmentID)
	if _, err := f.set(ctx, "-order", "implementer="+enrollment); err != nil {
		t.Fatal(err)
	}
	set := check()
	got := findPrelaunchCheck(set, prelaunchGroupState, "routing_policy")
	if got.Status != compositionPassed || got.Evidence != "revision 1: implementer="+enrollment {
		t.Fatalf("after set: check %+v", got)
	}
	if set.RoutingPolicy == nil || set.RoutingPolicy.Revision != 1 || len(set.RoutingPolicy.Roles) != 1 ||
		!slices.Equal(set.RoutingPolicy.Roles[0].Enrollments, []domain.ClientEnrollmentID{domain.ClientEnrollmentID(enrollment)}) {
		t.Fatalf("after set: routing_policy %+v", set.RoutingPolicy)
	}
	shown, err := runRouting(ctx, "show", "-db", f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := json.Marshal(set.RoutingPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(shown) != string(recorded) {
		t.Fatalf("routing_policy %s, routing show %s", recorded, shown)
	}
}

func TestRoutingPolicyEvidenceNamesALegacyRole(t *testing.T) {
	t.Parallel()
	pool := domain.UsagePoolID("identity:a")
	got := routingPolicyEvidence(domain.RoutingPolicy{
		Revision: 3,
		Roles: []domain.RoutingPolicyRole{
			{Role: domain.RoleSpecifier, Agents: []string{"claude-a", "claude-b"}},
			{Role: domain.RoleImplementer, Enrollments: []domain.ClientEnrollmentID{"a/claude_code", "b/claude_code"}},
		},
		DrainFirstAccount: &pool,
	})
	want := "revision 3: specifier=agents claude-a,claude-b (orders nothing: the router uses the lineup); " +
		"implementer=a/claude_code,b/claude_code; drain-first account identity:a"
	if got != want {
		t.Fatalf("evidence\n got %q\nwant %q", got, want)
	}
}

func TestPrelaunchLeavesTheRootAsItFound(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	manifest := []byte("{\"earlier\":\"manifest\"}\n")
	if err := os.WriteFile(filepath.Join(f.paths.StateRoot, "composition-manifest.json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	before := prelaunchStoreSnapshot(t, f.paths.DB)
	live, _, _, err := f.run(t, f.args())
	if err != nil {
		t.Fatal(err)
	}
	offline, _, _, err := f.run(t, f.args("-no-live"))
	if err != nil {
		t.Fatal(err)
	}
	if *live.ManifestDigest != *offline.ManifestDigest {
		t.Fatalf("manifest digest %s live, %s with -no-live; the live checks must not feed it",
			*live.ManifestDigest, *offline.ManifestDigest)
	}
	if offline.LineupProbe != nil {
		t.Fatalf("-no-live ran the lineup probe: %+v", offline.LineupProbe)
	}
	if findPrelaunchCheck(live, prelaunchGroupLive, "target_issue").Status != compositionPassed || live.Issue == nil {
		t.Fatalf("the live run did not read the target issue: %+v", live.Issue)
	}
	if got, err := os.ReadFile(filepath.Join(f.paths.StateRoot, "composition-manifest.json")); err != nil || !bytes.Equal(got, manifest) {
		t.Fatalf("composition manifest %q, %v; want it untouched", got, err)
	}
	for _, path := range []string{f.paths.Acquisition, filepath.Join(f.paths.StateRoot, prelaunchAcquisitionName)} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("prelaunch left %s: %v", path, err)
		}
	}
	if after := prelaunchStoreSnapshot(t, f.paths.DB); !reflect.DeepEqual(before, after) {
		t.Fatalf("store changed: before %+v, after %+v", before, after)
	}
	settings := f.load(t)
	acquire, err := deputyRigAcquireConfig(f.paths, settings, f.host.leaseRoot, deputyOwnerNote)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := daemonlock.AcquireRig(acquire)
	if err != nil {
		t.Fatalf("lease after prelaunch: %v", err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
}

type prelaunchSnapshot struct {
	AsOfRevision int64
	Identities   []domain.AuthIdentity
	Enrollments  []domain.ClientEnrollment
}

func prelaunchStoreSnapshot(t *testing.T, dbPath string) prelaunchSnapshot {
	t.Helper()
	st, err := store.OpenReadOnly(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	health, err := readSystemHealthFrom(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	snap := prelaunchSnapshot{AsOfRevision: health.AsOfRevision}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		if snap.Identities, err = tx.ListAuthIdentities(t.Context()); err != nil {
			return err
		}
		for _, identity := range snap.Identities {
			enrollments, err := tx.ListClientEnrollments(t.Context(), identity.ID)
			if err != nil {
				return err
			}
			snap.Enrollments = append(snap.Enrollments, enrollments...)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(snap.Identities) != 2 {
		t.Fatalf("fixture identities %+v, want two", snap.Identities)
	}
	return snap
}

func TestPrelaunchReportsTheRigHolder(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		hold func(*testing.T, *prelaunchFixture) func()
		fix  func(*prelaunchFixture) string
	}{
		"live holder": {func(t *testing.T, f *prelaunchFixture) func() {
			lease := f.holdRig(t, f.paths.StateRoot, deputyOwnerNote)
			return func() { _ = lease.Close() }
		}, func(*prelaunchFixture) string { return "stop the holder" }},
		"this root's stale lease": {func(t *testing.T, f *prelaunchFixture) func() {
			if err := f.holdRig(t, f.paths.StateRoot, deputyOwnerNote).Abandon(); err != nil {
				t.Fatal(err)
			}
			return func() {}
		}, func(f *prelaunchFixture) string {
			return "freesided rig recover -state-root " + f.paths.StateRoot + " -confirm"
		}},
		"another root's stale lease": {func(t *testing.T, f *prelaunchFixture) func() {
			other := filepath.Join(filepath.Dir(f.root), "other", "daemon")
			if err := os.MkdirAll(other, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := f.holdRig(t, other, "").Abandon(); err != nil {
				t.Fatal(err)
			}
			return func() {}
		}, func(f *prelaunchFixture) string {
			return "freesided rig recover -state-root " + filepath.Join(filepath.Dir(f.root), "other", "daemon")
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPrelaunchFixture(t)
			defer tc.hold(t, f)()
			record, body, _, err := f.run(t, f.args())
			if !errors.Is(err, errPrelaunchFailed) {
				t.Fatalf("err %v, want a failed prelaunch", err)
			}
			lease := findPrelaunchCheck(record, prelaunchGroupRig, "rig_lease")
			if lease.Status != compositionFailed || !strings.Contains(lease.Fix, tc.fix(f)) {
				t.Fatalf("rig_lease %+v, want a failure whose fix names %q", lease, tc.fix(f))
			}
			for _, check := range []string{"composition", "target_issue", "lineup_probe"} {
				if !slices.ContainsFunc(record.Checks, func(c prelaunchCheck) bool {
					return c.Name == check && c.Status == compositionNotRun
				}) {
					t.Fatalf("%s ran without the lease\n%s", check, body)
				}
			}
			if got := findPrelaunchCheck(record, prelaunchGroupSettings, "settings").Status; got != compositionPassed {
				t.Fatalf("settings = %q, want passed", got)
			}
			if name == "this root's stale lease" {
				f.requireStaleLease(t)
			}
		})
	}
}

func (f *prelaunchFixture) holdRig(t *testing.T, stateRoot, note string) *daemonlock.RigLease {
	t.Helper()
	settings := f.load(t)
	lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: 4242, Note: note},
		StateRoot: stateRoot, DatabasePath: filepath.Join(stateRoot, "freeside.db"),
		ListenAddress: settings.Listen, SeedRoot: settings.SeedRoot, LeaseRoot: f.host.leaseRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func TestPrelaunchRefusesARootADaemonHolds(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	lock, err := daemonlock.Acquire(f.paths.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	record, body, _, err := f.run(t, f.args())
	if !errors.Is(err, errPrelaunchFailed) {
		t.Fatalf("err %v, want a failed prelaunch", err)
	}
	if got := findPrelaunchCheck(record, prelaunchGroupState, "state_database").Status; got != compositionFailed {
		t.Fatalf("state_database = %q, want failed\n%s", got, body)
	}
}

func TestPrelaunchRefusesAnUnbackedExecutionMode(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	f.host.preLease = func(settings loadedDeputySettings, paths deputyPaths) (deputyHomes, error) {
		return deputyPreLeaseChecks(settings, paths, func() ([]netip.Addr, error) { return nil, nil })
	}
	record, body, _, err := f.run(t, f.args("-no-live"))
	if !errors.Is(err, errPrelaunchFailed) {
		t.Fatalf("err %v, want a failed prelaunch", err)
	}
	check := findPrelaunchCheck(record, prelaunchGroupSettings, "settings")
	if check.Status != compositionFailed || !strings.Contains(check.Evidence, "repository.execution_mode") {
		t.Fatalf("settings = %+v, want an execution-mode refusal\n%s", check, body)
	}
}

func TestPrelaunchChecksTaskLinesAgainstTheTree(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	record, body, stderr, err := f.run(t, f.args("-no-live", "--task-line", "implementer=nobody/none/high"))
	if !errors.Is(err, errPrelaunchFailed) {
		t.Fatalf("err %v, want a failed prelaunch", err)
	}
	if got := findPrelaunchCheck(record, prelaunchGroupInputs, "task_lines").Status; got != compositionFailed ||
		!strings.Contains(stderr, "implementer=nobody/none/high") {
		t.Fatalf("task_lines = %q, stderr %q\n%s", got, stderr, body)
	}
	tree := loadAgentTreeAt(t, f.load(t))
	i := slices.IndexFunc(tree.Lineup, func(l agenttree.LineupLine) bool { return l.Key == string(domain.RoleImplementer) })
	if i < 0 {
		t.Fatal("the tree has no implementer line")
	}
	chosen := "implementer=" + tree.Lineup[i].Selection.TaskLineSelection().Text()
	record, body, _, err = f.run(t, f.args("-no-live", "--task-line", chosen))
	if err != nil || findPrelaunchCheck(record, prelaunchGroupInputs, "task_lines").Status != compositionPassed {
		t.Fatalf("a task line on the lineup's enrollment %s: %v\n%s", chosen, err, body)
	}
}

func TestPrelaunchResolvesTaskLinesAgainstTheStore(t *testing.T) {
	t.Parallel()
	f := newAuthAdoptFixture(t)
	_, patch, err := f.run(t, f.args())
	if err != nil {
		t.Fatalf("auth adopt: %v", err)
	}
	tree := loadAdoptedPatch(t, patch)
	i := slices.IndexFunc(tree.Lineup, func(l agenttree.LineupLine) bool { return l.Key == string(domain.RoleImplementer) })
	if i < 0 {
		t.Fatal("the adopted lineup binds no implementer")
	}
	line := tree.Lineup[i].Selection
	unsendable := line.TaskLineSelection()
	unsendable.Effort = "no-such-effort"
	absent := line.TaskLineSelection()
	absent.EnrollmentID = domain.ClientEnrollmentID("absent/claude_code")
	f.withStore(t, func(st *store.Store) {
		for name, tc := range map[string]struct {
			selection domain.TaskLineSelection
			want      string
		}{
			"the lineup's selection":  {line.TaskLineSelection(), ""},
			"an unsendable effort":    {unsendable, "no-such-effort"},
			"an unadopted enrollment": {absent, "no enrollment the store holds or the lineup names"},
		} {
			var record prelaunchRecord
			checkPrelaunchTaskLines(t.Context(), &record, st, prelaunchTaskLines{
				lines: []domain.TaskLineChoice{{Role: domain.RoleImplementer, Selection: &tc.selection}}, tree: tree,
			})
			check := findPrelaunchCheck(record, prelaunchGroupInputs, "task_lines")
			if tc.want == "" && check.Status != compositionPassed ||
				tc.want != "" && (check.Status != compositionFailed || !strings.Contains(check.Evidence, tc.want)) {
				t.Errorf("%s: task_lines = %+v", name, check)
			}
		}
	})
}

func loadAgentTreeAt(t *testing.T, settings loadedDeputySettings) agenttree.Tree {
	t.Helper()
	files, err := agenttree.ReadCommit(t.Context(), settings.AgentTree.Checkout, t.TempDir(), settings.AgentTree.Commit)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := agenttree.Parse(files)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestPrelaunchNoLiveSkipsTheLineupProbe(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	record, body, _, err := f.run(t, f.args("-no-live"))
	if err != nil {
		t.Fatal(err)
	}
	if got := findPrelaunchCheck(record, prelaunchGroupLive, "lineup_probe").Status; got != compositionNotRun {
		t.Fatalf("lineup_probe = %q, want not_run\n%s", got, body)
	}
	if len(f.prober.calls) != 0 {
		t.Fatalf("-no-live probed %d calls", len(f.prober.calls))
	}
	if issue := findPrelaunchCheck(record, prelaunchGroupLive, "target_issue"); issue.Status != compositionNotRun ||
		issue.Evidence != "-no-live" || record.Issue != nil || len(f.issueReads) != 0 {
		t.Fatalf("target_issue %+v, issue %+v, reads %v; want not_run with -no-live", issue, record.Issue, f.issueReads)
	}
	if _, err := os.Stat(filepath.Join(f.paths.StateRoot, lineupProbeRecordName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("-no-live wrote the lineup record: %v", err)
	}
}

func TestPrelaunchWritesTheLineupRecordAsProbeLineupDoes(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	f.settings["judgment"] = map[string]any{
		"claude_bin": "/opt/claude/bin/claude", "claude_sha256": strings.Repeat("e", 64),
		"model": "claude-sonnet-5-5", "effort": "medium", "publication_author_prompt": "/prompts/author.md",
	}
	f.writeSettings(t)
	f.host.build = "freesided 0.0.0-test"
	f.host.now = func() time.Time { return probeLineupTime }
	record, body, _, _ := f.run(t, f.args())
	if record.LineupProbe == nil {
		t.Fatalf("the probe did not run\n%s", body)
	}
	got, err := os.ReadFile(filepath.Join(f.paths.StateRoot, lineupProbeRecordName))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "lineup_probe_record.golden"))
	if err != nil {
		t.Fatal(err)
	}
	normalized := strings.ReplaceAll(string(got), string(*record.SettingsDigest), "sha256:"+strings.Repeat("f", 64))
	if normalized != string(want) {
		t.Fatalf("lineup-probe.json differs from probe-lineup's golden:\n%s", got)
	}
	embedded, err := json.MarshalIndent(record.LineupProbe, "", "  ")
	if err != nil || !bytes.Equal(append(embedded, '\n'), got) {
		t.Fatalf("the record's lineup_probe is not lineup-probe.json: %v", err)
	}
}

func TestPrelaunchLineupFailureFailsTheRun(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	f.prober.errs = map[string]error{fakeProbeKey(lineupSurfaceReviewImage, "gpt-6.1-sol"): errors.New("boom")}
	record, _, stderr, err := f.run(t, f.args())
	if !errors.Is(err, errPrelaunchFailed) ||
		findPrelaunchCheck(record, prelaunchGroupLive, "lineup_probe").Status != compositionFailed ||
		!strings.Contains(stderr, "live lineup_probe") {
		t.Fatalf("err %v, stderr %q; want a failed lineup probe", err, stderr)
	}
}

func TestPrelaunchRequiresTheWorkUnitAsSubmitDoes(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	args := []string{"-root", f.root, "-task", f.task, "-policy", f.policy, "-publication", f.publication, "-no-live"}
	record, body, _, err := f.run(t, args)
	submission := findPrelaunchCheck(record, prelaunchGroupInputs, "submission")
	if !errors.Is(err, errPrelaunchFailed) || submission.Status != compositionFailed ||
		!strings.Contains(submission.Evidence, errWorkUnitRequired.Error()) {
		t.Fatalf("err %v\n%s", err, body)
	}
}

func TestPrelaunchUsage(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	for name, args := range map[string][]string{
		"no root":                   {"-task", f.task, "-policy", f.policy, "-publication", f.publication},
		"relative root":             {"-root", "root", "-task", f.task, "-policy", f.policy, "-publication", f.publication},
		"no task":                   {"-root", f.root, "-policy", f.policy, "-publication", f.publication},
		"extra":                     append(f.args(), "extra"),
		"until not RFC 3339":        f.args("-until", "tomorrow 02:00"),
		"until not after the clock": f.args("-until", prelaunchTestNow.Format(time.RFC3339)),
	} {
		if _, _, _, err := f.run(t, args); !errors.Is(err, errPrelaunchUsage) {
			t.Fatalf("%s: %v, want a usage error", name, err)
		}
	}
}

func TestPrelaunchNamesAnImageMissingFromTheStore(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	const ref = "127.0.0.1:5005/freeside-exporter@sha256:" +
		"ce4eeb61a8b204a4faf3bdd34ed4c96680846ca64aec2842e4855af6a240b7cc"
	f.settings["images"].(map[string]any)["exporter"] = ref
	f.writeSettings(t)
	var inspected []string
	f.host.inspectImage = func(_ context.Context, got string) error {
		inspected = append(inspected, got)
		if got == ref {
			return errors.New("inspect image " + ref + ": exit status 1\nError: image not found: " + ref)
		}
		return nil
	}
	record, body, stderr, err := f.run(t, f.args("-no-live"))
	if !errors.Is(err, errPrelaunchFailed) || record.Passed {
		t.Fatalf("err %v; want a failed prelaunch\n%s", err, body)
	}
	settings := f.load(t)
	if want := []string{ref, settings.Images.Agent, settings.Images.Review}; !slices.Equal(inspected, want) {
		t.Fatalf("inspected %v, want %v", inspected, want)
	}
	check := findPrelaunchCheck(record, prelaunchGroupImages, "exporter_image")
	if check.Status != compositionFailed ||
		!strings.HasPrefix(check.Evidence, "images.exporter "+ref+" is not in the local container store: ") ||
		!strings.Contains(check.Fix, "container image pull --scheme http "+ref) {
		t.Fatalf("exporter_image = %+v", check)
	}
	for _, name := range []string{"implementer_image", "reviewer_image"} {
		if got := findPrelaunchCheck(record, prelaunchGroupImages, name).Status; got != compositionPassed {
			t.Fatalf("%s = %q, want passed", name, got)
		}
	}
	images := slices.IndexFunc(record.Checks, func(c prelaunchCheck) bool { return c.Group == prelaunchGroupImages })
	lease := slices.IndexFunc(record.Checks, func(c prelaunchCheck) bool { return c.Name == "rig_lease" })
	if images < 0 || lease < 0 || images > lease {
		t.Fatalf("images checks at %d, rig_lease at %d; want the images checks first", images, lease)
	}
	if !strings.Contains(stderr, "images exporter_image: images.exporter "+ref) {
		t.Fatalf("stderr %q does not name the image", stderr)
	}
}

func TestPrelaunchUnreadableSettingsStopEverything(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	if err := os.WriteFile(f.paths.Settings, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	record, body, _, err := f.run(t, f.args())
	if !errors.Is(err, errPrelaunchFailed) || record.SettingsDigest != nil {
		t.Fatalf("err %v\n%s", err, body)
	}
	for _, check := range record.Checks[1:] {
		if check.Status != compositionNotRun {
			t.Fatalf("%s %s ran without settings", check.Group, check.Name)
		}
	}
	if got := findPrelaunchCheck(record, prelaunchGroupState, "routing_policy").Status; got != compositionNotRun {
		t.Fatalf("state routing_policy = %q, want not_run\n%s", got, body)
	}
}

func TestPrelaunchEnumRegistration(t *testing.T) {
	t.Parallel()
	groups := map[prelaunchGroup]bool{}
	for _, group := range AllPrelaunchGroups {
		if !group.valid() || groups[group] {
			t.Fatalf("group %q is invalid or registered twice", group)
		}
		groups[group] = true
	}
	prerequisites := map[prelaunchPrerequisite]bool{}
	for _, prerequisite := range AllPrelaunchPrerequisites {
		if !prerequisite.valid() || prerequisites[prerequisite] {
			t.Fatalf("prerequisite %q is invalid or registered twice", prerequisite)
		}
		prerequisites[prerequisite] = true
	}
	if prelaunchGroup("").valid() || prelaunchGroup("unknown").valid() ||
		prelaunchPrerequisite("").valid() || prelaunchPrerequisite("unknown").valid() {
		t.Fatal("an unregistered value passed validation")
	}
	f := newPrelaunchFixture(t)
	for _, args := range [][]string{f.args(), f.windowArgs()} {
		record, _, _, _ := f.run(t, args)
		for _, check := range record.Checks {
			if !groups[check.Group] || !check.Status.valid() {
				t.Fatalf("check %+v has an unregistered group or status", check)
			}
		}
	}
}

func TestPrelaunchRefusesASourceAnUnfinishedTaskHolds(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	settings := f.load(t)
	if _, err := loadOrCreateTopicKey(f.paths.DB, false); err != nil {
		t.Fatal(err)
	}
	earlier, err := runSubmitCommand(t.Context(), submitCommandConfig{
		SubmissionID: "earlier", DBPath: f.paths.DB,
		TaskPath: f.task, PolicyPath: f.policy, WorkUnitPath: f.workUnit, PublicationPath: f.publication,
		ProjectID: settings.Repository.Project,
	})
	if err != nil {
		t.Fatal(err)
	}
	record, body, stderr, err := f.run(t, f.args("-no-live"))
	if !errors.Is(err, errPrelaunchFailed) {
		t.Fatalf("err %v, want a failed prelaunch\n%s", err, body)
	}
	check := findPrelaunchCheck(record, prelaunchGroupInputs, "duplicate_source")
	if check.Status != compositionFailed || !strings.Contains(check.Evidence, "task task-") ||
		!strings.Contains(stderr, "duplicate_source") || strings.Contains(check.Fix, "--replace") {
		t.Fatalf("duplicate_source %+v, stderr %q; want a failure naming the unfinished task", check, stderr)
	}

	runID := earlier.SpecificationRunID
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "prelaunch-failure", ProjectID: settings.Repository.Project,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionExecutionFailure, Priority: domain.PriorityHigh, Reason: "The run failed.",
		RequestedDecision: []domain.Action{domain.ActionStop}, ItemVersion: 1, Status: domain.StatusOpen,
		InterruptionClass: domain.InterruptionExceptional,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenExisting(t.Context(), f.paths.DB, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	err = st.Write(t.Context(), func(tx *store.WriteTx) error { return tx.PutAttentionItem(t.Context(), item) })
	if closeErr := st.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	record, body, _, err = f.run(t, f.args("-no-live"))
	if !errors.Is(err, errPrelaunchFailed) {
		t.Fatalf("err %v, want a failed prelaunch\n%s", err, body)
	}
	check = findPrelaunchCheck(record, prelaunchGroupInputs, "duplicate_source")
	if check.Status != compositionFailed || !strings.Contains(check.Fix, "--replace "+string(earlier.TaskID)) {
		t.Fatalf("duplicate_source %+v; want a fix naming submit --replace %s", check, earlier.TaskID)
	}
}

func TestPrelaunchBindsTheCommitAuthorToTheLaunch(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	publication := `{"recipe":"freeside.client-publication/v2","source_issue":"` + prelaunchTestIssue +
		`","commit_author":{"app_slug":"someone-else","bot_user_id":999}}`
	if err := os.WriteFile(f.publication, []byte(publication), 0o600); err != nil {
		t.Fatal(err)
	}
	record, body, _, err := f.run(t, f.args("-no-live"))
	if !errors.Is(err, errPrelaunchFailed) {
		t.Fatalf("err %v, want a failed prelaunch\n%s", err, body)
	}
	check := findPrelaunchCheck(record, prelaunchGroupInputs, "launch_binding")
	if check.Status != compositionFailed || !strings.Contains(check.Evidence, "someone-else[bot]") ||
		!strings.Contains(check.Fix, `app_slug "freeside-test"`) {
		t.Fatalf("launch_binding %+v, want a failure naming both bots", check)
	}
	if got := findPrelaunchCheck(record, prelaunchGroupInputs, "submission").Status; got != compositionPassed {
		t.Fatalf("submission = %q; the inputs pass on their own", got)
	}
}

func TestPrelaunchAbandonsALeaseItCannotRelease(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	rig := &fakeRigHost{}
	f.host.rig = rig
	f.host.prodAuthority = func(context.Context, deputyHomes, loadedDeputySettings, string, string) error {
		rig.runtimeCLI = true
		return nil
	}
	record, body, _, err := f.run(t, f.args("-no-live"))
	if !errors.Is(err, errPrelaunchFailed) {
		t.Fatalf("err %v, want a failed prelaunch\n%s", err, body)
	}
	lease := findPrelaunchCheck(record, prelaunchGroupRig, "rig_lease")
	if lease.Status != compositionFailed || !strings.Contains(lease.Evidence, "could not be released cleanly") ||
		!strings.Contains(lease.Fix, "freesided rig recover -state-root "+f.paths.StateRoot+" -confirm") {
		t.Fatalf("rig_lease %+v, want the release failure", lease)
	}
	if _, err := os.Stat(filepath.Join(f.paths.StateRoot, prelaunchAcquisitionName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the lease token outlived the run: %v", err)
	}
	f.requireStaleLease(t)
}

func (f *prelaunchFixture) requireStaleLease(t *testing.T) {
	t.Helper()
	settings := f.load(t)
	lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: 4242},
		StateRoot: f.paths.StateRoot, DatabasePath: f.paths.DB,
		ListenAddress: settings.Listen, SeedRoot: settings.SeedRoot, LeaseRoot: f.host.leaseRoot,
	})
	if stale := (*daemonlock.RigStaleError)(nil); !errors.As(err, &stale) {
		if lease != nil {
			_ = lease.Close()
		}
		t.Fatalf("acquire after prelaunch: %v, want the stale lease left for recovery", err)
	}
}

func TestPrelaunchNamesTheTreeMissingOnlyForAnUnresolvedLineup(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		err  error
		tree bool
	}{
		"unresolved role": {&daemoncompose.RoleAdmissionError{Role: domain.RoleReviewer, Err: engine.ErrAgentNotAdmissible}, true},
		"unreadable":      {errors.New("store unreadable"), false},
		"marked generation": {&daemoncompose.RoleAdmissionError{Role: domain.RoleReviewer, Err: &domain.GenerationIntegrityMarkedError{
			Mark: domain.GenerationIntegrityMark{EnrollmentID: "marked/codex_cli", Ordinal: 2, Finding: domain.CredentialIntegrityCorruption},
		}}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPrelaunchFixture(t)
			f.preflight.agentsError = tc.err
			record, body, _, err := f.run(t, f.args("-no-live"))
			if !errors.Is(err, errPrelaunchFailed) {
				t.Fatalf("err %v, want a failed prelaunch\n%s", err, body)
			}
			got := record.FirstMissing != nil && record.FirstMissing.Prerequisite == prelaunchNeedsAgentTree
			if got != tc.tree {
				t.Fatalf("first_missing %+v, want agent_tree %v\n%s", record.FirstMissing, tc.tree, body)
			}
		})
	}
}

func TestPrelaunchReadsTheTargetIssue(t *testing.T) {
	t.Parallel()
	retry := "retry; if it persists, check the App's issues:read grant on acme/widgets"
	cases := map[string]struct {
		issue    prelaunchIssueObservation
		err      error
		status   compositionStatus
		evidence string
		fix      string
		record   prelaunchIssue
	}{
		"open": {
			issue: prelaunchIssueObservation{Status: http.StatusOK, State: "open"}, status: compositionPassed,
			evidence: "issue #7 of acme/widgets is open and readable through the App's issues:read grant",
			record:   prelaunchIssue{URL: prelaunchTestIssue, Readable: true, State: "open"},
		},
		"closed": {
			issue: prelaunchIssueObservation{Status: http.StatusOK, State: "closed"}, status: compositionFailed,
			evidence: "issue #7 of acme/widgets is closed", fix: "choose an open issue",
			record: prelaunchIssue{URL: prelaunchTestIssue, Readable: true, State: "closed"},
		},
		"not found": {
			issue: prelaunchIssueObservation{Status: http.StatusNotFound}, status: compositionFailed,
			evidence: "GitHub answered 404 for #7 of acme/widgets through the App's issues:read grant: " +
				"there is no such issue, or it is a pull request, which that grant doesn't see",
			fix:    "choose an open issue",
			record: prelaunchIssue{URL: prelaunchTestIssue},
		},
		"gone": {
			issue: prelaunchIssueObservation{Status: http.StatusGone}, status: compositionFailed,
			evidence: "GitHub answered 410 for issue #7 of acme/widgets through the App's issues:read grant",
			fix:      "install the prod App on the repository, or choose an open issue",
			record:   prelaunchIssue{URL: prelaunchTestIssue},
		},
		"pull request": {
			issue:  prelaunchIssueObservation{Status: http.StatusOK, State: "open", PullRequest: true},
			status: compositionFailed, evidence: "#7 of acme/widgets is a pull request, not an issue",
			fix: "choose an open issue", record: prelaunchIssue{URL: prelaunchTestIssue, Readable: true, State: "open"},
		},
		"unrecognized state": {
			issue: prelaunchIssueObservation{Status: http.StatusOK, State: "locked"}, status: compositionFailed,
			evidence: `issue #7 of acme/widgets has state "locked", which is not recognized`,
			fix:      "report it; prelaunch knows open and closed",
			record:   prelaunchIssue{URL: prelaunchTestIssue, Readable: true, State: "locked"},
		},
		"other status": {
			issue: prelaunchIssueObservation{Status: http.StatusInternalServerError}, status: compositionFailed,
			evidence: "GitHub answered 500 for issue #7 of acme/widgets", fix: retry,
			record: prelaunchIssue{URL: prelaunchTestIssue},
		},
		"read error": {
			err: errors.New("decode the issue: unexpected EOF"), status: compositionFailed,
			evidence: "the issue could not be read: decode the issue: unexpected EOF", fix: retry,
			record: prelaunchIssue{URL: prelaunchTestIssue},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPrelaunchFixture(t)
			f.issue, f.issueErr = tc.issue, tc.err
			record, body, stderr, err := f.run(t, f.args())
			check := findPrelaunchCheck(record, prelaunchGroupLive, "target_issue")
			if check.Status != tc.status || check.Evidence != tc.evidence || check.Fix != tc.fix {
				t.Fatalf("target_issue %+v, want %s %q fix %q\n%s", check, tc.status, tc.evidence, tc.fix, body)
			}
			if record.Issue == nil || *record.Issue != tc.record {
				t.Fatalf("issue %+v, want %+v", record.Issue, tc.record)
			}
			want := []string{"acme/widgets#7 repository 42 db " + f.paths.DB}
			if !slices.Equal(f.issueReads, want) {
				t.Fatalf("reads %v, want %v", f.issueReads, want)
			}
			if tc.status == compositionPassed {
				if err != nil {
					t.Fatalf("prelaunch: %v\nstderr=%s", err, stderr)
				}
				return
			}
			if !errors.Is(err, errPrelaunchFailed) || !strings.Contains(stderr, "live target_issue: "+tc.evidence+"; fix: "+tc.fix) {
				t.Fatalf("err %v, stderr %q; want the failed check named", err, stderr)
			}
		})
	}
}

func TestPrelaunchSkipsATargetIssueTheAppDoesNotRead(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		task func(*testing.T, *prelaunchFixture)
		why  string
	}{
		"specification text": {func(t *testing.T, f *prelaunchFixture) {
			f.task, f.policy, f.publication = writeSubmissionInputs(t, t.TempDir())
		}, "the task is specification text, not an issue URL"},
		"another repository": {func(t *testing.T, f *prelaunchFixture) {
			f.writeIssueTask(t, "https://github.com/acme/gadgets/issues/7")
		}, "the issue is not in acme/widgets; the specifier reads it without the App's grant"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPrelaunchFixture(t)
			tc.task(t, f)
			record, body, _, _ := f.run(t, f.args())
			check := findPrelaunchCheck(record, prelaunchGroupLive, "target_issue")
			if check.Status != compositionNotRun || check.Evidence != tc.why || record.Issue != nil || len(f.issueReads) != 0 {
				t.Fatalf("target_issue %+v, issue %+v, reads %v; want not_run: %s\n%s",
					check, record.Issue, f.issueReads, tc.why, body)
			}
		})
	}
}

func TestPrelaunchMatchesTheManagedRepositoryCaseInsensitively(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	f.writeIssueTask(t, "https://github.com/Acme/Widgets/issues/7")
	record, body, _, _ := f.run(t, f.args())
	if check := findPrelaunchCheck(record, prelaunchGroupLive, "target_issue"); check.Status != compositionPassed {
		t.Fatalf("target_issue %+v, want passed\n%s", check, body)
	}
}

func TestPrelaunchSkipsTheTargetIssueWithoutATrustProfile(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	f.resetStore(t, false, nil)
	record, body, _, _ := f.run(t, f.args())
	check := findPrelaunchCheck(record, prelaunchGroupLive, "target_issue")
	if check.Status != compositionNotRun || !strings.Contains(check.Evidence, "no active trust profile") ||
		len(f.issueReads) != 0 {
		t.Fatalf("target_issue %+v, reads %v; want not_run without a trust profile\n%s", check, f.issueReads, body)
	}
}

func TestPrelaunchIssueReaderMintsFromDurableAuthority(t *testing.T) {
	t.Parallel()
	cfg, server, requests := newPrelaunchIssueReaderFixture(t, true, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+prelaunchIssueReadToken {
			t.Errorf("issue read authorization %q", r.Header.Get("Authorization"))
		}
		_, _ = fmt.Fprint(w, `{"number":7,"state":"open","title":"Spin the widget"}`)
	})
	observed, err := readManagedIssue(t.Context(), cfg, prelaunchTestNow, 7, server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if observed != (prelaunchIssueObservation{Status: http.StatusOK, State: "open"}) {
		t.Fatalf("observation %+v", observed)
	}
	if want := []string{
		`POST /app/installations/555/access_tokens {"issues":"read","metadata":"read"}`, "GET /repositories/42/issues/7",
	}; !slices.Equal(*requests, want) {
		t.Fatalf("requests %q, want %q", *requests, want)
	}
	audits := prelaunchMintAudits(t, cfg.DBPath)
	if len(audits) != 1 || audits[0].RequestedIssues != "read" || audits[0].GrantedIssues != "read" ||
		audits[0].RequestedContents != "" || audits[0].RepositoryID != 42 {
		t.Fatalf("mint audits %+v, want one issue-read row", audits)
	}
}

func TestPrelaunchIssueReaderFailsClosedWithoutATrustedInstallation(t *testing.T) {
	t.Parallel()
	cfg, server, requests := newPrelaunchIssueReaderFixture(t, false, func(http.ResponseWriter, *http.Request) {
		t.Error("the issue was read without a trusted installation")
	})
	_, err := readManagedIssue(t.Context(), cfg, prelaunchTestNow, 7, server.Client(), server.URL)
	if err == nil || !strings.Contains(err.Error(), "no registered GitHub App has authority") ||
		len(*requests) != 0 || len(prelaunchMintAudits(t, cfg.DBPath)) != 0 {
		t.Fatalf("err %v, requests %v; want a refusal before any request", err, *requests)
	}
}

func TestPrelaunchIssueReaderTrustsOnlyTheAnswerItAskedFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer func(http.ResponseWriter, *http.Request)
		want   prelaunchIssueObservation
		err    string
	}{
		"another issue's number": {
			answer: func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, `{"number":8,"state":"open"}`) },
			err:    "GitHub answered with issue #8 for #7",
		},
		"redirect": {
			answer: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/elsewhere", http.StatusMovedPermanently)
			},
			want: prelaunchIssueObservation{Status: http.StatusMovedPermanently},
		},
		"pull request": {
			answer: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, `{"number":7,"state":"open","pull_request":{"url":"https://api.github.com/x"}}`)
			},
			want: prelaunchIssueObservation{Status: http.StatusOK, State: "open", PullRequest: true},
		},
		"undecodable": {
			answer: func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, `{"number":7,`) },
			err:    "decode the issue",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, server, requests := newPrelaunchIssueReaderFixture(t, true, tc.answer)
			observed, err := readManagedIssue(t.Context(), cfg, prelaunchTestNow, 7, server.Client(), server.URL)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || strings.Contains(err.Error(), prelaunchIssueReadToken) {
					t.Fatalf("err %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || observed != tc.want {
				t.Fatalf("observation %+v, %v; want %+v", observed, err, tc.want)
			}
			if slices.Contains(*requests, "GET /elsewhere") {
				t.Fatalf("the reader followed a redirect: %q", *requests)
			}
		})
	}
}

const prelaunchIssueReadToken = "ghs_" + "PRELAUNCHISSUEREAD"

func newPrelaunchIssueReaderFixture(
	t *testing.T, trusted bool, answer func(http.ResponseWriter, *http.Request),
) (preflightConfig, *httptest.Server, *[]string) {
	t.Helper()
	state, credentials := prodAppDirs(t, t.TempDir())
	keystore, err := openTestKeystore(t, state, credentials)
	if err != nil {
		t.Fatal(err)
	}
	if err := keystore.SaveApp(publish.AppCredentials{
		Owner: "acme", OwnerID: 4242, Visibility: publish.AppVisibilityPrivate,
		AppID: 91, Name: "Freeside Acme", Slug: "freeside-acme",
		ClientID: "Iv1.acme", Key: setupTestKey(t),
	}); err != nil {
		t.Fatal(err)
	}
	authority, err := openTestAuthorityStore(t, state)
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.InitializeDocument(t.Context()); err != nil {
		t.Fatal(err)
	}
	installations := []publish.TrustedInstallationRecord{}
	if trusted {
		installations = append(installations, publish.TrustedInstallationRecord{
			InstallationID: 555, Account: "acme", AccountID: 4242, RepositoryIDs: []int64{42},
		})
	}
	if err := authority.UpdateDocument(t.Context(), func(document *publish.InstallationAuthorityDocument) error {
		document.Registrations = append(document.Registrations, publish.InstallationAuthorityEntry{
			RegistrationID: 91, ActiveEpoch: 1, DurableIntentRevision: 1,
			TrustedOwners:        []publish.TrustedOwnerRecord{{Login: "acme", ID: 4242}},
			TrustedInstallations: installations,
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	if err := storetest.Open(t, dbPath, store.Options{}).Close(); err != nil {
		t.Fatal(err)
	}

	var requests []string
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/555/access_tokens":
			var body struct {
				Permissions json.RawMessage `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			requests = append(requests, r.Method+" "+r.URL.Path+" "+string(body.Permissions))
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q,`+
				`"permissions":{"issues":"read","metadata":"read"},"repository_selection":"selected",`+
				`"repositories":[{"id":42,"name":"widgets"}]}`,
				prelaunchIssueReadToken, prelaunchTestNow.Add(time.Hour).Format(time.RFC3339))
		case "/repositories/42/issues/7":
			requests = append(requests, r.Method+" "+r.URL.Path)
			answer(w, r)
		default:
			requests = append(requests, r.Method+" "+r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})))
	t.Cleanup(server.Close)
	return preflightConfig{
		PublicationStateDir: state, PublicationCredentialsDir: credentials,
		AuthorityLock: publishtest.HoldAuthority(t, state),
		Repo:          "acme/widgets", RepositoryID: 42, DBPath: dbPath,
		ApprovedRecipe: approveShadowReviewDigest("a"),
	}, server, &requests
}

func prelaunchMintAudits(t *testing.T, dbPath string) []store.MintAudit {
	t.Helper()
	st, err := store.OpenReadOnly(t.Context(), dbPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var audits []store.MintAudit
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		audits, err = tx.ListMintAudits(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return audits
}

func TestPrelaunchGroupsAppearInTheirRegisteredOrder(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	record, body, _, _ := f.run(t, f.windowArgs())
	last := -1
	for _, group := range AllPrelaunchGroups {
		first := slices.IndexFunc(record.Checks, func(c prelaunchCheck) bool { return c.Group == group })
		if first < 0 {
			t.Fatalf("no %s check in a windowed record\n%s", group, body)
		}
		if first < last {
			t.Fatalf("group %s first appears at %d, before the group registered ahead of it at %d\n%s", group, first, last, body)
		}
		last = first
	}
}

func TestPrelaunchHoldsItsLeaseTokenApartFromTheDeputys(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	var held string
	f.host.prodAuthority = func(_ context.Context, _ deputyHomes, _ loadedDeputySettings, tokenFile, _ string) error {
		held = tokenFile
		if _, err := os.Stat(tokenFile); err != nil {
			t.Errorf("the lease token is not on disk under the lease: %v", err)
		}
		if _, err := os.Stat(f.paths.Acquisition); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the deputy's acquisition file exists under prelaunch's lease: %v", err)
		}
		return nil
	}
	if _, body, _, err := f.run(t, f.args("-no-live")); err != nil {
		t.Fatalf("prelaunch: %v\n%s", err, body)
	}
	if held == "" || held == f.paths.Acquisition {
		t.Fatalf("lease token %q, want a file other than the deputy's %s", held, f.paths.Acquisition)
	}
}

func TestPrelaunchLeavesTheManifestDigestNullWithoutAComposition(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	lease := f.holdRig(t, f.paths.StateRoot, deputyOwnerNote)
	defer func() { _ = lease.Close() }()
	record, body, _, err := f.run(t, f.args())
	if !errors.Is(err, errPrelaunchFailed) {
		t.Fatalf("err %v, want a failed prelaunch", err)
	}
	if record.ManifestDigest != nil || !bytes.Contains(body, []byte(`"manifest_digest": null`)) {
		t.Fatalf("manifest_digest %v without a composition, want null\n%s", record.ManifestDigest, body)
	}
}

func TestClosesOnDeputyStartLeavesARetiredIdentitysCard(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		item systemHealthItem
		want bool
	}{
		{
			name: "writer role item",
			item: systemHealthItem{ID: domain.ItemID(daemoncompose.AgentSelectionItemPrefix + daemoncompose.RoleCausePrefix + "implementer")},
			want: true,
		},
		{
			name: "retired identity item",
			item: systemHealthItem{ID: domain.ItemID(daemoncompose.AgentSelectionItemPrefix + "retired-claude-main")},
			want: false,
		},
		{
			name: "execution_not_configured card",
			item: systemHealthItem{
				ID:               domain.ItemID(daemoncompose.ExecutionConfigurationItemPrefix + "1"),
				HealthDiagnostic: &domain.HealthDiagnostic{Code: daemoncompose.ExecutionNotConfiguredCode},
			},
			want: true,
		},
		{
			name: "settings_refused card",
			item: systemHealthItem{
				ID:               domain.ItemID(daemoncompose.ExecutionConfigurationItemPrefix + "2"),
				HealthDiagnostic: &domain.HealthDiagnostic{Code: string(daemoncompose.ExecutionSettingsRefused)},
			},
			want: true,
		},
		{
			name: "composition_failed card",
			item: systemHealthItem{
				ID:               domain.ItemID(daemoncompose.ExecutionConfigurationItemPrefix + "3"),
				HealthDiagnostic: &domain.HealthDiagnostic{Code: string(daemoncompose.ExecutionCompositionFailed)},
			},
			want: true,
		},
		{
			name: "host_check_failed card",
			item: systemHealthItem{
				ID:               domain.ItemID(daemoncompose.ExecutionConfigurationItemPrefix + "4"),
				HealthDiagnostic: &domain.HealthDiagnostic{Code: string(daemoncompose.ExecutionHostCheckFailed)},
			},
			want: true,
		},
		{
			name: "no_enabled_project card",
			item: systemHealthItem{
				ID:               domain.ItemID(daemoncompose.ExecutionConfigurationItemPrefix + "5"),
				HealthDiagnostic: &domain.HealthDiagnostic{Code: string(daemoncompose.ExecutionNoEnabledProject)},
			},
			want: true,
		},
		{
			name: "legacy deputy_preflight_failed card",
			item: systemHealthItem{
				ID:               domain.ItemID(deputyPreflightItemPrefix + "6"),
				HealthDiagnostic: &domain.HealthDiagnostic{Code: deputyPreflightFailedCode},
			},
			want: true,
		},
		{
			name: "unrelated card with settings_refused code",
			item: systemHealthItem{
				ID:               "system-health-other-7",
				HealthDiagnostic: &domain.HealthDiagnostic{Code: string(daemoncompose.ExecutionSettingsRefused)},
			},
			want: false,
		},
	}
	for _, tc := range cases {
		if got := closesOnDeputyStart(tc.item); got != tc.want {
			t.Errorf("%s: closesOnDeputyStart(%s) = %v, want %v", tc.name, tc.item.ID, got, tc.want)
		}
	}
}

func prelaunchRigLeaseHeld(t *testing.T, f *prelaunchFixture) bool {
	t.Helper()
	settings := f.load(t)
	lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: 4242},
		StateRoot: f.paths.StateRoot, DatabasePath: f.paths.DB,
		ListenAddress: settings.Listen, SeedRoot: settings.SeedRoot, LeaseRoot: f.host.leaseRoot,
	})
	if err == nil {
		_ = lease.Close()
		return false
	}
	conflict := (*daemonlock.RigConflictError)(nil)
	return errors.As(err, &conflict)
}

type authorityObservingRig struct {
	*fakeRigHost
	stateDir      string
	lockTaken     bool
	authorityFree []bool
}

func (r *authorityObservingRig) RuntimeCLIActive(ctx context.Context, bin string) (bool, error) {
	if r.lockTaken {
		lock, err := publish.AcquireAuthorityWriterLock(r.stateDir)
		r.authorityFree = append(r.authorityFree, err == nil)
		if err == nil {
			_ = lock.Close()
		}
	}
	return r.fakeRigHost.RuntimeCLIActive(ctx, bin)
}

func TestPrelaunchRunsTheLeaseBoundChecksUnderTheLease(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	settings := f.load(t)
	lockDir := filepath.Dir(f.root)
	rig := &authorityObservingRig{fakeRigHost: &fakeRigHost{}, stateDir: lockDir}
	f.host.rig = rig
	var lockedDir string
	var authorityBeforeLease bool
	var underLease []string
	f.host.authorityLock = func(stateDir string) (*publish.AuthorityWriterLock, error) {
		lockedDir = stateDir
		rig.lockTaken = true
		authorityBeforeLease = !prelaunchRigLeaseHeld(t, f)
		return publish.AcquireAuthorityWriterLock(lockDir)
	}
	f.host.prodAuthority = func(context.Context, deputyHomes, loadedDeputySettings, string, string) error {
		if prelaunchRigLeaseHeld(t, f) {
			underLease = append(underLease, "prod authority")
		}
		return nil
	}
	f.host.readIssue = func(context.Context, preflightConfig, time.Time, int) (prelaunchIssueObservation, error) {
		if prelaunchRigLeaseHeld(t, f) {
			underLease = append(underLease, "issue read")
		}
		return prelaunchIssueObservation{Status: http.StatusOK, State: "open"}, nil
	}
	_, body, _, err := f.run(t, f.args())
	if !authorityBeforeLease {
		t.Fatalf("rig lease was already held when authorityLock ran")
	}
	if want := []string{"prod authority", "issue read"}; !slices.Equal(underLease, want) {
		t.Fatalf("ran under the lease: %v, want %v", underLease, want)
	}
	if err != nil {
		t.Fatalf("prelaunch: %v\n%s", err, body)
	}
	if lockedDir != settings.Prod.AppStateDir {
		t.Fatalf("authority lock on %q, want prod's App state directory %q", lockedDir, settings.Prod.AppStateDir)
	}
	if len(rig.authorityFree) == 0 || slices.Contains(rig.authorityFree, true) {
		t.Fatalf("authority lock free at the rig's runtime checks: %v, want it held across rig acquire and release", rig.authorityFree)
	}
	lock, err := publish.AcquireAuthorityWriterLock(lockDir)
	if err != nil {
		t.Fatalf("authority lock still held after prelaunch returned: %v", err)
	}
	_ = lock.Close()
}

func TestPrelaunchRecordsTheWindowEndInUTC(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	offset := prelaunchTestUntil.In(time.FixedZone("east", 2*60*60)).Format(time.RFC3339)
	record, body, _, _ := f.run(t, f.args("-no-live", "-until", offset))
	if record.Until == nil || !strings.Contains(string(body), `"until": "`+prelaunchTestUntil.UTC().Format(time.RFC3339)+`"`) {
		t.Fatalf("until %v from %s, want it recorded in UTC\n%s", record.Until, offset, body)
	}
}

func TestFirstPrelaunchMissingNamesNothingItCouldNotRead(t *testing.T) {
	t.Parallel()
	treeUnreadable := prelaunchRecord{}
	treeUnreadable.fail(prelaunchGroupAgentTree, "agent_tree", "permission denied", "make it readable")
	for name, tc := range map[string]struct {
		record prelaunchRecord
		state  prelaunchState
	}{
		"agent tree unreadable":   {treeUnreadable, prelaunchState{}},
		"trust profiles unread":   {prelaunchRecord{}, prelaunchState{present: true, read: true}},
		"project settings unread": {prelaunchRecord{}, prelaunchState{present: true, read: true, trustRead: true, trustProfile: true}},
	} {
		if missing := firstPrelaunchMissing(tc.record, false, loadedDeputySettings{}, deputyPaths{}, tc.state, nil); missing != nil {
			t.Errorf("%s: first missing %+v, want none", name, missing)
		}
	}
}

func TestPrelaunchImageChecksShareTheCompositionsNames(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	record, body, _, err := f.run(t, f.args("-no-live"))
	if err != nil {
		t.Fatalf("prelaunch: %v\n%s", err, body)
	}
	for _, image := range prelaunchImages(f.load(t)) {
		if findPrelaunchCheck(record, prelaunchGroupComposition, image.check).Name == "" {
			t.Errorf("the composition has no %s check\n%s", image.check, body)
		}
	}
}

func TestPrelaunchSkipsWhatTheAuthorityLockGuardsWhenItIsHeld(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	f.host.authorityLock = func(string) (*publish.AuthorityWriterLock, error) {
		return nil, errors.New("held by an executing prod")
	}
	record, body, _, err := f.run(t, f.args())
	if !errors.Is(err, errPrelaunchFailed) ||
		findPrelaunchCheck(record, prelaunchGroupRig, "app_authority_lock").Status != compositionFailed {
		t.Fatalf("err %v, want a failed app_authority_lock\n%s", err, body)
	}
	for _, check := range []struct {
		group prelaunchGroup
		name  string
	}{
		{prelaunchGroupRig, "rig_lease"},
		{prelaunchGroupRig, "installed_daemon"},
		{prelaunchGroupComposition, "composition"},
		{prelaunchGroupInputs, "launch_binding"},
		{prelaunchGroupLive, "target_issue"},
		{prelaunchGroupLive, "lineup_probe"},
	} {
		if got := findPrelaunchCheck(record, check.group, check.name).Status; got != compositionNotRun {
			t.Errorf("%s %s = %q without the authority lock, want not_run", check.group, check.name, got)
		}
	}
	if entries, err := os.ReadDir(f.host.leaseRoot); err == nil && len(entries) != 0 {
		t.Fatalf("held authority lock wrote under lease root %s: %v", f.host.leaseRoot, entries)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read lease root %s: %v", f.host.leaseRoot, err)
	}
}

func TestPrelaunchTaskLinesWithoutAnOpenStore(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		root func(*testing.T, *prelaunchFixture) func()
		want compositionStatus
	}{
		"fresh root": {func(t *testing.T, f *prelaunchFixture) func() {
			if err := os.Remove(f.paths.DB); err != nil {
				t.Fatal(err)
			}
			return func() {}
		}, compositionPassed},
		"database held by a daemon": {func(t *testing.T, f *prelaunchFixture) func() {
			lock, err := daemonlock.Acquire(f.paths.DB)
			if err != nil {
				t.Fatal(err)
			}
			return func() { _ = lock.Close() }
		}, compositionNotRun},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPrelaunchFixture(t)
			tree := loadAgentTreeAt(t, f.load(t))
			i := slices.IndexFunc(tree.Lineup, func(l agenttree.LineupLine) bool { return l.Key == string(domain.RoleImplementer) })
			if i < 0 {
				t.Fatal("the tree has no implementer line")
			}
			defer tc.root(t, f)()
			line := "implementer=" + tree.Lineup[i].Selection.TaskLineSelection().Text()
			record, body, _, _ := f.run(t, f.args("-no-live", "--task-line", line))
			if got := findPrelaunchCheck(record, prelaunchGroupInputs, "task_lines").Status; got != tc.want {
				t.Fatalf("task_lines = %q, want %q\n%s", got, tc.want, body)
			}
		})
	}
}

func TestPrelaunchReadsTheIssueOnTheCurrentClock(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	clock := prelaunchTestNow
	f.host.now = func() time.Time {
		clock = clock.Add(time.Minute)
		return clock
	}
	var signedAt time.Time
	f.host.readIssue = func(_ context.Context, _ preflightConfig, now time.Time, _ int) (prelaunchIssueObservation, error) {
		signedAt = now
		return prelaunchIssueObservation{Status: http.StatusOK, State: "open"}, nil
	}
	record, body, _, err := f.run(t, f.args())
	if err != nil {
		t.Fatalf("prelaunch: %v\n%s", err, body)
	}
	if !signedAt.After(record.CheckedAt) {
		t.Fatalf("the issue read signed at %s, not after the checks began at %s", signedAt, record.CheckedAt)
	}
}

func TestPrelaunchIssueReaderReleasesTheDaemonLockBeforeTheRead(t *testing.T) {
	t.Parallel()
	var dbPath string
	cfg, server, _ := newPrelaunchIssueReaderFixture(t, true, func(w http.ResponseWriter, _ *http.Request) {
		lock, err := daemonlock.Acquire(dbPath)
		if err != nil {
			t.Errorf("the daemon lock is held during the issue read: %v", err)
		} else {
			_ = lock.Close()
		}
		_, _ = fmt.Fprint(w, `{"number":7,"state":"open"}`)
	})
	dbPath = cfg.DBPath
	if _, err := readManagedIssue(t.Context(), cfg, prelaunchTestNow, 7, server.Client(), server.URL); err != nil {
		t.Fatal(err)
	}
}

func TestPrelaunchAppliesSubmitsPolicyChecks(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		key, value string
	}{
		"launch size":          {"execution.writer_cpus", "lots"},
		"specification policy": {"specification.max_iterations", "many"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPrelaunchFixture(t)
			var keys []map[string]any
			body, err := os.ReadFile(f.policy)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(body, &keys); err != nil {
				t.Fatal(err)
			}
			keys = slices.DeleteFunc(keys, func(k map[string]any) bool { return k["key"] == tc.key })
			keys = append(keys, map[string]any{"key": tc.key, "value": tc.value, "provenance": keys[0]["provenance"]})
			body, err = json.Marshal(keys)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.policy, body, 0o600); err != nil {
				t.Fatal(err)
			}
			record, out, _, _ := f.run(t, f.args("-no-live"))
			if got := findPrelaunchCheck(record, prelaunchGroupInputs, "submission"); got.Status != compositionFailed {
				t.Fatalf("submission %+v with %s=%s, want failed\n%s", got, tc.key, tc.value, out)
			}
		})
	}
}

func TestPrelaunchClassifiesAnAgentTreePatchMismatch(t *testing.T) {
	t.Parallel()
	differing := "diff --git a/policy/agents/extra b/policy/agents/extra\nnew file mode 100644\n" +
		"--- /dev/null\n+++ b/policy/agents/extra\n@@ -0,0 +1 @@\n+extra\n"
	for name, tc := range map[string]struct {
		place   func(*testing.T, string)
		missing bool
	}{
		"patch differs from the commit": {func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(differing), 0o600); err != nil {
				t.Fatal(err)
			}
		}, true},
		"patch unreadable": {func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPrelaunchFixture(t)
			tc.place(t, f.paths.Patch)
			record, body, _, _ := f.run(t, f.args("-no-live"))
			if got := findPrelaunchCheck(record, prelaunchGroupAgentTree, "agent_tree").Status; got != compositionFailed {
				t.Fatalf("agent_tree = %q, want failed\n%s", got, body)
			}
			missing := record.FirstMissing != nil && record.FirstMissing.Prerequisite == prelaunchNeedsAgentTree
			if missing != tc.missing {
				t.Fatalf("first_missing %+v, want agent_tree named %v\n%s", record.FirstMissing, tc.missing, body)
			}
		})
	}
}

func TestPrelaunchFailsIdentitiesWhoseFixedBindingsDiffer(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	for _, path := range []string{f.paths.DB, f.paths.DB + "-wal", f.paths.DB + "-shm"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	identities, err := deputyIdentities(f.load(t))
	if err != nil {
		t.Fatal(err)
	}
	identities[0].AuthStoreMutationLease = !identities[0].AuthStoreMutationLease
	f.withStore(t, func(tx *store.WriteTx) error {
		for _, identity := range identities {
			if err := tx.RecordAuthIdentity(t.Context(), identity, prelaunchTestNow.Add(time.Hour)); err != nil {
				return err
			}
		}
		return nil
	})
	record, body, _, _ := f.run(t, f.args("-no-live"))
	check := findPrelaunchCheck(record, prelaunchGroupState, "identities")
	if check.Status != compositionFailed || !strings.Contains(check.Evidence, string(identities[0].ID)) {
		t.Fatalf("identities %+v, want a failure naming %s\n%s", check, identities[0].ID, body)
	}
}

func TestPrelaunchKeepsATokenWriteFailureBesideTheRelease(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	token := filepath.Join(f.paths.StateRoot, prelaunchAcquisitionName)
	if err := os.MkdirAll(filepath.Join(token, "occupied"), 0o700); err != nil {
		t.Fatal(err)
	}
	record, body, _, _ := f.run(t, f.args("-no-live"))
	lease := findPrelaunchCheck(record, prelaunchGroupRig, "rig_lease")
	if lease.Status != compositionFailed || !strings.Contains(lease.Evidence, "could not write the lease token") ||
		!strings.Contains(lease.Evidence, "could not be released cleanly") {
		t.Fatalf("rig_lease %+v, want the token-write and release failures together\n%s", lease, body)
	}
}
