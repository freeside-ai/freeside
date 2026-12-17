package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const moveProject domain.ProjectID = "project-widgets"

var (
	moveAt        = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	plainRecipe   = []byte(`{"commands":[["/usr/bin/make","test"]],"capture":"none"}`)
	historyRecipe = []byte(`{"commands":[{"argv":["bash","scripts/check-commit-messages.sh"],"room":"project_image","history":true}],"capture":"none"}`)
)

type moveFixture struct {
	move       *cordonedModeMove
	classErr   error
	roleWaits  []string
	recipe     []byte
	recipeErr  error
	recipeRead int
	tip        string
}

func newMoveFixture(t *testing.T, sections map[domain.ProjectSettingsSection]string) *moveFixture {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		for _, section := range domain.AllProjectSettingsSections {
			value, ok := sections[section]
			if !ok {
				continue
			}
			if _, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
				ProjectID: moveProject, Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
			}, moveAt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f := &moveFixture{recipe: plainRecipe, tip: strings.Repeat("1", 40)}
	f.move = &cordonedModeMove{
		store: st, project: moveProject, authority: StoredProjectAuthority,
		classProof: func(context.Context) error { return f.classErr },
		roles:      func(context.Context) []string { return f.roleWaits },
		observeTip: func(context.Context, engine.ProjectAuthority) (string, error) { return f.tip, nil },
		readRecipe: func(context.Context, engine.ProjectAuthority, string) ([]byte, error) {
			f.recipeRead++
			return f.recipe, f.recipeErr
		},
		now:    func() time.Time { return moveAt },
		logger: slog.New(slog.DiscardHandler),
	}
	return f
}

func imageProjectSections(recipe []byte) map[domain.ProjectSettingsSection]string {
	return map[domain.ProjectSettingsSection]string{
		domain.ProjectSectionRepository:     `{"repo":"acme/widgets","repository_id":42,"base_ref":"main"}`,
		domain.ProjectSectionAllowedPaths:   `["src/**"]`,
		domain.ProjectSectionApprovedRecipe: fmt.Sprintf("%q", verify.RecipeDigest(recipe)),
		domain.ProjectSectionAgentImage:     `"registry.local/agent@sha256:` + strings.Repeat("a", 64) + `"`,
	}
}

func (f *moveFixture) evaluate(t *testing.T) (domain.ProjectCordonedMode, engine.ProjectAuthority) {
	t.Helper()
	if err := f.move.evaluate(t.Context()); err != nil {
		t.Fatal(err)
	}
	var (
		mode      domain.ProjectCordonedMode
		authority engine.ProjectAuthority
	)
	if err := f.move.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		if mode, _, err = tx.ProjectCordonedMode(t.Context(), moveProject); err != nil {
			return err
		}
		authority, err = StoredProjectAuthority(t.Context(), tx, moveProject)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return mode, authority
}

func TestCordonedModeMoveWaitsOnEachUnprovedCondition(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*moveFixture)
		want  []string
	}{
		{
			name:  "no class proof on the daemon's host",
			setup: func(f *moveFixture) { f.classErr = errors.New("no conformance record") },
			want:  []string{"cordoned_host_process class on the daemon's host: no conformance record"},
		},
		{
			name: "uncovered roles",
			setup: func(f *moveFixture) {
				f.roleWaits = []string{"the specifier's cordoned launch: no record", "the reviewer's cordoned launch: no record"}
			},
			want: []string{"the specifier's cordoned launch", "the reviewer's cordoned launch"},
		},
		{
			name:  "a history command in the recipe",
			setup: func(f *moveFixture) { f.recipe = historyRecipe },
			want:  []string{"history command", "#4003"},
		},
		{
			name:  "a tip recipe that doesn't parse",
			setup: func(f *moveFixture) { f.recipe = []byte(`not-json`) },
			want:  []string{"doesn't parse"},
		},
		{
			name:  "an unreadable tip recipe",
			setup: func(f *moveFixture) { f.recipeErr = errors.New("fetch refused") },
			want:  []string{"can't be read: fetch refused"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			approved := plainRecipe
			if strings.Contains(tc.name, "history") {
				approved = historyRecipe
			}
			f := newMoveFixture(t, imageProjectSections(approved))
			tc.setup(f)
			mode, authority := f.evaluate(t)
			if mode.Moved() || authority.MovedToCordoned {
				t.Fatalf("moved with a condition unmet: %+v, authority moved %t", mode, authority.MovedToCordoned)
			}
			for _, want := range tc.want {
				if !strings.Contains(mode.WaitingOn, want) {
					t.Errorf("waiting on %q, want it to name %q", mode.WaitingOn, want)
				}
			}
		})
	}
}

func TestCordonedModeMoveReadsTheRecipeAgainOnlyWhenTheTipMoves(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t, imageProjectSections(plainRecipe))
	f.roleWaits = []string{"the remediator's cordoned launch: no record"}
	for range 2 {
		if mode, _ := f.evaluate(t); mode.Moved() {
			t.Fatalf("moved with a role unproved: %+v", mode)
		}
	}
	if f.recipeRead != 1 {
		t.Fatalf("read the recipe %d times at one tip, want once", f.recipeRead)
	}
	f.roleWaits, f.tip, f.recipe = nil, strings.Repeat("2", 40), historyRecipe
	mode, authority := f.evaluate(t)
	if mode.Moved() || authority.MovedToCordoned {
		t.Fatalf("moved on a recipe read at an earlier tip: %+v", mode)
	}
	if !strings.Contains(mode.WaitingOn, "history command") {
		t.Fatalf("waiting on %q, want the new tip's history wait", mode.WaitingOn)
	}
}

