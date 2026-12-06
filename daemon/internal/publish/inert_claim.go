package publish

import (
	"html"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

func inertClaimUnits(value string) []string {
	units := make([]string, 0, len(value))
	for i := 0; i < len(value); {
		r, size := utf8.DecodeRuneInString(value[i:])
		afterWWW := i >= 3 && strings.EqualFold(value[i-3:i], "www")
		units = append(units, inertUnit(value[i:i+size], r, afterWWW))
		i += size
	}
	return units
}

func inertUnit(char string, r rune, afterWWW bool) string {
	switch r {
	case '\n':
		return "&#92;n"
	case '\r':
		return "&#92;r"
	case '\\', '`', '*', '_', '~', '[', ']', '$', ':':
		return "&#" + strconv.Itoa(int(r)) + ";"
	case '@':
		return "<wbr>@"
	case '.':
		if afterWWW {
			return "&#46;"
		}
	}
	return html.EscapeString(char)
}

func inertClaim(value string, limit int) string {
	return truncatedInertClaim(value, limit, func() string { return " (truncated)" })
}

func boundedInertClaim(value string, limit int) string {
	return truncatedInertClaim(value, limit, func() string {
		return " (truncated; content digest " + dispositionCode(contentaddr.Sum([]byte(value))) + ")"
	})
}

func truncatedInertClaim(value string, limit int, note func() string) string {
	units := inertClaimUnits(value)
	rendered := "<code>" + strings.Join(units, "") + "</code>"
	if len(rendered) <= limit {
		return rendered
	}

	suffix := "</code>" + note()
	budget := limit - len("<code>") - len(suffix)
	var out strings.Builder
	out.WriteString("<code>")
	for _, unit := range units {
		if len(unit) > budget {
			break
		}
		budget -= len(unit)
		out.WriteString(unit)
	}
	return out.String() + suffix
}
