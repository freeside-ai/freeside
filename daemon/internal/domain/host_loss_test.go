package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func hostLossBinding(invocations ...domain.InvocationID) *domain.HostLossBinding {
	binding := &domain.HostLossBinding{HostID: "host-1"}
	for _, id := range invocations {
		identity := domain.AuthIdentityID("auth-" + id)
		binding.Launches = append(binding.Launches,
			domain.HostLossLaunch{InvocationID: id, AuthIdentityID: &identity})
	}
	return binding
}

func hostLossItemInput() domain.AttentionItemInput {
	posture := domain.HealthPostureAdvisory
	return domain.AttentionItemInput{
		ID: "item-host-loss", ProjectID: "project-system",
		Subject: domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
		Type:    domain.AttentionSystemHealth, Priority: domain.PriorityHigh, Reason: "unreachable",
		RequestedDecision: []domain.Action{domain.ActionAcknowledge, domain.ActionDeclareHostLost},
		HostLossBinding:   hostLossBinding("inv-1", "inv-2"),
		ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
		Posture: &posture, Status: domain.StatusOpen,
	}
}

func TestHostLossBindingAndActionComeTogether(t *testing.T) {
	t.Parallel()
	if _, err := domain.NewAttentionItem(hostLossItemInput(), nil); err != nil {
		t.Fatalf("a bound declaration: %v", err)
	}
	for name, tc := range map[string]struct {
		mutate func(*domain.AttentionItemInput)
		want   error
	}{
		"action without a binding": {func(in *domain.AttentionItemInput) { in.HostLossBinding = nil }, domain.ErrHostLossBindingMissing},
		"binding without the action": {func(in *domain.AttentionItemInput) {
			in.RequestedDecision = []domain.Action{domain.ActionAcknowledge}
		}, domain.ErrHostLossBindingInvalid},
		"another type": {func(in *domain.AttentionItemInput) {
			in.Type, in.Posture = domain.AttentionExecutionFailure, nil
		}, domain.ErrHostLossBindingOutsideItem},
		"the daemon's host": {func(in *domain.AttentionItemInput) {
			in.HostLossBinding.HostID = domain.DaemonHostID
		}, domain.ErrHostLossBindingInvalid},
		"no host":   {func(in *domain.AttentionItemInput) { in.HostLossBinding.HostID = "" }, domain.ErrEmptyID},
		"no launch": {func(in *domain.AttentionItemInput) { in.HostLossBinding = hostLossBinding() }, domain.ErrHostLossBindingInvalid},
		"unsorted": {func(in *domain.AttentionItemInput) {
			in.HostLossBinding = hostLossBinding("inv-2", "inv-1")
		}, domain.ErrHostLossBindingInvalid},
		"repeated": {func(in *domain.AttentionItemInput) {
			in.HostLossBinding = hostLossBinding("inv-1", "inv-1")
		}, domain.ErrHostLossBindingInvalid},
		"empty identity": {func(in *domain.AttentionItemInput) {
			empty := domain.AuthIdentityID("")
			in.HostLossBinding.Launches[0].AuthIdentityID = &empty
		}, domain.ErrEmptyID},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := hostLossItemInput()
			tc.mutate(&in)
			if _, err := domain.NewAttentionItem(in, nil); !errors.Is(err, tc.want) {
				t.Fatalf("NewAttentionItem = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestHostLossBindingIsFixedOnceConcluded(t *testing.T) {
	t.Parallel()
	open, err := domain.NewAttentionItem(hostLossItemInput(), nil)
	if err != nil {
		t.Fatal(err)
	}
	moved := open
	moved.ItemVersion++
	moved.HostLossBinding = hostLossBinding("inv-2")
	if err := domain.ValidateAttentionItemTransition(open, moved); err != nil {
		t.Fatalf("rewrite on an open item: %v", err)
	}
	concluded, err := moved.ConcludeByCommand(domain.StatusResolved, time.Unix(1, 0).UTC(), domain.ConclusionDecision{
		CommandID: "cmd-1", Action: domain.ActionDeclareHostLost, DeviceID: "device-1", DeviceDisplayName: "Mac",
	})
	if err != nil {
		t.Fatal(err)
	}
	concluded.ItemVersion++
	if err := domain.ValidateAttentionItemTransition(moved, concluded); err != nil {
		t.Fatalf("conclude: %v", err)
	}
	swapped := concluded
	swapped.HostLossBinding = hostLossBinding("inv-1")
	if err := domain.ValidateAttentionItemTransition(moved, swapped); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("binding changed by the conclusion = %v, want %v", err, domain.ErrImmutableTransition)
	}
	rewritten := swapped
	rewritten.ItemVersion++
	if err := domain.ValidateAttentionItemTransition(concluded, rewritten); !errors.Is(err, domain.ErrImmutableTransition) {
		t.Fatalf("binding changed after the conclusion = %v, want %v", err, domain.ErrImmutableTransition)
	}
}

func TestNewHostLossBinding(t *testing.T) {
	t.Parallel()
	if got := domain.NewHostLossBinding("host-1", nil); got != nil {
		t.Fatalf("a host with no launch = %+v, want no binding", got)
	}
	identity := domain.AuthIdentityID("auth-inv-2")
	got := domain.NewHostLossBinding("host-1", []domain.ExecutionAdmission{
		{InvocationID: "inv-2", AuthIdentityID: &identity}, {InvocationID: "inv-1"},
	})
	want := hostLossBinding("inv-1", "inv-2")
	want.Launches[0].AuthIdentityID = nil
	if !got.Equal(want) {
		t.Fatalf("binding = %+v, want %+v", got, want)
	}
	if err := got.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestHostLossBindingEqualComparesHostLaunchesAndEnrollments(t *testing.T) {
	identity := domain.AuthIdentityID("auth-inv-1")
	other := domain.AuthIdentityID("auth-other")
	base := func() *domain.HostLossBinding {
		b := hostLossBinding("inv-1", "inv-2")
		b.Launches[0].AuthIdentityID = &identity
		return b
	}
	if !base().Equal(base()) {
		t.Fatal("a binding is not equal to its copy")
	}
	differ := map[string]func(*domain.HostLossBinding){
		"host":              func(b *domain.HostLossBinding) { b.HostID = "host-2" },
		"launch":            func(b *domain.HostLossBinding) { b.Launches[1].InvocationID = "inv-3" },
		"launch count":      func(b *domain.HostLossBinding) { b.Launches = b.Launches[:1] },
		"enrollment":        func(b *domain.HostLossBinding) { b.Launches[0].AuthIdentityID = &other },
		"enrollment absent": func(b *domain.HostLossBinding) { b.Launches[0].AuthIdentityID = nil },
	}
	for name, mutate := range differ {
		changed := base()
		mutate(changed)
		if base().Equal(changed) || changed.Equal(base()) {
			t.Errorf("bindings differing by %s compare equal", name)
		}
	}
	var none *domain.HostLossBinding
	if !none.Equal(nil) {
		t.Error("two nil bindings are not equal")
	}
	if none.Equal(base()) || base().Equal(nil) {
		t.Error("a nil binding equals a present one")
	}
}
