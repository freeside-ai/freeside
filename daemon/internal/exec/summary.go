package exec

import (
	"strings"
	"unicode/utf8"
)

const MaxSummaryBytes = 512

const failureSummaryHeadBytes = 128

const failureSummaryMarker = " … "

func TruncateSummary(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= MaxSummaryBytes {
		return s
	}
	const suffix = "…"
	cut := MaxSummaryBytes - len(suffix)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}

func TruncateFailureSummary(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= MaxSummaryBytes {
		return s
	}
	head := failureSummaryHeadBytes
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	tail := len(s) - (MaxSummaryBytes - failureSummaryHeadBytes - len(failureSummaryMarker))
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head] + failureSummaryMarker + s[tail:]
}
