package main

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const modulePrefix = "github.com/LynnfiniteOrg/doppel/"

type Finding struct {
	Rule    string `json:"rule"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

func (f Finding) String() string {
	return fmt.Sprintf("%s:%d: [%s] %s; fix: %s", f.File, f.Line, f.Rule, f.Message, f.Fix)
}

func finding(rule, file string, line int, msg, fix string) Finding {
	return Finding{Rule: rule, File: file, Line: line, Message: msg, Fix: fix}
}

type importSite struct {
	file string
	line int
}

func importPath(imp *ast.ImportSpec) (string, bool) {
	return unquoteLit(imp.Path)
}

func resolveRoot(root string) (string, bool, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", false, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", false, err
	}
	if !info.IsDir() {
		return "", false, fmt.Errorf("%s is not a directory", root)
	}
	for cur := abs; ; cur = filepath.Dir(cur) {
		if _, err := os.Stat(filepath.Join(cur, "go.mod")); err == nil {
			return cur, true, nil
		}
		if filepath.Dir(cur) == cur {
			return abs, false, nil
		}
	}
}

func skipDir(rel, name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
		name == "vendor" || name == "node_modules" || name == "testdata" || rel == "bin"
}

func Check(root string) ([]Finding, error) {
	resolved, hasModule, err := resolveRoot(root)
	if err != nil {
		return nil, err
	}
	var findings []Finding
	fset := token.NewFileSet()
	graph := map[string]map[string]importSite{}
	var engineFiles []*goFile

	err = filepath.WalkDir(resolved, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(resolved, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir() && rel != "." && skipDir(rel, d.Name()):
			return filepath.SkipDir
		case d.IsDir(), !strings.HasSuffix(d.Name(), ".go"), strings.HasPrefix(rel, "tools/doppellint/"):
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(fset, p, src, parser.ParseComments)
		if err != nil {
			findings = append(findings, finding("parse", rel, 1, fmt.Sprintf("failed to parse Go file: %v", err), "fix Go syntax errors in this file"))
			return nil
		}
		source := goFile{File: file, path: rel, fset: fset, test: strings.HasSuffix(rel, "_test.go")}
		source.aliases = source.checkImports(graph)
		source.checkCalls(source.aliases)
		source.checkComments()
		source.checkStrings()
		source.checkFakeDeterminism(source.aliases)
		source.checkE2EEnv()
		source.checkTestRigor()
		source.checkNilMapUnmarshal()
		findings = append(findings, source.findings...)
		if !source.test && strings.HasPrefix(rel, "internal/engine/") {
			engineFiles = append(engineFiles, &source)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	findings = append(findings, checkForkMoveSnapLock(engineFiles)...)
	findings = append(findings, checkDiffTransitiveDrivers(graph)...)
	a := &anchors{root: resolved, strict: hasModule, fset: token.NewFileSet(), parsed: map[string]*ast.File{}}
	for _, check := range []func(*anchors) ([]Finding, error){
		checkReportSections,
		checkErrorCodeDocs,
		checkSavedCheckSchema,
		checkCLIJSON,
		checkCLIDocs,
		checkModels,
		checkFakeDocs,
		checkFakeHygiene,
		checkE2ECoverage,
		checkMarkdownLinks,
		checkForbiddenRefs,
	} {
		found, err := check(a)
		if err != nil {
			return nil, err
		}
		findings = append(findings, found...)
	}

	slices.SortFunc(findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Rule, b.Rule))
	})
	return findings, nil
}

type goFile struct {
	*ast.File
	path     string
	fset     *token.FileSet
	test     bool
	aliases  map[string]string
	findings []Finding
}

func (f *goFile) add(rule string, pos token.Pos, msg, fix string) {
	f.findings = append(f.findings, finding(rule, f.path, f.fset.Position(pos).Line, msg, fix))
}

func (f *goFile) checkImports(graph map[string]map[string]importSite) map[string]string {
	dir, aliases := path.Dir(f.path), map[string]string{}
	if !f.test && graph[dir] == nil {
		graph[dir] = map[string]importSite{}
	}
	for _, imp := range f.Imports {
		ip, ok := importPath(imp)
		if !ok {
			continue
		}
		if _, seen := graph[dir][ip]; !f.test && !seen {
			graph[dir][ip] = importSite{f.path, f.fset.Position(imp.Pos()).Line}
		}
		name := path.Base(ip)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name != "_" && name != "." {
			aliases[name] = ip
		}
		switch {
		case strings.HasPrefix(ip, "modernc.org/sqlite") && !strings.HasPrefix(f.path, "internal/state/sqlite/"):
			f.add("stateimports", imp.Pos(), fmt.Sprintf("package imports SQLite driver %q outside internal/state/sqlite", ip),
				"access SQLite through internal/state.State (internal/state/adapters)")
		case strings.HasPrefix(ip, "github.com/jackc/pgx") && !strings.HasPrefix(f.path, "internal/state/postgres/"):
			f.add("stateimports", imp.Pos(), fmt.Sprintf("package imports Postgres driver %q outside internal/state/postgres", ip),
				"access Postgres through internal/state.State (internal/state/adapters)")
		case ip == "database/sql" && strings.HasPrefix(f.path, "internal/diff/"):
			f.add("stateimports", imp.Pos(), "internal/diff must not depend on database/sql",
				"compare state.Table values without importing database/sql")
		case strings.HasPrefix(f.path, "internal/models/") && strings.HasPrefix(ip, modulePrefix):
			f.add("modelimports", imp.Pos(), fmt.Sprintf("internal/models must not import %q", ip),
				"keep formal models independent of engine and app packages")
		case !f.test && strings.HasPrefix(f.path, "internal/fakes/") && (ip == "math/rand" || ip == "math/rand/v2" || (ip == "crypto/rand" && f.path != "internal/fakes/httpfake/http.go")):
			f.add("fakedeterminism", imp.Pos(), fmt.Sprintf("fake package imports nondeterministic %q", ip),
				"derive IDs and values from counters in state or h.Clock()")
		}
	}
	return aliases
}

func isUnixOnlyFile(rel string, file *ast.File) bool {
	base := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(rel), ".go"), "_test")
	for _, part := range strings.Split(base, "_")[1:] {
		switch part {
		case "linux", "darwin", "freebsd", "openbsd", "netbsd", "dragonfly", "solaris", "aix":
			return true
		}
	}
	for _, cg := range file.Comments {
		if cg.Pos() > file.Package {
			break
		}
		for _, c := range cg.List {
			text := strings.TrimSpace(c.Text)
			if !strings.HasPrefix(text, "//go:build ") && !strings.HasPrefix(text, "// +build ") {
				continue
			}
			if expr, err := constraint.Parse(text); err == nil && !expr.Eval(func(tag string) bool { return tag == "windows" }) {
				return true
			}
		}
	}
	return false
}

var (
	allowedGoDirective     = regexp.MustCompile(`^//go:(?:build|embed|generate|noinline|nosplit|linkname|wasmimport|wasmexport|norace|notinheap|uintptrescapes)(?:[ \t]|$)`)
	allowedExportDirective = regexp.MustCompile(`^//export [A-Za-z_][A-Za-z0-9_]*$`)
)

func (f *goFile) checkComments() {
	cgo := slices.IndexFunc(f.Imports, func(imp *ast.ImportSpec) bool {
		ip, _ := importPath(imp)
		return ip == "C"
	})
	var examples []*ast.BlockStmt
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil && strings.HasPrefix(fn.Name.Name, "Example") {
			examples = append(examples, fn.Body)
		}
	}
	for _, cg := range f.Comments {
		if cgo >= 0 && cg.End() < f.Imports[cgo].Pos() && cg.Pos() > f.Package {
			continue
		}
		first := strings.TrimSpace(cg.List[0].Text)
		if (strings.HasPrefix(first, "// Output:") || strings.HasPrefix(first, "// Unordered output:")) &&
			slices.ContainsFunc(examples, func(b *ast.BlockStmt) bool { return b.Pos() <= cg.Pos() && cg.Pos() <= b.End() }) {
			continue
		}
		for _, c := range cg.List {
			text := strings.TrimSpace(c.Text)
			switch {
			case allowedGoDirective.MatchString(text), strings.HasPrefix(text, "//line "):
			case strings.HasPrefix(text, "// Code generated ") && strings.HasSuffix(text, " DO NOT EDIT."):
			case strings.HasPrefix(text, "// +build ") && c.Pos() < f.Package:
			case cgo >= 0 && allowedExportDirective.MatchString(text):
			default:
				f.add("nocomments", c.Pos(),
					"prose comment in Go source violates /no-comments",
					"delete comments that restate code; encode constraints in types, names, constants, formal models, or doppellint rules")
			}
		}
	}
}

func isDatabaseDriver(ip string) bool {
	return strings.HasPrefix(ip, "modernc.org/sqlite") || strings.HasPrefix(ip, "github.com/jackc/pgx")
}

func checkDiffTransitiveDrivers(graph map[string]map[string]importSite) []Finding {
	const start = "internal/diff"
	visited := map[string]bool{modulePrefix + start: true}
	queue := []string{start}
	var out []Finding
	for i := 0; i < len(queue); i++ {
		for ip, site := range graph[queue[i]] {
			if visited[ip] {
				continue
			}
			visited[ip] = true
			switch {
			case isDatabaseDriver(ip):
				out = append(out, finding("stateimports", start, 1,
					fmt.Sprintf("internal/diff transitively depends on database driver %q via %s:%d", ip, site.file, site.line),
					"remove the transitive dependency from internal/diff onto state driver adapters"))
			case strings.HasPrefix(ip, modulePrefix):
				queue = append(queue, strings.TrimPrefix(ip, modulePrefix))
			}
		}
	}
	return out
}

