package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestGoldenRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	f := newFixtures(t)

	before, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	err = s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, f.run); err != nil {
			return err
		}
		if err := tx.PutConversation(ctx, f.conversation); err != nil {
			return err
		}
		if err := tx.PutAgentInvocation(ctx, f.invocation); err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, f.artifact); err != nil {
			return err
		}
		if err := f.putItem(ctx, tx); err != nil {
			return err
		}
		if err := tx.PutAttentionDelivery(ctx, f.delivery); err != nil {
			return err
		}
		if err := tx.PutFinding(ctx, f.finding); err != nil {
			return err
		}
		if err := tx.PutClassification(ctx, f.class); err != nil {
			return err
		}
		if err := tx.PutResolvedPolicy(ctx, f.policy); err != nil {
			return err
		}
		if err := tx.PutDevice(ctx, f.device); err != nil {
			return err
		}
		return tx.PutCommand(ctx, f.command)
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	after, err := s.ServerState(ctx)
	if err != nil {
		t.Fatalf("ServerState: %v", err)
	}
	if after.Revision != before.Revision+1 {
		t.Fatalf("eleven puts in one Write bumped revision %d -> %d, want exactly once", before.Revision, after.Revision)
	}

	cases := []struct {
		name string
		put  any
		get  func(tx *store.ReadTx) (any, error)
	}{
		{"run", f.run, func(tx *store.ReadTx) (any, error) { return tx.GetRun(ctx, f.run.ID) }},
		{"conversation", f.conversation, func(tx *store.ReadTx) (any, error) { return tx.GetConversation(ctx, f.conversation.ID) }},
		{"agent_invocation", f.invocation, func(tx *store.ReadTx) (any, error) { return tx.GetAgentInvocation(ctx, f.invocation.ID) }},
		{"artifact", f.artifact, func(tx *store.ReadTx) (any, error) { return tx.GetArtifact(ctx, f.artifact.ID) }},
		{"attention_item", projectedAttentionItem(t, f.item), func(tx *store.ReadTx) (any, error) { return tx.GetAttentionItem(ctx, f.item.ID) }},
		{"attention_delivery", f.delivery, func(tx *store.ReadTx) (any, error) {
			return tx.GetAttentionDelivery(ctx, f.delivery.ItemID, f.delivery.DeviceID, f.delivery.Channel, f.delivery.Attempt)
		}},
		{"finding", f.finding, func(tx *store.ReadTx) (any, error) { return tx.GetFinding(ctx, f.finding.ID) }},
		{"classification", f.class, func(tx *store.ReadTx) (any, error) {
			return tx.GetClassification(ctx, f.class.FindingID, f.class.Version)
		}},
		{"resolved_policy", f.policy, func(tx *store.ReadTx) (any, error) { return tx.GetResolvedPolicy(ctx, f.policy.RunID) }},
		{"command", f.command, func(tx *store.ReadTx) (any, error) { return tx.GetCommand(ctx, f.command.CommandID) }},
		{"device", f.device, func(tx *store.ReadTx) (any, error) { return tx.GetDevice(ctx, f.device.ID) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got any
			err := s.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				got, err = tc.get(tx)
				return err
			})
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			gotJSON := marshalIndent(t, got)
			wantJSON := marshalIndent(t, tc.put)
			if string(gotJSON) != string(wantJSON) {
				t.Fatalf("round-trip mismatch:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
			}
			golden.Assert(t, tc.name, marshalIndent(t, fixedTaskGolden(got)))
		})
	}
}

func marshalIndent(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return append(b, '\n')
}

func TestPutImmutableConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtures(t)

	seed := func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, f.run); err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, f.artifact); err != nil {
			return err
		}
		if err := tx.PutAgentInvocation(ctx, f.invocation); err != nil {
			return err
		}
		if err := tx.PutFinding(ctx, f.finding); err != nil {
			return err
		}
		if err := tx.PutClassification(ctx, f.class); err != nil {
			return err
		}
		return tx.PutResolvedPolicy(ctx, f.policy)
	}

	cases := []struct {
		name    string
		replay  func(tx *store.WriteTx) error
		rewrite func(tx *store.WriteTx) error
	}{
		{
			"artifact",
			func(tx *store.WriteTx) error { return tx.PutArtifact(ctx, f.artifact) },
			func(tx *store.WriteTx) error {
				changed := f.artifact
				changed.Type = domain.ArtifactKindEvidence
				return tx.PutArtifact(ctx, changed)
			},
		},
		{
			"agent invocation",
			func(tx *store.WriteTx) error { return tx.PutAgentInvocation(ctx, f.invocation) },
			func(tx *store.WriteTx) error {
				changed := f.invocation
				changed.InputIDs = []domain.ArtifactID{"art-other"}
				return tx.PutAgentInvocation(ctx, changed)
			},
		},
		{
			"finding",
			func(tx *store.WriteTx) error { return tx.PutFinding(ctx, f.finding) },
			func(tx *store.WriteTx) error {
				changed := f.finding
				changed.Message = "rewritten observation"
				return tx.PutFinding(ctx, changed)
			},
		},
		{
			"classification",
			func(tx *store.WriteTx) error { return tx.PutClassification(ctx, f.class) },
			func(tx *store.WriteTx) error {
				changed := f.class
				changed.Materiality = "low"
				return tx.PutClassification(ctx, changed)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
			if err := s.Write(ctx, seed); err != nil {
				t.Fatalf("seed: %v", err)
			}
			if err := s.Write(ctx, tc.replay); err != nil {
				t.Fatalf("identical replay errored, want idempotent success: %v", err)
			}
			err := s.Write(ctx, tc.rewrite)
			if !errors.Is(err, store.ErrImmutableConflict) {
				t.Fatalf("rewrite error = %v, want ErrImmutableConflict", err)
			}
		})
	}
}

