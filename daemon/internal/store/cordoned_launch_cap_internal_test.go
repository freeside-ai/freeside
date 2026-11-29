package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var cordonedCapAt = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

// cordonedCapStore records one task, run, attempt, identity, and pending
// launch intent per name, in order, so each task is submitted before the
// next one's. Each launch has its own identity, so its own pool slot, and
// the pool gate never decides a case here.
func cordonedCapStore(t *testing.T, names ...string) *Store {
	t.Helper()
	ctx := t.Context()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "cap.db"), Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: domain.NewCapabilitySnapshot(),
		},
		ApprovedCredentialModes: []domain.CredentialMode{domain.CredentialSubscriptionContained},
	})
	if err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.RegisterProject(ctx, domain.Project{
			ID: "proj-1", Repo: originTestRepository, RepositoryID: originTestRepositoryID,
		})
	}); err != nil {
		t.Fatal(err)
	}
	for i, name := range names {
		addCordonedCapLaunch(t, st, i+1, name)
	}
	return st
}

// addCordonedCapLaunch records name's run, attempt, identity, and pending
// intent under the task for issue, creating the task when it is new.
func addCordonedCapLaunch(t *testing.T, st *Store, issue int, name string) {
	t.Helper()
	ctx := t.Context()
	if err := st.Write(ctx, func(tx *WriteTx) error {
		task, err := tx.GetOrCreateTask(ctx, "proj-1", domain.SpecificationSource{
			Kind: domain.SpecificationSourceIssueSubject,
			IssueSubject: &domain.IssueSubjectRef{
				Repo: originTestRepository, RepositoryID: originTestRepositoryID, IssueNumber: issue,
			},
		})
		if err != nil {
			return err
		}
		run, stage := capacityRun(name), domain.StageID("stage-"+name)
		if err := tx.PutRun(ctx, domain.Run{
			ID: run, ProjectID: "proj-1", TaskID: task.ID,
			SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
			Stages: []domain.Stage{{
				ID: stage, RunID: run, Name: "implementation",
				Attempts: []domain.Attempt{{
					ID: domain.AttemptID("attempt-" + name), StageID: stage, Number: 1,
					InvocationID: domain.InvocationID("inv-" + name),
				}},
			}},
		}); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: domain.AuthIdentityID("auth-" + name), Provider: "claude", AuthStoreMutationLease: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
		}, cordonedCapAt); err != nil {
			return err
		}
		_, _, err = tx.EnqueueOutbox(ctx, "inv-"+name, string(domain.AgentInvocationRequestedKind), []byte("{}"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// cordonedCapAdmission is name's attended admission on class, on the host
// named, else on the daemon's.
func cordonedCapAdmission(
	t *testing.T, name string, class domain.RunnerBackendClass, host ...domain.ExecutionHostID,
) domain.ExecutionAdmission {
	t.Helper()
	identity := domain.AuthIdentityID("auth-" + name)
	capabilities, egress := domain.CordonedCapabilities(), domain.EgressHostOpen
	if class.Uncordoned() {
		capabilities, _ = domain.ProvableCapabilities(class)
	} else if class != domain.BackendCordonedHostProcess {
		capabilities = domain.NewCapabilitySnapshot(domain.CapDetachableWorkspace, domain.CapPostExitExport)
		egress = domain.EgressProviderOnly
	}
	var hostID domain.ExecutionHostID
	if len(host) > 0 {
		hostID = host[0]
	}
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: domain.InvocationID("inv-" + name), RunID: capacityRun(name),
		StageID: domain.StageID("stage-" + name), AttemptID: domain.AttemptID("attempt-" + name),
		Backend: string(class), Capabilities: capabilities,
		OperatingMode: domain.ModeAttendedDev, CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile: egress,
		ImageRef:      domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32)),
		SpecDigest:    "sha256:spec", PolicyDigest: "sha256:policy", InputDigest: "sha256:input",
		Base: domain.BaseRevision{
			Repo: originTestRepository, RepositoryID: originTestRepositoryID, BaseRef: "refs/heads/main", BaseSHA: "deadbeef",
		},
		Workspace: "ws-" + name, AuthIdentityID: &identity, ExecutionHostID: hostID, AdmittedAt: cordonedCapAt,
	})
	if err != nil {
		t.Fatalf("NewExecutionAdmission %s: %v", name, err)
	}
	return admission
}