var bannedShellCommands = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ash": true, "ksh": true,
	"cmd": true, "cmd.exe": true, "powershell": true, "powershell.exe": true, "pwsh": true, "pwsh.exe": true,
	"cp": true, "rm": true, "mv": true, "mkdir": true, "rmdir": true, "chmod": true, "chown": true, "ln": true,
	"tar": true, "find": true, "cat": true, "ls": true, "curl": true, "wget": true,
	"kill": true, "pkill": true, "ps": true, "sed": true, "awk": true, "grep": true,
}

func firstCommandArg(call *ast.CallExpr, aliases map[string]string) (ast.Expr, bool) {
	switch {
	case isImportSelector(call.Fun, aliases, "os/exec", "Command") && len(call.Args) >= 1:
		return call.Args[0], true
	case isImportSelector(call.Fun, aliases, "os/exec", "CommandContext") && len(call.Args) >= 2:
		return call.Args[1], true
	case isImportSelector(call.Fun, aliases, modulePrefix+"internal/proc", "Start") && len(call.Args) >= 1:
		if cl, ok := call.Args[0].(*ast.CompositeLit); ok && len(cl.Elts) >= 1 {
			return cl.Elts[0], true
		}
	}
	return nil, false
}

func (f *goFile) checkCalls(aliases map[string]string) {
	if !f.test {
		for n := range ast.Preorder(f.File) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				continue
			}
			if arg, ok := firstCommandArg(call, aliases); ok {
				if cmd, ok := unquoteLit(arg); ok {
					base := strings.ToLower(path.Base(strings.ReplaceAll(cmd, "\\", "/")))
					if bannedShellCommands[base] {
						f.add("noshellout", arg.Pos(), fmt.Sprintf("shell-out to %q violates cross-OS stdlib policy", cmd),
							"replace shell and coreutils calls with Go standard library operations")
					}
				}
			}
		}
	}
	allowSymlink := strings.HasPrefix(f.path, "internal/testutil/symlink/") || f.path == "e2e/helpers_test.go"
	allowExec := f.path == "tools/testui/discover.go" ||
		slices.ContainsFunc([]string{"internal/proc/", "internal/container/", "internal/shim/", "internal/state/postgres/"},
			func(prefix string) bool { return strings.HasPrefix(f.path, prefix) })
	if !f.test && allowExec {
		return
	}
	const procFix = "start subprocesses through internal/proc.Start"
	for n := range ast.Preorder(f.File) {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if !f.test && isImportSelector(n.Type, aliases, "os/exec", "Cmd") {
				f.add("rawexec", n.Pos(), "direct exec.Cmd bypasses Windows Job Objects and Unix process-group cleanup", procFix)
			}
		case *ast.CallExpr:
			isExec := isImportSelector(n.Fun, aliases, "os/exec", "Command", "CommandContext")
			switch {
			case !f.test && (isExec || isImportSelector(n.Fun, aliases, "os", "StartProcess")):
				f.add("rawexec", n.Pos(), "direct subprocess launch bypasses Windows Job Objects and Unix process-group cleanup", procFix)
			case f.test && isExec && isNpmStartCall(n, aliases):
				f.add("rawexec", n.Pos(), "exec.Command(\"npm\", ..., \"start\") leaves grandchild node processes running on Windows",
					"start long-lived app processes through internal/proc.Start")
			case f.test && !allowSymlink && isImportSelector(n.Fun, aliases, "os", "Symlink"):
				f.add("symlinks", n.Pos(), "direct os.Symlink call in test fails on Windows without Developer Mode",
					"call internal/testutil/symlink.Make(t, target, link) or symlink.TryMake(target, link) instead of os.Symlink")
			}
		}
	}
}

func isNpmStartCall(call *ast.CallExpr, aliases map[string]string) bool {
	offset := 0
	if isImportSelector(call.Fun, aliases, "os/exec", "CommandContext") {
		offset = 1
	}
	if len(call.Args) < offset+2 {
		return false
	}
	if name, ok := unquoteLit(call.Args[offset]); !ok || name != "npm" {
		return false
	}
	return slices.ContainsFunc(call.Args[offset+1:], func(arg ast.Expr) bool {
		s, ok := unquoteLit(arg)
		return ok && s == "start"
	})
}

func stringLits(file *ast.File, skipImports bool, visit func(lit *ast.BasicLit, s string)) {
	ast.Inspect(file, func(n ast.Node) bool {
		if _, isImport := n.(*ast.ImportSpec); isImport && skipImports {
			return false
		}
		lit, _ := n.(*ast.BasicLit)
		if s, ok := unquoteLit(lit); ok {
			visit(lit, s)
		}
		return true
	})
}

var userOrInternalDoppelEnv = map[string]bool{
	"DOPPEL_PG_BIN":                 true,
	"DOPPEL_PG_TEMPLATE_CACHE":      true,
	"DOPPEL_CLONE":                  true,
	"DOPPEL_MAX_CONCURRENT_RUNS":    true,
	"DOPPEL_POOL_SIZE":              true,
	"DOPPEL_SQLITE_WRITEBACK":       true,
	"DOPPEL_NODE_COMPILE_CACHE":     true,
	"DOPPEL_EPHEMERAL_DIR":          true,
	"DOPPEL_RUNTIME_SESSION":        true,
	"DOPPEL_PG_SLOTS":               true,
	"DOPPEL_REQUIRE_POSTGRES":       true,
	"DOPPEL_REQUIRE_CONTAINER":      true,
	"DOPPEL_PUBLIC_APPS":            true,
	"DOPPEL_CONTAINER_IMAGE":        true,
	"DOPPEL_UPDATE_REPORT_FIXTURES": true,
}

func (f *goFile) checkStrings() {
	if !f.test && (strings.HasPrefix(f.path, "cmd/") || strings.HasPrefix(f.path, "internal/")) {
		stringLits(f.File, true, func(lit *ast.BasicLit, s string) {
			if strings.Contains(s, "examples/booking") {
				f.add("nodemoimport", lit.Pos(), fmt.Sprintf("core Go code references demo path %q", s),
					"keep cmd/ and internal/ decoupled from examples/booking")
			}
		})
	}
	if !strings.HasPrefix(f.path, "internal/container/") && !isUnixOnlyFile(f.path, f.File) {
		stringLits(f.File, true, func(lit *ast.BasicLit, s string) {
			if s == "/tmp" || strings.HasPrefix(s, "/tmp/") {
				f.add("hardcodedtmp", lit.Pos(), fmt.Sprintf("hardcoded %q fails on Windows", s),
					"use os.TempDir() or t.TempDir() (or a //go:build !windows helper for short Unix socket paths)")
			}
		})
	}
	if f.test || strings.HasPrefix(f.path, "internal/envvars/") {
		return
	}
	isFakeKind := (strings.HasPrefix(f.path, "internal/fakes/") && filepath.Base(f.path) == "kind.go") || f.path == "internal/testutil/probefake/probefake.go"
	stringLits(f.File, false, func(lit *ast.BasicLit, s string) {
		name := strings.TrimSuffix(s, "=")
		switch {
		case !strings.HasPrefix(name, "DOPPEL_") || name == "DOPPEL_":
		case name == "DOPPEL_FAKE_", isFakeKind && strings.HasPrefix(name, "DOPPEL_FAKE_"), strings.HasPrefix(name, "DOPPEL_INTERNAL_"), strings.HasPrefix(name, "DOPPEL_TEST_"), userOrInternalDoppelEnv[name]:
		case strings.ContainsAny(name, " \t\n/\\${}"):
		default:
			f.add("doppelenv", lit.Pos(), fmt.Sprintf("hardcoded DOPPEL_* env var %q can drift from inputs.Generated", name),
				"define generated vars in internal/envvars (or allowlist user-facing knobs in tools/doppellint/lint.go)")
		}
	})
}

func (f *goFile) checkFakeDeterminism(aliases map[string]string) {
	if f.test || !strings.HasPrefix(f.path, "internal/fakes/") {
		return
	}
	allowTLS := strings.HasPrefix(f.path, "internal/fakes/fake/") || strings.HasPrefix(f.path, "internal/fakes/webpush/")
	for n := range ast.Preorder(f.File) {
		switch n := n.(type) {
		case *ast.CallExpr:
			switch {
			case f.path != "internal/fakes/mail/smtp.go" && isImportSelector(n.Fun, aliases, "time", "Now", "Since", "Until"):
				f.add("fakedeterminism", n.Pos(), "fake calls wall-clock time instead of h.Clock()",
					"use h.Clock() for timestamps and durations")
			case f.path != "internal/fakes/fakes.go" && isImportSelector(n.Fun, aliases, modulePrefix+"internal/fakes/webhook", "New"):
				f.add("fakedeterminism", n.Pos(), "fake constructs its own webhook queue instead of h.Webhooks",
					"deliver webhooks through h.Webhooks so every fake shares one queue")
			case isImportSelector(n.Fun, aliases, "net", "Listen") && len(n.Args) >= 2:
				netKind, ok1 := unquoteLit(n.Args[0])
				addr, ok2 := unquoteLit(n.Args[1])
				if !ok1 || (netKind != "unix" && (!ok2 || (!strings.HasPrefix(addr, "127.0.0.1:") && !strings.HasPrefix(addr, "[::1]:")))) {
					f.add("fakedeterminism", n.Pos(), "fake net.Listen must bind loopback 127.0.0.1 / [::1] or unix",
						"listen on 127.0.0.1:0 or use h.Serve / h.ServeStable")
				}
			}
		case *ast.SelectorExpr:
			if !allowTLS && n.Sel.Name == "TLS" {
				if id, ok := n.X.(*ast.Ident); !ok || aliases[id.Name] != "crypto/tls" {
					f.add("fakedeterminism", n.Pos(), "fake inspects TLS connection state outside webpush/fake host",
						"do not branch fake behavior or recordings on TLS session state")
				}
			}
		}
	}
}

