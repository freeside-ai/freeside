package daemoncompose

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func externalTestBinding() domain.ReadyItemPRBinding {
	return domain.ReadyItemPRBinding{
		ItemID: "item-ready-active", RunID: "run-active",
		Repo: "owner/repo", RepositoryID: 424242, PRNumber: 450,
		BaseRef: "main", HeadSHA: "cafed00d",
	}
}

func externalReviewActivity() publish.PullReviewObservation {
	return publish.PullReviewObservation{
		Reviews: []publish.PullReview{{
			ID: 900100, AuthorID: 4101, AuthorLogin: "maintainer", State: "CHANGES_REQUESTED",
			Body: "Two problems below.", CommitID: "cafed00d", SubmittedAt: activeResourceTestTime,
		}},
		Comments: []publish.PullReviewComment{
			{
				ID: 800200, ReviewID: 900100, AuthorID: 4101, AuthorLogin: "maintainer",
				Path: "daemon/main.go", Line: 42, OriginalLine: 42,
				Body:     "P1: this leaks the handle",
				CommitID: "cafed00d", OriginalCommitID: "cafed00d", CreatedAt: activeResourceTestTime,
			},
			{
				ID: 800201, ReviewID: 900101, AuthorID: 4102, AuthorLogin: "review-bot[bot]",
				Path: "daemon/main.go", Line: 7, OriginalLine: 7,
				Body:     "nit: rename",
				CommitID: "cafed00d", OriginalCommitID: "cafed00d", CreatedAt: activeResourceTestTime.Add(time.Second),
			},
		},
	}
}

