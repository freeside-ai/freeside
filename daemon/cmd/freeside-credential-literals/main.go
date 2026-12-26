package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp/syntax"
	"runtime"
	"slices"
	"sync"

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
	matched := false
	for i, result := range scanFiles(paths, credentialpattern.All()) {
		if result.err != nil {
			_, _ = fmt.Fprintln(stderr, "freeside-credential-literals:", result.err)
			return 2
		}
		for _, m := range result.matches {
			matched = true
			_, _ = fmt.Fprintf(stdout, "%s:%d: %s\n", paths[i], m.line, m.ruleID)
		}
	}
	if matched {
		return 1
	}
	return 0
}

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

type fileResult struct {
	matches []match
	err     error
}

func scanFiles(paths []string, rules []credentialpattern.Rule) []fileResult {
	matchers := make([]matcher, len(rules))
	for i, rule := range rules {
		matchers[i] = newMatcher(rule)
	}
	results := make([]fileResult, len(paths))
	indexes := make(chan int)
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for i := range indexes {
				results[i] = scanFile(paths[i], matchers)
			}
		})
	}
	for i := range paths {
		indexes <- i
	}
	close(indexes)
	workers.Wait()
	return results
}

func scanFile(path string, matchers []matcher) fileResult {
	content, err := os.ReadFile(path) //nolint:gosec // G304: the caller names the files to scan
	if err != nil {
		return fileResult{err: err}
	}
	return fileResult{matches: scan(content, matchers)}
}

type matcher struct {
	rule           credentialpattern.Rule
	anyMatchHasOne [][]byte
}

func newMatcher(rule credentialpattern.Rule) matcher {
	m := matcher{rule: rule}
	if parsed, err := syntax.Parse(rule.Pattern.String(), syntax.Perl); err == nil {
		m.anyMatchHasOne = literalsAnyMatchHasOneOf(parsed)
	}
	return m
}

func (m matcher) canMatch(content []byte) bool {
	return len(m.anyMatchHasOne) == 0 || slices.ContainsFunc(m.anyMatchHasOne, func(literal []byte) bool {
		return bytes.Contains(content, literal)
	})
}

func literalsAnyMatchHasOneOf(re *syntax.Regexp) [][]byte {
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 {
			return nil
		}
		return [][]byte{[]byte(string(re.Rune))}
	case syntax.OpCapture, syntax.OpPlus:
		return literalsAnyMatchHasOneOf(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min == 0 {
			return nil
		}
		return literalsAnyMatchHasOneOf(re.Sub[0])
	case syntax.OpConcat:
		var best [][]byte
		for _, sub := range re.Sub {
			if literals := literalsAnyMatchHasOneOf(sub); shortest(literals) > shortest(best) {
				best = literals
			}
		}
		return best
	case syntax.OpAlternate:
		var all [][]byte
		for _, sub := range re.Sub {
			literals := literalsAnyMatchHasOneOf(sub)
			if len(literals) == 0 {
				return nil
			}
			all = append(all, literals...)
		}
		return all
	default:
		return nil
	}
}

func shortest(literals [][]byte) int {
	if len(literals) == 0 {
		return 0
	}
	return len(slices.MinFunc(literals, func(a, b []byte) int { return len(a) - len(b) }))
}

func scan(content []byte, matchers []matcher) []match {
	var found []match
	for _, m := range matchers {
		if !m.canMatch(content) {
			continue
		}
		for _, loc := range m.rule.Pattern.FindAllIndex(content, -1) {
			found = append(found, match{line: 1 + bytes.Count(content[:loc[0]], []byte{'\n'}), ruleID: m.rule.ID})
		}
	}
	return found
}
