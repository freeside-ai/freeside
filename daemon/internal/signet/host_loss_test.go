package signet_test

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const lossHost = domain.ExecutionHostID("host-studio")

type hostLossFixture struct {
	fixture
	notice domain.AttentionItem
}

// newHostLossFixture is a host in the given conditions that holds inv-a and
// inv-b, and its open notice that offers to declare it lost.
func newHostLossFixture(t *testing.T, conditions ...domain.ExecutionHostCondition) hostLossFixture {
	t.Helper()
	f := hostLossFixture{fixture: newFixture(t)}
	account := "runner"
	f.write(t, func(tx *store.WriteTx) error {
		return tx.AddExecutionHost(t.Context(), domain.ExecutionHost{
			ID: lossHost, Name: "studio",
			RunAccount: domain.HostRunAccount{Name: &account},
			Reach:      &domain.HostReach{Address: "studio.local", HostKey: "ssh-ed25519 AAAAhostkey"},
			Conditions: []domain.HostObservedCondition{},
		})
	})
	f.hold(t, "a")
	f.hold(t, "b")
	f.write(t, func(tx *store.WriteTx) error {
		for _, condition := range conditions {
			if _, err := tx.SetExecutionHostCondition(t.Context(), lossHost, condition, *f.now); err != nil {
				return err
			}
		}
		return nil
	})
	f.notice = f.putNotice(t, domain.NewHostLossBinding(lossHost, f.held(t)))
	return f
}

func (f hostLossFixture) write(t *testing.T, fn func(*store.WriteTx) error) {
	t.Helper()
	if err := f.store.Write(t.Context(), fn); err != nil {
		t.Fatal(err)
	}
}

// hold gives the host the launch inv-<name> under the enrollment
// auth-<name>.
func (f hostLossFixture) hold(t *testing.T, name string) {
	t.Helper()
	runID, invocation := domain.RunID("run-"+name), domain.InvocationID("inv-"+name)
	attempt := corpusAttempt(runID, invocation)
	input := corpusAdmissionInput(runID, corpusStageID(runID), attempt.ID, invocation, writerMessageAt)
	input.Backend, input.EgressProfile = string(domain.BackendCordonedHostProcess), domain.EgressHostOpen
	identity := domain.AuthIdentityID("auth-" + name)
	input.AuthIdentityID = &identity
	input.ExecutionHostID = lossHost
	admission, err := domain.NewExecutionAdmission(input)
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, func(tx *store.WriteTx) error {
		if err := tx.PutRun(t.Context(), corpusRun(runID, attempt)); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(t.Context(), domain.AuthIdentity{
			ID: identity, Provider: "claude", AuthStoreMutationLease: true,
			Interim: domain.InterimClientFacts{
				AuthStoreVolume: "provider-cred-" + name, RefreshStrategy: domain.RefreshOnDemand,
			},
		}, writerMessageAt); err != nil {
			return err
		}
		if _, _, err := tx.EnqueueOutbox(t.Context(), string(invocation),
			string(domain.AgentInvocationRequestedKind), []byte("{}")); err != nil {
			return err
		}
		return tx.RecordExecutionAdmission(t.Context(), admission)
	})
}

// end gives a launch the host holds an outcome, so the host no longer does.
func (f hostLossFixture) end(t *testing.T, invocation domain.InvocationID) {
	t.Helper()
	f.write(t, func(tx *store.WriteTx) error {
		admission, err := tx.GetExecutionAdmissionRecord(t.Context(), invocation)
		if err != nil {
			return err
		}
		return tx.RecordExecutionOutcome(t.Context(), domain.ExecutionOutcome{
			InvocationID: invocation, AdmissionID: admission.ID, Status: domain.ExecutionOutcomeCanceled,
			Summary: "canceled", RecordedAt: writerMessageAt.Add(time.Hour),
		})
	})
}

func (f hostLossFixture) held(t *testing.T) (held []domain.ExecutionAdmission) {
	t.Helper()
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) (err error) {
		held, err = tx.ExecutionHostLaunches(t.Context(), lossHost)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

func (f hostLossFixture) putNotice(t *testing.T, binding *domain.HostLossBinding) domain.AttentionItem {
	t.Helper()
	posture := domain.HealthPostureAdvisory
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "host-notice", ProjectID: "project-system",
		Subject: domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:    domain.AttentionSystemHealth, Priority: domain.PriorityHigh,
		Reason:            "the daemon can't reach the host",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge, domain.ActionDeclareHostLost},
		HostLossBinding:   binding, ItemVersion: 1, InterruptionClass: domain.InterruptionExceptional,
		Posture: &posture, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.PutItem(t.Context(), item); err != nil {
		t.Fatal(err)
	}
	return item
}

