package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type policyFilingFixture struct {
	ledgerFixture
	proposal domain.EffectProposal
	instance domain.ProposalInstance
}

func seedPolicyFiling(t *testing.T, ctx context.Context, gate *string) policyFilingFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	st := storetest.Open(t, path, store.Options{})
	var extra map[string]string
	if gate != nil {
		extra = map[string]string{string(domain.WorkflowGateFollowUpFiling): *gate}
	}
	fx := seedFilingWith(t, ctx, st, "project-policy-filing", "owner/repo", 123, extra)
	proposal := fx.proposal(t, fx.input(fx.deferredSource()))
	instance, err := allocateFiling(ctx, st, proposal, "event-policy-filing")
	if err != nil {
		t.Fatal(err)
	}
	return policyFilingFixture{
		ledgerFixture: ledgerFixture{path: path, st: st, fx: fx},
		proposal:      proposal, instance: instance,
	}
}

func recordPolicyFiling(ctx context.Context, st *store.Store, id domain.ProposalInstanceID) error {
	return st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordPolicyFollowUpFilingApproval(ctx, id, ledgerAt)
	})
}

func readApprovedFiling(ctx context.Context, st *store.Store, id domain.ProposalInstanceID) (store.ApprovedFollowUpFiling, error) {
	return readLedger(ctx, st, func(tx *store.ReadTx) (store.ApprovedFollowUpFiling, error) {
		return tx.ApprovedFollowUpFiling(ctx, id)
	})
}

// TestPolicyFollowUpFilingApprovalAuthorizesFiling: with the gate off, a
// pending filing is listed, a policy approval authorizes it and moves it to
// the policy-approved listing, a repeat writes nothing, and FiledFollowUpIssue
// stays readable after Workflow layers turn the gate on because the reader
// uses only write-once rows.
func TestPolicyFollowUpFilingApprovalAuthorizesFiling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedPolicyFiling(t, ctx, nil)

	if _, err := readApprovedFiling(ctx, f.st, f.instance.ID); !errors.Is(err, domain.ErrFollowUpFilingNotApproved) {
		t.Fatalf("read before approval = %v, want ErrFollowUpFilingNotApproved", err)
	}
	pending, err := readLedger(ctx, f.st, func(tx *store.ReadTx) ([]store.PendingFollowUpFiling, error) {
		return tx.ListPendingFollowUpFilings(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].InstanceID != f.instance.ID || pending[0].RepositoryID != 123 || pending[0].Repo != "owner/repo" || pending[0].Err != nil {
		t.Fatalf("pending filings = %+v, want [%s]", pending, f.instance.ID)
	}

	for range 2 {
		if err := recordPolicyFiling(ctx, f.st, f.instance.ID); err != nil {
			t.Fatalf("record policy approval: %v", err)
		}
	}
	approved, err := readApprovedFiling(ctx, f.st, f.instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !approved.ByPolicy || approved.RepositoryID != 123 || approved.Origin.RunID != f.fx.runID || approved.Origin.ProjectID != f.fx.projectID {
		t.Fatalf("approved filing = %+v", approved)
	}

	pending, err = readLedger(ctx, f.st, func(tx *store.ReadTx) ([]store.PendingFollowUpFiling, error) {
		return tx.ListPendingFollowUpFilings(ctx)
	})
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after policy approval = %+v, %v; want empty", pending, err)
	}
	listed, err := readLedger(ctx, f.st, func(tx *store.ReadTx) ([]store.PolicyApprovedFollowUpFiling, error) {
		return tx.ListPolicyApprovedFollowUpFilings(ctx)
	})
	if err != nil || len(listed) != 1 || listed[0].InstanceID != f.instance.ID || listed[0].RepositoryID != 123 || listed[0].Err != nil {
		t.Fatalf("policy-approved filings = %+v, %v", listed, err)
	}

	mustLedger(t, ctx, f.st, f.instance.ID, ledgerOpen, ledgerSet(), ledgerAttempt, ledgerSuccess(77))
	if err := f.st.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.AppendWorkflowPolicyRevision(ctx, domain.WorkflowPolicyInput{
			Scope: domain.WorkflowPolicyScopeGeneral, Key: domain.WorkflowGateFollowUpFiling,
			Value: new("true"), SetBy: "device:device-1",
		}, ledgerAt.Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	intent, err := ledgerIntent(ctx, f.st, f.instance.ID)
	if err != nil {
		t.Fatalf("ledgered filing after the gate turned on: %v", err)
	}
	if intent.Terminal == nil || intent.Terminal.Outcome != domain.FollowUpFilingLedgered {
		t.Fatalf("intent = %+v, want ledgered", intent)
	}
	filed, err := ledgerFiledIssue(ctx, f.st, 123, 77)
	if err != nil || filed == nil || filed.Origin.RunID != f.fx.runID {
		t.Fatalf("FiledFollowUpIssue = %+v, %v; want origin run %q", filed, err, f.fx.runID)
	}
}

// TestPolicyFollowUpFilingApprovalFollowsTheRunGate: an explicit false is off;
// true and an unparsed value keep a person on the path, exclude the instance
// from ListPendingFollowUpFilings, and refuse RecordPolicyFollowUpFilingApproval.
func TestPolicyFollowUpFilingApprovalFollowsTheRunGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		gate    string
		refused bool
	}{
		{"false", false},
		{"true", true},
		{"sometimes", true},
	} {
		t.Run(tc.gate, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := seedPolicyFiling(t, ctx, new(tc.gate))
			pending, err := readLedger(ctx, f.st, func(tx *store.ReadTx) ([]store.PendingFollowUpFiling, error) {
				return tx.ListPendingFollowUpFilings(ctx)
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.refused && len(pending) != 0 {
				t.Fatalf("gate-on filing listed as pending: %+v", pending)
			}
			err = recordPolicyFiling(ctx, f.st, f.instance.ID)
			if !tc.refused {
				if err != nil {
					t.Fatalf("record with the gate off: %v", err)
				}
				return
			}
			if !errors.Is(err, store.ErrFollowUpFilingGateOn) {
				t.Fatalf("record with gate %q = %v, want ErrFollowUpFilingGateOn", tc.gate, err)
			}
			if _, err := readApprovedFiling(ctx, f.st, f.instance.ID); !errors.Is(err, domain.ErrFollowUpFilingNotApproved) {
				t.Fatalf("read after a refused approval = %v, want ErrFollowUpFilingNotApproved", err)
			}
		})
	}
}

// TestPolicyFollowUpFilingApprovalRefusesNonFiling: a comment proposal cannot
// take a filing policy approval.
func TestPolicyFollowUpFilingApprovalRefusesNonFiling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedPolicyComment(t, ctx, nil)
	if err := recordPolicyFiling(ctx, f.st, f.instance.ID); !errors.Is(err, domain.ErrEffectProposalInconsistent) {
		t.Fatalf("filing policy approval on a comment = %v, want ErrEffectProposalInconsistent", err)
	}
}

