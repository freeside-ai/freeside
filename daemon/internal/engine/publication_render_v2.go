package engine

import (
	"html"
	"regexp"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
)

const clientPublicationRecipeV2 = "freeside.client-publication/v2"

const clientPublicationRecipeV3 = "freeside.client-publication/v3"

const IntakePublicationRecipeV1 = "freeside.intake-publication/v1"

const IntakePublicationRecipeV2 = "freeside.intake-publication/v2"

func authoredPublicationRecipe(recipe string) bool {
	return recipe == clientPublicationRecipeV2 || recipe == clientPublicationRecipeV3 ||
		intakePublicationRecipe(recipe)
}

func intakePublicationRecipe(recipe string) bool {
	return recipe == IntakePublicationRecipeV1 || recipe == IntakePublicationRecipeV2
}

func bareAuthoredProse(recipe string) bool {
	return recipe == clientPublicationRecipeV3 || recipe == IntakePublicationRecipeV2
}

func screenAuthoredText(a domain.PublicationAuthoring) error {
	fields := []struct {
		name string
		text string
		max  int
	}{
		{"title", a.Title, domain.MaxPublicationAuthoringTitleBytes},
		{"body", a.Body, domain.MaxPublicationAuthoringBodyBytes},
		{"outcome_summary", a.OutcomeSummary, domain.MaxPublicationAuthoringOutcomeSummaryBytes},
	}
	if a.ReviewerNotes != nil {
		fields = append(fields, struct {
			name string
			text string
			max  int
		}{"reviewer_notes", *a.ReviewerNotes, domain.MaxPublicationAuthoringReviewerNotesBytes})
	}
	for _, f := range fields {
		if err := publicationtext.ScreenField(f.name, f.text, f.max); err != nil {
			return err
		}
	}
	return nil
}

var autolinkTokenRe = regexp.MustCompile(
	`@[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})(?:/[A-Za-z0-9._-]+)?` +
		`|\bGH-[0-9]+` +
		`|[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+#[0-9]+` +
		`|#[0-9]+` +
		`|https?://[^\s<]+` +
		`|\bwww\.[^\s<]+` +
		`|\b[0-9a-fA-F]{7,40}\b`,
)

var atxHeadingRe = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?[ \t]*$`)

var listItemRe = regexp.MustCompile(`^( {0,3})([-+*]|[0-9]{1,9}[.)])([ \t]+)(.*)$`)

var tableDelimiterRowRe = regexp.MustCompile(`^( *)(:-+:?|-+:)( *)$`)

func isThematicBreak(line string) bool {
	var marker byte
	count := 0
	for i := 0; i < len(line); i++ {
		switch c := line[i]; c {
		case ' ', '\t':
		case '-', '_', '*':
			if marker == 0 {
				marker = c
			} else if c != marker {
				return false
			}
			count++
		default:
			return false
		}
	}
	return count >= 3
}

func renderAuthoredPublication(recipe string, a domain.PublicationAuthoring) (title, body string) {
	if bareAuthoredProse(recipe) {
		return a.Title, renderAuthoredBodyProse(a.Body)
	}
	var b strings.Builder
	b.WriteString(renderAuthoredBodyProse(a.Body))
	if len(a.EvidenceRefs) > 0 {
		b.WriteString("\n\nEvidence artifacts:\n")
		for _, ref := range a.EvidenceRefs {
			b.WriteString("\n- " + codeSpan(sanitizeInlineIdentifier(string(ref.ArtifactID))) +
				" (" + codeSpan(sanitizeInlineIdentifier(string(ref.Digest))) + ")")
		}
	}
	b.WriteString("\n\n---\n\nProduced by the " + codeSpan(sanitizeInlineIdentifier(a.Producer.Producer)) +
		" producer via the " + codeSpan(sanitizeInlineIdentifier(a.Producer.Site)) +
		" site. Artifact digest: " + codeSpan(sanitizeInlineIdentifier(string(a.Digest))) + ".")
	return a.Title, b.String()
}

func renderAuthoredBodyProse(bodyText string) string {
	lines := strings.Split(bodyText, "\n")
	var out []string
	var fence string
	var indent int
	for _, line := range lines {
		if fence != "" {
			line = stripLeadingSpaces(line, indent)
			out = append(out, line)
			if publicationtext.ClosesFence(line, fence) {
				fence = ""
			}
			continue
		}
		if opener := publicationtext.FenceOpener(line); opener != "" {
			fence = opener
			trimmed := strings.TrimLeft(line, " ")
			indent = len(line) - len(trimmed)
			out = append(out, trimmed)
			continue
		}
		if m := atxHeadingRe.FindStringSubmatch(line); m != nil {
			hashes, text := m[1], m[2]
			if text == "" {
				out = append(out, hashes)
			} else {
				out = append(out, hashes+" "+neutralizeInlineText(text))
			}
			continue
		}
		if isThematicBreak(line) {
			out = append(out, `\`+line)
			continue
		}
		if m := listItemRe.FindStringSubmatch(line); m != nil {
			out = append(out, m[1]+m[2]+m[3]+neutralizeInlineText(m[4]))
			continue
		}
		neutral := neutralizeInlineText(line)
		if m := tableDelimiterRowRe.FindStringSubmatch(neutral); m != nil {
			neutral = m[1] + `\` + neutral[len(m[1]):]
		}
		out = append(out, neutral)
	}
	rendered := strings.Join(out, "\n")
	if fence != "" {
		rendered += "\n" + publicationtext.ClosingFence(fence)
	}
	return rendered
}

func stripLeadingSpaces(line string, n int) string {
	i := 0
	for i < n && i < len(line) && line[i] == ' ' {
		i++
	}
	return line[i:]
}

func neutralizeInlineText(line string) string {
	var b strings.Builder
	rest := line
	for len(rest) > 0 {
		open := strings.IndexByte(rest, '`')
		if open < 0 {
			b.WriteString(neutralizePlainText(rest))
			break
		}
		b.WriteString(neutralizePlainText(rest[:open]))
		runLen := 1
		for open+runLen < len(rest) && rest[open+runLen] == '`' {
			runLen++
		}
		delim := rest[open : open+runLen]
		after := rest[open+runLen:]
		close := publicationtext.FindBacktickRun(after, runLen)
		if close < 0 {
			b.WriteString(neutralizePlainText(delim))
			rest = after
			continue
		}
		b.WriteString(delim + after[:close] + delim)
		rest = after[close+runLen:]
	}
	return b.String()
}

func neutralizePlainText(s string) string {
	s = publicationtext.StripMarkdownLinks(s)
	var b strings.Builder
	rest := s
	for len(rest) > 0 {
		loc := autolinkTokenRe.FindStringIndex(rest)
		if loc == nil {
			b.WriteString(escapeInertText(rest))
			break
		}
		b.WriteString(escapeInertText(rest[:loc[0]]))
		b.WriteString(codeSpan(rest[loc[0]:loc[1]]))
		rest = rest[loc[1]:]
	}
	return b.String()
}

func escapeInertText(s string) string {
	s = html.EscapeString(s)
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "`", "\\`")
	s = strings.ReplaceAll(s, "[", `\[`)
	s = strings.ReplaceAll(s, "]", `\]`)
	s = strings.ReplaceAll(s, "~", `\~`)
	s = strings.ReplaceAll(s, "|", `\|`)
	return s
}

func codeSpan(s string) string {
	longest, cur := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			cur++
			if cur > longest {
				longest = cur
			}
		} else {
			cur = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	pad := ""
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		pad = " "
	}
	return fence + pad + s + pad + fence
}

func sanitizeInlineIdentifier(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}