// state is the host's conditions and the stored notice.
func (f hostLossFixture) state(t *testing.T) (conditions []domain.HostObservedCondition, notice domain.AttentionItem) {
	t.Helper()
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		host, err := tx.ExecutionHost(t.Context(), lossHost)
		if err != nil {
			return err
		}
		conditions = host.Conditions
		notice, err = tx.GetAttentionItem(t.Context(), f.notice.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return conditions, notice
}

// One Write sets the host lost and concludes the notice, which keeps its
// binding as the record of the enrollments the host had. Either state that
// offers the declaration is enough.
func TestDeclareHostLost(t *testing.T) {
	t.Parallel()
	for _, condition := range []domain.ExecutionHostCondition{
		domain.ExecutionHostUnreachable, domain.ExecutionHostOtherBuild,
	} {
		t.Run(string(condition), func(t *testing.T) {
			t.Parallel()
			declaresHostLost(t, newHostLossFixture(t, condition))
		})
	}
}

func declaresHostLost(t *testing.T, f hostLossFixture) {
	t.Helper()
	before := f.revision(t)
	if _, err := f.service.Submit(t.Context(), commandOn(f.notice, "declare", domain.ActionDeclareHostLost)); err != nil {
		t.Fatal(err)
	}
	if after := f.revision(t); after != before+1 {
		t.Errorf("revision moved %d to %d, want exactly one bump", before, after)
	}
	conditions, notice := f.state(t)
	if !slices.Contains(conditions, domain.HostObservedCondition{Condition: domain.ExecutionHostLost, Since: *f.now}) {
		t.Errorf("host conditions = %v, want lost since the accepting instant", conditions)
	}
	authA, authB := domain.AuthIdentityID("auth-a"), domain.AuthIdentityID("auth-b")
	want := domain.HostLossBinding{HostID: lossHost, Launches: []domain.HostLossLaunch{
		{InvocationID: "inv-a", AuthIdentityID: &authA}, {InvocationID: "inv-b", AuthIdentityID: &authB},
	}}
	if notice.Status != domain.StatusResolved || notice.DecidedAt == nil || !notice.HostLossBinding.Equal(&want) {
		t.Errorf("concluded notice = %+v, want it resolved with binding %+v", notice, want)
	}
}

// Each stale declaration is refused as a 400, and changes nothing.
func TestDeclareHostLostRefusesAStaleOffer(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		stale func(*testing.T, *hostLossFixture)
	}{
		{"host answers again on the daemon's build", func(t *testing.T, f *hostLossFixture) {
			f.write(t, func(tx *store.WriteTx) error {
				for _, condition := range []domain.ExecutionHostCondition{
					domain.ExecutionHostUnreachable, domain.ExecutionHostOtherBuild,
				} {
					if _, err := tx.ClearExecutionHostCondition(t.Context(), lossHost, condition); err != nil {
						return err
					}
				}
				// Another state that closes the host offers nothing.
				_, err := tx.SetExecutionHostCondition(
					t.Context(), lossHost, domain.ExecutionHostProofNotCurrent, writerMessageAt)
				return err
			})
		}},
		{"host already lost", func(t *testing.T, f *hostLossFixture) {
			f.write(t, func(tx *store.WriteTx) error {
				_, err := tx.SetExecutionHostCondition(t.Context(), lossHost, domain.ExecutionHostLost, writerMessageAt)
				return err
			})
		}},
		{"a named launch ended", func(t *testing.T, f *hostLossFixture) { f.end(t, "inv-a") }},
		{"a launch the notice doesn't name", func(t *testing.T, f *hostLossFixture) {
			binding := *f.notice.HostLossBinding
			binding.Launches = binding.Launches[:1]
			f.rebind(t, &binding)
		}},
		{"a launch under another enrollment", func(t *testing.T, f *hostLossFixture) {
			binding := *f.notice.HostLossBinding
			other := domain.AuthIdentityID("auth-other")
			binding.Launches = slices.Clone(binding.Launches)
			binding.Launches[1].AuthIdentityID = &other
			f.rebind(t, &binding)
		}},
		{"a host that isn't registered", func(t *testing.T, f *hostLossFixture) {
			binding := *f.notice.HostLossBinding
			binding.HostID = "host-gone"
			f.rebind(t, &binding)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newHostLossFixture(t, domain.ExecutionHostUnreachable, domain.ExecutionHostOtherBuild)
			test.stale(t, &f)
			conditions, notice := f.state(t)
			revision := f.revision(t)
			command := commandOn(notice, "declare", domain.ActionDeclareHostLost)
			command.ExpectedEntityVersion = int64(notice.ItemVersion)
			if _, err := f.service.Submit(t.Context(), command); !errors.Is(err, signet.ErrHostLossStale) {
				t.Fatalf("Submit = %v, want ErrHostLossStale", err)
			}
			body := []byte(fmt.Sprintf(`{
				"command_id":"declare-http", "device_id":"device-1",
				"expected_entity_version":%d, "expected_bindings":{},
				"payload":{"item_id":%q, "action":"declare_host_lost",
					"item_version":%d, "pr_head_sha":"", "artifact_digests":[]}}`,
				notice.ItemVersion, notice.ID, notice.ItemVersion))
			response := authenticatedRequest(t, signet.NewHTTPHandler(f.service, testAuthorizer),
				http.MethodPost, "/commands", bytes.NewReader(body))
			if response.Code != http.StatusBadRequest ||
				!strings.Contains(response.Body.String(), signet.ErrHostLossStale.Error()) {
				t.Errorf("POST /commands = %d %s, want 400", response.Code, response.Body)
			}
			afterConditions, afterNotice := f.state(t)
			if f.revision(t) != revision || !reflect.DeepEqual(afterConditions, conditions) ||
				!reflect.DeepEqual(afterNotice, notice) {
				t.Errorf("the refused command changed the host to %v and the notice to %+v", afterConditions, afterNotice)
			}
		})
	}
}

// rebind rewrites the open notice's binding.
func (f *hostLossFixture) rebind(t *testing.T, binding *domain.HostLossBinding) {
	t.Helper()
	f.notice.ItemVersion++
	f.notice.HostLossBinding = binding
	f.write(t, func(tx *store.WriteTx) error { return tx.PutAttentionItem(t.Context(), f.notice) })
}
