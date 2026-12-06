//go:build darwin && cgo

package cordon

import "testing"

func HostConfig(t *testing.T) Config {
	t.Helper()
	return newHostFixture(t).cfg
}

func SuiteConfig(t *testing.T) Config {
	t.Helper()
	return suiteFixture(t)
}

func HostSuite(t *testing.T, b *Backend, opts ...SuiteOption) *Suite {
	t.Helper()
	s := testSuite(t, b, opts...)
	s.outside = &fakeOutside{}
	return s
}

const FixtureAgentArg = fakeAgentArg

func HostRequest(runID, prompt string, args ...string) LaunchRequest {
	return hostRequest(runID, prompt, args...)
}

func HostCheck(cfg Config, runID string, args ...string) CheckRequest {
	return hostCheck(cfg, runID, args...)
}

func GitSeeder(base string) Seeder { return gitSeeder{base: base} }

func Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return mustGit(t, dir, args...)
}

func ProcessLive(t *testing.T, pid int) bool {
	t.Helper()
	return processLive(t, pid)
}
