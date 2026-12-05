package publish_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type installationAuthoritySource map[int64]publish.InstallationAuthority

func (s installationAuthoritySource) InstallationAuthority(
	_ context.Context,
	registrationID int64,
) (publish.InstallationAuthority, error) {
	return s[registrationID], nil
}

type removalRecorder struct {
	mu          sync.Mutex
	records     []publish.InstallationRemovalRecord
	quarantines []publish.InstallationRemovalRecord
	err         error
}

// captureMintRecorder is the test double for the janitor's installation-scope
// mint audit port. A nil err records every mint; a non-nil err fails the mint
// (the unauditable-token path), and the janitor still hands the token back for
// revocation.
type captureMintRecorder struct {
	mu      sync.Mutex
	records []publish.InstallationMintRecord
	err     error
}

func (r *captureMintRecorder) RecordInstallationMint(rec publish.InstallationMintRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.records = append(r.records, rec)
	return nil
}

// memoryMintHolds is an in-memory InstallationMintHoldStore. recordErr,
// readErr, and releaseErr, when set, fail that operation, so a test can prove
// each store failure fails closed.
type memoryMintHolds struct {
	mu                             sync.Mutex
	holds                          map[int64]publish.InstallationMintHold
	recordErr, readErr, releaseErr error
}

func newMemoryMintHolds() *memoryMintHolds {
	return &memoryMintHolds{holds: map[int64]publish.InstallationMintHold{}}
}

func (m *memoryMintHolds) RecordInstallationMintHold(hold publish.InstallationMintHold) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.recordErr != nil {
		return m.recordErr
	}
	m.holds[hold.InstallationID] = hold
	return nil
}

func (m *memoryMintHolds) ReleaseInstallationMintHold(installationID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.releaseErr != nil {
		return m.releaseErr
	}
	delete(m.holds, installationID)
	return nil
}

func (m *memoryMintHolds) InstallationMintHold(installationID int64) (publish.InstallationMintHold, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readErr != nil {
		return publish.InstallationMintHold{}, false, m.readErr
	}
	hold, found := m.holds[installationID]
	return hold, found, nil
}

func (r *captureMintRecorder) snapshot() []publish.InstallationMintRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]publish.InstallationMintRecord(nil), r.records...)
}

type failSecondRemovalRecorder struct {
	mu    sync.Mutex
	count int
	err   error
}

func (r *failSecondRemovalRecorder) record() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count == 1 {
		return r.err
	}
	r.count++
	return nil
}

func (r *failSecondRemovalRecorder) RecordInstallationRemoval(
	publish.InstallationRemovalRecord,
) error {
	return r.record()
}

func (r *failSecondRemovalRecorder) RecordInstallationQuarantine(
	publish.InstallationRemovalRecord,
) error {
	return r.record()
}

func (r *removalRecorder) RecordInstallationRemoval(record publish.InstallationRemovalRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.records = append(r.records, record)
	return nil
}

func (r *removalRecorder) RecordInstallationQuarantine(record publish.InstallationRemovalRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.records = append(r.records, record)
	r.quarantines = append(r.quarantines, record)
	return nil
}

func (r *removalRecorder) snapshot() []publish.InstallationRemovalRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]publish.InstallationRemovalRecord(nil), r.records...)
}

func (r *removalRecorder) quarantineSnapshot() []publish.InstallationRemovalRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]publish.InstallationRemovalRecord(nil), r.quarantines...)
}

// grantReadMintBody is the conformant janitor grant-read 201: a
// metadata:read grant on a selected installation, carrying GitHub's
// one-hour expiry measured from fixtureTime. Every janitor fixture
// mints through it so a change to the accepted response shape has one
// place to land.
const grantReadMintBody = `{"token":"` + fixtureTokenValue +
	`","expires_at":"2026-07-16T13:00:00Z",` +
	`"permissions":{"metadata":"read"},"repository_selection":"selected"}`

func publicJanitorKeystore(t *testing.T) *publish.Keystore {
	t.Helper()
	ks := newTestKeystore(t)
	saveResolverApp(t, ks, "operator", 101, 501, publish.AppVisibilityPublic)
	return ks
}

