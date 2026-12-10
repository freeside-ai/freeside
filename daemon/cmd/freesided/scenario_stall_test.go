package main

import (
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestScenarioStalledProjectHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	const (
		github, git, research = daemoncompose.OutboundGitHub, daemoncompose.OutboundGit, daemoncompose.OutboundResearch
		provider              = daemoncompose.OutboundProvider
	)
	projects := daemoncompose.TwoProjectsScenario().Projects()
	a, b := projects[0], projects[1]
	for _, row := range []struct {
		name         string
		held         []string
		calls        []string
		armOn        outboundCall
		fromDelivery bool
		judgments    bool
		stopsAt      outboundCall
		answeredAt   string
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
		{
			name: "push", held: []string{git}, calls: []string{"PushHead"}, fromDelivery: true,
			stopsAt: outboundCall{git, "PushHead"},
		},
		{
			name: "github after push", held: []string{github}, armOn: outboundCall{git, "PushHead"}, fromDelivery: true,
			stopsAt: outboundCall{github, "Token"},
		},
		{
			name: "provider", held: []string{provider}, fromDelivery: true, judgments: true,
			stopsAt:    outboundCall{provider, inference.PublicationAuthorExplainSiteID},
			answeredAt: inference.PublicationAuthorExplainSiteID,
		},
		{
			name: "everything with provider", held: []string{github, git, research, provider},
			armOn: outboundCall{provider, inference.TaskNamerSiteID}, judgments: true,
			stopsAt:    outboundCall{provider, inference.TaskNamerSiteID},
			answeredAt: inference.PublicationAuthorExplainSiteID,
		},
		{
			name: "provider at task naming", held: []string{provider},
			armOn: outboundCall{provider, inference.TaskNamerSiteID}, judgments: true,
			stopsAt:    outboundCall{provider, inference.TaskNamerSiteID},
			answeredAt: inference.TaskNamerSiteID,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := newOutboundHold(a.ID, row.held, row.calls, row.armOn)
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
			var logs lockedBuffer
			answers := &judgmentAnswers{}
			if row.judgments {
				two.Judgments = &daemoncompose.ScenarioJudgments{MaxCallsPerSite: 2, Answered: answers.record}
			}
			cfg := scenarioConfig(t, &two)
			if row.judgments {
				cfg.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			}
			h := startDaemon(t, cfg)
			t.Cleanup(func() {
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
			reached := time.Now()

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
			if row.judgments {
				assertNoJudgmentFellBack(t, logs.String(), b.ID)
				assertScenarioAuthored(t, h, other.RunID)
				if !answers.answered(b.ID, row.answeredAt) {
					t.Errorf("B's %s call went unanswered while A's %+v was held", row.answeredAt, row.stopsAt)
				}
			}
			if row.stopsAt.transport == provider {
				if took, timeout := time.Since(reached), judgmentSiteTimeout(t, row.stopsAt.call); took >= timeout {
					t.Errorf("B published %s after A's held call, past its %s site timeout", took, timeout)
				}
			}
			hold.release()
			if err := h.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
		})
	}
}

func approveResearchedSpecification(t *testing.T, h *daemon, run domain.RunID) {
	t.Helper()
	approveScenarioSpecificationItem(t, h, run, domain.SpecificationApprovalItemID(run, 2))
}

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

type outboundCall struct{ transport, call string }

type judgmentAnswers struct {
	mu    sync.Mutex
	sites map[domain.ProjectID][]string
}

func (a *judgmentAnswers) record(project domain.ProjectID, site string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sites == nil {
		a.sites = map[domain.ProjectID][]string{}
	}
	a.sites[project] = append(a.sites[project], site)
}

func (a *judgmentAnswers) answered(project domain.ProjectID, site string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Contains(a.sites[project], site)
}

func assertNoJudgmentFellBack(t *testing.T, logs string, project domain.ProjectID) {
	t.Helper()
	for line := range strings.Lines(logs) {
		if strings.Contains(line, `msg="judgment call fell back"`) && strings.Contains(line, " project="+string(project)+" ") {
			t.Errorf("a judgment call of %s fell back: %s", project, strings.TrimSpace(line))
		}
	}
}

func assertScenarioAuthored(t *testing.T, h *daemon, run domain.RunID) {
	t.Helper()
	var authored []domain.PublicationAuthoring
	if err := h.Store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		authored, err = tx.ListPublicationAuthoringsForRun(t.Context(), run)
		return err
	}); err != nil {
		t.Fatalf("publication authorings: %v", err)
	}
	if len(authored) == 0 {
		t.Errorf("run %s published without an authored pull request", run)
	}
}

func judgmentSiteTimeout(t *testing.T, site string) time.Duration {
	t.Helper()
	for _, candidate := range daemoncompose.JudgmentSites(inference.Budget{}) {
		if candidate.ID == site {
			return candidate.Timeout
		}
	}
	t.Fatalf("no judgment site %s", site)
	return 0
}

type outboundHold struct {
	project    domain.ProjectID
	transports []string
	calls      []string
	armOn      outboundCall
	reached    chan outboundCall
	released   chan struct{}

	mu       sync.Mutex
	started  bool
	armed    bool
	ended    bool
	held     int
	returned int
}

func newOutboundHold(project domain.ProjectID, transports, calls []string, armOn outboundCall) *outboundHold {
	return &outboundHold{
		project: project, transports: transports, calls: calls, armOn: armOn,
		armed:   armOn == outboundCall{},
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

func (h *outboundHold) before(project domain.ProjectID, transport, call string) {
	if project != h.project {
		return
	}
	h.arm(outboundCall{transport, call})
	if !h.matches(transport, call) || !h.hold(outboundCall{transport, call}) {
		return
	}
	<-h.released
	h.mu.Lock()
	defer h.mu.Unlock()
	h.returned++
}

func (h *outboundHold) arm(call outboundCall) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.started && call == h.armOn {
		h.armed = true
	}
}

func (h *outboundHold) matches(transport, call string) bool {
	return slices.Contains(h.transports, transport) && (h.calls == nil || slices.Contains(h.calls, call))
}

func (h *outboundHold) hold(call outboundCall) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.started || !h.armed || h.ended {
		return false
	}
	if h.held == 0 {
		h.reached <- call
	}
	h.held++
	return true
}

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

func (h *outboundHold) holding() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held > 0 && h.returned == 0
}

const scenarioResearchPage = "A scenario research page.\n"

type researchPage struct{}

func (researchPage) RoundTrip(request *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK", Request: request,
		Header: http.Header{"Content-Type": {"text/plain"}},
		Body:   io.NopCloser(strings.NewReader(scenarioResearchPage)),
	}, nil
}
