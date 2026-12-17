package envvars

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

func TestEveryExportedConstantIsGenerated(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "envvars.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if !name.IsExported() || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				found++
				if !IsGenerated(nil, val) && !IsAppHost(val) {
					t.Errorf("exported constant %s = %q is missing from AllFixed", name.Name, val)
				}
			}
		}
	}
	if found == 0 {
		t.Fatal("found no exported envvar constants")
	}
	if !IsGenerated([]string{"billing"}, "DOPPEL_FAKE_BILLING_URL") {
		t.Fatal("dynamic HTTP fake URL was not recognized as generated")
	}
	if IsGenerated([]string{"billing"}, "USER_SECRET") {
		t.Fatal("non-doppel variable was reported as generated")
	}
}
