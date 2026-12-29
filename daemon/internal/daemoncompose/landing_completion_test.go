package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func landingOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func landingDigest(t *testing.T, value any) domain.Digest {
	t.Helper()
	d, err := domain.AutomationDigest(value)
	landingOK(t, err)
	return d
}

type landingFixture struct {
	proof   domain.WorkUnitLandingProof
	merge   domain.LandingMerge
	receipt domain.AutomationReceipt
	scope   domain.AutomationScope
	ready   domain.ReadyItemPRBinding
	binding domain.WorkUnitPRBinding
	grant   domain.AutomationGrantID
}

func seedLanding(t *testing.T, st *store.Store, issue *int, variant string) landingFixture {
	t.Helper()
	const run domain.RunID = "run-cap"
	ctx := t.Context()
	now := activeResourceTestTime
	if variant == "decision" {
		now = time.Now().UTC()
	}
	criterion := domain.CompletionBoundPRMerged
	if issue != nil {
		criterion = domain.CompletionBoundIssueClosedByMergedPR
	}
	item := capturedRunAtHead(t, st, run, domain.ProductionReadyItemID(run), criterion, issue, reentryTestHead, "daemon/**")
	profile := activateExternalTestProfile(t, st, now)
	landingOK(t, st.Write(ctx, func(tx *store.WriteTx) error { return tx.RecordTaskStart(ctx, run, now) }))
	unobserved := strings.HasSuffix(variant, "person merge")
	var f landingFixture
	f.proof.Exclusions = store.LandingExclusions(profile, []string{"daemon/controls/**", "daemon/**/*.sh", `daemon/\[admin\]/**`})
	f.proof.UnitID = domain.WorkUnitIDForRun(run)
	f.scope = domain.AutomationScope{Project: item.ProjectID, RepositoryID: 424242, Role: domain.LandApprovedPRs}
	landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		f.binding, err = tx.GetWorkUnitPRBinding(ctx, f.proof.UnitID)
		if err != nil {
			return err
		}
		f.ready, err = tx.GetReadyItemPRBinding(ctx, item.ID)
		if err != nil {
			return err
		}
		policy, err := tx.GetResolvedPolicy(ctx, run)
		if err != nil {
			return err
		}
		landingOK(t, tx.RegisterProject(ctx, domain.Project{ID: item.ProjectID, RepositoryID: 424242, Repo: f.binding.Repo}))
		holder := domain.AutomationHolder{Scope: f.scope, OwnerID: 1, Operator: "owner", Installation: "machine", Generation: 1, AppID: 2, BotID: 3, AppInstallationID: 4}
		control := domain.AutomationControl{Designation: holder, Consent: holder, Revision: 1, Enabled: true}
		landingOK(t, tx.SetAutomationControl(ctx, control))
		d := landingDigest(t, "trusted")
		bounds := domain.AutomationBounds{
			Mode:   domain.ModeUnattended,
			Policy: policy.Digest, Trust: landingDigest(t, f.proof.Exclusions),
			Profile: profile.ProfileDigest, Constructor: 1,
			Lineage: d, Capabilities: d,
		}
		if variant == "policy" {
			bounds.Policy = d
		}
		snapshot := domain.AutomationSnapshot{Holder: holder, Revision: 1, Build: d, Lineage: d, Evaluator: d, Facts: d, Capabilities: d}
		grants := map[domain.AutomationAction]domain.AutomationGrantID{}
		actions := []domain.AutomationAction{domain.UpdatePRRef, domain.MergePR}
		if variant == "decision" {
			actions = append(actions, domain.ReportHandBack, domain.WithdrawApproval, domain.MarkRework)
		}
		for _, action := range actions {
			grant := domain.AutomationGrant{
				Holder: holder, Action: action,
				Bounds:    bounds,
				ValidFrom: now, ValidUntil: now.Add(time.Hour),
				Uses: 3, Cost: 10, Concurrency: 1, Attempts: 2, Backoff: time.Second,
			}
			landingOK(t, tx.RecordAutomationGrant(ctx, grant))
			id, err := grant.ID()
			landingOK(t, err)
			grants[action] = id
			snapshot.Grants = append(snapshot.Grants, id)
		}
		f.grant = grants[domain.UpdatePRRef]
		landingOK(t, tx.AcceptAutomationSnapshot(ctx, snapshot))
		progress := domain.AutomationProgress{Scope: f.scope, Revision: 1, Through: 1}
		approval := domain.AutomationEvent{
			Scope: f.scope, ID: "approval", PR: 450, Position: 1, At: now,
			Kind: domain.ApprovalObserved, Approval: &domain.AutomationLabelEvent{
				Head:    f.binding.HeadSHA,
				ActorID: 5,
			},
		}
		if variant == "self approval" {
			approval.Approval.ActorID = holder.BotID
		}
		landingOK(t, tx.ObserveAutomation(ctx, approval, &progress))
		artifact := domain.LandingArtifact{
			HeadRef: "refs/heads/" + publicationrecord.BranchName(f.ready.PublicationIdentity), Permission: "write",
			BaseRef:       "refs/heads/main",
			DeclaredScope: []string{"daemon/**"}, Binding: &f.binding,
		}
		f.proof.Proposed = []domain.LandingTreeChange{{
			Path: "daemon/main.go", After: domain.LandingTreeEntry{Mode: "100644", Object: reentryTestHead},
		}}
		if variant == "original controls" {
			f.proof.Proposed[0].Path = "daemon/AGENTS.md"
		}
		artifact.Proof, err = domain.LandingApprovalDigest(approval, f.ready, artifact, f.proof.Proposed)
		landingOK(t, err)
		pin := landingDigest(t, snapshot)
		f.proof.Occurrence, err = tx.BeginAutomation(ctx, domain.AutomationOccurrence{Event: approval, Landing: &artifact, Snapshot: pin})
		landingOK(t, err)
		start := func(effect domain.AutomationEffect) domain.AutomationReceipt {
			t.Helper()
			landingOK(t, tx.RecordAutomationEffect(ctx, effect))
			key, err := effect.Key()
			landingOK(t, err)
			live := domain.AutomationProof{
				ControlRevision: 1, Designation: holder, Consent: holder, Machine: holder,
				Bounds: bounds, AdmittedSnapshot: pin,
				InstalledBuild: d, AuthorizedEffect: landingDigest(t, effect),
				Grant: grants[effect.Action], Now: now,
				Epoch: 1, Fence: 1, Supported: true,
			}
			i, err := tx.StartAutomationAttempt(ctx, key, 1, live)
			landingOK(t, err)
			return domain.AutomationReceipt{Attempt: landingDigest(t, i), Payload: i.Payload, Observed: now}
		}
		head := f.binding.HeadSHA
		if variant == "decision" {
			l := landingRefresh{
				landingPass: &landingPass{pin: snapshot, chosen: &store.LandingProof{}},
				selected:    store.LandingSelection{Occurrence: f.proof.Occurrence, Head: head, Tip: servedTipB},
				evidence:    d,
			}
			landingOK(t, l.recordDecision(ctx, tx, ambiguousReplay, d))
			slot, _, err := tx.RepairSlot(ctx, f.scope.RepositoryID, 450)
			landingOK(t, err)
			swap := domain.LandingSwap{Decision: slot.Decision, Approval: approval.ID, Withdrawal: "withdraw", Rework: "rework", Writer: holder.BotID, Removed: now, Added: now}
			effects, err := tx.AutomationEffects(ctx, f.proof.Occurrence)
			landingOK(t, err)
			if len(effects) != 3 {
				t.Fatal(effects)
			}
			for _, effect := range effects {
				receipt := start(effect)
				receipt.Landing = &domain.LandingReceipt{ResultHead: head, Evidence: landingDigest(t, swap)}
				_, err = tx.ReconcileAutomation(ctx, receipt)
				landingOK(t, err)
			}
			landingOK(t, tx.ConfirmHandBack(ctx, swap))
			slot, _, err = tx.RepairSlot(ctx, f.scope.RepositoryID, 450)
			landingOK(t, err)
			decision, err := tx.InternalHandBack(ctx, slot.Confirmation, f.ready, head, true)
			landingOK(t, err)
			if decision.Reason != ambiguousReplay || !decision.RequiresDecision || decision.Head != head {
				t.Fatal(decision)
			}
			if _, _, err := tx.JudgmentOccurrence(ctx, f.proof.Occurrence, bounds.Policy); err == nil {
				t.Fatal("reused approval after hand-back")
			}
			return nil
		}
		var tip, tree string
		for index, next := range []string{strings.Repeat("c", 40), strings.Repeat("d", 40)} {
			tip = strings.Repeat([]string{"e", "f"}[index], 40)
			tree = strings.Repeat([]string{"1", "2"}[index], 40)
			update := domain.AutomationEffect{
				Occurrence: f.proof.Occurrence, Action: domain.UpdatePRRef, Head: head,
				Update: &domain.AutomationRefUpdate{
					Ref: artifact.HeadRef, NewHead: next,
				},
			}
			if variant == "payload" && index == 1 {
				update.Update.NewHead = strings.Repeat("9", 40)
			}
			receipt := start(update)
			progress.Through++
			progress.Revision++
			push := domain.AutomationEvent{
				Scope: f.scope, ID: fmt.Sprintf("push-%d", index), PR: 450, Position: progress.Through, At: now,
				Kind: domain.HeadChangeObserved,
				Push: &domain.AutomationPush{
					Before: head, After: next,
					ActorID: holder.BotID,
				},
			}
			if variant == "actor" {
				push.Push.ActorID++
			}
			if variant == "predecessor" && index == 1 {
				push.Push.Before = f.binding.HeadSHA
			}
			landingOK(t, tx.ObserveAutomation(ctx, push, &progress))
			evidence := landingDigest(t, push)
			if variant == "receipt" {
				evidence = d
			}
			receipt.Landing = &domain.LandingReceipt{ResultHead: update.Update.NewHead, Evidence: evidence}
			_, err = tx.ReconcileAutomation(ctx, receipt)
			landingOK(t, err)
			step := domain.LandingStep{
				Attempt: receipt.Attempt, Tree: tree, Tip: tip, Head: next,
				TipRecipe: landingDigest(t, "verify"),
				Changes: []domain.LandingTreeChange{{
					Path:  "daemon/main.go",
					After: domain.LandingTreeEntry{Mode: "100644", Object: next},
				}},
			}
			if variant == "scope" {
				step.Changes[0].Path = "app/main.go"
			}
			if variant == "controls" {
				step.Changes[0].Path = "daemon/AGENTS.md"
			}
			if variant == "project controls" {
				step.Changes[0].Path = "daemon/controls/grants"
			}
			if variant == "literal path" {
				step.Changes[0].Path = "daemon/linux/build:release.sh"
			}
			if variant == "alias" {
				step.Changes[0].Path = "daemon/nested/Agents.MD. "
			}
			if variant == "escaped glob" {
				step.Changes[0].Path = "daemon/[admin]/config"
			}
			landingOK(t, tx.RecordLandingStep(ctx, step))
			if variant == "changed delta" {
				step.Changes[0].Path = "daemon/other.go"
			}
			transition := domain.LandingTransition{
				Occurrence: f.proof.Occurrence, Sequence: int64(index + 1), Predecessor: head,
				ActorID: holder.BotID, Head: next, Tip: tip,
				TreeChanges: landingDigest(t, step),
			}
			landingChecks(t, tx, profile, bounds, &transition, variant)
			landingOK(t, tx.AppendLandingTransition(ctx, transition))
			f.proof.Transitions = append(f.proof.Transitions, landingDigest(t, transition))
			head = next
		}
		f.merge = domain.LandingMerge{
			Pull: domain.PullMergeFact{
				Repo: "owner/repo", RepositoryID: 424242, PRNumber: 450, State: domain.PullRequestClosed,
				Merged:         true,
				MergeCommitSHA: strings.Repeat("8", 40),
				BaseRef:        "main", HeadSHA: head, ObservedAt: now,
			},
			Parents: []string{tip, head}, Tree: tree, Through: progress.Through,
		}
		if variant == "parent" {
			f.merge.Parents[0] = strings.Repeat("5", 40)
		}
		if variant != "pull first" && variant != "daemon merge" && !unobserved {
			f.proof.Merge, err = tx.RecordLandingMerge(ctx, f.merge)
			landingOK(t, err)
		}
		if unobserved {
			step, err := tx.PreviousLandingStep(ctx, lastLandingTransition(t, tx, f.proof.Occurrence))
			landingOK(t, err)
			landingOK(t, keepLanding(ctx, tx, "push/"+string(step.Attempt), landingUpdate{Proposed: f.proof.Proposed, Exclusions: f.proof.Exclusions}))
			landingOK(t, tx.SaveLandingSelection(ctx, progress, store.LandingSelection{Occurrence: f.proof.Occurrence, PR: 450, Head: head, Tip: tip}))
			if variant == "unsure person merge" {
				start(domain.AutomationEffect{
					Occurrence: f.proof.Occurrence, Action: domain.UpdatePRRef, Head: head,
					Update: &domain.AutomationRefUpdate{Ref: artifact.HeadRef, NewHead: strings.Repeat("9", 40)},
				})
			}
			return nil
		}
		if variant == "owner merge" {
			return nil
		}
		f.receipt = start(domain.AutomationEffect{
			Occurrence: f.proof.Occurrence, Action: domain.MergePR, Head: head,
			Merge: &domain.AutomationMerge{
				BaseRef: artifact.BaseRef, Tip: tip,
			},
		})
		f.receipt.Landing = &domain.LandingReceipt{ResultHead: head, Evidence: f.proof.Merge}
		f.proof.MergeAttempt = f.receipt.Attempt
		return nil
	}))
	return f
}