func TestCommandIdempotentAndStale(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtures(t)

	seed := func(s *store.Store) {
		t.Helper()
		err := s.Write(ctx, func(tx *store.WriteTx) error {
			if err := tx.PutConversation(ctx, f.conversation); err != nil {
				return err
			}
			if err := f.putItem(ctx, tx); err != nil {
				return err
			}
			return tx.PutCommand(ctx, f.command)
		})
		if err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	t.Run("idempotent replay returns the original", func(t *testing.T) {
		s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
		seed(s)
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutCommand(ctx, f.command) }); err != nil {
			t.Fatalf("identical replay errored, want convergence: %v", err)
		}
		var got domain.Command
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			got, err = tx.GetCommand(ctx, f.command.CommandID)
			return err
		}); err != nil {
			t.Fatalf("GetCommand: %v", err)
		}
		if string(marshalIndent(t, got)) != string(marshalIndent(t, f.command)) {
			t.Fatalf("replayed command changed:\ngot:  %s\nwant: %s", marshalIndent(t, got), marshalIndent(t, f.command))
		}
	})

	t.Run("changed body under the same id conflicts", func(t *testing.T) {
		s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
		seed(s)
		changed := f.command
		changed.Action = domain.ActionReturnToAgent
		err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutCommand(ctx, changed) })
		if !errors.Is(err, store.ErrImmutableConflict) {
			t.Fatalf("changed-body replay error = %v, want ErrImmutableConflict", err)
		}
	})

	t.Run("committed command still converges after the item advanced", func(t *testing.T) {
		s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
		seed(s)
		advanced := f.item
		advanced.Status = domain.StatusResolved
		advanced.ItemVersion = 2
		advanced = domaintest.MustConclude(advanced)
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, advanced) }); err != nil {
			t.Fatalf("advance item: %v", err)
		}
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutCommand(ctx, f.command) }); err != nil {
			t.Fatalf("retry after advance errored, want convergence: %v", err)
		}
		var got domain.Command
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			got, err = tx.GetCommand(ctx, f.command.CommandID)
			return err
		}); err != nil {
			t.Fatalf("GetCommand: %v", err)
		}
		if got.ItemVersion != 1 {
			t.Errorf("retrieved command item_version = %d, want the originally recorded 1", got.ItemVersion)
		}
	})

	t.Run("stale bindings rejected with the replacement item", func(t *testing.T) {
		s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
		seed(s)
		advanced := f.item
		advanced.ItemVersion = 2
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, advanced) }); err != nil {
			t.Fatalf("advance item: %v", err)
		}
		stale := f.command
		stale.CommandID = "cmd-stale"
		err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutCommand(ctx, stale) })
		if !errors.Is(err, store.ErrStaleCommand) {
			t.Fatalf("stale command error = %v, want ErrStaleCommand", err)
		}
		var sce *store.StaleCommandError
		if !errors.As(err, &sce) {
			t.Fatalf("error = %v, want *StaleCommandError", err)
		}
		if sce.Replacement.ItemVersion != 2 {
			t.Errorf("replacement item_version = %d, want the advanced 2", sce.Replacement.ItemVersion)
		}
	})

	t.Run("new command on a closed item rejected with the canonical item", func(t *testing.T) {
		s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
		seed(s)
		resolved := f.item
		resolved.Status = domain.StatusResolved
		resolved.ItemVersion = 2
		resolved = domaintest.MustConclude(resolved)
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, resolved) }); err != nil {
			t.Fatalf("resolve item: %v", err)
		}
		current := f.command
		current.CommandID = "cmd-on-closed"
		current.ItemVersion = 2
		err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutCommand(ctx, current) })
		if !errors.Is(err, store.ErrClosedItem) {
			t.Fatalf("closed-item command error = %v, want ErrClosedItem", err)
		}
		var cie *store.ClosedItemError
		if !errors.As(err, &cie) {
			t.Fatalf("error = %v, want *ClosedItemError", err)
		}
		if cie.Item.Status != domain.StatusResolved || cie.Item.ItemVersion != 2 {
			t.Errorf("canonical item = %s v%d, want resolved v2", cie.Item.Status, cie.Item.ItemVersion)
		}

		staleOnClosed := f.command
		staleOnClosed.CommandID = "cmd-stale-on-closed"
		err = s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutCommand(ctx, staleOnClosed) })
		if !errors.Is(err, store.ErrClosedItem) {
			t.Fatalf("stale command on closed item = %v, want ErrClosedItem", err)
		}
		cie = nil
		if !errors.As(err, &cie) {
			t.Fatalf("error = %v, want *ClosedItemError", err)
		}
		if cie.Item.Status != domain.StatusResolved || cie.Item.ItemVersion != 2 {
			t.Errorf("canonical item = %s v%d, want resolved v2", cie.Item.Status, cie.Item.ItemVersion)
		}
	})

	t.Run("action not offered by the item is rejected", func(t *testing.T) {
		s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
		if err := s.Write(ctx, func(tx *store.WriteTx) error {
			if err := tx.PutConversation(ctx, f.conversation); err != nil {
				return err
			}
			return f.putItem(ctx, tx)
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		unoffered, err := domain.NewCommand(domain.CommandInput{
			CommandID: "cmd-unoffered", DeviceID: "device-1", ItemID: f.item.ID,
			ItemVersion: f.item.ItemVersion, PRHeadSHA: f.item.PRHeadSHA,
			ArtifactDigests: f.item.ArtifactDigests, Action: domain.ActionStop,
		})
		if err != nil {
			t.Fatalf("NewCommand: %v", err)
		}
		err = s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutCommand(ctx, unoffered) })
		if !errors.Is(err, store.ErrActionNotOffered) {
			t.Fatalf("unoffered action error = %v, want ErrActionNotOffered", err)
		}
	})

	t.Run("command for an absent item is not found", func(t *testing.T) {
		s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
		orphan := f.command
		orphan.CommandID = "cmd-orphan"
		orphan.ItemID = "no-such-item"
		err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutCommand(ctx, orphan) })
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("command for missing item error = %v, want ErrNotFound", err)
		}
	})
}