// proofNotCurrent closes host as a cordon below the class's floor does.
func proofNotCurrent(host domain.ExecutionHostID) map[domain.ExecutionHostID][]domain.ExecutionHostCondition {
	return map[domain.ExecutionHostID][]domain.ExecutionHostCondition{
		host: {domain.ExecutionHostProofNotCurrent},
	}
}

// cordonedOffers is name's cordoned admission offered on each host, with
// refused naming the hosts whose cordon fell below the floor.
func cordonedOffers(
	t *testing.T, name string, hosts []domain.ExecutionHostID, refused ...domain.ExecutionHostID,
) AdmissionOffers {
	t.Helper()
	offers := AdmissionOffers{Closed: make(map[domain.ExecutionHostID][]domain.ExecutionHostCondition)}
	for _, host := range refused {
		offers.Closed[host] = []domain.ExecutionHostCondition{domain.ExecutionHostProofNotCurrent}
	}
	for _, host := range hosts {
		offers.Admissions = append(offers.Admissions, cordonedCapAdmission(t, name, domain.BackendCordonedHostProcess, host))
	}
	return offers
}

func admitCordonedCap(t *testing.T, st *Store, admission domain.ExecutionAdmission) error {
	t.Helper()
	return st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordExecutionAdmission(t.Context(), admission)
	})
}

// placeCordoned records the offers and returns the host the write chose.
func placeCordoned(t *testing.T, st *Store, offers AdmissionOffers) (domain.ExecutionHostID, error) {
	t.Helper()
	var chosen domain.ExecutionAdmission
	err := st.Write(t.Context(), func(tx *WriteTx) error {
		var err error
		chosen, err = tx.RecordExecutionAdmissionReserving(t.Context(), offers, nil)
		return err
	})
	return chosen.Host(), err
}

// wantPlaced fails t unless the offers are recorded on want.
func wantPlaced(t *testing.T, st *Store, offers AdmissionOffers, want domain.ExecutionHostID) {
	t.Helper()
	got, err := placeCordoned(t, st, offers)
	if err != nil {
		t.Fatalf("place %s: %v", offers.Admissions[0].InvocationID, err)
	}
	if got != want {
		t.Fatalf("place %s: host %q, want %q", offers.Admissions[0].InvocationID, got, want)
	}
}

// addCapHost stores another execution host beside the daemon's.
func addCapHost(t *testing.T, st *Store, id domain.ExecutionHostID) {
	t.Helper()
	account := "runner"
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.AddExecutionHost(t.Context(), domain.ExecutionHost{
			ID: id, Name: string(id), RunAccount: domain.HostRunAccount{Name: &account},
			Reach:      &domain.HostReach{Address: string(id) + ".local", HostKey: "ssh-ed25519 AAAA"},
			Conditions: []domain.HostObservedCondition{},
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func setCapHostCount(t *testing.T, st *Store, host domain.ExecutionHostID, count int) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		_, err := tx.SetExecutionHostCordonedCountOverride(t.Context(), host, &count)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func setCapHostCondition(t *testing.T, st *Store, host domain.ExecutionHostID, condition domain.ExecutionHostCondition) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		_, err := tx.SetExecutionHostCondition(t.Context(), host, condition, cordonedCapAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// exportCordonedLaunch records the launch's export, which frees its place.
func exportCordonedLaunch(t *testing.T, st *Store, name string) {
	t.Helper()
	var admission domain.ExecutionAdmission
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(t.Context(), domain.InvocationID("inv-"+name))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
		InvocationID: admission.InvocationID, AdmissionID: admission.ID,
		ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: "cafebabe",
		ManifestDigest: "sha256:manifest", RecordedAt: cordonedCapAt.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordExecutionExport(t.Context(), export)
	}); err != nil {
		t.Fatal(err)
	}
}

func recordCordonedWait(t *testing.T, st *Store, name string) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordLaunchWait(t.Context(), domain.InvocationID("inv-"+name), capacityRun(name),
			LaunchWaitCordonedLaunch, cordonedCapAt)
	}); err != nil {
		t.Fatal(err)
	}
}

