package publish_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const pastSettle = 11 * time.Minute

var unprovenCommitted = fakeCreateResponse{Status: http.StatusInternalServerError, Commit: true}

var unprovenLost = fakeCreateResponse{Status: http.StatusInternalServerError}

func TestFollowUpFilerFilesAnApprovedFilingOnce(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	run := h.seedRun("run-a", nil, nil)
	approved := h.approve(run, 0)
	declined := h.propose(run, 1, domain.ActionDecline)
	undecided := h.propose(run, 2, "")

	h.mustPass()

	issues := h.forgeIssues()
	if len(issues) != 1 {
		t.Fatalf("forge holds %d issues, want 1", len(issues))
	}
	issue := issues[0]
	if issue.Title != filingTitle(run, 0) || !strings.HasPrefix(issue.Body, "The sync client retries") ||
		strings.Contains(issue.Body, "freeside") ||
		!slices.Equal(issue.Labels, approved.Proposal.FilingProposal.Labels) || len(issue.Labels) != 2 ||
		issue.Milestone == nil || *issue.Milestone != 7 {
		t.Fatalf("created issue = %+v", issue)
	}
	h.assertLedgered(approved.ID, issue.Number)
	for name, instance := range map[string]domain.ProposalInstance{"declined": declined, "undecided": undecided} {
		if intent := h.intent(instance.ID); intent != nil {
			t.Fatalf("%s filing opened intent %+v", name, intent)
		}
	}

	h.advance(pastSettle)
	h.mustPass()
	h.restart()
	h.mustPass()
	if got := h.creates(); got != 1 {
		t.Fatalf("create requests = %d, want 1", got)
	}
}

func TestFollowUpFilerWorkflowClosureBoundaries(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"before intent", "before dispatch", "in flight"} {
		t.Run(boundary, func(t *testing.T) {
			h := newFilingHarness(t)
			run := h.seedRun("closed-run", nil, nil)
			instance := h.approve(run, 0)
			closeRun := func() {
				h.step = nil
				closePublicationWorkflow(t, h.store, run.id)
			}
			if boundary == "before intent" {
				closeRun()
			} else {
				if boundary == "in flight" {
					h.respond(unprovenCommitted)
				}
				h.step = func(name string) {
					if boundary == "before dispatch" && name == "token" && h.intent(instance.ID) != nil ||
						boundary == "in flight" && name == "receive POST "+testRepoPath+"/issues" {
						closeRun()
					}
				}
			}
			h.mustPass()
			if h.step != nil {
				t.Fatal("fixture did not reach the closure boundary")
			}
			h.restart()
			h.advance(pastSettle)
			h.mustPass()
			h.mustPass()
			want := 0
			if boundary == "in flight" {
				want = 1
				issues := h.forgeIssues()
				if len(issues) != 1 {
					t.Fatalf("lost already dispatched issue: %+v", issues)
				}
				h.assertLedgered(instance.ID, issues[0].Number)
			}
			if got := h.creates(); got != want {
				t.Fatalf("create requests = %d, want %d", got, want)
			}
			if want == 0 {
				if intent := h.intent(instance.ID); intent != nil && len(intent.Attempts) != 0 {
					t.Fatalf("losing claim recorded dispatch: %+v", intent.Attempts)
				}
			}
		})
	}
}

func TestFollowUpFilerWorkflowClosureAfterDispatchClaim(t *testing.T) {
	t.Parallel()
	for _, response := range []string{"success", "unproven", "transient rejection"} {
		t.Run(response, func(t *testing.T) {
			h := newFilingHarness(t)
			run := h.seedRun("closed-run", nil, nil)
			instance := h.approve(run, 0)
			publish.CloseWorkflowAtDispatchForTest(t, h.store, h.path, run.id, h.now, true)
			h.open()
			h.step = func(name string) {
				if name == "receive POST "+testRepoPath+"/issues" {
					retired, err := h.filer.RetireClosedForTest(t.Context(), instance.ID)
					if err != nil || retired {
						t.Fatalf("retirement took an active dispatch claim: %t, %v", retired, err)
					}
				}
			}
			switch response {
			case "unproven":
				h.respond(unprovenCommitted)
			case "transient rejection":
				h.respond(fakeCreateResponse{Status: http.StatusTooManyRequests})
			}
			h.mustPass()
			h.step = nil
			if got := h.creates(); got != 1 {
				t.Fatalf("winning claim sent %d requests, want 1", got)
			}
			if err := h.store.Read(t.Context(), func(tx *store.ReadTx) error {
				return tx.RequireRunWorkflowOpen(t.Context(), run.id)
			}); !errors.Is(err, store.ErrTaskWorkflowClosed) {
				t.Fatalf("dispatch did not restore an authentic closure: %v", err)
			}
			h.restart()
			h.advance(pastSettle)
			h.mustPass()
			h.mustPass()
			if got := h.creates(); got != 1 {
				t.Fatalf("closure permitted a fresh dispatch: %d requests", got)
			}
			if response == "transient rejection" {
				intent := h.intent(instance.ID)
				if len(intent.Attempts) != 1 || intent.Attempts[0].Response == nil ||
					intent.Attempts[0].Response.Class != domain.FollowUpFilingResponseTransientRejection ||
					intent.Terminal == nil || intent.Terminal.Outcome != domain.FollowUpFilingRefused {
					t.Fatalf("lost actual rejection or its terminal refusal: %+v", intent)
				}
			} else {
				h.assertLedgered(instance.ID, h.forgeIssues()[0].Number)
			}
		})
	}
}

