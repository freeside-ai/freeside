package daemoncompose

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	cp "github.com/freeside-ai/freeside/daemon/internal/cleanupprojection"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const trackerText = "Intro stays.\n\n## Status\n\n\x60\x60\x60mermaid\nflowchart LR\n    i17[\"#17 Work\"]\n    i20[\"#20 Next\"]\n    i21[\"#21 Stacked\"]\n    i17 ==> i20\n    i17 ==> i21\n    classDef startable stroke:#15803d,stroke-width:3px\n    class i17 startable\n\x60\x60\x60\n\n- **Startable now:** #17.\n\n## Units\n\n- [ ] #17\n- [ ] #20\n- [ ] #21\n"

func newTrackerWorld(t *testing.T) *cleanupWorld {
	t.Helper()
	if err := cp.Supported(); err != nil {
		if os.Getenv("DAEMON_TEST_SANDBOX") == "0" && !errors.Is(err, cp.ErrUnsupported) {
			t.Fatal(err)
		}
		t.Skip("the pinned tracker evaluator doesn't run on this host:", err)
	}
	w := newCleanupWorld(t, cleanupRules(t, "freeside.json"))
	w.pulls[30] = &cleanupPull{head: servedTipA, headRef: "child", base: "change", repo: 42}
	w.issues = map[int]*cleanupIssue{
		17: {state: "closed", reason: "COMPLETED", closer: "merge"},
		20: {state: "open", body: "### Dependencies\n\n- starts-after #17\n"},
		21: {state: "open", body: "### Dependencies\n\n- stacked-on PR #19: change\n", child: 30},
		50: {state: "open", tracker: true, body: trackerText},
	}
	w.closing = []int{17}
	return w
}

func changedLines(before, after string) []string {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	if len(a) != len(b) {
		return []string{"line count"}
	}
	var out []string
	for i := range a {
		if a[i] != b[i] {
			out = append(out, strings.TrimSpace(b[i]))
		}
	}
	return out
}

func (w *cleanupWorld) body(n int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.issues[n].body
}

var refreshedLines = []string{`i17[["#17 Work"]]`, "class i20,i21 startable", "- **Startable now:** #20, #21.", "- [x] #17"}

func TestTrackerCleanupRefreshesEveryOpenTracker(t *testing.T) {
	t.Parallel()
	w := newTrackerWorld(t)
	other := strings.Replace(trackerText, "Intro stays.", "Second tracker.", 1)
	w.issues[51] = &cleanupIssue{state: "open", tracker: true, body: other}
	w.issues[52] = &cleanupIssue{state: "closed", tracker: true, body: trackerText}
	w.issues[53] = &cleanupIssue{state: "open", tracker: true, body: "Mentions #17 with no units."}
	v := w.clean()
	w.expect(v, 1, 0, map[string]string{"19": "incomplete", "retarget_pr 30": "confirmed", "remove_branch refs/heads/change": "confirmed", "edit_tracker 50": "confirmed", "edit_tracker 51": "confirmed", "edit_tracker 52": "", "edit_tracker 53": "waiting the tracker's unit list can't be read"})
	for n, before := range map[int]string{50: trackerText, 51: other} {
		if got := changedLines(before, w.body(n)); !slices.Equal(got, refreshedLines) {
			t.Fatal(n, got)
		}
	}
	if w.body(52) != trackerText || w.issues[20].state != "open" {
		t.Fatal("changed work it doesn't own")
	}
	for _, o := range v.RepositoryCleanup[0].Obligations {
		if o.Tracker == 50 && !slices.Equal(o.Unblocked, []string{"owner/repo#20", "owner/repo#21"}) {
			t.Fatal(o.Unblocked)
		}
	}
	w.issues[53].state = "closed"
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", "edit_tracker 53": "unneeded the tracker is no longer open"})
	if got := w.sent(); !slices.Equal(got, []string{"pulls/30", "issues/50", "issues/51"}) {
		t.Fatal(got)
	}
}

func TestTrackerCleanupWaitsForClosure(t *testing.T) {
	t.Parallel()
	const tracker = "edit_tracker 50"
	w := newTrackerWorld(t)
	*w.issues[17] = cleanupIssue{state: "open"}
	w.expect(w.clean(), 1, 0, map[string]string{"19": "incomplete", "remove_branch refs/heads/change": "confirmed", tracker: "waiting closing issue #17 is still open"})
	*w.issues[17] = cleanupIssue{state: "closed", reason: "NOT_PLANNED"}
	w.expect(w.clean(), 1, 0, map[string]string{tracker: "waiting closing issue #17 is closed but not completed"})
	w.closing = []int{17, 20}
	w.expect(w.clean(), 1, 0, map[string]string{tracker: "held the closing issues changed"})
	if w.body(50) != trackerText {
		t.Fatal("refreshed before the unit merged")
	}
	w.closing = []int{17}
	*w.issues[17] = cleanupIssue{state: "closed", reason: "COMPLETED", closer: "merge"}
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", tracker: "confirmed"})
}