func (f *goFile) checkE2EEnv() {
	if !f.test || !strings.HasPrefix(f.path, "e2e/") {
		return
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Name.Name == "TestMain" || (f.path == "e2e/helpers_test.go" && fn.Name.Name == "run") {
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
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if (id.Name == "os" && (sel.Sel.Name == "Setenv" || sel.Sel.Name == "Unsetenv" || sel.Sel.Name == "Chdir")) ||
				(sel.Sel.Name == "Setenv" || sel.Sel.Name == "Chdir") && id.Name == "t" {
				f.add("e2eparallel_env", call.Pos(), fmt.Sprintf("e2e helper/test %s mutates process-wide env/cwd via %s.%s", fn.Name.Name, id.Name, sel.Sel.Name),
					"pass environment variables and working directory per command/process instead of mutating process state")
			}
			return true
		})
	}
}

type anchors struct {
	root   string
	strict bool
	fset   *token.FileSet
	parsed map[string]*ast.File
}

func (a *anchors) read(rule, rel string) ([]byte, []Finding, error) {
	src, err := os.ReadFile(filepath.Join(a.root, filepath.FromSlash(rel)))
	switch {
	case err == nil:
		return append([]byte{}, src...), nil, nil
	case !os.IsNotExist(err):
		return nil, nil, err
	case a.strict:
		return nil, []Finding{finding(rule, rel, 1,
			fmt.Sprintf("missing %s anchor for %s rule", rel, rule),
			fmt.Sprintf("restore %s or update tools/doppellint/lint.go", rel))}, nil
	}
	return nil, nil, nil
}

func (a *anchors) goFiles(rule string, rels ...string) ([]*ast.File, []Finding, error) {
	files := make([]*ast.File, len(rels))
	for i, rel := range rels {
		if f, ok := a.parsed[rel]; ok {
			files[i] = f
			continue
		}
		src, miss, err := a.read(rule, rel)
		if src == nil || err != nil {
			return nil, miss, err
		}
		f, err := parser.ParseFile(a.fset, filepath.Join(a.root, filepath.FromSlash(rel)), src, 0)
		if err != nil {
			return nil, nil, err
		}
		a.parsed[rel], files[i] = f, f
	}
	return files, nil, nil
}

func checkReportSections(a *anchors) ([]Finding, error) {
	const reportRel, expectRel = "internal/diff/report.go", "internal/diff/expect.go"
	files, miss, err := a.goFiles("reportsections", reportRel, expectRel)
	if files == nil {
		return miss, err
	}
	report, expect := files[0], files[1]
	expectLits := map[string]bool{}
	stringLits(expect, false, func(_ *ast.BasicLit, s string) {
		expectLits[s] = true
	})
	nonBehavior := map[string]bool{"noise": true, "warnings": true, "stale_inputs": true}
	var out []Finding
	foundReport := false
	ast.Inspect(report, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != "Report" {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			return true
		}
		foundReport = true
		for _, field := range st.Fields.List {
			if _, isSlice := field.Type.(*ast.ArrayType); !isSlice {
				continue
			}
			tag := jsonTagName(field.Tag)
			if tag == "" || nonBehavior[tag] || expectLits[tag] {
				continue
			}
			fieldName := ""
			if len(field.Names) > 0 {
				fieldName = field.Names[0].Name
			}
			out = append(out, finding("reportsections", reportRel, a.fset.Position(field.Pos()).Line,
				fmt.Sprintf("diff.Report slice field %s (json %q) is not handled by expected changes", fieldName, tag),
				"add finding extraction in Report.Findings() and rule validation in internal/diff/expect.go"))
		}
		return false
	})
	if a.strict && !foundReport {
		out = append(out, finding("reportsections", reportRel, 1,
			"missing Report struct in internal/diff/report.go",
			"restore type Report struct or update tools/doppellint/lint.go"))
	}
	return out, nil
}

func extractMarkdownSection(doc, heading string) (string, bool) {
	var section strings.Builder
	found := false
	for line := range strings.SplitSeq(doc, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			if found {
				break
			}
			found = trimmed == heading
			continue
		}
		if found {
			section.WriteString(line + "\n")
		}
	}
	return strings.TrimSuffix(section.String(), "\n"), found
}

func errorCodeLiteral(vs *ast.ValueSpec, i int) (string, bool) {
	if ident, ok := vs.Type.(*ast.Ident); ok && ident.Name == "ErrorCode" {
		return unquoteLit(vs.Values[i])
	}
	if call, ok := vs.Values[i].(*ast.CallExpr); ok && len(call.Args) == 1 {
		if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "ErrorCode" {
			return unquoteLit(call.Args[0])
		}
	}
	return "", false
}

func checkErrorCodeDocs(a *anchors) ([]Finding, error) {
	const errorsRel, docsRel = "internal/engine/errors.go", "docs/cli.md"
	files, miss, err := a.goFiles("errorcodedocs", errorsRel)
	if files == nil {
		return miss, err
	}
	docsPath := filepath.Join(a.root, filepath.FromSlash(docsRel))
	docs, err := os.ReadFile(docsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	section, found := extractMarkdownSection(string(docs), "## Errors")
	if !found {
		return []Finding{finding("errorcodedocs", docsRel, 1,
			"missing `## Errors` section in docs/cli.md",
			"add an `## Errors` table documenting every engine.ErrorCode in docs/cli.md")}, nil
	}
	var out []Finding
	knownCodes := map[string]bool{}
	for _, decl := range files[0].Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names[:min(len(vs.Names), len(vs.Values))] {
				code, ok := errorCodeLiteral(vs, i)
				if !ok {
					continue
				}
				knownCodes[code] = true
				if !strings.Contains(section, "`"+code+"`") {
					out = append(out, finding("errorcodedocs", errorsRel, a.fset.Position(name.Pos()).Line,
						fmt.Sprintf("engine.ErrorCode %s (%q) is not documented in the Errors table of docs/cli.md", name.Name, code),
						fmt.Sprintf("add `%s` to the Errors table in docs/cli.md", code)))
				}
			}
		}
	}
	if a.strict && len(knownCodes) == 0 {
		out = append(out, finding("errorcodedocs", errorsRel, 1,
			"found no engine.ErrorCode constants in internal/engine/errors.go",
			"define ErrorCode constants in internal/engine/errors.go or update tools/doppellint/lint.go"))
	}
	for line := range strings.SplitSeq(section, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		parts := strings.Split(trimmed, "|")
		if len(parts) < 3 {
			continue
		}
		col := strings.TrimSpace(parts[1])
		for _, m := range backtickCodePattern.FindAllStringSubmatch(col, -1) {
			if code := m[1]; !knownCodes[code] {
				out = append(out, finding("errorcodedocs", docsRel, 1,
					fmt.Sprintf("docs/cli.md Errors table documents unknown code %q", code),
					fmt.Sprintf("remove stale error code %q from docs/cli.md or define it in internal/engine/errors.go", code)))
			}
		}
	}
	return out, nil
}

var backtickCodePattern = regexp.MustCompile("`([a-z0-9_]+)`")

func parseCLICommands(a *anchors, rule string) (map[string]string, string, []Finding, error) {
	const cliRel = "internal/cli/cli.go"
	files, miss, err := a.goFiles(rule, cliRel)
	if files == nil {
		return nil, "", miss, err
	}
	cmds := map[string]string{}
	var usage string
	ast.Inspect(files[0], func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
			return true
		}
		switch vs.Names[0].Name {
		case "usage":
			if s, ok := unquoteLit(vs.Values[0]); ok {
				usage = s
			}
		case "commands":
			cl, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				return true
			}
			for _, elt := range cl.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				name, ok := unquoteLit(kv.Key)
				if !ok {
					continue
				}
				if sel, ok := kv.Value.(*ast.SelectorExpr); ok {
					cmds[name] = sel.Sel.Name
				}
			}
		}
		return true
	})
	return cmds, usage, nil, nil
}

func isStdoutSelector(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "stdout"
}

func checkCLIJSON(a *anchors) ([]Finding, error) {
	cmds, _, miss, err := parseCLICommands(a, "clijson")
	if cmds == nil {
		return miss, err
	}
	cliDir := filepath.Join(a.root, "internal", "cli")
	entries, err := os.ReadDir(cliDir)
	if err != nil {
		if os.IsNotExist(err) && !a.strict {
			return nil, nil
		}
		return nil, err
	}
	methods := map[string]bool{}
	for name, method := range cmds {
		if name != "internal-http-capture" {
			methods[method] = true
		}
	}
	var out []Finding
	foundMethods := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		rel := "internal/cli/" + entry.Name()
		files, _, err := a.goFiles("clijson", rel)
		if err != nil {
			return nil, err
		}
		for _, decl := range files[0].Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil || !methods[fn.Name.Name] {
				continue
			}
			foundMethods[fn.Name.Name] = true
			hasJSONHelper := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if sel.Sel.Name == "print" || sel.Sel.Name == "announce" || sel.Sel.Name == "encode" {
					hasJSONHelper = true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "fmt" && strings.HasPrefix(sel.Sel.Name, "Fprint") && len(call.Args) >= 1 && isStdoutSelector(call.Args[0]) {
					out = append(out, finding("clijson", rel, a.fset.Position(call.Pos()).Line,
						fmt.Sprintf("command handler %s writes directly to c.stdout without JSON helper", fn.Name.Name),
						"route command output through c.print or c.announce so --json works consistently"))
				}
				return true
			})
			if !hasJSONHelper {
				out = append(out, finding("clijson", rel, a.fset.Position(fn.Pos()).Line,
					fmt.Sprintf("command handler %s does not call c.print, c.announce, or c.encode", fn.Name.Name),
					"route command output through c.print or c.announce"))
			}
		}
	}
	if a.strict && len(foundMethods) != len(methods) {
		for m := range methods {
			if !foundMethods[m] {
				out = append(out, finding("clijson", "internal/cli/cli.go", 1,
					fmt.Sprintf("CLI command method %s not found on *cmd", m),
					"ensure every command in commands maps to a *cmd method using c.print or c.announce"))
			}
		}
	}
	return out, nil
}