func TestFollowUpFilerClosureRetiresProvenUnsentReservation(t *testing.T) {
	t.Parallel()
	for _, response := range []string{"never dispatched", "transient rejection", "recorded definite rejection"} {
		t.Run(response, func(t *testing.T) {
			h := newFilingHarness(t)
			run := h.seedRun("old-run", nil, nil)
			instance := h.approve(run, 0)
			h.passUntilCreateToken(instance.ID)
			if response == "transient rejection" {
				h.respond(fakeCreateResponse{Status: http.StatusTooManyRequests})
				h.mustPass()
			}
			if response == "recorded definite rejection" {
				if err := h.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
					if _, err := tx.StartFollowUpFilingAttempt(t.Context(), instance.ID, h.now); err != nil {
						return err
					}
					_, err := tx.RecordFollowUpFilingResponse(t.Context(), instance.ID, domain.FollowUpFilingResponseDefiniteRejection, h.now)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			closePublicationWorkflow(t, h.store, run.id)
			h.restart()
			before := h.creates()
			later := h.approve(h.seedRun("later-run", nil, nil), 0)
			h.advance(pastSettle)
			h.mustPass()
			h.mustPass()
			if got := h.creates(); got != before+1 {
				t.Fatalf("closed reservation blocked later workflow: creates = %d, want %d", got, before+1)
			}
			h.assertLedgered(later.ID, h.forgeIssues()[0].Number)
			intent := h.intent(instance.ID)
			if intent.Terminal == nil || intent.Terminal.Outcome != domain.FollowUpFilingRefused {
				t.Fatalf("proven-unsent intent was not retired: %+v", intent)
			}
			if item := h.healthItem(instance.ID, "follow_up_filing_refused"); item != nil {
				t.Fatalf("closed workflow acquired a notice: %+v", item)
			}
			h.restart()
			h.mustPass()
			if h.creates() != before+1 {
				t.Fatal("restart retried retired work")
			}
		})
	}
}

func TestFollowUpFilerSurvivesAKillInEveryDurableState(t *testing.T) {
	t.Parallel()
	const createPath = "POST " + testRepoPath + "/issues"
	listPath := fmt.Sprintf("GET /repositories/%d/issues", testRepoID)

	t.Run("pinned steps", func(t *testing.T) {
		h := newFilingHarness(t)
		h.approve(h.seedRun("run-a", nil, nil), 0)
		var steps []string
		h.step = func(name string) { steps = append(steps, name) }
		h.mustPass()
		h.step = nil
		want := []string{
			"token", "send GET " + testRepoPath, "receive GET " + testRepoPath,
			"token", "send GET " + testRepoPath + "/milestones", "receive GET " + testRepoPath + "/milestones",
			"token", "send " + listPath, "receive " + listPath,
			"token", "send " + createPath, "receive " + createPath,
		}
		if !slices.Equal(steps, want) {
			t.Fatalf("filing steps = %q, want %q", steps, want)
		}
	})

	dispatched := func(intent *domain.FollowUpFilingIntent) bool {
		return intent != nil && len(intent.Attempts) == 1 && intent.Terminal == nil
	}
	for _, stop := range []struct {
		state string
		step  string
		at    func(*domain.FollowUpFilingIntent) bool
	}{
		{"open intent", "receive " + listPath, func(intent *domain.FollowUpFilingIntent) bool {
			return intent != nil && intent.PreDispatch == nil
		}},
		{"recorded set", "token", func(intent *domain.FollowUpFilingIntent) bool {
			return intent != nil && intent.PreDispatch != nil && len(intent.Attempts) == 0
		}},
		{"dispatched unsent", "send " + createPath, dispatched},
		{"dispatched answered", "receive " + createPath, dispatched},
	} {
		t.Run(stop.state, func(t *testing.T) {
			h := newFilingHarness(t)
			instance := h.approve(h.seedRun("run-a", nil, nil), 0)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stopped := false
			h.step = func(name string) {
				if !stopped && name == stop.step && stop.at(h.intent(instance.ID)) {
					stopped = true
					cancel()
				}
			}
			err := h.filer.Pass(ctx)
			h.step = nil
			if !stopped {
				t.Fatalf("pass never reached %q in state %s", stop.step, stop.state)
			}
			if err == nil {
				t.Fatalf("pass stopped at %q reported no error", stop.step)
			}

			h.restart()
			h.mustPass()
			h.advance(pastSettle)
			h.mustPass()
			h.advance(pastSettle)
			h.mustPass()

			issues := h.forgeIssues()
			if got := h.creates(); got > 1 || len(issues) > 1 {
				t.Fatalf("stopped at %q: %d create requests, %d issues", stop.step, got, len(issues))
			}
			if stop.step == "send "+createPath {
				if len(issues) != 0 {
					t.Fatalf("stopped at %q: forge holds %+v", stop.step, issues)
				}
				h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
				return
			}
			if len(issues) != 1 {
				t.Fatalf("stopped at %q: forge holds %d issues, want 1", stop.step, len(issues))
			}
			h.assertLedgered(instance.ID, issues[0].Number)
		})
	}
}

func TestFollowUpFilerSerializesFilingsInARepository(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	run := h.seedRun("run-a", nil, nil)
	first, second := h.approve(run, 0), h.approve(run, 1)
	h.respond(unprovenCommitted)

	h.mustPass()
	h.mustPass()
	if intent := h.intent(first.ID); intent == nil || intent.Terminal != nil {
		t.Fatalf("first filing intent = %+v, want outstanding", intent)
	}
	if intent := h.intent(second.ID); intent != nil {
		t.Fatalf("second filing opened %+v while the first is outstanding", intent)
	}
	if got := h.creates(); got != 1 {
		t.Fatalf("create requests = %d, want 1", got)
	}

	h.advance(pastSettle)
	h.mustPass()
	issues := h.forgeIssues()
	if len(issues) != 2 {
		t.Fatalf("forge holds %d issues, want 2", len(issues))
	}
	h.assertLedgered(first.ID, issues[0].Number)
	h.assertLedgered(second.ID, issues[1].Number)
}

func TestFollowUpFilerValidatesCandidates(t *testing.T) {
	t.Parallel()
	const adopted, none = "adopted", "ambiguous"
	cases := []struct {
		name          string
		before, after func(h *filingHarness)
		want          string
		wantNumber    int
	}{
		{name: "one candidate", after: func(h *filingHarness) { h.plant(h.botIssue(900)) }, want: adopted, wantNumber: 900},
		{name: "no candidate", want: none},
		{name: "two candidates", after: func(h *filingHarness) {
			h.plant(h.botIssue(900))
			h.plant(h.botIssue(901))
		}, want: none},
		{name: "another account with the bot login", after: func(h *filingHarness) {
			issue := h.botIssue(900)
			issue.UserID = filingBotID + 1
			h.plant(issue)
		}, want: none},
		{name: "a user account with the bot id", after: func(h *filingHarness) {
			issue := h.botIssue(900)
			issue.UserType = "User"
			h.plant(issue)
		}, want: none},
		{name: "created before the intent opened", after: func(h *filingHarness) {
			issue := h.botIssue(900)
			issue.UpdatedAt = issue.CreatedAt
			issue.CreatedAt = issue.CreatedAt.Add(-time.Hour)
			h.plant(issue)
		}, want: none},
		{name: "in the pre-dispatch set", before: func(h *filingHarness) { h.plant(h.botIssue(900)) }, want: none},
		{name: "stamped inside the skew allowance after the create", after: func(h *filingHarness) {
			issue := h.botIssue(900)
			issue.CreatedAt = issue.CreatedAt.Add(-2 * time.Minute)
			h.plant(issue)
		}, want: adopted, wantNumber: 900},
		{name: "stamped inside the skew allowance before the create", before: func(h *filingHarness) {
			issue := h.botIssue(900)
			issue.CreatedAt = issue.CreatedAt.Add(-2 * time.Minute)
			h.plant(issue)
		}, want: none},
		{name: "stamped before the skew allowance", after: func(h *filingHarness) {
			issue := h.botIssue(900)
			issue.UpdatedAt = issue.CreatedAt
			issue.CreatedAt = issue.CreatedAt.Add(-6 * time.Minute)
			h.plant(issue)
		}, want: none},
		{name: "one candidate listed twice", after: func(h *filingHarness) {
			h.plant(h.botIssue(900))
			h.plant(h.botIssue(900))
		}, want: adopted, wantNumber: 900},
		{name: "a pull request", after: func(h *filingHarness) {
			issue := h.botIssue(900)
			issue.IsPR = true
			h.plant(issue)
		}, want: none},
		{name: "one candidate among issues that are not", before: func(h *filingHarness) {
			h.plant(h.botIssue(899))
		}, after: func(h *filingHarness) {
			pull := h.botIssue(901)
			pull.IsPR = true
			h.plant(pull)
			h.plant(h.botIssue(900))
			h.gh.filing.pageSize = 1
		}, want: adopted, wantNumber: 900},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			instance := h.approve(h.seedRun("run-a", nil, nil), 0)
			if tc.before != nil {
				tc.before(h)
			}
			h.respond(unprovenLost)
			h.mustPass()
			if tc.after != nil {
				tc.after(h)
			}

			h.advance(9 * time.Minute)
			h.mustPass()
			if intent := h.intent(instance.ID); intent == nil || intent.Terminal != nil {
				t.Fatalf("intent before the settle interval = %+v, want outstanding", intent)
			}
			h.advance(2 * time.Minute)
			h.mustPass()

			if tc.want == adopted {
				h.assertLedgered(instance.ID, tc.wantNumber)
			} else {
				item := h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
				if !strings.Contains(item.Reason, filingRepo) || !strings.Contains(item.Reason, fmt.Sprint(testRepoID)) {
					t.Fatalf("ambiguous notice %q does not name the repository", item.Reason)
				}
			}
			if got := h.creates(); got != 1 {
				t.Fatalf("create requests = %d, want 1", got)
			}
		})
	}
}

func TestFollowUpFilerBoundsAnIncompleteListing(t *testing.T) {
	t.Parallel()
	t.Run("recovers within the bound", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		instance := h.approve(h.seedRun("run-a", nil, nil), 0)
		h.respond(unprovenCommitted)
		h.mustPass()
		h.advance(pastSettle)
		h.gh.filing.listFailures = 2
		for range 2 {
			if err := h.pass(); err == nil {
				t.Fatal("pass with a failed listing reported no error")
			}
		}
		h.mustPass()
		h.assertLedgered(instance.ID, h.forgeIssues()[0].Number)
	})
	t.Run("ends ambiguous at the bound", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		instance := h.approve(h.seedRun("run-a", nil, nil), 0)
		h.respond(unprovenCommitted)
		h.mustPass()
		h.advance(pastSettle)
		h.gh.filing.listFailures = 3
		for range 2 {
			if err := h.pass(); err == nil {
				t.Fatal("pass with a failed listing reported no error")
			}
		}
		h.mustPass()
		h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
	})
	for name, listStatus := range quiescedJanitorListings {
		t.Run("waits out a quiesced janitor "+name, func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			instance := h.approve(h.seedRun("run-a", nil, nil), 0)
			h.respond(unprovenCommitted)
			h.mustPass()
			h.advance(pastSettle)
			covered := h.tokens
			h.tokens = quiescedTokenSource(t, listStatus)
			for range 4 {
				if err := h.pass(); err == nil {
					t.Fatal("a pass without coverage reported no error")
				}
			}
			h.tokens = covered
			h.mustPass()
			h.assertLedgered(instance.ID, h.forgeIssues()[0].Number)
		})
	}
	t.Run("a repository that now resolves elsewhere", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		instance := h.approve(h.seedRun("run-a", nil, nil), 0)
		h.respond(unprovenCommitted)
		h.mustPass()
		h.advance(pastSettle)
		h.gh.repositoryID = testRepoID + 1
		for range 2 {
			if err := h.pass(); err == nil {
				t.Fatal("pass against a rebound repository reported no error")
			}
		}
		h.mustPass()
		h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
	})
}

