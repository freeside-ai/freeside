package signet_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

func routeTableLoops(t *testing.T) []*ast.RangeStmt {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "http.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var loops []*ast.RangeStmt
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "NewHTTPHandler" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if r, ok := n.(*ast.RangeStmt); ok && isRoutesCall(r.X) {
				loops = append(loops, r)
			}
			return true
		})
	}
	return loops
}

func registersEntryAsIs(loop *ast.RangeStmt) bool {
	value, ok := loop.Value.(*ast.Ident)
	if !ok || len(loop.Body.List) != 1 {
		return false
	}
	statement, ok := loop.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := statement.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 2 {
		return false
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "Handle" {
		return false
	}
	for index, field := range []string{"pattern", "handler"} {
		selector, ok := call.Args[index].(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != field {
			return false
		}
		owner, ok := selector.X.(*ast.Ident)
		if !ok || owner.Name != value.Name {
			return false
		}
	}
	return true
}

func TestHTTPRouteTableMountsEachEntrysOwnPatternAndHandler(t *testing.T) {
	t.Parallel()
	loops := routeTableLoops(t)
	if len(loops) != 1 {
		t.Fatalf("NewHTTPHandler ranges over h.routes() %d times, want once", len(loops))
	}
	if !registersEntryAsIs(loops[0]) {
		t.Fatal("NewHTTPHandler's loop over h.routes() must do nothing but mux.Handle(route.pattern, route.handler)")
	}
}