func checkCLIDocs(a *anchors) ([]Finding, error) {
	cmds, usage, miss, err := parseCLICommands(a, "clidocs")
	if cmds == nil {
		return miss, err
	}
	var out []Finding
	var public []string
	for name := range cmds {
		if name == "internal-http-capture" || name == "ls" {
			continue
		}
		public = append(public, name)
	}
	slices.Sort(public)
	for _, name := range public {
		if !strings.Contains(usage, "doppel "+name) {
			out = append(out, finding("clidocs", "internal/cli/cli.go", 1,
				fmt.Sprintf("command %q is missing from usage help string", name),
				fmt.Sprintf("document doppel %s in usage in internal/cli/cli.go", name)))
		}
	}
	docsRel := "docs/cli.md"
	docs, err := os.ReadFile(filepath.Join(a.root, filepath.FromSlash(docsRel)))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	docText := strings.ReplaceAll(string(docs), "\r\n", "\n")
	for _, name := range append(public, "doppellint") {
		if !strings.Contains(docText, "\n## "+name+"\n") && !strings.HasPrefix(docText, "## "+name+"\n") {
			out = append(out, finding("clidocs", docsRel, 1,
				fmt.Sprintf("missing ## %s section in docs/cli.md", name),
				fmt.Sprintf("add ## %s section to docs/cli.md", name)))
		}
	}
	return out, nil
}

func checkModels(a *anchors) ([]Finding, error) {
	modelsDir := filepath.Join(a.root, "internal", "models")
	entries, err := os.ReadDir(modelsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Finding
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, "_test.go") || name == "checker_test.go" || name == "helpers_test.go" {
			continue
		}
		rel := "internal/models/" + name
		files, _, err := a.goFiles("modelconventions", rel)
		if err != nil {
			return nil, err
		}
		var runModels []string
		type fnInfo struct {
			line int
			fn   *ast.FuncDecl
		}
		tests := map[string]fnInfo{}
		for _, decl := range files[0].Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil {
				continue
			}
			fname := fn.Name.Name
			if strings.HasPrefix(fname, "run") && strings.HasSuffix(fname, "Model") {
				runModels = append(runModels, strings.TrimSuffix(strings.TrimPrefix(fname, "run"), "Model"))
			}
			if strings.HasPrefix(fname, "Test") {
				tests[fname] = fnInfo{a.fset.Position(fn.Pos()).Line, fn}
			}
		}
		for _, model := range runModels {
			replayOK := false
			holdsOK := false
			for tname, info := range tests {
				if (strings.HasPrefix(tname, "Test"+model+"ModelReplays") || strings.HasPrefix(tname, "Test"+model+"Replays")) &&
					strings.Contains(tname, "Bug") && callsNamed(info.fn.Body, "replays") {
					replayOK = true
				}
				if (tname == "Test"+model+"ModelFixedProtocolHolds" || tname == "Test"+model+"FixedProtocolHolds") &&
					callsHoldsPositiveFloor(info.fn.Body) {
					holdsOK = true
				}
			}
			if !replayOK {
				out = append(out, finding("modelconventions", rel, 1,
					fmt.Sprintf("model %s lacks Test%sModelReplays*Bug* calling replays(...)", model, model),
					fmt.Sprintf("add Test%sModelReplays...Bugs(t *testing.T) calling replays(...)", model)))
			}
			if !holdsOK {
				out = append(out, finding("modelconventions", rel, 1,
					fmt.Sprintf("model %s lacks Test%sModelFixedProtocolHolds calling holds(..., floor > 0)", model, model),
					fmt.Sprintf("add Test%sModelFixedProtocolHolds(t *testing.T) calling holds(..., floor)", model)))
			}
		}
	}
	return out, nil
}

func callsNamed(body *ast.BlockStmt, name string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func callsHoldsPositiveFloor(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 4 {
			return true
		}
		id, ok := call.Fun.(*ast.Ident)
		if !ok || id.Name != "holds" {
			return true
		}
		lit, ok := call.Args[3].(*ast.BasicLit)
		if ok && lit.Kind == token.INT {
			if v, err := strconv.Atoi(lit.Value); err == nil && v > 0 {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

type fakeKindMeta struct {
	pkg      string
	name     string
	hasHosts bool
	vars     []string
	cfgTags  []string
}

func parseRegisteredFakes(a *anchors) ([]fakeKindMeta, []Finding, error) {
	const regRel = "internal/fakes/registry.go"
	regPath := filepath.Join(a.root, filepath.FromSlash(regRel))
	if _, err := os.Stat(regPath); os.IsNotExist(err) {
		return nil, nil, nil
	}
	files, miss, err := a.goFiles("fakedocs", regRel)
	if files == nil {
		return nil, miss, err
	}
	var pkgs []string
	ast.Inspect(files[0], func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "registered" || len(vs.Values) != 1 {
			return true
		}
		cl, ok := vs.Values[0].(*ast.CompositeLit)
		if !ok {
			return true
		}
		for _, elt := range cl.Elts {
			if sel, ok := elt.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok {
					pkgs = append(pkgs, id.Name)
				}
			}
		}
		return false
	})
	var out []fakeKindMeta
	for _, pkg := range pkgs {
		kindRel := fmt.Sprintf("internal/fakes/%s/kind.go", pkg)
		kfiles, _, err := a.goFiles("fakedocs", kindRel)
		if kfiles == nil || err != nil {
			if err != nil {
				return nil, nil, err
			}
			continue
		}
		kf := kfiles[0]
		meta := fakeKindMeta{pkg: pkg}
		consts := map[string]string{}
		for _, decl := range kf.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, id := range vs.Names[:min(len(vs.Names), len(vs.Values))] {
					if v, ok := unquoteLit(vs.Values[i]); ok {
						consts[id.Name] = v
					}
				}
			}
		}
		for _, decl := range kf.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gd.Specs {
				switch s := spec.(type) {
				case *ast.ValueSpec:
					if len(s.Names) == 1 && s.Names[0].Name == "Kind" && len(s.Values) == 1 {
						if cl, ok := s.Values[0].(*ast.CompositeLit); ok {
							for _, elt := range cl.Elts {
								kv, ok := elt.(*ast.KeyValueExpr)
								if !ok {
									continue
								}
								key, ok := kv.Key.(*ast.Ident)
								if !ok {
									continue
								}
								switch key.Name {
								case "Name":
									if v, ok := unquoteLit(kv.Value); ok {
										meta.name = v
									}
								case "Hosts":
									if id, ok := kv.Value.(*ast.Ident); !ok || id.Name != "nil" {
										meta.hasHosts = true
									}
								case "Vars":
									seenVars := map[string]bool{}
									ast.Inspect(kv.Value, func(vn ast.Node) bool {
										if ex, ok := vn.(ast.Expr); ok {
											if v, ok := unquoteLit(ex); ok && strings.HasPrefix(v, "DOPPEL_FAKE_") && !seenVars[v] {
												seenVars[v] = true
												meta.vars = append(meta.vars, v)
											}
										}
										if id, ok := vn.(*ast.Ident); ok {
											if v, ok := consts[id.Name]; ok && strings.HasPrefix(v, "DOPPEL_FAKE_") && !seenVars[v] {
												seenVars[v] = true
												meta.vars = append(meta.vars, v)
											}
										}
										return true
									})
								}
							}
						}
					}
				case *ast.TypeSpec:
					if s.Name.Name == "Config" {
						if st, ok := s.Type.(*ast.StructType); ok {
							for _, f := range st.Fields.List {
								if tag := jsonTagName(f.Tag); tag != "" && tag != "-" && tag != "real_hosts" {
									meta.cfgTags = append(meta.cfgTags, tag)
								}
							}
						}
					}
				}
			}
		}
		if meta.name != "" {
			out = append(out, meta)
		}
	}
	return out, nil, nil
}

