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
		run := capacityRun(name)
		stage, stageName := capacityStage(name)
		if err := tx.PutRun(ctx, domain.Run{
			ID: run, ProjectID: "proj-1", TaskID: task.ID,
			SpecDigest: agentSpecDigest, PolicyDigest: agentPolicyDigest,
			Stages: []domain.Stage{{
				ID: stage, RunID: run, Name: string(stageName),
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

func capacityStage(name string) (domain.StageID, domain.StageName) {
	if strings.HasSuffix(name, "-specify") {
		return domain.SpecificationStageID(capacityRun(name)), domain.StageNameSpecification
	}
	return domain.StageID("stage-" + name), domain.StageNameImplementation
}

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
	stage, _ := capacityStage(name)
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: domain.InvocationID("inv-" + name), RunID: capacityRun(name),
		StageID: stage, AttemptID: domain.AttemptID("attempt-" + name),
		Backend: string(class), Capabilities: capabilities,
		OperatingMode: domain.ModeAttendedDev, CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile: egress,
		ImageRef:      new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32))),
		SpecDigest:    agentSpecDigest, PolicyDigest: agentPolicyDigest, InputDigest: agentInputDigest,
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

func proofNotCurrent(host domain.ExecutionHostID) map[domain.ExecutionHostID][]domain.ExecutionHostCondition {
	return map[domain.ExecutionHostID][]domain.ExecutionHostCondition{
		host: {domain.ExecutionHostProofNotCurrent},
	}
}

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

func fullHost(
	host domain.ExecutionHostID, running, limit int, conditions ...domain.ExecutionHostCondition,
) domain.CordonedLaunchHost {
	return domain.CordonedLaunchHost{
		HostID:        host,
		Conditions:    append(conditions, domain.ExecutionHostCordonedCountFull),
		CordonedCount: &domain.CordonedLaunchCount{Running: running, Limit: limit},
	}
}

func closedHost(host domain.ExecutionHostID, conditions ...domain.ExecutionHostCondition) domain.CordonedLaunchHost {
	return domain.CordonedLaunchHost{HostID: host, Conditions: conditions}
}

func fullDaemonHost(running, limit int) domain.CordonedLaunchHold {
	return domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{fullHost(domain.DaemonHostID, running, limit)}}
}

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

func TestASpecificationLaunchStaysOnTheDaemonsHostAndPullsNoWriterThere(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-specify", "2-specify")
	addCordonedCapLaunch(t, st, 1, "1-writer")
	addCapHost(t, st, "a-studio")
	both := []domain.ExecutionHostID{"a-studio", domain.DaemonHostID}
	if _, err := placeCordoned(t, st, cordonedOffers(t, "1-specify", both)); !errors.Is(err, ErrInvalidAdmissionOffers) {
		t.Fatalf("a specification launch offered on a named host: %v, want ErrInvalidAdmissionOffers", err)
	}
	daemon := []domain.ExecutionHostID{domain.DaemonHostID}
	wantPlaced(t, st, cordonedOffers(t, "1-specify", daemon), domain.DaemonHostID)
	wantPlaced(t, st, cordonedOffers(t, "1-writer", both), "a-studio")
	setCapHostCount(t, st, domain.DaemonHostID, 1)
	_, err := placeCordoned(t, st, cordonedOffers(t, "2-specify", daemon))
	wantCordonedCapRefusal(t, err, "the daemon's host full", domain.CordonedLaunchHold{
		Hosts: []domain.CordonedLaunchHost{fullHost(domain.DaemonHostID, 1, 1)},
	})
}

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