func TestCordonedModeMoveDoesNotWaitForApprovedRecipeDigestMatch(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t, imageProjectSections(plainRecipe))
	f.recipe = []byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}`)
	mode, authority := f.evaluate(t)
	if !mode.Moved() || !authority.MovedToCordoned {
		t.Fatalf("moved = %+v, authority moved %t; want moved when tip recipe differs from approved_recipe",
			mode, authority.MovedToCordoned)
	}
}

func TestCordonedModeMoveMovesACoveredProjectAndNeverUndoesIt(t *testing.T) {
	t.Parallel()
	f := newMoveFixture(t, imageProjectSections(plainRecipe))
	f.classErr = errors.New("no conformance record")
	if mode, _ := f.evaluate(t); mode.Moved() {
		t.Fatalf("moved without a class proof: %+v", mode)
	}
	f.classErr = nil
	mode, authority := f.evaluate(t)
	if !mode.Moved() || !mode.MovedAt.Equal(moveAt) || !authority.MovedToCordoned || !authority.MovedAt.Equal(moveAt) {
		t.Fatalf("a covered project: %+v, authority %+v; want moved at %s", mode, authority, moveAt)
	}
	f.classErr, f.roleWaits = errors.New("a new CLI build"), []string{"the reviewer's cordoned launch: lapsed"}
	f.move.now = func() time.Time { return moveAt.Add(time.Hour) }
	mode, authority = f.evaluate(t)
	if !mode.Moved() || !mode.MovedAt.Equal(moveAt) || mode.WaitingOn != "" || !authority.MovedToCordoned {
		t.Fatalf("after its proofs lapsed: %+v, authority moved %t; want the move kept", mode, authority.MovedToCordoned)
	}
}

func TestCordonedModeMoveSkipsAWardModeProject(t *testing.T) {
	t.Parallel()
	sections := imageProjectSections(plainRecipe)
	sections[domain.ProjectSectionExecutionMode] = `"ward"`
	f := newMoveFixture(t, sections)
	if err := f.move.evaluate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.move.store.Read(t.Context(), func(tx *store.ReadTx) error {
		mode, found, err := tx.ProjectCordonedMode(t.Context(), moveProject)
		if found {
			t.Errorf("a ward-mode project was evaluated: %+v", mode)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if f.recipeRead != 0 {
		t.Fatalf("read the recipe of a ward-mode project %d times", f.recipeRead)
	}
}

func TestCordonedModeMoveMovesANoImageProjectWithoutReadingTheRecipe(t *testing.T) {
	t.Parallel()
	digest := verify.RecipeDigest(plainRecipe)
	f := newMoveFixture(t, map[domain.ProjectSettingsSection]string{
		domain.ProjectSectionRepository:     `{"repo":"acme/widgets","repository_id":42,"base_ref":"main"}`,
		domain.ProjectSectionAllowedPaths:   `["src/**"]`,
		domain.ProjectSectionApprovedRecipe: fmt.Sprintf("%q", digest),
		domain.ProjectSectionRecipeBinding: fmt.Sprintf(
			`{"repository":"acme/widgets","repository_id":42,"commit_sha":%q,"recipe_digest":%q}`,
			strings.Repeat("c", 40), digest),
	})
	f.recipeErr = errors.New("the recipe was read")
	mode, authority := f.evaluate(t)
	if !mode.Moved() || !authority.MovedToCordoned || authority.RecipeBinding == nil {
		t.Fatalf("a covered no-image project: %+v, authority %+v; want moved", mode, authority)
	}
	if f.recipeRead != 0 {
		t.Fatalf("read the recipe of a no-image project %d times", f.recipeRead)
	}
}

func TestCordonedModeMoveAcceptsOnlyAReviewerWithACordonedReviewLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		client  domain.HarnessClientKind
		clis    cordonedReviewCLIs
		want    error
		refused bool
	}{
		{name: "claude without a Codex pin", client: domain.HarnessClientClaudeCode},
		{name: "claude with a Codex pin", client: domain.HarnessClientClaudeCode, clis: cordonedReviewCLIs{codex: true}},
		{name: "codex with a pinned CLI", client: domain.HarnessClientCodexCLI, clis: cordonedReviewCLIs{codex: true}},
		{name: "codex without a pinned CLI", client: domain.HarnessClientCodexCLI, want: errNoCordonedCodexCLI, refused: true},
		{name: "antigravity with a pinned CLI", client: domain.HarnessClientAntigravityCLI, clis: cordonedReviewCLIs{antigravity: true}},
		{
			name: "antigravity without a pinned CLI", client: domain.HarnessClientAntigravityCLI,
			clis: cordonedReviewCLIs{codex: true}, want: errNoCordonedAntigravityCLI, refused: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := reviewerHasCordonedLaunch(mustRoutedReviewProvider(tc.client), tc.clis)
			if !tc.refused {
				if err != nil {
					t.Fatalf("refused a reviewer with a cordoned launch: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted a reviewer with no cordoned launch")
			}
			if !strings.Contains(err.Error(), string(tc.client)) || strings.Contains(err.Error(), "#4422") {
				t.Fatalf("reason %q: want the harness client named and no #4422", err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("reason %v: want %v", err, tc.want)
			}
		})
	}
}
