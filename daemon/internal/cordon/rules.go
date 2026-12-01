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

// renderMarker is the line in rules.sb where the list-valued blocks go.
const renderMarker = ";; @rendered\n"

// ControlSocketParent and ControlSocketPrefix name where a daemon serves its
// control socket: in a fresh directory under ControlSocketParent whose name
// starts with ControlSocketPrefix (os.MkdirTemp). The socket sits outside
// every protected root because a path under a state root can exceed
// macOS's 104-byte limit on a Unix socket's address. The socket trusts any
// caller on the daemon's account, so every launch is denied connecting to a
// socket there and writing anything there, whichever instance made it
// (renderRules, #3832).
const (
	ControlSocketParent = "/tmp"
	ControlSocketPrefix = "freeside-pairing-"
)

// controlSocketPattern matches every path under a control socket directory,
// by /tmp and by the /private/tmp it links to: Seatbelt matches resolved
// paths, and a caller may name either.
var controlSocketPattern = "^(/private)?" + regexp.QuoteMeta(ControlSocketParent+"/"+ControlSocketPrefix)

// simulatorDenial is the line of rules.sb a Simulator launch runs without:
// the one that keeps every cordoned launch from a Simulator device. The
// container runtime's service shares the rule and stays denied.
const simulatorDenial = "  (global-name-prefix \"com.apple.CoreSimulator.\")\n"

// classTemplate is class's rule file before it is rendered: rules.sb for the
// cordoned class and the desktop one, and rules.sb without simulatorDenial
// for the two classes that may use the Simulator. No rule can grant or deny
// desktop control, which the approvals a run is charged to decide
// (hostfacts.go), so a desktop class keeps the rules of the class it would
// otherwise be. What keeps an approved launcher's approvals from a cordoned
// run is how the run is started (approvals.go); its rules only keep it from
// the launcher's own program (renderRules).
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

// RenderRules returns the rule file a launch of class under cfg runs: the
// class's rules with the configuration's rename guards and list-valued inputs
// rendered in at the marker, in a fixed order. The per-launch paths stay -D
// parameters (sandboxParams), so two launches of one class under one
// configuration run identical bytes and one digest names them.
func RenderRules(cfg Config, class domain.RunnerBackendClass) ([]byte, error) {
	return renderRules(cfg, class, "")
}

// renderRules is RenderRules, and with a launcher, the symlink-free path of an
// approved program, the rules that keep a run from that program. macOS charges
// an approval to a program by its path, so a run that could start this one, or
// put it somewhere else under its own file, would hold what it holds.
//
// Tier A: without these rules a run started without the launcher's approvals
// takes them back by starting the launcher.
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
	if launcher != "" {
		b.WriteString("\n;; The program whose approvals the run is kept from. A run can't start,\n")
		b.WriteString(";; read, copy, link, or replace it.\n")
		fmt.Fprintf(&b, "(deny process-exec* file-read-data file-write*\n  (literal %s))\n", sbString(launcher))
	}
	b.WriteString(tail)
	return []byte(b.String()), nil
}

// homePath finds each HOME-relative path rules.sb denies.
var homePath = regexp.MustCompile(`\(param "HOME(?:_RE)?"\) "(/[^"]+)"`)

// renameGuards lists, sorted, every directory above a path the rules deny
// (rules.sb's HOME-relative paths and the configured paths), up to but not
// including /, and the configured paths themselves, which are the bases of
// the regex denials. The HOME-relative paths are read from rules.sb, so a
// denial added there is guarded without a second list to keep in step. A
// launcher's own directories are guarded too, when there is one.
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

// sbString quotes s as a Seatbelt string literal. Seatbelt's reader takes
// backslash escapes, so a backslash or a double quote in a path is escaped.
func sbString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// sandboxParams are the -D parameters a launch's rule file reads: the
// configuration's single-valued inputs and the launch's two paths. A value
// that goes into a regex is quoted, so a home such as /Users/first.last
// matches only itself.
func sandboxParams(cfg Config, runRoot, tag string) []string {
	params := []struct{ name, value string }{
		{"HOME", cfg.Home},
		{"HOME_RE", regexp.QuoteMeta(cfg.Home)},
		{"OWNER_CLAUDE_CONFIG", cfg.OwnerClaudeConfig},
		{"PROJECTS_RE", regexp.QuoteMeta(cfg.Projects)},
		{"USER_TEMP_RE", regexp.QuoteMeta(cfg.UserTemp)},
		{"USER_CACHE_RE", regexp.QuoteMeta(cfg.UserCache)},
		{"RUN_ROOT", runRoot},
		{"LAUNCH_TAG", tag},
	}
	args := make([]string, 0, 2*len(params))
	for _, p := range params {
		args = append(args, "-D", p.name+"="+p.value)
	}
	return args
}
