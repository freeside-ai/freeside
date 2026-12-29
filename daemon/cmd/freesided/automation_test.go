package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type fixtureDecision struct {
	SharedAccounts                         []int64
	Challenge                              fixtureChallenge
	Designation                            domain.AutomationHolder
	Exclusive, Admitted, InventoryComplete bool
	Epoch, Fence                           int64
	Expires                                time.Time
	Transfer, SharedTransfer               domain.Digest
	Snapshot                               domain.AutomationSnapshot
	Grants                                 []domain.AutomationGrant
	RepairSlots                            []engine.AutomationRelease
	Exclusions                             []string
	Probe                                  publish.AutomationProbe
	Effect                                 *struct{}
}

type fixtureChallenge struct {
	Repair                            json.RawMessage
	Scope                             domain.AutomationScope
	Session, Nonce, SyncEpoch         string
	Build, Consent, Snapshot, Payload domain.Digest
	Revision, SnapshotRevision        int64
	Operation                         string
}

type fixtureAuthority struct {
	t              *testing.T
	root           string
	mu             sync.Mutex
	decision       fixtureDecision
	handover       engine.AutomationHandover
	enrollment     engine.AutomationEnrollment
	epoch          string
	administrator  ed25519.PublicKey
	machine        ed25519.PublicKey
	administrating ed25519.PrivateKey
	serving        ed25519.PrivateKey
}

func automationOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func automationID(t *testing.T, v any) domain.Digest {
	t.Helper()
	id, err := domain.AutomationDigest(v)
	automationOK(t, err)
	return id
}

func (f *fixtureAuthority) put(name string, v any) {
	f.t.Helper()
	data, err := json.Marshal(v)
	automationOK(f.t, err)
	automationOK(f.t, os.WriteFile(filepath.Join(f.root, name), data, 0o600))
}

func (f *fixtureAuthority) publish(generation, snapshot int64) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.enrollment.Holder
	h.Generation = generation
	f.enrollment.Holder = h
	d := &f.decision
	if generation > 1 {
		f.handover.PreviousTransfer, f.handover.Previous, f.handover.Old = d.Transfer, f.handover.Current, f.handover.Next
	}
	f.handover.Current = engine.AutomationAssignment{Generation: generation, Landing: "freeside", Cleanup: "standalone"}
	f.handover.LanderRead, f.handover.CleanupRead, f.handover.Next = f.handover.Current, f.handover.Current, h
	b := f.enrollment.Bounds
	grant := domain.AutomationGrant{Holder: h, Action: domain.MergePR, Bounds: b, ValidFrom: f.handover.Cutoff, ValidUntil: f.handover.Cutoff.AddDate(1, 0, 0), Uses: 3, Cost: 8, Attempts: 3, Concurrency: 1, Backoff: time.Second}
	id, err := grant.ID()
	automationOK(f.t, err)
	f.enrollment.Grants = []domain.AutomationGrantID{id}
	d.Designation, d.Grants = h, []domain.AutomationGrant{grant}
	d.Snapshot = domain.AutomationSnapshot{Holder: h, Build: f.enrollment.Build, Lineage: b.Lineage, Capabilities: b.Capabilities, Facts: b.Policy, Evaluator: f.enrollment.Evaluator, Revision: snapshot, Grants: f.enrollment.Grants}
	d.Transfer = automationID(f.t, f.handover)
	d.SharedTransfer = d.Transfer
	f.put("evidence/"+contentaddr.Hex(string(d.Transfer)), f.handover)
	f.put("42-land-approved-prs.json", struct {
		Enrollment             engine.AutomationEnrollment
		Administrator, Machine ed25519.PublicKey
		SyncEpoch              string
		Devices                []domain.DeviceID
	}{f.enrollment, f.administrator, f.machine, f.epoch, nil})
}

func (f *fixtureAuthority) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	raw, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return
	}
	f.mu.Lock()
	d := f.decision
	f.mu.Unlock()
	if err = json.Unmarshal(raw, &d.Challenge); err != nil {
		f.t.Error(err)
		return
	}
	d.Expires = time.Now().Add(20 * time.Second).UTC()
	message, err := json.Marshal(d)
	if err != nil {
		f.t.Error(err)
		return
	}
	_ = json.NewEncoder(c).Encode(struct {
		Decision               json.RawMessage
		Administrator, Machine []byte
	}{message, ed25519.Sign(f.administrating, message), ed25519.Sign(f.serving, message)})
}

