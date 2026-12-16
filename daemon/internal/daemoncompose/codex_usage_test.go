package daemoncompose

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/usagecollect"
)

const codexPool = domain.UsagePoolID("pool-codex")

func seedCodexUsage(t *testing.T, st *store.Store, account, claims string) *ClaudeDriverConfig {
	t.Helper()
	private, err := os.MkdirTemp(t.TempDir(), "inputs-")
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(private)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	payload := base64.RawURLEncoding.EncodeToString([]byte(claims))
	body := []byte(fmt.Sprintf(`{"tokens":{"id_token":"e30.e30.fake","access_token":"e30.%s.fake","refresh_token":"synthetic-renewal","account_id":%q,"login_owner_id":"private-owner"}}`, payload, account))
	path := filepath.Join(root, "auth.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	seedUsageStore(t, st, "auth-codex", "enroll-codex", codexPool, domain.HarnessClientCodexCLI,
		domain.AuthMethodOAuth, now.Add(-time.Hour), path, domain.Digest(contentaddr.Sum(body)))
	cfg := &ClaudeDriverConfig{ReviewInputRoot: root}
	cfg.Cordon.CodexCLI = filepath.Join(t.TempDir(), "codex")
	cfg.Cordon.CodexCLISHA256 = strings.Repeat("a", 64)
	return cfg
}

func TestCodexUsageWithoutAnExecutionDriver(t *testing.T) {
	t.Parallel()
	sections := map[domain.InstanceSettingsSection]string{
		domain.InstanceSectionReview: storedInstance()[domain.InstanceSectionReview],
		domain.InstanceSectionCordon: fmt.Sprintf(`{"agent_cli":"/agent","agent_cli_sha256":"%[1]s","projects":"/projects","codex_cli":"/codex","codex_cli_sha256":"%[1]s"}`, strings.Repeat("a", 64)),
	}
	st := storetest.Open(t, openStoredStartDB(t, sections, nil), store.Options{})
	collectors, _, err := usageCollectorsFor(st, StartOptions{StoredExecution: &StoredExecution{}})
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := collectors[domain.HarnessClientCodexCLI].(*credential.CodexUsageCollector)
	if !ok || reader.InputRoot != "/review" || (reader.Read != nil) != (runtime.GOOS == "darwin") {
		t.Fatal("lost configured usage reader without an enabled project")
	}
}