func lastLandingTransition(t *testing.T, tx *store.InternalTx, occurrence domain.Digest) domain.LandingTransition {
	t.Helper()
	history, err := tx.LandingTransitions(t.Context(), occurrence)
	landingOK(t, err)
	return history[len(history)-1]
}

func confirmSeededMerge(t *testing.T, st *store.Store, f landingFixture, merger int64, now time.Time, history ...publish.AutomationChange) error {
	t.Helper()
	ctx := t.Context()
	snap := automationSnapshot{selection: store.LandingSelection{Occurrence: f.proof.Occurrence, PR: f.merge.Pull.PRNumber}}
	landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		if snap.control, err = tx.AutomationControl(ctx, f.scope); err != nil {
			return err
		}
		if snap.progress, err = tx.AutomationProgress(ctx, f.scope); err != nil {
			return err
		}
		snap.progress.Revision++
		snap.progress.Through = now.Unix()
		if err = tx.AdvanceAutomationProgress(ctx, snap.progress); err != nil || f.receipt.Attempt == "" {
			return err
		}
		tr := lastLandingTransition(t, tx, f.proof.Occurrence)
		key, err := domain.AutomationEffect{Occurrence: tr.Occurrence, Action: domain.MergePR, Head: tr.Head, Merge: &domain.AutomationMerge{BaseRef: "refs/heads/main", Tip: tr.Tip}}.Key()
		if err != nil {
			return err
		}
		attempts, err := tx.AutomationAttempts(ctx, key)
		if err != nil {
			return err
		}
		candidate := landingCandidate{Selection: store.LandingSelection{Head: tr.Head, Tip: tr.Tip}, Tree: f.merge.Tree}
		if err = keepLanding(ctx, tx, "merge/"+string(f.receipt.Attempt), landingMerge{Candidate: candidate, Intent: attempts[0].Intent}); err != nil {
			return err
		}
		return recordLandingCredit(ctx, tx, domain.WorkUnitLandingProof{UnitID: f.proof.UnitID, Occurrence: tr.Occurrence, Proposed: f.proof.Proposed, Exclusions: f.proof.Exclusions, MergeAttempt: f.receipt.Attempt})
	}))
	forge := newMergeForge(t, f.merge.Pull.Repo, f.merge.Pull.RepositoryID, 1)
	forge.pulls[f.merge.Pull.PRNumber] = &forgePull{title: "Landed", tree: f.merge.Tree, parents: f.merge.Parents, mergedBy: merger, AutomationPull: publish.AutomationPull{
		Number: f.merge.Pull.PRNumber, HeadSHA: f.merge.Pull.HeadSHA, HeadRef: "refs/heads/" + publicationrecord.BranchName(f.ready.PublicationIdentity), BaseRef: "refs/heads/main",
		UpdatedAt: now, MergedAt: &now, MergeCommit: f.merge.Pull.MergeCommitSHA, History: history,
	}}
	a := &AutomationController{st: st, now: func() time.Time { return now }}
	forge.bind(t, a)
	r := ActiveResourceReconciler{Store: st, Now: a.now, automation: a}
	w := publish.AutomationWatch{Repo: f.merge.Pull.Repo, OwnerID: 1, Scope: f.scope}
	pulls := []publish.AutomationPull{{Number: f.merge.Pull.PRNumber, UpdatedAt: now}}
	hold, err := r.confirmMerges(ctx, w, snap, pulls)
	if err != nil || hold != "" {
		t.Fatal(hold, err)
	}
	denied, err := r.closeLanding(ctx, w, snap, pulls)
	landingOK(t, err)
	return denied
}

