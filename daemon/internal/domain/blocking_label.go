package domain

import (
	"slices"
	"strings"
	"unicode"
)

const blockingBadgeScanBytes = 64

func ExternalCommentLabeledBlocking(message string) bool {
	body, ok := strings.CutPrefix(strings.TrimLeft(message, " \t\n\r*"), "[")
	if !ok {
		return false
	}
	if len(body) > blockingBadgeScanBytes {
		body = body[:blockingBadgeScanBytes]
	}
	badge, _, closed := strings.Cut(body, "]")
	if !closed {
		return false
	}
	return slices.ContainsFunc(strings.FieldsFunc(badge, badgeSeparator), func(token string) bool {
		return strings.EqualFold(token, "blocking")
	})
}

func badgeSeparator(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_'
}