func newJanitor(
	t *testing.T,
	ks *publish.Keystore,
	server *httptest.Server,
	authority publish.InstallationAuthoritySource,
	recorder publish.JanitorRecorder,
	maxRemovals int,
) *publish.InstallationJanitor {
	t.Helper()
	janitor, err := publish.NewInstallationJanitor(
		ks,
		server.Client(),
		server.URL,
		authority,
		recorder,
		&captureMintRecorder{},
		newMemoryMintHolds(),
		fixedNow,
		maxRemovals,
	)
	if err != nil {
		t.Fatalf("NewInstallationJanitor: %v", err)
	}
	return janitor
}

func publicAuthority(bindings ...publish.TrustedInstallation) installationAuthoritySource {
	return installationAuthoritySource{
		501: {
			TrustedOwners:        []publish.TrustedOwner{{Login: "operator", ID: 101}},
			TrustedInstallations: bindings,
		},
	}
}

func handleExactGrant(w http.ResponseWriter, r *http.Request, repositoryIDs ...int64) bool {
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w,
			grantReadMintBody)
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		repositories := make([]map[string]int64, len(repositoryIDs))
		for index, repositoryID := range repositoryIDs {
			repositories[index] = map[string]int64{"id": repositoryID}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count":  len(repositoryIDs),
			"repositories": repositories,
		})
	case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
		w.WriteHeader(http.StatusNoContent)
	default:
		return false
	}
	return true
}

// TestInstallationJanitorRemovesUnknownOwner proves the public-default
// safety path: the trusted owner is untouched, the unsolicited installation
// is removed, and its safe numeric coordinates cross the audit barrier before
// the destructive request.
func TestInstallationJanitorRemovesUnknownOwner(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	var deletes []string
	recorder := &removalRecorder{}
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handleExactGrant(w, r, fixtureRepositoryID) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_, _ = io.WriteString(w, `[
				{"id":701,"app_id":501,"target_id":101,"repository_selection":"selected","account":{"login":"operator","id":101}},
				{"id":702,"app_id":501,"target_id":202,"account":{"login":"unsolicited-owner","id":202}}
			]`)
		case r.Method == http.MethodDelete:
			if len(recorder.snapshot()) != 1 {
				t.Error("delete reached GitHub before its audit record")
			}
			deletes = append(deletes, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})))
	defer srv.Close()

	janitor := newJanitor(t, ks, srv, publicAuthority(publish.TrustedInstallation{
		RegistrationID: 501,
		InstallationID: 701,
		Account:        "operator",
		AccountID:      101,
		RepositoryIDs:  []int64{fixtureRepositoryID},
	}), recorder, 10)
	cycle, err := janitor.RunCycle(context.Background())
	if err != nil {
		t.Fatalf("RunCycle: %v", err)
	}
	if cycle.Examined != 2 || cycle.Removed != 1 || cycle.RemovalLimitReached {
		t.Errorf("cycle = %+v", cycle)
	}
	if len(deletes) != 1 || deletes[0] != "/app/installations/702" {
		t.Errorf("deletes = %v, want only installation 702", deletes)
	}
	records := recorder.snapshot()
	if len(records) != 1 {
		t.Fatalf("audit records = %d, want 1", len(records))
	}
	want := publish.InstallationRemovalRecord{
		RequestedAt:    fixtureTime,
		RegistrationID: 501,
		InstallationID: 702,
		AccountID:      202,
		Reason:         publish.InstallationRemovalUntrustedOwner,
	}
	if !reflect.DeepEqual(records[0], want) {
		t.Errorf("audit record = %+v, want %+v", records[0], want)
	}
}