var quiescedJanitorListings = map[string]int{
	"after a covering pass":                    http.StatusOK,
	"after a pass GitHub failed":               http.StatusBadGateway,
	"after a pass that found the listing gone": http.StatusNotFound,
}

type resolvedTokenSource struct {
	resolver *publish.InstallationResolver
	covered  publish.TokenSource
}

func (s resolvedTokenSource) Token(ctx context.Context, repo string) (publish.InstallationToken, error) {
	if _, err := s.resolver.ResolveRegistration(ctx, "operator", 501); err != nil {
		return publish.InstallationToken{}, fmt.Errorf("resolve: %w", err)
	}
	return s.covered.Token(ctx, repo)
}

func quiescedTokenSource(t *testing.T, listStatus int) publish.TokenSource {
	t.Helper()
	h := newStrikeFixture(t, &heldTokenForge{now: fixedNow()})
	if listStatus != http.StatusOK {
		h.forge.listStatuses = []int{listStatus}
	}
	j, _ := h.start(t)
	if err := errors.Join(j.RunScheduledPass(t.Context()), j.Quiesce(t.Context())); err != nil {
		t.Fatal(err)
	}
	h.forge.advance(time.Minute)
	return resolvedTokenSource{
		resolver: publish.NewInstallationResolverWithJanitor(h.ks, h.srv.Client(), h.srv.URL, h.forge.clock, j),
		covered:  testTokenSource(),
	}
}

func TestFollowUpFilerRequiresRepositoryMembership(t *testing.T) {
	t.Parallel()
	const target = "http://github.test/repos/" + filingRepo
	invalid := map[string]map[string]string{
		"foreign repository":       {"repository_url": "http://github.test/repos/owner/foreign", "url": "http://github.test/repos/owner/foreign/issues/500"},
		"missing repository":       {"repository_url": ""},
		"missing issue URL":        {"url": ""},
		"malformed URL":            {"url": "://SECRET-URL"},
		"contradictory repository": {"repository_url": "http://github.test/repos/owner/foreign"},
		"contradictory issue":      {"url": "http://github.test/repos/owner/foreign/issues/500"},
		"wrong number":             {"url": target + "/issues/501"},
		"foreign origin":           {"repository_url": "http://foreign.test/repos/" + filingRepo},
	}
	for name, membership := range invalid {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("create remains unproven then recovers after restart", func(t *testing.T) {
				h := newFilingHarness(t)
				instance := h.approve(h.seedRun("run-a", nil, nil), 0)
				h.respond(fakeCreateResponse{Membership: membership})
				h.mustPass()
				if h.filed(instance.ID) != nil || h.intent(instance.ID).Terminal != nil {
					t.Fatal("invalid create response was accepted")
				}
				h.restart()
				h.advance(pastSettle)
				h.mustPass()
				h.assertLedgered(instance.ID, 500)
				if h.creates() != 1 {
					t.Fatal("unproven create was resent")
				}
			})
			t.Run("pre-dispatch listing sends nothing", func(t *testing.T) {
				h := newFilingHarness(t)
				instance := h.approve(h.seedRun("run-a", nil, nil), 0)
				issue := h.botIssue(500)
				issue.Membership = membership
				h.plant(issue)
				if err := h.pass(); err == nil || strings.Contains(err.Error(), "SECRET-URL") {
					t.Fatalf("invalid listing error = %v", err)
				}
				if h.creates() != 0 || h.filed(instance.ID) != nil {
					t.Fatal("invalid listing allowed filing")
				}
			})
			t.Run("invalid later page prevents partial adoption", func(t *testing.T) {
				h := newFilingHarness(t)
				instance := h.approve(h.seedRun("run-a", nil, nil), 0)
				h.respond(unprovenLost)
				h.mustPass()
				h.plant(h.botIssue(500))
				issue := h.botIssue(500)
				issue.Membership = membership
				h.plant(issue)
				h.gh.filing.pageSize = 1
				h.restart()
				h.advance(pastSettle)
				for range 2 {
					if err := h.pass(); err == nil {
						t.Fatal("invalid page reported success")
					}
					if h.filed(instance.ID) != nil {
						t.Fatal("partial listing was adopted")
					}
				}
				h.mustPass()
				h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
				if h.creates() != 1 {
					t.Fatal("unproven create was resent")
				}
			})
		})
	}
}

func TestFollowUpFilerRejectsEmptyNextLink(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	instance := h.approve(h.seedRun("run-a", nil, nil), 0)
	h.respond(unprovenLost)
	h.mustPass()
	h.plant(h.botIssue(500))
	h.gh.filing.rawLink = `<>; rel="next"`
	h.advance(pastSettle)
	for range 2 {
		before := h.gh.filing.listRequests
		if err := h.pass(); err == nil || h.filed(instance.ID) != nil || h.gh.filing.listRequests != before+1 {
			t.Fatalf("empty next link: error %v, ledger %+v, requests %d", err, h.filed(instance.ID), h.gh.filing.listRequests-before)
		}
	}
	h.mustPass()
	h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
	if h.creates() != 1 {
		t.Fatal("unproven create was resent")
	}
}

func TestFollowUpFilerKeepsListingOnTheResolvedRepository(t *testing.T) {
	t.Parallel()
	for _, laterPage := range []bool{false, true} {
		t.Run(fmt.Sprintf("later page=%t", laterPage), func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			instance := h.approve(h.seedRun("run-a", nil, nil), 0)
			if laterPage {
				h.plant(h.botIssue(499))
			}
			h.respond(unprovenLost)
			h.mustPass()
			if laterPage {
				h.plant(h.botIssue(500))
				h.gh.filing.pageSize = 1
				h.gh.filing.namedNext = true
			}
			h.step = func(name string) {
				if name == "receive GET "+testRepoPath {
					h.gh.filing.reboundIssues = []fakeFiledIssue{h.botIssue(501)}
				}
			}
			h.advance(pastSettle)
			h.mustPass()
			if h.gh.filing.reboundIssues == nil || h.gh.filing.reboundReads != 0 || h.creates() != 1 {
				t.Fatalf("rebound issues = %+v, replacement reads = %d, creates = %d", h.gh.filing.reboundIssues, h.gh.filing.reboundReads, h.creates())
			}
			if laterPage {
				h.assertLedgered(instance.ID, 500)
			} else {
				h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
			}
		})
	}
}

func TestFollowUpFilerRejectsForeignCollectionLinks(t *testing.T) {
	t.Parallel()
	for _, next := range []string{
		"/repos/owner/foreign/issues?page=2",
		"/repos/" + filingRepo + "/pulls?page=2",
		"/repos/" + filingRepo + "/issues/500/comments?page=2",
		"/repos/" + filingRepo + "/issues-extra?page=2",
		"/repos/" + filingRepo + "/issues?state=all&creator=attacker&per_page=100&page=2",
		"/repos/" + filingRepo + "/issues?state=all&per_page=100&page=999",
	} {
		for _, candidate := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s candidate=%t", next, candidate), func(t *testing.T) {
				t.Parallel()
				h := newFilingHarness(t)
				instance := h.approve(h.seedRun("run-a", nil, nil), 0)
				h.gh.filing.nextPath = next
				if err := h.pass(); err == nil || h.creates() != 0 || h.filed(instance.ID) != nil || h.gh.filing.foreignReads != 0 {
					t.Fatalf("foreign pre-dispatch link: error %v, creates %d", err, h.creates())
				}
				h.gh.filing.nextPath = ""
				h.respond(unprovenLost)
				h.mustPass()
				if candidate {
					h.plant(h.botIssue(500))
				}
				h.gh.filing.nextPath = next
				h.advance(pastSettle)
				for range 2 {
					if err := h.pass(); err == nil {
						t.Fatal("foreign link reported success")
					}
					if h.filed(instance.ID) != nil {
						t.Fatal("partial listing was adopted")
					}
				}
				h.mustPass()
				h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
				if h.gh.filing.foreignReads != 0 {
					t.Fatal("requested a foreign collection")
				}
				if h.creates() != 1 {
					t.Fatal("unproven create was resent")
				}
			})
		}
	}
}