// wantCordonedCapRefusal fails t unless err is the cap's refusal carrying
// want, the fact the run's hold records.
func wantCordonedCapRefusal(t *testing.T, err error, when string, want domain.CordonedLaunchHold) {
	t.Helper()
	if !errors.Is(err, domain.ErrCordonedLaunchCap) {
		t.Fatalf("%s: admission = %v, want ErrCordonedLaunchCap", when, err)
	}
	var refusal *domain.CordonedLaunchCapError
	if !errors.As(err, &refusal) {
		t.Fatalf("%s: admission = %v, want a *domain.CordonedLaunchCapError", when, err)
	}
	if !reflect.DeepEqual(refusal.Hold, want) {
		t.Fatalf("%s: hold fact = %+v, want %+v", when, refusal.Hold, want)
	}
	if err := refusal.Hold.Validate(); err != nil {
		t.Fatalf("%s: hold fact Validate = %v", when, err)
	}
}

// fullHost is the fact's entry for a host whose count is full, after any
// other conditions it is in.
func fullHost(
	host domain.ExecutionHostID, running, limit int, conditions ...domain.ExecutionHostCondition,
) domain.CordonedLaunchHost {
	return domain.CordonedLaunchHost{
		HostID:        host,
		Conditions:    append(conditions, domain.ExecutionHostCordonedCountFull),
		CordonedCount: &domain.CordonedLaunchCount{Running: running, Limit: limit},
	}
}

// closedHost is the fact's entry for a host the conditions close.
func closedHost(host domain.ExecutionHostID, conditions ...domain.ExecutionHostCondition) domain.CordonedLaunchHost {
	return domain.CordonedLaunchHost{HostID: host, Conditions: conditions}
}

// fullDaemonHost is the fact for the daemon's host alone, full.
func fullDaemonHost(running, limit int) domain.CordonedLaunchHold {
	return domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{fullHost(domain.DaemonHostID, running, limit)}}
}

// TestCordonedCountDefaultsToFour is acceptance 3's default and 9's
// admission half: a fresh store admits cordoned launches with no setting, up
// to the default four on the daemon's host, and a stored cordoned_launches
// revision changes nothing. A fifth waits with the host's count in its fact,
// an exact replay of a running launch still passes, and a recorded export
// frees a place.
func TestCordonedCountDefaultsToFour(t *testing.T) {
	t.Parallel()
	names := []string{"1-a", "2-b", "3-c", "4-d", "5-e"}
	st := cordonedCapStore(t, names...)
	value, err := json.Marshal(domain.CordonedLaunchSettings{MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		_, err := tx.AppendInstanceSettingsRevision(t.Context(), domain.InstanceSettingsInput{
			Section: domain.InstanceSectionCordonedLaunches, Value: value, SetBy: "cli:operator",
		}, cordonedCapAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range names[:4] {
		if err := admitCordonedCap(t, st, cordonedCapAdmission(t, name, domain.BackendCordonedHostProcess)); err != nil {
			t.Fatalf("launch %s under the default count: %v", name, err)
		}
	}
	fifth := cordonedCapAdmission(t, "5-e", domain.BackendCordonedHostProcess)
	wantCordonedCapRefusal(t, admitCordonedCap(t, st, fifth), "a fifth launch", fullDaemonHost(4, 4))
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "1-a", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatalf("replay of a running launch at the count: %v", err)
	}
	exportCordonedLaunch(t, st, "1-a")
	if err := admitCordonedCap(t, st, fifth); err != nil {
		t.Fatalf("fifth launch once one exported: %v", err)
	}
}

// TestCordonedPlacementFillsTheLeastLoadedHost is acceptance 1's order with
// no worktree to prefer: each launch goes to the eligible host running
// fewest, ties to the lowest id, so the daemon's host, whose id sorts after
// a-studio's, gets no preference. An exact replay keeps its recorded host
// even when another host is now emptier.
func TestCordonedPlacementFillsTheLeastLoadedHost(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b", "3-c")
	addCapHost(t, st, "a-studio")
	both := []domain.ExecutionHostID{"a-studio", domain.DaemonHostID}
	wantPlaced(t, st, cordonedOffers(t, "1-a", both), "a-studio")
	wantPlaced(t, st, cordonedOffers(t, "2-b", both), domain.DaemonHostID)
	wantPlaced(t, st, cordonedOffers(t, "3-c", both), "a-studio")
	exportCordonedLaunch(t, st, "3-c")
	exportCordonedLaunch(t, st, "1-a")
	wantPlaced(t, st, cordonedOffers(t, "2-b", both), domain.DaemonHostID)
}

// TestCordonedCountOverrideChangesOneHost is acceptance 3's override and 4:
// an override bounds its own host only, and with every eligible host full
// the launch waits under a fact naming each host with its count.
func TestCordonedCountOverrideChangesOneHost(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b", "3-c", "4-d")
	addCapHost(t, st, "a-studio")
	setCapHostCount(t, st, "a-studio", 1)
	both := []domain.ExecutionHostID{"a-studio", domain.DaemonHostID}
	wantPlaced(t, st, cordonedOffers(t, "1-a", both), "a-studio")
	wantPlaced(t, st, cordonedOffers(t, "2-b", both), domain.DaemonHostID)
	wantPlaced(t, st, cordonedOffers(t, "3-c", both), domain.DaemonHostID)
	setCapHostCount(t, st, domain.DaemonHostID, 2)
	_, err := placeCordoned(t, st, cordonedOffers(t, "4-d", both))
	wantCordonedCapRefusal(t, err, "every host full", domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
		fullHost("a-studio", 1, 1), fullHost(domain.DaemonHostID, 2, 2),
	}})
	exportCordonedLaunch(t, st, "1-a")
	wantPlaced(t, st, cordonedOffers(t, "4-d", both), "a-studio")
}

