package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestDecisionMadeDuringStartChecksRunsOnceTheyFinish(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	dbPath := filepath.Join(root, "freeside.db")
	seedTemplateStore(t, dbPath)
	cfg := config{
		Environment: environmentEphemeral, DBPath: dbPath, StateDir: stateDir,
		FakeDriverDir: filepath.Join(root, "driver"), ListenAddr: "127.0.0.1:0",
		ReconcileInterval: 5 * time.Millisecond, FakeDriverEnabled: true, SeedWalkingSkeleton: true,
	}
	client := &http.Client{Timeout: 30 * time.Second}
	defer client.CloseIdleConnections()
	seeded, err := run(t.Context(), nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	grant := pairingTestRedeem(t, client, seeded.Readiness().APIURL, seeded.Readiness().PairingCode)
	closeDaemon(t, seeded)

	feedback := "feedback-" + domain.ItemID(daemoncompose.DefaultFakeRunID)
	checked := false
	cfg.SeedWalkingSkeleton = false
	cfg.seams.BeforeCompose = func(ctx context.Context, d *daemoncompose.Daemon) error {
		checked = true
		for _, path := range []string{"/attention/items", "/runs", "/sync/bootstrap"} {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.Readiness().APIURL+path, nil)
			if err != nil {
				return err
			}
			request.Header.Set("Authorization", "Bearer "+grant.DeviceToken)
			response, err := client.Do(request)
			if err != nil {
				return err
			}
			if _ = response.Body.Close(); response.StatusCode != http.StatusOK {
				t.Errorf("GET %s while checking = %s", path, response.Status)
			}
		}
		if codes := openCodes(t, &daemon{Daemon: d}); !slices.Equal(codes, []string{daemoncompose.StartChecksRunningCode}) {
			t.Errorf("open health codes while checking = %v", codes)
		}
		approval, err := d.Attention.GetAttentionItem(ctx, "approval-"+domain.ItemID(daemoncompose.DefaultFakeRunID))
		if err != nil {
			return err
		}
		if _, err := d.Attention.Submit(ctx, signet.ClientCommand{
			CommandID: "approve-while-checking", DeviceID: grant.Device.Device.ID, ExpectedEntityVersion: approval.EntityVersion,
			Payload: signet.DecisionPayload{
				ItemID: approval.Item.ID, Action: domain.ActionApprove, ItemVersion: approval.Item.ItemVersion,
			},
		}); err != nil {
			t.Errorf("decide while checking: %v", err)
		}
		if startFinished(ctx, dbPath) {
			t.Error("a client waiting for the start counts it finished while its checks run")
		}
		if _, err := runDrainCommand(ctx, drainCommandConfig{DBPath: dbPath, Action: drainStatus}); err != nil {
			t.Errorf("drain -status while checking: %v", err)
		}
		for _, updateTarget := range []bool{false, true} {
			status, err := runDrainStatusCommand(ctx, dbPath, updateTarget)
			_, plain := status.(plainDrainStatus)
			_, update := status.(drainStatusResponse)
			if err != nil || plain == updateTarget || update != updateTarget {
				t.Errorf("drain -status with update target %t while checking = %T, %v; want the detailed status",
					updateTarget, status, err)
			}
		}
		_, err = runDrainCommand(ctx, drainCommandConfig{DBPath: dbPath, Action: drainRequest})
		requireStartChecksRefusal(t, "drain", err)
		requireStartChecksRefusal(t, "pairing-code",
			runPairingCodeCommand(ctx, []string{"-state-dir", stateDir}, io.Discard, io.Discard))
		requireStartChecksRefusal(t, "cause-counts",
			runCauseCountsCommand(ctx, []string{"-db", dbPath}, io.Discard, io.Discard))
		if _, err := d.Attention.GetAttentionItem(ctx, feedback); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the decision advanced the run while checking: %v", err)
		}
		return nil
	}
	h, err := run(t.Context(), nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDaemon(t, h)
	if !checked {
		t.Fatal("the start checks never ran")
	}
	waitForItem(t, h.Attention, feedback)
	if codes := openCodes(t, h); slices.Contains(codes, daemoncompose.StartChecksRunningCode) {
		t.Errorf("open health codes after the checks = %v", codes)
	}
	if !startFinished(t.Context(), dbPath) {
		t.Error("a client waiting for the start still waits after its checks finished")
	}
}