func checkFakeDocs(a *anchors) ([]Finding, error) {
	fakes, miss, err := parseRegisteredFakes(a)
	if len(fakes) == 0 {
		return miss, err
	}
	var out []Finding
	cfgDocPath := filepath.Join(a.root, "docs", "config.md")
	if raw, err := os.ReadFile(cfgDocPath); err == nil {
		cfgText := string(raw)
		fakesSec, hasFakes := extractMarkdownSection(cfgText, "## Fakes")
		hostsSec, hasHosts := extractMarkdownSubsection(cfgText, "### Real host names")
		for _, fk := range fakes {
			if hasFakes && !strings.Contains(fakesSec, "fakes."+fk.name) {
				out = append(out, finding("fakedocs", "docs/config.md", 1,
					fmt.Sprintf("fake %q is missing from ## Fakes table in docs/config.md", fk.name),
					fmt.Sprintf("add a row for fakes.%s in docs/config.md", fk.name)))
			}
			if fk.hasHosts && hasHosts && !strings.Contains(hostsSec, "`"+fk.name+"`") {
				out = append(out, finding("fakedocs", "docs/config.md", 1,
					fmt.Sprintf("fake %q has Hosts but is missing from ### Real host names in docs/config.md", fk.name),
					fmt.Sprintf("add `%s` to ### Real host names in docs/config.md", fk.name)))
			}
		}
	}
	fakesDocDir := filepath.Join(a.root, "docs", "fakes")
	if info, err := os.Stat(fakesDocDir); err == nil && info.IsDir() {
		for _, fk := range fakes {
			rel := fmt.Sprintf("docs/fakes/%s.md", fk.name)
			b, err := os.ReadFile(filepath.Join(a.root, filepath.FromSlash(rel)))
			if err != nil {
				if os.IsNotExist(err) {
					out = append(out, finding("fakedocs", rel, 1,
						fmt.Sprintf("missing documentation page for registered fake %q", fk.name),
						fmt.Sprintf("add %s or unregister the fake", rel)))
					continue
				}
				return nil, err
			}
			page := string(b)
			for _, v := range fk.vars {
				if !strings.Contains(page, v) {
					out = append(out, finding("fakedocs", rel, 1,
						fmt.Sprintf("%s does not mention env var %s", rel, v),
						fmt.Sprintf("document %s in %s", v, rel)))
				}
			}
			for _, tag := range fk.cfgTags {
				if !strings.Contains(page, tag) {
					out = append(out, finding("fakedocs", rel, 1,
						fmt.Sprintf("%s does not mention config key %q", rel, tag),
						fmt.Sprintf("document config key %q in %s", tag, rel)))
				}
			}
		}
	}
	return out, nil
}

func extractMarkdownSubsection(doc, heading string) (string, bool) {
	var section strings.Builder
	found := false
	for line := range strings.SplitSeq(doc, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
			if found {
				break
			}
			found = trimmed == heading
			continue
		}
		if found {
			section.WriteString(line + "\n")
		}
	}
	return strings.TrimSuffix(section.String(), "\n"), found
}

func checkE2ECoverage(a *anchors) ([]Finding, error) {
	e2eDir := filepath.Join(a.root, "e2e")
	entries, err := os.ReadDir(e2eDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var corpus strings.Builder
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, "_test.go") || name == "parallel_test.go" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(e2eDir, name))
		if err != nil {
			return nil, err
		}
		corpus.Write(b)
		corpus.WriteByte('\n')
	}
	e2eText := corpus.String()
	var out []Finding
	fakes, _, err := parseRegisteredFakes(a)
	if err != nil {
		return nil, err
	}
	for _, fk := range fakes {
		if !strings.Contains(e2eText, fk.name) {
			out = append(out, finding("e2ecoverage", "e2e", 1,
				fmt.Sprintf("registered fake %q has no reference in e2e/*_test.go", fk.name),
				fmt.Sprintf("add an end-to-end test in e2e/ for fake %q", fk.name)))
		}
	}
	cliPath := filepath.Join(a.root, "internal", "cli", "cli.go")
	if _, err := os.Stat(cliPath); err == nil {
		cmds, _, _, err := parseCLICommands(a, "e2ecoverage")
		if err != nil {
			return nil, err
		}
		for name := range cmds {
			if name == "internal-http-capture" || name == "ls" {
				continue
			}
			if !strings.Contains(e2eText, `"`+name+`"`) {
				out = append(out, finding("e2ecoverage", "e2e", 1,
					fmt.Sprintf("CLI command %q is never invoked in e2e/*_test.go", name),
					fmt.Sprintf("add an e2e test exercising doppel %s", name)))
			}
		}
	}
	return out, nil
}

var (
	fencedCodePattern = regexp.MustCompile("(?s)```.*?```")
	mdLinkPattern     = regexp.MustCompile(`\[[^\]]*\]\(([^)]+)\)`)
)

func checkMarkdownLinks(a *anchors) ([]Finding, error) {
	var out []Finding
	err := filepath.WalkDir(a.root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(a.root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && skipDir(rel, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		cleaned := fencedCodePattern.ReplaceAllString(string(raw), "")
		for _, m := range mdLinkPattern.FindAllStringSubmatch(cleaned, -1) {
			target := strings.TrimSpace(m[1])
			if target == "" || strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") ||
				strings.HasPrefix(target, "#") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			filePart, _, _ := strings.Cut(target, "#")
			if filePart == "" {
				continue
			}
			resolved := filepath.Join(filepath.Dir(p), filepath.FromSlash(filePart))
			if _, err := os.Stat(resolved); err != nil {
				out = append(out, finding("mdlinks", rel, 1,
					fmt.Sprintf("broken relative link %q", target),
					fmt.Sprintf("fix or remove link %q in %s", target, rel)))
			}
		}
		return nil
	})
	return out, err
}

var (
	forbiddenRefExts     = map[string]bool{".go": true, ".json": true, ".js": true, ".mjs": true, ".ts": true, ".md": true, ".py": true, ".sh": true, ".yml": true, ".yaml": true}
	forbiddenRefsPattern = regexp.MustCompile(`(?i)\b(?:desktop|laptop)-[a-z0-9]{7}\b`)
)

func checkForbiddenRefs(a *anchors) ([]Finding, error) {
	var out []Finding
	err := filepath.WalkDir(a.root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(a.root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && skipDir(rel, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if rel == "tools/doppellint/lint_test.go" || !forbiddenRefExts[strings.ToLower(filepath.Ext(rel))] {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		lineNum := 1
		for line := range strings.SplitSeq(string(raw), "\n") {
			if forbiddenRefsPattern.MatchString(line) {
				out = append(out, finding("forbiddenrefs", rel, lineNum,
					"possible personal machine name", "replace the hostname with a synthetic example"))
			}
			lineNum++
		}
		return nil
	})
	return out, err
}

func checkSavedCheckSchema(a *anchors) ([]Finding, error) {
	const expectRel = "internal/diff/expect.go"
	files, miss, err := a.goFiles("checkschema", "internal/engine/check.go", expectRel)
	if files == nil {
		return miss, err
	}
	checkFile, expectFile := files[0], files[1]
	structFields := map[string][]string{}
	ast.Inspect(checkFile, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || (ts.Name.Name != "CheckResult" && ts.Name.Name != "ScenarioCheckResult") {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			return true
		}
		var fields []string
		for _, f := range st.Fields.List {
			if tag := jsonTagName(f.Tag); tag != "" && tag != "-" {
				fields = append(fields, tag)
			}
		}
		slices.Sort(fields)
		structFields[ts.Name.Name] = fields
		return false
	})
	varFields := map[string][]string{}
	varLines := map[string]int{}
	var out []Finding
	ast.Inspect(expectFile, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
			return true
		}
		name := vs.Names[0].Name
		if name != "CheckResultFields" && name != "ScenarioCheckResultFields" {
			return true
		}
		line := a.fset.Position(vs.Pos()).Line
		cl, ok := vs.Values[0].(*ast.CompositeLit)
		if !ok {
			out = append(out, finding("checkschema", expectRel, line,
				fmt.Sprintf("diff.%s must be a composite literal so checkschema can verify it statically", name),
				fmt.Sprintf("initialize diff.%s with a []string{...} composite literal", name)))
			return false
		}
		var vals []string
		for _, elt := range cl.Elts {
			if s, ok := unquoteLit(elt); ok {
				vals = append(vals, s)
			}
		}
		slices.Sort(vals)
		varFields[name], varLines[name] = vals, line
		return false
	})
	for _, pair := range [][2]string{{"CheckResult", "CheckResultFields"}, {"ScenarioCheckResult", "ScenarioCheckResultFields"}} {
		want, ok1 := structFields[pair[0]]
		got, ok2 := varFields[pair[1]]
		switch {
		case a.strict && (!ok1 || !ok2):
			out = append(out, finding("checkschema", expectRel, 1,
				fmt.Sprintf("missing anchor for engine.%s / diff.%s", pair[0], pair[1]),
				fmt.Sprintf("ensure engine.%s and diff.%s exist", pair[0], pair[1])))
		case ok1 && ok2 && !slices.Equal(want, got):
			out = append(out, finding("checkschema", expectRel, varLines[pair[1]],
				fmt.Sprintf("diff.%s (%v) drifted from engine.%s JSON tags (%v)", pair[1], got, pair[0], want),
				fmt.Sprintf("update diff.%s default list in internal/diff/expect.go to match engine.%s", pair[1], pair[0])))
		}
	}
	return out, nil
}

func isImportSelector(expr ast.Expr, aliases map[string]string, pkg string, names ...string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || !slices.Contains(names, sel.Sel.Name) {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	return ok && aliases[ident.Name] == pkg
}

func unquoteLit(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit == nil || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

func isDirectCallName(expr ast.Expr, name string) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name == name
	case *ast.SelectorExpr:
		return fn.Sel.Name == name
	}
	return false
}

func exprHasCallName(root ast.Node, name string) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if ex, ok := n.(ast.Expr); ok && isDirectCallName(ex, name) {
			found = true
			return false
		}
		return true
	})
	return found
}

func earliestCallPos(root ast.Node, name string) token.Pos {
	earliest := token.NoPos
	ast.Inspect(root, func(n ast.Node) bool {
		if ex, ok := n.(ast.Expr); ok && isDirectCallName(ex, name) {
			if !earliest.IsValid() || ex.Pos() < earliest {
				earliest = ex.Pos()
			}
		}
		return true
	})
	return earliest
}

