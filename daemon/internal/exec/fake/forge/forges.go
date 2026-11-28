package forge

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

// Forges serves several repositories on one address, each by its own Forge,
// keyed by owner/name. A request no Forge serves is answered 404 and reaches
// none of them.
type Forges map[string]*Forge

func (f Forges) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	for repo, forge := range f {
		root := "/repos/" + repo
		if r.URL.Path == root || strings.HasPrefix(r.URL.Path, root+"/") {
			forge.ServeHTTP(w, r)
			return
		}
	}
	if r.URL.Path == "/graphql" {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		// A node id names its repository (Forge.prNodeID), and the GraphQL
		// calls the publisher makes name nothing else.
		for repo, forge := range f {
			if bytes.Contains(body, []byte(`"PR_node_`+repo+`_`)) {
				forge.ServeHTTP(w, r)
				return
			}
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

// TokenSources mints each repository's own token, so a request that carries
// another repository's is one its Forge reports.
type TokenSources map[string]TokenSource

func (s TokenSources) Token(ctx context.Context, repo string) (publish.InstallationToken, error) {
	source, ok := s[repo]
	if !ok {
		return publish.InstallationToken{}, fmt.Errorf("no token source for repository %q", repo)
	}
	return source.Token(ctx, repo)
}

// Auditors returns each repository's own fixed workflow audit.
type Auditors map[string]Auditor

func (a Auditors) Audit(ctx context.Context, repo, baseRef string) (domain.WorkflowAudit, error) {
	auditor, ok := a[repo]
	if !ok {
		return domain.WorkflowAudit{}, fmt.Errorf("no workflow audit for repository %q", repo)
	}
	return auditor.Audit(ctx, repo, baseRef)
}

// Transports is the publication transport of several repositories. FetchBase
// goes to the repository's Transport and every other call to its checkout's,
// which refuses a checkout another one made.
type Transports map[string]*Transport

var (
	_ engine.PublicationTransport = Transports(nil)
	_ engine.RebaseProofTransport = Transports(nil)
)

func (t Transports) repository(repo string) (*Transport, error) {
	transport, ok := t[repo]
	if !ok {
		return nil, fmt.Errorf("no publication transport for repository %q", repo)
	}
	return transport, nil
}

func (t Transports) FetchBase(
	ctx context.Context, repo, baseRef, baseSHA, dir string,
) (engine.PublicationCheckout, error) {
	transport, err := t.repository(repo)
	if err != nil {
		return nil, err
	}
	return transport.FetchBase(ctx, repo, baseRef, baseSHA, dir)
}

func (t Transports) RetainWorktree(
	ctx context.Context, publication engine.PublicationCheckout, dest, headSHA string,
) error {
	transport, err := t.repository(publication.Repo())
	if err != nil {
		return err
	}
	return transport.RetainWorktree(ctx, publication, dest, headSHA)
}

func (t Transports) PushHead(
	ctx context.Context, publication engine.PublicationCheckout, gated publish.GatedHead,
) (publish.PushResult, error) {
	transport, err := t.repository(publication.Repo())
	if err != nil {
		return publish.PushResult{}, err
	}
	return transport.PushHead(ctx, publication, gated)
}

func (t Transports) UpdateHead(
	ctx context.Context, publication engine.PublicationCheckout, update publish.GatedUpdate,
) (publish.PushResult, error) {
	transport, err := t.repository(publication.Repo())
	if err != nil {
		return publish.PushResult{}, err
	}
	return transport.UpdateHead(ctx, publication, update)
}

func (t Transports) FetchHead(
	ctx context.Context, publication engine.PublicationCheckout, branch, headSHA string,
) (publish.HeadFetch, error) {
	transport, err := t.repository(publication.Repo())
	if err != nil {
		return publish.HeadFetch{}, err
	}
	return transport.FetchHead(ctx, publication, branch, headSHA)
}

func (t Transports) ProspectiveMerge(
	ctx context.Context, publication engine.PublicationCheckout, headSHA string,
) (string, error) {
	transport, err := t.repository(publication.Repo())
	if err != nil {
		return "", err
	}
	return transport.ProspectiveMerge(ctx, publication, headSHA)
}

func (t Transports) ProspectiveMergeOnto(
	ctx context.Context, publication engine.PublicationCheckout, baseSHA, headSHA string,
) (string, error) {
	transport, err := t.repository(publication.Repo())
	if err != nil {
		return "", err
	}
	return transport.ProspectiveMergeOnto(ctx, publication, baseSHA, headSHA)
}

func (t Transports) FetchPullHead(
	ctx context.Context, publication engine.PublicationCheckout, prNumber int, headSHA, reviewedHeadSHA string,
) error {
	transport, err := t.repository(publication.Repo())
	if err != nil {
		return err
	}
	return transport.FetchPullHead(ctx, publication, prNumber, headSHA, reviewedHeadSHA)
}

func (t Transports) ProveRebase(
	ctx context.Context, publication engine.PublicationCheckout, reviewedBase, reviewedHead, newHead string,
) (publish.RebaseProof, error) {
	transport, err := t.repository(publication.Repo())
	if err != nil {
		return publish.RebaseProof{}, err
	}
	return transport.ProveRebase(ctx, publication, reviewedBase, reviewedHead, newHead)
}
