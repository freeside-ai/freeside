package integration_test

import (
	"context"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAParkedTaskMovesOnlyToAnOfferedEnrollmentAtATupleItServes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	main := newAlternateAgentIdentity("claude-main", "acct-alternate-0001")
	second := newAlternateAgentIdentity("claude-second", "acct-alternate-0002")
	f, selection := openAlternateAgentFixture(t, main, second)
	failure, taskID := driveParkedImplementer(t, f, second)
	mover := parkedTaskMover(f, selection)

	unserved := moveParkedTaskCommand("command-move-unserved-model", taskID, second.enrollment.ID)
	unservedModel := "claude-unserved-test"
	unserved.MoveParkedTask.Choice.ModelID = &unservedModel
	for name, tc := range map[string]struct {
		command signet.ClientCommand
		want    error
	}{
		"the enrollment that was refused": {
			moveParkedTaskCommand("command-move-unoffered", taskID, main.enrollment.ID),
			signet.ErrAlternateAgentNotQualified,
		},
		"a model the offered enrollment doesn't serve": {unserved, signet.ErrAlternateAgentSelectionUnserved},
	} {
		if _, err := mover.Submit(ctx, tc.command); !errors.Is(err, tc.want) {
			t.Errorf("move to %s = %v, want %v", name, err, tc.want)
		}
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		heads, err := tx.TaskLineHeads(ctx, taskID)
		if err != nil {
			return err
		}
		if line, found := heads[domain.RoleImplementer]; found && line.Source == domain.TaskLineSourceAlternateAgentMove {
			t.Errorf("a refused move wrote line %+v", line)
		}
		if _, found, err := tx.GetRunHold(ctx, failure.retryRunID); err != nil || !found {
			t.Errorf("retry run hold after refused moves: found %v, err %v; want kept", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