type callEdge struct {
	caller  *engineFunc
	callPos token.Pos
}

type engineFunc struct {
	file            *goFile
	decl            *ast.FuncDecl
	key             string
	name            string
	exported        bool
	hasLock         bool
	earliestLockPos token.Pos
	params          []string
	exactVars       map[string]bool
	callerEdges     []callEdge
}

func recvTypeName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return ""
	}
	t := decl.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func funcParamNames(ft *ast.FuncType) []string {
	if ft == nil || ft.Params == nil {
		return nil
	}
	var names []string
	for _, field := range ft.Params.List {
		if len(field.Names) == 0 {
			names = append(names, "")
			continue
		}
		for _, id := range field.Names {
			if id.Name == "_" {
				names = append(names, "")
			} else {
				names = append(names, id.Name)
			}
		}
	}
	return names
}

func unwrapParen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func isExactForkDir(expr ast.Expr, exactVars map[string]bool) bool {
	expr = unwrapParen(expr)
	if isDirectCallName(expr, "forkDir") {
		return true
	}
	id, ok := expr.(*ast.Ident)
	return ok && exactVars[id.Name]
}

func hasSnapLockReachable(fn *engineFunc, callPos token.Pos) bool {
	seen := map[*engineFunc]bool{}
	var check func(cur *engineFunc, sitePos token.Pos) (safe bool, sawLock bool)
	check = func(cur *engineFunc, sitePos token.Pos) (bool, bool) {
		if cur.hasLock && cur.earliestLockPos < sitePos {
			return true, true
		}
		if cur.exported || len(cur.callerEdges) == 0 {
			return false, false
		}
		if seen[cur] {
			return true, false
		}
		seen[cur] = true
		defer delete(seen, cur)

		anyLock := false
		for _, edge := range cur.callerEdges {
			ok, locked := check(edge.caller, edge.callPos)
			if !ok {
				return false, false
			}
			if locked {
				anyLock = true
			}
		}
		return anyLock, anyLock
	}
	ok, locked := check(fn, callPos)
	return ok && locked
}

func exprUsesForkDir(expr ast.Expr, vars map[string]bool) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.CallExpr:
			if isDirectCallName(x, "forkDir") {
				found = true
				return false
			}
		case *ast.Ident:
			if vars[x.Name] {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func propagateForkVars(body *ast.BlockStmt, vars map[string]bool, match func(ast.Expr, map[string]bool) bool) bool {
	anyChanged := false
	markPair := func(lhs, rhs ast.Expr, changed *bool) {
		id, ok := lhs.(*ast.Ident)
		if !ok || id.Name == "_" || vars[id.Name] {
			return
		}
		if match(rhs, vars) {
			vars[id.Name] = true
			*changed = true
			anyChanged = true
		}
	}
	for {
		changed := false
		ast.Inspect(body, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.AssignStmt:
				if len(s.Lhs) == len(s.Rhs) {
					for i := range s.Lhs {
						markPair(s.Lhs[i], s.Rhs[i], &changed)
					}
				}
			case *ast.ValueSpec:
				if len(s.Names) == len(s.Values) {
					for i := range s.Names {
						markPair(s.Names[i], s.Values[i], &changed)
					}
				}
			}
			return true
		})
		if !changed {
			break
		}
	}
	return anyChanged
}

func isForkRenameCall(call *ast.CallExpr, aliases map[string]string) bool {
	if len(call.Args) != 2 {
		return false
	}
	if isDirectCallName(call, "moveAway") {
		return true
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Rename" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && aliases[id.Name] == "os"
}

func resolveEngineCallees(call *ast.CallExpr, byKey, byName map[string][]*engineFunc) []*engineFunc {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return byKey["."+fn.Name]
	case *ast.SelectorExpr:
		var out []*engineFunc
		for _, callee := range byName[fn.Sel.Name] {
			if callee.decl.Recv != nil {
				out = append(out, callee)
			}
		}
		return out
	}
	return nil
}

func checkForkMoveSnapLock(engineFiles []*goFile) []Finding {
	var all []*engineFunc
	byKey := map[string][]*engineFunc{}
	byName := map[string][]*engineFunc{}

	for _, ef := range engineFiles {
		for _, decl := range ef.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			recv := recvTypeName(fd)
			lockPos := earliestCallPos(fd.Body, "lockSnapshot")
			exactVars := map[string]bool{}
			propagateForkVars(fd.Body, exactVars, isExactForkDir)
			fn := &engineFunc{
				file:            ef,
				decl:            fd,
				key:             recv + "." + fd.Name.Name,
				name:            fd.Name.Name,
				exported:        fd.Name.IsExported(),
				hasLock:         lockPos.IsValid(),
				earliestLockPos: lockPos,
				params:          funcParamNames(fd.Type),
				exactVars:       exactVars,
			}
			all = append(all, fn)
			byKey[fn.key] = append(byKey[fn.key], fn)
			byName[fn.name] = append(byName[fn.name], fn)
		}
	}

	type intraCall struct {
		caller *engineFunc
		callee *engineFunc
		call   *ast.CallExpr
	}
	var intraCalls []intraCall
	for _, caller := range all {
		ast.Inspect(caller.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			for _, callee := range resolveEngineCallees(call, byKey, byName) {
				callee.callerEdges = append(callee.callerEdges, callEdge{caller: caller, callPos: call.Pos()})
				if callee.name != "moveAway" {
					intraCalls = append(intraCalls, intraCall{caller: caller, callee: callee, call: call})
				}
			}
			return true
		})
	}

	for {
		changed := false
		for _, ic := range intraCalls {
			for i, arg := range ic.call.Args {
				if i >= len(ic.callee.params) {
					break
				}
				pname := ic.callee.params[i]
				if pname != "" && !ic.callee.exactVars[pname] && isExactForkDir(arg, ic.caller.exactVars) {
					ic.callee.exactVars[pname] = true
					propagateForkVars(ic.callee.decl.Body, ic.callee.exactVars, isExactForkDir)
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}

	var out []Finding
	for _, fn := range all {
		if fn.name == "moveAway" {
			continue
		}
		allVars := map[string]bool{}
		for k := range fn.exactVars {
			allVars[k] = true
		}
		propagateForkVars(fn.decl.Body, allVars, exprUsesForkDir)
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isForkRenameCall(call, fn.file.aliases) {
				return true
			}
			dstDirect := isExactForkDir(call.Args[1], fn.exactVars)
			bothFork := exprUsesForkDir(call.Args[0], allVars) && exprUsesForkDir(call.Args[1], allVars)
			if (dstDirect || bothFork) && !hasSnapLockReachable(fn, call.Pos()) {
				out = append(out, finding("forkmove_snaplock", fn.file.path, fn.file.fset.Position(call.Pos()).Line,
					"moving or renaming a fork directory without acquiring a shared snapshot lock races with concurrent retired-build collection",
					"acquire a shared snapshot lock via lockSnapshot before moving or renaming a fork directory"))
			}
			return true
		})
	}
	return out
}

func matchesErrTarget(id *ast.Ident, targetObj *ast.Object, errName string) bool {
	if targetObj != nil {
		return id.Obj == targetObj
	}
	return id.Name == errName
}

func isBlankDiscardStmt(assign *ast.AssignStmt, targetObj *ast.Object, errName string) bool {
	if len(assign.Lhs) == 0 || len(assign.Lhs) != len(assign.Rhs) {
		return false
	}
	sawErr := false
	for i := range assign.Lhs {
		lhsId, lok := assign.Lhs[i].(*ast.Ident)
		if !lok || lhsId.Name != "_" {
			return false
		}
		if rhsId, rok := assign.Rhs[i].(*ast.Ident); rok && matchesErrTarget(rhsId, targetObj, errName) {
			sawErr = true
		}
	}
	return sawErr
}

func assignOverwritesTarget(assign *ast.AssignStmt, targetObj *ast.Object, errName string) bool {
	if assign.Tok != token.ASSIGN && assign.Tok != token.DEFINE {
		return false
	}
	for _, l := range assign.Lhs {
		if id, ok := l.(*ast.Ident); ok && matchesErrTarget(id, targetObj, errName) {
			return true
		}
	}
	return false
}

func hasNonDiscardReadAfter(scope ast.Node, skipAssign *ast.AssignStmt, targetObj *ast.Object, errName string) bool {
	used := false
	killed := false
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		if used || killed || n == nil || n.End() <= skipAssign.End() {
			return
		}
		switch x := n.(type) {
		case *ast.BlockStmt:
			containsSkip := x.Pos() <= skipAssign.Pos() && skipAssign.End() <= x.End()
			for _, st := range x.List {
				if st.End() <= skipAssign.End() {
					continue
				}
				walk(st)
				if used || killed {
					return
				}
				if st.Pos() > skipAssign.End() {
					if as, ok := st.(*ast.AssignStmt); ok && assignOverwritesTarget(as, targetObj, errName) {
						if containsSkip {
							killed = true
						}
						return
					}
				}
			}
		case *ast.AssignStmt:
			if x == skipAssign || isBlankDiscardStmt(x, targetObj, errName) {
				return
			}
			for _, r := range x.Rhs {
				walk(r)
			}
			for _, l := range x.Lhs {
				if _, isIdent := l.(*ast.Ident); !isIdent {
					walk(l)
				}
			}
		case *ast.SelectorExpr:
			walk(x.X)
		case *ast.ValueSpec:
			for _, v := range x.Values {
				walk(v)
			}
		case *ast.KeyValueExpr:
			if _, ok := x.Key.(*ast.Ident); !ok {
				walk(x.Key)
			}
			walk(x.Value)
		case *ast.Ident:
			if x.Pos() > skipAssign.End() && matchesErrTarget(x, targetObj, errName) {
				used = true
			}
		default:
			ast.Inspect(x, func(child ast.Node) bool {
				if child == x {
					return !used && !killed
				}
				walk(child)
				return false
			})
		}
	}
	walk(scope)
	return used
}