// TestPolicyFollowUpFilingApprovalSecondActor: a filing carries a human card
// and decision or a policy approval, never both. A card (decided or open)
// refuses the policy approval; a policy approval refuses binding a card and
// refuses any human decision (approve or decline) even if a card row existed.
func TestPolicyFollowUpFilingApprovalSecondActor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedPolicyFiling(t, ctx, nil)

	decided, approve := openFilingCard(t, ctx, f.st, f.fx, f.proposal, "event-decided", domain.ActionApprove)
	if err := decideFiling(ctx, f.st, decided, approve); err != nil {
		t.Fatal(err)
	}
	undecided, _ := openFilingCard(t, ctx, f.st, f.fx, f.proposal, "event-undecided", domain.ActionApprove)
	for _, instance := range []domain.ProposalInstance{decided, undecided} {
		if err := recordPolicyFiling(ctx, f.st, instance.ID); !errors.Is(err, store.ErrFollowUpFilingApprovalActorConflict) {
			t.Fatalf("policy approval of %q beside a card = %v, want ErrFollowUpFilingApprovalActorConflict", instance.ID, err)
		}
	}

	if err := recordPolicyFiling(ctx, f.st, f.instance.ID); err != nil {
		t.Fatal(err)
	}
	// Binding a card to a policy-approved filing is refused.
	if err := f.st.Write(ctx, func(tx *store.WriteTx) error {
		_, err := filingItem(ctx, tx, f.fx, f.instance, domain.ActionApprove, nil)
		return err
	}); !errors.Is(err, store.ErrFollowUpFilingApprovalActorConflict) {
		t.Fatalf("binding a card to a policy-approved filing = %v, want ErrFollowUpFilingApprovalActorConflict", err)
	}

	// Even if a card binding row exists alongside a policy approval (forged
	// state), RecordProposalDecision refuses both approve and decline.
	for _, action := range []domain.Action{domain.ActionApprove, domain.ActionDecline} {
		cardInstance, command := openFilingCard(t, ctx, f.st, f.fx, f.proposal, "event-forged-"+string(action), action)
		f.raw(t, func(raw *sql.DB) {
			if _, err := raw.Exec(`INSERT INTO follow_up_filing_policy_approvals
				(instance_id, proposal_digest, policy_digest, approved_at) VALUES (?, ?, ?, ?)`,
				string(cardInstance.ID), string(cardInstance.Proposal.Digest), string(f.fx.policy.Digest), "2026-11-28T00:00:00Z"); err != nil {
				t.Fatalf("insert policy row: %v", err)
			}
		})
		if err := decideFiling(ctx, f.st, cardInstance, command); !errors.Is(err, store.ErrFollowUpFilingApprovalActorConflict) {
			t.Fatalf("%s on a policy-approved filing = %v, want ErrFollowUpFilingApprovalActorConflict", action, err)
		}
		if _, err := readApprovedFiling(ctx, f.st, cardInstance.ID); !errors.Is(err, store.ErrRowInconsistent) {
			t.Fatalf("policy approval beside a card = %v, want ErrRowInconsistent", err)
		}
	}
}

