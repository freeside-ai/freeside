package contract

import (
	"context"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/inference"
)

type Script struct {
	Response inference.Response
	Fail     bool
	Block    bool
}

type Factory struct {
	New      func(t *testing.T, script Script) (driver inference.Driver, started <-chan struct{})
	Requests func(*testing.T, inference.Driver) []inference.Request
}

const cancelWatchdog = 30 * time.Second

func Run(t *testing.T, factory Factory) {
	t.Helper()
	site := inference.ClassifierSite(inference.Budget{})
	fields := make(map[string]string, len(site.Fields))
	for _, field := range site.Fields {
		fields[field.Name] = "contract " + field.Name
	}
	request := inference.Request{
		SiteID: site.ID, Fields: fields,
		MaxOutput: site.MaxOutputBytes, MaxComputeUnits: site.MaxComputeUnits,
		Model: "contract-model",
	}
	const secret = inference.Secret("contract-secret")
	answer := inference.Response{
		Output:       []byte(`{"materiality":"high","confidence":"high","note":"Concrete reachable failure"}`),
		ComputeUnits: 12,
		Observed:     inference.Observed{ModelID: request.Model, OutputTokens: 12},
	}

	t.Run("response", func(t *testing.T) {
		driver, _ := factory.New(t, Script{Response: answer})
		got, err := driver.Complete(t.Context(), request, secret)
		if err != nil {
			t.Fatalf("Complete error = %v", err)
		}
		if string(got.Output) != string(answer.Output) || got.ComputeUnits != answer.ComputeUnits || got.Observed != answer.Observed {
			t.Fatalf("Complete = %+v, want %+v", got, answer)
		}
		requests := factory.Requests(t, driver)
		if len(requests) != 1 || !maps.Equal(requests[0].Fields, request.Fields) || requests[0].Model != request.Model {
			t.Fatalf("requests = %+v, want one with fields %v and model %q", requests, request.Fields, request.Model)
		}
	})

	t.Run("failure", func(t *testing.T) {
		driver, _ := factory.New(t, Script{Fail: true})
		got, err := driver.Complete(t.Context(), request, secret)
		if err == nil || !reflect.DeepEqual(got, inference.Response{}) {
			t.Fatalf("Complete = %+v, %v; want a zero response and an error", got, err)
		}
	})

	t.Run("cancellation in flight", func(t *testing.T) {
		driver, started := factory.New(t, Script{Block: true})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := complete(ctx, driver, request, secret)
		select {
		case <-started:
		case err := <-done:
			t.Fatalf("Complete returned before the call was in flight: %v", err)
		case <-time.After(cancelWatchdog):
			t.Fatalf("call neither started nor returned within %s", cancelWatchdog)
		}
		cancel()
		requireCanceledError(t, done)
	})

	t.Run("canceled before call", func(t *testing.T) {
		driver, _ := factory.New(t, Script{Block: true})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		requireCanceledError(t, complete(ctx, driver, request, secret))
	})
}

func complete(ctx context.Context, driver inference.Driver, request inference.Request, secret inference.Secret) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := driver.Complete(ctx, request, secret)
		done <- err
	}()
	return done
}

func requireCanceledError(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled call returned no error")
		}
	case <-time.After(cancelWatchdog):
		t.Fatalf("canceled call did not return within %s", cancelWatchdog)
	}
}