func newFixtureAuthority(t *testing.T, st *store.Store, stateDir string) *fixtureAuthority {
	t.Helper()
	ctx := t.Context()
	f := &fixtureAuthority{t: t, root: filepath.Join(stateDir, "automation")}
	for _, dir := range []string{f.root, filepath.Join(f.root, "evidence"), filepath.Join(f.root, "receipts")} {
		automationOK(t, os.Mkdir(dir, 0o700))
	}
	now := time.Now().UTC()
	recipe := automationID(t, "recipe")
	scope := domain.AutomationScope{Project: "project-landing", RepositoryID: 42, Role: domain.LandApprovedPRs}
	automationOK(t, st.Write(ctx, func(tx *store.WriteTx) error {
		for section, value := range map[domain.ProjectSettingsSection]any{
			domain.ProjectSectionRepository:     map[string]any{"repo": "owner/repo", "repository_id": 42, "base_ref": "main"},
			domain.ProjectSectionAllowedPaths:   []string{"src/**"},
			domain.ProjectSectionApprovedRecipe: recipe,
			domain.ProjectSectionRecipeBinding:  map[string]any{"repository": "owner/repo", "repository_id": 42, "commit_sha": strings.Repeat("c", 40), "recipe_digest": recipe},
		} {
			data, err := json.Marshal(value)
			if err != nil {
				return err
			}
			if _, err = tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{ProjectID: scope.Project, Section: section, Value: data, SetBy: "cli:operator"}, now); err != nil {
				return err
			}
		}
		return nil
	}))
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: "owner/repo", RepositoryID: 42, PRExecution: domain.PRExecutionAuditedSameRepo, CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions: domain.TokenPermissionsReadOnly, CommitPlan: domain.CommitPlanSingleCommit, MessageRuleset: domain.MessageRulesetGitHub1,
		WorkflowAuditDigest: "sha256:workflow-audit", Review: domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: automationID(t, "review")},
	})
	automationOK(t, err)
	automationOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if err := tx.RegisterProject(ctx, domain.Project{ID: scope.Project, Repo: "owner/repo", RepositoryID: 42}); err != nil {
			return err
		}
		return tx.RecordTrustProfile(ctx, profile, now)
	}))
	state, err := st.ServerState(ctx)
	automationOK(t, err)
	f.epoch = state.SyncEpoch
	f.administrator, f.administrating, err = ed25519.GenerateKey(rand.Reader)
	automationOK(t, err)
	f.machine, f.serving, err = ed25519.GenerateKey(rand.Reader)
	automationOK(t, err)
	build, err := daemoncompose.ExecutableBuild()
	automationOK(t, err)
	h := domain.AutomationHolder{Scope: scope, OwnerID: 7, Operator: "owner", Installation: "host", Generation: 1, AppID: 3, BotID: 4, AppInstallationID: 5}
	id := automationID(t, "policy")
	guidance := guidancetest.Policy(t, domain.AutomationSnapshot{Holder: h}, nil)
	guidance.Holder, guidance.Release = domain.AutomationHolder{}, ""
	f.enrollment = engine.AutomationEnrollment{Holder: h, Guidance: &guidance, Evaluator: id, Ceiling: id, Build: build, Bounds: domain.AutomationBounds{
		Mode: domain.ModeUnattended, Constructor: 1, Policy: id, Lineage: id, Capabilities: id, Profile: profile.ProfileDigest,
		Trust: automationID(t, store.LandingExclusions(profile, engine.AutomationControlPaths)),
	}}
	f.enrollment.Bounds.Capabilities, err = f.enrollment.CapabilityDigest()
	automationOK(t, err)
	f.decision = fixtureDecision{SharedAccounts: []int64{}, RepairSlots: []engine.AutomationRelease{}, Epoch: 1, Fence: 1, Exclusive: true, Admitted: true, InventoryComplete: true, Probe: publish.AutomationProbe{
		RepositoryID: 42, OwnerID: 7, AppID: 3, BotID: 4, InstallationID: 5, Permissions: map[string]string{"metadata": "read", "contents": "write"},
		Lease: true, Target: "main", TargetOnly: true, Strict: true, NoBypass: true, RaceAccepted: true,
	}}
	tip := strings.Repeat("a", 40)
	f.handover = engine.AutomationHandover{
		Previous: engine.AutomationAssignment{Landing: "standalone", Cleanup: "standalone"},
		Blob:     tip, RemoteBlob: tip, Cutoff: now.Add(-time.Hour).Truncate(time.Second), InventoryComplete: true, Excluded: true, CredentialsRetired: true, Drained: true, Reconciled: true, RetainedVerified: true, TransfersComplete: true,
		Installations: []engine.AutomationInstall{{Machine: "host", Lander: 1, Fixer: 1, Cleanup: 1, LockAbsent: true, Stopped: true, Pending: []int{}}},
		Confirmed:     []domain.Digest{}, PendingApprovals: []domain.Digest{}, HandBacks: []domain.Digest{}, UnfinishedCleanup: []domain.Digest{},
	}
	f.publish(1, 1)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", filepath.Join(f.root, "authority.sock"))
	automationOK(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			f.serve(conn)
		}
	}()
	return f
}