// TestPolicyFollowUpFilingApprovalFailsClosed: a stored policy approval
// authorizes nothing once it disagrees with what it binds, beside a recorded
// decision, or under a run policy that turns the gate on.
func TestPolicyFollowUpFilingApprovalFailsClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		gate   *string
		tamper func(f policyFilingFixture) string
	}{
		{"proposal digest", nil, func(f policyFilingFixture) string {
			return `UPDATE follow_up_filing_policy_approvals SET proposal_digest = 'sha256:` +
				"0000000000000000000000000000000000000000000000000000000000000000" + `' WHERE instance_id = '` +
				string(f.instance.ID) + `'`
		}},
		{"policy digest", nil, func(f policyFilingFixture) string {
			return `UPDATE follow_up_filing_policy_approvals SET policy_digest = 'sha256:` +
				"0000000000000000000000000000000000000000000000000000000000000000" + `' WHERE instance_id = '` +
				string(f.instance.ID) + `'`
		}},
		{"beside a decision", nil, func(f policyFilingFixture) string {
			return `INSERT INTO effect_proposal_decisions (instance_id, command_id, action, decided_at)
				VALUES ('` + string(f.instance.ID) + `', 'command-forged', 'decline', '2026-11-28T00:00:00Z')`
		}},
		{"gate on", new("true"), func(f policyFilingFixture) string {
			return `INSERT INTO follow_up_filing_policy_approvals (instance_id, proposal_digest, policy_digest, approved_at)
				VALUES ('` + string(f.instance.ID) + `', '` + string(f.instance.Proposal.Digest) + `', '` +
				string(f.fx.policy.Digest) + `', '2026-11-28T00:00:00Z')`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := seedPolicyFiling(t, ctx, tc.gate)
			if tc.gate == nil {
				if err := recordPolicyFiling(ctx, f.st, f.instance.ID); err != nil {
					t.Fatal(err)
				}
			}
			statement := tc.tamper(f)
			f.raw(t, func(raw *sql.DB) {
				if _, err := raw.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
					t.Fatal(err)
				}
				result, err := raw.Exec(statement)
				if err != nil {
					t.Fatalf("tamper: %v", err)
				}
				if changed, err := result.RowsAffected(); err != nil || changed != 1 {
					t.Fatalf("tamper changed %d rows, %v", changed, err)
				}
			})
			if _, err := readApprovedFiling(ctx, f.st, f.instance.ID); !errors.Is(err, store.ErrRowInconsistent) {
				t.Fatalf("tampered policy approval = %v, want ErrRowInconsistent", err)
			}
			if tc.name == "policy digest" {
				if err := recordPolicyFiling(ctx, f.st, f.instance.ID); !errors.Is(err, store.ErrRowInconsistent) {
					t.Fatalf("repeat over a tampered binding = %v, want ErrRowInconsistent", err)
				}
			}
			if err := tryLedger(ctx, f.st, f.instance.ID, ledgerOpen); err == nil {
				t.Fatal("a tampered policy approval opened an intent")
			}
		})
	}
}