// TestCordonedPlacementPrefersTheWorktreeHost is acceptance 1's first
// choice: a task's next launch goes to the host of its latest cordoned
// launch, which holds its worktree, while that host is open with room, even
// when another runs fewer; once that host is closed, it goes to another.
func TestCordonedPlacementPrefersTheWorktreeHost(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-first", "2-other")
	addCapHost(t, st, "a-studio")
	both := []domain.ExecutionHostID{"a-studio", domain.DaemonHostID}
	wantPlaced(t, st, cordonedOffers(t, "1-first", both), "a-studio")
	exportCordonedLaunch(t, st, "1-first")
	wantPlaced(t, st, cordonedOffers(t, "2-other", both), "a-studio")
	addCordonedCapLaunch(t, st, 1, "1-again")
	wantPlaced(t, st, cordonedOffers(t, "1-again", both), "a-studio")
	exportCordonedLaunch(t, st, "1-again")
	setCapHostCondition(t, st, "a-studio", domain.ExecutionHostLost)
	addCordonedCapLaunch(t, st, 1, "1-third")
	wantPlaced(t, st, cordonedOffers(t, "1-third", both), domain.DaemonHostID)
}

// TestCordonedPlacementSkipsIneligibleHosts is acceptance 2: a host in a
// condition that closes every launch, a host with no cordon, and a host whose
// cordon falls below the floor get no launch, and the fact names each with
// what closes it. A condition that closes only some work, such as no_simulator,
// closes nothing here.
func TestCordonedPlacementSkipsIneligibleHosts(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b")
	for _, host := range []domain.ExecutionHostID{"a-studio", "b-studio", "c-studio"} {
		addCapHost(t, st, host)
	}
	setCapHostCondition(t, st, "a-studio", domain.ExecutionHostLost)
	setCapHostCondition(t, st, "a-studio", domain.ExecutionHostOtherBuild)
	setCapHostCondition(t, st, domain.DaemonHostID, domain.ExecutionHostNoSimulator)
	setCapHostCount(t, st, domain.DaemonHostID, 1)
	offered := []domain.ExecutionHostID{"a-studio", domain.DaemonHostID}
	wantPlaced(t, st, cordonedOffers(t, "1-a", offered, "c-studio"), domain.DaemonHostID)
	_, err := placeCordoned(t, st, cordonedOffers(t, "2-b", offered, "c-studio"))
	wantCordonedCapRefusal(t, err, "no eligible host with room", domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
		closedHost("a-studio", domain.ExecutionHostOtherBuild, domain.ExecutionHostLost),
		closedHost("b-studio", domain.ExecutionHostUnreachable),
		closedHost("c-studio", domain.ExecutionHostProofNotCurrent),
		fullHost(domain.DaemonHostID, 1, 1),
	}})
}

// TestCordonedPlaceHeldWhileItsHostIsUnreachable is acceptance 6: a launch
// holds its host's place while the host is unreachable, until its export is
// recorded, and the fact counts it.
func TestCordonedPlaceHeldWhileItsHostIsUnreachable(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b")
	addCapHost(t, st, "a-studio")
	setCapHostCount(t, st, "a-studio", 1)
	onA := []domain.ExecutionHostID{"a-studio"}
	wantPlaced(t, st, cordonedOffers(t, "1-a", onA), "a-studio")
	setCapHostCondition(t, st, "a-studio", domain.ExecutionHostUnreachable)
	_, err := placeCordoned(t, st, cordonedOffers(t, "2-b", onA))
	wantCordonedCapRefusal(t, err, "the host unreachable with its place held", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{
			fullHost("a-studio", 1, 1, domain.ExecutionHostUnreachable),
			closedHost(domain.DaemonHostID, domain.ExecutionHostUnreachable),
		},
	})
	exportCordonedLaunch(t, st, "1-a")
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		_, err := tx.ClearExecutionHostCondition(t.Context(), "a-studio", domain.ExecutionHostUnreachable)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantPlaced(t, st, cordonedOffers(t, "2-b", onA), "a-studio")
}