func (f *fixtureAuthority) sendUnknownMerge(st *store.Store) domain.AutomationReceipt {
	f.t.Helper()
	ctx, d := f.t.Context(), f.decision
	now := time.Now().UTC()
	head := strings.Repeat("b", 40)
	var receipt domain.AutomationReceipt
	automationOK(f.t, st.RefreshGuidance(ctx, d.Designation.Scope, guidancetest.Fetch("a", "fixture guidance"), store.GuidanceUpdate{}))
	automationOK(f.t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		control, err := tx.CurrentAutomationControl(ctx, d.Designation.Scope)
		if err != nil {
			return err
		}
		approval := domain.AutomationEvent{Scope: d.Designation.Scope, ID: "approval", PR: 11, Position: now.Unix(), At: now, Kind: domain.ApprovalObserved, Approval: &domain.AutomationLabelEvent{Head: head, ActorID: 12}}
		if err = tx.ObserveAutomation(ctx, approval, &domain.AutomationProgress{Scope: d.Designation.Scope, Revision: 1, Cutoff: f.handover.Cutoff.Unix(), Through: now.Unix()}); err != nil {
			return err
		}
		snapshot, err := tx.LastAutomationSnapshot(ctx, d.Designation.Scope)
		if err != nil {
			return err
		}
		pin := automationID(f.t, snapshot)
		occurrence, err := tx.BeginAutomation(ctx, domain.AutomationOccurrence{Event: approval, Snapshot: pin, Landing: &domain.LandingArtifact{HeadRef: "refs/heads/change", BaseRef: "refs/heads/main", Proof: pin, Permission: "write", DeclaredScope: []string{"src/**"}}})
		if err != nil {
			return err
		}
		effect := domain.AutomationEffect{Occurrence: occurrence, Action: domain.MergePR, Head: head, Merge: &domain.AutomationMerge{BaseRef: "refs/heads/main", Tip: strings.Repeat("a", 40)}}
		if err = tx.RecordAutomationEffect(ctx, effect); err != nil {
			return err
		}
		key, err := effect.Key()
		if err != nil {
			return err
		}
		intent, err := tx.StartAutomationAttempt(ctx, key, 1, domain.AutomationProof{
			ControlRevision: control.Revision, Designation: d.Designation, Consent: d.Designation, Machine: d.Designation, Bounds: f.enrollment.Bounds, AdmittedSnapshot: pin,
			InstalledBuild: f.enrollment.Build, AuthorizedEffect: automationID(f.t, effect), Grant: snapshot.Grants[0], Now: now, Epoch: d.Epoch, Fence: d.Fence, Supported: true,
		})
		if err != nil {
			return err
		}
		receipt = domain.AutomationReceipt{Attempt: automationID(f.t, intent), Payload: intent.Payload, Landing: &domain.LandingReceipt{ResultHead: head, Evidence: automationID(f.t, "the merge the owner inspected")}, Observed: now}
		data, err := json.Marshal(struct{ Intent domain.AutomationIntent }{intent})
		if err != nil {
			return err
		}
		_, _, err = tx.RecordInbox(ctx, "landing/v1/merge/"+string(receipt.Attempt), "landing-refresh", data)
		return err
	}))
	return receipt
}

func buildFreesided(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "freesided")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", path, ".").CombinedOutput(); err != nil { //nolint:gosec // G204: builds this package at a test temp path.
		t.Fatalf("build freesided: %v\n%s", err, out)
	}
	return path
}

