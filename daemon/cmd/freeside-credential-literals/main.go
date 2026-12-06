package main

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
)

func main() {
	os.Exit(run(os.Stdin, os.Stdout, os.Stderr))
}

func run(stdin io.Reader, stdout, stderr io.Writer) int {
	paths, err := readPaths(stdin)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "freeside-credential-literals:", err)
		return 2
	}
	rules := credentialpattern.All()
	matched := false
	for _, path := range paths {
		content, err := os.ReadFile(path) //nolint:gosec // G304: the caller names the files to scan
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "freeside-credential-literals:", err)
			return 2
		}
		for _, m := range scan(content, rules) {
			matched = true
			_, _ = fmt.Fprintf(stdout, "%s:%d: %s\n", path, m.line, m.ruleID)
		}
	}
	if matched {
		return 1
	}
	return 0
}

// readPaths splits NUL-separated paths, ignoring the terminator after the
// last one.
func readPaths(r io.Reader) ([]string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read paths: %w", err)
	}
	var paths []string
	for _, p := range bytes.Split(data, []byte{0}) {
		if len(p) > 0 {
			paths = append(paths, string(p))
		}
	}
	return paths, nil
}

type match struct {
	line   int
	ruleID string
}

// scan matches the whole content, as the export scan does, so a rule whose
// pattern can span a newline (the GCP key id's \s*) still matches. Each match
// reports the line it starts on, which is what a fix needs.
func scan(content []byte, rules []credentialpattern.Rule) []match {
	var found []match
	for _, rule := range rules {
		for _, loc := range rule.Pattern.FindAllIndex(content, -1) {
			found = append(found, match{line: 1 + bytes.Count(content[:loc[0]], []byte{'\n'}), ruleID: rule.ID})
		}
	}
	return found
}
