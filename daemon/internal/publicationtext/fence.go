package publicationtext

import (
	"regexp"
	"strings"
)

var codeFenceRe = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)$")

func FenceOpener(line string) string {
	m := codeFenceRe.FindStringSubmatch(line)
	if m == nil || (m[1][0] == '`' && strings.ContainsRune(m[2], '`')) {
		return ""
	}
	return m[1]
}

func ClosesFence(line, opener string) bool {
	m := codeFenceRe.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	run, rest := m[1], m[2]
	return run[0] == opener[0] && len(run) >= len(opener) && strings.Trim(rest, " \t") == ""
}

func ClosingFence(opener string) string {
	return strings.Repeat(string(opener[0]), len(opener))
}
