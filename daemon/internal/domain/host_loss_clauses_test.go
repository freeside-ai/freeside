package domain_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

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
