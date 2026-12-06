package signet_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type muxRegistration struct {
	file      string
	function  string
	call      string
	overTable bool
}

func signetMuxRegistrations(t *testing.T) []muxRegistration {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []muxRegistration
	fset := token.NewFileSet()
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		body, err := os.ReadFile(path) //nolint:gosec // G304: a path globbed from the package's own directory
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, path, body, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var tableRanges []*ast.RangeStmt
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if r, ok := n.(*ast.RangeStmt); ok && isRoutesCall(r.X) {
					tableRanges = append(tableRanges, r)
				}
				return true
			})
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				var name string
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if n.Sel.Name == "ServeMux" || n.Sel.Name == "NewServeMux" {
						name = n.Sel.Name
					}
				case *ast.CallExpr:
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc") {
						name = sel.Sel.Name
					}
				}
				if name == "" {
					return true
				}
				overTable := false
				for _, r := range tableRanges {
					if n.Pos() >= r.Body.Pos() && n.End() <= r.Body.End() {
						overTable = true
					}
				}
				found = append(found, muxRegistration{file: path, function: fn.Name.Name, call: name, overTable: overTable})
				return true
			})
		}
	}
	return found
}

func isRoutesCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "routes"
}

func TestHTTPRouteTableIsTheOnlyServedRegistration(t *testing.T) {
	t.Parallel()
	registrations := signetMuxRegistrations(t)
	var mux, handles int
	for _, r := range registrations {
		if r.function != "NewHTTPHandler" {
			t.Errorf("%s: %s registers HTTP routes through %s outside NewHTTPHandler", r.file, r.function, r.call)
			continue
		}
		switch r.call {
		case "NewServeMux":
			mux++
		case "Handle", "HandleFunc":
			handles++
			if !r.overTable {
				t.Errorf("%s: NewHTTPHandler calls %s outside its loop over h.routes()", r.file, r.call)
			}
		default:
			t.Errorf("%s: NewHTTPHandler names http.%s beside its one NewServeMux", r.file, r.call)
		}
	}
	if mux != 1 || handles != 1 {
		t.Fatalf("NewHTTPHandler makes %d muxes and %d registrations, want one mux mounting only h.routes()", mux, handles)
	}
}
