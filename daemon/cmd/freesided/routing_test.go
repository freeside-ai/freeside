package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type routingFixture struct {
	dbPath, checkout, commit string
	revision                 domain.Digest
	tree                     agenttree.Tree
}

func newRoutingFixture(t *testing.T) routingFixture {
	t.Helper()
	f := newAuthAdoptFixture(t)
	report, patch, err := f.run(t, f.args())
	if err != nil {
		t.Fatalf("auth adopt: %v", err)
	}
	checkout, commit := commitAdoptedPatch(t, patch)
	return routingFixture{
		dbPath: f.dbPath, checkout: checkout, commit: commit, revision: report.LineupRevision,
		tree: loadAdoptedPatch(t, patch),
	}
}

func (f routingFixture) lineup(t *testing.T, role domain.RoleName) domain.TaskLineSelection {
	t.Helper()
	for _, line := range f.tree.Lineup {
		if line.Key == string(role) {
			return line.Selection.TaskLineSelection()
		}
	}
	t.Fatalf("lineup binds no %s", role)
	return domain.TaskLineSelection{}
}

func (f routingFixture) set(ctx context.Context, args ...string) (string, error) {
	return runRouting(ctx, append([]string{
		"set", "-db", f.dbPath, "-agent-tree", f.checkout, "-agent-tree-commit", f.commit,
	}, args...)...)
}

func runRouting(ctx context.Context, args ...string) (string, error) {
	var stdout bytes.Buffer
	err := runRoutingCommand(ctx, args, &stdout, io.Discard)
	return stdout.String(), err
}

func decodeRoutingSet(t *testing.T, output string) routingSetResult {
	t.Helper()
	var result routingSetResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("decode %q: %v", output, err)
	}
	return result
}

func TestRoutingCommandRefusals(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const commit = "0123456789012345678901234567890123456789"
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no verb":    {nil, "usage: freesided routing"},
		"bad verb":   {[]string{"clear"}, "unknown routing command"},
		"no db":      {[]string{"set", "-agent-tree", "/tree", "-agent-tree-commit", commit, "-order", "implementer=a"}, "-db is required"},
		"no tree":    {[]string{"set", "-db", "x", "-agent-tree-commit", commit, "-order", "implementer=a"}, "-agent-tree is required"},
		"relative":   {[]string{"set", "-db", "x", "-agent-tree", "tree", "-agent-tree-commit", commit, "-order", "implementer=a"}, "absolute path"},
		"no commit":  {[]string{"set", "-db", "x", "-agent-tree", "/tree", "-order", "implementer=a"}, "-agent-tree-commit is required"},
		"no order":   {[]string{"set", "-db", "x", "-agent-tree", "/tree", "-agent-tree-commit", commit}, "-order is required"},
		"bad order":  {[]string{"set", "-db", "x", "-order", "implementer"}, "want role=enrollment1,enrollment2"},
		"no agents":  {[]string{"set", "-db", "x", "-order", "implementer="}, "want role=enrollment1,enrollment2"},
		"empty id":   {[]string{"set", "-db", "x", "-order", "implementer=a,,b"}, "no empty enrollment id"},
		"set extra":  {[]string{"set", "-db", "x", "-agent-tree", "/tree", "-agent-tree-commit", commit, "-order", "implementer=a", "extra"}, "unexpected positional"},
		"show no db": {[]string{"show"}, "-db is required"},
		"show extra": {[]string{"show", "-db", "x", "extra"}, "unexpected positional"},
	} {
		if _, err := runRouting(ctx, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestRoutingUsesRunningDaemonStore(t *testing.T) {
	t.Parallel()
	f := newRoutingFixture(t)
	enrollment := string(f.lineup(t, domain.RoleImplementer).EnrollmentID)
	dbPath := f.dbPath
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral, DBPath: dbPath, ListenAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.WithValue(t.Context(), directStoreOpenerKey{}, directStoreOpener(
		func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
			return nil, errors.New("unexpected direct store open")
		}))

	output, err := f.set(ctx, "-order", "implementer="+enrollment)
	if err != nil {
		t.Fatal(err)
	}
	if result := decodeRoutingSet(t, output); !result.Recorded || result.Policy.Revision != 1 {
		t.Fatalf("set = %+v", result)
	}
	output, err = f.set(ctx, "-order", "implementer="+enrollment)
	if err != nil {
		t.Fatal(err)
	}
	if repeat := decodeRoutingSet(t, output); repeat.Recorded || repeat.Policy.Revision != 1 {
		t.Fatalf("repeat = %+v", repeat)
	}
	if _, err := f.set(ctx, "-order", "implementer=not-enrolled/claude_code"); err == nil ||
		!strings.Contains(err.Error(), "role implementer enrollment 1") || strings.Contains(err.Error(), "not-enrolled") {
		t.Fatalf("forwarded refusal = %v", err)
	}
	output, err = runRouting(ctx, "show", "-db", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var current domain.RoutingPolicy
	if err := json.Unmarshal([]byte(output), &current); err != nil {
		t.Fatalf("decode %q: %v", output, err)
	}
	if current.Revision != 1 {
		t.Fatalf("show = %+v", current)
	}
	output, err = runRouting(ctx, "show", "-db", dbPath, "-revisions")
	if err != nil {
		t.Fatal(err)
	}
	var revisions []domain.RoutingPolicy
	if err := json.Unmarshal([]byte(output), &revisions); err != nil || len(revisions) != 1 {
		t.Fatalf("show -revisions = %q, %v", output, err)
	}
	if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		policy, err := tx.CurrentRoutingPolicy(t.Context())
		if err == nil && policy.Revision != 1 {
			t.Errorf("running daemon store revision = %d, want 1", policy.Revision)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
