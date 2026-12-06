package publish_test

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

type composedGate struct {
	remote    publish.LocalRemoteFixture
	transport *publish.Transport
	checkout  publish.Checkout
	head      string
	candidate publish.Candidate
	forge     *fakeGitHub
	pushes    int
}

func newComposedGate(t *testing.T) *composedGate {
	t.Helper()
	remote := publish.NewLocalRemoteFixture(t, testTrustRepo)
	co, err := remote.Transport.FetchBase(
		t.Context(), remote.Repo, "main", remote.BaseSHA, filepath.Join(t.TempDir(), "checkout"),
	)
	if err != nil {
		t.Fatalf("FetchBase: %v", err)
	}
	head := publish.CandidateHeadForTest(t, co)
	return &composedGate{
		remote:    remote,
		transport: remote.Transport,
		checkout:  co,
		head:      head,
		candidate: testCandidateAtHead(t, head),
		forge:     newFakeGitHub(t),
	}
}

func (c *composedGate) authorize(t *testing.T, p *publish.Publisher) *publish.Publisher {
	t.Helper()
	if err := c.transport.AuthorizePublisher(p); err != nil {
		t.Fatalf("AuthorizePublisher: %v", err)
	}
	return p
}

func (c *composedGate) publishThrough(t *testing.T, p *publish.Publisher, approved map[domain.Digest]bool) error {
	t.Helper()
	_, err := p.PublishAfterGate(
		t.Context(), c.candidate, approved,
		func(ctx context.Context, gated publish.GatedHead) error {
			c.pushes++
			_, pushErr := c.transport.PushHead(ctx, c.checkout, gated)
			return pushErr
		},
	)
	return err
}

func (c *composedGate) remoteRefs(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("git", "-C", c.remote.Bare, "for-each-ref", "--format=%(refname) %(objectname)") //nolint:gosec // G204: test fixture path
	cmd.Env = gitenv.Scrubbed()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("for-each-ref: %v\n%s", err, out)
	}
	return string(out)
}

func (c *composedGate) candidateBranch(t *testing.T) string {
	t.Helper()
	recipe := testRecipe
	id, err := publish.DeriveIdentity(publish.IdentityInput{
		Repo:            c.candidate.Repo,
		BaseRef:         c.candidate.BaseRef,
		SourceHeadSHA:   c.candidate.HeadSHA,
		ArtifactDigests: []domain.Digest{domain.Digest(contentaddr.Sum(testReport(c.candidate.HeadSHA)))},
		RecipeDigest:    &recipe,
	})
	if err != nil {
		t.Fatalf("DeriveIdentity: %v", err)
	}
	return id.BranchName()
}

func TestGateRefusalReachesNoRemoteRef(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		publisher func(t *testing.T, c *composedGate) *publish.Publisher
		approved  func() map[domain.Digest]bool
		wantErr   error
	}{
		{
			name: "unauthorized candidate",
			publisher: func(t *testing.T, c *composedGate) *publish.Publisher {
				t.Helper()
				return c.authorize(t,
					newTestPublisherFull(t, c.forge, newMemoryLedger(), conformantTrust(t), authzWith()))
			},
			approved: testApprovedRecipes,
			wantErr:  publish.ErrUnauthorizedPublication,
		},
		{
			name: "unapproved recipe",
			publisher: func(t *testing.T, c *composedGate) *publish.Publisher {
				t.Helper()
				return c.authorize(t, newTestPublisherFull(
					t, c.forge, newMemoryLedger(), conformantTrust(t),
					authzWith(testCandidateAuthorizationAtHead(t, c.head)),
				))
			},
			approved: func() map[domain.Digest]bool { return map[domain.Digest]bool{} },
			wantErr:  domain.ErrUnapprovedRecipe,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newComposedGate(t)
			err := c.publishThrough(t, tc.publisher(t, c), tc.approved())
			if err == nil {
				t.Fatal("gated publication succeeded for a candidate the gates must refuse")
			}
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("error = %v, want %v", err, tc.wantErr)
			}
			if c.pushes != 0 {
				t.Errorf("transport reached %d times after a gate refusal, want 0", c.pushes)
			}
			refs := c.remoteRefs(t)
			if branch := c.candidateBranch(t); strings.Contains(refs, branch) {
				t.Errorf("refused candidate created %s; remote refs:\n%s", branch, refs)
			}
			if strings.Count(strings.TrimSpace(refs), "\n") != 0 {
				t.Errorf("refused publication changed the remote ref set:\n%s", refs)
			}
		})
	}
}

