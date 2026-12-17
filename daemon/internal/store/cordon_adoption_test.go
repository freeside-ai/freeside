package store_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func appendCordonAdoptionPolicy(t *testing.T, s *store.Store, digest string) {
	t.Helper()
	value, err := json.Marshal(domain.CordonSettings{
		Projects: "/projects", AgentCLI: "/opt/claude", AgentCLISHA256: strings.Repeat(digest, 64),
		AdoptVendorUpdates: []domain.AgentVendor{domain.AgentVendorClaude},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AppendInstanceSettingsRevision(t.Context(), domain.InstanceSettingsInput{
			Section: domain.InstanceSectionCordon, Value: value, SetBy: "owner",
		}, admissionEpoch)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCordonAdoptionHoldsNewWorkUntilItEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openSettingsStore(t)
	appendCordonAdoptionPolicy(t, s, "a")
	candidate := domain.CordonAdoptionCandidate{
		Vendor: domain.AgentVendorClaude, Prior: domain.CordonPin{Path: "/opt/claude", SHA256: strings.Repeat("a", 64)},
		ProposedPath: "/opt/claude-2", ProposedSHA256: strings.Repeat("b", 64),
		PolicyRevision: 1, SourceRevision: 1, DaemonBuild: domain.Digest("sha256:" + strings.Repeat("d", 64)),
	}
	current, err := domain.NewCordonAdoption(candidate, admissionEpoch)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) (err error) {
		current, err = tx.AddCordonAdoption(ctx, current)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	requireOpen := func(want error) {
		t.Helper()
		if err := s.Read(ctx, func(tx *store.ReadTx) error { return tx.RequireNewWorkOpen(ctx) }); !errors.Is(err, want) {
			t.Errorf("%s: new work = %v, want %v", current.State, err, want)
		}
	}
	move := func(next domain.CordonAdoptionState, change func(*domain.CordonAdoption)) {
		t.Helper()
		to, err := current.Move(next, "", "", current.UpdatedAt.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		change(&to)
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.MoveCordonAdoption(ctx, current, to) }); err != nil {
			t.Fatal(err)
		}
		stale := current
		if err := s.Write(ctx, func(tx *store.WriteTx) error { return tx.MoveCordonAdoption(ctx, stale, to) }); !errors.Is(err, store.ErrCordonAdoptionMoved) {
			t.Errorf("a second move from %s = %v, want ErrCordonAdoptionMoved", stale.State, err)
		}
		current = to
	}

	requireOpen(nil)
	move(domain.CordonAdoptionDraining, func(a *domain.CordonAdoption) {
		a.PriorVersion, a.ProposedVersion = &domain.CLIVersion{Major: 2}, &domain.CLIVersion{Major: 2, Patch: 1}
		a.ConfigurationDigest, a.ProvedAt = candidate.DaemonBuild, &a.UpdatedAt
	})
	requireOpen(store.ErrUpdateDrainInForce)
	requireOpen(store.ErrCordonAdoptionInForce)
	appendCordonAdoptionPolicy(t, s, "b")
	move(domain.CordonAdoptionCommitted, func(a *domain.CordonAdoption) { a.ActivatedRevision = 2 })
	requireOpen(store.ErrCordonAdoptionInForce)
	move(domain.CordonAdoptionServing, func(*domain.CordonAdoption) {})
	requireOpen(nil)

	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		if floor, found, err := tx.CordonVersionFloor(ctx, domain.AgentVendorClaude); err != nil || !found || floor.String() != "2.0.1" {
			t.Errorf("version floor = %v, %v, %v; want 2.0.1", floor, found, err)
		}
		if _, found, err := tx.CordonVersionFloor(ctx, domain.AgentVendorCodex); err != nil || found {
			t.Errorf("codex floor found = %v, %v; want none", found, err)
		}
		policy, found, err := tx.CordonAdoptionPolicy(ctx)
		if err != nil || !found || policy.Revision != 1 || policy.SettingsRevision != 2 {
			t.Errorf("policy = %+v, %v, %v; want the owner's revision 1 on settings 2", policy, found, err)
		}
		stored, found, err := tx.CordonAdoptionFor(ctx, candidate)
		if err != nil || !found || stored.State != domain.CordonAdoptionServing || *stored.ProposedVersion != *current.ProposedVersion {
			t.Errorf("stored adoption = %+v, %v, %v; want the serving one", stored, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
