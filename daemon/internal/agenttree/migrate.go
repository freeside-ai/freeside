package agenttree

import (
	"slices"
	"strings"
)

func Migrate(old Files) (Files, error) {
	next := make(Files, len(old))
	for path, body := range old {
		if strings.HasPrefix(path, removedAgentsDir) || strings.HasPrefix(path, removedOffersDir) {
			continue
		}
		next[path] = body
	}
	if lock, ok := next[lockPath]; ok {
		next[lockPath] = dropRemovedLockLines(lock)
	}
	if _, err := Parse(next); err != nil {
		return nil, err
	}
	return next, nil
}

func dropRemovedLockLines(body []byte) []byte {
	var out []byte
	for line := range strings.Lines(string(body)) {
		fields := strings.Fields(line)
		if len(fields) > 0 && slices.Contains(removedLockKinds, fields[0]) {
			continue
		}
		out = append(out, line...)
	}
	return out
}
