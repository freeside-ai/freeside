package publish_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type coveredJanitorStatus struct {
	covered    map[int64]bool
	faults     []publish.JanitorRegistrationFault
	churn      []publish.JanitorRegistrationChurn
	incomplete []publish.JanitorRegistrationIncomplete
}

func (s coveredJanitorStatus) ActiveFor(registrationID int64) bool {
	return s.covered[registrationID]
}

func (s coveredJanitorStatus) AllowsRepository(registrationID, _, _ int64) bool {
	return s.covered[registrationID]
}

func (s coveredJanitorStatus) RegistrationFaults() []publish.JanitorRegistrationFault {
	return s.faults
}

func (s coveredJanitorStatus) ChurningRegistrations() []publish.JanitorRegistrationChurn {
	return s.churn
}

func (s coveredJanitorStatus) IncompleteRegistrations() []publish.JanitorRegistrationIncomplete {
	return s.incomplete
}

func twoRegistrationForge(t *testing.T) (*publish.Keystore, *httptest.Server, func(int64) int) {
	t.Helper()
	ks := twoRegistrationKeystore(t)
	var mu sync.Mutex
	contacted := map[int64]int{}
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/app/installations" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			return
		}
		registrationID := requestingRegistration(t, r)
		mu.Lock()
		contacted[registrationID]++
		mu.Unlock()
		if registrationID == 601 {
			_, _ = io.WriteString(w, partnerInstallations)
			return
		}
		_, _ = io.WriteString(w, operatorInstallations)
	})))
	t.Cleanup(srv.Close)
	return ks, srv, func(registrationID int64) int {
		mu.Lock()
		defer mu.Unlock()
		return contacted[registrationID]
	}
}

func TestResolutionSurvivesAnInactiveNonMatchingRegistration(t *testing.T) {
	t.Parallel()
	ks, srv, contacted := twoRegistrationForge(t)
	resolver := publish.NewInstallationResolverWithJanitor(
		ks, srv.Client(), srv.URL, fixedNow,
		coveredJanitorStatus{covered: map[int64]bool{501: true}},
	)

	got, err := resolver.Resolve(context.Background(), "operator")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.RegistrationID != 501 || got.InstallationID != 701 {
		t.Errorf("binding = %+v, want installation 701 of registration 501", got)
	}
	if contacted(601) == 0 {
		t.Error("the uncovered registration was skipped, so its installations never entered the match set")
	}
}

func TestResolutionKeepsSiblingFaultTransientBeforeCoverage(t *testing.T) {
	t.Parallel()
	ks, srv, contacted := twoRegistrationForge(t)
	fault := errors.New("authority snapshot is unreadable")
	resolver := publish.NewInstallationResolverWithJanitor(
		ks, srv.Client(), srv.URL, fixedNow,
		coveredJanitorStatus{
			covered: map[int64]bool{},
			faults: []publish.JanitorRegistrationFault{{
				RegistrationID: 601,
				Err:            fault,
			}},
		},
	)

	_, err := resolver.Resolve(context.Background(), "operator")
	if !errors.Is(err, publish.ErrJanitorInactive) {
		t.Fatalf("err = %v, want transient janitor inactivity", err)
	}
	if errors.Is(err, fault) {
		t.Fatalf("err = %v, sibling fault escaped before repository matching", err)
	}
	if contacted(501) != 0 || contacted(601) != 0 {
		t.Error("resolution contacted the forge before any registration had coverage")
	}
}

func TestResolutionSurfacesAllRecordedFaultsBeforeCoverage(t *testing.T) {
	t.Parallel()
	ks, srv, contacted := twoRegistrationForge(t)
	firstFault := errors.New("operator authority snapshot is unreadable")
	secondFault := errors.New("partner authority snapshot is unreadable")
	resolver := publish.NewInstallationResolverWithJanitor(
		ks, srv.Client(), srv.URL, fixedNow,
		coveredJanitorStatus{
			covered: map[int64]bool{},
			faults: []publish.JanitorRegistrationFault{
				{RegistrationID: 501, Err: firstFault},
				{RegistrationID: 601, Err: secondFault},
			},
		},
	)

	_, err := resolver.Resolve(context.Background(), "operator")
	if !errors.Is(err, firstFault) || !errors.Is(err, secondFault) {
		t.Fatalf("err = %v, want both recorded janitor faults", err)
	}
	if errors.Is(err, publish.ErrJanitorInactive) {
		t.Fatalf("err = %v, all-registration faults were reduced to transient inactivity", err)
	}
	if contacted(501) != 0 || contacted(601) != 0 {
		t.Error("resolution contacted the forge before any registration had coverage")
	}
}