// TestCordonedLaunchCapGrantsInTaskSubmissionOrder: a place that frees goes
// to the older task's waiting launch, not a newer one that asks first, and
// the older launch's admission ends its wait. A full host's refusal counts
// the older launch ahead too.
func TestCordonedLaunchCapGrantsInTaskSubmissionOrder(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "0-running", "1-older", "2-newer")
	setCapHostCount(t, st, domain.DaemonHostID, 1)
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "0-running", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatal(err)
	}
	recordCordonedWait(t, st, "1-older")
	newer := cordonedCapAdmission(t, "2-newer", domain.BackendCordonedHostProcess)
	fullBehindOlder := fullDaemonHost(1, 1)
	fullBehindOlder.Ahead = 1
	wantCordonedCapRefusal(t, admitCordonedCap(t, st, newer), "a newer launch on a full host behind an older wait",
		fullBehindOlder)

	setCapHostCount(t, st, domain.DaemonHostID, 2)
	wantCordonedCapRefusal(t, admitCordonedCap(t, st, newer), "a newer launch behind an older wait",
		domain.CordonedLaunchHold{
			Hosts: []domain.CordonedLaunchHost{{HostID: domain.DaemonHostID, Conditions: []domain.ExecutionHostCondition{}}},
			Ahead: 1,
		})

	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "1-older", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatalf("older launch with a place free: %v", err)
	}
	if err := st.Read(t.Context(), func(tx *ReadTx) error {
		waiting, err := tx.LaunchWaiting(t.Context(), "inv-1-older")
		if err == nil && waiting {
			err = errors.New("the admitted launch still waits")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestCordonedLaunchCapCountsOnlyItsOwnClassAndWaits: a warded admission
// and a cordoned one that names no identity pass with the count full and an
// older cordoned wait ahead, and neither a running warded launch nor an older
// memory wait takes a cordoned place.
func TestCordonedLaunchCapCountsOnlyItsOwnClassAndWaits(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "0-running", "1-memory", "2-cordoned", "3-warded", "4-cordoned")
	setCapHostCount(t, st, domain.DaemonHostID, 1)
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "0-running", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatal(err)
	}
	recordCordonedWait(t, st, "2-cordoned")
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "3-warded", domain.BackendFreshVMReadOnlyVolumeHandoff)); err != nil {
		t.Fatalf("warded launch with the count full and a cordoned wait ahead: %v", err)
	}
	anonymous := cordonedCapAdmission(t, "5-anonymous", domain.BackendCordonedHostProcess)
	anonymous.AuthIdentityID = nil
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		placement, err := tx.placeAdmission(t.Context(), OfferAdmission(anonymous))
		if err == nil && (placement.capped || placement.refusal != nil) {
			err = fmt.Errorf("placement %+v, want one the count doesn't apply to", placement)
		}
		return err
	}); err != nil {
		t.Fatalf("cordoned launch with no identity, the count full, and a cordoned wait ahead: %v", err)
	}
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		return tx.RecordLaunchWait(t.Context(), "inv-1-memory", capacityRun("1-memory"), LaunchWaitMemory, cordonedCapAt)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(t.Context(), func(tx *WriteTx) error { return tx.LeaveLaunchWait(t.Context(), "inv-2-cordoned") }); err != nil {
		t.Fatal(err)
	}
	exportCordonedLaunch(t, st, "0-running")
	if err := admitCordonedCap(t, st, cordonedCapAdmission(t, "4-cordoned", domain.BackendCordonedHostProcess)); err != nil {
		t.Fatalf("cordoned launch beside a running warded launch and an older memory wait: %v", err)
	}
}