func TestPutAgainUpdates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	f := newFixtures(t)

	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, f.run) }); err != nil {
		t.Fatalf("first put: %v", err)
	}
	updated := f.run
	updated.Stages = append([]domain.Stage{}, f.run.Stages...)
	updated.Stages[0].Attempts = append(append([]domain.Attempt{}, f.run.Stages[0].Attempts...),
		domain.Attempt{ID: "attempt-2", StageID: "stage-1", Number: 2, InvocationID: "inv-2"})
	updated.Stages = append(updated.Stages, domain.Stage{ID: "stage-2", RunID: "run-1", Name: "review"})
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, updated) }); err != nil {
		t.Fatalf("second put: %v", err)
	}
	err := s.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetRun(ctx, f.run.ID)
		if err != nil {
			return err
		}
		if len(got.Stages) != 2 || len(got.Stages[0].Attempts) != 2 {
			t.Fatalf("run after append = %d stages / %d attempts, want 2/2", len(got.Stages), len(got.Stages[0].Attempts))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
}

func TestRunFixedBindingsAndHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtures(t)

	cases := []struct {
		name   string
		mutate func(run domain.Run) domain.Run
	}{
		{"project retargeted", func(run domain.Run) domain.Run {
			run.ProjectID = "proj-other"
			return run
		}},
		{"spec digest changed", func(run domain.Run) domain.Run {
			run.SpecDigest = "sha256:spec-v2"
			return run
		}},
		{"policy digest changed", func(run domain.Run) domain.Run {
			run.PolicyDigest = "sha256:policy-v2"
			return run
		}},
		{"stage dropped", func(run domain.Run) domain.Run {
			run.Stages = nil
			return run
		}},
		{"attempt rewritten", func(run domain.Run) domain.Run {
			stages := append([]domain.Stage{}, run.Stages...)
			stages[0].Attempts = []domain.Attempt{{ID: "attempt-x", StageID: "stage-1", Number: 1, InvocationID: "inv-x"}}
			run.Stages = stages
			return run
		}},
		{"stage renamed", func(run domain.Run) domain.Run {
			stages := append([]domain.Stage{}, run.Stages...)
			stages[0].Name = "verification"
			run.Stages = stages
			return run
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
			if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, f.run) }); err != nil {
				t.Fatalf("seed: %v", err)
			}
			err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, tc.mutate(f.run)) })
			if !errors.Is(err, store.ErrImmutableConflict) {
				t.Fatalf("mutating put error = %v, want ErrImmutableConflict", err)
			}
		})
	}
}

func TestRunBaseRecordedOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtures(t)
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	if f.run.Base != nil {
		t.Fatal("fixture run already has a base")
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, f.run) }); err != nil {
		t.Fatalf("seed: %v", err)
	}
	getRun := func() domain.Run {
		t.Helper()
		var run domain.Run
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			run, err = tx.GetRun(ctx, f.run.ID)
			return err
		}); err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		return run
	}
	if got := getRun(); got.Base != nil {
		t.Fatalf("stored run base = %+v, want none", *got.Base)
	}

	base := domain.BaseRevision{Repo: "o/r", RepositoryID: 1, BaseRef: "main", BaseSHA: "aaaa"}
	recorded := f.run
	recorded.Base = &base
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, recorded) }); err != nil {
		t.Fatalf("recording the base: %v", err)
	}
	if got := getRun(); got.Base == nil || *got.Base != base {
		t.Fatalf("stored run base = %+v, want %+v", got.Base, base)
	}

	moved := base
	moved.BaseSHA = "bbbb"
	for name, next := range map[string]*domain.BaseRevision{"changed": &moved, "cleared": nil} {
		updated := f.run
		updated.Base = next
		err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, updated) })
		if !errors.Is(err, store.ErrImmutableConflict) {
			t.Fatalf("%s base: error = %v, want ErrImmutableConflict", name, err)
		}
	}
}

func TestConversationAppendOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtures(t)
	second := domain.Message{
		ID: "msg-2", ConversationID: "conv-1", Sequence: 2,
		Author: domain.AuthorAgent, Body: "done", CreatedAt: f.conversation.Messages[0].CreatedAt.Add(time.Minute),
	}

	t.Run("append succeeds", func(t *testing.T) {
		s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutConversation(ctx, f.conversation) }); err != nil {
			t.Fatalf("seed: %v", err)
		}
		grown := f.conversation
		grown.Messages = append(append([]domain.Message{}, f.conversation.Messages...), second)
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutConversation(ctx, grown) }); err != nil {
			t.Fatalf("append: %v", err)
		}
	})

	cases := []struct {
		name   string
		mutate func(c domain.Conversation) domain.Conversation
	}{
		{"message dropped", func(c domain.Conversation) domain.Conversation {
			c.Messages = nil
			return c
		}},
		{"message rewritten", func(c domain.Conversation) domain.Conversation {
			messages := append([]domain.Message{}, c.Messages...)
			messages[0].Body = "rewritten"
			c.Messages = messages
			return c
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
			if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutConversation(ctx, f.conversation) }); err != nil {
				t.Fatalf("seed: %v", err)
			}
			err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutConversation(ctx, tc.mutate(f.conversation)) })
			if !errors.Is(err, store.ErrImmutableConflict) {
				t.Fatalf("mutating put error = %v, want ErrImmutableConflict", err)
			}
		})
	}
}

func TestAttentionItemFixedBindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtures(t)

	seed := func(s *store.Store) {
		t.Helper()
		err := s.Write(ctx, func(tx *store.WriteTx) error {
			if err := tx.PutConversation(ctx, f.conversation); err != nil {
				return err
			}
			return f.putItem(ctx, tx)
		})
		if err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	t.Run("status transition succeeds", func(t *testing.T) {
		s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
		seed(s)
		resolved := f.item
		resolved.Status = domain.StatusResolved
		resolved.ItemVersion = 2
		resolved = domaintest.MustConclude(resolved)
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, resolved) }); err != nil {
			t.Fatalf("transition: %v", err)
		}
	})

	cases := []struct {
		name   string
		mutate func(item domain.AttentionItem) domain.AttentionItem
	}{
		{"project retargeted", func(item domain.AttentionItem) domain.AttentionItem {
			item.ProjectID = "proj-other"
			return item
		}},
		{"subject retargeted", func(item domain.AttentionItem) domain.AttentionItem {
			item.Subject.ID = "run-other"
			runID := domain.RunID("run-other")
			item.Subject.RunID = &runID
			return item
		}},
		{"type changed", func(item domain.AttentionItem) domain.AttentionItem {
			item.Type = domain.AttentionExecutionFailure
			item.RequestedDecision = []domain.Action{domain.ActionRetry, domain.ActionStop}
			item.PRReference = nil
			item.DiffStats = nil
			return item
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
			seed(s)
			err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, tc.mutate(f.item)) })
			if !errors.Is(err, store.ErrImmutableConflict) {
				t.Fatalf("mutating put error = %v, want ErrImmutableConflict", err)
			}
		})
	}
}

