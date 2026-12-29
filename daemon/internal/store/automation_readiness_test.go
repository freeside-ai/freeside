package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/landreadiness"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
)

func readinessFixture(t *testing.T, s *Store) (ReadinessRequest, domain.AutomationSnapshot) {
	t.Helper()
	ctx := t.Context()
	scope := domain.AutomationScope{Project: "landing", RepositoryID: 12, Role: domain.LandApprovedPRs}
	h := domain.AutomationHolder{Scope: scope, OwnerID: 1, Operator: "owner", Installation: "machine", Generation: 2, AppID: 3, BotID: 4, AppInstallationID: 5}
	d := automationID(t, "release")
	now := time.Now().UTC()
	grant := domain.AutomationGrant{
		Holder: h, Action: domain.UpdatePRRef, ValidFrom: now, ValidUntil: now.Add(time.Hour), Uses: 1, Concurrency: 1, Attempts: 1, Backoff: time.Minute,
		Bounds: domain.AutomationBounds{Mode: domain.ModeUnattended, Policy: d, Trust: d, Profile: d, Lineage: d, Capabilities: d, Constructor: 1},
	}
	id, err := grant.ID()
	automationOK(t, err)
	p := domain.AutomationSnapshot{Holder: h, Revision: 1, Build: automationID(t, "build"), Lineage: d, Capabilities: d, Grants: []domain.AutomationGrantID{id}, Evaluator: landreadiness.Evaluator(), Facts: landreadiness.Schema}
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		automationOK(t, tx.RegisterProject(ctx, domain.Project{ID: scope.Project, RepositoryID: 12, Repo: "owner/repo"}))
		automationOK(t, tx.SetAutomationControl(ctx, domain.AutomationControl{Designation: h, Consent: h, Revision: 1, Enabled: true}))
		automationOK(t, tx.RecordAutomationGrant(ctx, grant))
		return tx.AcceptAutomationSnapshot(ctx, p)
	}))
	return ReadinessRequest{
		Scope: scope, PR: 13, Tip: strings.Repeat("b", 40),
		Admission: ReadinessAdmission{Snapshot: automationID(t, p), InstalledBuild: p.Build, Decision: automationID(t, "admitted")},
		Facts:     landreadiness.Facts{Head: strings.Repeat("a", 40), CreatedAt: "2026-10-01T00:00:00Z", BaseBranch: "main", DefaultBranch: "main", ApprovalLabel: "private-label", HandBackLabel: "needs-rework", ApproverPermission: "write", Reviewer: "none"},
	}, p
}

func beginReadiness(t *testing.T, s *Store, r ReadinessRequest) domain.Digest {
	t.Helper()
	ctx := t.Context()
	var id domain.Digest
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		event := domain.AutomationEvent{Scope: r.Scope, PR: r.PR, ID: "event", Kind: domain.ApprovalObserved, Approval: &domain.AutomationLabelEvent{Head: r.Facts.Head, ActorID: 23}, At: time.Now().UTC(), Position: 1}
		progress := domain.AutomationProgress{Scope: r.Scope, Revision: 1}
		automationOK(t, tx.AdvanceAutomationProgress(ctx, progress))
		progress.Revision++
		progress.Through = 1
		automationOK(t, tx.ObserveAutomation(ctx, event, &progress))
		var err error
		id, err = tx.BeginAutomation(ctx, domain.AutomationOccurrence{Event: event, Snapshot: r.Admission.Snapshot, Landing: &domain.LandingArtifact{
			HeadRef: "refs/heads/topic", BaseRef: "refs/heads/main", Permission: "write", Proof: automationID(t, "proof"), DeclaredScope: []string{"daemon/"},
		}})
		return err
	}))
	return id
}

func forgedReady(landreadiness.Input, context.Context) (landreadiness.Advice, error) {
	return landreadiness.Advice{Decision: landreadiness.Ready}, nil
}

