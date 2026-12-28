package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 2 {
		return fmt.Errorf("usage: count-prompt-prose <root>")
	}
	var paths []string
	if err := json.NewDecoder(os.Stdin).Decode(&paths); err != nil {
		return err
	}
	counts := make(map[string]int)
	for _, path := range paths {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(os.Args[1], path), nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if count := countPromptProse(file); count > 0 {
			counts[path] = count
		}
	}
	return json.NewEncoder(os.Stdout).Encode(counts)
}

func countPromptProse(file *ast.File) int {
	count := 0
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil {
			continue
		}
		name := fn.Name.Name
		if !strings.HasPrefix(name, "Test") || !(strings.Contains(name, "Prompt") || strings.Contains(name, "Instruction")) {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if ok && sel.Sel.Name == "Contains" {
				if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok && id.Name == "strings" {
					count++
				}
			}
			return true
		})
	}
	return count
}
