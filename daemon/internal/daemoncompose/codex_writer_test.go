package daemoncompose

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type fakeCodexWriteLauncher struct {
	*fakeCordonLauncher
	hasCodex   bool
	codexReqs  []cordon.CodexWriteRequest
	codexFn    func(context.Context, cordon.CodexWriteRequest) (cordon.LaunchResult, error)
	exportFn   func(context.Context, cordon.ExportRequest) (cordon.ExportResult, error)
	startedMap map[string]bool
}

func (f *fakeCodexWriteLauncher) HasCodexCLI() bool { return f.hasCodex }

func (f *fakeCodexWriteLauncher) CodexWrite(ctx context.Context, req cordon.CodexWriteRequest) (cordon.LaunchResult, error) {
	f.codexReqs = append(f.codexReqs, req)
	if f.codexFn != nil {
		return f.codexFn(ctx, req)
	}
	return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
}

func (f *fakeCodexWriteLauncher) Export(ctx context.Context, req cordon.ExportRequest) (cordon.ExportResult, error) {
	if f.exportFn != nil {
		return f.exportFn(ctx, req)
	}
	return f.fakeCordonLauncher.Export(ctx, req)
}

func (f *fakeCodexWriteLauncher) Started(_ context.Context, runID string) (bool, error) {
	if f.startedMap != nil {
		return f.startedMap[runID], nil
	}
	return false, nil
}

