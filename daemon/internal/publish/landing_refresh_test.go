package publish

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestLandingReplayAndLease(t *testing.T) {
	t.Parallel()
	f := newRebaseFixture(t)
	r := f.remote
	gitOut(t, r.work, "push", r.bare, f.reviewedHead+":refs/pull/450/head")
	ctx := t.Context()
	for _, tip := range []string{r.baseSHA, f.reviewedBase} {
		if tip == r.baseSHA {
			gitOut(t, r.work, "push", "--force", r.bare, tip+":main")
		} else {
			gitOut(t, r.work, "push", r.bare, tip+":main")
		}
		co := r.fetchBase(t, tip)
		if err := r.transport.FetchPullHead(ctx, co, 450, f.reviewedHead, f.reviewedHead); err != nil {
			t.Fatal(err)
		}
		replay, err := r.transport.ReplayLanding(ctx, co, f.reviewedHead, nil)
		if err != nil || len(replay.Commits) != 2 || len(replay.Changes) != 2 || len(replay.RangeDiff) == 0 || replay.Tree != r.mergedTree(t, tip, f.reviewedHead) {
			t.Fatal(replay, err)
		}
		if tip == r.baseSHA {
			if replay.Head != f.reviewedHead {
				t.Fatal("unnecessary rewrite")
			}
			continue
		}
		if gitOut(t, co.Dir(), "rev-parse", replay.Head+"~2") != tip {
			t.Fatal("lost commit boundaries")
		}
		token := stubToken()
		token.Repo = r.repo
		token.ExpiresAt = time.Now().Add(time.Minute)
		token.Permissions, err = AutomationPermissions(domain.UpdatePRRef)
		if err != nil {
			t.Fatal(err)
		}
		e := domain.AutomationEffect{Action: domain.UpdatePRRef, Head: f.reviewedHead, Occurrence: domain.Digest("sha256:" + strings.Repeat("a", 64)), Update: &domain.AutomationRefUpdate{Ref: "refs/heads/feat/pr", NewHead: replay.Head}}
		err = r.transport.PushLanding(ctx, co, token, e, func(send func() error) error {
			gitOut(t, r.bare, "update-ref", e.Update.Ref, tip, e.Head)
			return send()
		})
		if err == nil || gitOut(t, r.bare, "rev-parse", "feat/pr") != tip {
			t.Fatal("push overwrote a ref changed after the remote read")
		}
		gitOut(t, r.bare, "update-ref", e.Update.Ref, e.Head, tip)
		push := func() error {
			return r.transport.PushLanding(ctx, co, token, e, func(send func() error) error { return send() })
		}
		if err := push(); err != nil {
			t.Fatal(err)
		}
		if gitOut(t, r.bare, "rev-parse", "feat/pr") != replay.Head || !errors.Is(push(), ErrPublicationConflict) {
			t.Fatal("lost lease accepted")
		}
	}
}
