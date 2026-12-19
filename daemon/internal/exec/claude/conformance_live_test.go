package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward/claudetest"
)

func TestLiveClaudeAdapterConformance(t *testing.T) {
	if os.Getenv("FREESIDE_WARD_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_WARD_LIVE_TEST=1, FREESIDE_WARD_CLAUDE_AGENT_IMAGE, FREESIDE_WARD_EXPORTER_IMAGE, and CLAUDE_CODE_OAUTH_TOKEN; see daemon/README.md")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	launch := newLiveClaudeLaunch(ctx, t)
	result := launch.run(ctx, t)
	defer func() { _ = os.RemoveAll(result.ExportDir) }()
	task, id := launch.task, launch.id
	observed, err := JudgeConformance(result, task, id, []string{"api.anthropic.com:443"})
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := agentbaseline.ClaudeWardAdapter()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(observed, adapter.LaunchCapabilities) {
		for _, entry := range result.Evidence.Entries {
			if entry.Label != "agent-transcript" {
				continue
			}
			body, readErr := conformanceBlob(result.ExportDir, export.EvidenceBlobsDirname, entry.Digest, entry.Size)
			if readErr != nil {
				t.Fatal(readErr)
			}
			for _, line := range bytes.Split(body, []byte("\n")) {
				var record map[string]json.RawMessage
				if json.Unmarshal(line, &record) != nil || string(record["type"]) != `"system"` || string(record["subtype"]) != `"init"` {
					continue
				}
				var keys []string
				for key := range record {
					keys = append(keys, key)
				}
				slices.Sort(keys)
				var session string
				_ = json.Unmarshal(record["session_id"], &session)
				var servers, plugins []json.RawMessage
				serverErr, pluginErr := json.Unmarshal(record["mcp_servers"], &servers), json.Unmarshal(record["plugins"], &plugins)
				t.Logf("init keys=%v; session matches=%t; MCP array=%t count=%d; plugin array=%t count=%d", keys, session == sessionIDFor(id), serverErr == nil && servers != nil, len(servers), pluginErr == nil && plugins != nil, len(plugins))
			}
		}
		t.Fatalf("observed %v, require %v", observed, adapter.LaunchCapabilities)
	}
}

type liveClaudeLaunch struct {
	fixture *claudetest.Fixture
	spec    runnerio.HandoffSpec
	task    ConformanceTask
	id      domain.InvocationID
}

func newLiveClaudeLaunch(ctx context.Context, t *testing.T) liveClaudeLaunch {
	t.Helper()
	image, exporter := os.Getenv("FREESIDE_WARD_CLAUDE_AGENT_IMAGE"), os.Getenv("FREESIDE_WARD_EXPORTER_IMAGE")
	if !strings.Contains(image, "@sha256:") || !strings.Contains(exporter, "@sha256:") {
		t.Fatal("both live-test images must be digest pinned")
	}
	token, err := runnerio.NewSetupToken([]byte(os.Getenv(tokenEnv)))
	if err != nil {
		t.Fatal("CLAUDE_CODE_OAUTH_TOKEN must contain a setup token")
	}
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	seedRoot := t.TempDir()
	fixture := claudetest.New(ctx, t, st, seedRoot, image, exporter, token)
	seed, err := os.MkdirTemp(seedRoot, "task-")
	if err != nil {
		t.Fatal(err)
	}
	task, err := NewConformanceTask(ctx, seed, domain.BaseRevision{
		Repo: "freeside-ai/conformance", RepositoryID: 1, BaseRef: "refs/heads/main",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := domain.InvocationID(fixture.Volume)
	spec, err := ConformanceHandoff(ctx, ConformanceInput{
		Task: task, InvocationID: id, Image: domain.ImageRef(image), Identity: "live-claude", Volumes: fixture.Volumes,
		RouteModelID: "claude-sonnet-4-6", NativeEffort: "low",
	})
	if err != nil {
		t.Fatal(err)
	}
	return liveClaudeLaunch{
		fixture: fixture, spec: spec, task: task, id: id,
	}
}

func (l liveClaudeLaunch) run(ctx context.Context, t *testing.T) *runnerio.HandoffResult {
	t.Helper()
	result, err := l.fixture.Handoff(ctx, l.spec)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
