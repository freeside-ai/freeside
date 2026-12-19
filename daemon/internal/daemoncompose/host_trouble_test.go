package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func troubleStore(t *testing.T) *countingStore {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{domain.ModeAttendedDev: {}},
	})
	account := "agent"
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.AddExecutionHost(t.Context(), domain.ExecutionHost{
			ID: namedTestHost, Name: "studio",
			RunAccount: domain.HostRunAccount{Name: &account},
			Reach:      &domain.HostReach{Address: "studio.lan", HostKey: testHostKey},
			Conditions: []domain.HostObservedCondition{},
		})
	}); err != nil {
		t.Fatal(err)
	}
	return &countingStore{Store: st}
}

func holdLaunch(t *testing.T, st *store.Store, name string) domain.InvocationID {
	t.Helper()
	runID, stageID := domain.RunID("run-"+name), domain.StageID("stage-"+name)
	invocation, identity := domain.InvocationID("inv-"+name), domain.AuthIdentityID("auth-"+name)
	seedCaptureRun(t, st, runID)
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		run, err := tx.GetRun(t.Context(), runID)
		if err != nil {
			return err
		}
		attempt := domain.AttemptID("attempt-" + name)
		run.Stages = []domain.Stage{{
			ID: stageID, RunID: runID, Name: "implementation",
			Attempts: []domain.Attempt{{ID: attempt, StageID: stageID, Number: 1, InvocationID: invocation}},
		}}
		if err := tx.PutRun(t.Context(), run); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(t.Context(), domain.AuthIdentity{
			ID: identity, Provider: "claude", AuthStoreMutationLease: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
		}, activeResourceTestTime); err != nil {
			return err
		}
		if _, _, err := tx.EnqueueOutbox(t.Context(), string(invocation),
			string(domain.AgentInvocationRequestedKind), []byte("{}")); err != nil {
			return err
		}
		admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
			InvocationID: invocation, RunID: runID, StageID: stageID, AttemptID: attempt,
			Backend:      string(domain.BackendCordonedHostProcess),
			Capabilities: domain.CordonedCapabilities(), OperatingMode: domain.ModeAttendedDev,
			CredentialMode: domain.CredentialSubscriptionContained, EgressProfile: domain.EgressHostOpen,
			SpecDigest: run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: "sha256:input",
			ImageRef: new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32))),
			Base: domain.BaseRevision{
				Repo: "owner/repo", RepositoryID: 424242, BaseRef: "main", BaseSHA: "deadbeef",
			},
			Workspace: "ws-" + name, AuthIdentityID: &identity, ExecutionHostID: namedTestHost,
			AdmittedAt: activeResourceTestTime,
		})
		if err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(t.Context(), admission)
	}); err != nil {
		t.Fatal(err)
	}
	return invocation
}

