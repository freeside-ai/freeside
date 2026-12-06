package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type daemonSource struct {
	rel  string
	file *ast.File
}

type daemonParse struct {
	fset    *token.FileSet
	sources []daemonSource
}

var daemonSources = sync.OnceValues(func() (daemonParse, error) {
	root := filepath.Join("..", "..")
	parsed := daemonParse{fset: token.NewFileSet()}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(parsed.fset, path, nil, 0)
		if err != nil {
			return err
		}
		parsed.sources = append(parsed.sources, daemonSource{rel: filepath.ToSlash(relative), file: file})
		return nil
	})
	return parsed, err
})

func (p daemonParse) positionAs(pos token.Pos, filename string) string {
	position := p.fset.Position(pos)
	position.Filename = filename
	return position.String()
}
