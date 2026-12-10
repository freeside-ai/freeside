package ward

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

type liveReviewFixture struct {
	rt        *fakeRuntime
	source    *CodexReviewSource
	id        domain.InvocationID
	container string
}

func newLiveReviewFixture(t *testing.T) *liveReviewFixture {
	t.Helper()
	ctx := context.Background()
	fx := newHandoffFixture(t)
	seedSpec := fx.seed(t)
	backend := fx.codexReviewLifecycle(t)
	cfg, requestSpec := testCodexReview(t)
	journal := &fakeCodexReviewJournal{}
	source, err := NewCodexReviewSource(codexReviewSourceConfigForTest(t, backend, cfg, requestSpec, journal))
	if err != nil {
		t.Fatal(err)
	}
	id := domain.InvocationID("review-run-1-1")
	request := exec.ReviewRequest{
		Admission: testReviewAdmission("run-1"),
		RunID:     "run-1", Round: 1, Repo: seedSpec.Seed.Base.Repo,
		RepositoryID: seedSpec.Seed.Base.RepositoryID, BaseRef: seedSpec.Seed.Base.BaseRef,
		BaseSHA: strings.Repeat("a", 40), HeadSHA: seedSpec.Seed.Base.BaseSHA,
		Workspace: seedSpec.Seed.SourceDir, Verification: testReviewVerificationEvidence(), Instructions: testReviewInstructionBinding(),
		RequestedAt: codexReviewEpoch.Add(-time.Minute),
	}
	if err := source.RequestReview(ctx, id, request); err != nil {
		t.Fatal(err)
	}
	binding, err := journal.GetCodexReviewBinding(ctx, string(id))
	if err != nil {
		t.Fatal(err)
	}
	fx.rt.mu.Lock()
	fx.rt.runningInspects[binding.ReviewContainer] = math.MaxInt - 1
	fx.rt.mu.Unlock()
	t.Cleanup(func() {
		source.mu.Lock()
		defer source.mu.Unlock()
		if launch := source.launches[id]; launch != nil {
			_ = launch.Close()
		}
	})
	return &liveReviewFixture{rt: fx.rt, source: source, id: id, container: binding.ReviewContainer}
}

func (lf *liveReviewFixture) execReads() int {
	lf.rt.mu.Lock()
	defer lf.rt.mu.Unlock()
	n := 0
	for _, call := range lf.rt.calls {
		if strings.HasPrefix(call, "exec-read ") {
			n++
		}
	}
	return n
}

func TestReadLiveReviewTranscriptReadsOnlyTheRunningReviewsEvents(t *testing.T) {
	t.Parallel()
	lf := newLiveReviewFixture(t)
	var gotID string
	var gotArgv []string
	var gotCap int
	lf.rt.mu.Lock()
	lf.rt.onExecRead = func(_ context.Context, id string, argv []string, maxBytes int) ([]byte, error) {
		gotID, gotArgv, gotCap = id, argv, maxBytes
		return []byte("{}\n"), nil
	}
	lf.rt.mu.Unlock()
	out, err := lf.source.ReadLiveReviewTranscript(context.Background(), lf.id, 41, 1024)
	if err != nil {
		t.Fatalf("ReadLiveReviewTranscript = %v", err)
	}
	if string(out) != "{}\n" {
		t.Errorf("read %q", out)
	}
	if gotID != lf.container {
		t.Errorf("exec read targeted %q, want the review container %q", gotID, lf.container)
	}
	want := []string{"sh", "-c", liveTranscriptReadScript, "sh", codexReviewEventsPath, "42", "1024"}
	if !slices.Equal(gotArgv, want) {
		t.Errorf("argv = %q, want %q", gotArgv, want)
	}
	if gotCap != 1024 {
		t.Errorf("cap = %d, want 1024", gotCap)
	}
}

func TestReadLiveReviewTranscriptRefusesWithoutARunningOwnedLaunch(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		setup  func(*liveReviewFixture) domain.InvocationID
		noLive bool
	}{
		"no launch": {
			setup:  func(*liveReviewFixture) domain.InvocationID { return "review-run-1-2" },
			noLive: true,
		},
		"stopped": {
			setup: func(lf *liveReviewFixture) domain.InvocationID {
				lf.rt.ctrs[lf.container].stopped = true
				return lf.id
			},
			noLive: true,
		},
		"foreign label": {
			setup: func(lf *liveReviewFixture) domain.InvocationID {
				lf.rt.ctrs[lf.container].spec.Labels = []Label{{Key: ownershipLabelKey, Value: "someone-else"}}
				return lf.id
			},
		},
		"replaced container": {
			setup: func(lf *liveReviewFixture) domain.InvocationID {
				lf.rt.ctrs[lf.container].created = "created-elsewhere"
				return lf.id
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lf := newLiveReviewFixture(t)
			lf.rt.mu.Lock()
			id := tc.setup(lf)
			lf.rt.onExecRead = func(context.Context, string, []string, int) ([]byte, error) {
				return []byte("leak\n"), nil
			}
			lf.rt.mu.Unlock()
			out, err := lf.source.ReadLiveReviewTranscript(context.Background(), id, 0, 1024)
			if err == nil || out != nil {
				t.Fatalf("ReadLiveReviewTranscript = %q, %v; want a refusal", out, err)
			}
			if tc.noLive != errors.Is(err, ErrNoLiveWriter) {
				t.Errorf("ReadLiveReviewTranscript = %v, want ErrNoLiveWriter %v", err, tc.noLive)
			}
			if n := lf.execReads(); n != 0 {
				t.Errorf("%d exec reads ran without a running owned review", n)
			}
		})
	}
}