func TestReadinessBindsAdvice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	s := openTemplateStoreAt(t, filepath.Join(dir, "store.db"), Options{})
	r, p := readinessFixture(t, s)
	current := func(context.Context) (ReadinessRequest, error) { return r, nil }
	result, err := s.evaluateReadiness(ctx, current, forgedReady)
	automationOK(t, err)
	root, err := os.OpenRoot(filepath.Join(dir, "automation-readiness"))
	automationOK(t, err)
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(contentaddr.Hex(string(result.Evidence)))
	automationOK(t, err)
	if contentaddr.Sum(b) != string(result.Evidence) || strings.Contains(string(b), "private-label") || !strings.Contains(string(b), string(p.Evaluator)) {
		t.Fatal(string(b))
	}
	for _, change := range []func(*ReadinessRequest){
		func(v *ReadinessRequest) { v.PR++ }, func(v *ReadinessRequest) { v.Tip = strings.Repeat("c", 40) },
		func(v *ReadinessRequest) { v.Facts.Draft = true }, func(v *ReadinessRequest) { v.Admission.InstalledBuild = automationID(t, "wrong") },
	} {
		copy := r
		got, err := s.evaluateReadiness(ctx, func(context.Context) (ReadinessRequest, error) { return copy, nil }, func(i landreadiness.Input, c context.Context) (landreadiness.Advice, error) {
			change(&copy)
			return forgedReady(i, c)
		})
		if err == nil || got != (ReadinessResult{}) {
			t.Fatal("late result", got)
		}
	}
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		all, err := tx.AutomationOccurrences(ctx, r.Scope)
		if len(all) != 0 {
			t.Fatal("preselection created an occurrence")
		}
		return err
	}))
	r.Occurrence = beginReadiness(t, s, r)
	r.Facts.BaseBranch = "refs/heads/main"
	if _, err := s.evaluateReadiness(ctx, current, forgedReady); !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal("accepted ambiguous base", err)
	}
	r.Facts.BaseBranch = "main"
	var ready ReadinessResult
	for _, external := range []struct{ name, checkedHead, stackID string }{{"stale checks", r.Tip, ""}, {"native stack", r.Facts.Head, "stack"}} {
		t.Run(external.name, func(t *testing.T) {
			observations := 0
			got, err := s.evaluateReadiness(ctx, func(context.Context) (ReadinessRequest, error) {
				observations++
				return r, nil
			}, forgedReady)
			automationOK(t, err)
			if got.Advice.Decision != landreadiness.Ready || observations != 2 {
				t.Fatal("unexpected advice or reads", got, observations)
			}
			if ready.Evidence != "" && got != ready {
				t.Fatal("external eligibility changed v1 evidence")
			}
			ready = got
			hold := ""
			if external.checkedHead != r.Facts.Head {
				hold = "stale checks"
			} else if external.stackID != "" {
				hold = "native stack"
			}
			if hold != external.name {
				t.Fatal("missing independent hold", hold)
			}
			automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
				effects, err := tx.AutomationEffects(ctx, r.Occurrence)
				automationOK(t, err)
				usage, err := tx.AutomationUsage(ctx, p.Grants[0])
				automationOK(t, err)
				control, err := tx.AutomationControl(ctx, r.Scope)
				if len(effects) != 0 || usage != (AutomationUsage{}) || control.Revision != 1 {
					t.Fatal("advice changed authority or effects")
				}
				return err
			}))
		})
	}
	got, err := s.evaluateReadiness(ctx, current, func(i landreadiness.Input, c context.Context) (landreadiness.Advice, error) {
		return landreadiness.Advice{Decision: landreadiness.Ready}, errors.New("child diagnostics")
	})
	if err == nil || got.Advice != (landreadiness.Advice{}) {
		t.Fatal("failed child granted advice")
	}
	automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
		a, err := tx.AutomationAdvice(ctx, r.Occurrence)
		automationOK(t, err)
		if len(a) != 3 || a[0].Judgment != "ready" || a[1].Judgment != "ready" || a[0].CallID == a[1].CallID ||
			a[2].Judgment != "failed" || strings.Contains(a[2].Proposal, "diagnostics") {
			t.Fatal(a)
		}
		effects, err := tx.AutomationEffects(ctx, r.Occurrence)
		automationOK(t, err)
		usage, err := tx.AutomationUsage(ctx, p.Grants[0])
		if len(effects) != 0 || usage != (AutomationUsage{}) {
			t.Fatal("advice spent authority")
		}
		return err
	}))
}

