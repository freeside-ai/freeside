package domain

import (
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const (
	imageUpkeepSubmissionPrefix   = "daemon:image-upkeep:"
	AgentBaseBumpSubmissionPrefix = "daemon:agent-base-bump:"
)

func IsImageUpkeepSubmission(commandID string) bool {
	return strings.HasPrefix(commandID, imageUpkeepSubmissionPrefix)
}

func AgentBaseBumpSubmissionIdentity(scheduleID ScheduleID, generation int64, nominalFireAt time.Time) string {
	return AgentBaseBumpSubmissionPrefix + string(scheduleID) + ":" +
		strconv.FormatInt(generation, 10) + ":" + strconv.FormatInt(nominalFireAt.UTC().UnixNano(), 10)
}

func ParseAgentBaseBumpSubmissionIdentity(commandID string) (
	scheduleID ScheduleID, generation int64, nominalFireAt time.Time, ok bool,
) {
	rest, found := strings.CutPrefix(commandID, AgentBaseBumpSubmissionPrefix)
	if !found {
		return "", 0, time.Time{}, false
	}
	nominalAt := strings.LastIndex(rest, ":")
	if nominalAt < 0 {
		return "", 0, time.Time{}, false
	}
	generationAt := strings.LastIndex(rest[:nominalAt], ":")
	if generationAt <= 0 {
		return "", 0, time.Time{}, false
	}
	generation, err := strconv.ParseInt(rest[generationAt+1:nominalAt], 10, 64)
	if err != nil {
		return "", 0, time.Time{}, false
	}
	nanos, err := strconv.ParseInt(rest[nominalAt+1:], 10, 64)
	if err != nil {
		return "", 0, time.Time{}, false
	}
	scheduleID = ScheduleID(rest[:generationAt])
	nominalFireAt = time.Unix(0, nanos).UTC()
	if AgentBaseBumpSubmissionIdentity(scheduleID, generation, nominalFireAt) != commandID {
		return "", 0, time.Time{}, false
	}
	return scheduleID, generation, nominalFireAt, true
}

const AgentBaseBumpTaskName = "Move the Claude agent base to the newest Claude Code release"

const agentBaseBumpTaskText = `# Move the Claude agent base to the newest Claude Code release

Freeside's daemon opened this task on its agent_base_bump schedule (plan
§5.7, Agent-base upkeep). Once it merges and the daemon running the merged
code is installed, the daemon builds and admits the new agent base and
rebuilds the project image on it.

## Steps

1. Find the newest published release of ` + "`@anthropic-ai/claude-code`" + `
   on the npm registry (` + "`npm view @anthropic-ai/claude-code version`" + `).
2. If ` + "`CLAUDE_CODE_VERSION`" + ` in ` + "`images/agent-claude/Containerfile`" + `
   already names that release, change nothing and report the task blocked:
   the pin is current, so there is nothing to publish.
3. Otherwise move the pin to that release in every place that holds it:
   - ` + "`CLAUDE_CODE_VERSION`" + ` in ` + "`images/agent-claude/Containerfile`" + `.
   - ` + "`ClaudeCodeHarnessBuild`" + ` in ` + "`daemon/internal/agentbaseline/fragments.go`" + `.
   - The Claude CLI row of the pinned-inputs table in
     ` + "`images/agent-claude/README.md`" + `.
4. Measure the new release's built-in plugins and set every one to false
   under ` + "`enabledPlugins`" + ` in ` + "`images/agent-claude/managed-settings.json`" + `.
   ` + "`TestHarnessBuildsMatchTheImagePins`" + ` and
   ` + "`TestClaudeImageDisablesEveryBuiltinPlugin`" + ` in
   ` + "`daemon/internal/agentbaseline/baseline_test.go`" + ` hold the pins and
   the plugin list together.
5. Run ` + "`bash scripts/check.sh daemon`" + ` and fix what it reports.

Change nothing else.
`

func AgentBaseBumpTaskSource() []byte {
	return []byte(agentBaseBumpTaskText)
}

func AgentBaseBumpSourceDigest() Digest {
	return Digest(contentaddr.Sum(AgentBaseBumpTaskSource()))
}
