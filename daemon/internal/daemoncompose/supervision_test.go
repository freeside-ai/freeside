package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	osexec "os/exec"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func TestScheduledExternalFailureThresholdRecordsTheRun(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 10, 1, 2, 3, 0, time.UTC)
	tracker := newScheduledFailureTracker(func() time.Time {
		observed := now
		now = now.Add(time.Minute)
		return observed
	}, nil)

	for attempt := 1; attempt <= scheduledFailureThreshold; attempt++ {
		consumption, err := tracker.consumption(domain.ScheduleJanitor,
			&publish.APIError{Status: http.StatusServiceUnavailable, RequestPath: "/installations"})
		if attempt < scheduledFailureThreshold {
			if err != nil || consumption.Outcome != domain.OutcomeObserveFailed {
				t.Fatalf("attempt %d = outcome %s, err %v; want observe_failed", attempt, consumption.Outcome, err)
			}
			continue
		}
		var run *scheduledFailureRunError
		if !errors.As(err, &run) || len(run.failures) != scheduledFailureThreshold {
			t.Fatalf("attempt %d error = %#v, want %d-failure run", attempt, err, scheduledFailureThreshold)
		}
		for _, want := range []string{
			"2026-08-10T01:02:03Z",
			"2026-08-10T01:03:03Z",
			"2026-08-10T01:04:03Z",
			"status 503",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("threshold error %q does not record %q", err, want)
			}
		}
	}
}

func TestScheduledFailureClassificationFailsClosed(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]error{
		"unclassified": errors.New("operational source unreadable"),
		"revoked authority": &publish.APIError{
			Status: http.StatusUnauthorized, RequestPath: "/installations",
		},
		"mixed transient and revoked": fmt.Errorf("wrapped pass: %w", errors.Join(
			&publish.APIError{Status: http.StatusServiceUnavailable, RequestPath: "/installations"},
			&publish.APIError{Status: http.StatusUnauthorized, RequestPath: "/installations"},
		)),
		"conformance regression caused by an exit": fmt.Errorf("scheduled doctor pass: %w",
			fmt.Errorf("re-prove image %s: %w", "image", &runnerio.ConformanceFailure{
				Backend: runnerio.BackendName, Check: runnerio.CheckCredentialContainment,
				Reason: "credential seed did not stop", Err: &osexec.ExitError{},
			})),
	} {
		t.Run(name, func(t *testing.T) {
			tracker := newScheduledFailureTracker(time.Now, nil)
			_, err := tracker.consumption(domain.ScheduleDoctor, failure)
			var run *scheduledFailureRunError
			if !errors.As(err, &run) || len(run.failures) != 1 {
				t.Fatalf("error = %#v, want immediate one-failure durable stop", err)
			}
		})
	}
}

func TestScheduledDroppedConnectionCountsTowardThreshold(t *testing.T) {
	t.Parallel()
	for name, dropped := range map[string]error{
		"closed before a response": droppedRequest(io.EOF),
		"dropped mid-response":     droppedRequest(io.ErrUnexpectedEOF),
		"HTTP/2 stream reset":      resetStreamError(t),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tracker := newScheduledFailureTracker(time.Now, nil)
			failure := fmt.Errorf("installation janitor: %w", dropped)
			for step, pass := range []struct {
				err  error
				want domain.ScheduleOccurrenceOutcome
			}{
				{failure, domain.OutcomeObserveFailed},
				{failure, domain.OutcomeObserveFailed},
				{nil, domain.OutcomeHandled},
				{failure, domain.OutcomeObserveFailed},
				{failure, domain.OutcomeObserveFailed},
			} {
				consumption, err := tracker.consumption(domain.ScheduleJanitor, pass.err)
				if err != nil || consumption.Outcome != pass.want {
					t.Fatalf("pass %d = outcome %s, err %v; want %s", step+1, consumption.Outcome, err, pass.want)
				}
			}
			_, err := tracker.consumption(domain.ScheduleJanitor, failure)
			var run *scheduledFailureRunError
			if !errors.As(err, &run) || len(run.failures) != scheduledFailureThreshold {
				t.Fatalf("error = %#v, want %d-failure run", err, scheduledFailureThreshold)
			}
		})
	}
}

func TestScheduledPermanentRequestFailureStopsAtOnce(t *testing.T) {
	t.Parallel()
	_, malformedURL := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://[bad", nil)
	for name, failure := range map[string]error{
		"unverified certificate": unverifiedCertificateError(t),
		"cancelled context":      cancelledRequestError(t),
		"malformed URL":          malformedURL,
		"bare EOF":               io.EOF,
		"dropped connection joined with revoked authority": fmt.Errorf("wrapped pass: %w", errors.Join(
			droppedRequest(io.EOF),
			&publish.APIError{Status: http.StatusUnauthorized, RequestPath: "/app/installations"},
		)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tracker := newScheduledFailureTracker(time.Now, nil)
			_, err := tracker.consumption(domain.ScheduleJanitor, failure)
			var run *scheduledFailureRunError
			if !errors.As(err, &run) || len(run.failures) != 1 {
				t.Fatalf("error = %#v, want immediate one-failure durable stop", err)
			}
		})
	}
}

func droppedRequest(cause error) error {
	return &url.Error{Op: "Get", URL: "https://api.github.com/app/installations", Err: cause}
}

func resetStreamError(t *testing.T) error {
	t.Helper()
	srv := httptest.NewUnstartedServer(strayrequest.Ignore(http.HandlerFunc(
		func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	err := failedRequest(t.Context(), t, srv.Client(), srv.URL+"/app/installations")
	if !strings.Contains(err.Error(), "INTERNAL_ERROR") {
		t.Fatalf("error = %v, want an HTTP/2 INTERNAL_ERROR stream reset", err)
	}
	return err
}

func unverifiedCertificateError(t *testing.T) error {
	t.Helper()
	srv := httptest.NewTLSServer(strayrequest.Ignore(http.NotFoundHandler()))
	t.Cleanup(srv.Close)
	return failedRequest(t.Context(), t, &http.Client{}, srv.URL+"/app/installations")
}

func cancelledRequestError(t *testing.T) error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return failedRequest(ctx, t, &http.Client{}, "http://127.0.0.1/app/installations")
}

func failedRequest(ctx context.Context, t *testing.T, client *http.Client, target string) error {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err == nil {
		_ = response.Body.Close()
		t.Fatalf("GET %s succeeded, want a failed request", target)
	}
	return err
}