func TestAdmissionOffersRefuseAmbiguousShapes(t *testing.T) {
	t.Parallel()
	onDaemon := cordonedCapAdmission(t, "1-a", domain.BackendCordonedHostProcess, domain.DaemonHostID)
	other := cordonedCapAdmission(t, "2-b", domain.BackendCordonedHostProcess, "a-studio")
	warded := cordonedCapAdmission(t, "1-a", domain.BackendFreshVMReadOnlyVolumeHandoff)
	unattendedOffer := func(host domain.ExecutionHostID, waiver *domain.BackupEncryptionWaiver) domain.ExecutionAdmission {
		t.Helper()
		identity := domain.AuthIdentityID("auth-1-a")
		profile := domain.Digest("sha256:profile")
		admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
			InvocationID: "inv-1-a", RunID: capacityRun("1-a"),
			StageID: "stage-1-a", AttemptID: "attempt-1-a",
			Backend:                    string(domain.BackendCordonedHostProcess),
			Capabilities:               domain.CordonedCapabilities(),
			BackendConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
			OperatingMode:              domain.ModeUnattended,
			CredentialMode:             domain.CredentialSubscriptionContained,
			EgressProfile:              domain.EgressHostOpen,
			ImageRef:                   new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32))),
			SpecDigest:                 "sha256:spec", PolicyDigest: "sha256:policy", InputDigest: "sha256:input",
			Base: domain.BaseRevision{
				Repo: originTestRepository, RepositoryID: originTestRepositoryID,
				BaseRef: "refs/heads/main", BaseSHA: "deadbeef",
			},
			Workspace: "ws-1-a", AuthIdentityID: &identity, TrustProfileDigest: &profile,
			BackupEncryptionWaiver: waiver, ExecutionHostID: host, AdmittedAt: cordonedCapAt,
		})
		if err != nil {
			t.Fatalf("NewExecutionAdmission %s: %v", host, err)
		}
		return admission
	}
	waiverA := &domain.BackupEncryptionWaiver{RepositoryID: originTestRepositoryID, Reason: "waived"}
	waiverB := &domain.BackupEncryptionWaiver{RepositoryID: originTestRepositoryID, Reason: "waived"}
	waiverOtherReason := &domain.BackupEncryptionWaiver{RepositoryID: originTestRepositoryID, Reason: "other"}
	waiverOtherRepo := &domain.BackupEncryptionWaiver{RepositoryID: originTestRepositoryID + 1, Reason: "waived"}
	for name, offers := range map[string]AdmissionOffers{
		"empty":                {},
		"a host offered twice": {Admissions: []domain.ExecutionAdmission{onDaemon}, Closed: proofNotCurrent(domain.DaemonHostID)},
		"another invocation":   {Admissions: []domain.ExecutionAdmission{onDaemon, other}},
		"warded on two hosts":  {Admissions: []domain.ExecutionAdmission{warded}, Closed: proofNotCurrent("a-studio")},
		"closed for no condition": {
			Admissions: []domain.ExecutionAdmission{onDaemon},
			Closed:     map[domain.ExecutionHostID][]domain.ExecutionHostCondition{"a-studio": {}},
		},
		"waiver only on later offer": {
			Admissions: []domain.ExecutionAdmission{
				unattendedOffer(domain.DaemonHostID, nil),
				unattendedOffer("a-studio", waiverA),
			},
		},
		"waiver only on first offer": {
			Admissions: []domain.ExecutionAdmission{
				unattendedOffer(domain.DaemonHostID, waiverA),
				unattendedOffer("a-studio", nil),
			},
		},
		"waivers with different reasons": {
			Admissions: []domain.ExecutionAdmission{
				unattendedOffer(domain.DaemonHostID, waiverA),
				unattendedOffer("a-studio", waiverOtherReason),
			},
		},
		"waivers with different repositories": {
			Admissions: []domain.ExecutionAdmission{
				unattendedOffer(domain.DaemonHostID, waiverA),
				unattendedOffer("a-studio", waiverOtherRepo),
			},
		},
	} {
		if err := offers.validate(); !errors.Is(err, ErrInvalidAdmissionOffers) {
			t.Errorf("%s: validate = %v, want ErrInvalidAdmissionOffers", name, err)
		}
	}
	equalWaivers := AdmissionOffers{
		Admissions: []domain.ExecutionAdmission{
			unattendedOffer(domain.DaemonHostID, waiverA),
			unattendedOffer("a-studio", waiverB),
		},
	}
	if err := equalWaivers.validate(); err != nil {
		t.Errorf("distinct pointers to equal waivers: validate = %v, want nil", err)
	}
}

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

func TestMemoryPressureWithholdsNewLaunches(t *testing.T) {
	t.Parallel()
	st := cordonedCapStore(t, "1-a", "2-b", "3-c")
	addCapHost(t, st, "a-studio")
	setCapHostCount(t, st, "a-studio", 1)
	setCapHostCount(t, st, domain.DaemonHostID, 1)
	both := []domain.ExecutionHostID{"a-studio", domain.DaemonHostID}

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
			exportCordonedLaunch(t, st, "1-a")
			if err := replay(admission); err != nil {
				t.Fatalf("an ended launch: %v", err)
			}
		})
	}
}
