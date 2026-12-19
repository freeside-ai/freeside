package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestDispatchHoldReasonCoversEveryHoldClass(t *testing.T) {
	t.Parallel()
	for _, action := range allHoldActions {
		if !action.valid() {
			t.Errorf("allHoldActions lists invalid action %q", action)
		}
	}
	if holdAction("").valid() {
		t.Error("the zero hold action is valid")
	}
	seenSentinel := map[error]bool{}
	seenCheck := map[domain.AdmissionCheck]bool{}
	for _, class := range holdClasses {
		sentinel := class.sentinel
		if !class.action.valid() {
			t.Errorf("%v: invalid action %q", sentinel, class.action)
		}
		if seenSentinel[sentinel] {
			t.Errorf("%v is listed twice", sentinel)
		}
		seenSentinel[sentinel] = true
		if class.check != "" {
			if seenCheck[class.check] {
				t.Errorf("%v: check %q names two rows", sentinel, class.check)
			}
			seenCheck[class.check] = true
		}
		if class.clearsOnStart && class.action != holdActionInvocation {
			t.Errorf("%v clears on start but its action is %q", sentinel, class.action)
		}
		wrapped := fmt.Errorf("intent %q: dispatch: %w", "inv-1", sentinel)
		reason, ok := dispatchHoldReason(wrapped)
		if class.reason == "" {
			pending := errors.Is(wrapped, errSpecifierTriagePending) || errors.Is(wrapped, ErrBaseInputsPending) ||
				errors.Is(wrapped, errStartAuthorityPending)
			if !workflowAdvancementFenced(wrapped) && !pending {
				t.Errorf("%v has no reason but is neither a fenced no-more-work outcome nor a pending off-pass call", sentinel)
			}
			if ok {
				t.Errorf("fenced %v maps to reason %q", sentinel, reason)
			}
		} else {
			if !ok || reason != class.reason {
				t.Errorf("%v maps to %q, %t; want its row's %q", sentinel, reason, ok, class.reason)
			}
			if !slices.Contains(domain.AllRunHoldReasons, class.reason) {
				t.Errorf("%v maps to unregistered reason %q", sentinel, class.reason)
			}
		}
		_, gated := operatingGateHold(wrapped)
		got := map[holdAction]bool{
			holdActionOperatingGate:     gated,
			holdActionInvocation:        invocationDispatchHold(wrapped),
			holdActionPass:              unattendedDispatchRefusal(wrapped) && !MutableAdmissionPolicyRefusal(wrapped),
			holdActionPassMutablePolicy: MutableAdmissionPolicyRefusal(wrapped),
		}
		for _, action := range allHoldActions {
			if got[action] != (action == class.action) {
				t.Errorf("%v (action %q): the %q predicate answers %t", sentinel, class.action, action, got[action])
			}
		}
	}
	if _, ok := dispatchHoldReason(fmt.Errorf("an unclassified failure")); ok {
		t.Error("an unclassified error produced a hold reason")
	}
	if _, ok := dispatchHoldReason(nil); ok {
		t.Error("nil produced a hold reason")
	}
}