// TestInstallationJanitorBoundsRemovalWork proves a cycle never exceeds its
// destructive-work budget even when GitHub returns more unknown installations.
func TestInstallationJanitorBoundsRemovalWork(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	deletes := 0
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `[
				{"id":701,"app_id":501,"target_id":201,"account":{"login":"unknown-one","id":201}},
				{"id":702,"app_id":501,"target_id":202,"account":{"login":"unknown-two","id":202}},
				{"id":703,"app_id":501,"target_id":203,"account":{"login":"unknown-three","id":203}}
			]`)
			return
		}
		deletes++
		w.WriteHeader(http.StatusNoContent)
	})))
	defer srv.Close()

	janitor := newJanitor(t, ks, srv, publicAuthority(), &removalRecorder{}, 2)
	cycle, err := janitor.RunCycle(context.Background())
	if err != nil {
		t.Fatalf("RunCycle: %v", err)
	}
	if deletes != 2 || cycle.Removed != 2 || !cycle.RemovalLimitReached {
		t.Errorf("deletes = %d, cycle = %+v", deletes, cycle)
	}
}

// TestInstallationJanitorAttemptsRemovalSiblings is the regression for #290:
// one installation GitHub will not delete must not starve later removals in the
// same registration, and every failed or successful attempt spends the same
// pass-wide bound.
func TestInstallationJanitorAttemptsRemovalSiblings(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name         string
		maxRemovals  int
		wantDeletes  []string
		wantRemoved  int
		wantLimitHit bool
	}{
		{
			name:         "continues after a failed removal",
			maxRemovals:  3,
			wantDeletes:  []string{"/app/installations/702", "/app/installations/703", "/app/installations/704"},
			wantRemoved:  2,
			wantLimitHit: false,
		},
		{
			name:         "failed attempts spend the bound",
			maxRemovals:  2,
			wantDeletes:  []string{"/app/installations/702", "/app/installations/703"},
			wantRemoved:  1,
			wantLimitHit: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ks := publicJanitorKeystore(t)
			recorder := &removalRecorder{}
			var deletes []string
			srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if handleExactGrant(w, r, fixtureRepositoryID) {
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
					_, _ = io.WriteString(w, `[
						{"id":701,"app_id":501,"target_id":101,"repository_selection":"selected","account":{"login":"operator","id":101}},
						{"id":702,"app_id":501,"target_id":202,"account":{"login":"stuck","id":202}},
						{"id":703,"app_id":501,"target_id":203,"account":{"login":"removable-one","id":203}},
						{"id":704,"app_id":501,"target_id":204,"account":{"login":"removable-two","id":204}}
					]`)
				case r.Method == http.MethodDelete:
					deletes = append(deletes, r.URL.Path)
					if r.URL.Path == "/app/installations/702" {
						http.Error(w, "installation cannot be deleted", http.StatusConflict)
						return
					}
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			})))
			defer srv.Close()

			janitor := newJanitor(t, ks, srv, publicAuthority(publish.TrustedInstallation{
				RegistrationID: 501,
				InstallationID: 701,
				Account:        "operator",
				AccountID:      101,
				RepositoryIDs:  []int64{fixtureRepositoryID},
			}), recorder, tt.maxRemovals)
			cycle, err := janitor.RunCycle(context.Background())
			if err == nil {
				t.Fatal("RunCycle succeeded despite the unremovable installation")
			}
			if !reflect.DeepEqual(deletes, tt.wantDeletes) {
				t.Errorf("deletes = %v, want %v", deletes, tt.wantDeletes)
			}
			if cycle.Removed != tt.wantRemoved || cycle.RemovalLimitReached != tt.wantLimitHit {
				t.Errorf("cycle = %+v, want Removed %d and RemovalLimitReached %t", cycle, tt.wantRemoved, tt.wantLimitHit)
			}
			if records := recorder.snapshot(); len(records) != len(tt.wantDeletes) {
				t.Errorf("audit records = %d, want one before each of %d attempts", len(records), len(tt.wantDeletes))
			}
		})
	}
}

