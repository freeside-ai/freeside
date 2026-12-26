package main

import (
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestStoppedDaemonOnboardStartsNoJanitorUnderADrain(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	drain := engine.UpdateDrain{Store: st, Build: domain.Digest("sha256:" + strings.Repeat("b", 64)), Now: time.Now}
	if _, err := drain.Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	run := func(*publish.InstallationJanitor) error {
		t.Error("onboarding ran under a drain")
		return nil
	}
	ready := func(*publish.InstallationJanitor) (bool, error) { return true, nil }
	for name, err := range map[string]error{
		"pending": withDurableInstallationPoll(t.Context(), st, nil, nil, nil, "", 91, io.Discard, run),
		"trusted": withInstallationJanitor(t.Context(), st, nil, nil, nil, "", 91, time.Second, io.Discard, ready, run),
	} {
		if !errors.Is(err, store.ErrUpdateDrainInForce) {
			t.Errorf("%s: %v, want the update drain refusal", name, err)
		}
	}
}