func cancelLaunch(t *testing.T, st *store.Store, invocation domain.InvocationID) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		admission, err := tx.GetExecutionAdmissionRecord(t.Context(), invocation)
		if err != nil {
			return err
		}
		return tx.RecordExecutionOutcome(t.Context(), domain.ExecutionOutcome{
			InvocationID: invocation, AdmissionID: admission.ID, Status: domain.ExecutionOutcomeCanceled,
			Summary: "canceled", RecordedAt: activeResourceTestTime.Add(time.Hour),
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func setHostCondition(
	t *testing.T, st *store.Store, host domain.ExecutionHostID, condition domain.ExecutionHostCondition, in bool,
) {
	t.Helper()
	if _, err := applyHostConditions(t.Context(), st, host, activeResourceTestTime,
		[]hostConditionWant{{condition, in}}); err != nil {
		t.Fatal(err)
	}
}

func troubleItems(t *testing.T, st *store.Store) map[string]domain.AttentionItem {
	t.Helper()
	items := map[string]domain.AttentionItem{}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		open, err := tx.ListOpenAttentionItems(t.Context(), domain.AttentionSystemHealth)
		for _, item := range open {
			key, ok := hostTroubleItemKey(item.ID)
			if !ok {
				t.Errorf("open item %s is no trouble notice", item.ID)
			}
			if twin, held := items[key]; held {
				t.Errorf("%s and %s are both open", twin.ID, item.ID)
			}
			items[key] = item
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return items
}

func troubleKey(condition domain.ExecutionHostCondition, host domain.ExecutionHostID) string {
	return hostTroubleItemPrefix + string(condition) + "-" + string(host)
}

func testTrouble(st hostConditionStore) *hostTrouble {
	h := newHostTrouble(st, slog.New(slog.DiscardHandler))
	h.now = func() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }
	return h
}

func (h *hostTrouble) converges(t *testing.T, st *countingStore, writes int32) {
	t.Helper()
	before := st.writes.Load()
	if err := h.converge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := st.writes.Load() - before; got != writes {
		t.Fatalf("the pass opened %d writes, want %d", got, writes)
	}
}

func TestHostTroubleLifecycle(t *testing.T) {
	t.Parallel()
	st := troubleStore(t)
	h := testTrouble(st)
	h.converges(t, st, 0)

	for _, condition := range hostTroubleConditions {
		setHostCondition(t, st.Store, namedTestHost, condition, true)
	}
	setHostCondition(t, st.Store, domain.DaemonHostID, domain.ExecutionHostProofNotCurrent, true)
	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostNoSimulator, true)
	h.converges(t, st, 1)
	items := troubleItems(t, st.Store)
	want := []string{troubleKey(domain.ExecutionHostProofNotCurrent, domain.DaemonHostID)}
	for _, condition := range hostTroubleConditions {
		want = append(want, troubleKey(condition, namedTestHost))
	}
	if len(items) != len(want) {
		t.Fatalf("open notices = %v, want %v", items, want)
	}
	for _, key := range want {
		item, ok := items[key]
		if !ok {
			t.Fatalf("no open notice %s", key)
		}
		if item.Posture == nil || *item.Posture != domain.HealthPostureAdvisory ||
			item.Subject.Type != domain.SubjectSystem || item.HealthDiagnostic.Impairs != domain.ImpairedCapabilityNone ||
			!slices.Equal(item.RequestedDecision, []domain.Action{domain.ActionAcknowledge}) {
			t.Errorf("notice %s = %+v, want an advisory acknowledge-only one of the system", key, item)
		}
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		return tx.RequireUnattendedOperationOpen(t.Context())
	}); err != nil {
		t.Errorf("the notices stop unattended admission: %v", err)
	}
	local := items[troubleKey(domain.ExecutionHostProofNotCurrent, domain.DaemonHostID)]
	remote := items[troubleKey(domain.ExecutionHostProofNotCurrent, namedTestHost)]
	if !strings.Contains(local.Reason, "refresh-cordon") || strings.Contains(remote.Reason, "refresh-cordon") {
		t.Fatal("only the local host should recommend refreshing daemon pins")
	}
	unreachable := items[troubleKey(domain.ExecutionHostUnreachable, namedTestHost)]
	if unreachable.HealthDiagnostic.Code != "execution_host_unreachable" ||
		!strings.Contains(unreachable.Reason, "studio") || !strings.Contains(unreachable.Reason, string(namedTestHost)) {
		t.Errorf("unreachable notice = %+v, want one that names the host", unreachable)
	}
	for _, condition := range hostTroubleConditions {
		reason := items[troubleKey(condition, namedTestHost)].Reason
		cordoned := condition == domain.ExecutionHostProofNotCurrent
		if strings.Contains(reason, "takes no new cordoned launches") != cordoned ||
			strings.Contains(reason, "takes no new launches") == cordoned {
			t.Errorf("the %s notice says it closes the wrong launches: %s", condition, reason)
		}
	}

	if err := st.Store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutDevice(t.Context(), domain.Device{
			ID: "device-1", DisplayName: "Phone", Status: domain.DeviceActive, PairedAt: activeResourceTestTime,
			Scope: domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := signet.NewService(st.Store).Submit(t.Context(), signet.ClientCommand{
		CommandID: "ack", DeviceID: "device-1", ExpectedEntityVersion: 1,
		Payload: signet.DecisionPayload{
			ItemID: unreachable.ID, Action: domain.ActionAcknowledge, ItemVersion: unreachable.ItemVersion,
		},
	}); err != nil {
		t.Fatal(err)
	}
	h.converges(t, st, 0)
	if got := troubleItems(t, st.Store); len(got) != len(want) ||
		got[troubleKey(domain.ExecutionHostUnreachable, namedTestHost)].ID != unreachable.ID {
		t.Fatalf("after an acknowledgment the open notices are %v", got)
	}

	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostUnreachable, false)
	h.converges(t, st, 1)
	if _, open := troubleItems(t, st.Store)[troubleKey(domain.ExecutionHostUnreachable, namedTestHost)]; open {
		t.Fatal("the unreachable notice outlived the condition")
	}
	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostUnreachable, true)
	h.converges(t, st, 1)
	if again := troubleItems(t, st.Store)[troubleKey(domain.ExecutionHostUnreachable, namedTestHost)]; again.ID == unreachable.ID || again.ID == "" {
		t.Fatalf("the second time unreachable opened %q, want a notice of its own", again.ID)
	}
	if err := st.Store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RemoveExecutionHost(t.Context(), namedTestHost, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	h.converges(t, st, 1)
	if items := troubleItems(t, st.Store); len(items) != 1 {
		t.Fatalf("after the host was removed the open notices are %v, want the daemon's host's", items)
	}
}

func TestHostTroubleNamesTheHeldLaunches(t *testing.T) {
	t.Parallel()
	st := troubleStore(t)
	h := testTrouble(st)
	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostUnreachable, true)
	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostNoDesktopSession, true)
	h.converges(t, st, 1)
	key := troubleKey(domain.ExecutionHostUnreachable, namedTestHost)
	first := troubleItems(t, st.Store)[key]

	join := func(name string) domain.InvocationID {
		for _, condition := range []domain.ExecutionHostCondition{
			domain.ExecutionHostUnreachable, domain.ExecutionHostNoDesktopSession,
		} {
			setHostCondition(t, st.Store, namedTestHost, condition, false)
			defer setHostCondition(t, st.Store, namedTestHost, condition, true)
		}
		return holdLaunch(t, st.Store, name)
	}
	a := join("a")
	h.converges(t, st, 1)
	b := join("b")
	h.converges(t, st, 1)
	h.converges(t, st, 0)
	items := troubleItems(t, st.Store)
	both := items[key]
	if both.ID != first.ID || both.ItemVersion != first.ItemVersion+2 ||
		!strings.Contains(both.Reason, string(a)) || !strings.Contains(both.Reason, string(b)) {
		t.Fatalf("notice = %+v, want %s rewritten twice and naming %s and %s", both, first.ID, a, b)
	}
	if other := items[troubleKey(domain.ExecutionHostNoDesktopSession, namedTestHost)]; strings.Contains(other.Reason, string(a)) {
		t.Fatalf("the desktop notice names a launch: %s", other.Reason)
	}

	cancelLaunch(t, st.Store, a)
	h.converges(t, st, 1)
	if left := troubleItems(t, st.Store)[key]; left.ID != first.ID || strings.Contains(left.Reason, string(a)) ||
		!strings.Contains(left.Reason, string(b)) {
		t.Fatalf("notice = %+v, want it to name only %s", left, b)
	}
}