func TestTrackerCleanupHoldsForUnconfirmedRetarget(t *testing.T) {
	t.Parallel()
	w := newTrackerWorld(t)
	w.onWrite = func(rw http.ResponseWriter, _ *http.Request, _ func()) bool {
		http.Error(rw, "{}", http.StatusUnprocessableEntity)
		return true
	}
	v, err := w.pass()
	if err == nil {
		t.Fatal("hid the refused retarget")
	}
	w.expect(v, 3, 1, map[string]string{"retarget_pr 30": "uncertain", "remove_branch refs/heads/change": "waiting", "edit_tracker 50": "waiting the tracker's inputs can't be settled"})
	if w.body(50) != trackerText || w.tip("change") == "" || len(w.sent()) != 1 {
		t.Fatal("went past an unconfirmed retarget", w.sent())
	}
	w.onWrite = nil
	w.pulls[30].base = "main"
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", "retarget_pr 30": "confirmed", "edit_tracker 50": "confirmed"})
	if got := w.sent(); !slices.Equal(got, []string{"pulls/30", "issues/50"}) {
		t.Fatal(got)
	}
}

func TestTrackerCleanupNeedsTheStackOnItsBase(t *testing.T) {
	t.Parallel()
	elsewhere := func(w *cleanupWorld) {
		w.pulls[22] = &cleanupPull{head: servedTipA, headRef: "mid", base: "change", repo: 42, closed: true, merge: servedTipA}
		w.pulls[30].base = "main"
		w.issues[21].body = "### Dependencies\n\n- stacked-on PR #22: mid\n"
	}
	for name, c := range map[string]struct {
		change  func(*cleanupWorld)
		settled bool
	}{
		"parent merged elsewhere": {elsewhere, false},
		"parent reached the base later": {func(w *cleanupWorld) {
			elsewhere(w)
			w.common = servedTipA
		}, true},
		"child elsewhere": {func(w *cleanupWorld) { w.pulls[30].base = "other" }, false},
		"two pulls elsewhere": {func(w *cleanupWorld) {
			w.pulls[30].base = "other"
			w.issues[21].others = []string{"third"}
		}, false},
		"child on the base with a pull above it": {func(w *cleanupWorld) {
			w.pulls[30].base = "main"
			w.issues[21].others = []string{"child"}
		}, true},
		"unrelated pull on a kept branch": {func(w *cleanupWorld) {
			w.protected = true
			w.pulls[30].base = "main"
			w.pulls[40] = &cleanupPull{head: servedTipA, headRef: "unrelated", base: "change", repo: 42}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newTrackerWorld(t)
			c.change(w)
			unfinished, want := 1, map[string]string{"19": "incomplete", "edit_tracker 50": "waiting the tracker's inputs can't be settled"}
			if c.settled {
				unfinished, want = 0, map[string]string{"19": "complete", "edit_tracker 50": "confirmed"}
			}
			w.expect(w.clean(), unfinished, 0, want)
			if (w.body(50) == trackerText) == c.settled {
				t.Fatal("wrong tracker text", w.sent())
			}
		})
	}
}

func TestTrackerCleanupReadsAnOpenStack(t *testing.T) {
	t.Parallel()
	for target, startable := range map[string]bool{"mid": true, "other": false} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			w := newTrackerWorld(t)
			w.pulls[22] = &cleanupPull{head: servedTipA, headRef: "mid", base: "main", repo: 42}
			w.pulls[30].base = target
			w.issues[21].body = "### Dependencies\n\n- stacked-on PR #22: mid\n"
			w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", "edit_tracker 50": "confirmed"})
			_, after, _ := strings.Cut(w.body(50), "**Startable now:**")
			if now, _, _ := strings.Cut(after, "\n"); strings.Contains(now, "#21") != startable {
				t.Fatal(now)
			}
		})
	}
}

