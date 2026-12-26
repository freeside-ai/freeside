package publish_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func requireScheduledPass(t *testing.T, h *strikeFixture, j *publish.InstallationJanitor, effects string) {
	t.Helper()
	if err := j.RunScheduledPass(t.Context()); err != nil || len(j.RegistrationFaults()) != 0 || !j.ActiveFor(501) {
		t.Fatalf("pass = %v, faults %v, active %t", err, j.RegistrationFaults(), j.ActiveFor(501))
	}
	if got := h.forge.takeEffects(); got != effects {
		t.Fatalf("pass effects = %q, want %q", got, effects)
	}
}

func TestJanitorReusesOneTokenUntilFiveMinutesBeforeItsExpiry(t *testing.T) {
	t.Parallel()
	h := newStrikeFixture(t, &heldTokenForge{now: fixedNow()})
	j, _ := h.start(t)
	requireScheduledPass(t, h, j, "mint-701,mint-801")
	h.requireDeadlines(t, fixedNow().Add(69*time.Minute))
	h.assertNoTokenInDatabase(t)

	h.forge.advance(55*time.Minute - time.Nanosecond)
	requireScheduledPass(t, h, j, "")
	h.requireDeadlines(t, fixedNow().Add(69*time.Minute))

	h.forge.advance(time.Nanosecond)
	requireScheduledPass(t, h, j, "revoke-701,revoke-801,mint-701,mint-801")
	h.requireDeadlines(t, fixedNow().Add((55+69)*time.Minute))
}

func TestJanitorStartupPassCoversAndKeepsNoToken(t *testing.T) {
	t.Parallel()
	h := newStrikeFixture(t, &heldTokenForge{now: fixedNow()})
	j, _ := h.start(t)
	if err := j.RunStartupPass(t.Context()); err != nil || !j.ActiveFor(501) {
		t.Fatalf("startup pass = %v, active %t", err, j.ActiveFor(501))
	}
	if got := h.forge.takeEffects(); got != "mint-701,mint-801,revoke-701,revoke-801" {
		t.Fatalf("startup effects = %s", got)
	}
	h.requireDeadlines(t)
	requireScheduledPass(t, h, j, "mint-701,mint-801")
}

func TestJanitorReplacesAReusedTokenGitHubNoLongerAccepts(t *testing.T) {
	t.Parallel()
	h := newStrikeFixture(t, &heldTokenForge{now: fixedNow()})
	j, _ := h.start(t)
	requireScheduledPass(t, h, j, "mint-701,mint-801")
	h.forge.advance(time.Minute)
	h.forge.mu.Lock()
	h.forge.listStatuses = []int{http.StatusUnauthorized}
	h.forge.revokeStatus = http.StatusUnauthorized
	h.forge.mu.Unlock()
	requireScheduledPass(t, h, j, "list-701,revoke-701,mint-701")
	first := fixedNow().Add(69 * time.Minute)
	h.requireDeadlines(t, first, first.Add(time.Minute))
	requireScheduledPass(t, h, j, "")
	if err := j.UnrevokedTokens(); err != nil {
		t.Fatalf("unrevoked tokens = %v, want the dead token forgotten", err)
	}
}

func TestJanitorGivesUpAReusedTokenWhoseListingFails(t *testing.T) {
	t.Parallel()
	h := newStrikeFixture(t, &heldTokenForge{now: fixedNow()})
	j, _ := h.start(t)
	requireScheduledPass(t, h, j, "mint-701,mint-801")
	h.forge.mu.Lock()
	h.forge.listStatuses = []int{http.StatusBadGateway}
	h.forge.mu.Unlock()
	if err := j.RunScheduledPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	var apiErr *publish.APIError
	if faults := j.RegistrationFaults(); len(faults) != 1 || !errors.As(faults[0].Err, &apiErr) || apiErr.Status != http.StatusBadGateway {
		t.Fatalf("faults = %v, want the failed listing", faults)
	}
	if got := h.forge.takeEffects(); got != "list-701,revoke-701" {
		t.Fatalf("effects = %s", got)
	}
	h.requireDeadlines(t)
	requireScheduledPass(t, h, j, "mint-701")
}

func TestJanitorLoopRevokesItsTokensWhenItEnds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		revokeStatus int
		deadlines    []time.Time
	}{
		"proven":   {},
		"unproven": {revokeStatus: http.StatusBadGateway, deadlines: []time.Time{fixedNow().Add(69 * time.Minute)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newStrikeFixture(t, &heldTokenForge{now: fixedNow(), revokeStatus: tc.revokeStatus})
			j, _ := h.start(t)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- j.Run(ctx, time.Hour) }()
			awaitActive(t, j, 501)
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("a canceled loop = %v, want its covered passes to stand", err)
			}
			if got := h.forge.takeEffects(); got != "mint-701,mint-801,revoke-701,revoke-801" {
				t.Fatalf("effects = %s", got)
			}
			h.requireDeadlines(t, tc.deadlines...)
			if unrevoked := j.UnrevokedTokens(); (unrevoked != nil) != (tc.revokeStatus != 0) {
				t.Fatalf("unrevoked tokens = %v", unrevoked)
			}
		})
	}
}
