package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestAdmissionReadsANamedHostsConfigurationAgainOnEachCall(t *testing.T) {
	t.Parallel()
	named := domain.ExecutionHostID("studio")
	namedNow := domain.Digest("sha256:first")
	e := &Engine{admission: &admitter{}}
	if err := WithHostConfigurations(func(domain.ExecutionHostID, domain.RunnerBackendClass) domain.Digest {
		return namedNow
	})(e); err != nil {
		t.Fatal(err)
	}
	class := string(domain.BackendCordonedHostProcess)
	if got := e.admission.runningConfigurationDigest(named, class, nil); got != "sha256:first" {
		t.Fatalf("first read = %q, want sha256:first", got)
	}
	namedNow = "sha256:renamed"
	if got := e.admission.runningConfigurationDigest(named, class, nil); got != "sha256:renamed" {
		t.Fatalf("read after the host named another configuration = %q, want sha256:renamed", got)
	}
}
