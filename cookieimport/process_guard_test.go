package cookieimport

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestNoKeySubprocess(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		aliases := map[string]bool{}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if path == "os/exec" {
				alias := "exec"
				if imp.Name != nil {
					alias = imp.Name.Name
				}
				aliases[alias] = true
			}
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || !aliases[pkg.Name] || (sel.Sel.Name != "Command" && sel.Sel.Name != "CommandContext") {
					return true
				}
				i := 0
				if sel.Sel.Name == "CommandContext" {
					i = 1
				}
				allowed := false
				if len(call.Args) > i {
					if tool, ok := call.Args[i].(*ast.CallExpr); ok && len(tool.Args) == 1 {
						if id, ok := tool.Fun.(*ast.Ident); ok && id.Name == "systemTool" {
							if lit, ok := tool.Args[0].(*ast.BasicLit); ok {
								value, _ := strconv.Unquote(lit.Value)
								allowed = value == "sqlite3" && fn.Name.Name == "query"
							}
						}
					}
				}
				if !allowed {
					t.Errorf("%s: external command is not the sqlite3 reader", fset.Position(call.Pos()))
				}
				return true
			})
		}
	}
}
