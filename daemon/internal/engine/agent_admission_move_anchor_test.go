package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAgentAdmissionMoveLineHoldsToItsRecord(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		forge func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run
		want  string
	}{
		{
			name: "a line on another task",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				other := f.newTaskRun(t, "run-other")
				in := agentAdmissionMoveInput(moved)
				in.TaskID = f.task(t, other.ID).ID
				f.appendLine(t, in, moved.SetAt)
				return other
			},
			want: "its record is not a move of its own task",
		},
		{
			name: "a record that is not a parked move",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				record := agentAdmissionMoveRecord(t, f, moved)
				record.ItemID, record.CommandID = "item-card", "cmd-card"
				in := agentAdmissionMoveInput(moved)
				in.SetBy = string(agentAdmissionRecordRetry(t, f, record).ID)
				f.appendLine(t, in, moved.SetAt)
				return f.run
			},
			want: "its record is not a move of its own task",
		},
		{
			name: "a record whose command moved another record",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				record := agentAdmissionMoveRecord(t, f, moved)
				record.CommandID = "cmd-move-forged"
				record = agentAdmissionRecordRetry(t, f, record)
				other := record
				other.FailedInvocationID = "inv-refused-again"
				var err error
				if other.ID, err = other.ComputeID(); err != nil {
					t.Fatal(err)
				}
				otherLine := agentAdmissionMoveInput(moved)
				otherLine.SetBy = string(other.ID)
				agentAdmissionRecordMoveReceipt(t, f, other, f.appendLine(t, otherLine, moved.SetAt))
				in := agentAdmissionMoveInput(moved)
				in.SetBy = string(record.ID)
				f.appendLine(t, in, moved.SetAt)
				return f.run
			},
			want: "its record's command did not move the task",
		},
		{
			name: "a line that passed over an enrollment its revision does not order",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				in := agentAdmissionMoveInput(moved)
				provenance := *in.Provenance
				provenance.PassedOver = &domain.TaskLinePassedOverMark{
					Enrollment: "claude-unordered/claude_code", Pool: routerMainPool, Window: "five_hour",
					Source: domain.ExhaustedMarkProviderRefusal, MarkedAt: agentTestAt.Add(-2 * time.Minute),
				}
				in.Provenance = &provenance
				f.appendLine(t, in, moved.SetAt)
				return f.run
			},
			want: "orders nothing the line passed over",
		},
		{
			name: "a line citing a revision set after it",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				later := f.setRoutingPolicy(t, moved.SetAt.Add(30*time.Second),
					order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
				in := agentAdmissionMoveInput(moved)
				provenance := *in.Provenance
				provenance.PolicyRevision = later.Revision
				in.Provenance = &provenance
				f.appendLine(t, in, moved.SetAt)
				return f.run
			},
			want: "was set after the line",
		},
		{
			name: "a line set after its record's instant",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				f.appendLine(t, agentAdmissionMoveInput(moved), moved.SetAt.Add(time.Second))
				return f.run
			},
			want: "it was not set at its record's instant on its record's pool",
		},
		{
			name: "a line on another pool than its record's",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				in := agentAdmissionMoveInput(moved)
				provenance := *in.Provenance
				provenance.Pool = routerMainPool
				in.Provenance = &provenance
				f.appendLine(t, in, moved.SetAt)
				return f.run
			},
			want: "it was not set at its record's instant on its record's pool",
		},
		{
			name: "a line on another enrollment than its record's",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				in := agentAdmissionMoveInput(moved)
				in.Selection = f.lineSelection(t, agentTestWriterAgent)
				f.appendLine(t, in, moved.SetAt)
				return f.run
			},
			want: "it selects another enrollment than its record moved the task to",
		},
		{
			name: "the record's role on another selection than its record's",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				in := agentAdmissionMoveInput(moved)
				selection := *in.Selection
				selection.Effort = "low"
				in.Selection = &selection
				f.appendLine(t, in, moved.SetAt)
				return f.run
			},
			want: "its record moved the role to another selection",
		},
		{
			name: "a line at another tier than policy order",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				in := agentAdmissionMoveInput(moved)
				provenance := *in.Provenance
				provenance.Tier = domain.TaskLineSelectionDrainFirstAccount
				in.Provenance = &provenance
				f.appendLine(t, in, moved.SetAt)
				return f.run
			},
			want: "a move routes at the policy_order tier",
		},
		{
			name: "the record's role under a record that names a tree agent",
			forge: func(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.Run {
				record := agentAdmissionMoveRecord(t, f, moved)
				record.Selection, record.Agent, record.CommandID = nil, agentTestSecondAgent, "cmd-move-v1"
				record = agentAdmissionRecordRetry(t, f, record)
				in := agentAdmissionMoveInput(moved)
				in.SetBy = string(record.ID)
				agentAdmissionRecordMoveReceipt(t, f, record, f.appendLine(t, in, moved.SetAt))
				return f.run
			},
			want: "moved the role to a tree agent, which the tree no longer carries",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAgentAdmissionFixture(t)
			f.addSecondAgent(t)
			policy := f.setRoutingPolicy(t, agentTestAt.Add(-time.Minute),
				order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
			moved := f.moveTask(t, policy, nil, false)[domain.RoleImplementer]
			run := tc.forge(t, f, moved)
			admission, err := f.admitRun(t, run, agentTestAt.Add(time.Minute))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("admit = %+v, %v; want its anchor refused with %q", admission.AgentBinding, err, tc.want)
			}
		})
	}
}