func TestAdmissionRefusalDetailCoversEveryAdmissionClass(t *testing.T) {
	t.Parallel()
	for _, class := range holdClasses {
		wrapped := fmt.Errorf("intent %q: dispatch: %w", "inv-1", class.sentinel)
		detail := admissionRefusalDetail(wrapped)
		if class.reason != domain.HoldAdmissionPolicyRefused || errors.Is(class.sentinel, ErrProjectImageUnserved) ||
			errors.Is(class.sentinel, domain.ErrWardModeWithoutProjectImage) ||
			errors.Is(class.sentinel, domain.ErrWardRetired) ||
			errors.Is(class.sentinel, ErrProjectSettingsRefused) {
			if class.check != "" {
				t.Errorf("%v: reason %q names check %q", class.sentinel, class.reason, class.check)
			}
			if detail != nil {
				t.Errorf("%v: reason %q carries detail %+v", class.sentinel, class.reason, detail)
			}
			continue
		}
		want := domain.AdmissionRefusal{Check: class.check}
		if class.check == "" || detail == nil || *detail != want {
			t.Errorf("%v: detail = %+v, want %+v", class.sentinel, detail, want)
		}
	}
	agent, stage, launch := "implementer-agent", domain.StageNameSpecification, domain.Digest("sha256:launch")
	typed := &AgentAdmissionRefusal{
		Refusal: domain.AdmissionRefusal{
			Check: domain.AdmissionCheckAgentPrompt, Agent: &agent,
			LaunchStage: &stage, LaunchDigest: &launch,
		},
		err: fmt.Errorf("role specifier: the lineup selects prompt: %w", ErrAgentNotAdmissible),
	}
	if got := admissionRefusalDetail(fmt.Errorf("admit invocation %q: %w", "inv-1", typed)); got == nil ||
		!reflect.DeepEqual(*got, typed.Refusal) {
		t.Errorf("typed refusal detail = %+v, want %+v", got, typed.Refusal)
	}
	gated := &AgentAdmissionRefusal{
		Refusal: domain.AdmissionRefusal{Check: domain.AdmissionCheckAgentGate},
		err:     errors.Join(ErrAgentNotAdmissible, domain.ErrBlockingSystemHealth),
	}
	if reason, _ := dispatchHoldReason(gated); reason != domain.HoldBlockingSystemHealth {
		t.Fatalf("gate refusal on system health: reason = %q", reason)
	}
	if got := admissionRefusalDetail(gated); got != nil {
		t.Errorf("a blocking_system_health hold carries detail %+v", got)
	}
	if got := admissionRefusalDetail(errors.New("an unclassified failure")); got != nil {
		t.Errorf("an unclassified error carries detail %+v", got)
	}
}

func TestImageUpkeepHoldDetail(t *testing.T) {
	t.Parallel()
	refusal := domain.Digest("sha256:" + strings.Repeat("1", 64))
	other := domain.Digest("sha256:" + strings.Repeat("2", 64))
	item, task := domain.ItemID("card-1"), domain.TaskID("task-1")
	holds := []domain.ImageUpkeepHold{
		{Pending: domain.ImageUpkeepPendingRebuild},
		{Pending: domain.ImageUpkeepPendingAdoptionProposal, RefusalRecordID: &refusal, ProposalItemID: &item},
		{Pending: domain.ImageUpkeepPendingAdoptionProposal, RefusalRecordID: &other, ProposalItemID: &item},
		{Pending: domain.ImageUpkeepPendingMaintenanceTask, RefusalRecordID: &refusal, MaintenanceTaskID: &task},
	}
	states := map[string]bool{}
	for _, hold := range holds {
		err := fmt.Errorf("admit invocation %q: select image: %w", "inv-1", &ImageUpkeepPendingError{Hold: hold})
		if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldImageUpkeepPending {
			t.Fatalf("%+v: reason = %q, %t", hold, reason, ok)
		}
		if !invocationDispatchHold(err) {
			t.Fatalf("%+v: the hold does not hold its own invocation", hold)
		}
		detail := holdDetailFor(err)
		if detail.refusal != nil || detail.imageUpkeep == nil || !reflect.DeepEqual(*detail.imageUpkeep, hold) {
			t.Fatalf("%+v: detail = %+v", hold, detail)
		}
		state := holdPaceState(domain.HoldImageUpkeepPending, detail)
		if states[state] {
			t.Fatalf("%+v: pace state %q repeats another hold's", hold, state)
		}
		states[state] = true
	}
	notProved := errors.Join(ErrImageNotProved, domain.ErrAdmissionConfigurationMismatch)
	if reason, _ := dispatchHoldReason(notProved); reason != domain.HoldBackendNotConformant {
		t.Fatalf("an unproved image holds under %q, want backend_not_conformant", reason)
	}
}