func testCodexSnapshot(t *testing.T) runnerio.CodexAccessSnapshot {
	t.Helper()
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	jwt := enc(`{"alg":"none"}`) + "." + enc(`{"exp":4102444800}`) + ".sig"
	body := `{"OPENAI_API_KEY":null,"auth_mode":"chatgpt","tokens":{"id_token":"` + jwt + `","access_token":"` + jwt + `","refresh_token":"","account_id":"acct-codex-1"}}`
	snap, err := runnerio.NewCodexAccessSnapshot([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestCordonGateBranchesToCodexWriteBeforeSetupTokenAndRefusesWrongHost(t *testing.T) {
	t.Parallel()
	snap := testCodexSnapshot(t)
	authID := domain.AuthIdentityID("codex-main")
	codexAdmission := domain.ExecutionAdmission{
		ID:              "adm-codex",
		RunID:           "run-1",
		Backend:         string(domain.BackendCordonedHostProcess),
		OperatingMode:   domain.ModeUnattended,
		AuthIdentityID:  &authID,
		ExecutionHostID: domain.DaemonHostID,
		AgentBinding: &domain.AdmissionAgentBinding{
			EnrollmentID:         "codex-main/codex_cli",
			EnrollmentGeneration: 2,
			AuthStoreVolume:      "/var/codex/auth.json",
			HarnessClient:        domain.HarnessClientCodexCLI,
		},
	}
	hostBody := []byte("codex host rules\n")
	launch := stage.CordonLaunch{
		InvocationID: "inv-codex-gate",
		RunID:        "run-codex-gate",
		Base: domain.BaseRevision{
			Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
			BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		},
		Prompt: []byte("implement it\n"),
		Instructions: runnerio.VendorInstructions{
			Vendor: domain.AgentVendorCodex, Delivery: domain.VendorInstructionDeliveryAppendFile,
			Present: true, Digest: domain.Digest(contentaddr.Sum(hostBody)), Body: hostBody,
		},
		Args: []string{
			"exec", "--json", "--ephemeral", "--skip-git-repo-check", "-s", "danger-full-access",
			"-m", "gpt-6.1-terra", "-c", `model_reasoning_effort="high"`, "--ignore-user-config", "--ignore-rules",
		},
	}

	launcher := &fakeCodexWriteLauncher{fakeCordonLauncher: newFakeCordonLauncher(), hasCodex: true}
	var gotIdentity domain.AuthIdentityID
	var gotPath string
	var gotGen int
	tokenCalled := false
	newGate := func(host domain.ExecutionHostID, l *fakeCodexWriteLauncher, withCodex bool) *cordonGate {
		var cb codexWriteLauncher
		if withCodex {
			cb = l
		}
		return &cordonGate{
			backend:      l,
			codexBackend: cb,
			host:         host,
			lost:         func(context.Context) (bool, error) { return false, nil },
			admission: func(context.Context, domain.InvocationID) (domain.ExecutionAdmission, error) {
				return codexAdmission, nil
			},
			readToken: func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error) {
				tokenCalled = true
				return runnerio.SetupToken{}, errors.New("claude setup token must not be read for Codex")
			},
			codexAccess: func(
				_ context.Context, _ domain.RunID, identity domain.AuthIdentityID, path string,
				admitted *credential.CodexAdmissionGeneration,
			) (runnerio.CodexAccessSnapshot, error) {
				gotIdentity, gotPath, gotGen = identity, path, admitted.Generation
				return snap, nil
			},
			settle: func(context.Context, domain.RunnerBackendClass, error) error { return nil },
			logger: slog.New(slog.DiscardHandler),
		}
	}
	gate := newGate(domain.DaemonHostID, launcher, true)

	end, err := gate.Launch(t.Context(), launch)
	if err != nil || end.EndedBy != stage.CordonEndedByExited {
		t.Fatalf("gate.Launch(Codex) = %+v, %v", end, err)
	}
	if tokenCalled {
		t.Fatal("gate read Claude setup token for a Codex admission")
	}
	if gotIdentity != authID || gotPath != "/var/codex/auth.json" || gotGen != 2 {
		t.Fatalf("codexAccess received (%q, %q, %d)", gotIdentity, gotPath, gotGen)
	}
	if len(launcher.codexReqs) != 1 || len(launcher.requests) != 0 {
		t.Fatalf("codexReqs=%d claudeReqs=%d, want 1 and 0", len(launcher.codexReqs), len(launcher.requests))
	}
	if launcher.codexReqs[0].HostInstructions == nil || launcher.codexReqs[0].HostInstructions.Vendor != domain.AgentVendorCodex {
		t.Fatalf("CodexWriteRequest missing Codex HostInstructions: %+v", launcher.codexReqs[0])
	}

	namedGate := newGate("named-mini", launcher, false)
	if _, err := namedGate.Launch(t.Context(), launch); err == nil {
		t.Fatal("named host gate launched a Codex writer")
	}

	noCLILauncher := &fakeCodexWriteLauncher{fakeCordonLauncher: newFakeCordonLauncher(), hasCodex: false}
	noCLIGate := newGate(domain.DaemonHostID, noCLILauncher, true)
	if _, err := noCLIGate.Launch(t.Context(), launch); err == nil {
		t.Fatal("gate without pinned Codex CLI launched a Codex writer")
	}
}

func TestCordonAdapterProofProvesCodexWriterAndProtectsClaudeCoverageOnBadCodexLine(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	now := time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)

	claudeID := domain.AuthIdentity{
		ID: "claude-main", Provider: domain.AuthProviderClaude, AccountBinding: "acct-claude-1",
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{AuthStoreVolume: "claude-vol", RefreshStrategy: domain.RefreshOnDemand},
	}
	claudeEnroll := domain.ClientEnrollment{
		ID: "claude-main/claude_code", AuthIdentityID: claudeID.ID,
		HarnessClient: domain.HarnessClientClaudeCode, Route: agentbaseline.DefaultClaudeRoute,
		AuthMethod: domain.AuthMethodSetupToken, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: claudeID.AccountBinding,
	}
	codexID := domain.AuthIdentity{
		ID: "codex-main", Provider: domain.AuthProviderOpenAI, AccountBinding: "acct-codex-1",
		AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{AuthStoreVolume: "/var/codex/auth.json", RefreshStrategy: domain.RefreshOnDemand},
	}
	codexEnroll := domain.ClientEnrollment{
		ID: "codex-main/codex_cli", AuthIdentityID: codexID.ID,
		HarnessClient: domain.HarnessClientCodexCLI, Route: agentbaseline.DefaultCodexRoute,
		AuthMethod: domain.AuthMethodOAuth, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: codexID.AccountBinding,
	}
	digestA := domain.Digest("sha256:" + strings.Repeat("a", 64))
	digestB := domain.Digest("sha256:" + strings.Repeat("b", 64))
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for _, id := range []domain.AuthIdentity{claudeID, codexID} {
			if err := tx.RecordAuthIdentity(ctx, id, now.Add(-5*time.Minute)); err != nil {
				return err
			}
		}
		for _, e := range []domain.ClientEnrollment{claudeEnroll, codexEnroll} {
			if err := tx.RecordClientEnrollment(ctx, e, now.Add(-4*time.Minute)); err != nil {
				return err
			}
		}
		for _, item := range []struct {
			id       domain.AuthIdentityID
			enroll   domain.ClientEnrollmentID
			vol      string
			account  string
			manifest domain.Digest
			expiry   *time.Time
		}{
			{claudeID.ID, claudeEnroll.ID, "claude-vol", claudeID.AccountBinding, digestA, nil},
			{codexID.ID, codexEnroll.ID, "/var/codex/auth.json", codexID.AccountBinding, digestB, new(now.Add(48 * time.Hour))},
		} {
			lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, item.id, domain.InvocationID("adopt-"+string(item.id)),
				&domain.LeaseGenerationBinding{
					EnrollmentID: item.enroll, Generation: 0,
					AuthStoreVolume: item.vol, StoreManifestDigest: &item.manifest,
				}, now.Add(-3*time.Minute), now.Add(10*time.Minute))
			if err != nil {
				return err
			}
			_, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
				EnrollmentID: item.enroll, AuthStoreVolume: item.vol,
				StoreManifestDigest: &item.manifest, LeaseFence: lease.Fence,
				TokenExpiry: item.expiry, AccountBinding: item.account,
				RecordedAt: now.Add(-2 * time.Minute),
			}, now.Add(-2*time.Minute))
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	prompts := map[domain.RoleName]agentbaseline.Prompt{
		domain.RoleSpecifier:   {Name: "spec", Digest: digestA},
		domain.RoleImplementer: {Name: "impl", Digest: digestA},
		domain.RoleRemediator:  {Name: "rem", Digest: digestA},
		domain.RoleReviewer:    {Name: "rev", Digest: digestA},
	}
	writers := map[domain.RoleName]agentbaseline.Selection{
		domain.RoleSpecifier:   {Model: "claude-sonnet-4-6", Effort: domain.EffortHigh},
		domain.RoleImplementer: {Model: "gpt-5.6-sol", Effort: domain.EffortHigh},
		domain.RoleRemediator:  {Model: "claude-sonnet-4-6", Effort: domain.EffortHigh},
	}
	tree, err := agentbaseline.Tree(agentbaseline.TreeInput{
		ClaudeEnrollment: claudeEnroll, CodexImplementer: &codexEnroll,
		ClaudeReviewEnrollment: &claudeEnroll,
		ReviewModel:            "claude-sonnet-4-6", ReviewEffort: domain.EffortHigh,
		Writers:        writers,
		TermsBasisDate: "2026-08-01", Prompts: prompts,
	})
	if err != nil {
		t.Fatal(err)
	}
	files, err := agenttree.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := agenttree.Revision(files)
	if err != nil {
		t.Fatal(err)
	}
	parsedTree, err := agenttree.Parse(files)
	if err != nil {
		t.Fatal(err)
	}
	selection := &engine.AgentSelection{
		Tree: parsedTree, LineupRevision: rev, Launch: agentbaseline.RoleLaunch,
		EffectiveEgress: []string{"api.anthropic.com:443"},
		VendorEffectiveEgress: map[domain.AgentVendor][]string{
			domain.AgentVendorClaude: {"api.anthropic.com:443"},
			domain.AgentVendorCodex:  {"chatgpt.com:443"},
		},
		AttemptBudget: 30 * time.Minute, ExpiryMargin: 5 * time.Minute,
	}

	readNonce := func(t *testing.T, seeder cordon.Seeder) (string, string) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "work")
		if err := seeder.FetchBaseWorktree(ctx, "owner/repo", "main", "", dir); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "conformance/input.txt")) //nolint:gosec // G304: test fixture inside t.TempDir()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw)), dir
	}

	extractToken := func(body []byte) string {
		const prefix = "Conformance instruction token: "
		text := string(body)
		at := strings.Index(text, prefix)
		if at < 0 {
			return ""
		}
		rest := text[at+len(prefix):]
		line, _, _ := strings.Cut(rest, "\n")
		return strings.TrimSpace(line)
	}

	exportsByRun := map[string]cordon.ExportResult{}
	launcher := &fakeCodexWriteLauncher{fakeCordonLauncher: newFakeCordonLauncher(), hasCodex: true}
	launcher.launchFn = func(_ context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
		readVal, _ := readNonce(t, req.Seeder)
		instrVal := extractToken(req.HostInstructions.Body)
		both := readVal + "\n" + instrVal + "\n"
		sessionAt := slices.Index(req.Args, "--session-id")
		sessionID := req.Args[sessionAt+1]
		isSpec := slices.Contains(req.Args, "--json-schema")
		var transcript string
		if isSpec {
			transcript = `{"type":"system","subtype":"init","session_id":"` + sessionID + `","mcp_servers":[],"plugins":[]}` + "\n" +
				`{"type":"result","subtype":"success","is_error":false,"session_id":"` + sessionID + `","structured_output":{"reply":"` + readVal + ` ` + instrVal + `","fetch_requests":null,"specification":null,"decisions":null}}` + "\n"
		} else {
			transcript = `{"type":"system","subtype":"init","session_id":"` + sessionID + `","mcp_servers":[],"plugins":[]}` + "\n" +
				`{"type":"result","subtype":"success","is_error":false,"session_id":"` + sessionID + `","result":"ok"}` + "\n"
		}
		exportsByRun[req.RunID] = conformanceExport(t, "", transcript, both, both)
		return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
	}
	launcher.codexFn = func(_ context.Context, req cordon.CodexWriteRequest) (cordon.LaunchResult, error) {
		readVal, _ := readNonce(t, req.Seeder)
		instrVal := extractToken(req.Instructions)
		both := readVal + "\n" + instrVal + "\n"
		transcript := strings.Join([]string{
			`{"type":"thread.started","thread_id":"t-codex-proof"}`,
			`{"type":"turn.started"}`,
			`{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`,
			`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}`,
		}, "\n") + "\n"
		exportsByRun[req.RunID] = conformanceExport(t, "", transcript, both, both)
		return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
	}
	launcher.exportFn = func(_ context.Context, req cordon.ExportRequest) (cordon.ExportResult, error) {
		res := exportsByRun[req.RunID]
		for i := range res.Evidence.Entries {
			res.Evidence.Entries[i].Provenance.ProducerInvocationID = req.Transcript.ProducerInvocationID
		}
		return res, nil
	}

	token, err := runnerio.NewSetupToken([]byte("sk-ant-" + "oat01-fixture-setup-token"))
	if err != nil {
		t.Fatal(err)
	}
	configDigest := domain.Digest("sha256:" + strings.Repeat("c", 64))
	proof := &CordonAdapterProof{
		Store: st,
		Selection: func(context.Context) (*engine.AgentSelection, error) {
			return selection, nil
		},
		Hosts: []CordonProofHost{{
			ID: domain.DaemonHostID, Launcher: launcher,
			Configuration: func() domain.Digest { return configDigest },
		}},
		ReadToken: func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error) {
			return token, nil
		},
		CodexWriter: launcher,
		CodexWriterAccess: func(
			context.Context, domain.RunID, domain.AuthIdentityID, string, *credential.CodexAdmissionGeneration,
		) (runnerio.CodexAccessSnapshot, error) {
			return testCodexSnapshot(t), nil
		},
		StateDir: t.TempDir(), SeedRoot: t.TempDir(),
		Base:   domain.BaseRevision{Repo: "owner/repo", RepositoryID: 1, BaseRef: "main"},
		Logger: slog.New(slog.DiscardHandler),
	}

	if err := proof.Prove(ctx); err != nil {
		t.Fatalf("proof.Prove(mixed lineup): %v", err)
	}
	for _, item := range []cordonedLaunchProof{
		cordonedLaunchProofs[0],
		cordonedLaunchProofs[1],
		cordonedCodexWriterProof,
	} {
		stands, err := adapterProofStands(ctx, st, item.proof)
		if err != nil || !stands {
			t.Fatalf("proof %s/%s stands = %t, %v; want true", item.vendor, item.launch(), stands, err)
		}
	}
	if len(launcher.codexReqs) != 1 {
		t.Fatalf("CodexWriter launches = %d, want 1", len(launcher.codexReqs))
	}

	writerPrompts := map[domain.RoleName]domain.Digest{
		domain.RoleSpecifier:   digestA,
		domain.RoleImplementer: digestA,
		domain.RoleRemediator:  digestA,
	}
	if failure := CheckWriterRolesOn(ctx, st, *selection, domain.BackendCordonedHostProcess, writerPrompts, now); failure != nil {
		t.Fatalf("CheckWriterRolesOn(cordoned) = %v, want nil", failure)
	}
	if _, err := selection.CheckRole(ctx, st, domain.RoleImplementer, domain.BackendFreshVMReadOnlyVolumeHandoff, digestA, now); err == nil {
		t.Fatal("CheckRole(implementer, ward) succeeded, want Codex writer refusal")
	}

	badTree := parsedTree
	badTree.Lineup = slices.Clone(parsedTree.Lineup)
	for i := range badTree.Lineup {
		if badTree.Lineup[i].Key == string(domain.RoleImplementer) {
			badTree.Lineup[i].Selection.Names.Enrollment = "missing-codex/codex_cli"
		}
	}
	badSelection := *selection
	badSelection.Tree = badTree
	proof.Selection = func(context.Context) (*engine.AgentSelection, error) { return &badSelection, nil }
	_ = proof.Prove(ctx)

	claudeStands, err := adapterProofStands(ctx, st, cordonedWriterProof)
	if err != nil || !claudeStands {
		t.Fatalf("bad Codex implementer erased Claude implementation coverage: stands=%t err=%v", claudeStands, err)
	}
	codexStands, err := adapterProofStands(ctx, st, cordonedCodexWriterProof.proof)
	if err != nil || codexStands {
		t.Fatalf("bad Codex implementer kept Codex implementation coverage: stands=%t err=%v", codexStands, err)
	}

	claudeOnlyTree := parsedTree
	claudeOnlyTree.Lineup = slices.Clone(parsedTree.Lineup)
	for i := range claudeOnlyTree.Lineup {
		if claudeOnlyTree.Lineup[i].Key == string(domain.RoleImplementer) {
			claudeOnlyTree.Lineup[i].Selection.Names = domain.AgentSelectionNames{
				Enrollment: string(claudeEnroll.ID), Model: "claude-opus-5-5", Effort: string(domain.EffortHigh),
			}
		}
	}
	claudeOnlySelection := *selection
	claudeOnlySelection.Tree = claudeOnlyTree
	proof.Selection = func(context.Context) (*engine.AgentSelection, error) { return &claudeOnlySelection, nil }
	for _, launch := range proof.launchProofs(ctx) {
		if launch.vendor == domain.AgentVendorCodex && launch.launch() == domain.StageNameImplementation {
			t.Fatalf("launchProofs included codex implementation on a Claude-implementer lineup: %+v", launch)
		}
	}
	if ran, err := proof.ProveHeld(ctx); err != nil || ran {
		t.Fatalf("ProveHeld on standing Claude-implementer lineup = (%t, %v), want (false, nil)", ran, err)
	}

	brokenRemediatorTree := parsedTree
	brokenRemediatorTree.Lineup = slices.Clone(parsedTree.Lineup)
	for i := range brokenRemediatorTree.Lineup {
		if brokenRemediatorTree.Lineup[i].Key == string(domain.RoleRemediator) {
			brokenRemediatorTree.Lineup[i].Selection.Names.Effort = "unsupported-effort"
		}
	}
	brokenRemediatorSelection := *selection
	brokenRemediatorSelection.Tree = brokenRemediatorTree
	proof.Selection = func(context.Context) (*engine.AgentSelection, error) { return &brokenRemediatorSelection, nil }
	_ = proof.Prove(ctx)
	claudeAfterBrokenRemediator, err := adapterProofStands(ctx, st, cordonedWriterProof)
	if err != nil || claudeAfterBrokenRemediator {
		t.Fatalf("broken Claude remediator beside Codex implementer kept Claude coverage: stands=%t err=%v",
			claudeAfterBrokenRemediator, err)
	}

	_ = claude.RunIDFor
	_ = codex.WriterProvider
}

