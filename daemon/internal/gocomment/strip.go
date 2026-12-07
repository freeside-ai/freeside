package gocomment

import (
	"bytes"
	"go/ast"
	"slices"

	"mvdan.cc/gofumpt/format"
)

type Options struct {
	LangVersion string
	ModulePath  string
}

func Strip(name string, src []byte, opts Options) (stripped []byte, generated bool, err error) {
	parsed, err := parse(name, src)
	if err != nil {
		return nil, false, err
	}
	if ast.IsGenerated(parsed.file) {
		return src, true, nil
	}
	removed := parsed.removableSpans()
	if len(removed) == 0 {
		return src, false, nil
	}
	formatted, err := format.Source(removeSpans(src, removed), format.Options{
		LangVersion: opts.LangVersion,
		ModulePath:  opts.ModulePath,
	})
	if err != nil {
		return nil, false, err
	}
	return formatted, false, nil
}

func (s *source) removableSpans() []span {
	kept := s.keptSpans(false)
	var removed []span
	for _, group := range s.file.Comments {
		for _, c := range group.List {
			start := s.offset(c.Pos())
			if !slices.ContainsFunc(kept, func(k span) bool { return k.start <= start && start < k.end }) {
				removed = append(removed, span{start: start, end: s.offset(c.End())})
			}
		}
	}
	return removed
}

func removeSpans(src []byte, removed []span) []byte {
	var out bytes.Buffer
	var touched []int
	prev := 0
	for _, r := range removed {
		out.Write(src[prev:r.start])
		touched = append(touched, out.Len())
		out.Write(replacement(src[r.start:r.end]))
		touched = append(touched, out.Len())
		prev = r.end
	}
	out.Write(src[prev:])
	return dropEmptiedLines(out.Bytes(), touched)
}

func replacement(comment []byte) []byte {
	switch {
	case bytes.HasPrefix(comment, []byte("//")):
		return nil
	case bytes.ContainsRune(comment, '\n'):
		return []byte("\n")
	default:
		return []byte(" ")
	}
}

func dropEmptiedLines(text []byte, touched []int) []byte {
	var out bytes.Buffer
	next := 0
	for start := 0; start < len(text); {
		end := bytes.IndexByte(text[start:], '\n')
		if end < 0 {
			end = len(text)
		} else {
			end += start
		}
		line := text[start:end]
		isTouched := false
		for next < len(touched) && touched[next] <= end {
			if touched[next] >= start {
				isTouched = true
			}
			next++
		}
		if !isTouched || len(bytes.TrimSpace(line)) > 0 {
			out.Write(line)
			if end < len(text) {
				out.WriteByte('\n')
			}
		}
		start = end + 1
	}
	return out.Bytes()
}
