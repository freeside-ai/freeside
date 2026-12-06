package projectimage

import (
	"regexp"
	"strings"
)

const maxInstallFailureBytes = 512

const (
	npmIntegrityCode = "npm error code EINTEGRITY"
	npmUsageCode     = "npm error code EUSAGE"
	npmOutOfSync     = "npm error `npm ci` can only install packages when your package.json and package-lock.json " +
		"or npm-shrinkwrap.json are in sync."
	npmLogPointer = "npm error A complete log of this run can be found in"
)

var (
	goChecksumMismatch = regexp.MustCompile(`^verifying \S+@\S+: checksum mismatch$`)
	goProxyNotFound    = regexp.MustCompile(`^(?:go: |\t)\S+@\S+(?: \(replaced by \S+@\S+\))?: ` +
		goProxyNotFoundSuffix + `$`)
	goProxyNotFoundEnd  = regexp.MustCompile(goProxyNotFoundSuffix + `$`)
	goModRefused        = regexp.MustCompile(`^go: (?:errors parsing|error loading) \S*go\.mod:$`)
	goModLineError      = regexp.MustCompile(`^\S*go\.mod:\d+: `)
	goModRemovedGodebug = regexp.MustCompile(`^\S*go\.mod:\d+: removed GODEBUG "[^"\s]+" ` +
		`set to old value "[^"\s]*" \(https://go\.dev/doc/godebug#go-1\d+\)$`)
)

var goProxyNotFoundSuffix = `reading https://` + regexp.QuoteMeta(goModuleProxyHost) +
	`/\S+: (?:404 Not Found|410 Gone)`

var buildKitLinePrefix = regexp.MustCompile(`^(?:#\d+ )?\d+\.\d+ `)

func installFailure(output []byte) (string, bool) {
	var lines []string
	for line := range strings.Lines(string(output)) {
		lines = append(lines, buildKitLinePrefix.ReplaceAllString(strings.TrimRight(line, "\r\n"), ""))
	}
	if detail, ok := goInstallFailure(lines); ok {
		return detail, true
	}
	for index, line := range lines {
		if line != npmIntegrityCode && line != npmUsageCode {
			continue
		}
		detail := npmErrorDetail(lines[index+1:])
		if line == npmIntegrityCode {
			return boundedLines(append([]string{line}, detail...)), true
		}
		if len(detail) == 0 || !strings.HasPrefix(detail[0], npmOutOfSync) {
			return "", false
		}
		kept := []string{line, detail[0]}
		for _, entry := range detail[1:] {
			if strings.HasPrefix(entry, "npm error Missing: ") || strings.HasPrefix(entry, "npm error Invalid: ") {
				kept = append(kept, entry)
			}
		}
		return boundedLines(kept), true
	}
	return "", false
}

func goInstallFailure(lines []string) (string, bool) {
	for index, line := range lines {
		switch {
		case goChecksumMismatch.MatchString(line):
			if index+2 < len(lines) && strings.HasPrefix(lines[index+1], "\tdownloaded: ") &&
				strings.HasPrefix(lines[index+2], "\tgo.sum: ") {
				return boundedLines(lines[index : index+3]), true
			}
		case goProxyNotFound.MatchString(line):
			start := goRequiresChainStart(lines, index)
			if start < 0 {
				continue
			}
			return boundedLines(append(lines[start:index+1:index+1], indentedLines(lines[index+1:])...)), true
		case goModRefused.MatchString(line):
			if detail, ok := goModRefusal(lines[index+1:]); ok {
				return boundedLines(append([]string{line}, detail...)), true
			}
		}
	}
	return "", false
}

func goRequiresChainStart(lines []string, end int) int {
	start := end
	for start > 0 && strings.HasPrefix(lines[start], "\t") {
		start--
	}
	if !strings.HasPrefix(lines[start], "go: ") {
		return -1
	}
	for _, link := range lines[start:end] {
		if !strings.HasSuffix(link, " requires") {
			return -1
		}
	}
	return start
}

func goModRefusal(lines []string) ([]string, bool) {
	var detail []string
	for _, line := range lines {
		if !goModLineError.MatchString(line) && !strings.HasPrefix(line, "\t") {
			break
		}
		if !strings.HasPrefix(line, "\t") && strings.Contains(line, "://") &&
			!goProxyNotFoundEnd.MatchString(line) && !goModRemovedGodebug.MatchString(line) {
			return nil, false
		}
		detail = append(detail, line)
	}
	return detail, len(detail) != 0
}

func indentedLines(lines []string) []string {
	var indented []string
	for _, line := range lines {
		if !strings.HasPrefix(line, "\t") {
			break
		}
		indented = append(indented, line)
	}
	return indented
}

func npmErrorDetail(lines []string) []string {
	var detail []string
	for _, line := range lines {
		if !strings.HasPrefix(line, "npm error") || strings.HasPrefix(line, npmLogPointer) {
			break
		}
		if strings.TrimSpace(line) != "npm error" {
			detail = append(detail, line)
		}
	}
	return detail
}

func boundedLines(lines []string) string {
	joined := lines[0]
	for _, line := range lines[1:] {
		if len(joined)+1+len(line) > maxInstallFailureBytes {
			break
		}
		joined += "\n" + line
	}
	return joined
}