func TestAttentionItemCardFactReplayPreservesStoredRepresentation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtures(t)
	legacy := f.item
	legacy.DisplayNames = nil
	legacy.DiffStats = nil

	for _, tc := range []struct {
		name   string
		stored domain.AttentionItem
		replay domain.AttentionItem
		named  bool
	}{
		{"legacy null survives populated constructor replay", legacy, f.item, false},
		{"stored facts survive legacy read-modify-write replay", f.item, legacy, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "replay.db")
			s := openStoreAt(t, path, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
			if err := s.Write(ctx, func(tx *store.WriteTx) error {
				if err := tx.PutConversation(ctx, f.conversation); err != nil {
					return err
				}
				if err := tx.PutRun(ctx, f.run); err != nil {
					return err
				}
				return tx.PutAttentionItem(ctx, tc.stored)
			}); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if !tc.named {
				if _, err := db.ExecContext(ctx, `UPDATE attention_items SET body = json_set(body, '$.display_names', NULL) WHERE id = ?`, tc.stored.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Write(ctx, func(tx *store.WriteTx) error {
				return tx.PutAttentionItem(ctx, tc.replay)
			}); err != nil {
				t.Fatalf("replay: %v", err)
			}
			var got domain.AttentionItem
			if err := s.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				got, err = tx.GetAttentionItem(ctx, tc.stored.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var storedNames bool
			if err := db.QueryRowContext(ctx, `SELECT json_type(body, '$.display_names') != 'null' FROM attention_items WHERE id = ?`, tc.stored.ID).Scan(&storedNames); err != nil {
				t.Fatal(err)
			}
			if storedNames != tc.named {
				t.Fatalf("stored display_names populated = %v, want %v", storedNames, tc.named)
			}
			if got.DisplayNames == nil || got.Subject.TaskID == nil || got.DisplayNames.Task.Text != string(*got.Subject.TaskID) {
				t.Fatalf("read did not project the stored task name: %#v", got.DisplayNames)
			}
			if (got.DiffStats != nil) != tc.named {
				t.Fatalf("diff_stats = %#v, populated = %v", got.DiffStats, tc.named)
			}
		})
	}
}

func TestAttentionItemReplayConvergesAcrossProjectRegistration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	f := newFixtures(t)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutConversation(ctx, f.conversation); err != nil {
			return err
		}
		return f.putItem(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.RegisterProject(ctx, domain.Project{ID: f.item.ProjectID, Repo: "owner/repo", RepositoryID: 424242})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return f.putItem(ctx, tx) }); err != nil {
		t.Fatalf("same-version replay after project registration: %v", err)
	}
	if f.item.DisplayNames == nil || f.item.DisplayNames.Project.Source != domain.DisplayNameSourceName {
		t.Fatalf("replay did not derive the repository label: %#v", f.item.DisplayNames)
	}
}

func TestAttentionItemStaleWriteRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	f := newFixtures(t)

	resolved := f.item
	resolved.Status = domain.StatusResolved
	resolved.ItemVersion = 2
	err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutConversation(ctx, f.conversation); err != nil {
			return err
		}
		if err := f.putItem(ctx, tx); err != nil {
			return err
		}
		resolved = domaintest.MustConclude(resolved)
		return tx.PutAttentionItem(ctx, resolved)
	})
	if err != nil {
		t.Fatalf("seed and transition: %v", err)
	}

	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, resolved) }); err != nil {
		t.Fatalf("identical replay errored, want silent convergence: %v", err)
	}
	err = s.Write(ctx, func(tx *store.WriteTx) error { return f.putItem(ctx, tx) })
	if !errors.Is(err, store.ErrStaleWrite) {
		t.Fatalf("stale v1 write error = %v, want ErrStaleWrite", err)
	}
	sameVersion := resolved
	sameVersion.Reason = "changed without a version bump"
	err = s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, sameVersion) })
	if !errors.Is(err, store.ErrStaleWrite) {
		t.Fatalf("same-version changed body error = %v, want ErrStaleWrite", err)
	}
}

func TestAttentionItemConclusionGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := tempDBPath(t)
	s := openStoreAt(t, path, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	f := newFixtures(t)
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutConversation(ctx, f.conversation) }); err != nil {
		t.Fatal(err)
	}

	bornClosed := f.item
	bornClosed.Status = domain.StatusExpired
	f.item = bornClosed
	err := s.Write(ctx, func(tx *store.WriteTx) error { return f.putItem(ctx, tx) })
	if !errors.Is(err, domain.ErrConclusionMissing) {
		t.Fatalf("create closed without a conclusion = %v, want ErrConclusionMissing", err)
	}

	f.item.Status = domain.StatusOpen
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return f.putItem(ctx, tx) }); err != nil {
		t.Fatalf("seed open item: %v", err)
	}
	bare := f.item
	bare.Status, bare.ItemVersion = domain.StatusExpired, 2
	err = s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, bare) })
	if !errors.Is(err, domain.ErrConclusionMissing) {
		t.Fatalf("close without a conclusion = %v, want ErrConclusionMissing", err)
	}
	closed := domaintest.MustConclude(bare)
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, closed) }); err != nil {
		t.Fatalf("close with a conclusion: %v", err)
	}

	replay := bare
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, replay) }); err != nil {
		t.Fatalf("closed replay omitting the conclusion = %v, want convergence", err)
	}
	var stored domain.AttentionItem
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		stored, err = tx.GetAttentionItem(ctx, f.item.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if stored.Conclusion == nil || !reflect.DeepEqual(*stored.Conclusion, *closed.Conclusion) {
		t.Fatalf("stored conclusion = %+v, want %+v", stored.Conclusion, closed.Conclusion)
	}

	err = s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, f.item) })
	if !errors.Is(err, store.ErrStaleWrite) {
		t.Fatalf("stale open copy after close = %v, want ErrStaleWrite", err)
	}

	substituted := bare
	substituted.ItemVersion = 3
	other, err := domain.NewDaemonConclusion(domain.ConcludedByExpiry, domaintest.ConcludedAt, "Another reason.", nil)
	if err != nil {
		t.Fatal(err)
	}
	substituted.Conclusion = &other
	err = s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, substituted) })
	if !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("substituted conclusion = %v, want ErrImmutableTransition", err)
	}

	forged := stored
	decision, err := domain.NewDecisionConclusion(domaintest.ConcludedAt, domain.ConclusionDecision{
		CommandID: "forged", Action: domain.ActionApprove, DeviceID: "device-x", DeviceDisplayName: "Forged",
	})
	if err != nil {
		t.Fatal(err)
	}
	forged.Conclusion = &decision
	body, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `UPDATE attention_items SET body = ? WHERE id = ?`, string(body), forged.ID); err != nil {
		t.Fatalf("forge item body: %v", err)
	}
	err = s.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, forged.ID)
		return err
	})
	if !errors.Is(err, domain.ErrConclusionStatusMismatch) {
		t.Fatalf("read forged conclusion = %v, want ErrConclusionStatusMismatch", err)
	}
}