func TestReadinessRejectsInvalidatedOccurrence(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"hand-back", "new approval", "withdrawal", "foreign push", "revoked occurrence", "revoked proof"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			s := openTemplateStore(t, Options{})
			r, _ := readinessFixture(t, s)
			r.Occurrence = beginReadiness(t, s, r)
			current := func(context.Context) (ReadinessRequest, error) { return r, nil }
			got, err := s.evaluateReadiness(ctx, current, func(i landreadiness.Input, c context.Context) (landreadiness.Advice, error) {
				automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
					switch change {
					case "revoked occurrence", "revoked proof":
						subject := r.Occurrence
						if change == "revoked proof" {
							subject = automationID(t, "proof")
						}
						return tx.RevokeAutomation(ctx, subject, automationID(t, "revoked"), time.Now().UTC())
					case "hand-back":
						d := automationID(t, "hand-back")
						return tx.AppendLandingTransition(ctx, domain.LandingTransition{
							Occurrence: r.Occurrence, Sequence: 1, ActorID: 23, Head: r.Facts.Head, Predecessor: r.Facts.Head, Tip: r.Tip,
							TreeChanges: d, Verification: d, Review: d, HandBack: &d,
						})
					}
					event, err := tx.AutomationEvent(ctx, r.Scope, "event")
					automationOK(t, err)
					event.ID = "later"
					event.Position++
					switch change {
					case "foreign push":
						event.Kind = domain.HeadChangeObserved
						event.Approval = nil
						event.Push = &domain.AutomationPush{Before: r.Facts.Head, After: r.Tip, ActorID: 42}
					case "withdrawal":
						event.Kind = domain.WithdrawalObserved
						event.Withdrawal, event.Approval = event.Approval, nil
					}
					return tx.ObserveAutomation(ctx, event, nil)
				}))
				return forgedReady(i, c)
			})
			want := ErrStaleWrite
			if strings.HasPrefix(change, "revoked") {
				want = domain.ErrAutomationDenied
			}
			if !errors.Is(err, want) || got != (ReadinessResult{}) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestReadinessRequiresConfirmedOwnPush(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"confirmed", "foreign actor", "unrelated receipt"} {
		t.Run(kind, func(t *testing.T) { checkOwnPush(t, kind) })
	}
}

func checkOwnPush(t *testing.T, kind string) {
	t.Helper()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	r, p := readinessFixture(t, s)
	r.Occurrence = beginReadiness(t, s, r)
	e := domain.AutomationEffect{
		Occurrence: r.Occurrence, Action: domain.UpdatePRRef, Head: r.Facts.Head,
		Update: &domain.AutomationRefUpdate{Ref: "refs/heads/topic", NewHead: strings.Repeat("c", 40)},
	}
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		automationOK(t, tx.RecordAutomationEffect(ctx, e))
		key, err := e.Key()
		automationOK(t, err)
		g, err := tx.AutomationGrant(ctx, p.Grants[0])
		automationOK(t, err)
		live := domain.AutomationProof{
			ControlRevision: 1, Designation: p.Holder, Consent: p.Holder, Machine: p.Holder, Bounds: g.Bounds,
			InstalledBuild: p.Build, AdmittedSnapshot: r.Admission.Snapshot, AuthorizedEffect: automationID(t, e), Grant: p.Grants[0],
			Now: time.Now().UTC(), Epoch: 1, Fence: 1, Supported: true,
		}
		intent, err := tx.StartAutomationAttempt(ctx, key, 0, live)
		automationOK(t, err)
		check := func(pushes []string) {
			t.Helper()
			_, input, err := tx.bindReadiness(ctx, r)
			automationOK(t, err)
			want, err := r.Facts.Encode(pushes)
			automationOK(t, err)
			if input.Digest() != want.Digest() {
				t.Fatal("wrong own pushes")
			}
		}
		check(nil)
		tr := domain.LandingTransition{
			Occurrence: r.Occurrence, Sequence: 1, Predecessor: e.Head, Head: e.Update.NewHead,
			ActorID: p.Holder.BotID, Tip: r.Tip, TreeChanges: p.Build, Verification: p.Build, Review: p.Build,
		}
		if kind == "foreign actor" {
			tr.ActorID = 42
		}
		push := domain.AutomationEvent{
			Scope: r.Scope, ID: "push", PR: r.PR, Position: 2, At: time.Now().UTC(), Kind: domain.HeadChangeObserved,
			Push: &domain.AutomationPush{Before: tr.Predecessor, After: tr.Head, ActorID: tr.ActorID},
		}
		evidence := automationID(t, push)
		if kind == "unrelated receipt" {
			evidence = automationID(t, "other push")
		}
		_, err = tx.ReconcileAutomation(ctx, domain.AutomationReceipt{
			Attempt: automationID(t, intent), Payload: live.AuthorizedEffect, Observed: time.Now().UTC(),
			Landing: &domain.LandingReceipt{ResultHead: e.Update.NewHead, Evidence: evidence},
		})
		automationOK(t, err)
		check(nil)
		automationOK(t, tx.AppendLandingTransition(ctx, tr))
		automationOK(t, tx.ObserveAutomation(ctx, push, &domain.AutomationProgress{Scope: r.Scope, Through: 2, Revision: 3}))
		r.Facts.Head = tr.Head
		if kind != "confirmed" {
			if _, _, err := tx.bindReadiness(ctx, r); !errors.Is(err, ErrStaleWrite) {
				t.Fatal("credited unconfirmed push", err)
			}
			return nil
		}
		check([]string{e.Update.NewHead})
		r.Occurrence = ""
		check(nil)
		return nil
	}))
}

func TestReadinessRecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	r, p := readinessFixture(t, s)
	current := func(context.Context) (ReadinessRequest, error) { return r, nil }
	old := r.Admission.Snapshot
	occurrence := beginReadiness(t, s, r)
	got, err := s.evaluateReadiness(ctx, current, func(i landreadiness.Input, c context.Context) (landreadiness.Advice, error) {
		automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
			return tx.RevokeAutomation(ctx, p.Build, old, time.Now().UTC())
		}))
		return forgedReady(i, c)
	})
	if !errors.Is(err, domain.ErrAutomationDenied) || got != (ReadinessResult{}) {
		t.Fatal(got, err)
	}
	p.Revision++
	p.Build = automationID(t, "recovery")
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error { return tx.AcceptAutomationSnapshot(ctx, p) }))
	if _, err := s.evaluateReadiness(ctx, current, forgedReady); err == nil {
		t.Fatal("recovered without admission")
	}
	r.Admission = ReadinessAdmission{Snapshot: automationID(t, p), InstalledBuild: p.Build, Decision: automationID(t, "recovery decision"), Replaces: old}
	_, err = s.evaluateReadiness(ctx, current, forgedReady)
	automationOK(t, err)
	r.Occurrence = occurrence
	if _, err := s.evaluateReadiness(ctx, current, forgedReady); err == nil {
		t.Fatal("rebound old occurrence")
	}
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		c, err := tx.AutomationControl(ctx, r.Scope)
		automationOK(t, err)
		c.Paused = true
		c.Revision++
		return tx.SetAutomationControl(ctx, c)
	}))
	r.Occurrence = ""
	if _, err := s.evaluateReadiness(ctx, current, forgedReady); err == nil {
		t.Fatal("recovery resumed role")
	}
}

func readinessFetch(t *testing.T, letter string) GuidanceFetch {
	return func(ctx context.Context, p sg.Policy, boundary, exact string) (sg.Candidate, error) {
		c, err := guidancetest.Fetch(letter, "")(ctx, p, boundary, exact)
		automationOK(t, err)
		c.Files = map[string][]byte{}
		root, err := os.OpenRoot("../landreadiness/testdata/release")
		automationOK(t, err)
		defer func() { _ = root.Close() }()
		read := func(name string) []byte {
			b, err := root.ReadFile(name)
			automationOK(t, err)
			return b
		}
		manifest := string(read(sg.Manifest))
		for line := range strings.SplitSeq(manifest, "\n") {
			row := strings.Split(line, "\t")
			switch row[0] {
			case "evaluator":
				c.Files[row[3]] = read(row[3])
			case "vector":
				c.Files[row[4]] = read(row[4])
				c.Files[row[6]] = read(row[6])
			case "guidance":
				data := []byte("Wording " + letter + "\n")
				c.Files[row[2]] = data
				manifest = strings.Replace(manifest, row[3], contentaddr.Sum(data), 1)
			case "view":
				c.Files["SKILL.md"] = append(c.Files["SKILL.md"], []byte("<!-- behavior-export:begin "+row[1]+" -->\n\nWording "+letter+"\n\n<!-- behavior-export:end "+row[1]+" -->\n")...)
			}
		}
		c.Files[sg.Manifest] = []byte(manifest)
		return c, nil
	}
}

func TestReadinessGuidance(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s := openTemplateStore(t, Options{})
		r, p := readinessFixture(t, s)
		policy := guidancetest.Policy(t, p, nil)
		policy.Integration = landreadiness.Integration
		policy.FreshSeconds = 600
		automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error { return tx.EnrollGuidance(ctx, policy) }))
		refresh := func(letter string) domain.Digest {
			automationOK(t, s.RefreshGuidance(ctx, r.Scope, readinessFetch(t, letter), GuidanceUpdate{}))
			var id domain.Digest
			automationOK(t, s.Read(ctx, func(tx *ReadTx) error {
				latest, err := tx.LastAutomationSnapshot(ctx, r.Scope)
				id = automationID(t, latest)
				return err
			}))
			return id
		}
		r.Admission.Snapshot = refresh("a")
		r.Occurrence = beginReadiness(t, s, r)
		current := func(context.Context) (ReadinessRequest, error) { return r, nil }
		one, err := s.evaluateReadiness(ctx, current, forgedReady)
		automationOK(t, err)
		time.Sleep(5 * time.Minute)
		next := refresh("b")
		two, err := s.evaluateReadiness(ctx, current, forgedReady)
		automationOK(t, err)
		if one != two || next == r.Admission.Snapshot {
			t.Fatal("lost retry pin")
		}
		time.Sleep(5 * time.Minute)
		if _, err := s.evaluateReadiness(ctx, current, forgedReady); err == nil {
			t.Fatal("expired retry")
		}
		r.Occurrence = ""
		r.Admission.Snapshot = next
		_, err = s.evaluateReadiness(ctx, current, forgedReady)
		automationOK(t, err)
	})
}
