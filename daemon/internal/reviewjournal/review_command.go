package reviewjournal

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)

const (
	CodexHomeTarget        = "/var/lib/freeside/codex-home"
	CodexAuthFileTarget    = CodexHomeTarget + "/auth.json"
	CodexInstructionTarget = CodexHomeTarget + "/AGENTS.md"

	CodexReviewSnapshotTarget      = "/var/lib/freeside/codex-snapshot"
	CodexReviewSnapshotAuthName    = "auth.json"
	CodexReviewSnapshotInstrName   = "AGENTS.md"
	CodexReviewSnapshotAuthSource  = CodexReviewSnapshotTarget + "/" + CodexReviewSnapshotAuthName
	CodexReviewSnapshotInstrSource = CodexReviewSnapshotTarget + "/" + CodexReviewSnapshotInstrName

	CodexReviewOutputDir  = "/freeside-review-output"
	CodexReviewResultPath = CodexReviewOutputDir + "/result.json"
	CodexReviewEventsPath = CodexReviewOutputDir + "/events.jsonl"
	CodexReviewStatusPath = CodexReviewOutputDir + "/status"
	CodexReviewSchemaPath = CodexReviewOutputDir + "/schema.json"

	ClaudeReviewConfigTarget = "/var/lib/freeside/claude-review-config"
	ClaudeReviewHome         = "/var/lib/freeside/claude-review-home"

	ClaudeReviewSnapshotTokenName = "token"
	ClaudeReviewSnapshotInstrName = "CLAUDE.md"

	ClaudeReviewSnapshotTokenSource = CodexReviewSnapshotTarget + "/" + ClaudeReviewSnapshotTokenName
	ClaudeReviewSnapshotInstrSource = CodexReviewSnapshotTarget + "/" + ClaudeReviewSnapshotInstrName

	claudeReviewStderrPath = CodexReviewOutputDir + "/stderr.log"

	ClaudeReviewSingleTerminalAnswer = `[inputs | select(.type == "result")] | if length == 1 then .[0].structured_output else empty end`
)

func CodexReviewCommand(workspaceTarget, model, reasoningEffort, prompt, baseSHA, headSHA string) []string {
	schema := ReviewFindingsJSONSchema
	command := "set -e; mkdir -p " + shellQuote(CodexHomeTarget) + "; " +
		"ln -s " + shellQuote(CodexReviewSnapshotAuthSource) + " " + shellQuote(CodexAuthFileTarget) + "; " +
		"ln -s " + shellQuote(CodexReviewSnapshotInstrSource) + " " + shellQuote(CodexInstructionTarget) + "; " +
		"mkdir -p " + shellQuote(CodexReviewOutputDir) + "; " +
		"printf '%s' " + shellQuote(schema) + " > " + shellQuote(CodexReviewSchemaPath) + "; " +
		"set +e; ( " + CodexReviewAccessCommand(workspaceTarget, baseSHA, headSHA) +
		" || exit " + strconv.Itoa(CodexReviewAccessFailureExitStatus) + "; " +
		"codex exec --json --ephemeral --skip-git-repo-check -s read-only -C " + shellQuote(workspaceTarget) +
		" -m " + shellQuote(model) + " -c " + shellQuote("model_reasoning_effort=\""+reasoningEffort+"\"") +
		" -c project_doc_max_bytes=0 --ignore-user-config --ignore-rules" +
		" --disable apps -c " + shellQuote("web_search=\"disabled\"") +
		" --output-schema " + shellQuote(CodexReviewSchemaPath) +
		" --output-last-message " + shellQuote(CodexReviewResultPath) +
		" -- \"$1\" ) > " + shellQuote(CodexReviewEventsPath) + " 2>&1; " +
		"review_status=$?; printf '%s\\n' \"$review_status\" > " + shellQuote(CodexReviewStatusPath) +
		"; exit \"$review_status\""
	return []string{"sh", "-c", command, "freeside-codex-review", prompt}
}

func CodexReviewAccessCommand(workspace, base, head string) string {
	cwd, _ := json.Marshal((&url.URL{Scheme: "file", Path: workspace}).String())
	state := `{"permissionProfile":{"type":"managed","file_system":{"type":"restricted","entries":[{"path":{"type":"special","value":{"kind":"root"}},"access":"read"}]},"network":"restricted"},"codexLinuxSandboxExe":null,"sandboxCwd":` + string(cwd) + `,"useLegacyLandlock":false}`
	return "codex sandbox --sandbox-state-json " + shellQuote(state) + " -- sh -c " +
		shellQuote(codexReviewAccessProbe(workspace, base, head))
}

func codexReviewAccessProbe(workspace, base, head string) string {
	probe := "set -eu; " +
		"test \"$(pwd -P)\" = " + shellQuote(workspace) + "; " +
		"test \"$(git rev-parse --show-toplevel)\" = " + shellQuote(workspace) + "; " +
		"test \"$(git rev-parse HEAD)\" = " + shellQuote(head) + "; "
	for _, object := range []string{base, head} {
		probe += "git cat-file -e " + shellQuote(object+"^{commit}") + "; "
	}
	probe += "git --no-pager diff --no-ext-diff --no-textconv " + shellQuote(base) + " " + shellQuote(head) + " -- >/dev/null; " +
		"printf 'freeside-review-access-v1 base=%s head=%s cwd=%s\\n' " +
		shellQuote(base) + " " + shellQuote(head) + " \"$(pwd -P)\""
	return probe
}

func ClaudeReviewCommand(workspaceTarget, model, reasoningEffort, prompt string) []string {
	command := "set -e; mkdir -p " + shellQuote(ClaudeReviewHome) + "; " +
		"mkdir -p " + shellQuote(ClaudeReviewConfigTarget) + "; " +
		"mkdir -p " + shellQuote(CodexReviewOutputDir) + "; " +
		"cd " + shellQuote(workspaceTarget) + "; " +
		"set +e; token=\"$(cat " + shellQuote(ClaudeReviewSnapshotTokenSource) + ")\"; " +
		"CLAUDE_CODE_OAUTH_TOKEN=\"$token\" claude -p \"$1\"" +
		" --output-format stream-json --verbose" +
		" --json-schema " + shellQuote(ReviewFindingsJSONSchema) +
		" --model " + shellQuote(model) +
		" --effort " + shellQuote(reasoningEffort) +
		" --no-session-persistence" +
		" --append-system-prompt-file " + shellQuote(ClaudeReviewSnapshotInstrSource) +
		" --safe-mode" +
		" --dangerously-skip-permissions" +
		" --allowedTools Read Grep Glob" +
		" > " + shellQuote(CodexReviewEventsPath) + " 2> " + shellQuote(claudeReviewStderrPath) + "; " +
		"review_status=$?; unset token; " +
		"jq -n -e " + shellQuote(ClaudeReviewSingleTerminalAnswer) + " " + shellQuote(CodexReviewEventsPath) +
		" > " + shellQuote(CodexReviewResultPath) + " 2>/dev/null; " +
		"cat " + shellQuote(claudeReviewStderrPath) + " >> " + shellQuote(CodexReviewEventsPath) + "; " +
		"rm -f " + shellQuote(claudeReviewStderrPath) + "; " +
		"printf '%s\\n' \"$review_status\" > " + shellQuote(CodexReviewStatusPath) +
		"; exit \"$review_status\""
	return []string{"sh", "-c", command, "freeside-claude-review", prompt}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