func TestFollowUpFilerHoldsAFilingToItsDispatchingIdentity(t *testing.T) {
	t.Parallel()
	assertCreates := func(t *testing.T, h *filingHarness, want int) {
		t.Helper()
		h.advance(pastSettle)
		h.mustPass()
		h.restart()
		h.mustPass()
		if got := h.creates(); got != want {
			t.Fatalf("create requests = %d, want %d", got, want)
		}
	}
	t.Run("an unproven create adopts nothing under another App", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		instance := h.approve(h.seedRun("run-a", nil, nil), 0)
		h.respond(unprovenCommitted)
		h.mustPass()
		h.reregister()
		h.plant(h.otherBotIssue(900))
		h.advance(pastSettle)
		h.mustPass()

		item := h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
		for _, id := range []int64{filingBotID, otherFilingBotID} {
			if !strings.Contains(item.Reason, fmt.Sprint(id)) {
				t.Fatalf("ambiguous notice %q does not name bot user %d", item.Reason, id)
			}
		}
		assertCreates(t, h, 1)
		h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
	})
	t.Run("a filing that sent nothing is refused under another App", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		instance := h.approve(h.seedRun("run-a", nil, nil), 0)
		h.passUntilCreateToken(instance.ID)
		h.restart()
		h.reregister()
		h.mustPass()

		h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
			domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
		assertCreates(t, h, 0)
	})
	t.Run("a registration that changes as the create is built sends nothing", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		instance := h.approve(h.seedRun("run-a", nil, nil), 0)
		h.atCreateToken(h.reregister)
		h.mustPass()
		h.step = nil

		h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
			domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
		if intent := h.intent(instance.ID); intent.PreDispatch == nil ||
			intent.PreDispatch.BotUserID == nil || *intent.PreDispatch.BotUserID != filingBotID {
			t.Fatalf("intent = %+v, want a set listed under bot user %d", intent, filingBotID)
		}
		assertCreates(t, h, 0)
	})
	t.Run("a transient rejection is not retried under another App", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		instance := h.approve(h.seedRun("run-a", nil, nil), 0)
		h.respond(fakeCreateResponse{Status: http.StatusTooManyRequests})
		h.mustPass()
		h.reregister()
		h.advance(time.Minute)
		h.mustPass()

		h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
			domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
		assertCreates(t, h, 1)
	})
	t.Run("a refusal frees the repository for a filing under the new App", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		run := h.seedRun("run-a", nil, nil)
		instance, next := h.approve(run, 0), h.approve(run, 1)
		h.passUntilCreateToken(instance.ID)
		h.restart()
		h.reregister()
		h.mustPass()

		h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
			domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
		if intent := h.intent(next.ID); intent == nil || intent.PreDispatch == nil ||
			intent.PreDispatch.BotUserID == nil || *intent.PreDispatch.BotUserID != otherFilingBotID {
			t.Fatalf("next filing's intent = %+v, want a set listed under bot user %d", intent, otherFilingBotID)
		}
	})
}

func TestFollowUpFilerFailsClosedWithoutARecordedIdentity(t *testing.T) {
	t.Parallel()
	t.Run("an unproven create ends ambiguous", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		instance := h.approve(h.seedRun("run-a", nil, nil), 0)
		h.respond(unprovenCommitted)
		h.mustPass()
		h.forgetIdentity(instance.ID)
		h.advance(pastSettle)
		h.mustPass()

		h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
		if got := h.creates(); got != 1 {
			t.Fatalf("create requests = %d, want 1", got)
		}
	})
	t.Run("a filing that sent nothing is refused", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		instance := h.approve(h.seedRun("run-a", nil, nil), 0)
		h.passUntilCreateToken(instance.ID)
		h.forgetIdentity(instance.ID)
		h.mustPass()

		h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
			domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
		if got := h.creates(); got != 0 {
			t.Fatalf("create requests = %d, want 0", got)
		}
	})
	t.Run("a transient rejection is not retried", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		instance := h.approve(h.seedRun("run-a", nil, nil), 0)
		h.respond(fakeCreateResponse{Status: http.StatusTooManyRequests})
		h.mustPass()
		h.forgetIdentity(instance.ID)
		h.advance(time.Minute)
		h.mustPass()

		h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
			domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
		if got := h.creates(); got != 1 {
			t.Fatalf("create requests = %d, want 1", got)
		}
	})
	offline := map[string]struct {
		arrange func(h *filingHarness, id domain.ProposalInstanceID)
		outcome domain.FollowUpFilingOutcome
		reason  domain.FollowUpFilingRefusalReason
		code    string
	}{
		"an unproven create": {
			func(h *filingHarness, _ domain.ProposalInstanceID) {
				h.respond(unprovenCommitted)
				h.mustPass()
			},
			domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous",
		},
		"a filing that sent nothing": {
			func(h *filingHarness, id domain.ProposalInstanceID) { h.passUntilCreateToken(id) },
			domain.FollowUpFilingRefused, domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused",
		},
		"a transient rejection": {
			func(h *filingHarness, _ domain.ProposalInstanceID) {
				h.respond(fakeCreateResponse{Status: http.StatusTooManyRequests})
				h.mustPass()
				h.advance(time.Minute)
			},
			domain.FollowUpFilingRefused, domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused",
		},
	}
	for name, c := range offline {
		t.Run(name+" is decided without reaching GitHub", func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			instance := h.approve(h.seedRun("run-a", nil, nil), 0)
			c.arrange(h, instance.ID)
			h.forgetIdentity(instance.ID)
			h.step = func(name string) { t.Errorf("the pass reached outside the store: %s", name) }
			h.mustPass()

			h.assertTerminal(instance.ID, c.outcome, c.reason, c.code)
		})
	}
}

func TestFollowUpFilerAmbiguousRepositoryAdoptsNothing(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	run := h.seedRun("run-a", nil, nil)
	first := h.approve(run, 0)
	h.respond(unprovenLost)
	h.mustPass()
	h.advance(pastSettle)
	h.mustPass()
	h.assertTerminal(first.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")

	second := h.approve(run, 1)
	h.respond(unprovenCommitted)
	h.mustPass()
	h.mustPass()
	h.assertTerminal(second.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")

	third := h.approve(run, 2)
	h.mustPass()
	issues := h.forgeIssues()
	h.assertLedgered(third.ID, issues[len(issues)-1].Number)
	if got := h.creates(); got != 3 {
		t.Fatalf("create requests = %d, want 3", got)
	}
}

func TestFollowUpFilerRefusesADefiniteRejection(t *testing.T) {
	t.Parallel()
	for _, status := range []int{
		http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity,
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			run := h.seedRun("run-a", nil, nil)
			instance, next := h.approve(run, 0), h.approve(run, 1)
			h.respond(fakeCreateResponse{Status: status, Body: `{"message":"Validation Failed: SECRET-BODY"}`})
			h.mustPass()
			item := h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
				domain.FollowUpFilingRefusalDefiniteRejection, "follow_up_filing_refused")
			if !strings.Contains(item.Reason, fmt.Sprint(status)) || strings.Contains(item.Reason, "SECRET-BODY") {
				t.Fatalf("refusal notice = %q", item.Reason)
			}
			h.assertLedgered(next.ID, h.forgeIssues()[0].Number)
			h.advance(pastSettle)
			h.mustPass()
			if got := h.creates(); got != 2 {
				t.Fatalf("create requests = %d, want 2", got)
			}
		})
	}
}

