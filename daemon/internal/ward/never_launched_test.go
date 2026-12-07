package ward

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestNeverLaunchedFailsClosed(t *testing.T) {
	t.Parallel()
	const id = domain.InvocationID("inv-remediate-2-run-1")
	runID := testHandoffSpec().RunID
	names := RuntimeResourceNamesFor(runID)
	preJob := PreJobContainerNameForInvocation(id)
	unavailable := errors.New("fixture runtime unavailable")
	for _, tc := range []struct {
		name  string
		setup func(*handoffFixture, *fakeJournal, context.CancelFunc)
		want  string
	}{
		{name: "clean absence", setup: func(*handoffFixture, *fakeJournal, context.CancelFunc) {}},
		{name: "another invocation's objects", setup: func(fx *handoffFixture, _ *fakeJournal, _ context.CancelFunc) {
			fx.rt.ctrs[PreJobContainerNameForInvocation("inv-other")] = &fakeCtr{stopped: true}
		}},
		{name: "journal record", want: "journal holds a record", setup: func(_ *handoffFixture, j *fakeJournal, _ context.CancelFunc) {
			j.put(HandoffJournalRecord{RunID: runID})
		}},
		{name: "journal record opened during the reads", want: "journal holds a record", setup: func(fx *handoffFixture, j *fakeJournal, _ context.CancelFunc) {
			fx.rt.onListNetworks = func(list []NetworkSummary) ([]NetworkSummary, error) {
				j.put(HandoffJournalRecord{RunID: runID})
				return list, nil
			}
		}},
		{name: "listed pre-job container", want: preJob, setup: func(fx *handoffFixture, _ *fakeJournal, _ context.CancelFunc) {
			fx.rt.onListContainers = func([]ContainerSummary) ([]ContainerSummary, error) {
				return []ContainerSummary{{ID: preJob}}, nil
			}
		}},
		{name: "listed handoff container", want: names.Containers[0], setup: func(fx *handoffFixture, _ *fakeJournal, _ context.CancelFunc) {
			fx.rt.onListContainers = func([]ContainerSummary) ([]ContainerSummary, error) {
				return []ContainerSummary{{ID: names.Containers[0]}}, nil
			}
		}},
		{name: "listed volume", want: names.Volumes[0], setup: func(fx *handoffFixture, _ *fakeJournal, _ context.CancelFunc) {
			fx.rt.onListVolumes = func([]VolumeSummary) ([]VolumeSummary, error) {
				return []VolumeSummary{{Name: names.Volumes[0]}}, nil
			}
		}},
		{name: "listed network", want: names.Networks[0], setup: func(fx *handoffFixture, _ *fakeJournal, _ context.CancelFunc) {
			fx.rt.onListNetworks = func([]NetworkSummary) ([]NetworkSummary, error) {
				return []NetworkSummary{{Name: names.Networks[0]}}, nil
			}
		}},
		{name: "pre-job container only inspect returns", want: preJob, setup: func(fx *handoffFixture, _ *fakeJournal, _ context.CancelFunc) {
			fx.rt.ctrs[preJob] = &fakeCtr{stopped: true}
			fx.rt.onListContainers = func([]ContainerSummary) ([]ContainerSummary, error) { return nil, nil }
		}},
		{name: "volume only inspect returns", want: names.Volumes[0], setup: func(fx *handoffFixture, _ *fakeJournal, _ context.CancelFunc) {
			fx.rt.vols[names.Volumes[0]] = &fakeVol{}
			fx.rt.onListVolumes = func([]VolumeSummary) ([]VolumeSummary, error) { return nil, nil }
		}},
		{name: "failed container list", want: "list containers", setup: func(fx *handoffFixture, _ *fakeJournal, _ context.CancelFunc) {
			fx.rt.onListContainers = func([]ContainerSummary) ([]ContainerSummary, error) { return nil, unavailable }
		}},
		{name: "failed volume list", want: "list volumes", setup: func(fx *handoffFixture, _ *fakeJournal, _ context.CancelFunc) {
			fx.rt.onListVolumes = func([]VolumeSummary) ([]VolumeSummary, error) { return nil, unavailable }
		}},
		{name: "failed network list", want: "list networks", setup: func(fx *handoffFixture, _ *fakeJournal, _ context.CancelFunc) {
			fx.rt.onListNetworks = func([]NetworkSummary) ([]NetworkSummary, error) { return nil, unavailable }
		}},
		{name: "context ended before the inspects", want: "did not finish", setup: func(fx *handoffFixture, _ *fakeJournal, cancel context.CancelFunc) {
			fx.rt.ctrs[preJob] = &fakeCtr{stopped: true}
			fx.rt.onListContainers = func([]ContainerSummary) ([]ContainerSummary, error) { return nil, nil }
			fx.rt.onListNetworks = func(list []NetworkSummary) ([]NetworkSummary, error) {
				cancel()
				return list, nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newHandoffFixture(t)
			j := fx.journalled()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tc.setup(fx, j, cancel)
			err := fx.backend(t).NeverLaunched(ctx, runID, id)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("clean absence refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("NeverLaunched = %v, want a refusal naming %q", err, tc.want)
			}
			fx.rt.mu.Lock()
			defer fx.rt.mu.Unlock()
			for _, call := range fx.rt.calls {
				if !strings.HasPrefix(call, "list-") && !strings.HasPrefix(call, "inspect") &&
					!strings.HasPrefix(call, "journal-get ") {
					t.Fatalf("the proof changed something: %q", call)
				}
			}
		})
	}
}

func TestNeverLaunchedRefusesAJournalReadErrorOtherThanNotFound(t *testing.T) {
	t.Parallel()
	runID := testHandoffSpec().RunID
	fx := newHandoffFixture(t)
	j := fx.journalled()
	j.failGet = map[string]error{runID: errors.New("fixture journal unreadable")}
	err := fx.backend(t).NeverLaunched(t.Context(), runID, domain.InvocationID("inv-remediate-2-run-1"))
	if err == nil || !strings.Contains(err.Error(), "inspect handoff journal") {
		t.Fatalf("NeverLaunched = %v, want a refusal naming the journal read", err)
	}
}