func TestInstallationJanitorAttemptsRemovalSiblingsAfterSuspendFailure(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	recorder := &removalRecorder{}
	var effects []string
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handleExactGrant(w, r, fixtureRepositoryID) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_, _ = io.WriteString(w, `[
				{"id":701,"app_id":501,"target_id":101,"repository_selection":"all","account":{"login":"operator","id":101}},
				{"id":702,"app_id":501,"target_id":202,"account":{"login":"removable","id":202}}
			]`)
		case r.Method == http.MethodPut && r.URL.Path == "/app/installations/701/suspended":
			effects = append(effects, r.Method+" "+r.URL.Path)
			http.Error(w, "installation cannot be suspended", http.StatusConflict)
		case r.Method == http.MethodDelete:
			effects = append(effects, r.Method+" "+r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})))
	defer srv.Close()

	janitor := newJanitor(t, ks, srv, publicAuthority(publish.TrustedInstallation{
		RegistrationID: 501,
		InstallationID: 701,
		Account:        "operator",
		AccountID:      101,
		RepositoryIDs:  []int64{fixtureRepositoryID},
	}), recorder, 2)
	cycle, err := janitor.RunCycle(context.Background())
	if err == nil {
		t.Fatal("RunCycle succeeded despite the unsuspendable installation")
	}
	wantEffects := []string{
		"PUT /app/installations/701/suspended",
		"DELETE /app/installations/702",
	}
	if !reflect.DeepEqual(effects, wantEffects) {
		t.Errorf("effects = %v, want %v (and no delete of unsuspended installation 701)", effects, wantEffects)
	}
	if cycle.Removed != 1 || cycle.RemovalLimitReached {
		t.Errorf("cycle = %+v, want one completed removal within the two-attempt bound", cycle)
	}
	if records := recorder.snapshot(); len(records) != 2 {
		t.Errorf("audit records = %d, want one before each attempt", len(records))
	}
}

func TestInstallationJanitorKeepsEarlierFailureWhenAuditBarrierFails(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	errJournal := errors.New("journal became unwritable")
	recorder := &failSecondRemovalRecorder{err: errJournal}
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `[
				{"id":702,"app_id":501,"target_id":202,"account":{"login":"stuck","id":202}},
				{"id":703,"app_id":501,"target_id":203,"account":{"login":"later","id":203}}
			]`)
		case r.Method == http.MethodDelete && r.URL.Path == "/app/installations/702":
			http.Error(w, "installation cannot be deleted", http.StatusConflict)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})))
	defer srv.Close()

	janitor := newJanitor(t, ks, srv, publicAuthority(), recorder, 2)
	_, err := janitor.RunCycle(context.Background())
	if !errors.Is(err, errJournal) {
		t.Fatalf("RunCycle error = %v, want the audit-barrier failure", err)
	}
	var apiErr *publish.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Errorf("RunCycle error = %v, want the earlier failed delete too", err)
	}
}