func TestFollowUpFilerRetriesATransientRejectionWithinTheBound(t *testing.T) {
	t.Parallel()
	transient := map[string]fakeCreateResponse{
		"429":                      {Status: http.StatusTooManyRequests},
		"403 rate limit exhausted": {Status: http.StatusForbidden, Header: map[string]string{"X-RateLimit-Remaining": "0"}},
		"403 retry-after":          {Status: http.StatusForbidden, Header: map[string]string{"Retry-After": "60"}},
	}
	for name, response := range transient {
		t.Run(name+" spends the bound", func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			instance := h.approve(h.seedRun("run-a", nil, nil), 0)
			h.respond(response, response, response)
			for attempt := 1; attempt <= 3; attempt++ {
				h.mustPass()
				h.advance(30 * time.Second)
				h.mustPass()
				if got := h.creates(); got != attempt {
					t.Fatalf("create requests after attempt %d = %d", attempt, got)
				}
				h.advance(31 * time.Second)
			}
			h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
				domain.FollowUpFilingRefusalRetryBoundSpent, "follow_up_filing_refused")
			h.advance(pastSettle)
			h.mustPass()
			if got := h.creates(); got != 3 {
				t.Fatalf("create requests = %d, want 3", got)
			}
		})
		t.Run(name+" then files", func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			instance := h.approve(h.seedRun("run-a", nil, nil), 0)
			h.respond(response)
			h.mustPass()
			h.restart()
			h.mustPass()
			if got := h.creates(); got != 1 {
				t.Fatalf("create requests inside the backoff = %d, want 1", got)
			}
			h.advance(time.Minute)
			h.mustPass()
			h.assertLedgered(instance.ID, h.forgeIssues()[0].Number)
		})
	}
}

func TestFollowUpFilerNeverResendsAnUnprovenCreate(t *testing.T) {
	t.Parallel()
	foreign := `{"number":1,"repository_url":"http://github.test/repos/freeside-ai/evidence-repo","url":"http://github.test/repos/freeside-ai/evidence-repo/issues/1","user":{"id":1,"type":"User"},"created_at":"2026-09-02T12:00:00Z"}`
	unproven := map[string]fakeCreateResponse{
		"500":                           {Status: http.StatusInternalServerError},
		"502":                           {Status: http.StatusBadGateway},
		"503":                           {Status: http.StatusServiceUnavailable},
		"200":                           {Status: http.StatusOK},
		"202":                           {Status: http.StatusAccepted},
		"409":                           {Status: http.StatusConflict},
		"201 that is not an issue":      {Body: `{"message":"ok"}`},
		"201 that is not JSON":          {Body: `<html>`},
		"201 for another account":       {Body: foreign},
		"transport error after sending": {Drop: true},
	}
	for name, response := range unproven {
		for _, committed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s committed=%t", name, committed), func(t *testing.T) {
				t.Parallel()
				h := newFilingHarness(t)
				instance := h.approve(h.seedRun("run-a", nil, nil), 0)
				create := response
				create.Commit = committed
				h.respond(create)
				h.mustPass()
				if !committed {
					h.gh.filing.issues = nil
				}
				h.mustPass()
				h.advance(pastSettle)
				h.mustPass()
				if committed {
					h.assertLedgered(instance.ID, h.forgeIssues()[0].Number)
				} else {
					h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
				}
				h.advance(pastSettle)
				h.mustPass()
				if got := h.creates(); got != 1 {
					t.Fatalf("create requests = %d, want 1", got)
				}
			})
		}
	}
}

func TestFollowUpFilerDoesNotFileAnInstanceThatFailsTheScreen(t *testing.T) {
	t.Parallel()
	const rejected = "Closes #12. Ask @octocat."
	assertNotFiled := func(t *testing.T, h *filingHarness, instance domain.ProposalInstance, creates int) {
		t.Helper()
		if err := h.pass(); err == nil || !strings.Contains(err.Error(), string(instance.ID)) {
			t.Fatalf("pass over a rewritten instance = %v, want an error naming it", err)
		}
		item := h.healthItem(instance.ID, "follow_up_filing_unreadable")
		if item == nil || !strings.Contains(item.Reason, string(instance.ID)) || strings.Contains(item.Reason, "octocat") {
			t.Fatalf("rewritten filing notice = %+v", item)
		}
		if !strings.Contains(item.Reason, "the issue may exist") {
			t.Fatalf("rewritten filing notice does not warn that an issue may exist: %q", item.Reason)
		}
		for _, issue := range h.forgeIssues() {
			if issue.Body == rejected {
				t.Fatalf("the rewritten body reached the forge: %+v", issue)
			}
		}
		if got := h.creates(); got != creates {
			t.Fatalf("create requests = %d, want %d", got, creates)
		}
	}
	t.Run("before the intent opens", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		run := h.seedRun("run-a", nil, nil)
		rewritten, intact := h.approve(run, 0), h.approve(run, 1)
		h.rewriteBody(rewritten, run, 0, rejected)

		assertNotFiled(t, h, rewritten, 1)
		if intent := h.intent(intact.ID); intent == nil {
			t.Fatal("the intact filing opened no intent")
		}
		h.assertLedgered(intact.ID, h.forgeIssues()[0].Number)

		h.assertNotice(rewritten.ID, "follow_up_filing_unreadable", domain.StatusOpen)
		h.rewriteBody(rewritten, run, 0, filingBody)
		h.mustPass()
		h.assertLedgered(rewritten.ID, h.forgeIssues()[1].Number)
		h.assertNotice(rewritten.ID, "follow_up_filing_unreadable", domain.StatusResolved)
	})
	t.Run("after the intent opens", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		run := h.seedRun("run-a", nil, nil)
		rewritten := h.approve(run, 0)
		h.respond(fakeCreateResponse{Status: http.StatusTooManyRequests})
		h.mustPass()
		h.rewriteBody(rewritten, run, 0, rejected)
		h.advance(pastSettle)

		assertNotFiled(t, h, rewritten, 1)

		behind := h.approve(run, 1)
		assertNotFiled(t, h, rewritten, 1)
		h.advance(16 * time.Minute)
		assertNotFiled(t, h, rewritten, 1)
		if intent := h.intent(behind.ID); intent != nil {
			t.Fatalf("filing behind an unreadable intent opened %+v", intent)
		}
		if h.healthItem(behind.ID, "follow_up_filing_stalled") == nil {
			t.Fatal("filing behind an unreadable intent raised no stall notice")
		}
		if h.healthItem(rewritten.ID, "follow_up_filing_stalled") != nil {
			t.Fatal("the unreadable filing raised a stall notice beside its own")
		}
	})
}

func TestFollowUpFilerWaitingNoticeClearsWhileRepositoryBusy(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	run := h.seedRun("run-a", map[string]string{
		"follow_up_filing.max_per_day": "1", "follow_up_filing.settle_interval": "72h",
	}, nil)
	older, held := h.approve(run, 0), h.approve(run, 2)
	h.respond(unprovenCommitted)
	h.mustPass()
	h.assertNotice(held.ID, "follow_up_filing_waiting", domain.StatusOpen)
	first := *h.healthItem(held.ID, "follow_up_filing_waiting")
	h.mustPass()
	if item := h.healthItem(held.ID, "follow_up_filing_waiting"); item.ItemVersion != first.ItemVersion {
		t.Fatalf("repeated capped pass changed waiting item: %+v", item)
	}
	h.restart()
	h.advance(24*time.Hour + time.Second)
	h.mustPass()
	h.assertNotice(held.ID, "follow_up_filing_waiting", domain.StatusResolved)
	if intent := h.intent(older.ID); intent == nil || intent.Terminal != nil {
		t.Fatalf("older intent = %+v, want outstanding", intent)
	}
	if intent := h.intent(held.ID); intent != nil || h.creates() != 1 {
		t.Fatalf("uncapped busy filing: intent = %+v, creates = %d", intent, h.creates())
	}

	h.restart()
	ahead := h.approve(run, 1)
	h.mustPass()
	h.assertNotice(held.ID, "follow_up_filing_waiting", domain.StatusResolved)
	if intent := h.intent(ahead.ID); intent != nil || h.creates() != 1 ||
		h.healthItem(ahead.ID, "follow_up_filing_waiting") != nil {
		t.Fatalf("new uncapped busy filing: intent = %+v, creates = %d", intent, h.creates())
	}
	h.advance(48 * time.Hour)
	h.mustPass()
	h.assertLedgered(older.ID, h.forgeIssues()[0].Number)
	h.assertLedgered(ahead.ID, h.forgeIssues()[1].Number)
	h.assertNotice(held.ID, "follow_up_filing_waiting", domain.StatusResolved)
	h.assertNotice(held.ID, "follow_up_filing_waiting/2", domain.StatusOpen)
	h.restart()
	h.mustPass()
	h.assertNotice(held.ID, "follow_up_filing_waiting/2", domain.StatusOpen)
	if intent := h.intent(held.ID); intent != nil || h.creates() != 2 ||
		h.healthItem(held.ID, "follow_up_filing_waiting/3") != nil {
		t.Fatalf("recurrent cap: intent = %+v, creates = %d", intent, h.creates())
	}
}