func TestIdleCodexUsage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db := filepath.Join(t.TempDir(), "freeside.db")
		st := storetest.Open(t, db, store.Options{})
		now := time.Now().UTC()
		cfg := seedCodexUsage(t, st, "acct-auth-codex", fmt.Sprintf(`{"exp":%d}`, now.Add(time.Hour).Unix()))
		reset := now.Add(3 * time.Hour)
		var request runnerio.UsageCollectionRequest
		response := fmt.Sprintf(`{"ordinaryUsageAllowed":true,"rateLimits":{"limitId":"codex","planType":"pro","primary":{"usedPercent":42,"windowDurationMins":300,"resetsAt":%d}},"rateLimitResetCredits":{"availableCount":2,"credits":[{"id":"private"}]}}`, reset.Unix())
		var failure error
		start := func() (*usagecollect.Coordinator, func()) {
			collectors, _, err := usageCollectorsFor(st, StartOptions{Claude: cfg})
			if err != nil {
				t.Fatal(err)
			}
			reader, ok := collectors[domain.HarnessClientCodexCLI].(*credential.CodexUsageCollector)
			if !ok || reader.InputRoot != cfg.ReviewInputRoot || (reader.Read != nil) != (runtime.GOOS == "darwin") {
				t.Fatal("expected a host reader independent of the reviewer")
			}
			reader.Read = func(ctx context.Context, snapshot runnerio.CodexAccessSnapshot, req runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
				request = req
				if bytes.Contains(snapshot.Reveal(), []byte("synthetic-renewal")) || bytes.Contains(snapshot.Reveal(), []byte("private-owner")) ||
					!bytes.Contains(snapshot.Reveal(), []byte(`"refresh_token":""`)) || !snapshot.Expires().Equal(now.Add(time.Hour)) {
					t.Error("unsafe snapshot")
				}
				err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					_, err := tx.AcquireAuthStoreMutationLease(ctx, req.Enrollment.AuthIdentityID, "test-mutation", time.Now().UTC(), time.Now().UTC().Add(time.Minute))
					return err
				})
				if !errors.Is(err, store.ErrLeaseHeld) {
					t.Errorf("mutation during read: %v", err)
				}
				if failure != nil {
					var throttle *runnerio.UsageThrottleError
					if errors.As(failure, &throttle) {
						time.Sleep(credential.DefaultCredentialReadHold + time.Second)
					}
					return runnerio.UsageCollection{}, failure
				}
				return codex.UsageResult([]byte(response), req, time.Now())
			}
			usage := usagecollect.New(st, collectors, usagecollect.Config{})
			ctx, cancel := context.WithCancel(t.Context())
			usage.Start(ctx)
			return usage, func() { cancel(); usage.Wait() }
		}
		usage, stop := start()
		ctx := t.Context()
		report, err := usage.Refresh(ctx, codexPool)
		if err != nil || report.Outcome != usagecollect.OutcomeCollected || len(report.Observation.Windows) != 1 {
			t.Fatalf("idle refresh = %+v, %v", report, err)
		}
		first := readPoolRecord(t, st, codexPool)
		w := first.Windows[0]
		if w.UsedPercent == nil || *w.UsedPercent != 42 || w.Length == nil || *w.Length != 5*time.Hour ||
			!w.ObservedAt.Equal(now) || !w.ResetsAt.Equal(reset) || w.EnrollmentID != "enroll-codex" || w.Generation != 1 ||
			first.Plan == nil || *first.Plan != "pro" || first.LastAttempt.Detail != "Available Codex reset credits: 2" {
			t.Fatal("missing provider facts")
		}
		checkSync := func(record domain.PoolUsageObservation) {
			t.Helper()
			sync, err := signet.NewService(st).Bootstrap(ctx)
			if err != nil || len(sync.UsagePools) != 1 {
				t.Fatalf("sync: %v pools=%d", err, len(sync.UsagePools))
			}
			pool := sync.UsagePools[0].Pool
			if !reflect.DeepEqual(pool.LastAttempt, record.LastAttempt) || !reflect.DeepEqual(pool.Plan, record.Plan) || len(pool.Windows) != len(record.Windows) {
				t.Fatal("usage detail lost in sync")
			}
			for i, w := range record.Windows {
				wire := pool.Windows[i]
				if wire.Window != w.Window || !wire.ObservedAt.Equal(w.ObservedAt) || *wire.UsedPercent != *w.UsedPercent ||
					!wire.ResetsAt.Equal(*w.ResetsAt) || *wire.LengthSeconds != int64(*w.Length/time.Second) {
					t.Fatal("window changed in sync")
				}
			}
		}
		checkSync(first)
		time.Sleep(time.Minute)
		response = fmt.Sprintf(`{"ordinaryUsageAllowed":true,"rateLimits":{"limitId":"codex","planType":"pro","primary":{"usedPercent":48,"windowDurationMins":300,"resetsAt":%[1]d},"secondary":{"usedPercent":5,"windowDurationMins":10080,"resetsAt":%[2]d}},"rateLimitsByLimitId":{"codex":{"limitId":"codex"},"spark-limit":{"normalModelSlug":"spark","primary":{"usedPercent":12,"windowDurationMins":300,"resetsAt":%[1]d}}}}`, reset.Unix(), now.Add(7*24*time.Hour).Unix())
		if err := usage.CollectAll(ctx); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		second := readPoolRecord(t, st, codexPool)
		if len(second.Windows) != 3 || *second.Windows[0].UsedPercent != 48 || len(second.WindowsForModel("spark-limit")) != 3 || len(second.WindowsForModel("spark")) != 2 || len(second.WindowsForModel("other")) != 2 {
			t.Fatal("scheduled reading lost or double counted a bucket")
		}
		time.Sleep(time.Minute)
		event := fmt.Sprintf(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"codex","primary":{"usedPercent":55,"windowDurationMins":300,"resetsAt":%d},"secondary":null,"planType":null}}}`, reset.Unix())
		updates, err := codex.UsageUpdate([]byte(event), request, time.Now())
		if err != nil || len(updates) != 1 {
			t.Fatal("invalid partial", err)
		}
		if ok, err := usage.ApplyPartial(ctx, codexPool, updates[0]); err != nil || !ok {
			t.Fatal("apply partial", err)
		}
		partial := readPoolRecord(t, st, codexPool)
		if partial.Plan == nil || *partial.Plan != "pro" || *partial.Windows[0].UsedPercent != 55 || !reflect.DeepEqual(partial.Windows[1:], second.Windows[1:]) || !reflect.DeepEqual(second.ModelWindows, partial.ModelWindows) {
			t.Fatal("partial replaced sibling facts")
		}
		stop()
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		st = storetest.Open(t, db, store.Options{})
		if !reflect.DeepEqual(readPoolRecord(t, st, codexPool), partial) {
			t.Fatal("restart lost readings")
		}
		usage, stop = start()
		defer stop()
		time.Sleep(time.Minute)
		response = fmt.Sprintf(`{"ordinaryUsageAllowed":true,"rateLimits":{"primary":{"usedPercent":60,"windowDurationMins":300,"resetsAt":%d}}}`, reset.Unix())
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			return tx.PutDevice(ctx, domain.Device{ID: "usage-operator", DisplayName: "Test Mac", Status: domain.DeviceActive, PairedAt: now, Scope: domain.DeviceScopeOperator})
		}); err != nil {
			t.Fatal(err)
		}
		service := signet.NewService(st, signet.WithUsageOperator(usageOperator{coordinator: usage, checks: &startChecks{}}))
		if _, err := service.Submit(ctx, signet.ClientCommand{CommandID: "usage-refresh", DeviceID: "usage-operator", Kind: domain.CommandKindRefreshUsage, RefreshUsage: signet.RefreshUsagePayload{Pool: codexPool}}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		last := readPoolRecord(t, st, codexPool)
		if len(last.Windows) != 1 || *last.Windows[0].UsedPercent != 60 || len(last.ModelWindows) != 0 {
			t.Fatal("manual refresh did not replace the full set")
		}
		time.Sleep(time.Minute)
		response = "private invalid payload"
		for _, fail := range []error{nil, errors.New("the Codex usage request timed out"), errors.New("the Codex provider refused the usage request"), &runnerio.UsageThrottleError{Detail: "retry later", RetryAfter: time.Hour}} {
			failure = fail
			report, err = usage.Refresh(ctx, codexPool)
			if err != nil || report.Outcome != usagecollect.OutcomeFailed || !reflect.DeepEqual(report.Observation.Windows, last.Windows) ||
				strings.Contains(report.Observation.LastAttempt.Detail, "private") {
				t.Fatal("failure lost prior observation", err)
			}
			checkSync(*report.Observation)
			backoff, err := usage.Refresh(ctx, codexPool)
			if err != nil || backoff.Outcome != usagecollect.OutcomeBackingOff || backoff.BackoffUntil == nil {
				t.Fatal("no backoff")
			}
			var throttle *runnerio.UsageThrottleError
			if errors.As(fail, &throttle) && (time.Until(*backoff.BackoffUntil) < throttle.RetryAfter ||
				!strings.Contains(report.Observation.LastAttempt.Detail, "throttled") || !strings.Contains(report.Observation.LastAttempt.Detail, "enrollment")) {
				t.Fatal("lost the provider delay or expired hold after throttling")
			}
			time.Sleep(time.Until(*backoff.BackoffUntil))
		}
	})
}

func TestCodexUsageRefusesUnverifiedStore(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"account", "identity", "missing", "link", "digest", "root", "shared root", "linked root", "lease", "generation", "unknown lifetime", "expired", "ambiguous lifetime"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "db"), store.Options{})
			account := "acct-auth-codex"
			claims := fmt.Sprintf(`{"exp":%d}`, time.Now().Add(time.Hour).Unix())
			switch kind {
			case "account":
				account = "other-account"
			case "unknown lifetime":
				claims = "{}"
			case "expired":
				claims = `{"exp":1}`
			case "ambiguous lifetime":
				claims = `{"exp":1,"exp":4102444800}`
			}
			cfg := seedCodexUsage(t, st, account, claims)
			reader := codexUsageCollector(st, cfg)
			reader.Read = func(context.Context, runnerio.CodexAccessSnapshot, runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
				t.Fatal("released unverified credential")
				return runnerio.UsageCollection{}, nil
			}
			req := runnerio.UsageCollectionRequest{Generation: 1}
			if err := st.Read(ctx, func(tx *store.ReadTx) error {
				var err error
				req.Enrollment, err = tx.GetClientEnrollment(ctx, "enroll-codex")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(cfg.ReviewInputRoot, "auth.json")
			var err error
			switch kind {
			case "identity":
				req.Enrollment.AuthIdentityID = "other"
			case "missing", "link":
				if err := os.Rename(path, path+".moved"); err != nil {
					t.Fatal(err)
				}
				if kind == "link" {
					err = os.Symlink(path+".moved", path)
				}
			case "digest":
				root, openErr := os.OpenRoot(cfg.ReviewInputRoot)
				if openErr != nil {
					t.Fatal(openErr)
				}
				defer func() { _ = root.Close() }()
				body, readErr := root.ReadFile("auth.json")
				if readErr != nil {
					t.Fatal(readErr)
				}
				err = root.WriteFile("auth.json", append(body, ' '), 0o600)
			case "root":
				reader.InputRoot = t.TempDir()
			case "shared root":
				parent, openErr := os.OpenRoot(filepath.Dir(reader.InputRoot))
				if openErr != nil {
					t.Fatal(openErr)
				}
				defer func() { _ = parent.Close() }()
				err = parent.Chmod(filepath.Base(reader.InputRoot), 0o750)
			case "linked root":
				reader.InputRoot = filepath.Join(t.TempDir(), "alias")
				err = os.Symlink(cfg.ReviewInputRoot, reader.InputRoot)
			case "generation":
				req.Generation++
			case "lease":
				now := time.Now().UTC()
				err = st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					_, err := tx.AcquireAuthStoreMutationLease(ctx, req.Enrollment.AuthIdentityID, "renewal", now, now.Add(time.Minute))
					return err
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reader.CollectUsage(ctx, req); err == nil || strings.Contains(err.Error(), "acct-") || strings.Contains(err.Error(), "synthetic") || strings.Contains(err.Error(), path) {
				t.Fatal("missing or unsafe credential failure")
			} else if kind == "digest" && !strings.Contains(err.Error(), "rotation") {
				t.Fatal("missing guidance for a rotated credential")
			}
			if kind != "lease" {
				now := time.Now().UTC()
				if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
					_, err := tx.AcquireAuthStoreMutationLease(ctx, "auth-codex", "after", now, now.Add(time.Minute))
					return err
				}); err != nil {
					t.Fatal("hold leaked", err)
				}
			}
		})
	}
}
