package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const (
	tipWatchRepositoryID = int64(424242)
	tipA                 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tipB                 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

var testTipWatch = repositoryTipWatch{Repo: "owner/repo", RepositoryID: tipWatchRepositoryID, Branch: "main"}

func fixedTipWatches(watches ...repositoryTipWatch) func() []repositoryTipWatch {
	return func() []repositoryTipWatch { return watches }
}

type tipWatchHarness struct {
	tip      string
	readErr  error
	now      time.Time
	reads    int
	readyHit int
}

func (h *tipWatchHarness) reconciler(st *store.Store) *ActiveResourceReconciler {
	return &ActiveResourceReconciler{
		Store: st,
		Pull: func(context.Context, string, int) (publish.PullObservation, error) {
			h.readyHit++
			return exactPull("open", false), nil
		},
		tipWatches: fixedTipWatches(testTipWatch),
		observeTip: func(_ context.Context, repo, branch string) (string, error) {
			h.reads++
			if repo != testTipWatch.Repo || branch != testTipWatch.Branch {
				return "", errors.New("tip read for the wrong repository or branch")
			}
			return h.tip, h.readErr
		},
		Now: func() time.Time { return h.now },
	}
}

func readTipObservation(t *testing.T, st *store.Store) (domain.RepositoryTipObservation, bool) {
	t.Helper()
	var (
		observation domain.RepositoryTipObservation
		found       bool
	)
	if err := st.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		observation, found, err = tx.GetRepositoryTipObservation(context.Background(), tipWatchRepositoryID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return observation, found
}

func seedTipObservation(t *testing.T, st *store.Store, tip, upkeepTip string) {
	t.Helper()
	if err := st.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		return tx.RecordRepositoryTipObservation(context.Background(), domain.RepositoryTipObservation{
			RepositoryID: tipWatchRepositoryID, Repository: testTipWatch.Repo, Branch: testTipWatch.Branch,
			TipSHA: tip, ObservedAt: activeResourceTestTime.Add(-time.Hour), UpkeepTipSHA: upkeepTip,
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func reconcileTipWatch(t *testing.T, r *ActiveResourceReconciler) []error {
	t.Helper()
	failures, err := reconcileActiveResource(r, context.Background())
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return failures
}

func TestActiveResourceTipWatchRecordsEachNewTipOnce(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	h := &tipWatchHarness{tip: tipA, now: activeResourceTestTime}
	r := h.reconciler(st)

	if failures := reconcileTipWatch(t, r); len(failures) != 0 {
		t.Fatalf("first pass failures = %v", failures)
	}
	first, found := readTipObservation(t, st)
	want := domain.RepositoryTipObservation{
		RepositoryID: tipWatchRepositoryID, Repository: "owner/repo", Branch: "main",
		TipSHA: tipA, ObservedAt: activeResourceTestTime,
	}
	if !found || first != want {
		t.Fatalf("first observation = %+v (found %v), want %+v", first, found, want)
	}

	h.now = activeResourceTestTime.Add(time.Minute)
	if failures := reconcileTipWatch(t, r); len(failures) != 0 {
		t.Fatalf("same-tip pass failures = %v", failures)
	}
	if again, _ := readTipObservation(t, st); again != first {
		t.Fatalf("same-tip pass rewrote the observation: %+v, want %+v", again, first)
	}

	h.tip = tipB
	h.now = activeResourceTestTime.Add(2 * time.Minute)
	if failures := reconcileTipWatch(t, r); len(failures) != 0 {
		t.Fatalf("new-tip pass failures = %v", failures)
	}
	moved, _ := readTipObservation(t, st)
	if moved.TipSHA != tipB || !moved.ObservedAt.Equal(h.now) {
		t.Fatalf("new-tip observation = %+v", moved)
	}
}

type tipWatchForge struct {
	mu  sync.Mutex
	sha string
}

func (f *tipWatchForge) serveHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != "/repos/owner/repo/git/ref/heads/main" {
		http.NotFound(w, r)
		return
	}
	etag := `"` + f.sha + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{
		"ref": "refs/heads/main", "object": map[string]any{"sha": f.sha},
	}); err != nil {
		panic(err)
	}
}

func TestActiveResourceTipWatchFiresOnSharedCacheNotModified(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := schedTestStore(t)
	seedTipObservation(t, st, tipA, tipA)
	forge := &tipWatchForge{sha: tipB}
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(forge.serveHTTP)))
	t.Cleanup(server.Close)
	publishReconciler := publish.NewReconciler(activeResourceCacheTokenSource{}, server.Client(), server.URL)
	readTip := refTipObserver(publishReconciler)

	if sha, err := readTip(ctx, "owner/repo", "main"); err != nil || sha != tipB {
		t.Fatalf("base watch read = %q, %v", sha, err)
	}
	if obs, err := publishReconciler.ReconcileRef(ctx, "owner/repo", "main"); err != nil || !obs.NotModified {
		t.Fatalf("second read = %+v, %v; want a 304", obs, err)
	}

	h := &tipWatchHarness{now: activeResourceTestTime}
	r := h.reconciler(st)
	r.observeTip = readTip
	if failures := reconcileTipWatch(t, r); len(failures) != 0 {
		t.Fatalf("pass failures = %v", failures)
	}
	if got, _ := readTipObservation(t, st); got.TipSHA != tipB || got.UpkeepTipSHA != tipA {
		t.Fatalf("observation = %+v", got)
	}
}

func TestActiveResourceTipWatchReadFailureWritesNothing(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	activeReadyItem(t, st)
	h := &tipWatchHarness{readErr: errors.New("token mint unavailable"), now: activeResourceTestTime}
	r := h.reconciler(st)

	failures := reconcileTipWatch(t, r)
	if len(failures) != 1 || !strings.Contains(failures[0].Error(), "token mint unavailable") {
		t.Fatalf("failures = %v, want the tip read failure", failures)
	}
	if h.readyHit != 1 {
		t.Fatalf("ready-item reads = %d, want the pass to continue to its ready item", h.readyHit)
	}
	if _, found := readTipObservation(t, st); found {
		t.Fatal("a failed read wrote an observation")
	}

	h.readErr, h.tip = nil, tipA
	if failures := reconcileTipWatch(t, r); len(failures) != 0 {
		t.Fatalf("retry failures = %v", failures)
	}
	if got, found := readTipObservation(t, st); !found || got.TipSHA != tipA {
		t.Fatalf("retry observation = %+v (found %v)", got, found)
	}
}

func TestActiveResourceTipWatchRecordsABranchChange(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	if err := st.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		return tx.RecordRepositoryTipObservation(context.Background(), domain.RepositoryTipObservation{
			RepositoryID: tipWatchRepositoryID, Repository: testTipWatch.Repo, Branch: "master",
			TipSHA: tipA, ObservedAt: activeResourceTestTime.Add(-time.Hour), UpkeepTipSHA: tipA,
		})
	}); err != nil {
		t.Fatal(err)
	}
	h := &tipWatchHarness{tip: tipA, now: activeResourceTestTime}

	if failures := reconcileTipWatch(t, h.reconciler(st)); len(failures) != 0 {
		t.Fatalf("failures = %v", failures)
	}
	got, _ := readTipObservation(t, st)
	if got.Branch != "main" || !got.ObservedAt.Equal(activeResourceTestTime) || got.UpkeepTipSHA != tipA {
		t.Fatalf("observation = %+v, want branch main recorded with upkeep tip kept", got)
	}
}

func TestActiveResourceWithoutTipWatchReadsNoTip(t *testing.T) {
	t.Parallel()
	st := schedTestStore(t)
	h := &tipWatchHarness{tip: tipA, now: activeResourceTestTime}
	r := h.reconciler(st)
	r.tipWatches = nil

	if failures := reconcileTipWatch(t, r); len(failures) != 0 {
		t.Fatalf("failures = %v", failures)
	}
	if _, found := readTipObservation(t, st); found || h.reads != 0 {
		t.Fatalf("an unset watch read %d tips, wrote %v", h.reads, found)
	}

	r.tipWatches, r.observeTip = fixedTipWatches(testTipWatch), nil
	if _, err := r.Reconcile(context.Background()); err == nil {
		t.Fatal("a tip watch with no way to read a tip reconciled")
	}
}