func TestFollowUpFilerWaitingNoticeSurvivesStoreErrors(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"cap count read", "intent insert"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			run := h.seedRun("run-a", map[string]string{
				"follow_up_filing.max_per_day": "1", "follow_up_filing.settle_interval": "72h",
			}, nil)
			older, held := h.approve(run, 0), h.approve(run, 1)
			if fault == "cap count read" {
				h.respond(unprovenCommitted)
			}
			h.mustPass()
			h.assertNotice(held.ID, "follow_up_filing_waiting", domain.StatusOpen)
			first := *h.healthItem(held.ID, "follow_up_filing_waiting")

			setNumbers := func(numbers string) {
				h.raw(func(raw *sql.DB) {
					var trigger string
					if err := raw.QueryRow(`SELECT sql FROM sqlite_master
						WHERE name = 'follow_up_filing_intents_recorded_update'`).Scan(&trigger); err != nil {
						t.Fatal(err)
					}
					if _, err := raw.Exec(`DROP TRIGGER follow_up_filing_intents_recorded_update`); err != nil {
						t.Fatal(err)
					}
					if _, err := raw.Exec(`UPDATE follow_up_filing_intents SET pre_dispatch_issue_numbers = ?
						WHERE instance_id = ?`, numbers, older.ID); err != nil {
						t.Fatal(err)
					}
					if _, err := raw.Exec(trigger); err != nil {
						t.Fatal(err)
					}
				})
			}
			if fault == "cap count read" {
				setNumbers("invalid-json")
			} else {
				h.advance(24*time.Hour + time.Second)
				h.raw(func(raw *sql.DB) {
					if _, err := raw.Exec(`CREATE TRIGGER fail_filing_intent_insert
						BEFORE INSERT ON follow_up_filing_intents
						BEGIN SELECT RAISE(ABORT, 'injected intent insert failure'); END`); err != nil {
						t.Fatal(err)
					}
				})
			}
			for range 2 {
				if err := h.pass(); err == nil || !strings.Contains(err.Error(), string(held.ID)) {
					t.Fatalf("faulted pass = %v, want error naming held filing", err)
				}
				h.assertNotice(held.ID, "follow_up_filing_waiting", domain.StatusOpen)
				if item := h.healthItem(held.ID, "follow_up_filing_waiting"); item.ItemVersion != first.ItemVersion {
					t.Fatalf("store error changed waiting item: %+v", item)
				}
				if intent := h.intent(held.ID); intent != nil || h.creates() != 1 ||
					h.healthItem(held.ID, "follow_up_filing_waiting/2") != nil {
					t.Fatalf("faulted filing: intent = %+v, creates = %d", intent, h.creates())
				}
			}
			if fault == "cap count read" {
				setNumbers("[]")
				h.mustPass()
				h.assertNotice(held.ID, "follow_up_filing_waiting", domain.StatusOpen)
				if h.healthItem(held.ID, "follow_up_filing_waiting/2") != nil {
					t.Fatal("recovering with the cap still in force opened another occurrence")
				}
				h.advance(24*time.Hour + time.Second)
				h.mustPass()
				if intent := h.intent(held.ID); intent != nil || h.creates() != 1 {
					t.Fatalf("recovered busy filing: intent = %+v, creates = %d", intent, h.creates())
				}
			} else {
				h.raw(func(raw *sql.DB) {
					if _, err := raw.Exec(`DROP TRIGGER fail_filing_intent_insert`); err != nil {
						t.Fatal(err)
					}
				})
				h.mustPass()
				h.assertLedgered(held.ID, h.forgeIssues()[1].Number)
			}
			h.assertNotice(held.ID, "follow_up_filing_waiting", domain.StatusResolved)
		})
	}
}

func TestFollowUpFilerRateCap(t *testing.T) {
	t.Parallel()
	t.Run("set", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		run := h.seedRun("run-a", map[string]string{"follow_up_filing.max_per_day": "2"}, nil)
		filings := []domain.ProposalInstance{h.approve(run, 0), h.approve(run, 1), h.approve(run, 2)}
		h.mustPass()
		h.mustPass()
		if got := h.creates(); got != 2 {
			t.Fatalf("create requests = %d, want 2", got)
		}
		if intent := h.intent(filings[2].ID); intent != nil {
			t.Fatalf("capped filing opened %+v", intent)
		}
		item := h.healthItem(filings[2].ID, "follow_up_filing_waiting")
		if item == nil || !strings.Contains(item.Reason, "follow_up_filing.max_per_day") ||
			!strings.Contains(item.Reason, filingRepo) {
			t.Fatalf("capped filing notice = %+v", item)
		}

		h.advance(24*time.Hour - time.Second)
		h.mustPass()
		if got := h.creates(); got != 2 {
			t.Fatalf("create requests inside the window = %d, want 2", got)
		}
		h.assertNotice(filings[2].ID, "follow_up_filing_waiting", domain.StatusOpen)
		h.advance(2 * time.Second)
		h.mustPass()
		h.assertLedgered(filings[2].ID, h.forgeIssues()[2].Number)
		h.assertNotice(filings[2].ID, "follow_up_filing_waiting", domain.StatusResolved)
	})
	t.Run("intent opened before the window", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		run := h.seedRun("run-a", map[string]string{"follow_up_filing.max_per_day": "1"}, nil)
		delayed, held := h.approve(run, 0), h.approve(run, 1)
		working := h.tokens
		h.tokens = errTokenSource{&publish.APIError{
			Status: http.StatusInternalServerError, RequestPath: "/app/installations/1/access_tokens",
		}}
		if err := h.pass(); err == nil {
			t.Fatal("pass with a failing token mint reported no error")
		}
		if intent := h.intent(delayed.ID); intent == nil || len(intent.Attempts) != 0 {
			t.Fatalf("delayed intent = %+v, want open with no attempt", intent)
		}
		h.advance(25 * time.Hour)
		h.tokens = working
		h.mustPass()
		h.mustPass()
		h.assertLedgered(delayed.ID, h.forgeIssues()[0].Number)
		if got := h.creates(); got != 1 {
			t.Fatalf("create requests = %d, want 1", got)
		}
		if intent := h.intent(held.ID); intent != nil || h.healthItem(held.ID, "follow_up_filing_waiting") == nil {
			t.Fatalf("held filing: intent = %+v, want a waiting notice and no intent", intent)
		}
	})
	t.Run("default", func(t *testing.T) {
		t.Parallel()
		h := newFilingHarness(t)
		for _, name := range []string{"run-a", "run-b", "run-c"} {
			run := h.seedRun(name, nil, nil)
			for finding := range 4 {
				h.approve(run, finding)
			}
		}
		h.mustPass()
		h.mustPass()
		if got := h.creates(); got != 10 {
			t.Fatalf("create requests = %d, want the default cap of 10", got)
		}
	})
}

