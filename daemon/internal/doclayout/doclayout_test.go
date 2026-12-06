package doclayout

import (
	"errors"
	"fmt"
	"go/doc/comment"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var requiredLayouts = []string{
	"domain",
	"engine",
	"exec",
	"exec/fake",
	"exec/fake/forge",
	"export",
	"importer",
	"verify",
	"ward",
}

func TestLayoutSectionsMatchFiles(t *testing.T) {
	packageDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	internalDir := filepath.Dir(packageDir)
	daemonRoot := filepath.Dir(internalDir)

	checked := map[string]bool{}
	err = filepath.WalkDir(daemonRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != daemonRoot && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() != "doc.go" {
			return nil
		}
		dir := filepath.Dir(path)
		name, err := filepath.Rel(internalDir, dir)
		if err != nil || strings.HasPrefix(name, "..") {
			name, err = filepath.Rel(daemonRoot, dir)
			if err != nil {
				return err
			}
		}
		name = filepath.ToSlash(name)

		text, err := packageDocText(path)
		if err != nil {
			return err
		}
		listed, found, err := layoutFiles(text)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return nil
		}
		if !found {
			return nil
		}
		checked[name] = true
		actual, err := packageFiles(dir)
		if err != nil {
			return err
		}
		missing, stale := compareLayout(listed, actual)
		for _, file := range missing {
			t.Errorf("%s: %s is not in the doc.go layout section", name, file)
		}
		for _, file := range stale {
			t.Errorf("%s: the doc.go layout section lists %s, which is not in the package", name, file)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", daemonRoot, err)
	}
	for _, name := range requiredLayouts {
		if !checked[name] {
			t.Errorf("%s: doc.go has no layout section (a paragraph starting with Layout followed by a list); this package is required to keep one", name)
		}
	}
}

func packageDocText(path string) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.PackageClauseOnly|parser.ParseComments)
	if err != nil {
		return "", err
	}
	if file.Doc == nil {
		return "", nil
	}
	return file.Doc.Text(), nil
}

func packageFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") || name == "doc.go" {
			continue
		}
		files = append(files, name)
	}
	return files, nil
}

func layoutFiles(docText string) (files []string, found bool, err error) {
	var p comment.Parser
	blocks := p.Parse(docText).Content
	for i, block := range blocks {
		para, ok := block.(*comment.Paragraph)
		if !ok || i+1 >= len(blocks) || !strings.HasPrefix(plainText(para.Text), "Layout") {
			continue
		}
		list, ok := blocks[i+1].(*comment.List)
		if !ok {
			continue
		}
		if found {
			return nil, false, errors.New("doc.go has more than one layout section")
		}
		found = true
		for _, item := range list.Items {
			names, err := itemFiles(item)
			if err != nil {
				return nil, false, err
			}
			files = append(files, names...)
		}
	}
	return files, found, nil
}

func itemFiles(item *comment.ListItem) ([]string, error) {
	var text string
	if len(item.Content) > 0 {
		if para, ok := item.Content[0].(*comment.Paragraph); ok {
			text = plainText(para.Text)
		}
	}
	var files []string
	for _, field := range strings.Fields(text) {
		name, more := strings.CutSuffix(field, ",")
		if !strings.HasSuffix(name, ".go") {
			break
		}
		files = append(files, name)
		if !more {
			break
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("layout item %q does not start with a .go file name", firstLine(text))
	}
	return files, nil
}

func plainText(texts []comment.Text) string {
	var b strings.Builder
	for _, t := range texts {
		switch t := t.(type) {
		case comment.Plain:
			b.WriteString(string(t))
		case comment.Italic:
			b.WriteString(string(t))
		case *comment.Link:
			b.WriteString(plainText(t.Text))
		case *comment.DocLink:
			b.WriteString(plainText(t.Text))
		}
	}
	return b.String()
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func compareLayout(listed, actual []string) (missing, stale []string) {
	for _, file := range actual {
		if !slices.Contains(listed, file) {
			missing = append(missing, file)
		}
	}
	for _, file := range listed {
		if !slices.Contains(actual, file) && !slices.Contains(stale, file) {
			stale = append(stale, file)
		}
	}
	slices.Sort(missing)
	slices.Sort(stale)
	return missing, stale
}