func TestUsagePoolRefusalHoldsNamingItsPool(t *testing.T) {
	t.Parallel()
	refusal := func(pool domain.UsagePoolID) error {
		return fmt.Errorf("admit invocation %q: %w", "inv-1",
			&domain.UsagePoolExhaustedError{Pool: pool, Active: 2, Limit: 2})
	}
	err := refusal("pool-a")
	if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldUsagePoolExhausted {
		t.Fatalf("reason = %q, %t", reason, ok)
	}
	if !invocationDispatchHold(err) {
		t.Fatal("the refusal does not hold its own invocation")
	}
	detail := holdDetailFor(err)
	if detail.usagePool == nil || *detail.usagePool != "pool-a" {
		t.Fatalf("detail = %+v, want pool-a", detail)
	}
	if holdPaceState(domain.HoldUsagePoolExhausted, detail) ==
		holdPaceState(domain.HoldUsagePoolExhausted, holdDetailFor(refusal("pool-b"))) {
		t.Fatal("two pools share one pace state")
	}
}

func TestMachineCapacityRefusalHoldsNamingItsMemory(t *testing.T) {
	t.Parallel()
	refusal := func(ahead int) error {
		return fmt.Errorf("admit invocation %q: %w", "inv-1", &domain.MachineCapacityError{
			Hold: domain.MachineCapacityHold{ReservationMiB: 2304, ReservedMiB: 2304, BudgetMiB: 4096, Ahead: ahead},
		})
	}
	err := refusal(0)
	if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldMachineCapacity {
		t.Fatalf("reason = %q, %t", reason, ok)
	}
	if !invocationDispatchHold(err) {
		t.Fatal("the refusal does not hold its own invocation")
	}
	detail := holdDetailFor(err)
	if detail.machineCapacity == nil || detail.machineCapacity.BudgetMiB != 4096 {
		t.Fatalf("detail = %+v", detail)
	}
	if holdPaceState(domain.HoldMachineCapacity, detail) ==
		holdPaceState(domain.HoldMachineCapacity, holdDetailFor(refusal(1))) {
		t.Fatal("a launch moving in the order keeps its pace state")
	}
	never := &domain.LaunchNeverFitsError{SizeMiB: 8192, OverheadMiB: 256, BudgetMiB: 4096}
	if _, ok := dispatchHoldReason(never); ok {
		t.Fatal("a launch that can never fit holds instead of failing")
	}
}

func TestDispatchWaitsForMachineMemory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.launchBound = runnerio.LaunchBound{BudgetMiB: 3072, RuntimeVersion: runnerio.RuntimeNone}
	driver := f.newDriver(t)
	runID := domain.RunID("specification-run")
	id := specificationInvocationID(runID, 1)
	if err := specifyfake.Script(driver, id, 0, 0, specify.Output{Specification: &specify.Specification{
		Summary: "The implementation plan is ready.", Body: "# Specification\n\nImplement.",
		Addressals: []specify.Addressal{},
	}}); err != nil {
		t.Fatal(err)
	}
	f.submit(t)
	engine := f.newEngine(t, driver)
	holder := domain.LaunchReservation{
		InvocationID: "inv-holder", RunID: runID, Kind: domain.ReservationVerification, MemoryMiB: 2048,
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RequireMachineCapacity(ctx, 3072, holder, *f.now)
	}); err != nil {
		t.Fatal(err)
	}
	waiting := func() bool {
		t.Helper()
		var waiting bool
		if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			waiting, err = tx.LaunchWaiting(ctx, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return waiting
	}

	if _, err := engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	want := domain.MachineCapacityHold{ReservationMiB: 2048, ReservedMiB: 2048, BudgetMiB: 3072}
	if got := storedRunHold(t, f.store, runID); got == nil || got.Reason != domain.HoldMachineCapacity ||
		got.MachineCapacity == nil || *got.MachineCapacity != want {
		t.Fatalf("hold = %+v, want machine_capacity %+v", got, want)
	}
	if !waiting() {
		t.Fatal("the refused dispatch did not join the memory order")
	}

	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.ReleaseVerificationReservation(ctx, holder.InvocationID, *f.now)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := storedRunHold(t, f.store, runID); got != nil {
		t.Fatalf("dispatch left the hold in place: %+v", got)
	}
	if waiting() {
		t.Fatal("the admitted dispatch still waits for memory")
	}
}