func TestFollowUpFilerRefusalAfterAWaitHasItsOwnNotice(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	run := h.seedRun("run-a", map[string]string{
		"follow_up_filing.max_per_day": "1", "follow_up_filing.max_per_run": "1",
	}, nil)
	h.approve(run, 0)
	held := h.approve(run, 1)
	h.mustPass()
	if h.healthItem(held.ID, "follow_up_filing_waiting") == nil || h.intent(held.ID) != nil {
		t.Fatalf("held filing: intent = %+v, want a waiting notice and no intent", h.intent(held.ID))
	}
	h.advance(24*time.Hour + time.Second)
	h.mustPass()
	h.assertNotice(held.ID, "follow_up_filing_waiting", domain.StatusResolved)
	h.mustPass()
	h.assertTerminal(held.ID, domain.FollowUpFilingRefused,
		domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_capped")
	if got := h.creates(); got != 1 {
		t.Fatalf("create requests = %d, want 1", got)
	}
}

func TestFollowUpFilerToleratesAClockAheadOfTheForge(t *testing.T) {
	t.Parallel()
	skewed := func(t *testing.T, behind time.Duration) (*filingHarness, domain.ProposalInstance) {
		h := newFilingHarness(t)
		h.advance(700 * time.Millisecond)
		h.gh.filing.now = func() time.Time { return h.now.Add(-behind) }
		return h, h.approve(h.seedRun("run-a", nil, nil), 0)
	}
	t.Run("create response", func(t *testing.T) {
		t.Parallel()
		h, instance := skewed(t, 90*time.Second)
		h.mustPass()
		h.assertLedgered(instance.ID, h.forgeIssues()[0].Number)
	})
	t.Run("settled listing", func(t *testing.T) {
		t.Parallel()
		h, instance := skewed(t, 90*time.Second)
		h.respond(unprovenCommitted)
		h.mustPass()
		h.advance(pastSettle)
		h.mustPass()
		h.assertLedgered(instance.ID, h.forgeIssues()[0].Number)
	})
	t.Run("beyond the allowance", func(t *testing.T) {
		t.Parallel()
		h, instance := skewed(t, 6*time.Minute)
		h.mustPass()
		h.advance(pastSettle)
		h.mustPass()
		h.assertTerminal(instance.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
		if got := h.creates(); got != 1 {
			t.Fatalf("create requests = %d, want 1", got)
		}
	})
}

func TestFollowUpFilerNoticesAStalledFiling(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	run := h.seedRun("run-a", nil, nil)
	stalled, behind := h.approve(run, 0), h.approve(run, 1)
	working := h.tokens
	failing := errTokenSource{&publish.APIError{
		Status: http.StatusForbidden, RequestPath: "/app/installations/1/access_tokens",
	}}
	h.tokens = failing
	for range 3 {
		if err := h.pass(); err == nil {
			t.Fatal("pass with a failing token mint reported no error")
		}
		h.advance(4 * time.Minute)
	}
	if item := h.healthItem(stalled.ID, "follow_up_filing_stalled"); item != nil {
		t.Fatalf("stall notice before the interval: %+v", item)
	}
	h.advance(4 * time.Minute)
	if err := h.pass(); err == nil {
		t.Fatal("pass with a failing token mint reported no error")
	}
	item := h.healthItem(stalled.ID, "follow_up_filing_stalled")
	if item == nil || !strings.Contains(item.Reason, string(stalled.ID)) {
		t.Fatalf("stall notice = %+v", item)
	}
	if intent := h.intent(stalled.ID); intent == nil || intent.Terminal != nil || len(intent.Attempts) != 0 {
		t.Fatalf("stalled intent = %+v, want open with no attempt", intent)
	}
	if intent := h.intent(behind.ID); intent != nil || h.creates() != 0 {
		t.Fatalf("filing behind the stalled one opened %+v; create requests = %d", intent, h.creates())
	}

	h.tokens = working
	h.respond(fakeCreateResponse{Status: http.StatusTooManyRequests})
	h.mustPass()
	h.assertNotice(stalled.ID, "follow_up_filing_stalled", domain.StatusResolved)

	h.tokens = failing
	for range 2 {
		h.advance(16 * time.Minute)
		if err := h.pass(); err == nil {
			t.Fatal("pass with a failing token mint reported no error")
		}
	}
	h.assertNotice(stalled.ID, "follow_up_filing_stalled", domain.StatusResolved)
	h.assertNotice(stalled.ID, "follow_up_filing_stalled/2", domain.StatusOpen)

	h.tokens = working
	h.mustPass()
	issues := h.forgeIssues()
	if len(issues) != 2 {
		t.Fatalf("forge holds %d issues after recovery, want 2", len(issues))
	}
	h.assertLedgered(stalled.ID, issues[0].Number)
	h.assertLedgered(behind.ID, issues[1].Number)
	h.assertNotice(stalled.ID, "follow_up_filing_stalled/2", domain.StatusResolved)
}

func TestFollowUpFilerPerRunCap(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		policy map[string]string
		want   int
	}{
		"default": {nil, 5},
		"set":     {map[string]string{"follow_up_filing.max_per_run": "1"}, 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			run := h.seedRun("run-a", tc.policy, nil)
			var filings []domain.ProposalInstance
			for finding := range filingFindingsPerRun {
				filings = append(filings, h.approve(run, finding))
			}
			other := h.approve(h.seedRun("run-b", nil, nil), 0)
			h.mustPass()
			if got := h.creates(); got != tc.want+1 {
				t.Fatalf("create requests = %d, want %d", got, tc.want+1)
			}
			for _, over := range filings[tc.want:] {
				item := h.assertTerminal(over.ID, domain.FollowUpFilingRefused,
					domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_capped")
				if !strings.Contains(item.Reason, "follow_up_filing.max_per_run") {
					t.Fatalf("per-run refusal notice = %q", item.Reason)
				}
			}
			if filed := h.filed(other.ID); filed == nil {
				t.Fatal("another run's filing was not filed")
			}
		})
	}
}

func TestFollowUpFilerDepthCap(t *testing.T) {
	t.Parallel()
	file := func(h *filingHarness, name string, policy map[string]string, parent *int) (domain.ProposalInstance, int) {
		instance := h.approve(h.seedRun(name, policy, parent), 0)
		h.mustPass()
		if filed := h.filed(instance.ID); filed != nil {
			return instance, filed.IssueNumber
		}
		return instance, 0
	}
	assertRefused := func(t *testing.T, h *filingHarness, instance domain.ProposalInstance) {
		t.Helper()
		item := h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
			domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_capped")
		if !strings.Contains(item.Reason, "follow_up_filing.max_depth") {
			t.Fatalf("depth refusal notice = %q", item.Reason)
		}
	}
	t.Run("default", func(t *testing.T) {
		h := newFilingHarness(t)
		_, first := file(h, "run-a", nil, nil)
		_, second := file(h, "run-b", nil, &first)
		if first == 0 || second == 0 {
			t.Fatalf("filed issues %d and %d, want depths 1 and 2 to file", first, second)
		}
		third, number := file(h, "run-c", nil, &second)
		if number != 0 {
			t.Fatalf("a depth-3 filing filed issue %d under the default cap of 2", number)
		}
		assertRefused(t, h, third)
		if got := h.creates(); got != 2 {
			t.Fatalf("create requests = %d, want 2", got)
		}
		human := 77
		if _, number := file(h, "run-d", nil, &human); number == 0 {
			t.Fatal("a filing under a human-filed issue was refused")
		}
	})
	t.Run("set", func(t *testing.T) {
		h := newFilingHarness(t)
		_, first := file(h, "run-a", nil, nil)
		second, number := file(h, "run-b", map[string]string{"follow_up_filing.max_depth": "1"}, &first)
		if number != 0 {
			t.Fatalf("a depth-2 filing filed issue %d under a cap of 1", number)
		}
		assertRefused(t, h, second)
		raised := map[string]string{"follow_up_filing.max_depth": "3"}
		_, deeper := file(h, "run-c", raised, &first)
		if _, number := file(h, "run-d", raised, &deeper); number == 0 {
			t.Fatal("a depth-3 filing was refused under a cap of 3")
		}
	})
}

func TestFollowUpFilerRefusesAMalformedCap(t *testing.T) {
	t.Parallel()
	for _, key := range []string{
		"follow_up_filing.settle_interval", "follow_up_filing.max_per_day",
		"follow_up_filing.max_depth", "follow_up_filing.max_per_run",
	} {
		for _, value := range []string{"many", "0", "-1"} {
			t.Run(key+"="+value, func(t *testing.T) {
				t.Parallel()
				h := newFilingHarness(t)
				instance := h.approve(h.seedRun("run-a", map[string]string{key: value}, nil), 0)
				h.mustPass()
				item := h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
					domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
				if !strings.Contains(item.Reason, key) {
					t.Fatalf("malformed-cap notice %q does not name %s", item.Reason, key)
				}
				if got := h.creates(); got != 0 {
					t.Fatalf("create requests = %d, want 0", got)
				}
			})
		}
	}
}

func TestFollowUpFilerRefusesWithoutTheIssuesPermission(t *testing.T) {
	t.Parallel()
	denials := map[string]error{
		"grant mismatch": fmt.Errorf("mint: %w", publish.ErrGrantMismatch),
		"mint rejected": &publish.APIError{
			Status: http.StatusUnprocessableEntity, RequestPath: "/app/installations/1/access_tokens",
		},
	}
	for name, denial := range denials {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			instance := h.approve(h.seedRun("run-a", nil, nil), 0)
			h.tokens = errTokenSource{denial}
			h.mustPass()
			item := h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
				domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
			if !strings.Contains(item.Reason, "issues: write") {
				t.Fatalf("permission notice %q does not name the permission", item.Reason)
			}
			if got := h.creates(); got != 0 {
				t.Fatalf("create requests = %d, want 0", got)
			}
		})
	}
}

