package daemoncompose

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/usagecollect"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestUsageCollectorsForProduction(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	collectors, claude, err := usageCollectorsFor(st, StartOptions{})
	if err != nil || claude == nil || len(collectors) != 2 ||
		collectors[domain.HarnessClientCodexCLI] == nil ||
		collectors[domain.HarnessClientClaudeCode] != ward.UsageCollector(claude) {
		t.Fatalf("usageCollectorsFor = %v, %v, %v; want Claude and Codex", collectors, claude, err)
	}
	answer, err := collectors[domain.HarnessClientCodexCLI].CollectUsage(t.Context(), runnerio.UsageCollectionRequest{})
	if err != nil || answer.Availability != domain.AvailabilityUnsupported || !strings.Contains(answer.Detail, "pinned") {
		t.Fatalf("unconfigured Codex = %+v, %v", answer, err)
	}
	injected := map[domain.HarnessClientKind]ward.UsageCollector{domain.HarnessClientCodexCLI: &blockingUsageCollector{}}
	collectors, claude, err = usageCollectorsFor(st, StartOptions{UsageCollectors: injected})
	if err != nil || claude != nil || !reflect.DeepEqual(collectors, injected) {
		t.Fatalf("usageCollectorsFor(injected) = %v, %v, %v; want the injected collectors and no Claude collector",
			collectors, claude, err)
	}
}

func TestUsageCollectorsForAddsAntigravityOnlyForAnUnattendedCLIHeldReviewer(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	reviewer := func(mode domain.OperatingMode, auth runnerio.CodexAuthMode) *ClaudeDriverConfig {
		return &ClaudeDriverConfig{
			OperatingMode: mode, ReviewAuthMode: auth, ContainerBin: "/usr/local/bin/container",
			ReviewImage: "registry.example/agent-agy@sha256:" + strings.Repeat("3", 64),
		}
	}
	for _, tc := range []struct {
		name   string
		claude *ClaudeDriverConfig
		want   bool
	}{
		{"unattended CLI-held reviewer", reviewer(domain.ModeUnattended, runnerio.CodexAuthCLIHeld), true},
		{"unattended subscription reviewer", reviewer(domain.ModeUnattended, runnerio.CodexAuthSubscription), false},
		{"attended CLI-held reviewer", reviewer(domain.ModeAttendedDev, runnerio.CodexAuthCLIHeld), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			collectors, claude, err := usageCollectorsFor(st, StartOptions{Claude: tc.claude})
			if err != nil || claude == nil || collectors[domain.HarnessClientClaudeCode] != ward.UsageCollector(claude) {
				t.Fatalf("usageCollectorsFor = %v, %v, %v; want the Claude collector", collectors, claude, err)
			}
			antigravity, ok := collectors[domain.HarnessClientAntigravityCLI].(ward.AntigravityUsageCollector)
			if ok != tc.want || collectors[domain.HarnessClientCodexCLI] == nil || len(collectors) != map[bool]int{true: 3, false: 2}[tc.want] {
				t.Fatalf("collectors = %v, want an Antigravity collector: %t", collectors, tc.want)
			}
			if ok && (antigravity.Image != tc.claude.ReviewImage || antigravity.Gate == nil || antigravity.HomeVolume == nil) {
				t.Errorf("Antigravity collector = %+v, want the review image, the store's gate, and its volume lookup", antigravity)
			}
		})
	}
}

func TestClaudeUsageSinkCollectsAKeptCapture(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	const pool = domain.UsagePoolID("pool-claude")
	now := time.Now().UTC()
	seedUsageEnrollment(t, st, "auth-claude", "enroll-claude", pool, domain.HarnessClientClaudeCode, now.Add(-time.Hour))
	collectors, claude, err := usageCollectorsFor(st, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	usage := usagecollect.New(st, collectors, usagecollect.Config{})
	ctx, cancel := context.WithCancel(t.Context())
	usage.Start(ctx)
	t.Cleanup(func() {
		cancel()
		usage.Wait()
	})
	sink := claudeUsageSink{collector: claude, usage: usage}

	weeklyReset := now.Add(48 * time.Hour).Truncate(time.Second)
	capture := exec.ClaudeUsageCapture{
		ObservedAt: now.Add(-time.Minute).Truncate(time.Second),
		Windows:    []exec.ClaudeUsageWindow{{Window: "seven_day", UsedPercent: 57, ResetsAt: &weeklyReset}},
		Events:     []exec.ClaudeRateLimitEvent{},
	}
	if err := sink.ClaudeUsageCaptured(ctx, pool, "enroll-claude", 1, capture); err != nil {
		t.Fatalf("ClaudeUsageCaptured() error = %v", err)
	}
	report, err := usage.Refresh(ctx, pool)
	if err != nil || report.Outcome != usagecollect.OutcomeCollected {
		t.Fatalf("refresh = %+v, %v; want collected", report, err)
	}
	record := *report.Observation
	if len(record.Windows) != 1 || record.Windows[0].Window != "seven_day" ||
		record.Windows[0].Length == nil || *record.Windows[0].Length != 7*24*time.Hour {
		t.Fatalf("windows = %+v, want the weekly reading with its length", record.Windows)
	}

	eventOnly := exec.ClaudeUsageCapture{
		ObservedAt: capture.ObservedAt.Add(30 * time.Second),
		Windows:    []exec.ClaudeUsageWindow{},
		Events:     []exec.ClaudeRateLimitEvent{{Window: "five_hour", Status: "allowed"}},
	}
	if err := sink.ClaudeUsageCaptured(ctx, pool, "enroll-claude", 1, eventOnly); err != nil {
		t.Fatalf("ClaudeUsageCaptured(event only) error = %v", err)
	}
	if after := readPoolRecord(t, st, pool); !reflect.DeepEqual(after, record) {
		t.Fatalf("record after an event-only capture = %+v, want %+v", after, record)
	}
}

func readPoolRecord(t *testing.T, st *store.Store, pool domain.UsagePoolID) domain.PoolUsageObservation {
	t.Helper()
	var record domain.PoolUsageObservation
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		record, err = tx.GetPoolUsageObservation(t.Context(), pool)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record
}
