package main

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// TestScenarioStalledProjectHoldsUpNoOther proves that one project's stalled
// network calls hold up no other project (#3230). Each row plays the
// two-projects scenario on its own daemon and holds some of project A's
// transports, so A stops at a different call in each row; then B's task must
// run from submission to its pull request while A's call is still held.
//
// A wait on the call a row stops A at fails that row: B's work waits behind
// A's held call until scenarioWaitBound. The rows can't see a wait behind
// those calls, which A never makes; no row stops A at the publisher's own
// GitHub calls or its push, for example. Nor can they see a wait that gives up
// on its own timer before scenarioWaitBound, rather than when the call ends.
func TestScenarioStalledProjectHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	const (
		github, git, research = daemoncompose.OutboundGitHub, daemoncompose.OutboundGit, daemoncompose.OutboundResearch
	)
	projects := daemoncompose.TwoProjectsScenario().Projects()
	a, b := projects[0], projects[1]
	for _, row := range []struct {
		name string
		held []string
		// fromDelivery starts the hold as A's implementer delivers, rather
		// than at the daemon's start.
		fromDelivery bool
		// stopsAt is the call A must reach, so a row can't pass without
		// testing the wait it names.
		stopsAt outboundCall
	}{
		{
			name: "git", held: []string{git},
			stopsAt: outboundCall{git, "FetchBase"},
		},
		{
			name: "github", held: []string{github},
			stopsAt: outboundCall{github, "GET /repos/" + a.Repo},
		},
		{
			name: "research", held: []string{research},
			stopsAt: outboundCall{research, a.ResearchURL()},
		},
		{
			name: "publication", held: []string{github, git}, fromDelivery: true,
			stopsAt: outboundCall{git, "FetchBase"},
		},
		{
			name: "everything", held: []string{github, git, research},
			stopsAt: outboundCall{git, "FetchBase"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := newOutboundHold(a.ID, row.held)
			if !row.fromDelivery {
				hold.start()
			}
			two := daemoncompose.TwoProjectsScenario()
			two.Outbound = &daemoncompose.ScenarioOutbound{
				Before: hold.before, Research: researchPage{},
				Delivering: func(project domain.ProjectID) {
					if row.fromDelivery && project == a.ID {
						hold.start()
					}
				},
			}
			cfg := scenarioConfig(t, &two)
			h := startDaemon(t, cfg)
			t.Cleanup(func() {
				// The daemon's close waits for the calls it made, so a row
				// that failed releases them first.
				hold.release()
				if err := h.Close(); err != nil {
					t.Errorf("close: %v", err)
				}
			})
			recordScenarioDevice(t, h)

			stalled := submitScenarioProject(t, cfg, a)
			if row.fromDelivery {
				approveResearchedSpecification(t, h, stalled.RunID)
			}
			if got := hold.waitReached(t); got != row.stopsAt {
				t.Fatalf("A stopped at %+v, want %+v", got, row.stopsAt)
			}

			other := submitScenarioProject(t, cfg, b)
			approveResearchedSpecification(t, h, other.RunID)
			assertScenarioResearch(t, h, cfg, other.SpecificationInvocationID, b.ResearchURL())
			assertScenarioPublished(t, h.Attention, other.TaskID, other.RunID)
			if opened := scenarioPullRequest(t, h.Attention, other.TaskID, other.RunID); opened.Repo != b.Repo {
				t.Errorf("B published %+v, want a pull request in %s", opened, b.Repo)
			}

			if !hold.holding() {
				t.Error("A's call returned before the test released it")
			}
			if opened, found := findScenarioPullRequest(t, h.Attention, stalled.TaskID, stalled.RunID); found {
				t.Errorf("A published %+v while its call was held", opened)
			}
			hold.release()
			if err := h.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
		})
	}
}