// TestInstallationJanitorEnumeratesBeforePaginatedDeletes is the regression
// for review finding P2: deleting from page one must not shift the first row
// of page two into an already-observed page and allow false clean coverage.
func TestInstallationJanitorEnumeratesBeforePaginatedDeletes(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	const pageSize = 100
	type wireInstallation struct {
		ID       int64 `json:"id"`
		AppID    int64 `json:"app_id"`
		TargetID int64 `json:"target_id"`
		Account  struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"account"`
	}
	newWireInstallation := func(id, accountID int64, login string) wireInstallation {
		installation := wireInstallation{ID: id, AppID: 501, TargetID: accountID}
		installation.Account.Login = login
		installation.Account.ID = accountID
		return installation
	}

	installations := make([]wireInstallation, 0, 101)
	installations = append(installations, newWireInstallation(701, 201, "unknown-one"))
	for id := int64(702); id < 801; id++ {
		installations = append(installations, newWireInstallation(id, id, "unknown-"+strconv.FormatInt(id, 10)))
	}
	installations = append(installations, newWireInstallation(801, 202, "unknown-two"))

	var mu sync.Mutex
	var events []string
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			start := (page - 1) * pageSize
			end := min(start+pageSize, len(installations))
			if start > len(installations) {
				start = len(installations)
			}
			events = append(events, "GET "+strconv.Itoa(page))
			_ = json.NewEncoder(w).Encode(installations[start:end])
		case http.MethodDelete:
			id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/app/installations/"), 10, 64)
			events = append(events, "DELETE "+strconv.FormatInt(id, 10))
			for index, installation := range installations {
				if installation.ID == id {
					installations = append(installations[:index], installations[index+1:]...)
					break
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}
	})))
	defer srv.Close()

	janitor := newJanitor(t, ks, srv, publicAuthority(), &removalRecorder{}, 101)
	cycle, err := janitor.RunCycle(context.Background())
	if err != nil {
		t.Fatalf("RunCycle: %v", err)
	}
	if cycle.Examined != 101 || cycle.Removed != 101 || cycle.RemovalLimitReached {
		t.Errorf("cycle = %+v", cycle)
	}
	if len(events) != 103 || events[0] != "GET 1" || events[1] != "GET 2" ||
		events[2] != "DELETE 701" || events[len(events)-1] != "DELETE 801" {
		t.Errorf("events = %v, want both GETs before 101 ordered deletes", events)
	}
}

// TestInstallationJanitorAuditFailurePreventsDelete is the refute-first
// destructive-path check: an unavailable audit sink cannot produce an
// unlogged uninstall.
func TestInstallationJanitorAuditFailurePreventsDelete(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	deletes := 0
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w,
				`[{"id":701,"app_id":501,"target_id":201,"account":{"login":"unknown","id":201}}]`)
			return
		}
		deletes++
		w.WriteHeader(http.StatusNoContent)
	})))
	defer srv.Close()

	recorder := &removalRecorder{err: errors.New("audit unavailable")}
	janitor := newJanitor(t, ks, srv, publicAuthority(), recorder, 1)
	if _, err := janitor.RunCycle(context.Background()); err == nil {
		t.Fatal("RunCycle succeeded with a failing audit recorder")
	}
	if deletes != 0 {
		t.Errorf("issued %d deletes without an audit record", deletes)
	}
}

// TestInstallationJanitorRequiresRegistrationOwner is the local-policy
// refutation: an empty or misbound authority source cannot make the janitor
// interpret every installation, including the operator's own, as removable.
func TestInstallationJanitorRequiresRegistrationOwner(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	requests := 0
	client := &http.Client{Transport: cleanupTransportFunc(func(*http.Request) (*http.Response, error) {
		requests++
		return nil, errors.New("request should not be sent")
	})}
	janitor, err := publish.NewInstallationJanitor(
		ks,
		client,
		"https://api.github.test",
		installationAuthoritySource{},
		&removalRecorder{},
		&captureMintRecorder{},
		newMemoryMintHolds(),
		fixedNow,
		1,
	)
	if err != nil {
		t.Fatalf("NewInstallationJanitor: %v", err)
	}
	if _, err := janitor.RunCycle(context.Background()); err == nil {
		t.Fatal("RunCycle accepted a trusted-owner set missing the registration owner")
	}
	if requests != 0 {
		t.Errorf("sent %d requests under an incomplete trusted-owner policy", requests)
	}
}

// TestInstallationJanitorRejectsMalformedIdentityBeforeDelete is the returned-
// object refutation: an App-ID mismatch cannot supply a deletion coordinate,
// enter the audit log, or reflect attacker-controlled account text.
func TestInstallationJanitorRejectsMalformedIdentityBeforeDelete(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	const untrustedLogin = "attacker-ghs_LEAKY"
	deletes := 0
	recorder := &removalRecorder{}
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = fmt.Fprintf(w,
				`[{"id":701,"app_id":999,"target_id":201,"account":{"login":%q,"id":201}}]`,
				untrustedLogin,
			)
			return
		}
		deletes++
		w.WriteHeader(http.StatusNoContent)
	})))
	defer srv.Close()

	janitor := newJanitor(t, ks, srv, publicAuthority(), recorder, 1)
	_, err := janitor.RunCycle(context.Background())
	if !errors.Is(err, publish.ErrInstallationResolution) {
		t.Fatalf("err = %v, want ErrInstallationResolution", err)
	}
	if deletes != 0 || len(recorder.snapshot()) != 0 {
		t.Errorf("malformed identity reached %d deletes and %d audit records", deletes, len(recorder.snapshot()))
	}
	if strings.Contains(err.Error(), untrustedLogin) {
		t.Errorf("error reflected untrusted account text: %v", err)
	}
}

// TestResolutionRequiresActiveJanitor proves a registration is refused before
// GitHub is contacted when no always-on janitor covers it.
func TestResolutionRequiresActiveJanitor(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	requests := 0
	client := &http.Client{Transport: cleanupTransportFunc(func(*http.Request) (*http.Response, error) {
		requests++
		return nil, errors.New("request should not be sent")
	})}
	resolver := publish.NewInstallationResolver(ks, client, "https://api.github.test", fixedNow)
	if _, err := resolver.Resolve(context.Background(), "operator"); !errors.Is(err, publish.ErrJanitorInactive) {
		t.Fatalf("err = %v, want ErrJanitorInactive", err)
	}
	if requests != 0 {
		t.Errorf("sent %d requests before the janitor gate", requests)
	}
}

// TestInstallationJanitorRunActivatesOnlyAfterCleanPass checks the runtime
// status contract consumed by minting and, later, doctor: startup is closed,
// the first complete pass activates the registration, and shutdown closes it.
func TestInstallationJanitorRunActivatesOnlyAfterCleanPass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ks := publicJanitorKeystore(t)
		secondStarted := make(chan struct{}, 1)
		releaseSecond := make(chan struct{})
		installationCalls := 0
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if handleExactGrant(w, r, fixtureRepositoryID) {
				return
			}
			if r.Method != http.MethodGet || r.URL.Path != "/app/installations" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				http.Error(w, "unexpected request", http.StatusNotFound)
				return
			}
			installationCalls++
			if installationCalls == 2 {
				secondStarted <- struct{}{}
				select {
				case <-releaseSecond:
				case <-r.Context().Done():
					return
				}
			}
			_, _ = io.WriteString(w,
				`[{"id":701,"app_id":501,"target_id":101,"repository_selection":"selected","account":{"login":"operator","id":101}}]`)
		})
		client := &http.Client{Transport: cleanupTransportFunc(func(req *http.Request) (*http.Response, error) {
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			return recorder.Result(), nil
		})}
		janitor, err := publish.NewInstallationJanitor(ks, client, "https://api.github.test",
			publicAuthority(publish.TrustedInstallation{
				RegistrationID: 501,
				InstallationID: 701,
				Account:        "operator",
				AccountID:      101,
				RepositoryIDs:  []int64{fixtureRepositoryID},
			}), &removalRecorder{}, &captureMintRecorder{}, newMemoryMintHolds(), fixedNow, 1)
		if err != nil {
			t.Fatalf("NewInstallationJanitor: %v", err)
		}
		if janitor.ActiveFor(501) {
			t.Fatal("janitor active before its first pass")
		}
		if janitor.AllowsRepository(501, 701, fixtureRepositoryID) {
			t.Fatal("trusted grant allowed before the first pass")
		}
		const interval = 10 * time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- janitor.Run(ctx, interval) }()
		stop := sync.OnceFunc(func() {
			cancel()
			close(releaseSecond)
			if err := <-done; err != nil {
				t.Errorf("Run shutdown: %v", err)
			}
		})
		t.Cleanup(stop)

		// Wait for coverage publication and the timer wait, not just the
		// HTTP response. Fake time stays put while this goroutine asserts.
		synctest.Wait()
		if !janitor.ActiveFor(501) {
			t.Fatal("janitor did not activate after a clean pass")
		}
		if !janitor.AllowsRepository(501, 701, fixtureRepositoryID) {
			t.Fatal("exact trusted grant did not enter the mint allow-set")
		}
		time.Sleep(interval)
		<-secondStarted
		synctest.Wait()
		// The last complete pass's coverage is served while the next one runs
		// (#3215); shutdown, like a failed pass, withdraws it.
		if !janitor.ActiveFor(501) {
			t.Fatal("janitor withdrew the last pass's coverage while the next pass was blocked")
		}
		if !janitor.AllowsRepository(501, 701, fixtureRepositoryID) {
			t.Fatal("trusted grant was denied while the next pass was blocked")
		}
		stop()
		if janitor.ActiveFor(501) {
			t.Fatal("janitor remained active after shutdown")
		}
		if janitor.AllowsRepository(501, 701, fixtureRepositoryID) {
			t.Fatal("trusted grant remained allowed after shutdown")
		}
	})
}

// TestUnknownInstallationCannotMintOrCreateAttention exercises the invariant
// against an active public-registration gate. An unsolicited installation
// cannot be selected for the trusted repository, reaches no token endpoint,
// and the publish path has no AttentionItem side effect.
func TestUnknownInstallationCannotMintOrCreateAttention(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	s := newTestStore(t)
	seedTrust(t, s, testTrustRepo)
	trust, err := publish.NewStoreTrustSource(s)
	if err != nil {
		t.Fatalf("NewStoreTrustSource: %v", err)
	}
	tokenRequests := 0
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			_, _ = fmt.Fprint(w,
				`[{"id":702,"app_id":501,"target_id":202,"repository_selection":"selected","account":{"login":"unsolicited-owner","id":202}}]`)
			return
		}
		tokenRequests++
		w.WriteHeader(http.StatusCreated)
	})))
	defer srv.Close()

	m := publish.NewMinterWithJanitor(
		ks,
		srv.Client(),
		srv.URL,
		&captureRecorder{},
		trust,
		fixedNow,
		activeJanitorStatus{},
	)
	if _, err := m.MintInstallationToken(context.Background(), testTrustRepo); !errors.Is(err, publish.ErrNoInstallation) {
		t.Fatalf("err = %v, want ErrNoInstallation", err)
	}
	if tokenRequests != 0 {
		t.Errorf("unknown installation reached %d token requests", tokenRequests)
	}

	attentionItems := 0
	err = s.Read(context.Background(), func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(context.Background())
		attentionItems = len(items)
		return err
	})
	if err != nil {
		t.Fatalf("read attention state: %v", err)
	}
	if attentionItems != 0 {
		t.Errorf("unknown installation produced %d AttentionItems", attentionItems)
	}
}

// TestInstallationJanitorPublishesListingAsDiagnosticOnly proves a pass keeps
// what it listed per registration, including an installation it removed and
// the grants it read, and that the listing grants nothing: the removal still
// withholds coverage, and the removed installation never enters the allow-set.
func TestInstallationJanitorPublishesListingAsDiagnosticOnly(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handleExactGrant(w, r, fixtureRepositoryID) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_, _ = io.WriteString(w, `[
				{"id":701,"app_id":501,"target_id":101,"repository_selection":"selected","account":{"login":"operator","id":101}},
				{"id":702,"app_id":501,"target_id":202,"repository_selection":"all","account":{"login":"unsolicited-owner","id":202}}
			]`)
		case r.Method == http.MethodDelete && r.URL.Path == "/app/installations/702":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})))
	defer srv.Close()

	janitor := newJanitor(t, ks, srv, publicAuthority(publish.TrustedInstallation{
		RegistrationID: 501,
		InstallationID: 701,
		Account:        "operator",
		AccountID:      101,
		RepositoryIDs:  []int64{fixtureRepositoryID},
	}), &removalRecorder{}, 10)
	if got := janitor.ObservedInstallations(501); len(got) != 0 {
		t.Fatalf("listing before the first pass = %+v", got)
	}
	if err := janitor.RunScheduledPass(context.Background()); err != nil {
		t.Fatalf("RunScheduledPass: %v", err)
	}
	want := []publish.JanitorObservedInstallation{
		{
			InstallationID:      701,
			AccountLogin:        "operator",
			AccountID:           101,
			RepositorySelection: "selected",
			RepositoryIDs:       []int64{fixtureRepositoryID},
		},
		{
			InstallationID:      702,
			AccountLogin:        "unsolicited-owner",
			AccountID:           202,
			RepositorySelection: "all",
		},
	}
	if got := janitor.ObservedInstallations(501); !reflect.DeepEqual(got, want) {
		t.Fatalf("listing = %+v, want %+v", got, want)
	}
	if janitor.ActiveFor(501) {
		t.Fatal("a pass that removed an installation published coverage")
	}
	if janitor.AllowsRepository(501, 701, fixtureRepositoryID) ||
		janitor.AllowsRepository(501, 702, fixtureRepositoryID) {
		t.Fatal("a listed installation entered the allow-set")
	}
	if got := janitor.ObservedInstallations(502); len(got) != 0 {
		t.Fatalf("listing for an unknown registration = %+v", got)
	}
}

func TestObservedInstallationsReadEmptyGrantsAsAnEmptyList(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handleExactGrant(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_, _ = io.WriteString(w, `[{"id":701,"app_id":501,"target_id":101,"repository_selection":"selected","account":{"login":"operator","id":101}}]`)
		case r.Method == http.MethodPut && r.URL.Path == "/app/installations/701/suspended",
			r.Method == http.MethodDelete && r.URL.Path == "/app/installations/701":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})))
	defer srv.Close()

	janitor := newJanitor(t, ks, srv, publicAuthority(publish.TrustedInstallation{
		RegistrationID: 501,
		InstallationID: 701,
		Account:        "operator",
		AccountID:      101,
		RepositoryIDs:  []int64{fixtureRepositoryID},
	}), &removalRecorder{}, 10)
	if err := janitor.RunScheduledPass(context.Background()); err != nil {
		t.Fatalf("RunScheduledPass: %v", err)
	}
	got := janitor.ObservedInstallations(501)
	if len(got) != 1 || got[0].RepositoryIDs == nil || len(got[0].RepositoryIDs) != 0 {
		t.Fatalf("listing = %+v, want installation 701 with an empty, non-nil grant set", got)
	}
}

func TestRunScheduledPassAndRunCycleRefuseWhileRunIsActive(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handleExactGrant(w, r, fixtureRepositoryID) {
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			_, _ = io.WriteString(w, `[{"id":701,"app_id":501,"target_id":101,"repository_selection":"selected","account":{"login":"operator","id":101}}]`)
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	})))
	defer srv.Close()

	janitor := newJanitor(t, ks, srv, publicAuthority(publish.TrustedInstallation{
		RegistrationID: 501,
		InstallationID: 701,
		Account:        "operator",
		AccountID:      101,
		RepositoryIDs:  []int64{fixtureRepositoryID},
	}), &removalRecorder{}, 10)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- janitor.Run(ctx, time.Hour) }()
	awaitActive(t, janitor, 501)

	if err := janitor.RunScheduledPass(context.Background()); err == nil {
		t.Error("RunScheduledPass ran while the always-on loop was active")
	}
	if _, err := janitor.RunCycle(context.Background()); err == nil {
		t.Error("RunCycle ran while the always-on loop was active")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run shutdown: %v", err)
	}
}

func TestRunCycleActivatesNoGateAndPublishesNoDiagnostics(t *testing.T) {
	t.Parallel()
	ks := publicJanitorKeystore(t)
	var mu sync.Mutex
	failListing := false
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if handleExactGrant(w, r, fixtureRepositoryID) {
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			mu.Lock()
			fail := failListing
			mu.Unlock()
			if fail {
				http.Error(w, "server error", http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, `[{"id":701,"app_id":501,"target_id":101,"repository_selection":"selected","account":{"login":"operator","id":101}}]`)
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	})))
	defer srv.Close()

	janitor := newJanitor(t, ks, srv, publicAuthority(publish.TrustedInstallation{
		RegistrationID: 501,
		InstallationID: 701,
		Account:        "operator",
		AccountID:      101,
		RepositoryIDs:  []int64{fixtureRepositoryID},
	}), &removalRecorder{}, 10)
	if _, err := janitor.RunCycle(context.Background()); err != nil {
		t.Fatalf("clean RunCycle: %v", err)
	}
	if janitor.ActiveFor(501) || janitor.AllowsRepository(501, 701, fixtureRepositoryID) {
		t.Fatal("a one-off RunCycle activated the runtime gate")
	}
	if got := janitor.ObservedInstallations(501); len(got) != 0 {
		t.Fatalf("a one-off RunCycle published its listing: %+v", got)
	}

	mu.Lock()
	failListing = true
	mu.Unlock()
	if _, err := janitor.RunCycle(context.Background()); err == nil {
		t.Fatal("RunCycle hid a registration failure")
	}
	if got := janitor.RegistrationFaults(); len(got) != 0 {
		t.Fatalf("a one-off RunCycle published faults: %+v", got)
	}
}
