package publicationtext

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func ScreenIssueTitle(ruleset domain.IssueTextRuleset, title string, maxBytes int) error {
	if strings.ContainsAny(title, "\r\n") {
		return errors.New("issue title: not_one_line")
	}
	return screenIssueText("title", ruleset, title, maxBytes)
}

func ScreenIssueBody(ruleset domain.IssueTextRuleset, body string, maxBytes int) error {
	return screenIssueText("body", ruleset, body, maxBytes)
}

func screenIssueText(field string, ruleset domain.IssueTextRuleset, text string, maxBytes int) error {
	switch ruleset {
	case domain.IssueTextRulesetGitHubIssue1:
		if err := screenStages(text, maxBytes, true, screenGitHubIssue1); err != nil {
			return errors.New("issue " + field + ": " + err.Error())
		}
		return nil
	}
	return errors.New("issue " + field + ": unknown_ruleset")
}

func screenGitHubIssue1(text string) error {
	if strings.ContainsAny(text, "\u2028\u2029") {
		return errors.New("line_separator")
	}
	if containsMentionToken(text) {
		return errors.New("mention")
	}
	for line := range strings.Lines(text) {
		if opensWithSlashCommand(line) {
			return errors.New("slash_command")
		}
	}
	return nil
}

func containsMentionToken(text string) bool {
	for rest := text; ; {
		at := strings.IndexByte(rest, '@')
		if at < 0 {
			return false
		}
		rest = rest[at+1:]
		r, _ := utf8.DecodeRuneInString(rest)
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			return true
		}
	}
}

func opensWithSlashCommand(line string) bool {
	command, found := strings.CutPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "/")
	if !found {
		return false
	}
	r, _ := utf8.DecodeRuneInString(command)
	return unicode.IsLetter(r)
}
