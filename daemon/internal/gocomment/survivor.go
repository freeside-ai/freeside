package gocomment

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type lexeme struct {
	tok  token.Token
	lit  string
	line int
}

type commentPlace struct {
	nextToken   int
	trailing    bool
	lineStart   bool
	indent      string
	blankBefore bool
	blankAfter  bool
	line        int
}

type span struct {
	start, end int
}

type survivor struct {
	text  string
	place commentPlace
}

type source struct {
	name     string
	src      []byte
	fset     *token.FileSet
	file     *ast.File
	tokens   []lexeme
	comments map[int]commentPlace
}

type item struct {
	comment   bool
	offset    int
	startLine int
	endLine   int
}

func parse(name string, src []byte) (*source, error) {
	if bytes.IndexByte(src, '\r') >= 0 {
		return nil, fmt.Errorf("%s: contains a carriage return", name)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	tokens, comments, err := scan(name, src)
	if err != nil {
		return nil, err
	}
	return &source{name: name, src: src, fset: fset, file: file, tokens: tokens, comments: comments}, nil
}

func scan(name string, src []byte) ([]lexeme, map[int]commentPlace, error) {
	fset := token.NewFileSet()
	file := fset.AddFile(name, -1, len(src))
	var errs scanner.ErrorList
	var s scanner.Scanner
	s.Init(file, src, errs.Add, scanner.ScanComments)
	var tokens []lexeme
	var items []item
	comments := map[int]commentPlace{}
	lastCodeLine := 0
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		offset := file.Offset(pos)
		line := rawLine(file, pos)
		if tok == token.COMMENT {
			items = append(items, item{comment: true, offset: offset, startLine: line, endLine: endLine(file, src, offset, tok, lit)})
			comments[offset] = commentPlace{nextToken: len(tokens), trailing: line == lastCodeLine, line: line}
			continue
		}
		if tok == token.SEMICOLON {
			if lit == "\n" {
				tokens = append(tokens, lexeme{tok: tok, line: line})
				continue
			}
			lit = ""
		}
		items = append(items, item{offset: offset, startLine: line, endLine: endLine(file, src, offset, tok, lit)})
		tokens = append(tokens, lexeme{tok: tok, lit: lit, line: line})
		lastCodeLine = line
	}
	if err := errs.Err(); err != nil {
		return nil, nil, err
	}
	for i, it := range items {
		if !it.comment {
			continue
		}
		place := comments[it.offset]
		place.blankBefore, place.blankAfter = blankAround(items, i, file.LineCount())
		lineBegin := strings.LastIndexByte(string(src[:it.offset]), '\n') + 1
		prefix := string(src[lineBegin:it.offset])
		place.lineStart = strings.TrimLeft(prefix, " \t") == ""
		if place.lineStart {
			place.indent = prefix
		}
		comments[it.offset] = place
	}
	return tokens, comments, nil
}

func endLine(file *token.File, src []byte, offset int, tok token.Token, lit string) int {
	end := offset + len(lit)
	switch {
	case tok == token.COMMENT && strings.HasPrefix(lit, "/*"):
		end = offset + len("/*") + strings.Index(string(src[offset+len("/*"):]), "*/") + len("*/")
	case tok == token.COMMENT:
		end = offset + len("//")
	case tok == token.STRING && strings.HasPrefix(lit, "`"):
		end = offset + 1 + strings.IndexByte(string(src[offset+1:]), '`') + 1
	}
	if end <= offset {
		end = offset + 1
	}
	return rawLine(file, file.Pos(end-1))
}

func rawLine(file *token.File, pos token.Pos) int {
	return file.PositionFor(pos, false).Line
}

func blankAround(items []item, i, lineCount int) (before, after bool) {
	prev, next := i-1, i+1
	for prev >= 0 && items[prev].comment {
		prev--
	}
	for next < len(items) && items[next].comment {
		next++
	}
	from := 0
	if prev >= 0 {
		from = items[prev].endLine
	}
	to := lineCount + 1
	if next < len(items) {
		to = items[next].startLine
	}
	between := items[prev+1 : next]
	before = hasUncoveredLine(between, from+1, items[i].startLine-1)
	after = hasUncoveredLine(between, items[i].endLine+1, to-1)
	return before, after
}