func TestAgentAdmissionEmptyTreeAnchorsOnlyAMovesOwnRole(t *testing.T) {
	t.Parallel()
	anchor := func(f *agentAdmissionFixture, role domain.RoleName) error {
		return f.store.Read(context.Background(), func(tx *store.ReadTx) error {
			_, found, err := RunTaskLine(context.Background(), tx, agenttree.Tree{}, f.run.ID, role)
			if err == nil && !found {
				t.Fatalf("%s has no line", role)
			}
			return err
		})
	}
	f := newAgentAdmissionFixture(t)
	f.addSecondAgent(t)
	policy := f.setRoutingPolicy(t, agentTestAt.Add(-time.Minute),
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment),
		order(domain.RoleRemediator, agentTestEnrollment, agentTestSecondEnrollment))
	if _, ok := f.moveTask(t, policy, nil, false)[domain.RoleRemediator]; !ok {
		t.Fatal("the move wrote no remediator line beside the record's role")
	}
	if err := anchor(f, domain.RoleImplementer); err != nil {
		t.Errorf("the record's role under an empty tree = %v, want anchored", err)
	}
	if err := anchor(f, domain.RoleRemediator); err == nil {
		t.Error("another role's moved line under an empty tree anchored, want refused")
	}

	routed := newAgentAdmissionFixture(t)
	routed.addSecondAgent(t)
	policy = routed.setRoutingPolicy(t, agentTestAt.Add(-time.Hour),
		order(domain.RoleImplementer, agentTestEnrollment, agentTestSecondEnrollment))
	task := routed.task(t, routed.run.ID)
	routed.appendLine(t, domain.TaskLineInput{
		TaskID: task.ID, Role: domain.RoleImplementer, Selection: routed.lineSelection(t, agentTestSecondAgent),
		Source: domain.TaskLineSourceRouter, SetBy: routerSetBy(task.ID), Provenance: policyOrder(policy.Revision, routerSecondPool),
	}, agentTestAt.Add(-time.Minute))
	if err := anchor(routed, domain.RoleImplementer); err == nil {
		t.Error("a router line under an empty tree anchored, want refused")
	}
}

func agentAdmissionMoveInput(moved domain.TaskLine) domain.TaskLineInput {
	return domain.TaskLineInput{
		TaskID: moved.TaskID, Role: moved.Role, Selection: moved.Selection,
		Source: moved.Source, SetBy: moved.SetBy, Provenance: moved.Provenance,
	}
}

func agentAdmissionMoveRecord(t *testing.T, f *agentAdmissionFixture, moved domain.TaskLine) domain.AlternateAgentRetry {
	t.Helper()
	var record domain.AlternateAgentRetry
	if err := f.store.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetAlternateAgentRetry(context.Background(), domain.Digest(moved.SetBy))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record
}

func agentAdmissionRecordRetry(t *testing.T, f *agentAdmissionFixture, record domain.AlternateAgentRetry) domain.AlternateAgentRetry {
	t.Helper()
	var err error
	if record.ID, err = record.ComputeID(); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(context.Background(), func(tx *store.WriteTx) error {
		return tx.RecordAlternateAgentRetry(context.Background(), record)
	}); err != nil {
		t.Fatal(err)
	}
	return record
}

func agentAdmissionRecordMoveReceipt(
	t *testing.T, f *agentAdmissionFixture, record domain.AlternateAgentRetry, line domain.TaskLine,
) {
	t.Helper()
	if err := f.store.Write(context.Background(), func(tx *store.WriteTx) error {
		_, err := tx.RecordCommandReceipt(context.Background(), domain.CommandReceipt{ParkedTaskMove: &domain.ParkedTaskMoveReceipt{
			ParkedTaskMoveRequest: domain.ParkedTaskMoveRequest{
				CommandIdentity: domain.CommandIdentity{CommandID: record.CommandID, DeviceID: "device-1"},
				TaskID:          record.TaskID, Agent: record.Agent, Choice: agentAdmissionMoveChoice(record),
			},
			Retry: record, Lines: []domain.TaskLine{line},
		}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func agentAdmissionMoveChoice(record domain.AlternateAgentRetry) *domain.AlternateAgentChoice {
	if record.Selection == nil {
		return nil
	}
	return &domain.AlternateAgentChoice{EnrollmentID: record.Selection.EnrollmentID}
}
