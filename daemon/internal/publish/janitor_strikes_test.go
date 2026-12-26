package publish_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type heldTokenForge struct {
	mu                       sync.Mutex
	now                      time.Time
	mintStatus, revokeStatus int
	dropMint                 bool
	listStatuses             []int
	effects                  []string
}

func (f *heldTokenForge) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *heldTokenForge) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func (f *heldTokenForge) takeEffects() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	effects := f.effects
	f.effects = nil
	for start := 0; start < len(effects); {
		end := start + 1
		for strings.HasPrefix(effects[start], "revoke-") && end < len(effects) && strings.HasPrefix(effects[end], "revoke-") {
			end++
		}
		slices.Sort(effects[start:end])
		start = end
	}
	return strings.Join(effects, ",")
}

func (f *heldTokenForge) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		body := operatorInstallations
		if requestingRegistration(t, r) == 601 {
			body = partnerInstallations
		}
		_, _ = io.WriteString(w, body)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		installation := "701"
		if strings.Contains(r.URL.Path, "/801/") {
			installation = "801"
		}
		f.effects = append(f.effects, "mint-"+installation)
		if installation == "701" && f.dropMint {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack mint: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		if installation == "701" && f.mintStatus != 0 {
			w.WriteHeader(f.mintStatus)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"fixture-%s","expires_at":%q,"permissions":{"metadata":"read"},"repository_selection":"selected"}`,
			installation, f.now.Add(time.Hour).Format(time.RFC3339))
	case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
		installation := strings.TrimPrefix(r.Header.Get("Authorization"), "token fixture-")
		f.effects = append(f.effects, "revoke-"+installation)
		if installation == "701" && f.revokeStatus != 0 {
			w.WriteHeader(f.revokeStatus)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == "/installation/repositories" && len(f.listStatuses) > 0 &&
		strings.HasSuffix(r.Header.Get("Authorization"), "fixture-701"):
		f.effects = append(f.effects, "list-701")
		w.WriteHeader(f.listStatuses[0])
		f.listStatuses = f.listStatuses[1:]
	default:
		if !handleExactGrant(w, r, fixtureRepositoryID) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}
}

type strikeFixture struct {
	forge   *heldTokenForge
	ks      *publish.Keystore
	srv     *httptest.Server
	dbPath  string
	store   *store.Store
	strikes publish.InstallationMintStrikeStore
}

func newStrikeFixture(t *testing.T, f *heldTokenForge) *strikeFixture {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "store.db")
	st := storetest.Open(t, dbPath, store.Options{})
	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) })))
	t.Cleanup(srv.Close)
	return &strikeFixture{
		forge: f, ks: twoRegistrationKeystore(t), srv: srv,
		dbPath: dbPath, store: st, strikes: recorder,
	}
}

func (h *strikeFixture) start(t *testing.T) (*publish.InstallationJanitor, *publish.InstallationResolver) {
	t.Helper()
	j, err := publish.NewInstallationJanitor(h.ks, h.srv.Client(), h.srv.URL, twoRegistrationAuthority(),
		&removalRecorder{}, &captureMintRecorder{}, h.strikes, h.forge.clock, 4)
	if err != nil {
		t.Fatal(err)
	}
	return j, publish.NewInstallationResolverWithJanitor(h.ks, h.srv.Client(), h.srv.URL, h.forge.clock, j)
}

func (h *strikeFixture) deadlines(t *testing.T) []time.Time {
	t.Helper()
	var deadlines []time.Time
	if err := h.store.Read(t.Context(), func(tx *store.ReadTx) error {
		strikes, err := tx.InstallationMintStrikes(t.Context(), 701)
		for _, strike := range strikes {
			if strike.RegistrationID != 501 {
				t.Errorf("strike registration = %d, want 501", strike.RegistrationID)
			}
			deadlines = append(deadlines, strike.HeldUntil)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return deadlines
}

func (h *strikeFixture) requireDeadlines(t *testing.T, want ...time.Time) {
	t.Helper()
	if got := h.deadlines(t); !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Fatalf("installation 701 strike deadlines = %v, want %v", got, want)
	}
}

func (h *strikeFixture) seed(t *testing.T, deadlines ...time.Time) {
	t.Helper()
	ctx := context.Background()
	for _, heldUntil := range deadlines {
		if err := h.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordInstallationMintStrike(ctx, store.InstallationMintStrike{
				InstallationID: 701, RegistrationID: 501,
				RequestedAt: heldUntil.Add(-69 * time.Minute), HeldUntil: heldUntil,
			}, len(deadlines))
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func (h *strikeFixture) assertNoTokenInDatabase(t *testing.T) {
	t.Helper()
	for _, path := range []string{h.dbPath, h.dbPath + "-wal"} {
		body, err := os.ReadFile(path) //nolint:gosec // test-owned database
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte("fixture-701")) {
			t.Fatalf("%s contains the held token", filepath.Base(path))
		}
	}
}

func assertMintsAfterRestart(t *testing.T, h *strikeFixture, leftover ...time.Time) {
	t.Helper()
	h.forge.advance(time.Second)
	j, resolver := h.start(t)
	if err := j.RunStartupPass(t.Context()); err != nil || len(j.RegistrationFaults()) != 0 {
		t.Fatalf("pass after restart = %v, faults %v", err, j.RegistrationFaults())
	}
	if got := h.forge.takeEffects(); got != "mint-701,mint-801,revoke-701,revoke-801" {
		t.Fatalf("effects after restart = %s", got)
	}
	if got, err := resolver.Resolve(t.Context(), "operator"); err != nil || got.InstallationID != 701 {
		t.Fatalf("resolve after restart = %+v, %v", got, err)
	}
	h.requireDeadlines(t, leftover...)
}

func TestJanitorLeavesOneStrikeAndMintsAfterRestart(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		mintStatus, revokeStatus int
		dropMint                 bool
		effects                  string
	}{
		"mint-500":         {mintStatus: http.StatusInternalServerError, effects: "mint-701"},
		"mint-dropped":     {dropMint: true, effects: "mint-701"},
		"revoke-after-201": {revokeStatus: http.StatusInternalServerError, effects: "mint-701,mint-801,revoke-701,revoke-801"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &heldTokenForge{
				now: fixedNow(), mintStatus: tc.mintStatus,
				revokeStatus: tc.revokeStatus, dropMint: tc.dropMint,
			}
			h := newStrikeFixture(t, f)
			first, _ := h.start(t)
			err := first.RunStartupPass(t.Context())
			if !errors.Is(err, publish.ErrJanitorUnsafeForTest) || strings.Contains(err.Error(), "fixture-701") {
				t.Fatalf("first pass = %v, want an unsafe credential failure", err)
			}
			if got := f.takeEffects(); got != tc.effects {
				t.Fatalf("first pass effects = %s, want %s", got, tc.effects)
			}
			deadline := fixedNow().Add(69 * time.Minute)
			h.requireDeadlines(t, deadline)
			h.assertNoTokenInDatabase(t)
			f.mu.Lock()
			f.mintStatus, f.revokeStatus, f.dropMint = 0, 0, false
			f.mu.Unlock()
			assertMintsAfterRestart(t, h, deadline)
		})
	}
}

func TestJanitorRefusesTheMintAtThreeStrikesUntilTheOldestEnds(t *testing.T) {
	t.Parallel()
	f := &heldTokenForge{now: fixedNow()}
	h := newStrikeFixture(t, f)
	oldest := fixedNow().Add(time.Minute)
	second, third := oldest.Add(time.Minute), oldest.Add(2*time.Minute)
	h.seed(t, third, oldest, second)
	j, resolver := h.start(t)
	for _, at := range []time.Time{fixedNow(), oldest.Add(-time.Nanosecond)} {
		f.mu.Lock()
		f.now = at
		f.mu.Unlock()
		if err := j.RunStartupPass(t.Context()); err != nil {
			t.Fatal(err)
		}
		faults := j.RegistrationFaults()
		var held *publish.JanitorMintHeldError
		if len(faults) != 1 || faults[0].RegistrationID != 501 || !errors.Is(faults[0].Err, publish.ErrJanitorMintHeld) ||
			!errors.As(faults[0].Err, &held) || held.InstallationID != 701 || !held.HeldUntil.Equal(oldest) {
			t.Fatalf("faults at %s = %v, want only 701 held until %s", at, faults, oldest)
		}
		if got := f.takeEffects(); got != "mint-801,revoke-801" {
			t.Fatalf("held pass effects at %s = %s", at, got)
		}
		if j.ActiveFor(501) || !j.ActiveFor(601) {
			t.Fatal("held registration covered or sibling denied")
		}
		if _, err := resolver.Resolve(t.Context(), "operator"); !errors.Is(err, publish.ErrJanitorMintHeld) {
			t.Fatalf("held resolve = %v", err)
		}
	}
	h.requireDeadlines(t, oldest, second, third)
	f.advance(time.Nanosecond)
	if err := j.RunStartupPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.takeEffects(); got != "mint-701,mint-801,revoke-701,revoke-801" {
		t.Fatalf("effects once the oldest strike ended = %s", got)
	}
	if got, err := resolver.Resolve(t.Context(), "operator"); err != nil || got.InstallationID != 701 {
		t.Fatalf("recovered resolve = %+v, %v", got, err)
	}
	h.requireDeadlines(t, second, third)
}

func TestJanitorMintRefusalLeavesNoStrike(t *testing.T) {
	t.Parallel()
	f := &heldTokenForge{now: fixedNow(), mintStatus: http.StatusForbidden}
	h := newStrikeFixture(t, f)
	j, _ := h.start(t)
	if err := j.RunStartupPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	faults := j.RegistrationFaults()
	var apiErr *publish.APIError
	if len(faults) != 1 || !errors.As(faults[0].Err, &apiErr) || apiErr.Status != http.StatusForbidden ||
		errors.Is(faults[0].Err, publish.ErrJanitorMintHeld) {
		t.Fatalf("faults = %v, want the 403 refusal", faults)
	}
	h.requireDeadlines(t)
	f.takeEffects()
	f.mu.Lock()
	f.mintStatus = 0
	f.mu.Unlock()
	if err := j.RunStartupPass(t.Context()); err != nil || !j.ActiveFor(501) {
		t.Fatalf("next pass = %v, active %t", err, j.ActiveFor(501))
	}
	if got := f.takeEffects(); got != "mint-701,mint-801,revoke-701,revoke-801" {
		t.Fatalf("next pass effects = %s", got)
	}
}

func memoryStrikeJanitor(t *testing.T, f *heldTokenForge, strikes *memoryMintStrikes) *publish.InstallationJanitor {
	t.Helper()
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) })))
	t.Cleanup(srv.Close)
	j, err := publish.NewInstallationJanitor(twoRegistrationKeystore(t), srv.Client(), srv.URL,
		twoRegistrationAuthority(), &removalRecorder{}, &captureMintRecorder{}, strikes, f.clock, 4)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestJanitorMintStrikeStoreFailuresFailClosed(t *testing.T) {
	t.Parallel()
	storeErr := errors.New("disk full")
	t.Run("record", func(t *testing.T) {
		f := &heldTokenForge{now: fixedNow()}
		strikes := newMemoryMintStrikes()
		strikes.recordErr = storeErr
		err := memoryStrikeJanitor(t, f, strikes).RunStartupPass(t.Context())
		if !errors.Is(err, publish.ErrJanitorUnsafeForTest) || !errors.Is(err, storeErr) {
			t.Fatalf("pass = %v, want the unsafe record failure", err)
		}
		if got := f.takeEffects(); strings.Contains(got, "mint-") {
			t.Fatalf("effects = %s, want no mint request", got)
		}
	})
	t.Run("release", func(t *testing.T) {
		f := &heldTokenForge{now: fixedNow()}
		strikes := newMemoryMintStrikes()
		strikes.releaseErr = storeErr
		err := memoryStrikeJanitor(t, f, strikes).RunStartupPass(t.Context())
		if !errors.Is(err, publish.ErrJanitorUnsafeForTest) || !errors.Is(err, storeErr) {
			t.Fatalf("pass = %v, want the unsafe release failure", err)
		}
		if got := f.takeEffects(); got != "mint-701,mint-801,revoke-701,revoke-801" {
			t.Fatalf("effects = %s", got)
		}
		if strikes.count(701) != 1 {
			t.Fatal("a failed release dropped the strike")
		}
	})
}

func TestJanitorCanceledBeforeMintLeavesNoStrike(t *testing.T) {
	t.Parallel()
	f := &heldTokenForge{now: fixedNow()}
	ctx, cancel := context.WithCancel(t.Context())
	strikes := &cancelOnRecordStrikes{memoryMintStrikes: newMemoryMintStrikes(), cancel: cancel}
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) })))
	t.Cleanup(srv.Close)
	j, err := publish.NewInstallationJanitor(twoRegistrationKeystore(t), srv.Client(), srv.URL,
		twoRegistrationAuthority(), &removalRecorder{}, &captureMintRecorder{}, strikes, f.clock, 4)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.RunStartupPass(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pass = %v, want cancellation", err)
	}
	if got := f.takeEffects(); strings.Contains(got, "mint-") {
		t.Fatalf("effects = %s, want no mint request", got)
	}
	if strikes.count(701) != 0 {
		t.Fatal("a canceled pass left a strike although nothing was sent")
	}
}

type cancelOnRecordStrikes struct {
	*memoryMintStrikes
	cancel context.CancelFunc
}

func (c *cancelOnRecordStrikes) RecordInstallationMintStrike(strike publish.InstallationMintStrike, limit int) error {
	err := c.memoryMintStrikes.RecordInstallationMintStrike(strike, limit)
	c.cancel()
	return err
}

func TestJanitorCanceledAtMintDispatchSettlesTheStrikeBeforeReturning(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		mintStatus, revokeStatus int
		effects                  string
		struck                   bool
	}{
		"minted and revoked": {effects: "mint-701,revoke-701"},
		"mint refused":       {mintStatus: http.StatusForbidden, effects: "mint-701"},
		"outcome unknown":    {mintStatus: http.StatusInternalServerError, effects: "mint-701", struck: true},
		"revoke failed":      {revokeStatus: http.StatusInternalServerError, effects: "mint-701,revoke-701", struck: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &heldTokenForge{now: fixedNow(), mintStatus: tc.mintStatus, revokeStatus: tc.revokeStatus}
			h := newStrikeFixture(t, f)
			ctx, cancel := context.WithCancel(t.Context())
			client := *h.srv.Client()
			client.Transport = cancelAtMintTransport{next: client.Transport, cancel: cancel}
			j, err := publish.NewInstallationJanitor(h.ks, &client, h.srv.URL, twoRegistrationAuthority(),
				&removalRecorder{}, &captureMintRecorder{}, h.strikes, f.clock, 4)
			if err != nil {
				t.Fatal(err)
			}
			err = j.RunStartupPass(ctx)
			if err == nil || strings.Contains(err.Error(), "fixture-701") {
				t.Fatalf("pass = %v, want a canceled pass that names no token", err)
			}
			if got := f.takeEffects(); got != tc.effects {
				t.Fatalf("effects = %s, want %s", got, tc.effects)
			}
			h.assertNoTokenInDatabase(t)
			var leftover []time.Time
			if tc.struck {
				leftover = append(leftover, fixedNow().Add(69*time.Minute))
			}
			h.requireDeadlines(t, leftover...)
			f.mu.Lock()
			f.mintStatus, f.revokeStatus = 0, 0
			f.mu.Unlock()
			assertMintsAfterRestart(t, h, leftover...)
		})
	}
}

func TestJanitorCanceledDuringAHungMintGivesUpAtItsLimitAndKeepsTheStrike(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &heldTokenForge{now: fixedNow()}
		ctx, cancel := context.WithCancel(t.Context())
		strikes := newMemoryMintStrikes()
		client := &http.Client{Transport: hungMintTransport{t: t, forge: f, cancel: cancel}}
		j, err := publish.NewInstallationJanitor(twoRegistrationKeystore(t), client, "http://forge.invalid",
			twoRegistrationAuthority(), &removalRecorder{}, &captureMintRecorder{}, strikes, f.clock, 4)
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		err = j.RunStartupPass(ctx)
		if !errors.Is(err, publish.ErrJanitorUnsafeForTest) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("pass = %v, want the unsafe unknown mint outcome", err)
		}
		if waited := time.Since(started); waited != 30*time.Second {
			t.Fatalf("pass returned after %s, want the 30s mint limit", waited)
		}
		if got := f.takeEffects(); got != "mint-701" {
			t.Fatalf("effects = %s, want only the hung mint", got)
		}
		if strikes.count(701) != 1 {
			t.Fatal("a mint with an unknown outcome released its strike")
		}
	})
}

type hungMintTransport struct {
	t      *testing.T
	forge  *heldTokenForge
	cancel context.CancelFunc
}

func (h hungMintTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") {
		h.forge.mu.Lock()
		h.forge.effects = append(h.forge.effects, "mint-701")
		h.forge.mu.Unlock()
		h.cancel()
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	recorder := httptest.NewRecorder()
	h.forge.serve(h.t, recorder, r)
	return recorder.Result(), nil
}

type cancelAtMintTransport struct {
	next   http.RoundTripper
	cancel context.CancelFunc
}

func (c cancelAtMintTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") {
		c.cancel()
	}
	return c.next.RoundTrip(r)
}

func TestJanitorRevokeFailureCostsOneStrikeAndIsRetriedBeforeTheNextMint(t *testing.T) {
	t.Parallel()
	f := &heldTokenForge{now: fixedNow(), revokeStatus: http.StatusInternalServerError}
	h := newStrikeFixture(t, f)
	j, _ := h.start(t)
	err := j.RunStartupPass(t.Context())
	var apiErr *publish.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 500 || strings.Contains(err.Error(), "fixture-701") {
		t.Fatalf("first pass = %v", err)
	}
	if got := f.takeEffects(); got != "mint-701,mint-801,revoke-701,revoke-801" {
		t.Fatalf("first pass effects = %s", got)
	}
	first := fixedNow().Add(69 * time.Minute)
	h.requireDeadlines(t, first)

	f.advance(time.Minute)
	if err := j.RunStartupPass(t.Context()); !errors.As(err, &apiErr) {
		t.Fatalf("second pass = %v, want its own token's failed revoke", err)
	}
	if got := f.takeEffects(); got != "revoke-701,mint-701,mint-801,revoke-701,revoke-701,revoke-801" {
		t.Fatalf("second pass effects = %s", got)
	}
	h.requireDeadlines(t, first, first.Add(time.Minute))

	f.advance(time.Minute)
	f.mu.Lock()
	f.revokeStatus = 0
	f.mu.Unlock()
	if err := j.RunStartupPass(t.Context()); err != nil || !j.ActiveFor(501) {
		t.Fatalf("recovery = %v, active %t", err, j.ActiveFor(501))
	}
	if got := f.takeEffects(); got != "revoke-701,revoke-701,mint-701,mint-801,revoke-701,revoke-801" {
		t.Fatalf("recovery effects = %s", got)
	}
	h.requireDeadlines(t)
}

func TestJanitorBrokenRevokeStaysCappedAtThreeLiveTokens(t *testing.T) {
	t.Parallel()
	f := &heldTokenForge{
		now: fixedNow(), revokeStatus: http.StatusInternalServerError,
		listStatuses: slices.Repeat([]int{http.StatusInternalServerError}, 4),
	}
	h := newStrikeFixture(t, f)
	j, _ := h.start(t)
	for range 3 {
		if err := j.RunScheduledPass(t.Context()); !errors.Is(err, publish.ErrJanitorUnsafeForTest) {
			t.Fatalf("pass = %v, want the failed revoke", err)
		}
		f.advance(time.Minute)
	}
	f.takeEffects()
	if err := j.RunScheduledPass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.takeEffects(); strings.Contains(got, "mint-701") {
		t.Fatalf("effects = %s, want no fourth mint", got)
	}
	if faults := j.RegistrationFaults(); len(faults) != 1 || !errors.Is(faults[0].Err, publish.ErrJanitorMintHeld) {
		t.Fatalf("faults = %v, want installation 701 held", faults)
	}

	f.mu.Lock()
	f.now = fixedNow().Add(69 * time.Minute)
	f.mu.Unlock()
	if err := j.RunScheduledPass(t.Context()); !errors.Is(err, publish.ErrJanitorUnsafeForTest) {
		t.Fatalf("pass at the oldest deadline = %v, want the new token's failed revoke", err)
	}
	if got := f.takeEffects(); got != "revoke-701,revoke-701,revoke-801,mint-701,list-701,revoke-701" {
		t.Fatalf("effects at the oldest deadline = %s, want the expired token dropped without a revoke", got)
	}
	if got := len(h.deadlines(t)); got != 3 {
		t.Fatalf("%d strikes, want 3", got)
	}
}