func (f *goFile) checkTestRigor() {
	if !f.test || !strings.HasPrefix(f.path, "internal/engine/") {
		return
	}
	const (
		msg = "concurrency test discards runCoordinated error instead of checking expected error codes"
		fix = "capture and validate the error returned by runCoordinated"
	)
	checkBody := func(outerBody, body *ast.BlockStmt) {
		type candidate struct {
			assign *ast.AssignStmt
			name   string
			obj    *ast.Object
			scope  ast.Node
		}
		var errVars []candidate
		ast.Inspect(body, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok && fl.Body != body {
				return false
			}
			switch x := n.(type) {
			case *ast.ExprStmt:
				if isDirectCallName(x.X, "runCoordinated") {
					f.add("testrigor", x.Pos(), msg, fix)
				}
			case *ast.GoStmt:
				if isDirectCallName(x.Call, "runCoordinated") {
					f.add("testrigor", x.Pos(), msg, fix)
				}
			case *ast.DeferStmt:
				if isDirectCallName(x.Call, "runCoordinated") {
					f.add("testrigor", x.Pos(), msg, fix)
				}
			case *ast.AssignStmt:
				if len(x.Lhs) == 0 || !slices.ContainsFunc(x.Rhs, func(e ast.Expr) bool { return exprHasCallName(e, "runCoordinated") }) {
					return true
				}
				id, ok := x.Lhs[len(x.Lhs)-1].(*ast.Ident)
				if !ok {
					return true
				}
				if id.Name == "_" {
					f.add("testrigor", x.Pos(), msg, fix)
				} else {
					scope := ast.Node(body)
					if x.Tok == token.ASSIGN && outerBody != nil {
						scope = outerBody
					}
					errVars = append(errVars, candidate{assign: x, name: id.Name, obj: id.Obj, scope: scope})
				}
			}
			return true
		})
		for _, c := range errVars {
			if !hasNonDiscardReadAfter(c.scope, c.assign, c.obj, c.name) {
				f.add("testrigor", c.assign.Pos(), msg, fix)
			}
		}
	}
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		checkBody(fd.Body, fd.Body)
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok && fl.Body != nil {
				checkBody(fd.Body, fl.Body)
			}
			return true
		})
	}
}

func isMapInitExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.CompositeLit:
		_, ok := e.Type.(*ast.MapType)
		return ok
	case *ast.CallExpr:
		id, ok := e.Fun.(*ast.Ident)
		if !ok || id.Name != "make" || len(e.Args) == 0 {
			return false
		}
		_, isMap := e.Args[0].(*ast.MapType)
		return isMap
	}
	return false
}

func targetMapAddr(expr ast.Expr, vars map[string]bool) (string, bool) {
	ua, ok := expr.(*ast.UnaryExpr)
	if !ok || ua.Op != token.AND {
		return "", false
	}
	id, ok := ua.X.(*ast.Ident)
	if !ok || !vars[id.Name] {
		return "", false
	}
	return id.Name, true
}

func (f *goFile) checkNilMapUnmarshal() {
	if f.test {
		return
	}
	hasJSON := false
	for _, ip := range f.aliases {
		if ip == "encoding/json" {
			hasJSON = true
			break
		}
	}
	isNilCheck := func(expr ast.Expr, name string) bool {
		found := false
		ast.Inspect(expr, func(n ast.Node) bool {
			if found {
				return false
			}
			if x, ok := n.(*ast.BinaryExpr); ok && (x.Op == token.EQL || x.Op == token.NEQ) {
				li, lok := x.X.(*ast.Ident)
				ri, rok := x.Y.(*ast.Ident)
				if (lok && rok && li.Name == name && ri.Name == "nil") || (lok && rok && ri.Name == name && li.Name == "nil") {
					found = true
					return false
				}
			}
			return true
		})
		return found
	}
	isJSONDecodeInto := func(call *ast.CallExpr, vars map[string]bool) (string, bool) {
		if isDirectCallName(call, "readJSON") && len(call.Args) >= 2 {
			return targetMapAddr(call.Args[len(call.Args)-1], vars)
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		if sel.Sel.Name == "Unmarshal" && len(call.Args) == 2 {
			if pkgId, ok := sel.X.(*ast.Ident); ok && f.aliases[pkgId.Name] == "encoding/json" {
				return targetMapAddr(call.Args[1], vars)
			}
		}
		if hasJSON && sel.Sel.Name == "Decode" && len(call.Args) == 1 {
			if pkgId, ok := sel.X.(*ast.Ident); ok && f.aliases[pkgId.Name] != "" && f.aliases[pkgId.Name] != "encoding/json" {
				return "", false
			}
			return targetMapAddr(call.Args[0], vars)
		}
		return "", false
	}
	checkBody := func(body *ast.BlockStmt) {
		mapVars := map[string]bool{}
		ast.Inspect(body, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok && fl.Body != body {
				return false
			}
			switch s := n.(type) {
			case *ast.ValueSpec:
				if len(s.Values) == 0 {
					if _, isMap := s.Type.(*ast.MapType); isMap {
						for _, name := range s.Names {
							mapVars[name.Name] = true
						}
					}
				} else if len(s.Names) == len(s.Values) {
					for i, rhs := range s.Values {
						if isMapInitExpr(rhs) && s.Names[i].Name != "_" {
							mapVars[s.Names[i].Name] = true
						}
					}
				}
			case *ast.AssignStmt:
				if len(s.Lhs) == len(s.Rhs) {
					for i, rhs := range s.Rhs {
						if isMapInitExpr(rhs) {
							if id, ok := s.Lhs[i].(*ast.Ident); ok && id.Name != "_" {
								mapVars[id.Name] = true
							}
						}
					}
				}
			}
			return true
		})
		if len(mapVars) == 0 {
			return
		}
		unmarshaledAt := map[string]token.Pos{}
		ast.Inspect(body, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok && fl.Body != body {
				return false
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name, ok := isJSONDecodeInto(call, mapVars); ok {
				if _, seen := unmarshaledAt[name]; !seen {
					unmarshaledAt[name] = call.Pos()
				}
			}
			return true
		})
		if len(unmarshaledAt) == 0 {
			return
		}
		nilGuarded := map[string]token.Pos{}
		ast.Inspect(body, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok && fl.Body != body {
				return false
			}
			for name, upos := range unmarshaledAt {
				if n != nil && n.Pos() > upos {
					if ex, ok := n.(ast.Expr); ok && isNilCheck(ex, name) {
						if prev, ok := nilGuarded[name]; !ok || n.Pos() < prev {
							nilGuarded[name] = n.Pos()
						}
					} else if as, ok := n.(*ast.AssignStmt); ok {
						for i, l := range as.Lhs {
							id, ok := l.(*ast.Ident)
							if !ok || id.Name != name {
								continue
							}
							if i < len(as.Rhs) {
								if rid, rok := as.Rhs[i].(*ast.Ident); rok && rid.Name == "nil" {
									continue
								}
							}
							if prev, ok := nilGuarded[name]; !ok || as.Pos() < prev {
								nilGuarded[name] = as.Pos()
							}
						}
					}
				}
			}
			return true
		})
		var scanWrites func(n ast.Node, shadowed map[string]bool)
		scanWrites = func(n ast.Node, shadowed map[string]bool) {
			if n == nil {
				return
			}
			if fl, ok := n.(*ast.FuncLit); ok && fl.Body != body {
				inner := make(map[string]bool, len(shadowed))
				for k, v := range shadowed {
					inner[k] = v
				}
				for _, p := range funcParamNames(fl.Type) {
					if p != "" {
						inner[p] = true
					}
				}
				if fl.Body != nil {
					for _, st := range fl.Body.List {
						switch ds := st.(type) {
						case *ast.DeclStmt:
							if gd, ok := ds.Decl.(*ast.GenDecl); ok {
								for _, sp := range gd.Specs {
									if vs, ok := sp.(*ast.ValueSpec); ok {
										for _, id := range vs.Names {
											if id.Name != "_" {
												inner[id.Name] = true
											}
										}
									}
								}
							}
						case *ast.AssignStmt:
							if ds.Tok == token.DEFINE {
								for _, l := range ds.Lhs {
									if id, ok := l.(*ast.Ident); ok && id.Name != "_" {
										inner[id.Name] = true
									}
								}
							}
						}
					}
					scanWrites(fl.Body, inner)
				}
				return
			}
			if as, ok := n.(*ast.AssignStmt); ok {
				for _, lhs := range as.Lhs {
					idx, ok := lhs.(*ast.IndexExpr)
					if !ok {
						continue
					}
					id, ok := idx.X.(*ast.Ident)
					if !ok || shadowed[id.Name] {
						continue
					}
					upos, ok := unmarshaledAt[id.Name]
					if !ok || as.Pos() <= upos {
						continue
					}
					if gpos, ok := nilGuarded[id.Name]; ok && gpos < as.Pos() {
						continue
					}
					f.add("nilmap_unmarshal", as.Pos(),
						fmt.Sprintf("writing to map %q after json.Unmarshal without a nil check panics when the JSON body is null", id.Name),
						fmt.Sprintf("guard `if %s == nil` after json.Unmarshal before indexing %s", id.Name, id.Name))
				}
			}
			ast.Inspect(n, func(child ast.Node) bool {
				if child == n {
					return true
				}
				scanWrites(child, shadowed)
				return false
			})
		}
		scanWrites(body, map[string]bool{})
	}
	for n := range ast.Preorder(f.File) {
		switch fn := n.(type) {
		case *ast.FuncDecl:
			if fn.Body != nil {
				checkBody(fn.Body)
			}
		case *ast.FuncLit:
			if fn.Body != nil {
				checkBody(fn.Body)
			}
		}
	}
}