// TestCordonedPlacementKeepsARunningLaunchsHost: a launch that already
// holds a place, as a supersession of one whose dispatch stands does, keeps
// its recorded host without a new choice, under a count lowered since, under
// memory pressure, and with an emptier host offered. Once its host closes it is placed again,
// with its own place left out of the counts, and moves.
func TestCordonedPlacementKeepsARunningLaunchsHost(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-running", "2-other")
	addCapHost(t, st, "a-studio")
	onDaemon := []domain.ExecutionHostID{domain.DaemonHostID}
	both := []domain.ExecutionHostID{"a-studio", domain.DaemonHostID}
	wantPlaced(t, st, cordonedOffers(t, "1-running", onDaemon), domain.DaemonHostID)
	wantPlaced(t, st, cordonedOffers(t, "2-other", onDaemon), domain.DaemonHostID)
	setCapHostCount(t, st, domain.DaemonHostID, 1)
	placeAgain := func() domain.ExecutionHostID {
		t.Helper()
		var placement cordonedPlacement
		if err := st.Write(t.Context(), func(tx *WriteTx) error {
			var err error
			placement, err = tx.placeAdmission(t.Context(), cordonedOffers(t, "1-running", both))
			if err == nil && (!placement.capped || placement.refusal != nil) {
				err = fmt.Errorf("placement refusing %w, want a capped pass", placement.refusal)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return placement.admission.Host()
	}
	if got := placeAgain(); got != domain.DaemonHostID {
		t.Fatalf("a running launch placed again on %q, want its own daemon host", got)
	}
	setCapHostCondition(t, st, domain.DaemonHostID, domain.ExecutionHostMemoryPressure)
	if got := placeAgain(); got != domain.DaemonHostID {
		t.Fatalf("a running launch on a pressured host placed again on %q, want its own daemon host", got)
	}
	setCapHostCondition(t, st, domain.DaemonHostID, domain.ExecutionHostOtherBuild)
	if got := placeAgain(); got != "a-studio" {
		t.Fatalf("a running launch whose host closed placed on %q, want a-studio", got)
	}
}

// TestAdmissionOffersRefuseAmbiguousShapes: offers are refused when empty,
// when a host is named twice, when an offer differs beyond its host, and when
// a class other than the cordon is offered on more than one host.
func TestAdmissionOffersRefuseAmbiguousShapes(t *testing.T) {
	t.Parallel()
	onDaemon := cordonedCapAdmission(t, "1-a", domain.BackendCordonedHostProcess, domain.DaemonHostID)
	other := cordonedCapAdmission(t, "2-b", domain.BackendCordonedHostProcess, "a-studio")
	warded := cordonedCapAdmission(t, "1-a", domain.BackendFreshVMReadOnlyVolumeHandoff)
	for name, offers := range map[string]AdmissionOffers{
		"empty":                {},
		"a host offered twice": {Admissions: []domain.ExecutionAdmission{onDaemon}, Closed: proofNotCurrent(domain.DaemonHostID)},
		"another invocation":   {Admissions: []domain.ExecutionAdmission{onDaemon, other}},
		"warded on two hosts":  {Admissions: []domain.ExecutionAdmission{warded}, Closed: proofNotCurrent("a-studio")},
		"closed for no condition": {
			Admissions: []domain.ExecutionAdmission{onDaemon},
			Closed:     map[domain.ExecutionHostID][]domain.ExecutionHostCondition{"a-studio": {}},
		},
	} {
		if err := offers.validate(); !errors.Is(err, ErrInvalidAdmissionOffers) {
			t.Errorf("%s: validate = %v, want ErrInvalidAdmissionOffers", name, err)
		}
	}
}

// TestRunHoldCordonedLaunchRoundTrip: a cordoned_launch_cap hold's fact
// round-trips, and one recorded without a fact, as every hold before the
// fact existed was, reads back without one.
func TestRunHoldCordonedLaunchRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "run-hold-cordoned.db"), Options{})
	closed := fullDaemonHost(2, 2)
	closed.Hosts = append(closed.Hosts, domain.CordonedLaunchHost{
		HostID: "mac-studio", Conditions: []domain.ExecutionHostCondition{domain.ExecutionHostUnreachable},
	})
	for name, fact := range map[string]*domain.CordonedLaunchHold{"with a fact": &closed, "without one": nil} {
		want := domain.RunHoldObservation{
			RunID: domain.RunID("run-" + name), InvocationID: new(domain.InvocationID("inv-1")),
			Reason: domain.HoldCordonedLaunchCap, CordonedLaunch: fact,
			FirstObservedAt: cordonedCapAt, LastObservedAt: cordonedCapAt,
		}
		if err := st.Write(ctx, func(tx *WriteTx) error { return tx.RecordRunHold(ctx, want) }); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got domain.RunHoldObservation
		if err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			got, _, err = tx.GetRunHold(ctx, want.RunID)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: hold = %+v, want %+v", name, got, want)
		}
	}
}