func TestBuildExternalFindings(t *testing.T) {
	t.Parallel()
	binding := externalTestBinding()
	at := activeResourceTestTime
	type want struct {
		accountID int64
		login     string
		threadID  string
		head      string
		location  string
		severity  domain.FindingSeverity
		rawText   string
		createdAt time.Time
	}
	cases := []struct {
		name        string
		obs         publish.PullReviewObservation
		want        []want
		wantSkipped int
	}{
		{
			name: "review body and inline comment",
			obs:  externalReviewActivity(),
			want: []want{
				{4101, "maintainer", "review_comment/800200", "cafed00d", "daemon/main.go:42", "P1", "P1: this leaks the handle", at},
				{4102, "review-bot[bot]", "review_comment/800201", "cafed00d", "daemon/main.go:7", "", "nit: rename", at.Add(time.Second)},
			},
		},
		{
			name: "approving and dismissed reviews and empty bodies are not findings",
			obs: publish.PullReviewObservation{
				Reviews: []publish.PullReview{
					{ID: 1, AuthorID: 4101, AuthorLogin: "maintainer", State: "APPROVED", Body: "ship it", CommitID: "cafed00d", SubmittedAt: at},
					{ID: 2, AuthorID: 4101, AuthorLogin: "maintainer", State: "COMMENTED", Body: "", CommitID: "cafed00d", SubmittedAt: at},
					{ID: 3, AuthorID: 4101, AuthorLogin: "maintainer", State: "COMMENTED", Body: " \n\t", CommitID: "cafed00d", SubmittedAt: at},
					{ID: 4, AuthorID: 4101, AuthorLogin: "maintainer", State: "COMMENTED", Body: "a real note", CommitID: "cafed00d", SubmittedAt: at},
					{ID: 5, AuthorID: 4101, AuthorLogin: "maintainer", State: "DISMISSED", Body: "ship it", CommitID: "cafed00d", SubmittedAt: at},
				},
				Comments: []publish.PullReviewComment{
					{ID: 6, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", OriginalLine: 3, Body: " \n", OriginalCommitID: "cafed00d", CreatedAt: at},
				},
			},
			want: []want{{4101, "maintainer", "review/4", "cafed00d", "", "", "a real note", at}},
		},
		{
			name: "a reply joins its thread's first comment",
			obs: publish.PullReviewObservation{Comments: []publish.PullReviewComment{
				{ID: 10, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", OriginalLine: 3, Body: "why?", OriginalCommitID: "cafed00d", CreatedAt: at},
				{ID: 11, InReplyToID: 10, AuthorID: 4102, AuthorLogin: "author", Path: "a.go", OriginalLine: 3, Body: "because", OriginalCommitID: "cafed00d", CreatedAt: at.Add(time.Minute)},
			}},
			want: []want{
				{4101, "maintainer", "review_comment/10", "cafed00d", "a.go:3", "", "why?", at},
				{4102, "author", "review_comment/10", "cafed00d", "a.go:3", "", "because", at.Add(time.Minute)},
			},
		},
		{
			name: "a re-anchored comment keeps its original commit and range",
			obs: publish.PullReviewObservation{Comments: []publish.PullReviewComment{
				{ID: 20, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", StartLine: 50, Line: 52, OriginalStartLine: 40, OriginalLine: 42, Body: "moved", CommitID: "feedface", OriginalCommitID: "0ldc0de", CreatedAt: at},
				{ID: 21, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", OriginalLine: 9, Body: "outdated", CommitID: "feedface", OriginalCommitID: "0ldc0de", CreatedAt: at},
				{ID: 22, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", Body: "whole file", CommitID: "cafed00d", OriginalCommitID: "cafed00d", CreatedAt: at},
				{ID: 23, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", OriginalStartLine: 50, OriginalLine: 10, Body: "both sides", OriginalCommitID: "cafed00d", CreatedAt: at},
			}},
			want: []want{
				{4101, "maintainer", "review_comment/20", "0ldc0de", "a.go:40-42", "", "moved", at},
				{4101, "maintainer", "review_comment/21", "0ldc0de", "a.go:9", "", "outdated", at},
				{4101, "maintainer", "review_comment/22", "cafed00d", "a.go", "", "whole file", at},
				{4101, "maintainer", "review_comment/23", "cafed00d", "a.go:10", "", "both sides", at},
			},
		},
		{
			name: "identical text repeated in one thread is one finding, the earliest",
			obs: publish.PullReviewObservation{Comments: []publish.PullReviewComment{
				{ID: 32, InReplyToID: 30, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", OriginalLine: 3, Body: "ping", OriginalCommitID: "cafed00d", CreatedAt: at.Add(2 * time.Minute)},
				{ID: 31, InReplyToID: 30, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", OriginalLine: 3, Body: "ping", OriginalCommitID: "cafed00d", CreatedAt: at.Add(time.Minute)},
				{ID: 33, InReplyToID: 30, AuthorID: 4102, AuthorLogin: "author", Path: "a.go", OriginalLine: 3, Body: "ping", OriginalCommitID: "cafed00d", CreatedAt: at.Add(3 * time.Minute)},
			}},
			want: []want{
				{4101, "maintainer", "review_comment/30", "cafed00d", "a.go:3", "", "ping", at.Add(time.Minute)},
				{4102, "author", "review_comment/30", "cafed00d", "a.go:3", "", "ping", at.Add(3 * time.Minute)},
			},
		},
		{
			name: "activity that cannot be a valid finding is skipped",
			obs: publish.PullReviewObservation{
				Reviews: []publish.PullReview{
					{ID: 40, AuthorLogin: "no-account", State: "COMMENTED", Body: "no id", CommitID: "cafed00d", SubmittedAt: at},
					{ID: 41, AuthorID: 4101, State: "COMMENTED", Body: "no login", CommitID: "cafed00d", SubmittedAt: at},
					{ID: 42, AuthorID: 4101, AuthorLogin: "maintainer", State: "COMMENTED", Body: "no commit", SubmittedAt: at},
				},
				Comments: []publish.PullReviewComment{
					{ID: 43, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", Body: strings.Repeat("x", domain.MaxNativeReviewTextBytes+1), OriginalCommitID: "cafed00d", CreatedAt: at},
					{ID: 44, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", Body: "bad \xff bytes", OriginalCommitID: "cafed00d", CreatedAt: at},
					{ID: 45, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", Body: "no original commit", CommitID: "cafed00d", CreatedAt: at},
					{ID: 47, AuthorID: 4101, AuthorLogin: "maintainer", Path: "a.go", Body: "kept", OriginalCommitID: "cafed00d", CreatedAt: at},
				},
			},
			want:        []want{{4101, "maintainer", "review_comment/47", "cafed00d", "a.go", "", "kept", at}},
			wantSkipped: 6,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, skipped := buildExternalFindings(tc.obs, binding, binding.HeadSHA, 0)
			if len(skipped) != tc.wantSkipped {
				t.Errorf("skipped %d, want %d: %v", len(skipped), tc.wantSkipped, skipped)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("built %d findings, want %d: %+v", len(got), len(tc.want), got)
			}
			for i, w := range tc.want {
				f := got[i]
				if err := f.Validate(); err != nil {
					t.Fatalf("finding %d invalid: %v", i, err)
				}
				location := ""
				if f.Location != nil {
					location = f.Location.String()
				}
				p := f.External
				if f.RunID != binding.RunID || p.Class != domain.FindingProvenanceExternalUntrusted ||
					p.Forge != domain.ExternalReviewForgeGitHub ||
					p.ReviewerAccountID != w.accountID || p.ReviewerLogin != w.login ||
					p.ThreadID != w.threadID || p.HeadSHA != w.head || location != w.location ||
					f.Severity != w.severity || f.RawText != w.rawText || f.Message != w.rawText ||
					!f.CreatedAt.Equal(w.createdAt) {
					t.Errorf("finding %d = %+v (external %+v, location %q), want %+v", i, f, *p, location, w)
				}
			}
		})
	}
}

func TestBuildExternalFindingsIsOrderIndependent(t *testing.T) {
	t.Parallel()
	obs := externalReviewActivity()
	obs.Reviews = append(obs.Reviews, publish.PullReview{
		ID: 900101, AuthorID: 4102, AuthorLogin: "review-bot[bot]", State: "COMMENTED",
		Body: "One nit below.", CommitID: "cafed00d", SubmittedAt: activeResourceTestTime.Add(time.Second),
	})
	first, _ := buildExternalFindings(obs, externalTestBinding(), externalTestBinding().HeadSHA, 0)
	obs.Reviews[0], obs.Reviews[1] = obs.Reviews[1], obs.Reviews[0]
	obs.Comments[0], obs.Comments[1] = obs.Comments[1], obs.Comments[0]
	second, _ := buildExternalFindings(obs, externalTestBinding(), externalTestBinding().HeadSHA, 0)
	if len(first) != 2 || len(second) != len(first) {
		t.Fatalf("built %d then %d findings, want 2 both times", len(first), len(second))
	}
	for i := range first {
		if first[i].ID != second[i].ID {
			t.Errorf("finding %d: %s then %s", i, first[i].ID, second[i].ID)
		}
	}
}

func TestBuildExternalFindingsKeepsBodyWithoutUsableInlineComments(t *testing.T) {
	t.Parallel()
	for _, unusable := range []bool{false, true} {
		obs := externalReviewActivity()
		if unusable {
			obs.Comments = obs.Comments[:1]
			obs.Comments[0].AuthorID = 0
		} else {
			obs.Comments = nil
		}
		findings, skipped := buildExternalFindings(obs, externalTestBinding(), externalTestBinding().HeadSHA, 0)
		if len(findings) != 1 || findings[0].External.ThreadID != "review/900100" || findings[0].Message != obs.Reviews[0].Body {
			t.Fatalf("review body was lost: %#v", findings)
		}
		if unusable && len(skipped) != 1 {
			t.Fatalf("unusable comment was not reported: %v", skipped)
		}
	}
}

func readStoredFinding(t *testing.T, st *store.Store, id domain.FindingID) (domain.Finding, error) {
	t.Helper()
	var finding domain.Finding
	err := st.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		finding, err = tx.GetFinding(context.Background(), id)
		return err
	})
	return finding, err
}

func readRevision(t *testing.T, st *store.Store) int64 {
	t.Helper()
	var state store.ServerState
	if err := st.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		state, err = tx.ServerState(context.Background())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return state.Revision
}

func TestActiveResourceStoresExternalFindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	item := activeReadyItem(t, st)
	armActiveTestSchedules(t, st, item)
	reconciler := ActiveResourceReconciler{
		Store: st, Pull: openExactPull, Review: staticReview(externalReviewActivity()),
		Reviewers: testReviewers(),
		Now:       func() time.Time { return activeResourceTestTime },
	}
	result, err := reconciler.Reconcile(ctx)
	if err != nil || len(result.Failures) != 0 || len(result.Skipped) != 0 {
		t.Fatalf("Reconcile = %+v, %v", result, err)
	}

	want, _ := buildExternalFindings(externalReviewActivity(), externalTestBinding(), externalTestBinding().HeadSHA, 0)
	if len(want) != 2 {
		t.Fatalf("fixture builds %d findings, want 2", len(want))
	}
	for _, w := range want {
		got, err := readStoredFinding(t, st, w.ID)
		if err != nil {
			t.Fatalf("finding %s (%s): %v", w.ID, w.External.ThreadID, err)
		}
		if got.RunID != *item.Subject.RunID || got.External == nil || *got.External != *w.External ||
			got.RawText != w.RawText || !got.CreatedAt.Equal(w.CreatedAt) {
			t.Errorf("stored finding = %+v, want %+v", got, w)
		}
	}

	if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusOpen || got.ItemVersion != item.ItemVersion {
		t.Fatalf("external findings changed the ready item to %s v%d", got.Status, got.ItemVersion)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		chain, err := tx.PublicationSuccessorChain(ctx, *item.Subject.RunID)
		if err != nil {
			return err
		}
		if len(chain) != 0 {
			t.Errorf("unadmitted findings sealed %d successors", len(chain))
		}
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		if len(items) != 1 {
			t.Errorf("attention items = %d, want only the ready item", len(items))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestActiveResourceExternalFindingsConverge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	item := activeReadyItem(t, st)
	armActiveTestSchedules(t, st, item)
	activity := externalReviewActivity()
	reconciler := ActiveResourceReconciler{
		Store: st, Pull: openExactPull,
		Review: func(context.Context, string, int) (publish.PullReviewObservation, error) {
			return activity, nil
		},
		Reviewers: testReviewers(),
		Now:       func() time.Time { return activeResourceTestTime },
	}
	reconcile := func(step string) {
		t.Helper()
		result, err := reconciler.Reconcile(ctx)
		if err != nil || len(result.Failures) != 0 || len(result.Skipped) != 0 {
			t.Fatalf("%s: Reconcile = %+v, %v", step, result, err)
		}
	}
	reconcile("first pass")
	stored := readRevision(t, st)
	reconcile("unchanged pass")
	if got := readRevision(t, st); got != stored {
		t.Fatalf("an unchanged pass moved the revision %d to %d", stored, got)
	}

	first, _ := buildExternalFindings(activity, externalTestBinding(), externalTestBinding().HeadSHA, 0)
	activity.Comments[0].CreatedAt = activity.Comments[0].CreatedAt.Add(time.Hour)
	reconcile("reposted comment")
	if got := readRevision(t, st); got != stored {
		t.Fatalf("a repeated comment moved the revision %d to %d", stored, got)
	}
	var comment domain.Finding
	for _, f := range first {
		if f.External.ThreadID == "review_comment/800200" {
			comment = f
		}
	}
	got, err := readStoredFinding(t, st, comment.ID)
	if err != nil || !got.CreatedAt.Equal(comment.CreatedAt) {
		t.Fatalf("stored finding = %+v, %v; want it as first stored at %s", got, err, comment.CreatedAt)
	}

	activity.Comments = append(activity.Comments, publish.PullReviewComment{
		ID: 800300, AuthorID: 4101, AuthorLogin: "maintainer", Path: "daemon/main.go", OriginalLine: 9,
		Body: "one more", OriginalCommitID: "cafed00d", CreatedAt: activeResourceTestTime.Add(2 * time.Hour),
	})
	reconcile("new comment")
	if got := readRevision(t, st); got != stored+1 {
		t.Fatalf("a new comment moved the revision %d to %d, want one write", stored, got)
	}
}

func TestActiveResourceExternalIntakeSkipsUnusableActivity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	item := activeReadyItem(t, st)
	armActiveTestSchedules(t, st, item)
	activity := externalReviewActivity()
	activity.Comments[1].Body = strings.Repeat("x", domain.MaxNativeReviewTextBytes+1)
	reconciler := ActiveResourceReconciler{
		Store: st, Pull: openExactPull, Review: staticReview(activity),
		Reviewers: testReviewers(),
		Now:       func() time.Time { return activeResourceTestTime },
	}
	result, err := reconciler.Reconcile(ctx)
	if err != nil || len(result.Failures) != 0 {
		t.Fatalf("Reconcile = %+v, %v", result, err)
	}
	if len(result.Skipped) != 1 || !errors.Is(result.Skipped[0], domain.ErrNativeReviewTextTooLarge) {
		t.Fatalf("skipped = %v, want the oversized comment", result.Skipped)
	}
	kept, _ := buildExternalFindings(activity, externalTestBinding(), externalTestBinding().HeadSHA, 0)
	if len(kept) != 1 || kept[0].External.ThreadID != "review_comment/800200" {
		t.Fatalf("fixture findings = %#v, want only the usable inline comment", kept)
	}
	for _, f := range kept {
		if _, err := readStoredFinding(t, st, f.ID); err != nil {
			t.Fatalf("finding %s beside a skipped one: %v", f.ID, err)
		}
	}
}

func externalIntakeStore(t *testing.T) (*store.Store, string, domain.AttentionItem) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "store.db")
	st := storetest.Open(t, dbPath, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(domain.CapPostExitExport),
		},
	})
	item := activeReadyItem(t, st)
	armActiveTestSchedules(t, st, item)
	return st, dbPath, item
}

func TestActiveResourceExternalIntakeFailureIsolated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, dbPath, item := externalIntakeStore(t)
	execStoreSQL(t, dbPath, `CREATE TRIGGER refuse_findings BEFORE INSERT ON findings
		BEGIN SELECT RAISE(ABORT, 'findings are refused'); END`)

	fetched, evicted := false, 0
	reconciler := ActiveResourceReconciler{
		Store: st, Pull: openExactPull,
		Review: func(context.Context, string, int) (publish.PullReviewObservation, error) {
			if fetched {
				return publish.PullReviewObservation{NotModified: true}, nil
			}
			fetched = true
			return externalReviewActivity(), nil
		},
		Reviewers: testReviewers(),
		reviewInvalidate: func(repo string, number int) {
			if repo != "owner/repo" || number != 450 {
				t.Errorf("reviewInvalidate(%q, %d), want owner/repo#450", repo, number)
			}
			fetched = false
			evicted++
		},
		Now: func() time.Time { return activeResourceTestTime },
	}
	result, err := reconciler.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile hard error: %v", err)
	}
	if len(result.Failures) != 1 || !strings.Contains(result.Failures[0].Error(), "record external review") {
		t.Fatalf("failures = %v, want one isolated external-intake failure", result.Failures)
	}
	if evicted != 1 {
		t.Fatalf("reviewInvalidate calls = %d, want 1", evicted)
	}
	if pulls := readPullTimeline(t, st); len(pulls) != 1 {
		t.Fatalf("pull timeline = %d, want the pull fact committed despite the failure", len(pulls))
	}
	if got := readActiveItem(t, st, item.ID); got.Status != domain.StatusOpen {
		t.Fatalf("a failed intake changed the ready item to %s", got.Status)
	}
	want, _ := buildExternalFindings(externalReviewActivity(), externalTestBinding(), externalTestBinding().HeadSHA, 0)
	if _, err := readStoredFinding(t, st, want[0].ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a failed intake stored a finding: %v", err)
	}

	execStoreSQL(t, dbPath, "DROP TRIGGER refuse_findings")
	result, err = reconciler.Reconcile(ctx)
	if err != nil || len(result.Failures) != 0 {
		t.Fatalf("retry Reconcile = %+v, %v", result, err)
	}
	for _, w := range want {
		if _, err := readStoredFinding(t, st, w.ID); err != nil {
			t.Fatalf("retry did not store finding %s: %v", w.ID, err)
		}
	}
}

func TestActiveResourceDiscardedObservationEvictsReviewCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, dbPath, _ := externalIntakeStore(t)
	evicted := 0
	reconciler := ActiveResourceReconciler{
		Store: st, Pull: openExactPull,
		Review: func(context.Context, string, int) (publish.PullReviewObservation, error) {
			dropStoreTable(t, dbPath, "pull_merge_facts")
			return externalReviewActivity(), nil
		},
		Reviewers:        testReviewers(),
		reviewInvalidate: func(string, int) { evicted++ },
		Now:              func() time.Time { return activeResourceTestTime },
	}
	result, err := reconciler.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile hard error: %v", err)
	}
	if len(result.Failures) != 1 || !strings.Contains(result.Failures[0].Error(), "reconcile ready resource") {
		t.Fatalf("failures = %v, want the discarded observation", result.Failures)
	}
	if evicted != 1 {
		t.Fatalf("reviewInvalidate calls = %d, want 1", evicted)
	}
}