func TestFollowUpFilerRefusesAnUnresolvableTarget(t *testing.T) {
	t.Parallel()
	cases := map[string]func(h *filingHarness){
		"milestone gone":             func(h *filingHarness) { h.gh.filing.milestones = nil },
		"repository rebound by name": func(h *filingHarness) { h.gh.repositoryID = testRepoID + 1 },
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newFilingHarness(t)
			instance := h.approve(h.seedRun("run-a", nil, nil), 0)
			arrange(h)
			h.mustPass()
			h.assertTerminal(instance.ID, domain.FollowUpFilingRefused,
				domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_refused")
			if got := h.creates(); got != 0 {
				t.Fatalf("create requests = %d, want 0", got)
			}
		})
	}
}

func TestFollowUpFilerRunSweepsAtStartOnTickAndOnWake(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newFilingHarness(t)
		run := h.seedRun("run-a", nil, nil)
		first := h.approve(run, 0)
		h.respond(unprovenCommitted)
		h.restart()

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- h.filer.Run(ctx, 30*time.Second, func(err error) { t.Errorf("pass: %v", err) })
		}()

		synctest.Wait()
		if got := h.creates(); got != 1 {
			t.Fatalf("create requests after the start sweep = %d, want 1", got)
		}

		h.advance(pastSettle)
		synctest.Sleep(29 * time.Second)
		if intent := h.intent(first.ID); intent == nil || intent.Terminal != nil {
			t.Fatalf("intent before the first tick = %+v, want outstanding", intent)
		}
		synctest.Sleep(2 * time.Second)
		h.assertLedgered(first.ID, h.forgeIssues()[0].Number)

		second := h.approve(run, 1)
		h.filer.Wake()
		synctest.Wait()
		h.assertLedgered(second.ID, h.forgeIssues()[1].Number)

		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run after cancel = %v, want nil", err)
		}
	})
}

func TestFollowUpFilerRunRejectsANonPositiveInterval(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	if err := h.filer.Run(context.Background(), 0, nil); err == nil {
		t.Fatal("Run accepted a zero sweep interval")
	}
}

func TestFollowUpFilerWakeOnANilFilerIsANoOp(t *testing.T) {
	t.Parallel()
	var filer *publish.FollowUpFiler
	filer.Wake()
}

func TestFollowUpFilerWakeNeverBlocksOnAPendingWake(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newFilingHarness(t)
		h.filer.Wake()
		h.filer.Wake()
	})
}

func TestFollowUpFilerRunReportsEveryFailedPassAndKeepsSweeping(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newFilingHarness(t)
		h.approve(h.seedRun("run-a", nil, nil), 0)
		h.tokens = errTokenSource{errors.New("token service down")}
		ctx, cancel := context.WithCancel(context.Background())
		reports := make(chan error, 10)
		done := make(chan error, 1)
		go func() { done <- h.filer.Run(ctx, 30*time.Second, func(err error) { reports <- err }) }()
		synctest.Wait()
		if got := len(reports); got != 1 {
			t.Fatalf("reports after the start sweep = %d, want 1", got)
		}
		synctest.Sleep(31 * time.Second)
		if got := len(reports); got != 2 {
			t.Fatalf("reports after the first tick = %d, want 2", got)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run after cancel = %v, want nil", err)
		}
	})
}

func TestFollowUpFilerRunServesAWakeWhileAnEarlierPassStalls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newFilingHarness(t)
		stalledRun, stall := h.stallOtherRepository()
		h.approve(stalledRun, 0)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- h.filer.Run(ctx, time.Hour, nil) }()
		<-stall.reached
		approved := h.approve(h.seedRun("run-served", nil, nil), 1)
		h.filer.Wake()
		synctest.Wait()
		filed := h.filed(approved.ID)
		close(stall.release)
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Run after cancel = %v, want nil", err)
		}
		if filed == nil {
			t.Fatal("the wake's pass waited behind the stalled pass")
		}
	})
}

func TestFollowUpFilerPassSkipsARepositoryAnEarlierPassHolds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newFilingHarness(t)
		stalledRun, stall := h.stallOtherRepository()
		h.approve(stalledRun, 0)
		first := make(chan error, 1)
		go func() { first <- h.filer.Pass(context.Background()) }()
		<-stall.reached
		if err := h.filer.Pass(context.Background()); err != nil {
			t.Fatalf("second Pass: %v", err)
		}
		close(stall.release)
		if err := <-first; err == nil || !strings.Contains(err.Error(), "stalled token request released") {
			t.Fatalf("first Pass: %v, want the released stall's error", err)
		}
	})
}

func TestFollowUpFilerRefusesARecordedDefiniteRejectionAfterACrash(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	filing := h.approve(h.seedRun("run-a", nil, nil), 0)
	ctx := context.Background()
	if err := h.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if _, err := tx.OpenFollowUpFilingIntent(ctx, filing.ID, h.now); err != nil {
			return err
		}
		if _, err := tx.RecordFollowUpFilingPreDispatch(ctx, filing.ID, nil, filingBotID, h.now); err != nil {
			return err
		}
		if _, err := tx.StartFollowUpFilingAttempt(ctx, filing.ID, h.now); err != nil {
			return err
		}
		_, err := tx.RecordFollowUpFilingResponse(ctx, filing.ID, domain.FollowUpFilingResponseDefiniteRejection, h.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.restart()
	h.mustPass()
	h.assertTerminal(filing.ID, domain.FollowUpFilingRefused, domain.FollowUpFilingRefusalDefiniteRejection,
		"follow_up_filing_refused")
	if got := h.creates(); got != 0 {
		t.Fatalf("create requests = %d, want 0", got)
	}
}

func TestFollowUpFilerRestartGrantsAFreshListingBound(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	filing := h.approve(h.seedRun("run-a", nil, nil), 0)
	h.respond(unprovenCommitted)
	_ = h.pass()
	h.advance(pastSettle)
	h.gh.filing.listFailures = 100
	for range 2 {
		_ = h.pass()
	}
	h.restart()
	for range 2 {
		_ = h.pass()
	}
	if intent := h.intent(filing.ID); intent == nil || intent.Terminal != nil {
		t.Fatalf("intent after two failed listings on each side of a restart = %+v, want outstanding", intent)
	}
	_ = h.pass()
	h.assertTerminal(filing.ID, domain.FollowUpFilingAmbiguous, "", "follow_up_filing_ambiguous")
}

func TestFollowUpFilerFilesBesideAnotherRepositorysUnreadableIntent(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	if err := h.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RegisterProject(t.Context(), stalledProject)
	}); err != nil {
		t.Fatal(err)
	}
	other := h.approve(seedFilingRun(t, h.store, stalledProject, "run-other", map[string]string{
		domain.PolicyFollowUpFilingLabels:    "lane:spine,deferral",
		domain.PolicyFollowUpFilingMilestone: "1B",
	}, nil), 0)
	if err := h.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.OpenFollowUpFilingIntent(t.Context(), other.ID, h.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.tamper(`UPDATE follow_up_filing_intents SET pre_dispatch_issue_numbers = 'not json',
		pre_dispatch_recorded_at = ? WHERE instance_id = ?`, h.now.UTC().Format(time.RFC3339Nano), string(other.ID))
	h.open()
	filing := h.approve(h.seedRun("run-a", nil, nil), 1)

	if err := h.pass(); err == nil || !strings.Contains(err.Error(), string(other.ID)) {
		t.Fatalf("pass error = %v, want one naming %q", err, other.ID)
	}
	issues := h.forgeIssues()
	if len(issues) != 1 {
		t.Fatalf("issues = %+v, want the one filing in the readable repository", issues)
	}
	h.assertLedgered(filing.ID, issues[0].Number)
}

func TestFollowUpFilerRecountsTheRunCapInItsAttemptWrite(t *testing.T) {
	t.Parallel()
	h := newFilingHarness(t)
	h.trustComments()
	run := h.seedRun("run-a", map[string]string{"follow_up_filing.max_per_run": "1"}, nil)
	filing := h.approve(run, 0)
	comment := h.proposeComment(run, 1, 41, domain.ActionApprove)
	h.atCreateToken(h.mustCommentPass)
	h.mustPass()
	h.step = nil
	h.assertPosted(comment.ID, 41, h.issueCommentsOn(41)[0].ID)
	if got := h.creates(); got != 0 {
		t.Fatalf("create requests = %d, want none past the cap", got)
	}
	h.assertTerminal(filing.ID, domain.FollowUpFilingRefused,
		domain.FollowUpFilingRefusalPreconditionFailed, "follow_up_filing_capped")
}