func TestMintNamesEveryCompletedPassWithdrawal(t *testing.T) {
	t.Parallel()
	fault := errors.New("authority snapshot is unreadable")
	registrationID := strconv.FormatInt(fixtureAppID, 10)
	tests := []struct {
		name      string
		status    coveredJanitorStatus
		want      string
		wantCause error
	}{
		{
			name: "fault",
			status: coveredJanitorStatus{faults: []publish.JanitorRegistrationFault{{
				RegistrationID: fixtureAppID, Err: fault,
			}}},
			want: "registration " + registrationID + " janitor fault", wantCause: fault,
		},
		{
			name: "churn",
			status: coveredJanitorStatus{churn: []publish.JanitorRegistrationChurn{{
				RegistrationID: fixtureAppID, ConsecutivePasses: 3,
			}}},
			want: "registration " + registrationID + " janitor removal churn for 3 consecutive passes",
		},
		{
			name: "incomplete",
			status: coveredJanitorStatus{incomplete: []publish.JanitorRegistrationIncomplete{{
				RegistrationID: fixtureAppID,
			}}},
			want: "registration " + registrationID + " janitor reconciliation incomplete: removal budget",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ks := newRegisteredKeystore(t)
			forge := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			})))
			defer forge.Close()
			test.status.covered = map[int64]bool{}
			minter := publish.NewMinterWithJanitor(
				ks, forge.Client(), forge.URL, &captureRecorder{}, conformantTrust(t),
				fixedNow, test.status,
			)
			_, err := minter.MintInstallationToken(context.Background(), testTrustRepo)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Resolve error = %v, want %q", err, test.want)
			}
			if errors.Is(err, publish.ErrJanitorInactive) {
				t.Fatalf("Resolve error = %v, want attributed withdrawal", err)
			}
			if test.wantCause != nil && !errors.Is(err, test.wantCause) {
				t.Fatalf("Resolve error = %v, want cause %v", err, test.wantCause)
			}
		})
	}
}

func TestResolutionSurvivesARealJanitorFault(t *testing.T) {
	t.Parallel()
	ks := twoRegistrationKeystore(t)
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/app/installations" {
			if requestingRegistration(t, r) == 601 {
				_, _ = io.WriteString(w, partnerInstallations)
				return
			}
			_, _ = io.WriteString(w, operatorInstallations)
			return
		}
		if !handleExactGrant(w, r, fixtureRepositoryID) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})))
	defer srv.Close()

	authority := &faultyAuthoritySource{
		entries: twoRegistrationAuthority(),
		errs:    map[int64]error{601: errAuthorityUnavailable},
	}
	janitor := newJanitor(t, ks, srv, authority, &removalRecorder{}, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- janitor.Run(ctx, time.Hour) }()

	awaitActive(t, janitor, 501)
	awaitFault(t, janitor, 601)

	resolver := publish.NewInstallationResolverWithJanitor(ks, srv.Client(), srv.URL, fixedNow, janitor)
	got, err := resolver.Resolve(context.Background(), "operator")
	if err != nil {
		t.Fatalf("Resolve while a sibling registration is faulted: %v", err)
	}
	if got.RegistrationID != 501 || got.InstallationID != 701 {
		t.Errorf("binding = %+v, want installation 701 of registration 501", got)
	}
	if _, err := resolver.Resolve(context.Background(), "partner"); !errors.Is(err, errAuthorityUnavailable) {
		t.Errorf("err = %v, want the faulted registration's durable diagnostic", err)
	}
	assertShutdown(t, cancel, done)
}

func TestResolutionDeniesWhenTheMatchingRegistrationIsInactive(t *testing.T) {
	t.Parallel()
	ks, srv, _ := twoRegistrationForge(t)
	resolver := publish.NewInstallationResolverWithJanitor(
		ks, srv.Client(), srv.URL, fixedNow,
		coveredJanitorStatus{covered: map[int64]bool{601: true}},
	)

	_, err := resolver.Resolve(context.Background(), "operator")
	if !errors.Is(err, publish.ErrJanitorInactive) {
		t.Fatalf("err = %v, want ErrJanitorInactive", err)
	}
	if !strings.Contains(err.Error(), "registration 501") {
		t.Errorf("err = %v, want it to name the denying registration 501", err)
	}
}

func TestResolutionDeniesAnAmbiguousMatchWithOneInactiveRegistration(t *testing.T) {
	t.Parallel()
	for _, active := range []int64{501, 502} {
		t.Run("covers-"+strconv.FormatInt(active, 10), func(t *testing.T) {
			ks := newTestKeystore(t)
			saveResolverApp(t, ks, "operator-one", 101, 501, publish.AppVisibilityPublic)
			saveResolverApp(t, ks, "operator-two", 102, 502, publish.AppVisibilityPublic)
			firstJWT, err := publish.AppJWT(fixtureKey(t), 501, fixtureTime)
			if err != nil {
				t.Fatal(err)
			}
			secondJWT, err := publish.AppJWT(fixtureKey(t), 502, fixtureTime)
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Header.Get("Authorization") {
				case "Bearer " + firstJWT.Reveal():
					_, _ = io.WriteString(w,
						`[{"id":701,"app_id":501,"target_id":202,"repository_selection":"selected","account":{"login":"freeasinbird","id":202}}]`)
				case "Bearer " + secondJWT.Reveal():
					_, _ = io.WriteString(w,
						`[{"id":702,"app_id":502,"target_id":202,"repository_selection":"selected","account":{"login":"freeasinbird","id":202}}]`)
				default:
					t.Error("unexpected registration JWT")
				}
			})))
			defer srv.Close()

			resolver := publish.NewInstallationResolverWithJanitor(
				ks, srv.Client(), srv.URL, fixedNow,
				coveredJanitorStatus{covered: map[int64]bool{active: true}},
			)

			denied := int64(502)
			if active == 502 {
				denied = 501
			}
			binding, err := resolver.Resolve(context.Background(), "freeasinbird")
			if err == nil {
				t.Fatalf("binding = %+v, want a denial: the owner matches two registrations", binding)
			}
			if !errors.Is(err, publish.ErrJanitorInactive) {
				t.Fatalf("err = %v, want ErrJanitorInactive for the uncovered matching registration", err)
			}
			if want := "registration " + strconv.FormatInt(denied, 10); !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to name the uncovered matching registration %d", err, denied)
			}
		})
	}
}