func TestActiveResourceExternalIntakeNeedsTheBoundOpenPull(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*publish.PullObservation){
		"closed":       func(p *publish.PullObservation) { p.State = "closed" },
		"head changed": func(p *publish.PullObservation) { p.HeadSHA = "feedface" },
		"retargeted":   func(p *publish.PullObservation) { p.BaseRef = "release" },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st := schedTestStore(t)
			item := activeReadyItem(t, st)
			armActiveTestSchedules(t, st, item)
			fetches := 0
			reconciler := ActiveResourceReconciler{
				Store: st,
				Pull: func(context.Context, string, int) (publish.PullObservation, error) {
					observed := exactPull("open", false)
					mutate(&observed)
					return observed, nil
				},
				Review: func(context.Context, string, int) (publish.PullReviewObservation, error) {
					fetches++
					return externalReviewActivity(), nil
				},
				Reviewers: testReviewers(),
				Now:       func() time.Time { return activeResourceTestTime },
			}
			if _, err := reconciler.Reconcile(ctx); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			if fetches != 0 {
				t.Errorf("review activity fetched %d times", fetches)
			}
			var stored []domain.Finding
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				stored, err = tx.ListExternalFindings(ctx, *item.Subject.RunID)
				return err
			}); err != nil || len(stored) != 0 {
				t.Fatalf("stored %d external findings, %v", len(stored), err)
			}
		})
	}
}

func TestCommitExternalFindingsRefusesChangedBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	item := activeReadyItem(t, st)
	reconciler := ActiveResourceReconciler{
		Store: st, Pull: openExactPull, Review: staticReview(externalReviewActivity()),
		Now: func() time.Time { return activeResourceTestTime },
	}
	observation, err := reconciler.observe(ctx, item, activeResourceTestTime)
	if err != nil || len(observation.externalFindings) != 2 {
		t.Fatalf("observe built %d findings, %v", len(observation.externalFindings), err)
	}
	observation.binding.PRNumber++
	if err := reconciler.commitExternalFindings(ctx, observation); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("commit under a changed binding = %v, want an immutable conflict", err)
	}
	if _, err := readStoredFinding(t, st, observation.externalFindings[0].ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a refused write stored a finding: %v", err)
	}
}
