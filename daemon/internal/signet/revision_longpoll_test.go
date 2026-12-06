package signet_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

func currentRevision(t *testing.T, service *signet.Service) signet.ServerRevision {
	t.Helper()
	revision, err := service.Revision(context.Background())
	if err != nil {
		t.Fatalf("Revision: %v", err)
	}
	return revision
}

func TestRevisionLongPollRejectsAMalformedAfter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handler := signet.NewHTTPHandler(f.service, testAuthorizer)
	for _, query := range []string{"after=abc", "after=-1", "after=1.5", "after=", "after=1&after=2"} {
		response := authenticatedRequest(t, handler, http.MethodGet, "/sync/revision?"+query, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d body=%s, want 400", query, response.Code, response.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body["message"] == "" {
			t.Fatalf("%s: body = %s, want the error shape", query, response.Body.String())
		}
	}
}

func TestRevisionLongPollAnswersOverHTTPAfterACommit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		handler := signet.NewHTTPHandler(f.service, testAuthorizer)
		start := currentRevision(t, f.service)

		response := serveInBackground(handler, "Bearer test-device-1", start.Revision)
		requireNoResponse(t, response)
		if _, err := f.service.Revoke(context.Background(), f.device.ID, f.device.ID); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		synctest.Wait()
		recorder := <-response
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s, want 200", recorder.Code, recorder.Body.String())
		}
		var got signet.ServerRevision
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got.Revision != start.Revision+1 {
			t.Fatalf("answer = %+v, want revision %d", got, start.Revision+1)
		}
	})
}

func TestRevisionLongPollRefusesADeviceRevokedDuringTheWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		handler := signet.NewHTTPHandler(f.service, signet.NewRequestAuthorizer(f.store))
		token, deviceID := pairedDevice(t, f, "Waiting device")
		start := currentRevision(t, f.service)

		response := serveInBackground(handler, "Bearer "+token, start.Revision)
		requireNoResponse(t, response)
		if _, err := f.service.Revoke(context.Background(), f.device.ID, deviceID); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
		synctest.Wait()
		recorder := <-response
		if recorder.Code != http.StatusUnauthorized || recorder.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("status = %d headers=%v body=%s, want 401 with a Bearer challenge",
				recorder.Code, recorder.Header(), recorder.Body.String())
		}
	})
}

func serveInBackground(handler http.Handler, authorization string, after int64) <-chan *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/sync/revision?after="+strconv.FormatInt(after, 10), nil)
	request.Header.Set("Authorization", authorization)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		done <- recorder
	}()
	synctest.Wait()
	return done
}

func requireNoResponse(t *testing.T, response <-chan *httptest.ResponseRecorder) {
	t.Helper()
	select {
	case recorder := <-response:
		t.Fatalf("answered %d %s before any commit, want a held request", recorder.Code, recorder.Body.String())
	default:
	}
}
