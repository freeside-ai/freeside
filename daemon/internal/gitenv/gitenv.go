package gitenv

import (
	"os"
	"strings"
)

// Scrubbed returns the process environment without its GIT_* entries,
// keeping the other entries in order. Each call returns a fresh slice, so
// callers may append to it.
func Scrubbed() []string {
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			env = append(env, entry)
		}
	}
	return env
}
