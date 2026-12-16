package cordon

import (
	_ "embed"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

//go:embed rules.sb
var ruleTemplate string

const renderMarker = ";; @rendered\n"

const (
	ControlSocketParent = "/tmp"
	ControlSocketPrefix = "freeside-pairing-"
)

var controlSocketPattern = "^(/private)?" + regexp.QuoteMeta(ControlSocketParent+"/"+ControlSocketPrefix)

const simulatorDenial = "  (global-name-prefix \"com.apple.CoreSimulator.\")\n"

func classTemplate(class domain.RunnerBackendClass) (string, error) {
	switch class {
	case domain.BackendCordonedHostProcess, domain.BackendUncordonedDesktopHostProcess:
		return ruleTemplate, nil
	case domain.BackendUncordonedSimulatorHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess:
		if strings.Count(ruleTemplate, simulatorDenial) != 1 {
			panic("cordon: rules.sb must hold the Simulator denial exactly once")
		}
		return strings.Replace(ruleTemplate, simulatorDenial, "", 1), nil
	case domain.BackendFreshVMReadOnlyVolumeHandoff, domain.BackendCredentialFreeHostVerification:
	}
	return "", fmt.Errorf("runner class %q does not run under the cordon", class)
}

func RenderRules(cfg Config, class domain.RunnerBackendClass) ([]byte, error) {
	return renderRules(cfg, class, "")
}

func renderRules(cfg Config, class domain.RunnerBackendClass, launcher string) ([]byte, error) {
	template, err := classTemplate(class)
	if err != nil {
		return nil, err
	}
	head, tail, ok := strings.Cut(template, renderMarker)
	if !ok || strings.Contains(tail, renderMarker) {
		panic("cordon: rules.sb must hold the render marker exactly once")
	}
	var b strings.Builder
	b.WriteString(head)
	b.WriteString(";; The directories above every denied path, and each configured root\n")
	b.WriteString(";; itself (renameGuards). A rename names only its two paths, so renaming\n")
	b.WriteString(";; one of these would bring a denied path out under another name. A literal\n")
	b.WriteString(";; denies the directory's own rename, mode, and ACL; its entries stay open.\n")
	b.WriteString("(deny file-write*")
	for _, dir := range renameGuards(cfg, launcher) {
		fmt.Fprintf(&b, "\n  (literal %s)", sbString(dir))
	}
	b.WriteString(")\n\n")
	b.WriteString(";; The configured protected roots (Config.ProtectedRoots), sorted. Metadata\n")
	b.WriteString(";; stays readable; contents, writes, and Unix-socket connects are denied.\n")
	for _, root := range cfg.ProtectedRoots {
		quoted := sbString(root)
		fmt.Fprintf(&b, "(deny file-read-data file-read-xattr file-write*\n  (subpath %s))\n", quoted)
		fmt.Fprintf(&b, "(deny network-outbound\n  (remote unix-socket (subpath %s)))\n", quoted)
	}
	b.WriteString("\n;; Every daemon's control socket (ControlSocketParent, ControlSocketPrefix),\n")
	b.WriteString(";; which sits outside the protected roots and answers any caller on the\n")
	b.WriteString(";; account as the operator. Writes are denied too, so a run can't rename\n")
	b.WriteString(";; the directory to a path it may connect to, or replace the socket with\n")
	b.WriteString(";; its own. Either rule refuses a hard link to the socket: the sandbox\n")
	b.WriteString(";; refuses a link whose new name it would treat differently.\n")
	quoted := sbString(controlSocketPattern)
	fmt.Fprintf(&b, "(deny network-outbound\n  (remote unix-socket (regex %s)))\n", quoted)
	fmt.Fprintf(&b, "(deny file-write*\n  (regex %s))\n", quoted)
	if len(cfg.ReservedPorts) > 0 {
		b.WriteString("\n;; The ports verification reserves (Config.ReservedPorts), sorted. A filter\n")
		b.WriteString(";; takes one port, so a list can't be a parameter.\n(deny network-bind")
		for _, port := range cfg.ReservedPorts {
			fmt.Fprintf(&b, "\n  (local ip \"localhost:%d\")", port)
		}
		b.WriteString(")\n")
	}
	if cfg.agentSource != "" && cfg.AgentCLI == retainedClaudePath(filepath.Dir(cfg.RunsRoot), cfg.AgentCLISHA256, cfg.agentBundled) {
		fmt.Fprintf(&b, "(allow file-read* file-read-data file-read-xattr (literal %s))\n", sbString(cfg.AgentCLI))
	}
	if cfg.codexSource != "" && cfg.CodexCLI == retainedCodexPath(filepath.Dir(cfg.RunsRoot), cfg.CodexCLISHA256) {
		fmt.Fprintf(&b, "(allow file-read-data file-read-xattr (literal %s))\n", sbString(cfg.CodexCLI))
	}
	if launcher != "" {
		b.WriteString("\n;; The program whose approvals the run is kept from. A run can't start,\n")
		b.WriteString(";; read, copy, link, or replace it.\n")
		fmt.Fprintf(&b, "(deny process-exec* file-read-data file-write*\n  (literal %s))\n", sbString(launcher))
	}
	b.WriteString(tail)
	return []byte(b.String()), nil
}

var homePath = regexp.MustCompile(`\(param "HOME(?:_RE)?"\) "(/[^"]+)"`)

func renameGuards(cfg Config, launcher string) []string {
	guarded := map[string]bool{}
	above := func(path string) {
		for dir := filepath.Dir(path); dir != "/"; dir = filepath.Dir(dir) {
			guarded[dir] = true
		}
	}
	for _, m := range homePath.FindAllStringSubmatch(ruleTemplate, -1) {
		above(cfg.Home + m[1])
	}
	for _, path := range append([]string{cfg.Home, cfg.OwnerClaudeConfig, cfg.Projects, cfg.UserTemp, cfg.UserCache}, cfg.ProtectedRoots...) {
		guarded[path] = true
		above(path)
	}
	if launcher != "" {
		above(launcher)
	}
	return slices.Sorted(maps.Keys(guarded))
}

func sbString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func sandboxParams(cfg Config, runRoot, given, tag string) []string {
	params := []struct{ name, value string }{
		{"HOME", cfg.Home},
		{"HOME_RE", regexp.QuoteMeta(cfg.Home)},
		{"OWNER_CLAUDE_CONFIG", cfg.OwnerClaudeConfig},
		{"PROJECTS_RE", regexp.QuoteMeta(cfg.Projects)},
		{"USER_TEMP_RE", regexp.QuoteMeta(cfg.UserTemp)},
		{"USER_CACHE_RE", regexp.QuoteMeta(cfg.UserCache)},
		{"RUN_ROOT", runRoot},
		{"GIVEN_ROOT", given},
		{"LAUNCH_TAG", tag},
	}
	args := make([]string, 0, 2*len(params))
	for _, p := range params {
		args = append(args, "-D", p.name+"="+p.value)
	}
	return args
}