// An uncordoned launch is placed like a cordoned one among the hosts open to
// it: least loaded counting both classes, then refused with each host's own
// reason, outside the cordoned launch order.
func TestUncordonedLaunchIsPlacedAmongItsOpenHosts(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-cordoned", "2-sim", "3-sim", "4-sim")
	addCapHost(t, st, "a-studio")
	addCapHost(t, st, "b-attic")
	setCapHostCount(t, st, "a-studio", 1)
	setCapHostCount(t, st, "b-attic", 1)
	offers := func(name string) AdmissionOffers {
		o := AdmissionOffers{Closed: map[domain.ExecutionHostID][]domain.ExecutionHostCondition{
			domain.DaemonHostID: {domain.ExecutionHostNoSimulator},
		}}
		for _, host := range []domain.ExecutionHostID{"a-studio", "b-attic"} {
			o.Admissions = append(o.Admissions,
				cordonedCapAdmission(t, name, domain.BackendUncordonedSimulatorHostProcess, host))
		}
		return o
	}
	wantPlaced(t, st, cordonedOffers(t, "1-cordoned", []domain.ExecutionHostID{"a-studio"}), "a-studio")
	wantPlaced(t, st, offers("2-sim"), "b-attic")

	_, err := placeCordoned(t, st, offers("3-sim"))
	if !errors.Is(err, ErrUncordonedUnplaced) {
		t.Fatalf("refusal = %v, want ErrUncordonedUnplaced", err)
	}
	wantCordonedCapRefusal(t, err, "both open hosts full", domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
		fullHost("a-studio", 1, 1), fullHost("b-attic", 1, 1),
		closedHost(domain.DaemonHostID, domain.ExecutionHostNoSimulator),
	}})
	// A host with room again takes the next launch, whichever class left it.
	exportCordonedLaunch(t, st, "1-cordoned")
	wantPlaced(t, st, offers("4-sim"), "a-studio")
}

func clearCapHostPressure(t *testing.T, st *Store, host domain.ExecutionHostID) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *WriteTx) error {
		_, err := tx.ClearExecutionHostCondition(t.Context(), host, domain.ExecutionHostMemoryPressure)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestMemoryPressureWithholdsNewLaunches is #3423's placement: a pressured
// host takes no new launch, so one goes to another host or waits under a fact
// naming each host's pressure, beside its count when it is full too. Normal
// pressure never places above the count, and clearing it is enough to place
// the waiting launch.
func TestMemoryPressureWithholdsNewLaunches(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b", "3-c")
	addCapHost(t, st, "a-studio")
	setCapHostCount(t, st, "a-studio", 1)
	setCapHostCount(t, st, domain.DaemonHostID, 1)
	both := []domain.ExecutionHostID{"a-studio", domain.DaemonHostID}

	// With both hosts empty the lower id would win.
	setCapHostCondition(t, st, "a-studio", domain.ExecutionHostMemoryPressure)
	wantPlaced(t, st, cordonedOffers(t, "1-a", both), domain.DaemonHostID)

	setCapHostCondition(t, st, domain.DaemonHostID, domain.ExecutionHostMemoryPressure)
	_, err := placeCordoned(t, st, cordonedOffers(t, "2-b", both))
	wantCordonedCapRefusal(t, err, "every host pressured, one full", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{
			closedHost("a-studio", domain.ExecutionHostMemoryPressure),
			{
				HostID: domain.DaemonHostID,
				Conditions: []domain.ExecutionHostCondition{
					domain.ExecutionHostCordonedCountFull, domain.ExecutionHostMemoryPressure,
				},
				CordonedCount: &domain.CordonedLaunchCount{Running: 1, Limit: 1},
			},
		},
	})

	clearCapHostPressure(t, st, "a-studio")
	wantPlaced(t, st, cordonedOffers(t, "2-b", both), "a-studio")
	clearCapHostPressure(t, st, domain.DaemonHostID)
	_, err = placeCordoned(t, st, cordonedOffers(t, "3-c", both))
	wantCordonedCapRefusal(t, err, "every host full at normal pressure", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{fullHost("a-studio", 1, 1), fullHost(domain.DaemonHostID, 1, 1)},
	})
}

