package publicationtext

import (
	"regexp"
	"strings"
)

var markdownBackslashEscapeRe = regexp.MustCompile(`\\([[:punct:]])`)

var markdownEmphasisStripper = strings.NewReplacer("*", "")

func collapseMarkdownDelimiters(s string) string {
	s = StripMarkdownLinks(s)
	s = markdownBackslashEscapeRe.ReplaceAllString(s, "$1")
	s = collapseCodeSpans(s)
	return markdownEmphasisStripper.Replace(s)
}

func collapseCodeSpans(s string) string {
	var b strings.Builder
	rest := s
	for len(rest) > 0 {
		open := strings.IndexByte(rest, '`')
		if open < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:open])
		runLen := 1
		for open+runLen < len(rest) && rest[open+runLen] == '`' {
			runLen++
		}
		delim := rest[open : open+runLen]
		after := rest[open+runLen:]
		closeAt := FindBacktickRun(after, runLen)
		if closeAt < 0 {
			b.WriteString(delim)
			rest = after
			continue
		}
		b.WriteString(normalizeCodeSpanContent(after[:closeAt]))
		rest = after[closeAt+runLen:]
	}
	return b.String()
}

func normalizeCodeSpanContent(c string) string {
	c = strings.ReplaceAll(c, "\r\n", " ")
	c = strings.NewReplacer("\r", " ", "\n", " ").Replace(c)
	if len(c) >= 2 && c[0] == ' ' && c[len(c)-1] == ' ' && strings.Trim(c, " ") != "" {
		c = c[1 : len(c)-1]
	}
	return c
}

var (
	inlineLinkRe = regexp.MustCompile(`!?\[([^\[\]]*)\]\((?:[^()]|\([^()]*\))*\)`)
	refLinkRe    = regexp.MustCompile(`!?\[([^\[\]]*)\]\[[^\[\]]*\]`)
)

func FindBacktickRun(s string, n int) int {
	i := 0
	for i < len(s) {
		if s[i] != '`' {
			i++
			continue
		}
		start := i
		for i < len(s) && s[i] == '`' {
			i++
		}
		if i-start == n {
			return start
		}
	}
	return -1
}

func StripMarkdownLinks(s string) string {
	for range 8 {
		next := inlineLinkRe.ReplaceAllString(s, "$1")
		next = refLinkRe.ReplaceAllString(next, "$1")
		if next == s {
			break
		}
		s = next
	}
	return s
}
