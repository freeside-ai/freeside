package export

import (
	"bytes"
	"path"
	"slices"
	"strings"
)

const (
	maxIgnoreFileBytes = 64 << 10
	maxIgnoreRules     = 1000
	maxRuleSegments    = 64
)

type ignoreRule struct {
	negate   bool
	dirOnly  bool
	segments []string
}

type ignoreHint struct {
	rules map[string][]ignoreRule
	count int
	dirs  map[string]bool
}

func newIgnoreHint() *ignoreHint {
	return &ignoreHint{rules: map[string][]ignoreRule{}, dirs: map[string]bool{}}
}

func isIgnoreFile(p string) bool { return path.Base(p) == ".gitignore" }

func (h *ignoreHint) add(file string, content []byte) {
	dir := path.Dir(file)
	if dir == "." {
		dir = ""
	}
	for line := range bytes.SplitSeq(content, []byte("\n")) {
		if h.count >= maxIgnoreRules {
			return
		}
		if rule, ok := parseIgnoreLine(string(line)); ok {
			h.rules[dir] = append(h.rules[dir], rule)
			h.count++
		}
	}
}

func parseIgnoreLine(line string) (ignoreRule, bool) {
	line = strings.TrimSuffix(line, "\r")
	for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, "\\ ") {
		line = line[:len(line)-1]
	}
	if line == "" || strings.HasPrefix(line, "#") {
		return ignoreRule{}, false
	}
	var rule ignoreRule
	if strings.HasPrefix(line, "!") {
		rule.negate = true
		line = line[1:]
	} else if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
		line = line[1:]
	}
	if strings.HasSuffix(line, "/") {
		rule.dirOnly = true
		line = strings.TrimRight(line, "/")
	}
	anchored := strings.Contains(line, "/")
	line = strings.TrimPrefix(line, "/")
	if line == "" {
		return ignoreRule{}, false
	}
	rule.segments = strings.Split(line, "/")
	if !anchored {
		rule.segments = append([]string{"**"}, rule.segments...)
	}
	if len(rule.segments) > maxRuleSegments {
		return ignoreRule{}, false
	}
	for i, seg := range rule.segments {
		rule.segments[i] = caretNegation(seg)
	}
	return rule, true
}

func caretNegation(seg string) string {
	if !strings.Contains(seg, "[!") {
		return seg
	}
	b := []byte(seg)
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '\\':
			i++
		case b[i] == '[' && i+1 < len(b) && b[i+1] == '!':
			b[i+1] = '^'
		}
	}
	return string(b)
}

func (h *ignoreHint) ignored(file string) bool {
	if h.count == 0 {
		return false
	}
	return h.underIgnoredDir(file) || h.verdict(file, false)
}

func (h *ignoreHint) underIgnoredDir(p string) bool {
	if h.count == 0 {
		return false
	}
	for i := range len(p) {
		if p[i] == '/' && h.dirIgnored(p[:i]) {
			return true
		}
	}
	return false
}

func (h *ignoreHint) forgetVerdicts() { h.dirs = map[string]bool{} }

func (h *ignoreHint) dirIgnored(dir string) bool {
	if v, ok := h.dirs[dir]; ok {
		return v
	}
	v := h.verdict(dir, true)
	h.dirs[dir] = v
	return v
}

func (h *ignoreHint) verdict(p string, isDir bool) bool {
	parts := strings.Split(p, "/")
	ignored := false
	apply := func(base string, rel []string) {
		for _, r := range h.rules[base] {
			if (!r.dirOnly || isDir) && matchSegments(r.segments, rel) {
				ignored = !r.negate
			}
		}
	}
	apply("", parts)
	end := 0
	for depth := 1; depth < len(parts); depth++ {
		end += len(parts[depth-1])
		if base := p[:end]; len(h.rules[base]) > 0 {
			apply(base, parts[depth:])
		}
		end++
	}
	return ignored
}

func matchSegments(pattern, parts []string) bool {
	reach := make([]bool, len(parts)+1)
	reach[0] = true
	for i, seg := range pattern {
		next := make([]bool, len(parts)+1)
		if seg == "**" {
			minSpan := 0
			if i == len(pattern)-1 {
				minSpan = 1
			}
			for j, ok := range reach {
				if ok {
					for k := j + minSpan; k <= len(parts); k++ {
						next[k] = true
					}
					break
				}
			}
		} else {
			for j := range parts {
				if reach[j] {
					if ok, err := path.Match(seg, parts[j]); ok && err == nil {
						next[j+1] = true
					}
				}
			}
		}
		if !slices.Contains(next, true) {
			return false
		}
		reach = next
	}
	return reach[len(parts)]
}
