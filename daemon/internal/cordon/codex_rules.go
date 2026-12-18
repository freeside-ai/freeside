package cordon

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
)

var codexHomeGuarded = []string{"auth.json", "AGENTS.md", "AGENTS.override.md", "config.toml", "hooks.json"}

var codexHomeGuardedTrees = []string{"skills", "rules", "plugins", "hooks"}

func codexRules(base []byte, program string, l layout) []byte {
	if bytes.Count(base, []byte(launchTagDenial)) != 1 || !bytes.HasSuffix(base, []byte(launchTagDenial)) {
		panic("cordon: the rule file must end with the launch tag's denial")
	}
	const read = "file-read* file-read-data file-read-xattr"
	var b strings.Builder
	fmt.Fprintf(&b, "(deny %s (literal %s))\n", read, sbString(l.codexAuth))
	b.WriteString("(deny file-write* file-write-unlink")
	guarded := append(dirsFrom(program), l.codexAuth, l.codexCatalog, l.codexHome)
	for _, name := range codexHomeGuarded {
		guarded = append(guarded, filepath.Join(l.codexHome, name))
	}
	for _, path := range guarded {
		fmt.Fprintf(&b, "\n  (literal %s)", sbString(path))
	}
	for _, name := range codexHomeGuardedTrees {
		fmt.Fprintf(&b, "\n  (subpath %s)", sbString(filepath.Join(l.codexHome, name)))
	}
	b.WriteString(")\n\n")
	return bytes.Replace(base, []byte(launchTagDenial), []byte(b.String()+launchTagDenial), 1)
}