func TestAttentionItemTimingChangesOnlyThroughTimingWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	f := newFixtures(t)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutConversation(ctx, f.conversation); err != nil {
			return err
		}
		return f.putItem(ctx, tx)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	read := func() (domain.AttentionItem, store.Snapshot) {
		t.Helper()
		var (
			item domain.AttentionItem
			snap store.Snapshot
		)
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			item, snap, err = tx.GetAttentionItemSnapshot(ctx, f.item.ID)
			return err
		}); err != nil {
			t.Fatalf("GetAttentionItemSnapshot: %v", err)
		}
		return item, snap
	}
	asJSON := func(value any) string {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return string(encoded)
	}

	stale, created := read()
	later := f.delivery.SubmittedAt.Add(time.Hour)
	second := domain.AttentionDelivery{
		ItemID: f.item.ID, DeviceID: f.delivery.DeviceID, Channel: f.delivery.Channel,
		Attempt: f.delivery.Attempt + 1, SubmittedAt: later, Status: domain.DeliverySubmitted,
	}
	current := domain.TimingAggregates([]domain.AttentionDelivery{f.delivery, second})
	if asJSON(current) == asJSON(stale.Timing) {
		t.Fatal("fixture: the second delivery must change the timing summary")
	}

	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItemTiming(ctx, f.item.ID, current)
	}); err != nil {
		t.Fatalf("timing write: %v", err)
	}
	item, timed := read()
	if item.ItemVersion != stale.ItemVersion {
		t.Errorf("timing write moved item_version %d → %d", stale.ItemVersion, item.ItemVersion)
	}
	if timed.EntityVersion != created.EntityVersion+1 {
		t.Errorf("timing write entity_version %d → %d, want one advance", created.EntityVersion, timed.EntityVersion)
	}
	if asJSON(item.Timing) != asJSON(current) {
		t.Errorf("stored timing = %s, want %s", asJSON(item.Timing), asJSON(current))
	}
	stale.Timing = current
	if got, want := asJSON(item), asJSON(stale); got != want {
		t.Errorf("timing write changed more than timing:\n got %s\nwant %s", got, want)
	}

	assertUnwritten := func(name string) {
		t.Helper()
		item, snap := read()
		if snap.EntityVersion != timed.EntityVersion {
			t.Errorf("%s: entity_version %d → %d, want no write", name, timed.EntityVersion, snap.EntityVersion)
		}
		if asJSON(item.Timing) != asJSON(current) {
			t.Errorf("%s: stored timing = %s, want %s", name, asJSON(item.Timing), asJSON(current))
		}
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItemTiming(ctx, f.item.ID, current)
	}); err != nil {
		t.Fatalf("unchanged timing write: %v", err)
	}
	assertUnwritten("unchanged timing write")

	rebuilt := f.item
	rebuilt.Timing = domain.TimingSummary{}
	for name, replay := range map[string]domain.AttentionItem{"zero timing": rebuilt, "stale timing": f.item} {
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, replay) }); err != nil {
			t.Fatalf("same-version replay with %s: %v", name, err)
		}
		assertUnwritten("same-version replay with " + name)
	}

	changed := rebuilt
	changed.Reason = "changed without a version bump"
	err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, changed) })
	if !errors.Is(err, store.ErrStaleWrite) {
		t.Fatalf("same-version changed body error = %v, want ErrStaleWrite", err)
	}
	assertUnwritten("refused same-version change")

	for _, timing := range []domain.TimingSummary{f.item.Timing, {}} {
		previous, _ := read()
		next := f.item
		next.ItemVersion = previous.ItemVersion + 1
		next.Timing = timing
		version := next.ItemVersion
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionItem(ctx, next) }); err != nil {
			t.Fatalf("transition to version %d: %v", version, err)
		}
		item, _ := read()
		if item.ItemVersion != version {
			t.Fatalf("after transition: item_version = %d, want %d", item.ItemVersion, version)
		}
		if asJSON(item.Timing) != asJSON(current) {
			t.Errorf("transition to version %d overwrote timing: %s, want %s",
				version, asJSON(item.Timing), asJSON(current))
		}
	}

	err = s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAttentionItemTiming(ctx, "item-missing", current)
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("timing write on a missing item = %v, want ErrNotFound", err)
	}
}

