package diffscope

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type lineRange struct {
	start, end int
}

type fileChange struct {
	deleted bool
	ranges  []lineRange
}

type Diff struct {
	files map[string]fileChange
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func Parse(diff string) (Diff, error) {
	files := map[string]fileChange{}
	var (
		curPath        string
		haveFile       bool
		oldPath        string
		oldRem, newRem int
	)
	for _, line := range strings.Split(diff, "\n") {
		if oldRem > 0 || newRem > 0 {
			switch {
			case strings.HasPrefix(line, "\\"):
			case strings.HasPrefix(line, "+"):
				if newRem == 0 {
					return Diff{}, fmt.Errorf("diffscope: added line past the hunk's new-side count at %q", line)
				}
				newRem--
			case strings.HasPrefix(line, "-"):
				if oldRem == 0 {
					return Diff{}, fmt.Errorf("diffscope: removed line past the hunk's old-side count at %q", line)
				}
				oldRem--
			case strings.HasPrefix(line, " "):
				return Diff{}, fmt.Errorf("diffscope: context line in a -U0 diff at %q", line)
			default:
				return Diff{}, fmt.Errorf("diffscope: hunk body overran its declared length at %q", line)
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "--- "):
			oldPath = stripDiffPrefix(strings.TrimPrefix(line, "--- "))
			haveFile = false
		case strings.HasPrefix(line, "+++ "):
			newPath := stripDiffPrefix(strings.TrimPrefix(line, "+++ "))
			deleted := newPath == ""
			curPath = newPath
			if deleted {
				curPath = oldPath
			}
			if curPath == "" {
				return Diff{}, fmt.Errorf("diffscope: file header names no path: %q", line)
			}
			fc := files[curPath]
			fc.deleted = deleted
			files[curPath] = fc
			haveFile = true
		case strings.HasPrefix(line, "@@"):
			if !haveFile {
				return Diff{}, fmt.Errorf("diffscope: hunk header before any file header: %q", line)
			}
			m := hunkHeader.FindStringSubmatch(line)
			if m == nil {
				return Diff{}, fmt.Errorf("diffscope: malformed hunk header: %q", line)
			}
			oldCount, newStart, newCount := 1, 0, 1
			if m[2] != "" {
				oldCount, _ = strconv.Atoi(m[2])
			}
			newStart, _ = strconv.Atoi(m[3])
			if m[4] != "" {
				newCount, _ = strconv.Atoi(m[4])
			}
			if newCount > 0 {
				fc := files[curPath]
				fc.ranges = append(fc.ranges, lineRange{start: newStart, end: newStart + newCount - 1})
				files[curPath] = fc
			}
			oldRem, newRem = oldCount, newCount
		}
	}
	if oldRem > 0 || newRem > 0 {
		return Diff{}, fmt.Errorf("diffscope: truncated hunk body, %d old and %d new line(s) missing", oldRem, newRem)
	}
	return Diff{files: files}, nil
}

func (d *Diff) MergeNameStatusZ(nameStatus string) error {
	fields := strings.Split(nameStatus, "\x00")
	if n := len(fields); n > 0 && fields[n-1] == "" {
		fields = fields[:n-1]
	}
	if len(fields)%2 != 0 {
		return fmt.Errorf("diffscope: name-status has %d fields, want status/path pairs", len(fields))
	}
	if d.files == nil {
		d.files = map[string]fileChange{}
	}
	for i := 0; i < len(fields); i += 2 {
		status, path := fields[i], fields[i+1]
		if status == "" || path == "" {
			return fmt.Errorf("diffscope: empty name-status status or path at field %d", i)
		}
		if _, ok := d.files[path]; ok {
			continue
		}
		d.files[path] = fileChange{deleted: status[0] == 'D'}
	}
	return nil
}

func stripDiffPrefix(operand string) string {
	operand = strings.TrimRight(operand, "\r")
	if strings.HasPrefix(operand, `"`) {
		if unquoted, ok := gitUnquote(operand); ok {
			operand = unquoted
		}
	} else if i := strings.IndexByte(operand, '\t'); i >= 0 {
		operand = operand[:i]
	}
	if operand == "/dev/null" {
		return ""
	}
	if len(operand) >= 2 && (operand[:2] == "a/" || operand[:2] == "b/") {
		return operand[2:]
	}
	return operand
}

func gitUnquote(operand string) (string, bool) {
	if len(operand) < 2 || operand[0] != '"' {
		return "", false
	}
	var b []byte
	for i := 1; i < len(operand); {
		c := operand[i]
		if c == '"' {
			if rest := operand[i+1:]; rest != "" && rest[0] != '\t' {
				return "", false
			}
			return string(b), true
		}
		if c != '\\' {
			b = append(b, c)
			i++
			continue
		}
		i++
		if i >= len(operand) {
			return "", false
		}
		switch e := operand[i]; e {
		case '\\', '"':
			b = append(b, e)
		case 'a':
			b = append(b, '\a')
		case 'b':
			b = append(b, '\b')
		case 'f':
			b = append(b, '\f')
		case 'n':
			b = append(b, '\n')
		case 'r':
			b = append(b, '\r')
		case 't':
			b = append(b, '\t')
		case 'v':
			b = append(b, '\v')
		case '0', '1', '2', '3', '4', '5', '6', '7':
			if i+2 >= len(operand) {
				return "", false
			}
			v := 0
			for k := range 3 {
				d := operand[i+k]
				if d < '0' || d > '7' {
					return "", false
				}
				v = v*8 + int(d-'0')
			}
			b = append(b, byte(v))
			i += 2
		default:
			return "", false
		}
		i++
	}
	return "", false
}

func (d Diff) Overlaps(loc *domain.FindingLocation) bool {
	if loc == nil {
		return false
	}
	if err := loc.Validate(); err != nil {
		return false
	}
	fc, ok := d.files[loc.Path]
	if !ok {
		return false
	}
	if loc.StartLine == 0 && loc.EndLine == 0 {
		return true
	}
	if fc.deleted {
		return false
	}
	for _, r := range fc.ranges {
		if loc.StartLine <= r.end && r.start <= loc.EndLine {
			return true
		}
	}
	return false
}