// approveResearchedSpecification approves the specification of a run whose
// specifier first asked for research: the engine's second iteration, which
// it starts once it has accepted the first one's research.
func approveResearchedSpecification(t *testing.T, h *daemon, run domain.RunID) {
	t.Helper()
	approveScenarioSpecificationItem(t, h, run, domain.SpecificationApprovalItemID(run, 2))
}

// assertScenarioResearch reads the research the specifier invocation was
// given. A fetch that fails is accepted too, as a record of the failure, so
// only the stored page shows that the request reached its transport.
func assertScenarioResearch(t *testing.T, h *daemon, cfg config, specifier domain.InvocationID, url string) {
	t.Helper()
	id := domain.ArtifactID("research-" + string(specifier) + "-1")
	var artifact domain.Artifact
	if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		artifact, err = tx.GetArtifact(t.Context(), id)
		return err
	}); err != nil {
		t.Fatalf("research artifact: %v", err)
	}
	blobs, err := signet.NewBlobStore(cfg.DBPath + ".blobs")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := blobs.Open(artifact.Digest)
	if err != nil {
		t.Fatalf("research artifact %s: %v", id, err)
	}
	defer func() { _ = stored.Close() }()
	body, err := io.ReadAll(stored)
	if err != nil {
		t.Fatalf("research artifact %s: %v", id, err)
	}
	evidence, err := specify.DecodeResearchEvidence(body)
	if err != nil {
		t.Fatalf("research artifact %s: %v", id, err)
	}
	if evidence.Source.URL != url || evidence.Source.Failure != "" || evidence.Body != scenarioResearchPage {
		t.Fatalf("research artifact %s = %+v, want the page at %s", id, evidence, url)
	}
}

// outboundCall is one call daemoncompose.ScenarioOutbound.Before sees.
type outboundCall struct{ transport, call string }

// outboundHold holds one project's calls on some transports, from start until
// release.
type outboundHold struct {
	project    domain.ProjectID
	transports []string
	// reached receives the first held call, and released closes on release.
	reached  chan outboundCall
	released chan struct{}

	mu      sync.Mutex
	started bool
	ended   bool
	held    int
	// returned counts the held calls that returned.
	returned int
}

func newOutboundHold(project domain.ProjectID, transports []string) *outboundHold {
	return &outboundHold{
		project: project, transports: transports,
		reached: make(chan outboundCall, 1), released: make(chan struct{}),
	}
}

func (h *outboundHold) start() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.started = true
}

func (h *outboundHold) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.ended {
		h.ended = true
		close(h.released)
	}
}

// before is the scenario's Outbound.Before.
func (h *outboundHold) before(project domain.ProjectID, transport, call string) {
	if project != h.project || !slices.Contains(h.transports, transport) || !h.hold(outboundCall{transport, call}) {
		return
	}
	<-h.released
	h.mu.Lock()
	defer h.mu.Unlock()
	h.returned++
}

// hold records the call as held when the hold is on.
func (h *outboundHold) hold(call outboundCall) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.started || h.ended {
		return false
	}
	if h.held == 0 {
		h.reached <- call
	}
	h.held++
	return true
}

// waitReached waits for the first held call.
func (h *outboundHold) waitReached(t *testing.T) outboundCall {
	t.Helper()
	select {
	case call := <-h.reached:
		return call
	case <-time.After(scenarioWaitBound):
		t.Fatalf("project %s reached no held call within %s", h.project, scenarioWaitBound)
		return outboundCall{}
	}
}

// holding reports whether every held call is still held.
func (h *outboundHold) holding() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held > 0 && h.returned == 0
}

const scenarioResearchPage = "A scenario research page.\n"

// researchPage answers every research request with scenarioResearchPage.
type researchPage struct{}

func (researchPage) RoundTrip(request *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK", Request: request,
		Header: http.Header{"Content-Type": {"text/plain"}},
		Body:   io.NopCloser(strings.NewReader(scenarioResearchPage)),
	}, nil
}
