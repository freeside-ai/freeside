package pathfold

import (
	"path"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var caseFold = cases.Fold()

func FoldComponent(component string) string {
	return caseFold.String(norm.NFC.String(component))
}

func FoldPath(p string) string {
	components := strings.Split(p, "/")
	for i, component := range components {
		components[i] = FoldComponent(component)
	}
	return strings.Join(components, "/")
}

func NormalizeAliases(p string) string {
	components := strings.Split(p, "/")
	for i, component := range components {
		components[i] = normalizeComponentAliases(component)
	}
	return strings.Join(components, "/")
}

func normalizeComponentAliases(component string) string {
	if strings.ContainsFunc(component, hfsIgnorable) {
		var b strings.Builder
		for _, r := range component {
			if !hfsIgnorable(r) {
				b.WriteRune(r)
			}
		}
		component = b.String()
	}
	if i := strings.IndexByte(component, ':'); i >= 0 {
		component = component[:i]
	}
	return strings.TrimRight(component, ". ")
}

func hfsIgnorable(r rune) bool {
	switch {
	case r >= 0x200c && r <= 0x200f,
		r >= 0x202a && r <= 0x202e,
		r >= 0x206a && r <= 0x206f,
		r == 0xfeff:
		return true
	}
	return false
}

func MatchAny(patterns []string, p string, fold bool) bool {
	if fold {
		p = FoldPath(p)
	}
	for _, pattern := range patterns {
		if fold {
			pattern = FoldPath(pattern)
		}
		if matchSegments(strings.Split(pattern, "/"), strings.Split(p, "/")) {
			return true
		}
	}
	return false
}

func matchSegments(pattern, segments []string) bool {
	if len(pattern) == 0 {
		return len(segments) == 0
	}
	if pattern[0] == "**" {
		if matchSegments(pattern[1:], segments) {
			return true
		}
		if len(segments) > 0 {
			return matchSegments(pattern, segments[1:])
		}
		return false
	}
	if len(segments) == 0 {
		return false
	}
	matched, err := path.Match(pattern[0], segments[0])
	if err != nil || !matched {
		return false
	}
	return matchSegments(pattern[1:], segments[1:])
}

func ValidGlob(pattern string) error {
	for _, segment := range strings.Split(pattern, "/") {
		if segment == "**" {
			continue
		}
		if _, err := path.Match(segment, ""); err != nil {
			return err
		}
	}
	return nil
}

func ValidSHA1Hex(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