func TestHostTroubleOffersTheDeclaration(t *testing.T) {
	t.Parallel()
	st := troubleStore(t)
	h := testTrouble(st)
	a, b := holdLaunch(t, st.Store, "a"), holdLaunch(t, st.Store, "b")
	key := troubleKey(domain.ExecutionHostUnreachable, namedTestHost)
	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostProofNotCurrent, true)
	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostUnreachable, true)
	h.converges(t, st, 1)
	shows := func(launches ...domain.InvocationID) domain.AttentionItem {
		t.Helper()
		items := troubleItems(t, st.Store)
		item := items[key]
		var bound []domain.InvocationID
		if item.HostLossBinding != nil {
			for _, launch := range item.HostLossBinding.Launches {
				bound = append(bound, launch.InvocationID)
			}
		}
		if !slices.Equal(bound, launches) || item.Offers(domain.ActionDeclareHostLost) != (len(launches) > 0) ||
			!item.Offers(domain.ActionAcknowledge) {
			t.Fatalf("notice = %+v, want it to offer the declaration over %v", item, launches)
		}
		other := items[troubleKey(domain.ExecutionHostProofNotCurrent, namedTestHost)]
		if other.HostLossBinding != nil || other.Offers(domain.ActionDeclareHostLost) {
			t.Fatalf("the proof notice offers the declaration: %+v", other)
		}
		return item
	}
	first := shows(a, b)
	cancelLaunch(t, st.Store, a)
	h.converges(t, st, 1)
	left := shows(b)
	if left.ID != first.ID {
		t.Fatalf("the declaration moved to notice %s, want %s rewritten", left.ID, first.ID)
	}

	if err := st.Store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutDevice(t.Context(), domain.Device{
			ID: "device-1", DisplayName: "Phone", Status: domain.DeviceActive, PairedAt: activeResourceTestTime,
			Scope: domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := signet.NewService(st.Store).Submit(t.Context(), signet.ClientCommand{
		CommandID: "declare", DeviceID: "device-1", ExpectedEntityVersion: int64(left.ItemVersion),
		Payload: signet.DecisionPayload{
			ItemID: left.ID, Action: domain.ActionDeclareHostLost, ItemVersion: left.ItemVersion,
		},
	}); err != nil {
		t.Fatal(err)
	}
	h.converges(t, st, 1)
	if lost := shows(); lost.ID == left.ID || !strings.Contains(lost.Reason, "declared lost") {
		t.Fatalf("notice = %+v, want a new one that says the host was declared lost", lost)
	}
	cancelLaunch(t, st.Store, b)
	h.converges(t, st, 0)
}

func TestHostTroubleNamesBothBuilds(t *testing.T) {
	t.Parallel()
	st := troubleStore(t)
	a, b := holdLaunch(t, st.Store, "a"), holdLaunch(t, st.Store, "b")
	var (
		launcher string
		heard    bool
	)
	compose := func() *hostTrouble {
		h := testTrouble(st)
		h.daemonLauncherBuild = "daemon-build"
		h.launcherBuild = func(id domain.ExecutionHostID) (string, bool) {
			if id != namedTestHost {
				t.Errorf("read the build of %s", id)
			}
			return launcher, heard
		}
		return h
	}
	key := troubleKey(domain.ExecutionHostOtherBuild, namedTestHost)
	var first domain.AttentionItem
	shows := func(step string, texts []string, launches ...domain.InvocationID) domain.AttentionItem {
		t.Helper()
		items := troubleItems(t, st.Store)
		item := items[key]
		if len(items) != 1 || item.HealthDiagnostic.Code != "execution_host_other_build" {
			t.Fatalf("%s: open notices = %v, want the other-build one alone", step, items)
		}
		for _, text := range append(texts, "studio", string(namedTestHost), `"daemon-build"`) {
			if !strings.Contains(item.Reason, text) {
				t.Errorf("%s: notice = %s, want it to say %s", step, item.Reason, text)
			}
		}
		var bound []domain.InvocationID
		if item.HostLossBinding != nil {
			for _, launch := range item.HostLossBinding.Launches {
				bound = append(bound, launch.InvocationID)
				if !strings.Contains(item.Reason, string(launch.InvocationID)) {
					t.Errorf("%s: notice = %s, want it to name %s", step, item.Reason, launch.InvocationID)
				}
			}
		}
		if !slices.Equal(bound, launches) || item.Offers(domain.ActionDeclareHostLost) != (len(launches) > 0) {
			t.Fatalf("%s: notice = %+v, want it to offer the declaration over %v", step, item, launches)
		}
		if first.ID == "" {
			first = item
		}
		if item.ID != first.ID {
			t.Fatalf("%s: notice %s opened, want %s rewritten", step, item.ID, first.ID)
		}
		return item
	}
	unknown := "hasn't said which"

	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostOtherBuild, true)
	h := compose()
	h.converges(t, st, 1)
	shows("no build heard", []string{unknown}, a, b)
	launcher, heard = "a\nbuild", true
	h.converges(t, st, 1)
	shows("the build heard", []string{`"a\nbuild"`, "until the launcher builds match"}, a, b)
	h.converges(t, st, 0)

	launcher, heard = "", false
	h = compose()
	h.converges(t, st, 0)
	shows("after a restart", []string{`"a\nbuild"`}, a, b)
	cancelLaunch(t, st.Store, a)
	h.converges(t, st, 1)
	shows("a launch left, no build heard", []string{unknown}, b)
	launcher, heard = "next", true
	h.converges(t, st, 1)
	shows("the next build heard", []string{`"next"`}, b)
	launcher = ""
	h.converges(t, st, 1)
	shows("an older launcher heard", []string{unknown}, b)
	cancelLaunch(t, st.Store, b)
	h.converges(t, st, 1)
	shows("drained", []string{"The fleet updates the host to the daemon's launcher build once no launch is alive there."})

	setHostCondition(t, st.Store, namedTestHost, domain.ExecutionHostOtherBuild, false)
	h.converges(t, st, 1)
	if items := troubleItems(t, st.Store); len(items) != 0 {
		t.Fatalf("open notices = %v, want none once the launcher builds match", items)
	}
}

