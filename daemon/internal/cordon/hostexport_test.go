package cordon

import "testing"

var testVerbs = map[string]func(args []string) int{}

func RegisterTestVerb(name string, verb func(args []string) int) { testVerbs[name] = verb }

const FixtureToken = fixtureToken

func PinnedConfig(t *testing.T) Config {
	t.Helper()
	cfg := testConfig(t)
	pinnedCLI(t, &cfg)
	return cfg
}

func WithHostFacts(b *Backend, facts HostFacts) {
	b.facts = func() (HostFacts, error) { return facts, nil }
}

func ExportRequestFor(runID string) ExportRequest { return exportRequest(runID) }

func Worktree(cfg Config, runID string) string { return layoutFor(cfg.RunsRoot, runID).worktree }

func Transcript(cfg Config, runID string) string { return layoutFor(cfg.RunsRoot, runID).transcript }

func RunDir(cfg Config, runID string) string { return layoutFor(cfg.RunsRoot, runID).dir }

func ExportDir(cfg Config, runID string) string { return layoutFor(cfg.RunsRoot, runID).export }