func TestTrackerCleanupWaitsForEveryRetarget(t *testing.T) {
	t.Parallel()
	w := newTrackerWorld(t)
	w.pulls[22] = &cleanupPull{head: servedTipA, headRef: "mid", base: "main", repo: 42, closed: true, merge: servedTipA}
	w.pulls[30].base = "mid"
	w.issues[21].body, w.issues[21].child = "### Dependencies\n\n- stacked-on PR #22: mid\n", 0
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", "22": "complete", "retarget_pr 30": "confirmed"})
	if got := w.sent(); len(got) < 2 || got[0] != "pulls/30" || got[1] != "issues/50" {
		t.Fatal(got)
	}
}

func TestTrackerCleanupRefreshesAfterAForkMerge(t *testing.T) {
	t.Parallel()
	w := newTrackerWorld(t)
	w.pulls[19].repo = 43
	w.issues[21].child = 0
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", "edit_tracker 50": "confirmed"})
	if got := w.sent(); !slices.Equal(got, []string{"issues/50"}) {
		t.Fatal(got)
	}
}

func TestTrackerCleanupProjectsAgainAfterAnEdit(t *testing.T) {
	t.Parallel()
	w := newTrackerWorld(t)
	edited := strings.Replace(trackerText, "Intro stays.", "Someone else's edit.", 1)
	mint := w.a.mint
	w.a.mint = func(ctx context.Context, repo string, h domain.AutomationHolder, action domain.AutomationAction) (publish.InstallationToken, error) {
		if action == domain.EditTracker {
			w.mu.Lock()
			w.issues[50].body = edited
			w.mu.Unlock()
		}
		return mint(ctx, repo, h, action)
	}
	if v, err := w.pass(); err == nil || v.Uncertain != 0 || w.body(50) != edited {
		t.Fatal("overwrote an edit", v.Uncertain, err)
	}
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", "edit_tracker 50": "confirmed"})
	if got := changedLines(edited, w.body(50)); !slices.Equal(got, refreshedLines) {
		t.Fatal(got)
	}
}

func TestTrackerCleanupLostReply(t *testing.T) {
	t.Parallel()
	w := newTrackerWorld(t)
	w.onWrite = func(rw http.ResponseWriter, r *http.Request, apply func()) bool {
		return strings.Contains(r.URL.Path, "/issues/") && lostReply(true)(rw, r, apply)
	}
	w.expect(w.clean(), 0, 0, map[string]string{"19": "complete", "edit_tracker 50": "confirmed"})
	w.restart()
	w.clean()
	if got := w.sent(); !slices.Equal(got, []string{"pulls/30", "issues/50"}) {
		t.Fatal(got)
	}
}

func TestTrackerCleanupJudgmentOnlySkipsOrHolds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer     string
		err        error
		state      string
		unfinished int
	}{
		"no advisor": {"none", nil, "held nothing proves who completed closing issue #17, and no advisor is configured", 1},
		"skip":       {"skip", nil, "kept the bounded judgment skipped", 0},
		"hold":       {"hold", nil, "held the bounded judgment held", 1},
		"proceed":    {"proceed", nil, "held the bounded judgment on issue #17 gave no supported choice", 1},
		"pending":    {"", engine.ErrJudgmentPending, "waiting nothing proves", 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newTrackerWorld(t)
			w.issues[17].closer = "visitor"
			if name != "no advisor" {
				w.judge = func(ctx context.Context, _ domain.Digest, read engine.ReadJudgmentFacts) (engine.JudgmentResult, error) {
					facts, err := read(ctx)
					if err != nil || len(facts.Choices) != 2 || strings.Contains(facts.Evidence["closing_issue"], "visitor") {
						t.Error(facts, err)
					}
					if c.err != nil {
						return engine.JudgmentResult{}, c.err
					}
					return engine.JudgmentResult{Answer: &inference.AutomationAnswer{Kind: "cleanup", Name: c.answer}}, nil
				}
			}
			v := w.clean()
			w.expect(v, c.unfinished, 0, map[string]string{"edit_tracker 50": c.state, "remove_branch refs/heads/change": "confirmed"})
			if w.body(50) != trackerText {
				t.Fatal("a judgment permitted an edit")
			}
			w.clean()
			var holds []store.AutomationNotice
			requireDelegation(t, w.a.st.Read(t.Context(), func(tx *store.ReadTx) error {
				var err error
				holds, err = tx.AutomationHolds(t.Context(), w.decision.Designation.Scope)
				return err
			}))
			if held := strings.HasPrefix(c.state, "held"); (len(holds) == 1) != held {
				t.Fatal(holds)
			}
		})
	}
}
