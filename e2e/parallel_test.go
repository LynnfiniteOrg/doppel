package e2e

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

var serialTests = map[string]string{
	"TestForkIsFastAndSmall":             "holds a fork to a time limit",
	"TestCheckMultiParallelWallTime":     "compares two wall times",
	"TestStreamPerRequestBackgroundWork": "needs two requests to arrive within 500 ms",
	"TestAppIdleAfterResponse":           "the app has two seconds to be idle, and a request 250 ms to beat background work",
	"TestDirectRequestWaitsForTheApp":    "the same two limits as TestAppIdleAfterResponse",
	"TestNativeTCPIsolation":             "gives a host prober 400 ms to make its attempts",
	"TestGcalFake":                       "the app must store a watch before the fake's first notification for it arrives",
	"TestPublicGhost":                    "downloads and builds a public app",
	"TestPublicPocketBase":               "downloads and builds a public app",
	"TestPublicRealWorld":                "downloads and builds a public app",
}

func checkParallel() error {
	dir := filepath.Join(repoRoot, "e2e")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var problems []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		found, err := parallelProblems(entry.Name(), src, serialTests, seen)
		if err != nil {
			return err
		}
		problems = append(problems, found...)
	}
	if len(seen) == 0 {
		return fmt.Errorf("no tests in %s", dir)
	}
	for name := range serialTests {
		if !seen[name] {
			problems = append(problems, "serialTests lists "+name+", which is not a test")
		}
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return errors.New("the tests were not run (see serialTests in e2e/parallel_test.go):\n  " + strings.Join(problems, "\n  "))
}

func parallelProblems(file string, src []byte, serial map[string]string, seen map[string]bool) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var problems []string
	opening := map[*ast.SelectorExpr]bool{}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || !isTest(fn, testingName(f)) {
			continue
		}
		name := fn.Name.Name
		seen[name] = true
		first := openingParallel(fn)
		if first != nil {
			opening[first] = true
		}
		_, listed := serial[name]
		switch {
		case first != nil && listed:
			problems = append(problems, fmt.Sprintf("%s: %s calls t.Parallel() and is listed in serialTests", file, name))
		case first == nil && !listed:
			problems = append(problems, fmt.Sprintf("%s: %s should call t.Parallel() first, or be listed in serialTests with the reason", file, name))
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Parallel" && !opening[sel] {
			problems = append(problems, fmt.Sprintf("%s: only a top-level test's first statement mentions Parallel; this is in a subtest, a helper or later in a test",
				fset.Position(sel.Sel.Pos())))
		}
		return true
	})
	return problems, nil
}

func testingName(f *ast.File) string {
	for _, imp := range f.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path != "testing" {
			continue
		}
		if imp.Name == nil {
			return "testing"
		}
		return imp.Name.Name
	}
	return ""
}

func isTest(fn *ast.FuncDecl, testing string) bool {
	rest, ok := strings.CutPrefix(fn.Name.Name, "Test")
	if !ok || fn.Recv != nil || fn.Body == nil || fn.Name.Name == "TestMain" {
		return false
	}
	if r, _ := utf8.DecodeRuneInString(rest); rest != "" && unicode.IsLower(r) {
		return false
	}
	params := fn.Type.Params.List
	if len(params) != 1 || len(params[0].Names) > 1 || fn.Type.Results != nil {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch typ := star.X.(type) {
	case *ast.Ident:
		return testing == "." && typ.Name == "T"
	case *ast.SelectorExpr:
		pkg, ok := typ.X.(*ast.Ident)
		return ok && testing != "" && pkg.Name == testing && typ.Sel.Name == "T"
	}
	return false
}

func openingParallel(fn *ast.FuncDecl) *ast.SelectorExpr {
	names := fn.Type.Params.List[0].Names
	if len(names) != 1 || len(fn.Body.List) == 0 {
		return nil
	}
	stmt, ok := fn.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return nil
	}
	call, ok := stmt.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Parallel" {
		return nil
	}
	if t, ok := sel.X.(*ast.Ident); !ok || t.Name != names[0].Name {
		return nil
	}
	return sel
}

func TestParallelRule(t *testing.T) {
	t.Parallel()
	const head = "package e2e\nimport \"testing\"\n"
	for _, c := range []struct {
		name, src string
		problems  int
	}{
		{"parallel first", head + "func TestA(t *testing.T) { t.Parallel(); t.Log() }", 0},
		{"listed as serial", head + "func TestSerial(t *testing.T) { t.Log() }", 0},
		{"neither", head + "func TestA(t *testing.T) { t.Log() }", 1},
		{"both", head + "func TestSerial(t *testing.T) { t.Parallel() }", 1},
		{"not first", head + "func TestA(t *testing.T) { t.Log(); t.Parallel() }", 2},
		{"in a subtest", head + "func TestA(t *testing.T) { t.Parallel(); t.Run(\"x\", func(t *testing.T) { t.Parallel() }) }", 1},
		{"in a helper", head + "func TestA(t *testing.T) { t.Parallel() }\nfunc helper(t *testing.T) { t.Parallel() }", 1},
		{"as a value", head + "func TestA(t *testing.T) { t.Parallel(); p := t.Parallel; p() }", 1},
		{"on another test", head + "var other *testing.T\nfunc TestA(t *testing.T) { other.Parallel() }", 2},
		{"not tests", head + "func Testdata(t *testing.T) {}\nfunc TestMain(m *testing.M) {}\nfunc TestHelper(t *testing.T, n int) {}", 0},
		{"an alias", "package e2e\nimport tt \"testing\"\nfunc TestA(t *tt.T) { t.Log() }", 1},
		{"a dot import", "package e2e\nimport . \"testing\"\nfunc TestA(t *T) { t.Parallel() }", 0},
		{"another package's T", "package e2e\nimport \"testing\"\nfunc TestA(t *other.T) {}", 0},
	} {
		seen := map[string]bool{}
		got, err := parallelProblems("x_test.go", []byte(c.src), map[string]string{"TestSerial": "for the test"}, seen)
		if err != nil || len(got) != c.problems {
			t.Errorf("%s: %d problems, want %d: %v %v", c.name, len(got), c.problems, got, err)
		}
	}
}
