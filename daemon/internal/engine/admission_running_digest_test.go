package engine

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func admissionRunningDigestAdmitter(configuration HostConfiguration) *admitter {
	return &admitter{
		backendConfigurationDigest: "sha256:ward",
		cordons: map[domain.ExecutionHostID]hostCordon{
			domain.DaemonHostID: {configurationDigest: "sha256:daemon-cordon"},
		},
		hostConfiguration: configuration,
	}
}

func TestRunningConfigurationDigestBindsEachClassOnlyWhereItRuns(t *testing.T) {
	t.Parallel()
	named := domain.ExecutionHostID("named")
	configuration := func(host domain.ExecutionHostID, class domain.RunnerBackendClass) domain.Digest {
		if host == named || class != domain.BackendCordonedHostProcess {
			return domain.Digest("sha256:" + string(host) + "-" + string(class))
		}
		return ""
	}
	admission := admissionRunningDigestAdmitter(configuration)
	uncordoned := domain.BackendUncordonedSimulatorHostProcess
	cases := []struct {
		name  string
		host  domain.ExecutionHostID
		class domain.RunnerBackendClass
		want  domain.Digest
	}{
		{"the daemon's cordon binds its own digest", domain.DaemonHostID, domain.BackendCordonedHostProcess, "sha256:daemon-cordon"},
		{
			"an uncordoned class on a cordon's host binds the host configuration", domain.DaemonHostID, uncordoned,
			domain.Digest("sha256:" + string(domain.DaemonHostID) + "-" + string(uncordoned)),
		},
		{
			"a named host binds what its launcher named", named, domain.BackendCordonedHostProcess,
			domain.Digest("sha256:named-" + string(domain.BackendCordonedHostProcess)),
		},
		{"a host with no configuration binds nothing, never the ward's", "silent", domain.BackendCordonedHostProcess, ""},
		{"the ward binds its digest on the daemon's host", domain.DaemonHostID, domain.BackendFreshVMReadOnlyVolumeHandoff, "sha256:ward"},
		{"the ward binds nothing off the daemon's host", named, domain.BackendFreshVMReadOnlyVolumeHandoff, ""},
	}
	for _, c := range cases {
		if got := admission.runningConfigurationDigest(c.host, string(c.class), nil); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRunningConfigurationDigestWithNoHostConfigurationsBindsNothingOffTheCordon(t *testing.T) {
	t.Parallel()
	admission := admissionRunningDigestAdmitter(nil)
	if got := admission.runningConfigurationDigest("named", string(domain.BackendCordonedHostProcess), nil); got != "" {
		t.Errorf("named host with no host configurations = %q, want none", got)
	}
	delete(admission.cordons, domain.DaemonHostID)
	if got := admission.runningConfigurationDigest(domain.DaemonHostID, string(domain.BackendCordonedHostProcess), nil); got != "" {
		t.Errorf("cordoned class on the daemon's host with no cordon = %q, want none rather than the ward's", got)
	}
}