func TestLandingCloseReleasesAnUnprovableCredit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := landingStore(t, filepath.Join(t.TempDir(), "store.db"))
	f := seedLanding(t, st, nil, "person merge")
	now := activeResourceTestTime.Add(time.Minute)
	deleted := publish.AutomationChange{ID: "deleted", At: now, Kind: domain.ApprovalObserved}
	if denied := confirmSeededMerge(t, st, f, 5, now, deleted); !errors.Is(denied, publish.ErrAutomationActorMissing) {
		t.Fatal(denied)
	}
	landingOK(t, st.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.LandingMerge(ctx, f.merge.Pull.RepositoryID, f.merge.Pull.PRNumber); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("credited a merge without its approval history", err)
		}
		settled, err := tx.LandingSettled(ctx, f.proof.Occurrence, f.merge.Pull.RepositoryID, f.merge.Pull.PRNumber)
		if !settled {
			t.Fatal("the closed pull request still holds the slot")
		}
		return err
	}))
}

func landingChecks(
	t *testing.T, tx *store.InternalTx, profile domain.AutomationTrustProfile,
	bounds domain.AutomationBounds, tr *domain.LandingTransition, variant string,
) {
	t.Helper()
	ctx := t.Context()
	base := domain.BaseRevision{Repo: profile.Repo, RepositoryID: profile.RepositoryID, BaseRef: "main", BaseSHA: tr.Tip}
	if variant == "owner merge" || variant == "" {
		landingOK(t, recordLandingChecks(ctx, tx, profile, bounds, base, landingDigest(t, "verify"), tr))
		return
	}
	policy, err := tr.CheckPolicy(bounds)
	landingOK(t, err)
	generation := domain.CurrentVerificationFloorRegistryGeneration
	set, err := domain.ProductionRequirementSetDigest(generation)
	landingOK(t, err)
	for _, def := range domain.ProductionRequirementDefinitions() {
		resolution, err := domain.NewRequirementResolution(domain.RequirementResolutionInput{
			RequirementKey: def.Key, CheckClass: def.Class,
			Kind: def.Kind, Applicable: true,
			BaseDependent: true, RequirementSetDigest: set,
			FloorRegistryGeneration: generation,
			ResolvedPolicyDigest:    policy,
		})
		landingOK(t, err)
		landingOK(t, tx.RecordRequirementResolution(ctx, resolution))
		recipe := landingDigest(t, "verify")
		if variant == "retained recipe" {
			recipe = landingDigest(t, "previous")
		}
		target := &tr.Verification
		if def.Class == domain.CheckClassIndependentReview {
			target = &tr.Review
			recipe, err = domain.LandingReviewRecipe(profile, tr.Tip)
			landingOK(t, err)
			if variant == "review" {
				recipe = landingDigest(t, "other reviewer")
			}
			tx.AuthorizeIndependentReviewRecipe(recipe)
		}
		checked := base
		if variant == "tip" && def.Class == domain.CheckClassCleanVerification {
			checked.BaseSHA = reentryTestHead
		}
		proof, err := domain.NewCheckProof(resolution, tr.Head, &checked, recipe)
		landingOK(t, err)
		landingOK(t, tx.RecordCheckProof(ctx, proof))
		*target = proof.Digest
	}
}

