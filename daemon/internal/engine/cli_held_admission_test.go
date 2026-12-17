package engine

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestSignedInHostsKeepsTheHostsThatHoldASignIn(t *testing.T) {
	t.Parallel()
	const (
		daemon  = domain.DaemonHostID
		noProof = domain.ExecutionHostProofNotCurrent
		noAgy   = domain.ExecutionHostNoAntigravitySignIn
	)
	type conditions = map[domain.ExecutionHostID][]domain.ExecutionHostCondition
	for name, tc := range map[string]struct {
		method     domain.AuthMethod
		signedIn   map[domain.ExecutionHostID]int
		offered    map[domain.ExecutionHostID]int
		wantClosed conditions
		wantHold   []domain.CordonedLaunchHost
	}{
		"each host brings its own sign-in": {
			method: domain.AuthMethodCLIHeld, signedIn: map[domain.ExecutionHostID]int{daemon: 4, "studio": 3, "yew": 5},
			offered: map[domain.ExecutionHostID]int{daemon: 4, "studio": 3}, wantClosed: conditions{"yew": {noProof}},
		},
		"a signed-out host closes alone": {
			method: domain.AuthMethodCLIHeld, signedIn: map[domain.ExecutionHostID]int{"studio": 3},
			offered: map[domain.ExecutionHostID]int{"studio": 3}, wantClosed: conditions{daemon: {noAgy}, "yew": {noProof, noAgy}},
		},
		"signed in nowhere": {
			method: domain.AuthMethodCLIHeld,
			wantHold: []domain.CordonedLaunchHost{
				{HostID: daemon, Conditions: []domain.ExecutionHostCondition{noAgy}},
				{HostID: "studio", Conditions: []domain.ExecutionHostCondition{noAgy}},
				{HostID: "yew", Conditions: []domain.ExecutionHostCondition{noProof, noAgy}},
			},
		},
		"one credential serves every host": {
			method: domain.AuthMethodSetupToken, signedIn: map[domain.ExecutionHostID]int{daemon: 2},
			offered: map[domain.ExecutionHostID]int{daemon: 2, "studio": 2}, wantClosed: conditions{"yew": {noProof}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resolve := func(host domain.ExecutionHostID) (agentAdmission, error) {
				generation, ok := tc.signedIn[host]
				if !ok {
					return agentAdmission{}, domain.ErrNoAntigravitySignIn
				}
				return agentAdmission{
					enrollment: domain.ClientEnrollment{AuthMethod: tc.method},
					binding:    domain.AdmissionAgentBinding{EnrollmentGeneration: generation},
				}, nil
			}
			hosts, closed, err := signedInHosts(
				[]hostAdmission{{host: daemon}, {host: "studio"}}, conditions{"yew": {noProof}}, resolve)
			if tc.wantHold != nil {
				var refusal *domain.CordonedLaunchCapError
				if !errors.Is(err, errHostsClosed) || !errors.As(err, &refusal) ||
					!reflect.DeepEqual(refusal.Hold.Hosts, tc.wantHold) {
					t.Fatalf("signedInHosts = %v, want every host held: %+v", err, tc.wantHold)
				}
				if err := refusal.Hold.Validate(); err != nil {
					t.Errorf("hold: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			offered := make(map[domain.ExecutionHostID]int, len(hosts))
			for _, host := range hosts {
				offered[host.host] = host.agent.binding.EnrollmentGeneration
			}
			if !reflect.DeepEqual(offered, tc.offered) || !reflect.DeepEqual(closed, tc.wantClosed) {
				t.Fatalf("offered %v closed %v, want %v and %v", offered, closed, tc.offered, tc.wantClosed)
			}
		})
	}
}

type inspectedWith struct {
	exec.StageDriver
	err error
}

func (d inspectedWith) Inspect(context.Context, domain.InvocationID) (exec.Inspection, error) {
	return exec.Inspection{}, d.err
}

func TestAttendedReplayRechecksTheSignInOfAnAttemptThatNeverStarted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newAgentAdmissionFixture(t)
	admission, _, admitted, err := f.engine.admitAttempt(ctx, f.binding, f.stage, f.binding.invocation.ID)
	if err != nil || !admitted {
		t.Fatalf("admit = %t, %v", admitted, err)
	}
	identity := domain.AuthIdentity{
		ID: "agy", Provider: domain.AuthProviderGoogle, AccountBinding: "acct-agy",
		AuthStoreMutationLease: true, Enabled: true,
	}
	enrollment := domain.ClientEnrollment{
		ID: "agy/antigravity_cli", AuthIdentityID: identity.ID, HarnessClient: domain.HarnessClientAntigravityCLI,
		Route: "google-antigravity", AuthMethod: domain.AuthMethodCLIHeld,
		CredentialMode: domain.CredentialSubscriptionContained, RefreshStrategy: domain.RefreshExternal,
		AccountBinding: identity.AccountBinding,
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(ctx, identity, agentTestAt); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(ctx, enrollment, agentTestAt)
	}); err != nil {
		t.Fatal(err)
	}
	signIn := func(at time.Time) int {
		return storetest.SignInAntigravity(
			t, f.store, enrollment.ID, domain.DaemonHostID, "agy-home", at, domain.AllAntigravityCallKinds...).Ordinal
	}
	binding := *admission.AgentBinding
	binding.EnrollmentID, binding.EnrollmentGeneration, binding.AuthStoreVolume = enrollment.ID, signIn(agentTestAt), "agy-home"
	binding.StoreManifestDigest = nil
	inputs, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
		InputDigest: admission.StageInputs.InputDigest, SpecificationDigest: admission.StageInputs.SpecificationDigest,
		PromptPackageDigest: admission.StageInputs.PromptPackageDigest, PolicyDigest: admission.StageInputs.PolicyDigest,
		VendorInstructions: &domain.VendorInstructionSnapshot{
			Vendor: domain.AgentVendorAntigravity, Delivery: domain.VendorInstructionDeliveryAppendFile,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	admission.AgentBinding, admission.AuthIdentityID, admission.StageInputs = &binding, &identity.ID, &inputs
	if admission.ID, err = admission.ComputeID(); err != nil {
		t.Fatal(err)
	}
	f.record(t, admission)

	replay := func(inspected error) (bool, error) {
		f.engine.driver = inspectedWith{err: inspected}
		reserved, held, err := f.engine.readmitStaleAdmission(ctx, f.binding, f.stage, admission.InvocationID)
		if held {
			t.Fatal("the replay is held as started")
		}
		return reserved, err
	}
	if _, err := replay(exec.ErrUnknownInvocation); err != nil {
		t.Fatalf("replay under its own sign-in = %v", err)
	}
	signIn(agentTestAt.Add(time.Hour))
	if _, err := replay(nil); err != nil {
		t.Fatalf("replay of a started run after its sign-in ended = %v, want it left alone", err)
	}
	reserved, err := replay(exec.ErrUnknownInvocation)
	if !reserved || !errors.Is(err, domain.ErrNoAntigravitySignIn) {
		t.Fatalf("replay after its sign-in ended = reserved %t, %v; want ErrNoAntigravitySignIn", reserved, err)
	}
	if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldCordonedLaunchCap {
		t.Fatalf("hold = %s, %t; want cordoned_launch_cap", reason, ok)
	}
}
