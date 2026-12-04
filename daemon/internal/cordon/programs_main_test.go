package cordon

import "github.com/freeside-ai/freeside/daemon/internal/domain"

// askNoPrograms has every backend a test builds ask no program a run can
// start, so a launch's questions depend on no approval the test's host holds
// and no agent CLI it has. A test that asks names its programs (b.programs).
// TestMain calls it first, before it runs a test or dispatches this binary
// to a role a test re-executes it as, such as the daemon stand-in.
func askNoPrograms() {
	programsFor = func(Config, domain.RunnerBackendClass) []string { return nil }
}