func TestHostTroubleDeclaresThroughEitherNotice(t *testing.T) {
	t.Parallel()
	for declared, other := range map[domain.ExecutionHostCondition]domain.ExecutionHostCondition{
		domain.ExecutionHostUnreachable: domain.ExecutionHostOtherBuild,
		domain.ExecutionHostOtherBuild:  domain.ExecutionHostUnreachable,
	} {
		t.Run(string(declared), func(t *testing.T) {
			t.Parallel()
			st := troubleStore(t)
			h := testTrouble(st)
			holdLaunch(t, st.Store, "a")
			setHostCondition(t, st.Store, namedTestHost, declared, true)
			setHostCondition(t, st.Store, namedTestHost, other, true)
			h.converges(t, st, 1)
			before := troubleItems(t, st.Store)
			item, twin := before[troubleKey(declared, namedTestHost)], before[troubleKey(other, namedTestHost)]
			if item.HostLossBinding == nil || !item.HostLossBinding.Equal(twin.HostLossBinding) ||
				!item.Offers(domain.ActionDeclareHostLost) || !twin.Offers(domain.ActionDeclareHostLost) {
				t.Fatalf("notices = %+v and %+v, want both to offer the declaration over one binding", item, twin)
			}
			if err := st.Store.Write(t.Context(), func(tx *store.WriteTx) error {
				return tx.PutDevice(t.Context(), domain.Device{
					ID: "device-1", DisplayName: "Phone", Status: domain.DeviceActive, PairedAt: activeResourceTestTime,
					Scope: domain.DeviceScopeOperator,
				})
			}); err != nil {
				t.Fatal(err)
			}
			service := signet.NewService(st.Store)
			declare := func(item domain.AttentionItem) error {
				_, err := service.Submit(t.Context(), signet.ClientCommand{
					CommandID: "declare-" + string(item.ID), DeviceID: "device-1",
					ExpectedEntityVersion: int64(item.ItemVersion),
					Payload: signet.DecisionPayload{
						ItemID: item.ID, Action: domain.ActionDeclareHostLost, ItemVersion: item.ItemVersion,
					},
				})
				return err
			}
			if err := declare(item); err != nil {
				t.Fatal(err)
			}
			if err := declare(twin); !errors.Is(err, signet.ErrHostLossStale) {
				t.Fatalf("declaring again through the other notice = %v, want it refused as stale", err)
			}
			h.converges(t, st, 1)
			after := troubleItems(t, st.Store)
			for _, condition := range []domain.ExecutionHostCondition{declared, other} {
				left := after[troubleKey(condition, namedTestHost)]
				if left.HostLossBinding != nil || left.Offers(domain.ActionDeclareHostLost) ||
					!strings.Contains(left.Reason, "declared lost") {
					t.Errorf("the %s notice = %+v, want one that says the host was declared lost", condition, left)
				}
			}
			if after[troubleKey(other, namedTestHost)].ID != twin.ID || after[troubleKey(declared, namedTestHost)].ID == item.ID {
				t.Errorf("notices = %v, want %s rewritten and %s concluded", after, twin.ID, item.ID)
			}
		})
	}
}

func TestHostTroubleLoopFollowsChanges(t *testing.T) {
	t.Parallel()
	st := namedHostStore(t)
	passes := make(chan struct{}, 8)
	h := testTrouble(notifyingStore{st, passes})
	h.start(t.Context())
	defer h.stop()
	<-passes
	setHostCondition(t, st, namedTestHost, domain.ExecutionHostUnreachable, false)
	h.changed()
	<-passes
	if items := troubleItems(t, st); len(items) != 0 {
		t.Fatalf("open notices = %v, want none after the change", items)
	}
}

type notifyingStore struct {
	*store.Store
	wrote chan struct{}
}

func (n notifyingStore) Write(ctx context.Context, fn func(*store.WriteTx) error) error {
	err := n.Store.Write(ctx, fn)
	n.wrote <- struct{}{}
	return err
}
