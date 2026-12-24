//go:build darwin && cgo

package cordon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func WithFixtureSignature(cfg Config) Config {
	cfg.agentSigned = func(path string) error {
		app, bundled := claudeBundle(path)
		if !bundled {
			return nil
		}
		contents := os.DirFS(filepath.Join(app, "Contents"))
		for _, name := range claudeBundleCompanions {
			data, err := fs.ReadFile(contents, name)
			if err != nil || string(data) != "signed" {
				return errors.New("invalid fixture signature")
			}
		}
		return nil
	}
	return cfg
}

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

func WithInputs(req LaunchRequest, bodies map[string]string, names ...string) LaunchRequest {
	return withInputs(req, bodies, names...)
}

func WithInputServedAs(req LaunchRequest, name, admitted, served string) LaunchRequest {
	f := inputFile(name, admitted)
	req.Inputs, req.InputBlobs = []runnerio.InputFile{f}, memoryBlobs{f.Digest: []byte(served)}
	return req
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

var (
	WriteCodexTurn     = writeCodexTurn
	CodexCommandOutput = codexCommandOutput
	CodexOfferedTools  = codexOfferedTools
	CodexApprovedTools = codexApprovedTools
)

func PinnedCodexConfig(t *testing.T) (cfg Config, model string) {
	t.Helper()
	f, model := pinnedCodexFixture(t)
	return f.cfg, model
}

func InertCodexSnapshot(t *testing.T) runnerio.CodexAccessSnapshot {
	t.Helper()
	body, _, err := inertCodexSnapshot(newNonce(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := runnerio.NewCodexAccessSnapshot(body)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func RelayCodexReviewTo(t *testing.T, b *Backend, runID, upstream string) {
	t.Helper()
	start := b.startSupervisor
	b.startSupervisor = func(spec supervisorSpec) (supervisorProcess, error) {
		if spec.argv[len(spec.argv)-1] != runID {
			return start(spec)
		}
		path := layoutFor(b.cfg.RunsRoot, runID).request
		var req supervisorRequest
		if err := readRecord(path, &req); err != nil {
			return nil, err
		}
		req.CodexRelay = &codexRelayRequest{Upstream: upstream}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
		if err := writeRecord(path, req); err != nil {
			return nil, err
		}
		return start(spec)
	}
}