func TestAutomationCommandsStopAndRecoverTheLandingRole(t *testing.T) {
	t.Parallel()
	binary := buildFreesided(t)
	p := newPausableProd(t)
	stateDir, err := os.MkdirTemp("", "land")
	automationOK(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	h, err := run(t.Context(), nil, config{
		Environment: environmentProd, DBPath: p.dbPath, StateDir: stateDir, ListenAddr: "127.0.0.1:0",
		StoredExecution: storedExecution(filepath.Dir(p.stateDir), p.stateDir, "127.0.0.1:0", nil),
		ProdAuthority:   true,
	})
	automationOK(t, err)
	defer closeDaemon(t, h)
	authority := newFixtureAuthority(t, h.Store, stateDir)
	command := func(operation string) (daemoncompose.AutomationStatus, error) {
		t.Helper()
		call := func(operation string, more ...string) (daemoncompose.AutomationStatus, error) {
			var v daemoncompose.AutomationStatus
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			args := append([]string{"automation", operation, "-db", p.dbPath, "-project", "project-landing", "-repository", "42", "-role", "land-approved-prs"}, more...)
			cmd := exec.CommandContext(ctx, binary, args...) //nolint:gosec // G204: runs the binary this test built with fixed arguments.
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if stdout.Len() > 0 {
				automationOK(t, json.Unmarshal(stdout.Bytes(), &v))
			}
			if err != nil {
				err = errors.New(strings.TrimSpace(stderr.String()))
			}
			return v, err
		}
		v, err := call("inspect")
		if operation == "inspect" || err != nil {
			return v, err
		}
		return call(operation, "-holder", string(v.Holder), "-next", string(automationID(t, authority.decision.Designation)),
			"-generation", strconv.FormatInt(v.Generation, 10), "-revision", strconv.FormatInt(v.Revision, 10))
	}
	must := func(operation string) daemoncompose.AutomationStatus {
		t.Helper()
		v, err := command(operation)
		if err != nil {
			t.Fatal(operation, err)
		}
		return v
	}
	refused := func(operation, why string) daemoncompose.AutomationStatus {
		t.Helper()
		v, err := command(operation)
		if err == nil || !strings.Contains(err.Error(), why) {
			t.Fatalf("%s = %v, want %q", operation, err, why)
		}
		return v
	}
	if v := must("inspect"); v.Enabled || v.Holder != "none" {
		t.Fatal("the landing role is on by default", v)
	}
	var merge []string
	for _, check := range must("preflight").Checks {
		if check.Operation == string(domain.MergePR) {
			merge = check.Denied
		}
	}
	if !strings.Contains(strings.Join(merge, "; "), "transport unavailable") {
		t.Fatal("preflight offered a merge without its client", merge)
	}
	if v := must("setup"); !v.Enabled || !v.Paused {
		t.Fatal("setup started the role", v)
	}
	if v := must("resume"); v.Paused {
		t.Fatal("resume", v)
	}
	receipt := authority.sendUnknownMerge(h.Store)
	if v := must("inspect"); v.Uncertain != 1 || !strings.Contains(strings.Join(v.Holds, " "), "PR #11: Merge attempt "+string(receipt.Attempt)) {
		t.Fatal("inspect hid the unknown merge", v)
	}
	must("pause")
	if v := refused("drain", "paused with unresolved attempts"); v.Uncertain != 1 || !v.Paused {
		t.Fatal("drain", v)
	}
	refused("resume", "denied")
	body, err := json.Marshal(receipt)
	automationOK(t, err)
	authority.put("receipts/"+contentaddr.Hex(string(receipt.Attempt)), struct {
		Receipt   domain.AutomationReceipt
		Signature []byte
	}{receipt, ed25519.Sign(authority.administrating, body)})
	if v := must("drain"); v.Uncertain != 0 || v.Unfinished != 0 || !v.Paused {
		t.Fatal("drain ignored signed evidence", v)
	}
	if v := must("resume"); v.Paused {
		t.Fatal("resume after the drain", v)
	}
	if v := must("revoke"); v.Enabled || !v.Revoked {
		t.Fatal("revoke", v)
	}
	refused("resume", "denied")
	authority.publish(2, 3)
	if v := must("transfer"); !v.Enabled || !v.Paused || v.Revoked || v.Generation != 2 {
		t.Fatal("transfer", v)
	}
	if v := must("resume"); v.Paused {
		t.Fatal("resume after the transfer", v)
	}
}