func TestAttentionItemTimingWriteKeepsStoredDerivedFields(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	f := newFixtures(t)
	seedItem(t, s, &f)
	record := func() domain.AttentionItem {
		t.Helper()
		var item domain.AttentionItem
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			item, err = tx.GetAttentionItemRecord(ctx, f.item.ID)
			return err
		}); err != nil {
			t.Fatalf("GetAttentionItemRecord: %v", err)
		}
		return item
	}

	before := record()
	renamed := domain.DisplayName{Text: "Renamed under the item", Source: domain.DisplayNameSourceSpecification}
	if before.DisplayNames == nil || before.DisplayNames.Task == renamed {
		t.Fatalf("fixture: stored task name = %+v, want one the rename changes", before.DisplayNames)
	}
	second := domain.AttentionDelivery{
		ItemID: f.item.ID, DeviceID: f.delivery.DeviceID, Channel: f.delivery.Channel,
		Attempt: f.delivery.Attempt + 1, SubmittedAt: f.delivery.SubmittedAt.Add(time.Hour),
		Status: domain.DeliverySubmitted,
	}
	timing := domain.TimingAggregates([]domain.AttentionDelivery{f.delivery, second})
	if reflect.DeepEqual(timing, before.Timing) {
		t.Fatal("fixture: the second delivery must change the timing summary")
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.SetTaskName(ctx, f.run.TaskID, renamed); err != nil {
			return err
		}
		return tx.PutAttentionItemTiming(ctx, f.item.ID, timing)
	}); err != nil {
		t.Fatalf("rename then timing write: %v", err)
	}

	after := record()
	if !reflect.DeepEqual(after.Timing, timing) {
		t.Fatalf("stored timing = %+v, want %+v", after.Timing, timing)
	}
	want := before
	want.Timing = timing
	if !reflect.DeepEqual(after, want) {
		t.Errorf("timing write changed more than timing in the stored record:\n got %+v\nwant %+v", after, want)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(ctx, f.item.ID)
		if err == nil && item.DisplayNames.Task != renamed {
			t.Errorf("projected task name = %+v, want %+v", item.DisplayNames.Task, renamed)
		}
		return err
	}); err != nil {
		t.Fatalf("GetAttentionItem: %v", err)
	}
}

func TestDeliveryLifecycleForwardOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	f := newFixtures(t)

	submitted := domain.AttentionDelivery{
		ItemID: f.delivery.ItemID, DeviceID: f.delivery.DeviceID,
		Channel: f.delivery.Channel, Attempt: f.delivery.Attempt,
		SubmittedAt: f.delivery.SubmittedAt, Status: domain.DeliverySubmitted,
	}
	err := s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutConversation(ctx, f.conversation); err != nil {
			return err
		}
		if err := f.putItem(ctx, tx); err != nil {
			return err
		}
		return tx.PutAttentionDelivery(ctx, submitted)
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionDelivery(ctx, f.delivery) }); err != nil {
		t.Fatalf("advance to opened: %v", err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionDelivery(ctx, f.delivery) }); err != nil {
		t.Fatalf("identical replay errored, want silent convergence: %v", err)
	}
	err = s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionDelivery(ctx, submitted) })
	if !errors.Is(err, store.ErrStaleWrite) {
		t.Fatalf("regression error = %v, want ErrStaleWrite", err)
	}
	s2 := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	err = s2.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutConversation(ctx, f.conversation); err != nil {
			return err
		}
		if err := f.putItem(ctx, tx); err != nil {
			return err
		}
		return tx.PutAttentionDelivery(ctx, submitted)
	})
	if err != nil {
		t.Fatalf("seed second store: %v", err)
	}
	shifted := f.delivery
	shifted.SubmittedAt = f.delivery.SubmittedAt.Add(time.Second)
	err = s2.Write(ctx, func(tx *store.WriteTx) error { return tx.PutAttentionDelivery(ctx, shifted) })
	if !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("receipt rewrite error = %v, want ErrImmutableConflict", err)
	}
}

func TestResolvedPolicyDigestMatchesRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	f := newFixtures(t)

	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutRun(ctx, f.run) }); err != nil {
		t.Fatalf("seed: %v", err)
	}

	forged := f.policy
	forged.Digest = "sha256:policy-other"
	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutResolvedPolicy(ctx, forged) }); !errors.Is(err, domain.ErrPolicyDigestMismatch) {
		t.Fatalf("forged policy digest error = %v, want ErrPolicyDigestMismatch", err)
	}

	otherContent, err := domain.NewResolvedPolicy(f.policy.RunID, []domain.PolicyKey{{
		Key: "rein", Value: "loose",
		Provenance: domain.KeyProvenance{Source: domain.ProvenanceOverride, Digest: "sha256:override"},
	}})
	if err != nil {
		t.Fatalf("NewResolvedPolicy: %v", err)
	}
	err = s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutResolvedPolicy(ctx, otherContent) })
	if err == nil || errors.Is(err, domain.ErrPolicyDigestMismatch) {
		t.Fatalf("authentic wrong-run policy error = %v, want the store run-binding rejection", err)
	}

	if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.PutResolvedPolicy(ctx, f.policy) }); err != nil {
		t.Fatalf("matching policy digest rejected: %v", err)
	}
}

func TestGetNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		_, err := tx.GetRun(ctx, "no-such-run")
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetRun error = %v, want ErrNotFound", err)
	}
}

func TestForeignKeysEnforced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixtures(t)

	cases := []struct {
		name string
		put  func(tx *store.WriteTx) error
	}{
		{"delivery without item", func(tx *store.WriteTx) error {
			return tx.PutAttentionDelivery(ctx, f.delivery)
		}},
		{"finding without run", func(tx *store.WriteTx) error {
			return tx.PutFinding(ctx, f.finding)
		}},
		{"classification without finding", func(tx *store.WriteTx) error {
			return tx.PutClassification(ctx, f.class)
		}},
		{"policy without run", func(tx *store.WriteTx) error {
			return tx.PutResolvedPolicy(ctx, f.policy)
		}},
		{"item with dangling conversation", func(tx *store.WriteTx) error {
			return f.putItem(ctx, tx)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t, store.Options{ApprovedRecipes: approvedFixtureRecipes()})
			before, err := s.ServerState(ctx)
			if err != nil {
				t.Fatalf("ServerState: %v", err)
			}
			if err := s.Write(ctx, tc.put); err == nil {
				t.Fatal("orphaning write succeeded, want foreign-key failure")
			}
			after, err := s.ServerState(ctx)
			if err != nil {
				t.Fatalf("ServerState: %v", err)
			}
			if after.Revision != before.Revision {
				t.Fatalf("failed Write moved revision %d -> %d, want rollback", before.Revision, after.Revision)
			}
		})
	}
}

func TestDecisionInstantsSurviveReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := tempDBPath(t)
	opts := store.Options{ApprovedRecipes: approvedFixtureRecipes()}
	f := newFixtures(t)

	decidedAt := f.delivery.OpenedAt.Add(2 * time.Hour)
	concluded := f.item
	concluded.ItemVersion = 2
	concluded.Status = domain.StatusDismissed
	concluded, err := concluded.WithDecidedAt(decidedAt)
	if err != nil {
		t.Fatalf("WithDecidedAt: %v", err)
	}

	s := storetest.Open(t, path, opts)
	err = s.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutRun(ctx, f.run); err != nil {
			return err
		}
		if err := tx.PutConversation(ctx, f.conversation); err != nil {
			return err
		}
		if err := tx.PutAgentInvocation(ctx, f.invocation); err != nil {
			return err
		}
		if err := tx.PutArtifact(ctx, f.artifact); err != nil {
			return err
		}
		if err := f.putItem(ctx, tx); err != nil {
			return err
		}
		if err := tx.PutAttentionDelivery(ctx, f.delivery); err != nil {
			return err
		}
		concluded = domaintest.MustConclude(concluded)
		return tx.PutAttentionItem(ctx, concluded)
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened := openStoreAt(t, path, opts)
	err = reopened.Read(ctx, func(tx *store.ReadTx) error {
		item, err := tx.GetAttentionItem(ctx, f.item.ID)
		if err != nil {
			return err
		}
		if item.DecidedAt == nil || !item.DecidedAt.Equal(decidedAt) {
			t.Fatalf("reopened decided_at = %v, want %v", item.DecidedAt, decidedAt)
		}
		delivery, err := tx.GetAttentionDelivery(ctx, f.delivery.ItemID, f.delivery.DeviceID, f.delivery.Channel, f.delivery.Attempt)
		if err != nil {
			return err
		}
		if delivery.OpenedAt == nil || !delivery.OpenedAt.Equal(*f.delivery.OpenedAt) {
			t.Fatalf("reopened opened_at = %v, want %v", delivery.OpenedAt, f.delivery.OpenedAt)
		}
		if got := item.DecidedAt.Sub(*delivery.OpenedAt); got != 2*time.Hour {
			t.Fatalf("open-to-decision from durable state = %v, want 2h", got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
}