func TestForeignPublisherCannotReachTheTransport(t *testing.T) {
	t.Parallel()
	foreign := func(t *testing.T, c *composedGate) *publish.Publisher {
		t.Helper()
		return newTestPublisherFull(
			t, c.forge, newMemoryLedger(), conformantTrust(t),
			authzWith(testCandidateAuthorizationAtHead(t, c.head)),
		)
	}

	t.Run("never claimed the authority", func(t *testing.T) {
		c := newComposedGate(t)
		c.authorize(t, foreign(t, c))
		assertForeignPublisherRefused(t, c, foreign(t, c))
	})

	t.Run("tries to claim a held authority", func(t *testing.T) {
		c := newComposedGate(t)
		c.authorize(t, foreign(t, c))
		rogue := foreign(t, c)
		if err := c.transport.AuthorizePublisher(rogue); !errors.Is(err, publish.ErrTransportAuthorityClaimed) {
			t.Fatalf("second AuthorizePublisher = %v, want ErrTransportAuthorityClaimed", err)
		}
		assertForeignPublisherRefused(t, c, rogue)
	})

	t.Run("claims a transport of its own", func(t *testing.T) {
		c := newComposedGate(t)
		c.authorize(t, foreign(t, c))
		rogue := foreign(t, c)
		other := publish.NewLocalRemoteFixture(t, testTrustRepo)
		if err := other.Transport.AuthorizePublisher(rogue); err != nil {
			t.Fatalf("AuthorizePublisher on another transport: %v", err)
		}
		assertForeignPublisherRefused(t, c, rogue)
	})
}

func assertForeignPublisherRefused(t *testing.T, c *composedGate, foreign *publish.Publisher) {
	t.Helper()
	err := c.publishThrough(t, foreign, testApprovedRecipes())
	if !errors.Is(err, publish.ErrUngatedPublication) {
		t.Fatalf("error = %v, want ErrUngatedPublication", err)
	}
	if c.pushes != 1 {
		t.Errorf("transport reached %d times, want 1", c.pushes)
	}
	refs := c.remoteRefs(t)
	if branch := c.candidateBranch(t); strings.Contains(refs, branch) {
		t.Errorf("foreign publisher created %s; remote refs:\n%s", branch, refs)
	}
	if strings.Count(strings.TrimSpace(refs), "\n") != 0 {
		t.Errorf("foreign publisher changed the remote ref set:\n%s", refs)
	}
}

func TestGatedPublicationCreatesTheRemoteRef(t *testing.T) {
	t.Parallel()
	c := newComposedGate(t)
	p := c.authorize(t, newTestPublisherFull(
		t, c.forge, newMemoryLedger(), conformantTrust(t),
		authzWith(testCandidateAuthorizationAtHead(t, c.head)),
	))

	if err := c.publishThrough(t, p, testApprovedRecipes()); err != nil {
		t.Fatalf("gated publication: %v", err)
	}
	if c.pushes != 1 {
		t.Errorf("transport reached %d times, want 1", c.pushes)
	}
	branch := c.candidateBranch(t)
	want := "refs/heads/" + branch + " " + c.head
	if refs := c.remoteRefs(t); !strings.Contains(refs, want) {
		t.Errorf("remote does not hold %q; refs:\n%s", want, refs)
	}
}