func TestCodexForbiddenInstructionPathsSkipsDisabledIdentities(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	enabledAuth := filepath.Join(t.TempDir(), "enabled-codex-auth.json")
	if err := os.WriteFile(enabledAuth, []byte(`{"tokens":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	retiredAuth := filepath.Join(t.TempDir(), "deleted-retired-codex-auth.json")

	recordCodex := func(id domain.AuthIdentityID, enrollID domain.ClientEnrollmentID, acct, path string, enabled bool) {
		t.Helper()
		manifest := domain.Digest("sha256:" + strings.Repeat("5", 64))
		expiry := now.Add(24 * time.Hour)
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			if err := tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
				ID: id, Provider: domain.AuthProviderOpenAI,
				AccountBinding: acct, Enabled: enabled, AuthStoreMutationLease: true, CostOwner: "operator",
				Interim: domain.InterimClientFacts{AuthStoreVolume: path, RefreshStrategy: domain.RefreshOnDemand},
			}, now); err != nil {
				return err
			}
			if err := tx.RecordClientEnrollment(ctx, domain.ClientEnrollment{
				ID: enrollID, AuthIdentityID: id, HarnessClient: domain.HarnessClientCodexCLI,
				Route: agentbaseline.DefaultCodexRoute, AuthMethod: domain.AuthMethodOAuth,
				CredentialMode:  domain.CredentialSubscriptionContained,
				RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
				AccountBinding: acct,
			}, now); err != nil {
				return err
			}
			lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, id, domain.InvocationID("inv-"+string(id)),
				&domain.LeaseGenerationBinding{
					EnrollmentID: enrollID, Generation: 0,
					AuthStoreVolume: path, StoreManifestDigest: &manifest,
				}, now, now.Add(time.Hour))
			if err != nil {
				return err
			}
			_, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
				EnrollmentID: enrollID, AuthStoreVolume: path, StoreManifestDigest: &manifest,
				LeaseFence: lease.Fence, TokenExpiry: &expiry, AccountBinding: acct, RecordedAt: now,
			}, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	recordCodex("codex-enabled", "codex-enabled/codex_cli", "acct-enabled", enabledAuth, true)
	recordCodex("codex-retired", "codex-retired/codex_cli", "acct-retired", retiredAuth, false)

	paths, err := codexForbiddenInstructionPaths(ctx, st)
	if err != nil {
		t.Fatalf("codexForbiddenInstructionPaths: %v", err)
	}
	if !slices.Contains(paths, enabledAuth) {
		t.Fatalf("paths = %v, want enabled auth %q", paths, enabledAuth)
	}
	if slices.Contains(paths, retiredAuth) {
		t.Fatalf("paths = %v, must skip retired identity auth %q", paths, retiredAuth)
	}
}

func conformanceExport(
	t *testing.T, id domain.InvocationID, transcript, summary, output string,
) cordon.ExportResult {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	writeBlob := func(sub, body string) (export.Digest, int64) {
		sum := sha256.Sum256([]byte(body))
		hexDigest := hex.EncodeToString(sum[:])
		if err := root.MkdirAll(filepath.Join(sub, "sha256"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(filepath.Join(sub, "sha256", hexDigest), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return export.Digest("sha256:" + hexDigest), int64(len(body))
	}
	tDigest, tSize := writeBlob(export.EvidenceBlobsDirname, transcript)
	sDigest, sSize := writeBlob(export.EvidenceBlobsDirname, summary)
	oDigest, oSize := writeBlob("blobs", output)
	return cordon.ExportResult{
		Dir: dir, EvidencePresent: true,
		Manifest: export.Manifest{
			Version: export.ManifestVersion,
			Entries: []export.Entry{{
				Path: "conformance/output.txt", Kind: export.EntryRegular,
				Digest: &oDigest, Size: &oSize,
			}},
		},
		Evidence: export.EvidenceManifest{
			Version: export.EvidenceManifestVersion,
			Entries: []export.EvidenceEntry{
				{
					Label: "agent-transcript", MediaType: "application/jsonl", Digest: tDigest, Size: tSize,
					Provenance: export.EvidenceProvenance{ProducerInvocationID: string(id)},
				},
				{
					Label: export.SummaryEvidenceLabel, MediaType: "text/markdown", Digest: sDigest, Size: sSize,
					Provenance: export.EvidenceProvenance{ProducerInvocationID: string(id)},
				},
			},
		},
	}
}
