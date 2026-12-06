package store

import (
	"go/ast"
	"go/token"
	"path"
	"testing"
)

func TestRFC3339NanoRoutedThroughHelpers(t *testing.T) {
	t.Parallel()

	allowed := map[string]bool{
		"pairing.go:formatTime": true,
		"pairing.go:parseTime":  true,
	}

	parsed, err := daemonSources()
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range parsed.sources {
		if path.Dir(source.rel) != "internal/store" {
			continue
		}
		name, file := path.Base(source.rel), source.file
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "RFC3339Nano" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "time" {
				return true
			}
			key := name + ":" + enclosingFuncName(file, sel.Pos())
			if !allowed[key] {
				t.Errorf("time.RFC3339Nano used at %s (%s): route it through formatTime/parseTime, or extend the allowed list with a justification",
					parsed.positionAs(sel.Pos(), name), key)
			}
			return true
		})
	}
}

func enclosingFuncName(file *ast.File, pos token.Pos) string {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Body != nil && fn.Body.Pos() <= pos && pos <= fn.Body.End() {
			return fn.Name.Name
		}
	}
	return "<file-scope>"
}
