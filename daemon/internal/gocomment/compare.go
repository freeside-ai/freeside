package gocomment

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
)

type CompareOptions struct {
	AllowPackageDoc bool
}

func Compare(name string, base, head []byte) error {
	return CompareWithOptions(name, base, head, CompareOptions{})
}

func CompareWithOptions(name string, base, head []byte, opts CompareOptions) error {
	baseGenerated, err := isGenerated(name, base)
	if err != nil {
		return fmt.Errorf("base does not parse: %w", err)
	}
	headGenerated, err := isGenerated(name, head)
	if err != nil {
		return fmt.Errorf("head does not parse: %w", err)
	}
	if baseGenerated || headGenerated {
		if !bytes.Equal(base, head) {
			return errors.New("generated file changed")
		}
		return nil
	}
	baseSource, err := parse(name, base)
	if err != nil {
		return fmt.Errorf("base does not parse: %w", err)
	}
	headSource, err := parse(name, head)
	if err != nil {
		return fmt.Errorf("head does not parse: %w", err)
	}
	if err := compareTokens(baseSource.tokens, headSource.tokens); err != nil {
		return err
	}
	baseSurvivors, err := baseSource.survivors(opts)
	if err != nil {
		return err
	}
	headSurvivors, err := headSource.survivors(opts)
	if err != nil {
		return err
	}
	return compareSurvivors(baseSurvivors, headSurvivors)
}

func isGenerated(name string, src []byte) (bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.PackageClauseOnly|parser.ParseComments)
	if err != nil {
		return false, err
	}
	return ast.IsGenerated(file), nil
}

func compareTokens(base, head []lexeme) error {
	for i := range max(len(base), len(head)) {
		if i < len(base) && i < len(head) && base[i].tok == head[i].tok && base[i].lit == head[i].lit {
			continue
		}
		return fmt.Errorf("code differs: base %s, head %s", describeLexeme(base, i), describeLexeme(head, i))
	}
	return nil
}

func describeLexeme(tokens []lexeme, i int) string {
	if i >= len(tokens) {
		return "ends"
	}
	t := tokens[i]
	text := t.lit
	if text == "" {
		text = t.tok.String()
	}
	return fmt.Sprintf("has %q at line %d", text, t.line)
}

func compareSurvivors(base, head []survivor) error {
	for i := range max(len(base), len(head)) {
		if i < len(base) && i < len(head) && sameSurvivor(base[i], head[i]) {
			continue
		}
		return fmt.Errorf("kept comment differs: base %s, head %s", describeSurvivor(base, i), describeSurvivor(head, i))
	}
	return nil
}

func sameSurvivor(a, b survivor) bool {
	a.place.line, b.place.line = 0, 0
	return a == b
}

func describeSurvivor(survivors []survivor, i int) string {
	if i >= len(survivors) {
		return "has none"
	}
	s := survivors[i]
	text := s.text
	if first, _, cut := strings.Cut(text, "\n"); cut {
		text = first + "..."
	}
	place := s.place
	var position strings.Builder
	switch {
	case place.trailing:
		position.WriteString("after code")
	case place.lineStart:
		fmt.Fprintf(&position, "on its own line, indented %q", place.indent)
	default:
		position.WriteString("after a comment")
	}
	if place.blankBefore {
		position.WriteString(", after a blank line")
	}
	if place.blankAfter {
		position.WriteString(", before a blank line")
	}
	return fmt.Sprintf("has %q at line %d %s", text, place.line, position.String())
}
