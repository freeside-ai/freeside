package projectimage

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

const (
	maxFailingTestLines     = 20
	maxFailingTestLineBytes = 240
	maxPendingLineBytes     = 4 << 10
)

var failingTestLine = regexp.MustCompile(`^(\s*--- FAIL: |FAIL\t\S)`)

type failingTests struct {
	pending []byte
	lines   []string
	more    int
}

func (f *failingTests) Write(p []byte) (int, error) {
	n := len(p)
	for {
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			f.carry(p)
			return n, nil
		}
		f.carry(p[:end])
		f.endLine()
		p = p[end+1:]
	}
}

func (f *failingTests) carry(part []byte) {
	room := maxPendingLineBytes - len(f.pending)
	if len(part) > room {
		part = part[:room]
	}
	f.pending = append(f.pending, part...)
}

func (f *failingTests) endLine() {
	line := strings.TrimRight(string(f.pending), "\r")
	f.pending = f.pending[:0]
	if !failingTestLine.MatchString(line) {
		return
	}
	if len(f.lines) == maxFailingTestLines {
		f.more++
		return
	}
	if len(line) > maxFailingTestLineBytes {
		line = strings.ToValidUTF8(line[:maxFailingTestLineBytes], "") + "…"
	}
	f.lines = append(f.lines, line)
}

func (f *failingTests) summary() string {
	if len(f.pending) > 0 {
		f.endLine()
	}
	if len(f.lines) == 0 {
		return ""
	}
	summary := strings.Join(f.lines, "\n")
	if f.more > 0 {
		summary += fmt.Sprintf("\n… and %d more", f.more)
	}
	return summary
}