func requireStartChecksRefusal(t *testing.T, command string, err error) {
	t.Helper()
	if !errors.Is(err, daemoncompose.ErrStartChecksRunning) || strings.Contains(err.Error(), "no daemon is running") {
		t.Errorf("%s while checking = %v, want the start-up checks refusal", command, err)
	}
}

func TestCrashLoopRetriesFailedRecoveryAfterResumeInSameProcess(t *testing.T) {
	t.Parallel()
	f := newStoredProdFixture(t)
	f.importRunSettings(t)
	f.set(t, "", "execution", `{"enabled":true}`)
	f.set(t, "project-widgets", "enabled", `{"enabled":true}`)
	process, stop := context.WithCancel(t.Context())
	defer stop()
	third := time.Now().UTC()
	cfg := config{
		Environment: environmentProd, DBPath: f.dbPath, ListenAddr: "127.0.0.1:0",
		ProdAuthority:   &daemoncompose.ProdAuthorityGate{LeaseRoot: f.leaseRoot},
		StoredExecution: storedExecution(f.root, f.appState, "127.0.0.1:0", nil),
		startedAt:       third,
	}
	failed := errors.New("failed during start checks")
	checks := 0
	cfg.seams.BeforeCompose = func(context.Context, *daemoncompose.Daemon) error {
		checks++
		return failed
	}
	for i := range 2 {
		previous := cfg
		previous.startedAt = third.Add(time.Duration(i-2) * time.Minute)
		if _, err := run(process, nil, previous); !errors.Is(err, failed) {
			t.Fatalf("previous start: %v", err)
		}
	}
	held, err := startServingAttempt(process, stop, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDaemon(t, held.daemon)
	if checks != 3 || held.daemon.CrashLoopResume == nil {
		t.Fatalf("third start did not try recovery and wait for resume, checks = %d", checks)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	defer client.CloseIdleConnections()
	ready := held.daemon.Readiness()
	grant := pairingTestRedeem(t, client, ready.APIURL, ready.PairingCode)
	items, err := held.daemon.Attention.ListAttentionItems(process)
	if err != nil {
		t.Fatal(err)
	}
	resumed := false
	for _, snapshot := range items {
		item := snapshot.Item
		if item.HealthDiagnostic == nil || item.HealthDiagnostic.Code != domain.CrashLoopCode {
			continue
		}
		if _, err := held.daemon.Attention.Submit(process, signet.ClientCommand{
			CommandID: "resume-launches", DeviceID: grant.Device.Device.ID, ExpectedEntityVersion: snapshot.EntityVersion,
			Payload: signet.DecisionPayload{ItemID: item.ID, Action: domain.ActionResumeUnattended, ItemVersion: item.ItemVersion},
		}); err != nil {
			t.Fatal(err)
		}
		resumed = true
	}
	if !resumed {
		t.Fatal("no crash-loop item")
	}
	err = serveRecovering(process, held, recheckBackoff{}, func() (servingAttempt, error) {
		_, err := run(process, nil, cfg)
		return servingAttempt{}, err
	})
	if !errors.Is(err, failed) || checks != 4 {
		t.Fatalf("start checks after resume = %d, %v", checks, err)
	}
}

func TestFailedStartChecksServeDriverlessInTheSameProcess(t *testing.T) {
	t.Parallel()
	f := newStoredProdFixture(t)
	f.importRunSettings(t)
	f.set(t, "", "execution", `{"enabled":true}`)
	f.set(t, "project-widgets", "enabled", `{"enabled":true}`)
	f.set(t, "", "host_tools", `{"container":"/nonexistent/freeside-test/container"}`)
	client := &http.Client{Timeout: 30 * time.Second}
	defer client.CloseIdleConnections()
	status := func() daemoncompose.ExecutionPauseStatus {
		t.Helper()
		stdout, _ := execution(t, f.dbPath, executionPauseStatus)
		var status daemoncompose.ExecutionPauseStatus
		if err := json.Unmarshal([]byte(stdout), &status); err != nil {
			t.Fatal(err)
		}
		return status
	}
	var checking signet.HealthResponse
	starts := 0
	h := f.startWith(t, daemoncompose.StartSeams{BeforeCompose: func(ctx context.Context, d *daemoncompose.Daemon) error {
		starts++
		checking = pairingTestHealth(t, client, d.Readiness().APIURL)
		if got := status(); !got.Checking || got.Executes {
			t.Errorf("status while checking = %+v, want checking and not executing", got)
		}
		for _, action := range []executionPauseAction{executionPauseRequest, executionPauseResume} {
			requireStartChecksRefusal(t, "execution "+string(action), runExecutionCommand(ctx,
				executionPauseCommandConfig{DBPath: f.dbPath, Action: action}, io.Discard, io.Discard))
		}
		return nil
	}})
	if starts != 1 {
		t.Fatalf("the start checks ran %d times, want once", starts)
	}
	if got := status(); got.Checking || got.Executes || got.Pause != nil {
		t.Errorf("status after the failed checks = %+v, want neither checking nor executing", got)
	}
	executionCard(t, h, "host_check_failed")
	if codes := openCodes(t, h); slices.Contains(codes, daemoncompose.StartChecksRunningCode) {
		t.Errorf("open health codes after the failed checks = %v", codes)
	}
	if after := pairingTestHealth(t, client, h.Readiness().APIURL); !after.StartedAt.Equal(checking.StartedAt) {
		t.Errorf("started_at moved from %s to %s within one process", checking.StartedAt, after.StartedAt)
	}
}

func TestJanitorMintHoldServesDriverlessAndExplainsTheRetry(t *testing.T) {
	t.Parallel()
	f := newStoredProdFixture(t)
	f.importRunSettings(t)
	f.set(t, "", "execution", `{"enabled":true}`)
	f.set(t, "project-widgets", "enabled", `{"enabled":true}`)
	heldUntil := time.Now().UTC().Truncate(time.Second).Add(69 * time.Minute)
	held := publish.JanitorMintHeldError{InstallationID: 701, HeldUntil: heldUntil}
	h := f.startWith(t, daemoncompose.StartSeams{BeforeCompose: func(context.Context, *daemoncompose.Daemon) error {
		return fmt.Errorf("start installation janitor: %w", &daemoncompose.JanitorMintHoldsError{
			Holds: []publish.JanitorMintHeldError{held}, Err: &held,
		})
	}})
	if !h.mintHoldRetryAt.Equal(heldUntil) {
		t.Fatalf("retry at %s, want %s", h.mintHoldRetryAt, heldUntil)
	}
	deadline := heldUntil.Format(time.RFC3339)
	if reason := executionCard(t, h, "composition_failed"); !strings.Contains(reason, "installation 701 is held until "+deadline) ||
		strings.Contains(reason, "execution resume") {
		t.Errorf("card %q, want the hold and no manual resume", reason)
	}
	holdReason := func() string {
		t.Helper()
		health := inspect[systemHealth](t, t.Context(), "health", "-db", f.dbPath)
		for _, item := range health.Items {
			if daemoncompose.IsExecutionConfigurationItem(item.ID) && item.HoldReason != nil {
				return *item.HoldReason
			}
		}
		t.Fatalf("health items = %+v, want the blocking execution card", health.Items)
		return ""
	}
	notice := "The installation janitor's last mint hold ends at " + deadline +
		", and this daemon retries the start on its own then."
	if got := holdReason(); !strings.HasSuffix(got, " "+notice) || strings.HasPrefix(got, notice) {
		t.Errorf("hold reason %q, want the gate refusal followed by %q", got, notice)
	}
	closeDaemon(t, h)

	f.set(t, "", "host_tools", `{"container":"/nonexistent/freeside-test/container"}`)
	retried := f.start(t)
	if !retried.mintHoldRetryAt.IsZero() {
		t.Errorf("a host check failure scheduled a retry at %s", retried.mintHoldRetryAt)
	}
	executionCard(t, retried, "host_check_failed")
	if got := holdReason(); strings.Contains(got, "mint hold") {
		t.Errorf("hold reason %q still names the mint hold", got)
	}
}

func TestAMissingContainerCLIStartsAgainOnceItReturns(t *testing.T) {
	t.Parallel()
	f := newStoredProdFixture(t)
	f.importRunSettings(t)
	f.set(t, "", "execution", `{"enabled":true}`)
	f.set(t, "project-widgets", "enabled", `{"enabled":true}`)
	tools := t.TempDir()
	first, moved := filepath.Join(tools, "container"), filepath.Join(tools, "moved", "container")
	f.set(t, "", "host_tools", fmt.Sprintf(`{"container":%q}`, first))
	starts := make(chan struct{}, 8)
	process, stopProcess := context.WithCancel(t.Context())
	defer stopProcess()
	cfg := config{
		Environment: environmentProd, DBPath: f.dbPath, ListenAddr: "127.0.0.1:0", startedAt: time.Now(),
		ProdAuthority:   &daemoncompose.ProdAuthorityGate{LeaseRoot: f.leaseRoot},
		StoredExecution: storedExecution(f.root, f.appState, "127.0.0.1:0", nil),
		seams: daemoncompose.StartSeams{BeforeCompose: func(context.Context, *daemoncompose.Daemon) error {
			starts <- struct{}{}
			return nil
		}},
		recoversStartFailures: true,
	}
	attempt, err := startServingAttempt(process, stopProcess, cfg)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() {
		served <- serveRecovering(process, attempt, recheckBackoff{next: 5 * time.Millisecond, limit: 20 * time.Millisecond},
			func() (servingAttempt, error) { return startServingAttempt(process, stopProcess, cfg) })
	}()
	awaitStart := func() {
		t.Helper()
		select {
		case <-starts:
		case <-time.After(30 * time.Second):
			t.Fatal("the daemon never started again")
		}
	}
	awaitStatus := func(want func(daemoncompose.ExecutionPauseStatus) bool) daemoncompose.ExecutionPauseStatus {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var stdout strings.Builder
			var got daemoncompose.ExecutionPauseStatus
			err := runExecutionCommand(t.Context(), executionPauseCommandConfig{DBPath: f.dbPath, Action: executionPauseStatus},
				&stdout, io.Discard)
			if err == nil {
				if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil {
					t.Fatal(err)
				}
				if want(got) {
					return got
				}
			}
			if time.Now().After(deadline) {
				select {
				case served := <-served:
					t.Fatalf("serve ended with %v while the test waited for a status", served)
				default:
				}
				t.Fatalf("execution status = %+v, %v; never reached the state the test waits for", got, err)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	awaitRecheck := func(path string, after time.Time) time.Time {
		t.Helper()
		got := awaitStatus(func(got daemoncompose.ExecutionPauseStatus) bool {
			return got.Recheck != nil && got.Recheck.Path == path && got.Recheck.LastAttempt != nil &&
				got.Recheck.LastAttempt.After(after)
		})
		if got.Executes || got.Recheck.Check != "host_tools.container" {
			t.Fatalf("status while %s is missing = %+v", path, got)
		}
		return *got.Recheck.LastAttempt
	}
	card := func() systemHealthItem {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		var out bytes.Buffer
		for err := errors.New("unread"); err != nil; {
			if time.Now().After(deadline) {
				t.Fatalf("inspect health: %v", err)
			}
			out.Reset()
			if err = runInspectCommand(t.Context(), []string{"health", "-db", f.dbPath}, &out, io.Discard); err != nil {
				time.Sleep(5 * time.Millisecond)
			}
		}
		var health systemHealth
		if err := json.Unmarshal(out.Bytes(), &health); err != nil {
			t.Fatal(err)
		}
		var cards []systemHealthItem
		for _, item := range health.Items {
			if daemoncompose.IsExecutionConfigurationItem(item.ID) {
				cards = append(cards, item)
			}
		}
		if len(cards) != 1 || cards[0].HoldReason == nil || cards[0].HealthDiagnostic == nil ||
			cards[0].HealthDiagnostic.Code != "host_check_failed" {
			t.Fatalf("execution cards = %+v, want one holding host_check_failed", cards)
		}
		return cards[0]
	}

	awaitStart()
	checked := awaitRecheck(first, time.Time{})
	missing := card()
	if !strings.HasSuffix(*missing.HoldReason, " The host_tools.container start check found no container CLI at "+
		first+". This daemon checks the path again on its own and restarts with execution once an executable "+
		"container CLI there answers; freesided execution status shows its last check.") {
		t.Errorf("hold reason %q, want the missing path and the automatic recheck", *missing.HoldReason)
	}
	awaitRecheck(first, awaitRecheck(first, checked))
	if len(starts) != 0 || card().ID != missing.ID {
		t.Fatal("a failed recheck started the daemon again or replaced its card")
	}

	f.set(t, "", "host_tools", fmt.Sprintf(`{"container":%q}`, moved))
	awaitStart()
	awaitRecheck(moved, time.Time{})
	if got := card(); got.ID == missing.ID || !strings.Contains(*got.HoldReason, moved) {
		t.Errorf("card after the path changed = %+v, want a new card naming %s", got, moved)
	}

	if err := os.Mkdir(filepath.Dir(moved), 0o700); err != nil {
		t.Fatal(err)
	}
	execfixture.Write(t, moved, []byte("#!/bin/sh\nexit 1\n"), 0o700)
	awaitRecheck(moved, awaitRecheck(moved, time.Time{}))
	if len(starts) != 0 {
		t.Fatal("a container CLI whose system doesn't answer started the daemon again")
	}
	execfixture.Write(t, moved+".next", []byte("#!/bin/sh\necho 'image not found' >&2\nexit 1\n"), 0o700)
	if err := os.Rename(moved+".next", moved); err != nil {
		t.Fatal(err)
	}
	awaitStart()
	awaitStatus(func(got daemoncompose.ExecutionPauseStatus) bool { return !got.Checking && got.Recheck == nil })
	if reason := *card().HoldReason; strings.Contains(reason, "container CLI") {
		t.Errorf("hold reason %q, want the next start check's failure alone", reason)
	}
	time.Sleep(100 * time.Millisecond)
	if len(starts) != 0 {
		t.Fatal("another start check failure started the daemon again")
	}
	stopProcess()
	if err := <-served; err != nil {
		t.Fatalf("serve = %v", err)
	}
}

type betweenPassesHandler struct {
	slog.Handler
	onDriverlessRetry func()
}

func (h betweenPassesHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "starting again without execution" {
		h.onDriverlessRetry()
	}
	return h.Handler.Handle(ctx, record)
}

func TestAHeldDatabaseLockDoesNotRepeatTheStartChecks(t *testing.T) {
	t.Parallel()
	f := newStoredProdFixture(t)
	f.importRunSettings(t)
	f.set(t, "", "execution", `{"enabled":true}`)
	f.set(t, "project-widgets", "enabled", `{"enabled":true}`)
	f.set(t, "", "host_tools", `{"container":"/nonexistent/freeside-test/container"}`)
	process, stopProcess := context.WithCancel(t.Context())
	defer stopProcess()
	holds, starts := 0, 0
	holdLockBriefly := func() {
		if holds > 0 {
			return
		}
		lock, err := daemonlock.Acquire(f.dbPath)
		if err != nil {
			t.Errorf("take the database lock between the passes: %v", err)
			return
		}
		holds++
		time.AfterFunc(50*time.Millisecond, func() { _ = lock.Close() })
	}
	cfg := config{
		Environment: environmentProd, DBPath: f.dbPath, ListenAddr: "127.0.0.1:0", startedAt: time.Now(),
		Logger: slog.New(betweenPassesHandler{
			Handler: slog.NewTextHandler(io.Discard, nil), onDriverlessRetry: holdLockBriefly,
		}),
		ProdAuthority:   &daemoncompose.ProdAuthorityGate{LeaseRoot: f.leaseRoot},
		StoredExecution: storedExecution(f.root, f.appState, "127.0.0.1:0", nil),
		seams: daemoncompose.StartSeams{BeforeCompose: func(context.Context, *daemoncompose.Daemon) error {
			starts++
			return nil
		}},
		recoversStartFailures: true,
	}
	attempt, err := restartAttempt(process, func() (servingAttempt, error) {
		return startServingAttempt(process, stopProcess, cfg)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeDaemon(t, attempt.daemon)
	if holds != 1 {
		t.Fatalf("the database lock was held between the passes %d times, want once", holds)
	}
	if starts != 1 {
		t.Errorf("the start checks ran %d times, want once", starts)
	}
	if attempt.containerCLIBack == nil {
		t.Error("the daemon doesn't recheck the missing container CLI")
	}
	executionCard(t, attempt.daemon, "host_check_failed")
}