// TestMemoryPressureWithholdsAnUncordonedLaunch holds an uncordoned launch on
// a pressured host as it holds a cordoned one.
func TestMemoryPressureWithholdsAnUncordonedLaunch(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-sim")
	addCapHost(t, st, "a-studio")
	setCapHostCondition(t, st, "a-studio", domain.ExecutionHostMemoryPressure)
	offers := AdmissionOffers{
		Admissions: []domain.ExecutionAdmission{
			cordonedCapAdmission(t, "1-sim", domain.BackendUncordonedSimulatorHostProcess, "a-studio"),
		},
		Closed: map[domain.ExecutionHostID][]domain.ExecutionHostCondition{
			domain.DaemonHostID: {domain.ExecutionHostNoSimulator},
		},
	}
	_, err := placeCordoned(t, st, offers)
	if !errors.Is(err, ErrUncordonedUnplaced) {
		t.Fatalf("refusal = %v, want ErrUncordonedUnplaced", err)
	}
	wantCordonedCapRefusal(t, err, "its one host pressured", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{
			closedHost("a-studio", domain.ExecutionHostMemoryPressure),
			closedHost(domain.DaemonHostID, domain.ExecutionHostNoSimulator),
		},
	})
	clearCapHostPressure(t, st, "a-studio")
	wantPlaced(t, st, offers, "a-studio")
}

// TestMemoryPressureWithholdsAReplayThatHoldsNoPlace: a recorded launch under
// the cordon passes on a full and pressured host while it holds its place
// there, as a restart's replay does. Once a refused start gave the place back,
// it is held for the pressure, and for the count when another launch took the
// place meanwhile. A warded launch takes no place, so it passes.
func TestMemoryPressureWithholdsAReplayThatHoldsNoPlace(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			st := cordonedCapStore(t, "1-a", "2-b")
			addCapHost(t, st, "a-studio")
			setCapHostCount(t, st, "a-studio", 1)
			admission := cordonedCapAdmission(t, "1-a", class, "a-studio")
			wantPlaced(t, st, OfferAdmission(admission), "a-studio")
			setCapHostCondition(t, st, "a-studio", domain.ExecutionHostMemoryPressure)
			replay := func(admission domain.ExecutionAdmission) error {
				return st.Write(t.Context(), func(tx *WriteTx) error {
					return tx.RequireReplayPlace(t.Context(), admission)
				})
			}
			if err := replay(admission); err != nil {
				t.Fatalf("a launch that holds its place: %v", err)
			}
			if err := st.WriteInternal(t.Context(), func(tx *InternalTx) error {
				return tx.ReleaseOutboxDispatch(t.Context(), string(admission.InvocationID))
			}); err != nil {
				t.Fatal(err)
			}
			err := replay(admission)
			if !errors.Is(err, ErrUncordonedUnplaced) {
				t.Fatalf("refusal = %v, want ErrUncordonedUnplaced", err)
			}
			wantCordonedCapRefusal(t, err, "a released launch on a pressured host", domain.CordonedLaunchHold{
				Hosts: []domain.CordonedLaunchHost{closedHost("a-studio", domain.ExecutionHostMemoryPressure)},
			})
			warded := cordonedCapAdmission(t, "1-a", domain.BackendFreshVMReadOnlyVolumeHandoff)
			if err := replay(warded); err != nil {
				t.Fatalf("a warded launch: %v", err)
			}
			clearCapHostPressure(t, st, "a-studio")
			if err := replay(admission); err != nil {
				t.Fatalf("a released launch at normal pressure: %v", err)
			}
			wantPlaced(t, st, cordonedOffers(t, "2-b", []domain.ExecutionHostID{"a-studio"}), "a-studio")
			wantCordonedCapRefusal(t, replay(admission), "its place taken", domain.CordonedLaunchHold{
				Hosts: []domain.CordonedLaunchHost{fullHost("a-studio", 1, 1)},
			})
			setCapHostCondition(t, st, "a-studio", domain.ExecutionHostMemoryPressure)
			both := fullHost("a-studio", 1, 1)
			both.Conditions = append(both.Conditions, domain.ExecutionHostMemoryPressure)
			wantCordonedCapRefusal(t, replay(admission), "its place taken on a pressured host", domain.CordonedLaunchHold{
				Hosts: []domain.CordonedLaunchHost{both},
			})
			// Its driver ran it after all: an ended launch needs no place.
			exportCordonedLaunch(t, st, "1-a")
			if err := replay(admission); err != nil {
				t.Fatalf("an ended launch: %v", err)
			}
		})
	}
}