func hasUncoveredLine(comments []item, from, to int) bool {
	for line := from; line <= to; line++ {
		covered := false
		for _, c := range comments {
			if c.startLine <= line && line <= c.endLine {
				covered = true
				break
			}
		}
		if !covered {
			return true
		}
	}
	return false
}

func (s *source) offset(pos token.Pos) int {
	return s.fset.Position(pos).Offset
}

func (s *source) groupSpan(group *ast.CommentGroup) span {
	return span{start: s.offset(group.Pos()), end: s.offset(group.End())}
}

func (s *source) keptSpans(allowPackageDoc bool) []span {
	whole := map[*ast.CommentGroup]bool{}
	for _, group := range cgoPreambles(s.file) {
		whole[group] = true
	}
	if !allowPackageDoc && filepath.Base(s.name) == "doc.go" && s.file.Doc != nil {
		whole[s.file.Doc] = true
	}
	var kept []span
	for _, group := range s.file.Comments {
		if whole[group] {
			kept = append(kept, s.groupSpan(group))
			continue
		}
		inNosec := false
		for _, c := range group.List {
			inNosec = inNosec || startsNosec(c)
			if inNosec || isToolDirective(c.Text) {
				kept = append(kept, span{start: s.offset(c.Pos()), end: s.offset(c.End())})
			}
		}
	}
	return kept
}

func (s *source) survivors(opts CompareOptions) ([]survivor, error) {
	spans := s.keptSpans(opts.AllowPackageDoc)
	survivors := make([]survivor, 0, len(spans))
	for _, kept := range spans {
		place, ok := s.comments[kept.start]
		if !ok {
			return nil, fmt.Errorf("%s: no comment token at offset %d", s.name, kept.start)
		}
		survivors = append(survivors, survivor{text: string(s.src[kept.start:kept.end]), place: place})
	}
	return survivors, nil
}

func cgoPreambles(file *ast.File) []*ast.CommentGroup {
	var preambles []*ast.CommentGroup
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.IMPORT {
			continue
		}
		for _, spec := range gen.Specs {
			imp, ok := spec.(*ast.ImportSpec)
			if !ok || !importsC(imp) {
				continue
			}
			if len(gen.Specs) == 1 && gen.Doc != nil {
				preambles = append(preambles, gen.Doc)
			}
			if imp.Doc != nil {
				preambles = append(preambles, imp.Doc)
			}
		}
	}
	return preambles
}

func importsC(imp *ast.ImportSpec) bool {
	path, err := strconv.Unquote(imp.Path.Value)
	return err == nil && path == "C"
}

func isToolDirective(text string) bool {
	if strings.HasPrefix(text, "/*line ") {
		return true
	}
	body, ok := strings.CutPrefix(text, "//")
	if !ok {
		return false
	}
	return isGoDirective(body) || isNolint(text) || strings.HasPrefix(strings.TrimSpace(body), "+build")
}

var golangciNolint = regexp.MustCompile(`^nolint( |:|$)`)

func isNolint(text string) bool {
	return golangciNolint.MatchString(strings.TrimLeft(text, "/ "))
}

func startsNosec(c *ast.Comment) bool {
	text := (&ast.CommentGroup{List: []*ast.Comment{c}}).Text()
	for line := range strings.Lines(text) {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "#nosec") {
			return true
		}
	}
	return false
}

func isGoDirective(body string) bool {
	if strings.HasPrefix(body, "line ") || strings.HasPrefix(body, "extern ") || strings.HasPrefix(body, "export ") {
		return true
	}
	colon := strings.Index(body, ":")
	if colon <= 0 || colon+1 >= len(body) {
		return false
	}
	for i := 0; i <= colon+1; i++ {
		if i == colon {
			continue
		}
		b := body[i]
		if ('a' > b || b > 'z') && ('0' > b || b > '9') {
			return false
		}
	}
	return true
}
