package cordon

import (
	"bufio"
	"io"
	"testing"
)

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

func FakeConfig(t *testing.T) Config { return testConfig(t) }

func FakeRequest(runID string) LaunchRequest { return request(runID) }

func ScriptedBackend(t *testing.T, cfg Config, cli func(stdin *bufio.Reader, stdout io.Writer) int) *Backend {
	return fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
		p.exit(cli(bufio.NewReader(spec.stdin), spec.stdout))
	}})
}
