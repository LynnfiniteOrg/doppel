package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, src := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func byPath(pkgs ...Package) map[string]Package {
	m := map[string]Package{}
	for _, p := range pkgs {
		m[p.Path] = p
	}
	return m
}

func runOf(id int, sel []Selection, known map[string]Package) *run {
	return newRun(id, sel, known, func(string, any) {})
}

func TestTestFuncs(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"x_test.go": `package x
import tt "testing"
func TestMain(m *tt.M) {}
func TestA(t *tt.T) {}
func Test(t *tt.T) {}
func Testlower(t *tt.T) {}
func TestÉtoile(t *tt.T) {}
func TestTwoArgs(t *tt.T, x int) {}
func BenchmarkB(b *tt.B) {}
func TestHelper(x int) {}
type s struct{}
func (s) TestMethod(t *tt.T) {}
func TestBroken(t *tt.T) { x := }
`})
	if got, want := testFuncs(filepath.Join(dir, "x_test.go")), []string{"TestA", "Test", "TestÉtoile", "TestBroken"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestInvocations(t *testing.T) {
	got := invocations([]Selection{{Pkg: "m/a"}, {Pkg: "m/b", Tests: []string{"TestX", "TestY.Z"}}, {Pkg: "m/c"}})
	base := []string{"go", "test", "-json", "-count=1", "-timeout=3h"}
	want := [][]string{slices.Concat(base, []string{"m/a", "m/c"}), slices.Concat(base, []string{`-run=^(TestX|TestY\.Z)$`, "m/b"})}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestRunFollowsEvents(t *testing.T) {
	r := runOf(1, []Selection{{Pkg: "m/a"}, {Pkg: "m/b"}},
		byPath(Package{Path: "m/a", Tests: []string{"TestOne", "TestTwo"}}, Package{Path: "m/b", Tests: []string{"TestB"}}))
	for _, l := range []string{
		`{"Action":"start","Package":"m/a"}`,
		`{"Time":"2026-01-01T00:00:00Z","Action":"run","Package":"m/a","Test":"TestOne"}`,
		`{"Action":"run","Package":"m/a","Test":"TestOne/sub"}`,
		`{"Action":"output","Package":"m/a","Test":"TestOne/sub","Output":"    one_test.go:9: boom\n"}`,
		`{"Action":"fail","Package":"m/a","Test":"TestOne/sub","Elapsed":0.5}`,
		`{"Action":"fail","Package":"m/a","Test":"TestOne","Elapsed":0.6}`,
		`{"Action":"fail","Package":"m/a","Elapsed":1.2}`,
		`go: downloading example.com/x v1.0.0`,
		`{"ImportPath":"m/b_test [m/b.test]","Action":"build-output","Output":"b_test.go:3:1: syntax error\n"}`,
		`{"ImportPath":"m/b_test [m/b.test]","Action":"build-fail"}`,
		`{"Action":"start","Package":"m/b"}`,
		`{"Action":"fail","Package":"m/b","Elapsed":0,"FailedBuild":"m/b_test [m/b.test]"}`,
		`{"Action":"output","Package":"m/other","Output":"? m/other [no test files]\n"}`,
	} {
		r.line([]byte(l))
	}
	if sub := r.tests[key("m/a", "TestOne/sub")]; sub.Status != failed || sub.Parent != "TestOne" || sub.Elapsed != 0.5 {
		t.Fatalf("subtest: %+v", sub)
	}
	if one := r.tests[key("m/a", "TestOne")]; one.Status != failed || one.Started.IsZero() {
		t.Fatalf("TestOne: %+v", one)
	}
	if two := r.tests[key("m/a", "TestTwo")]; two.Status != notRun {
		t.Fatalf("TestTwo: %+v", two)
	}
	if b := r.pkgs["m/b"]; b.Status != failed || !b.Build || len(r.pkgList) != 2 {
		t.Fatalf("m/b: %+v, packages %v", b, r.pkgList)
	}
	for _, c := range []struct{ pkg, test, want, why string }{
		{"m/a", "TestOne", "boom", "a parent shows its subtests' output"},
		{"m/b", "", "syntax error", "the tested package shows the build output"},
		{"", "", "go: downloading", "run log"}, {"", "", "m/other", "run log"},
	} {
		if out := r.outputOf(c.pkg, c.test); !strings.Contains(out, c.want) {
			t.Fatalf("%s: %q", c.why, out)
		}
	}
}

func TestRunsARealModule(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module")
	}
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"go.mod":               "module m\n\ngo 1.21\n",
		"ok/ok.go":             "package ok\n",
		"ok/ok_test.go":        "package ok\nimport \"testing\"\nfunc TestPass(t *testing.T) {}\nfunc TestFailSub(t *testing.T) {\n t.Run(\"a\", func(t *testing.T) { t.Error(\"a broke\") })\n t.Run(\"b\", func(t *testing.T) {})\n}\nfunc TestSkip(t *testing.T) { t.Skip(\"later\") }\n",
		"brokentest/b.go":      "package brokentest\n",
		"brokentest/b_test.go": "package brokentest_test\nimport \"testing\"\nfunc TestBefore(t *testing.T) {}\nfunc TestAfter(t *testing.T) { x := }\n",
		"dep/dep.go":           "package dep\nfunc X() int { return \"not an int\" }\n",
		"usesdep/u.go":         "package usesdep\n",
		"usesdep/u_test.go":    "package usesdep\nimport (\"testing\"; \"m/dep\")\nfunc TestUses(t *testing.T) { _ = dep.X() }\n",
		"panics/p.go":          "package panics\n",
		"panics/p_test.go":     "package panics\nimport \"testing\"\nfunc TestPanic(t *testing.T) { panic(\"boom\") }\nfunc TestZAfter(t *testing.T) {}\n",
		"slow/s.go":            "package slow\n",
		"slow/s_test.go":       "package slow\nimport (\"testing\"; \"time\")\nfunc TestSlow(t *testing.T) { time.Sleep(time.Hour) }\n",
	})
	pkgs, err := discover(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	s := newServer(dir)
	s.byPath = byPath(pkgs...)
	execRun := func(id int, sel []Selection) *run {
		rn := runOf(id, sel, s.byPath)
		rn.execute(dir, sel)
		return rn
	}
	if got := s.byPath["m/brokentest"].Tests; !reflect.DeepEqual(got, []string{"TestAfter", "TestBefore"}) {
		t.Fatalf("brokentest lists %v", got)
	}
	r := execRun(1, []Selection{{Pkg: "m/ok"}, {Pkg: "m/brokentest"}, {Pkg: "m/usesdep"}, {Pkg: "m/panics"}})
	status := func(pkg, test string) string {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.tests[key(pkg, test)].Status
	}
	for _, c := range []struct{ pkg, test, want string }{
		{"m/ok", "TestPass", passed}, {"m/ok", "TestFailSub", failed}, {"m/ok", "TestFailSub/a", failed},
		{"m/ok", "TestFailSub/b", passed}, {"m/ok", "TestSkip", skipped},
		{"m/brokentest", "TestBefore", notRun}, {"m/brokentest", "TestAfter", notRun}, {"m/usesdep", "TestUses", notRun},
		{"m/panics", "TestPanic", failed}, {"m/panics", "TestZAfter", notRun},
	} {
		if got := status(c.pkg, c.test); got != c.want {
			t.Errorf("%s %s: %s, want %s", c.pkg, c.test, got, c.want)
		}
	}
	for _, p := range []string{"m/brokentest", "m/usesdep"} {
		if ps := r.pkgs[p]; ps.Status != failed || !ps.Build || r.outputOf(p, "") == "" {
			t.Errorf("%s: %+v, output %q", p, ps, r.outputOf(p, ""))
		}
	}
	if out := r.outputOf("m/ok", "TestFailSub"); !strings.Contains(out, "a broke") {
		t.Errorf("TestFailSub output %q", out)
	}
	if r.info.State != "done" || len(r.pkgList) != 4 {
		t.Fatalf("run %+v, packages %v", r.info, r.pkgList)
	}
	want := []Selection{{Pkg: "m/ok", Tests: []string{"TestFailSub"}}, {Pkg: "m/brokentest"}, {Pkg: "m/usesdep"}, {Pkg: "m/panics", Tests: []string{"TestPanic", "TestZAfter"}}}
	if got := r.failures(); !reflect.DeepEqual(got, want) || r.info.Rerun != 6 {
		t.Fatalf("failures %+v (rerun %d), want %+v", got, r.info.Rerun, want)
	}
	if err := s.validate(r.failures()); err != nil {
		t.Fatalf("rerunning failures: %v", err)
	}
	part := []Selection{{Pkg: "m/brokentest", Tests: []string{"TestBefore"}}}
	if r = execRun(2, part); !reflect.DeepEqual(r.failures(), part) {
		t.Fatalf("partial rerun %+v, want %+v", r.failures(), part)
	}

	slow := []Selection{{Pkg: "m/slow"}}
	r = runOf(3, slow, s.byPath)
	go r.execute(dir, slow)
	for deadline := time.Now().Add(2 * time.Minute); status("m/slow", "TestSlow") != running; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("TestSlow never started")
		}
	}
	r.stop()
	r.stop()
	select {
	case <-r.done:
	case <-time.After(time.Minute):
		t.Fatal("the run didn't end after Stop")
	}
	if r.info.State != "stopped" || status("m/slow", "TestSlow") != notRun {
		t.Fatalf("after stop: %+v, TestSlow %s", r.info, status("m/slow", "TestSlow"))
	}

	writeTree(t, dir, map[string]string{"go.mod": "module m\n\ngo 1.21\nnot a directive\n"})
	if r = execRun(4, []Selection{{Pkg: "m/ok"}}); r.info.State != "error" || !strings.Contains(r.outputOf("", ""), "go.mod") {
		t.Fatalf("broken go.mod: %+v, log %q", r.info, r.outputOf("", ""))
	}
}

func TestFollowReadsLinesAsTheyAreWritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out")
	w, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	in, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	done, finished, lines := make(chan struct{}), make(chan struct{}), make(chan string, 10)
	go func() {
		follow(in, done, func(b []byte) { lines <- string(b) })
		close(finished)
	}()
	expect := func(want string) {
		t.Helper()
		select {
		case l := <-lines:
			if l != want {
				t.Fatalf("line %q, want %q", l, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no line, want %q", want)
		}
	}
	w.WriteString("one\ntw")
	expect("one")
	w.WriteString("o\r\nthree")
	expect("two")
	close(done)
	<-finished
	expect("three")
}

func TestTailKeepsTheEnd(t *testing.T) {
	var tl tail
	tl.write(strings.Repeat("a", maxOutput))
	tl.write("end")
	s := tl.String()
	if !strings.HasPrefix(s, "… earlier output dropped …") || !strings.HasSuffix(s, "end") || len(tl.buf) != maxOutput/2 {
		t.Fatalf("tail: len %d, suffix %q", len(tl.buf), s[len(s)-3:])
	}
}

func TestSameOrigin(t *testing.T) {
	h := sameOrigin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for _, c := range []struct {
		method, host, origin string
		want                 int
	}{
		{"GET", "127.0.0.1:7846", "", 200},
		{"GET", "evil.example:7846", "", 403},
		{"POST", "127.0.0.1:7846", "http://127.0.0.1:7846", 200},
		{"POST", "127.0.0.1:7846", "", 403},
		{"POST", "127.0.0.1:7846", "https://evil.example", 403},
		{"POST", "localhost:7846", "http://localhost:7846", 200},
	} {
		r := httptest.NewRequest(c.method, "/api/run", nil)
		r.Host = c.host
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code != c.want {
			t.Errorf("%s host %s origin %q: %d, want %d", c.method, c.host, c.origin, w.Code, c.want)
		}
	}
}

func TestValidate(t *testing.T) {
	s := newServer(".")
	s.byPath = byPath(Package{Path: "m/a", Tests: []string{"TestA"}})
	for _, c := range []struct {
		sel []Selection
		ok  bool
	}{
		{[]Selection{{Pkg: "m/a"}}, true},
		{[]Selection{{Pkg: "m/a", Tests: []string{"TestA"}}}, true},
		{nil, false},
		{[]Selection{{Pkg: "m/x"}}, false},
		{[]Selection{{Pkg: "m/a", Tests: []string{"TestB"}}}, false},
		{[]Selection{{Pkg: "m/a", Tests: []string{}}}, false},
		{[]Selection{{Pkg: "m/a"}, {Pkg: "m/a"}}, false},
		{[]Selection{{Pkg: "m/a", Tests: []string{"TestA", "TestA"}}}, false},
	} {
		if err := s.validate(c.sel); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.sel, err)
		}
	}
}
