package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	agentBaseBumpScheduleID                  = domain.ScheduleID("schedule-agent-base-bump")
	agentBaseBumpInterval                    = 7 * 24 * time.Hour
	claudeCodeLatestURL                      = "https://registry.npmjs.org/@anthropic-ai/claude-code/latest"
	maxNPMDocumentBytes     strictjson.Limit = 4 << 20
)

func agentBaseSourceSetting(st *store.Store) func(context.Context) (*domain.AgentBaseSettings, error) {
	return func(ctx context.Context) (*domain.AgentBaseSettings, error) {
		var record domain.InstanceSettingsRecord
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			record, err = tx.InstanceSettingsRecord(ctx)
			return err
		}); err != nil {
			return nil, err
		}
		source, err := record.AgentBase()
		if err != nil || source == nil {
			return nil, err
		}
		if err := CheckInstanceSettingsSection(
			domain.InstanceSettings{AgentBase: source}, domain.InstanceSectionAgentBase,
		); err != nil {
			return nil, err
		}
		return source, nil
	}
}

func agentBaseSourceFor(
	cfg ClaudeDriverConfig, repositoryID int64, source func(context.Context) (*domain.AgentBaseSettings, error),
) func(context.Context) (*domain.AgentBaseSettings, error) {
	return func(ctx context.Context) (*domain.AgentBaseSettings, error) {
		settings, err := source(ctx)
		if err != nil || settings == nil || settings.RepositoryID == repositoryID {
			return settings, err
		}
		if _, served := cfg.servedRepository(settings.RepositoryID); served {
			return nil, nil
		}
		return settings, nil
	}
}

var claudeRelease = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func newerClaudeRelease(candidate, current string) bool {
	a, b := claudeRelease.FindStringSubmatch(candidate), claudeRelease.FindStringSubmatch(current)
	if a == nil || b == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return false
}

func readLatestClaudeCode(ctx context.Context, client *http.Client, url string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("read the latest Claude Code release: %w", err)
	}
	defer response.Body.Close() //nolint:errcheck // read-only body
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("read the latest Claude Code release: registry answered %s", response.Status)
	}
	var document struct {
		Version string `json:"version"`
	}
	if err := strictjson.DecodeReaderAllowingUnknownFields(
		response.Body, &document, strictjson.RejectInvalidUTF8, maxNPMDocumentBytes,
	); err != nil {
		return "", fmt.Errorf("read the latest Claude Code release: %w", err)
	}
	if !claudeRelease.MatchString(document.Version) {
		return "", fmt.Errorf("read the latest Claude Code release: the registry named %q, not a plain release",
			boundedVersionText(document.Version))
	}
	return document.Version, nil
}

func boundedVersionText(version string) string {
	const limit = 64
	if len(version) > limit {
		return version[:limit] + "…"
	}
	return version
}

type agentBaseBump struct {
	store        *store.Store
	attention    *signet.Service
	project      domain.ProjectID
	authority    engine.ProjectAuthoritySource
	source       func(context.Context) (*domain.AgentBaseSettings, error)
	repository   string
	repositoryID int64
	pinned       string
	tipPinned    func() string
	latest       func(context.Context) (string, error)
	logger       *slog.Logger
}

func (b *agentBaseBump) handle(ctx context.Context, occurrence domain.ScheduleEvent) error {
	source, err := b.source(ctx)
	if err != nil {
		return fmt.Errorf("read the agent_base setting: %w", err)
	}
	if source == nil || source.RepositoryID != b.repositoryID || source.Repository != b.repository {
		b.logger.Info("agent base bump: the agent_base setting does not name this repository; opened no task")
		return nil
	}
	var authority engine.ProjectAuthority
	if err := b.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		authority, err = b.authority(ctx, tx, b.project)
		return err
	}); err != nil {
		return fmt.Errorf("read project %s's authority: %w", b.project, err)
	}
	if authority.WriterClass != nil && *authority.WriterClass != domain.BackendCordonedHostProcess {
		b.logger.Warn("agent base bump: the project's writers do not run cordoned, so a bump writer could not reach the npm registry; opened no task",
			"project", b.project, "writer_class", *authority.WriterClass)
		return nil
	}
	tip := b.tipPinned()
	if !claudeRelease.MatchString(tip) {
		b.logger.Info("agent base bump: upkeep has read no release pinned at the tip; opened no task", "tip", tip)
		return nil
	}
	latest, err := b.latest(ctx)
	if err != nil {
		return err
	}
	current := b.pinned
	if newerClaudeRelease(tip, current) {
		current = tip
	}
	if !newerClaudeRelease(latest, current) {
		b.logger.Info("agent base bump: the pinned Claude Code release is current", "release", current)
		return nil
	}
	submission, err := b.attention.SubmitAgentBaseBumpTask(ctx, b.project, occurrence)
	if err != nil {
		return fmt.Errorf("submit the agent base bump task: %w", err)
	}
	b.logger.Info("agent base bump: a newer Claude Code release exists",
		"release", latest, "pinned", current, "task", submission.TaskID)
	return nil
}

type agentBaseBumps []*agentBaseBump

func (b agentBaseBumps) handle(ctx context.Context, occurrence domain.ScheduleEvent) error {
	var failed []error
	for _, bump := range b {
		if err := bump.handle(ctx, occurrence); err != nil {
			failed = append(failed, fmt.Errorf("repository %s: %w", bump.repository, err))
		}
	}
	return errors.Join(failed...)
}

func composeAgentBaseBumps(
	st *store.Store, attention *signet.Service, cfg ClaudeStartupConfig, wiring *ClaudeComposition,
	upkeeps imageUpkeeps,
) agentBaseBumps {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	client := &http.Client{Timeout: time.Minute}
	var bumps agentBaseBumps
	for _, served := range upkeeps {
		project, ok := ImageRepairProject(served.loop.Manual)
		if !ok {
			continue
		}
		bumps = append(bumps, &agentBaseBump{
			store: st, attention: attention, project: project, authority: wiring.projectAuthority,
			source: agentBaseSourceSetting(st), repository: served.loop.Repo, repositoryID: served.loop.RepositoryID,
			pinned: harnessBuildRelease(agentbaseline.ClaudeCodeHarnessBuild), tipPinned: served.upkeep.TipAgentBaseVersion,
			latest: func(ctx context.Context) (string, error) {
				return readLatestClaudeCode(ctx, client, claudeCodeLatestURL)
			},
			logger: logger.With("subsystem", "agent_base_bump", "repository", served.loop.Repo),
		})
	}
	return bumps
}

func harnessBuildRelease(harnessBuild string) string {
	release, _ := strings.CutPrefix(harnessBuild, "claude-code ")
	return release
}
