package publish_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var stalledProject = domain.Project{ID: "project-stalled", Repo: "example/stalled", RepositoryID: testRepoID + 1}

type stallingTokens struct {
	inner            publish.TokenSource
	repo             string
	reached, release chan struct{}
	once             sync.Once
}

func (s *stallingTokens) Token(ctx context.Context, repo string) (publish.InstallationToken, error) {
	if repo != s.repo {
		return s.inner.Token(ctx, repo)
	}
	s.once.Do(func() { close(s.reached) })
	<-s.release
	return publish.InstallationToken{}, errors.New("stalled token request released")
}

func (h *filingHarness) stallOtherRepository() (filingRun, *stallingTokens) {
	h.t.Helper()
	if err := h.store.Write(context.Background(), func(tx *store.WriteTx) error {
		return tx.RegisterProject(context.Background(), stalledProject)
	}); err != nil {
		h.t.Fatalf("register project: %v", err)
	}
	run := seedFilingRun(h.t, h.store, stalledProject, "run-stalled", map[string]string{
		domain.PolicyFollowUpFilingLabels:    "lane:spine,deferral",
		domain.PolicyFollowUpFilingMilestone: "1B",
	}, nil)
	stall := &stallingTokens{inner: h.tokens, repo: stalledProject.Repo, reached: make(chan struct{}), release: make(chan struct{})}
	h.tokens = stall
	return run, stall
}

func whileStalled(t *testing.T, stall *stallingTokens, pass func() error, done func() bool) {
	t.Helper()
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		_ = pass()
	}()
	defer func() {
		close(stall.release)
		<-passed
	}()
	select {
	case <-stall.reached:
	case <-passed:
		t.Fatal("the pass never asked for the stalled repository's token")
	}
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the served repository waited on the stalled repository's token request")
		}
	}
}

func TestFollowUpFilerServesOtherRepositoryWhileOneStalls(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	stalledRun, stall := h.stallOtherRepository()
	h.approve(stalledRun, 0)
	approved := h.approve(h.seedRun("run-served", nil, nil), 1)
	whileStalled(t, stall, func() error { return h.filer.Pass(context.Background()) },
		func() bool { return h.filed(approved.ID) != nil })
}

func TestIssueCommentDispatcherServesOtherRepositoryWhileOneStalls(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustComments()
	stalledRun, stall := h.stallOtherRepository()
	h.proposeComment(stalledRun, 0, 41, domain.ActionApprove)
	approved := h.proposeComment(h.seedRun("run-served", nil, nil), 1, 41, domain.ActionApprove)
	whileStalled(t, stall, func() error { return h.comments.Pass(context.Background()) },
		func() bool { return h.posted(approved.ID) != nil })
}