func landingStore(t *testing.T, path string) *store.Store {
	t.Helper()
	return storetest.Open(t, path, store.Options{
		ApprovedRecipes: map[domain.Digest]bool{landingDigest(t, "verify"): true, landingDigest(t, "previous"): true},
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport)},
	})
}

func TestLandingRejectsDisconnectedEvidence(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{
		"actor", "self approval", "predecessor", "receipt", "policy", "payload", "review", "tip", "retained recipe", "parent",
		"scope", "controls", "original controls", "changed proposal", "project controls", "literal path", "alias", "escaped glob",
		"attempt", "episode", "missing step", "changed delta", "omitted merge",
	} {
		t.Run(variant, func(t *testing.T) {
			st := landingStore(t, filepath.Join(t.TempDir(), "store.db"))
			f := seedLanding(t, st, nil, variant)
			p := f.proof
			switch variant {
			case "attempt":
				p.MergeAttempt = p.Transitions[1]
			case "episode":
				p.Occurrence = p.Merge
			case "changed proposal":
				p.Proposed[0].Path = "daemon/another.go"
			case "missing step":
				p.Transitions = p.Transitions[1:]
			case "omitted merge":
				p.MergeAttempt = ""
			}
			err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error { return tx.RecordWorkUnitLandingProof(t.Context(), p) })
			if !errors.Is(err, domain.ErrAutomationDenied) && !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("accepted or unexpected error: %v", err)
			}
		})
	}
}

