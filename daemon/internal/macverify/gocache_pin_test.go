package macverify

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"testing"
)

func TestGoToolchainVersionMatchesTheProjectImagePin(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "projectimage", "go_toolchain.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var pinned string
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if name.Name != "goToolchainVersion" || i >= len(spec.Values) {
				continue
			}
			if lit, ok := spec.Values[i].(*ast.BasicLit); ok {
				pinned, _ = strconv.Unquote(lit.Value)
			}
		}
		return true
	})
	if pinned == "" {
		t.Fatal("projectimage's goToolchainVersion is not a string constant in go_toolchain.go")
	}
	if pinned != goToolchainVersion {
		t.Fatalf("slots run Go %s but project images pin Go %s; move both pins together", goToolchainVersion, pinned)
	}
}