var secretEntryKeys = map[string]bool{
	"routing_key":   true,
	"api_key":       true,
	"secret":        true,
	"secret_key":    true,
	"auth_token":    true,
	"access_token":  true,
	"private_key":   true,
	"client_secret": true,
	"password":      true,
	"authorization": true,
}

type entryLit struct {
	rel  string
	expr ast.Expr
}

func isRedactedExpr(expr ast.Expr) bool {
	s, ok := unquoteLit(expr)
	if !ok {
		return false
	}
	norm := strings.ToLower(strings.TrimSpace(s))
	switch norm {
	case "", "[redacted]", "redacted", "<redacted>":
		return true
	}
	return strings.Trim(norm, "*") == ""
}

func isActivityType(expr ast.Expr) bool {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name == "Activity"
	case *ast.Ident:
		return t.Name == "Activity"
	}
	return false
}

func collectActivityNames(pkgFiles []*ast.File) map[string]bool {
	names := map[string]bool{"Activity": true}
	for _, pf := range pkgFiles {
		ast.Inspect(pf, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Field:
				if isActivityType(x.Type) {
					for _, id := range x.Names {
						if id.Name != "_" {
							names[id.Name] = true
						}
					}
				}
			case *ast.ValueSpec:
				if isActivityType(x.Type) {
					for _, id := range x.Names {
						if id.Name != "_" {
							names[id.Name] = true
						}
					}
				}
			}
			return true
		})
	}
	for {
		changed := false
		for _, pf := range pkgFiles {
			ast.Inspect(pf, func(n ast.Node) bool {
				as, ok := n.(*ast.AssignStmt)
				if !ok || len(as.Lhs) != len(as.Rhs) {
					return true
				}
				for i, r := range as.Rhs {
					isAct := false
					switch rx := r.(type) {
					case *ast.Ident:
						isAct = names[rx.Name]
					case *ast.SelectorExpr:
						isAct = names[rx.Sel.Name]
					}
					if isAct {
						if lid, ok := as.Lhs[i].(*ast.Ident); ok && lid.Name != "_" && !names[lid.Name] {
							names[lid.Name] = true
							changed = true
						}
					}
				}
				return true
			})
		}
		if !changed {
			break
		}
	}
	return names
}

func hasActivityBeginCall(pf *ast.File, activityNames map[string]bool) bool {
	found := false
	ast.Inspect(pf, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Begin" {
			return true
		}
		switch rx := sel.X.(type) {
		case *ast.Ident:
			if activityNames[rx.Name] {
				found = true
				return false
			}
		case *ast.SelectorExpr:
			if activityNames[rx.Sel.Name] {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func collectCalledNames(node ast.Node, pkgFuncs map[string][]*ast.FuncDecl, queue *[]string, seen map[string]bool) {
	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			name = fn.Name
		case *ast.SelectorExpr:
			name = fn.Sel.Name
		}
		if name != "" && len(pkgFuncs[name]) > 0 && !seen[name] {
			seen[name] = true
			*queue = append(*queue, name)
		}
		return true
	})
}

func scanEntriesSecrets(pkgFiles []*ast.File, fset *token.FileSet, rels []string, entryFuncs map[string]bool, entryLits []entryLit) []Finding {
	pkgFuncs := map[string][]*ast.FuncDecl{}
	for _, pf := range pkgFiles {
		for _, decl := range pf.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
				pkgFuncs[fd.Name.Name] = append(pkgFuncs[fd.Name.Name], fd)
			}
		}
	}

	reachable := map[string]bool{}
	var queue []string
	for name := range entryFuncs {
		if !reachable[name] {
			reachable[name] = true
			queue = append(queue, name)
		}
	}
	for _, el := range entryLits {
		collectCalledNames(el.expr, pkgFuncs, &queue, reachable)
	}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		for _, fd := range pkgFuncs[name] {
			collectCalledNames(fd.Body, pkgFuncs, &queue, reachable)
		}
	}

	var out []Finding
	checkNode := func(rel string, node ast.Node) {
		ast.Inspect(node, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.KeyValueExpr:
				if k, ok := unquoteLit(x.Key); ok && secretEntryKeys[strings.ToLower(k)] && !isRedactedExpr(x.Value) {
					out = append(out, finding("fakehygiene", rel, fset.Position(x.Pos()).Line,
						fmt.Sprintf("fake diff entries must not emit secret/credential field %q", k),
						"omit credential and secret fields from fake Entries items"))
				}
			case *ast.AssignStmt:
				for i, lhs := range x.Lhs {
					idx, ok := lhs.(*ast.IndexExpr)
					if !ok {
						continue
					}
					k, ok := unquoteLit(idx.Index)
					if !ok || !secretEntryKeys[strings.ToLower(k)] {
						continue
					}
					var rhs ast.Expr
					if i < len(x.Rhs) {
						rhs = x.Rhs[i]
					}
					if rhs == nil || !isRedactedExpr(rhs) {
						out = append(out, finding("fakehygiene", rel, fset.Position(x.Pos()).Line,
							fmt.Sprintf("fake diff entries must not emit secret/credential field %q", k),
							"omit credential and secret fields from fake Entries items"))
					}
				}
			}
			return true
		})
	}
	for i, pf := range pkgFiles {
		rel := rels[i]
		for _, decl := range pf.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Body != nil && reachable[d.Name.Name] {
					checkNode(rel, d.Body)
				}
			}
		}
	}
	for _, el := range entryLits {
		checkNode(el.rel, el.expr)
	}
	return out
}

func checkFakeHygiene(a *anchors) ([]Finding, error) {
	fakes, miss, err := parseRegisteredFakes(a)
	if len(fakes) == 0 {
		return miss, err
	}
	var out []Finding
	for _, fk := range fakes {
		pkgDir := filepath.Join(a.root, "internal", "fakes", fk.pkg)
		entries, rerr := os.ReadDir(pkgDir)
		if rerr != nil {
			if os.IsNotExist(rerr) {
				continue
			}
			return nil, rerr
		}
		var rels []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
				rels = append(rels, fmt.Sprintf("internal/fakes/%s/%s", fk.pkg, e.Name()))
			}
		}
		if len(rels) == 0 {
			continue
		}
		pkgFiles, fmiss, ferr := a.goFiles("fakehygiene", rels...)
		if ferr != nil {
			return nil, ferr
		}
		out = append(out, fmiss...)
		if len(pkgFiles) != len(rels) {
			continue
		}

		hasStart := false
		hasStray := false
		hasActivity := false
		hasBegin := false
		activityNames := collectActivityNames(pkgFiles)
		startRel := fmt.Sprintf("internal/fakes/%s/kind.go", fk.pkg)
		startLine := 1
		entryFuncs := map[string]bool{"entries": true, "Entries": true}
		var entryLits []entryLit
		for i, pf := range pkgFiles {
			rel := rels[i]
			if exprHasCallName(pf, "AddStray") {
				hasStray = true
			}
			if hasActivityBeginCall(pf, activityNames) {
				hasBegin = true
			}
			ast.Inspect(pf, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "Activity" {
					hasActivity = true
				}
				return true
			})
			for _, decl := range pf.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "Kind" || len(vs.Values) != 1 {
						continue
					}
					cl, ok := vs.Values[0].(*ast.CompositeLit)
					if !ok {
						continue
					}
					for _, elt := range cl.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key, ok := kv.Key.(*ast.Ident)
						if !ok {
							continue
						}
						if key.Name == "Start" {
							if id, ok := kv.Value.(*ast.Ident); !ok || id.Name != "nil" {
								hasStart = true
								startRel = rel
								startLine = a.fset.Position(kv.Pos()).Line
							}
						}
						if key.Name == "Entries" {
							switch v := kv.Value.(type) {
							case *ast.Ident:
								if v.Name != "nil" {
									entryFuncs[v.Name] = true
								}
							case *ast.SelectorExpr:
								entryFuncs[v.Sel.Name] = true
							default:
								entryLits = append(entryLits, entryLit{rel: rel, expr: kv.Value})
							}
						}
					}
				}
			}
		}

		if hasStart || len(rels) > 1 {
			if !hasStray {
				out = append(out, finding("fakehygiene", startRel, startLine,
					fmt.Sprintf("fake %q never calls AddStray to record unauthenticated probes or malformed requests", fk.name),
					"record unauthenticated probes and malformed requests via rec.AddStray"))
			}
			if !hasActivity || !hasBegin {
				out = append(out, finding("fakehygiene", startRel, startLine,
					fmt.Sprintf("fake %q does not call h.Activity.Begin to gate request recording before shutdown", fk.name),
					"call h.Activity.Begin and End around HTTP handlers"))
			}
		}
		out = append(out, scanEntriesSecrets(pkgFiles, a.fset, rels, entryFuncs, entryLits)...)
	}
	return out, nil
}

func jsonTagName(tag *ast.BasicLit) string {
	if tag == nil {
		return ""
	}
	raw, err := strconv.Unquote(tag.Value)
	if err != nil {
		return ""
	}
	name, _, _ := strings.Cut(reflect.StructTag(raw).Get("json"), ",")
	return name
}
