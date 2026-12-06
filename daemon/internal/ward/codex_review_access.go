package ward

import (
	"encoding/json"
	"net/url"
)

const codexReviewAccessFailureExitStatus = 78

func codexReviewAccessCommand(workspace, base, head string) string {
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