func TestDispatchReportsALaunchThatCanNeverFit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.launchBound = runnerio.LaunchBound{BudgetMiB: 1024, RuntimeVersion: runnerio.RuntimeNone}
	driver := f.newDriver(t)
	runID := domain.RunID("specification-run")
	id := specificationInvocationID(runID, 1)
	f.submit(t)
	engine := f.newEngine(t, driver)
	for range 2 {
		if _, err := engine.Reconcile(ctx); err != nil {
			t.Fatalf("a launch that can never fit stopped the pass: %v", err)
		}
	}
	item, found, err := readProductionQuarantineItem(ctx, f.store,
		productionQuarantineOccurrenceID(launchMemoryRefusedPrefix, runID, 1))
	if err != nil || !found {
		t.Fatalf("notice = %v, %t", err, found)
	}
	if item.Type != domain.AttentionExecutionFailure ||
		!strings.Contains(item.Reason, "2048 MiB declared plus 0 MiB per-VM overhead exceeds the 1024 MiB budget") {
		t.Fatalf("notice = %+v", item)
	}
	if _, found, err := readProductionQuarantineItem(ctx, f.store,
		productionQuarantineOccurrenceID(launchMemoryRefusedPrefix, runID, 2)); err != nil || found {
		t.Fatalf("a second pass raised a second notice: %v, %t", err, found)
	}
	if got := storedRunHold(t, f.store, runID); got != nil {
		t.Fatalf("a launch that can never fit holds: %+v", got)
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		waiting, err := tx.LaunchWaiting(ctx, id)
		if err == nil && waiting {
			err = errors.New("a launch that can never fit waits in the order")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.launchBound = runnerio.LaunchBound{BudgetMiB: 4096, RuntimeVersion: runnerio.RuntimeNone}
	if err := specifyfake.Script(driver, id, 0, 0, specify.Output{Specification: &specify.Specification{
		Summary: "The implementation plan is ready.", Body: "# Specification\n\nImplement.",
		Addressals: []specify.Addressal{},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.newEngine(t, driver).Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	item, _, err = readProductionQuarantineItem(ctx, f.store,
		productionQuarantineOccurrenceID(launchMemoryRefusedPrefix, runID, 1))
	if err != nil || item.Status == domain.StatusOpen {
		t.Fatalf("notice after the launch fit = %+v, %v; want it retired", item.Status, err)
	}
}

func TestDispatchResetsThePaceOfTheHoldItClears(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	driver := f.newDriver(t)
	runID := domain.RunID("specification-run")
	id := specificationInvocationID(runID, 1)
	if err := specifyfake.Script(driver, id, 0, 0, specify.Output{Specification: &specify.Specification{
		Summary: "The implementation plan is ready.", Body: "# Specification\n\nImplement.",
		Addressals: []specify.Addressal{},
	}}); err != nil {
		t.Fatal(err)
	}
	f.submit(t)
	engine := f.newEngine(t, driver)
	pool := domain.UsagePoolID("pool-a")
	hold := func() *domain.RunHoldObservation {
		t.Helper()
		if err := engine.observeRunHold(ctx, runID, id, domain.HoldUsagePoolExhausted,
			holdDetail{usagePool: &pool}); err != nil {
			t.Fatal(err)
		}
		return storedRunHold(t, f.store, runID)
	}
	if got := hold(); got == nil || got.UsagePool == nil || *got.UsagePool != pool {
		t.Fatalf("first hold = %+v", got)
	}
	if _, err := engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := storedRunHold(t, f.store, runID); got != nil {
		t.Fatalf("dispatch left the hold in place: %+v", got)
	}
	if got := hold(); got == nil || got.Reason != domain.HoldUsagePoolExhausted {
		t.Fatalf("hold returning inside the refresh interval = %+v, want it recorded", got)
	}
}

func storedRunHold(t *testing.T, st *store.Store, runID domain.RunID) *domain.RunHoldObservation {
	t.Helper()
	var hold *domain.RunHoldObservation
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		stored, present, err := tx.GetRunHold(t.Context(), runID)
		if present {
			hold = &stored
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return hold
}

func TestProductionBlockReasonIsTotalOverDefinitiveReasons(t *testing.T) {
	t.Parallel()
	want := map[string]domain.RunHoldReason{
		productionBlockRecipeRevoked: domain.HoldRecipeRevoked,
		productionBlockVerification:  domain.HoldVerificationFindings,
		productionBlockTrust:         domain.HoldTrustBlocked,
		productionBlockBaseAdvanced:  domain.HoldBaseAdvanced,
		productionBlockExternal:      domain.HoldExternalConflict,
	}
	for reason, code := range want {
		got, ok := productionBlockReason(reason)
		if !ok || got != code {
			t.Errorf("productionBlockReason(%q) = %q, %v; want %q", reason, got, ok, code)
		}
	}
	if _, ok := productionBlockReason("An operator-authored explanation."); ok {
		t.Error("an unknown reason string produced a code")
	}
}

func TestObservedStatusCoversDriverVocabulary(t *testing.T) {
	t.Parallel()
	for _, status := range exec.AllStatuses {
		observed, ok := observedStatus(status)
		if !ok {
			t.Errorf("driver status %q has no observed form", status)
			continue
		}
		if string(observed) != string(status) {
			t.Errorf("observed form of %q is %q; the vocabularies are meant to mirror", status, observed)
		}
	}
	if _, ok := observedStatus(""); ok {
		t.Error("zero driver status produced an observed form")
	}
}

func TestObservationPaceClockRollbackIsDue(t *testing.T) {
	t.Parallel()
	var p observationPace
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if !p.due("k", "s", ts) {
		t.Fatal("first observation must be due")
	}
	if p.due("k", "s", ts.Add(time.Second)) {
		t.Error("unchanged state inside the interval must be paced")
	}
	if !p.due("k", "s", ts.Add(-time.Minute)) {
		t.Error("a rolled-back clock must be due immediately")
	}
	if p.due("k", "s", ts.Add(-time.Minute+time.Second)) {
		t.Error("the rollback write must restamp pacing at the new instant")
	}
}

func TestObservationPaceReportsChangeSeparatelyFromRefresh(t *testing.T) {
	t.Parallel()
	var p observationPace
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if due, changed := p.dueChanged("k", "a", ts); !due || !changed {
		t.Fatalf("first observation = (due %t, changed %t), want (true, true)", due, changed)
	}
	if due, changed := p.dueChanged("k", "a", ts.Add(time.Second)); due || changed {
		t.Fatalf("unchanged inside the interval = (due %t, changed %t), want (false, false)", due, changed)
	}
	if due, changed := p.dueChanged("k", "a", ts.Add(observationRefreshInterval)); !due || changed {
		t.Fatalf("stale unchanged refresh = (due %t, changed %t), want (true, false)", due, changed)
	}
	if due, changed := p.dueChanged("k", "b", ts.Add(observationRefreshInterval+time.Second)); !due || !changed {
		t.Fatalf("changed state = (due %t, changed %t), want (true, true)", due, changed)
	}
}

func TestHoldObservationsPassTheLeakAxisEnumeration(t *testing.T) {
	t.Parallel()
	axes := map[string]string{
		"credential":      "ghs_" + "SECRETINSTALLATIONTOKEN2026",
		"provider_output": "PROVIDER-STDERR: panic at /agent/workspace/main.go",
		"specification":   "SPEC-CONTENT: implement the hidden billing bypass",
		"policy":          "POLICY-CONTENT: allow paths daemon/** except secret/**",
		"workspace_path":  "/Users/operator/.freeside/workspaces/run-42",
		"environment":     "ANTHROPIC_API_KEY=sk-ant-SECRETVALUE",
	}
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	inv := domain.InvocationID("inv-1")

	for axis, payload := range axes {
		for _, class := range holdClasses {
			sentinel := class.sentinel
			seeded := fmt.Errorf("dispatch %s: %w", payload, sentinel)
			reason, ok := dispatchHoldReason(seeded)
			if !ok {
				continue
			}
			observed := []any{
				domain.RunHoldObservation{
					RunID: "run-1", InvocationID: &inv, Reason: reason,
					FirstObservedAt: ts, LastObservedAt: ts,
				},
				domain.RunMilestone{
					RunID: "run-1", Kind: domain.MilestonePublicationBlocked,
					InvocationID: &inv, Reason: &reason, RecordedAt: ts,
				},
			}
			for _, value := range observed {
				encoded, err := json.Marshal(value)
				if err != nil {
					t.Fatalf("marshal %T: %v", value, err)
				}
				if strings.Contains(string(encoded), payload) {
					t.Errorf("axis %s leaked through %T for sentinel %v: %s",
						axis, value, sentinel, encoded)
				}
			}
		}
	}
}

func TestObservationRefreshFitsFarInsideTheFreshnessWindow(t *testing.T) {
	t.Parallel()
	if 2*observationRefreshInterval >= domain.DefaultObservationFreshnessWindow {
		t.Fatalf("refresh interval %s is not far inside the freshness window %s",
			observationRefreshInterval, domain.DefaultObservationFreshnessWindow)
	}
}

func TestObservationPaceSweepDropsOnlyStaleStamps(t *testing.T) {
	t.Parallel()
	var p observationPace
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i := range observationPaceSweepSize - 1 {
		p.due(fmt.Sprintf("stale-%d", i), "s", ts)
	}
	later := ts.Add(observationRefreshInterval)
	p.due("live", "s", later)
	p.due("new", "s", later)
	if got := len(p.stamp); got != 2 {
		t.Fatalf("stamps after the sweep = %d, want the live and new ones", got)
	}
	if p.due("live", "s", later.Add(time.Second)) {
		t.Fatal("the sweep dropped a live stamp")
	}
}

func TestFailedHoldWriteIsNotPacedAway(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, false, 4)
	f.submit(t)
	engine := f.newEngine(t, f.newDriver(t))
	runID := domain.RunID("specification-run")
	id := specificationInvocationID(runID, 1)
	pool := domain.UsagePoolID("pool-a")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := engine.observeRunHold(canceled, runID, id, domain.HoldUsagePoolExhausted,
		holdDetail{usagePool: &pool}); err == nil {
		t.Fatal("a hold write under a canceled context succeeded")
	}
	if err := engine.observeRunHold(t.Context(), runID, id, domain.HoldUsagePoolExhausted,
		holdDetail{usagePool: &pool}); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold == nil || hold.Reason != domain.HoldUsagePoolExhausted {
		t.Fatalf("hold after the retry = %+v, want the pool hold", hold)
	}
}

func TestClearRefusalHoldIsPacedUntilARefusalReturns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSpecificationFixture(t, false, 4)
	f.submit(t)
	engine := f.newEngine(t, f.newDriver(t))
	runID := domain.RunID("specification-run")
	id := specificationInvocationID(runID, 1)
	refused := func() error {
		return engine.observeRunHold(ctx, runID, id, domain.HoldAdmissionPolicyRefused, holdDetail{})
	}
	if err := refused(); err != nil {
		t.Fatal(err)
	}
	if err := engine.clearRefusalHold(ctx, runID); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold != nil {
		t.Fatalf("hold after the clear = %+v, want none", hold)
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		return recordRunHold(ctx, tx, runID, id, domain.HoldAdmissionPolicyRefused, holdDetail{}, *f.now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := engine.clearRefusalHold(ctx, runID); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold == nil {
		t.Fatal("a clear inside the refresh interval wrote again")
	}
	if err := refused(); err != nil {
		t.Fatal(err)
	}
	if err := engine.clearRefusalHold(ctx, runID); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, runID); hold != nil {
		t.Fatalf("hold after a refusal returned and cleared = %+v, want none", hold)
	}
}