// TestListPendingFollowUpFilingsSkipsStaleSource: a pending filing whose
// source went stale (its deferred finding was fixed in a later round) is
// skipped by ListPendingFollowUpFilings and reports false from
// FollowUpFilingWaitingForFiler. A current filing beside it stays listed, and
// a non-stale source error (such as a missing duplicate search) is reported on
// the entry's Err rather than skipped.
func TestListPendingFollowUpFilingsSkipsStaleSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedPolicyFiling(t, ctx, nil)
	parked, err := allocateFiling(ctx, f.st, f.fx.proposal(t, f.fx.input(f.fx.parkedSource())), "event-policy-parked")
	if err != nil {
		t.Fatal(err)
	}

	// Fix the deferred finding in round 2 so f.instance's source goes stale,
	// while parked's separate-work source remains current.
	deferred := f.fx.findings[0]
	secondReview := adjudicationReviewRecord(
		t, f.fx.runID, 2, []domain.FindingID{deferred.ID}, filingAt.Add(3*time.Hour))
	remediation := dispositionReviewRecord(t, f.fx.runID, 3, nil, filingAt.Add(4*time.Hour))
	if err := f.st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutReviewRecord(ctx, secondReview, []domain.Finding{deferred}); err != nil {
			return err
		}
		if err := tx.PutReviewRecord(ctx, remediation, nil); err != nil {
			return err
		}
		return tx.PutFindingDisposition(ctx, domain.ReviewDispositionRecord{
			FindingID: deferred.ID, RunID: f.fx.runID, Round: 2,
			Disposition: domain.ReviewDispositionFixed, Reason: "fixed in round 2",
			RemediationInvocationID: remediation.InvocationID, CreatedAt: filingAt.Add(5 * time.Hour),
		})
	}); err != nil {
		t.Fatalf("record fix: %v", err)
	}

	pending, err := readLedger(ctx, f.st, func(tx *store.ReadTx) ([]store.PendingFollowUpFiling, error) {
		return tx.ListPendingFollowUpFilings(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].InstanceID != parked.ID || pending[0].Err != nil {
		t.Fatalf("pending after stale = %+v, want only current [%s]", pending, parked.ID)
	}
	for id, want := range map[domain.ProposalInstanceID]bool{f.instance.ID: false, parked.ID: true} {
		waiting, err := readLedger(ctx, f.st, func(tx *store.ReadTx) (bool, error) {
			return tx.FollowUpFilingWaitingForFiler(ctx, id)
		})
		if err != nil || waiting != want {
			t.Fatalf("FollowUpFilingWaitingForFiler(%q) = %t, %v; want %t", id, waiting, err, want)
		}
	}

	// A non-stale source failure (duplicate search missing) is reported on Err,
	// not silently skipped.
	f.raw(t, func(raw *sql.DB) {
		res, err := raw.Exec(`DELETE FROM duplicate_searches WHERE finding_id = ?`, string(f.fx.findings[1].ID))
		if err != nil {
			t.Fatalf("delete duplicate search: %v", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("deleted %d rows, %v", n, err)
		}
	})
	pending, err = readLedger(ctx, f.st, func(tx *store.ReadTx) ([]store.PendingFollowUpFiling, error) {
		return tx.ListPendingFollowUpFilings(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].InstanceID != parked.ID || !errors.Is(pending[0].Err, domain.ErrFollowUpFilingUnsearched) {
		t.Fatalf("pending with missing search = %+v, want [%s] with ErrFollowUpFilingUnsearched", pending, parked.ID)
	}
}

func fixDeferredFinding(t *testing.T, ctx context.Context, f policyFilingFixture) {
	t.Helper()
	deferred := f.fx.findings[0]
	secondReview := adjudicationReviewRecord(
		t, f.fx.runID, 2, []domain.FindingID{deferred.ID}, filingAt.Add(3*time.Hour))
	remediation := dispositionReviewRecord(t, f.fx.runID, 3, nil, filingAt.Add(4*time.Hour))
	if err := f.st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutReviewRecord(ctx, secondReview, []domain.Finding{deferred}); err != nil {
			return err
		}
		if err := tx.PutReviewRecord(ctx, remediation, nil); err != nil {
			return err
		}
		return tx.PutFindingDisposition(ctx, domain.ReviewDispositionRecord{
			FindingID: deferred.ID, RunID: f.fx.runID, Round: 2,
			Disposition: domain.ReviewDispositionFixed, Reason: "fixed in round 2",
			RemediationInvocationID: remediation.InvocationID, CreatedAt: filingAt.Add(5 * time.Hour),
		})
	}); err != nil {
		t.Fatalf("record fix: %v", err)
	}
}

func TestRecordPolicyFollowUpFilingApprovalRefusesAStaleSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedPolicyFiling(t, ctx, nil)
	fixDeferredFinding(t, ctx, f)
	if err := recordPolicyFiling(ctx, f.st, f.instance.ID); !errors.Is(err, domain.ErrFollowUpFilingSourceStale) {
		t.Fatalf("policy approval of a stale filing = %v, want ErrFollowUpFilingSourceStale", err)
	}
	if _, err := readApprovedFiling(ctx, f.st, f.instance.ID); !errors.Is(err, domain.ErrFollowUpFilingNotApproved) {
		t.Fatalf("read after the refused approval = %v, want ErrFollowUpFilingNotApproved", err)
	}
}

func TestListPendingFollowUpFilingsLeavesOutCardsAndDecisionsInInstanceOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedPolicyFiling(t, ctx, nil)
	parked, err := allocateFiling(ctx, f.st, f.fx.proposal(t, f.fx.input(f.fx.parkedSource())), "event-policy-parked")
	if err != nil {
		t.Fatal(err)
	}
	openFilingCard(t, ctx, f.st, f.fx, f.proposal, "event-open-card", domain.ActionApprove)
	decided, approve := openFilingCard(t, ctx, f.st, f.fx, f.proposal, "event-decided-card", domain.ActionApprove)
	if err := decideFiling(ctx, f.st, decided, approve); err != nil {
		t.Fatal(err)
	}
	f.raw(t, func(raw *sql.DB) {
		if _, err := raw.Exec(`DELETE FROM effect_proposal_items WHERE instance_id = ?`, string(decided.ID)); err != nil {
			t.Fatalf("unbind the decided card: %v", err)
		}
	})
	pending, err := readLedger(ctx, f.st, func(tx *store.ReadTx) ([]store.PendingFollowUpFiling, error) {
		return tx.ListPendingFollowUpFilings(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.ProposalInstanceID{f.instance.ID, parked.ID}
	if want[1] < want[0] {
		want[0], want[1] = want[1], want[0]
	}
	if len(pending) != 2 || pending[0].InstanceID != want[0] || pending[1].InstanceID != want[1] {
		t.Fatalf("pending filings = %+v, want %v", pending, want)
	}
}

func TestListPolicyApprovedFollowUpFilingsListsAnUnreadableRowWithItsErr(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedPolicyFiling(t, ctx, nil)
	parked, err := allocateFiling(ctx, f.st, f.fx.proposal(t, f.fx.input(f.fx.parkedSource())), "event-policy-parked")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []domain.ProposalInstanceID{f.instance.ID, parked.ID} {
		if err := recordPolicyFiling(ctx, f.st, id); err != nil {
			t.Fatalf("record policy approval of %q: %v", id, err)
		}
	}
	want := []domain.ProposalInstanceID{f.instance.ID, parked.ID}
	if want[1] < want[0] {
		want[0], want[1] = want[1], want[0]
	}
	f.raw(t, func(raw *sql.DB) {
		if _, err := raw.Exec(`UPDATE effect_proposal_instances SET subject_handle = 'subject-gone' WHERE instance_id = ?`,
			string(want[0])); err != nil {
			t.Fatalf("tamper: %v", err)
		}
	})
	listed, err := readLedger(ctx, f.st, func(tx *store.ReadTx) ([]store.PolicyApprovedFollowUpFiling, error) {
		return tx.ListPolicyApprovedFollowUpFilings(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 || listed[0].InstanceID != want[0] || listed[0].Err == nil ||
		listed[1].InstanceID != want[1] || listed[1].Err != nil || listed[1].RepositoryID != 123 {
		t.Fatalf("policy-approved filings = %+v, want %v with only the first unreadable", listed, want)
	}
}