func TestLandingInternalDecision(t *testing.T) {
	t.Parallel()
	seedLanding(t, landingStore(t, filepath.Join(t.TempDir(), "decision.db")), nil, "decision")
}

func TestLandingCompletion(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{
		"receipt first", "proof during read", "restart pending", "pull first", "absence", "wrong merge", "late issue",
		"hand-back", "withdrawal", "extra push", "new approval", "owner merge", "mixed rebase", "unrelated rebase", "gap", "transfer", "rename", "daemon merge", "person merge", "paused person merge", "gapped person merge", "unsure person merge",
	} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "store.db")
			st := landingStore(t, path)
			var issue *int
			if scenario == "late issue" {
				issue = new(17)
			}
			f := seedLanding(t, st, issue, scenario)
			record := func() {
				t.Helper()
				landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error { return tx.RecordWorkUnitLandingProof(ctx, f.proof) }))
			}
			settle := func() {
				t.Helper()
				landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error { _, err := tx.ReconcileAutomation(ctx, f.receipt); return err }))
			}
			pull := exactPull("closed", true)
			pull.HeadSHA, pull.MergeCommitSHA = f.merge.Pull.HeadSHA, f.merge.Pull.MergeCommitSHA
			if scenario == "wrong merge" {
				pull.MergeCommitSHA = strings.Repeat("9", 40)
			}
			now := activeResourceTestTime.Add(time.Minute)
			during := scenario == "proof during read"
			live := scenario == "daemon merge" || strings.HasSuffix(scenario, "person merge")
			if !during && !live {
				record()
			}
			if scenario == "mixed rebase" || scenario == "unrelated rebase" {
				putReentryCleanReview(t, st, f.ready.RunID, f.binding.HeadSHA)
				head := strings.Repeat("c", 40)
				if scenario == "unrelated rebase" {
					head = strings.Repeat("9", 40)
				}
				recordRebaseProof(t, st, f.proof.UnitID, f.binding.HeadSHA, head, true)
				landingOK(t, st.Read(ctx, func(tx *store.ReadTx) error {
					b, err := tx.EffectiveWorkUnitPRBinding(ctx, f.proof.UnitID)
					if err == nil && b.HeadSHA != head {
						t.Fatal("reentry did not advance the effective binding")
					}
					return err
				}))
			}
			closedBy := "other"
			reconcile := func() {
				t.Helper()
				r := ActiveResourceReconciler{
					Store: st, Now: func() time.Time { return now },
					Pull: func(context.Context, string, int) (publish.PullObservation, error) {
						if during {
							during = false
							record()
						}
						return pull, nil
					},
					issue: func(context.Context, string, int) (publish.IssueObservation, error) {
						return publish.IssueObservation{Number: 17, State: "closed", ClosedByCommitSHA: closedBy}, nil
					},
					evictConcluded: func(domain.ReadyItemPRBinding, *int) {},
				}
				failures, err := reconcileActiveResource(&r, ctx)
				if err != nil || len(failures) > 0 {
					t.Fatalf("reconcile: %v, %v", failures, err)
				}
				now = now.Add(time.Minute)
			}
			task := func() domain.Task {
				t.Helper()
				var got domain.Task
				landingOK(t, st.Read(ctx, func(tx *store.ReadTx) error {
					run, err := tx.GetRun(ctx, f.ready.RunID)
					if err != nil {
						return err
					}
					got, err = tx.GetTask(ctx, run.TaskID)
					return err
				}))
				return got
			}
			if scenario == "pull first" {
				landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					return tx.AdvanceAutomationProgress(ctx, domain.AutomationProgress{
						Scope: f.scope, Revision: 4, Through: 5, Gaps: []domain.AutomationGap{{First: 4, Last: 4}},
					})
				}))
			}
			if scenario == "restart pending" || scenario == "absence" || scenario == "pull first" {
				reconcile()
				landingOK(t, st.Close())
				st = landingStore(t, path)
				reconcile()
				if task().Cancellation != nil || !domain.TaskWIP(task()) {
					t.Fatal("pending merge lost WIP")
				}
				if scenario == "absence" {
					f.receipt.Landing = nil
					f.receipt.Absence = &f.proof.Merge
				}
				if scenario != "absence" {
					landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
						again := f.merge
						again.Pull.ObservedAt = now
						id, err := tx.RecordLandingMerge(ctx, again)
						if err != nil {
							return err
						}
						if scenario == "restart pending" && id != f.proof.Merge {
							t.Fatal("repeated observation changed the merge identity")
						}
						f.receipt.Landing.Evidence = id
						again.Tree = strings.Repeat("9", 40)
						if _, err := tx.RecordLandingMerge(ctx, again); !errors.Is(err, store.ErrImmutableConflict) {
							t.Fatalf("conflicting merge tree: %v", err)
						}
						return nil
					}))
				}
			}
			if scenario == "transfer" {
				landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					c, err := tx.AutomationControl(ctx, f.scope)
					if err != nil {
						return err
					}
					c.Paused = true
					c.Revision++
					landingOK(t, tx.SetAutomationControl(ctx, c))
					landingOK(t, tx.RegisterProject(ctx, domain.Project{ID: "other", Repo: f.binding.Repo, RepositoryID: f.binding.RepositoryID}))
					c.Paused, c.Revision = false, 1
					c.Designation.Scope.Project = "other"
					c.Designation.Generation++
					c.Consent = c.Designation
					c.Transfer = &domain.AutomationTransfer{Cutoff: now, Exclusion: f.proof.Merge, Outstanding: []domain.Digest{f.proof.Occurrence}}
					return tx.SetAutomationControl(ctx, c)
				}))
			}
			switch scenario {
			case "owner merge":
			case "daemon merge":
				landingOK(t, confirmSeededMerge(t, st, f, 3, now))
			case "person merge":
				reconcile()
				if task().Cancellation != nil || !domain.TaskWIP(task()) {
					t.Fatal("the project pass tore down a merge still awaiting credit")
				}
				landingOK(t, confirmSeededMerge(t, st, f, 5, now))
			case "paused person merge":
				landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					control, err := tx.AutomationControl(ctx, f.scope)
					control.Paused, control.Revision = true, control.Revision+1
					return errors.Join(err, tx.SetAutomationControl(ctx, control))
				}))
			case "gapped person merge":
				landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					progress, err := tx.AutomationProgress(ctx, f.scope)
					progress.Revision++
					progress.Through++
					progress.Gaps = []domain.AutomationGap{{First: progress.Through, Last: progress.Through}}
					return errors.Join(err, tx.AdvanceAutomationProgress(ctx, progress))
				}))
			case "unsure person merge":
			default:
				settle()
			}
			switch scenario {
			case "rename":
				landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					return tx.RegisterProject(ctx, domain.Project{ID: f.scope.Project, Repo: "owner/renamed", RepositoryID: f.binding.RepositoryID})
				}))
			case "gap":
				landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					return tx.AdvanceAutomationProgress(ctx, domain.AutomationProgress{
						Scope: f.scope, Revision: 4, Through: 3, Gaps: []domain.AutomationGap{{First: 2, Last: 2}},
					})
				}))
			case "hand-back", "withdrawal", "new approval", "extra push":
				landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					if scenario == "hand-back" {
						history, err := tx.LandingTransitions(ctx, f.proof.Occurrence)
						if err != nil {
							return err
						}
						tr := history[len(history)-1]
						tr.Sequence++
						tr.Predecessor, tr.HandBack = tr.Head, &f.proof.Merge
						if err := tx.AppendLandingTransition(ctx, tr); err != nil {
							return err
						}
						tr.Sequence++
						tr.HandBack, tr.Rework = nil, true
						return tx.AppendLandingTransition(ctx, tr)
					}
					event := domain.AutomationEvent{Scope: f.scope, PR: 450, Position: 4, At: now, ID: "superseded"}
					label := &domain.AutomationLabelEvent{ActorID: 5, Head: pull.HeadSHA}
					switch scenario {
					case "withdrawal":
						event.Kind, event.Withdrawal = domain.WithdrawalObserved, label
					case "new approval":
						event.Kind, event.Approval = domain.ApprovalObserved, label
					case "extra push":
						event.Kind, event.Push = domain.HeadChangeObserved, &domain.AutomationPush{ActorID: 9, Before: pull.HeadSHA, After: reentryTestHead}
					}
					return tx.ObserveAutomation(ctx, event, &domain.AutomationProgress{Scope: f.scope, Revision: 4, Through: 4})
				}))
			}
			reconcile()
			reconcile()
			switch scenario {
			case "wrong merge", "absence", "hand-back", "withdrawal", "extra push", "new approval", "unrelated rebase", "gap", "transfer", "rename", "paused person merge", "gapped person merge", "unsure person merge":
				if task().Cancellation == nil || !domain.TaskWIP(task()) {
					t.Fatal("uncredited close did not fence teardown")
				}
				if _, _, c := readCaptureState(t, st); c != nil {
					t.Fatal("unproven merge earned completion")
				}
				if err := st.Read(ctx, func(tx *store.ReadTx) error {
					_, err := tx.GetAttentionItem(ctx, completionForeclosureItemID(f.proof.UnitID))
					return err
				}); err != nil {
					t.Fatal(err)
				}
				c := task().Cancellation
				landingOK(t, st.Write(ctx, func(tx *store.WriteTx) error {
					_, err := tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
						ID: "ack", RequestID: c.RequestID, TargetDigest: c.TargetDigest, State: domain.TaskCancellationConfirmed,
						EvidenceDigest: landingDigest(t, "stopped"), RecordedAt: now,
					})
					return err
				}))
				if domain.TaskWIP(task()) {
					t.Fatal("confirmed teardown held WIP")
				}
				return
			case "late issue":
				if _, _, c := readCaptureState(t, st); c != nil {
					t.Fatal("wrong issue closer earned completion")
				}
				if task().Cancellation == nil || !domain.TaskWIP(task()) {
					t.Fatal("uncredited close skipped teardown fence")
				}
				closedBy = pull.MergeCommitSHA
				reconcile()
				if !domain.TaskWIP(task()) {
					t.Fatal("credit released WIP before teardown")
				}
			default:
				if task().Cancellation != nil || domain.TaskWIP(task()) {
					t.Fatal("proven merge did not complete normally")
				}
			}
			if scenario == "receipt first" {
				landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					control, err := tx.AutomationControl(ctx, f.scope)
					if err != nil {
						return err
					}
					for _, paused := range []bool{true, false} {
						control.Revision++
						control.Paused = paused
						landingOK(t, tx.SetAutomationControl(ctx, control))
					}
					return tx.AdvanceAutomationProgress(ctx, domain.AutomationProgress{
						Scope: f.scope, Revision: 4, Through: 5, Gaps: []domain.AutomationGap{{First: 4, Last: 4}},
					})
				}))
			}
			landingOK(t, st.Close())
			st = landingStore(t, path)
			reconcile()
			landingOK(t, reconcileWorkUnitCompletionMilestones(ctx, st, slog.New(slog.NewTextHandler(io.Discard, nil))))
			if got := workUnitCompletedMilestones(t, st, f.ready.RunID); len(got) != 1 {
				t.Fatalf("milestones: %v", got)
			}
			landingOK(t, st.Read(ctx, func(tx *store.ReadTx) error {
				ready, err := tx.GetReadyItemPRBinding(ctx, f.ready.ItemID)
				if err != nil {
					return err
				}
				binding, err := tx.GetWorkUnitPRBinding(ctx, f.proof.UnitID)
				if err != nil {
					return err
				}
				if ready != f.ready || binding != f.binding {
					t.Fatal("rewrote publication")
				}
				c, err := tx.GetWorkUnitCompletion(ctx, f.proof.UnitID)
				if err != nil {
					return err
				}
				if c.MergeCommitSHA != pull.MergeCommitSHA {
					t.Fatal("wrong merge")
				}
				return nil
			}))
			landingOK(t, st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				return tx.RevokeAutomation(ctx, domain.Digest(f.grant), landingDigest(t, f.merge), now)
			}))
			landingOK(t, st.Read(ctx, func(tx *store.ReadTx) error {
				if _, err := tx.GetWorkUnitCompletion(ctx, f.proof.UnitID); !errors.Is(err, store.ErrCompletionUnsupported) {
					t.Fatalf("revocation: %v", err)
				}
				supported, unsupported, err := tx.ListWorkUnitCompletions(ctx)
				if len(supported) != 0 || len(unsupported) != 1 {
					t.Fatal("revoked grant still counted")
				}
				return err
			}))
		})
	}
}
