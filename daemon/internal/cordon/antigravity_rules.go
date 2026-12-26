package cordon

import (
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

const launchTagDenial = "(deny file-read-metadata\n  (literal (param \"LAUNCH_TAG\")))\n"

var (
	antigravityRegistryRoots    = []string{".agents", ".agent", "_agents", "_agent"}
	antigravityConfigRoots      = append(append([]string{}, antigravityRegistryRoots...), ".gemini")
	antigravityInstructionNames = []string{"GEMINI.md", "AGENTS.md"}
)

type antigravityPaths struct {
	program, home string
}

func (p antigravityPaths) token() string { return filepath.Join(p.home, antigravityTokenFile) }

func (p antigravityPaths) rules(base []byte, l layout) []byte {
	if bytes.Count(base, []byte(launchTagDenial)) != 1 || !bytes.HasSuffix(base, []byte(launchTagDenial)) {
		panic("cordon: the rule file must end with the launch tag's denial")
	}
	const read = "file-read* file-read-data file-read-xattr"
	program, token := sbString(p.program), sbString(p.token())
	var b strings.Builder
	fmt.Fprintf(&b, "(allow %s (literal %s))\n", read, program)
	fmt.Fprintf(&b, "(deny process-exec* (literal %s))\n", program)
	fmt.Fprintf(&b, "(allow process-exec*\n  (require-all (literal %s) (process-path %s)))\n", program, sbString(sandboxExec))
	fmt.Fprintf(&b, "(allow %s\n  (require-all (literal %s) (process-path %s)))\n", read, token, program)
	b.WriteString("(deny file-write* file-write-unlink")
	for _, path := range []string{
		l.agyHome, l.agyGemini, l.agyGemini + "/" + antigravityCLIDir,
		l.agyGemini + "/" + antigravityTokenFile, l.agyGemini + "/" + antigravitySettingsFile,
	} {
		fmt.Fprintf(&b, "\n  (literal %s)", sbString(path))
	}
	fmt.Fprintf(&b, "\n  (subpath %s))\n", sbString(l.agyGemini+"/"+antigravityConfigDir))
	b.WriteString("(deny file-read* file-read-data file-read-xattr file-write* file-write-unlink")
	for _, dir := range append([]string{l.runRoot}, dirsFrom(l.given)...) {
		fmt.Fprintf(&b, "\n  (regex %s)", sbString(governingPaths(dir)))
	}
	b.WriteString(")\n\n")
	return beforeLaunchTagDenial(base, b.String())
}

func (p antigravityPaths) writerRules(base []byte, l layout) []byte {
	return beforeLaunchTagDenial(p.rules(base, l), fmt.Sprintf(
		"(deny file-write* file-write-unlink\n  (regex %s)\n  (regex %s))\n\n",
		sbString(namedPaths(l.worktree, "", antigravityConfigRoots)),
		sbString(namedPaths(l.worktree, "(.*/)?", antigravityInstructionNames))))
}

func beforeLaunchTagDenial(base []byte, added string) []byte {
	return bytes.Replace(base, []byte(launchTagDenial), []byte(added+launchTagDenial), 1)
}

func dirsFrom(dir string) []string {
	dirs := []string{dir}
	for dir != filepath.Dir(dir) {
		dir = filepath.Dir(dir)
		dirs = append(dirs, dir)
	}
	return dirs
}

func governingPaths(dir string) string {
	return namedPaths(dir, "", append(append([]string{}, antigravityConfigRoots...), antigravityInstructionNames...))
}

func namedPaths(dir, below string, names []string) string {
	patterns := make([]string, len(names))
	for i, name := range names {
		patterns[i] = foldedPattern(name)
	}
	return "^" + regexp.QuoteMeta(strings.TrimSuffix(dir, "/")) + "/" + below + "(" + strings.Join(patterns, "|") + ")(/|$)"
}

func foldedPattern(name string) string {
	var b strings.Builder
	for _, r := range name {
		folded := []string{regexp.QuoteMeta(string(r))}
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			folded = append(folded, string(f))
		}
		if len(folded) == 1 {
			b.WriteString(folded[0])
			continue
		}
		b.WriteString("(" + strings.Join(folded, "|") + ")")
	}
	return b.String()
}
