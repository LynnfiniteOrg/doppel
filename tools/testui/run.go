package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/proc"
)

const (
	queued  = "queued"
	running = "running"
	passed  = "pass"
	failed  = "fail"
	skipped = "skip"
	notRun  = "notrun"
)

const maxOutput = 2 << 20

type Selection struct {
	Pkg   string   `json:"pkg"`
	Tests []string `json:"tests,omitempty"`
}

type TestState struct {
	Pkg     string    `json:"pkg"`
	Name    string    `json:"name"`
	Parent  string    `json:"parent,omitempty"`
	Status  string    `json:"status"`
	Started time.Time `json:"started,omitzero"`
	Elapsed float64   `json:"elapsed"`
}

type PkgState struct {
	Path    string  `json:"path"`
	Status  string  `json:"status"`
	Elapsed float64 `json:"elapsed"`
	Build   bool    `json:"build_failed,omitempty"`
}

type RunInfo struct {
	ID       int       `json:"id"`
	State    string    `json:"state"`
	Error    string    `json:"error,omitempty"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitzero"`
	Total    int       `json:"total"`
	Rerun    int       `json:"rerun"`
}

type run struct {
	mu      sync.Mutex
	info    RunInfo
	pkgs    map[string]*PkgState
	pkgList []string
	tests   map[string]*TestState
	order   []string
	output  map[string]*tail
	build   map[string]*tail
	log     tail
	publish func(kind string, v any)
	sel     map[string]Selection
	known   map[string]map[string]bool
	halt    func()
	stopped bool
	done    chan struct{}
}

func key(pkg, test string) string { return pkg + "\x00" + test }

func newRun(id int, sel []Selection, discovered map[string]Package, publish func(string, any)) *run {
	r := &run{info: RunInfo{ID: id, State: "running", Started: time.Now()}, pkgs: map[string]*PkgState{},
		tests: map[string]*TestState{}, output: map[string]*tail{}, build: map[string]*tail{},
		publish: publish, sel: map[string]Selection{}, known: map[string]map[string]bool{}, done: make(chan struct{})}
	for _, s := range sel {
		r.sel[s.Pkg], r.known[s.Pkg] = s, map[string]bool{}
		for _, n := range discovered[s.Pkg].Tests {
			r.known[s.Pkg][n] = true
		}
		r.pkgs[s.Pkg] = &PkgState{Path: s.Pkg, Status: queued}
		r.pkgList = append(r.pkgList, s.Pkg)
		names := s.Tests
		if names == nil {
			names = discovered[s.Pkg].Tests
		}
		for _, n := range names {
			r.addTest(s.Pkg, n, queued)
		}
		r.info.Total += len(names)
	}
	return r
}

func (r *run) addTest(pkg, name, status string) *TestState {
	k := key(pkg, name)
	if t, ok := r.tests[k]; ok {
		return t
	}
	t := &TestState{Pkg: pkg, Name: name, Status: status}
	if i := strings.LastIndex(name, "/"); i > 0 {
		t.Parent = name[:i]
	}
	r.tests[k] = t
	r.order = append(r.order, k)
	return t
}

func invocations(sel []Selection) [][]string {
	base := []string{"go", "test", "-json", "-count=1", "-timeout=3h"}
	var whole []string
	var out [][]string
	for _, s := range sel {
		if s.Tests == nil {
			whole = append(whole, s.Pkg)
			continue
		}
		quoted := make([]string, len(s.Tests))
		for i, n := range s.Tests {
			quoted[i] = regexp.QuoteMeta(n)
		}
		out = append(out, slices.Concat(base, []string{"-run=^(" + strings.Join(quoted, "|") + ")$", s.Pkg}))
	}
	if len(whole) > 0 {
		out = slices.Insert(out, 0, slices.Concat(base, whole))
	}
	return out
}

func (r *run) execute(root string, sel []Selection) {
	defer close(r.done)
	var err error
	for _, argv := range invocations(sel) {
		if err != nil || r.isStopped() {
			break
		}
		err = r.invoke(root, argv)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.info.Finished = time.Now()
	if err == nil && !r.stopped && slices.ContainsFunc(r.pkgList, func(p string) bool { return r.pkgs[p].Status == queued }) {
		err = errors.New("go test ended before it ran every package; see the run log")
	}
	switch {
	case r.stopped:
		r.info.State = "stopped"
	case err != nil:
		r.info.State, r.info.Error = "error", err.Error()
	default:
		r.info.State = "done"
	}
	for _, p := range r.pkgList {
		r.settle(p)
		if s := r.pkgs[p]; s.Status == queued || s.Status == running {
			s.Status = notRun
			r.publish("pkg", *s)
		}
	}
	r.info.Rerun = 0
	for _, s := range r.failuresLocked() {
		r.info.Rerun += cmp.Or(len(s.Tests), len(r.known[s.Pkg]))
	}
	r.publish("run", r.info)
}

func (r *run) settle(pkg string) {
	for _, k := range r.order {
		if t := r.tests[k]; t.Pkg == pkg && (t.Status == queued || t.Status == running) {
			t.Status = notRun
			r.publish("test", *t)
		}
	}
}

func (r *run) setHalt(halt func()) (stopped bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.halt, r.build = halt, map[string]*tail{}
	return r.stopped
}

func (r *run) invoke(root string, argv []string) error {
	f, err := os.CreateTemp("", "testui-*.jsonl")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	p, err := proc.Start(argv, root, os.Environ(), f, nil)
	if err != nil {
		return err
	}
	var once sync.Once
	halt := func() { once.Do(func() { p.Stop(2 * time.Second) }) }
	defer halt()
	if r.setHalt(halt) {
		halt()
	}
	defer func() {
		r.mu.Lock()
		r.halt = nil
		r.mu.Unlock()
	}()
	in, err := os.Open(f.Name())
	if err != nil {
		return err
	}
	defer in.Close()
	follow(in, p.Done(), r.line)
	if code, _ := p.Wait(); (code > 1 || code < 0) && !r.isStopped() {
		return fmt.Errorf("go test exited %d; see the run log", code)
	}
	return nil
}

func follow(in io.Reader, done <-chan struct{}, line func([]byte)) {
	br := bufio.NewReaderSize(in, 64<<10)
	var partial []byte
	for {
		b, err := br.ReadBytes('\n')
		partial = append(partial, b...)
		if err == nil {
			line(bytes.TrimRight(partial, "\r\n"))
			partial = partial[:0]
			continue
		}
		select {
		case <-done:
			rest, _ := io.ReadAll(br)
			for _, l := range bytes.Split(append(partial, rest...), []byte("\n")) {
				if l = bytes.TrimRight(l, "\r"); len(l) > 0 {
					line(l)
				}
			}
			return
		case <-time.After(25 * time.Millisecond):
		}
	}
}

type event struct {
	Time        time.Time
	Action      string
	Package     string
	ImportPath  string
	FailedBuild string
	Test        string
	Elapsed     float64
	Output      string
}

func tailOf(m map[string]*tail, k string) *tail {
	if m[k] == nil {
		m[k] = &tail{}
	}
	return m[k]
}

func (r *run) line(b []byte) {
	var e event
	ok := len(b) > 0 && b[0] == '{' && json.Unmarshal(b, &e) == nil && e.Action != ""
	r.mu.Lock()
	defer r.mu.Unlock()
	ps := r.pkgs[e.Package]
	switch {
	case !ok:
		r.log.write(string(b) + "\n")
	case e.Action == "build-output":
		tailOf(r.build, e.ImportPath).write(e.Output)
	case e.Action == "build-fail":
	case ps == nil && e.Action == "output":
		r.log.write(e.Output)
	case ps == nil:
	case e.Action == "output":
		for name := e.Test; ; name = name[:strings.LastIndex(name, "/")] {
			tailOf(r.output, key(e.Package, name)).write(e.Output)
			if !strings.Contains(name, "/") {
				break
			}
		}
	case e.Test == "":
		r.packageEvent(ps, e)
	default:
		r.testEvent(ps, e)
	}
}

func (r *run) packageEvent(ps *PkgState, e event) {
	switch e.Action {
	case "start":
		ps.Status = running
	case passed, failed, skipped:
		ps.Status, ps.Elapsed = e.Action, e.Elapsed
		if t := r.build[e.FailedBuild]; e.FailedBuild != "" {
			ps.Build = true
			if t != nil {
				tailOf(r.output, key(e.Package, "")).write(t.String())
			}
		}
		r.settle(e.Package)
	default:
		return
	}
	r.publish("pkg", *ps)
}

func (r *run) testEvent(ps *PkgState, e event) {
	t := r.addTest(e.Package, e.Test, queued)
	switch e.Action {
	case "run":
		t.Status, t.Started = running, e.Time
		if ps.Status == queued {
			ps.Status = running
			r.publish("pkg", *ps)
		}
	case passed, failed, skipped:
		t.Status, t.Elapsed = e.Action, e.Elapsed
	default:
		return
	}
	r.publish("test", *t)
}

func (r *run) isRunning() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.info.State == running }

func (r *run) isStopped() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.stopped }

func (r *run) stop() {
	r.mu.Lock()
	halt, already := r.halt, r.stopped
	r.stopped = true
	r.mu.Unlock()
	if halt != nil && !already {
		halt()
	}
}

func (r *run) snapshot() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	pkgs := make([]PkgState, 0, len(r.pkgList))
	for _, p := range r.pkgList {
		pkgs = append(pkgs, *r.pkgs[p])
	}
	tests := make([]TestState, 0, len(r.order))
	for _, k := range r.order {
		tests = append(tests, *r.tests[k])
	}
	return map[string]any{"run": r.info, "packages": pkgs, "tests": tests}
}

func (r *run) outputOf(pkg, test string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if pkg == "" {
		return r.log.String()
	}
	if t := r.output[key(pkg, test)]; t != nil {
		return t.String()
	}
	return ""
}

func (r *run) failures() []Selection { r.mu.Lock(); defer r.mu.Unlock(); return r.failuresLocked() }

func (r *run) failuresLocked() []Selection {
	failedIn := map[string]bool{}
	for _, k := range r.order {
		if t := r.tests[k]; t.Parent == "" && t.Status == failed && r.known[t.Pkg][t.Name] {
			failedIn[t.Pkg] = true
		}
	}
	byPkg := map[string][]string{}
	for _, k := range r.order {
		if t := r.tests[k]; t.Parent == "" && r.known[t.Pkg][t.Name] && (t.Status == failed || (t.Status == notRun && failedIn[t.Pkg])) {
			byPkg[t.Pkg] = append(byPkg[t.Pkg], t.Name)
		}
	}
	var sel []Selection
	for _, p := range r.pkgList {
		if names := byPkg[p]; len(names) > 0 {
			sel = append(sel, Selection{Pkg: p, Tests: names})
		} else if st := r.pkgs[p].Status; st == failed || (st == notRun && r.info.State == "error") {
			sel = append(sel, r.sel[p])
		}
	}
	return sel
}

type tail struct {
	buf     []byte
	dropped bool
}

func (t *tail) write(s string) {
	t.buf = append(t.buf, s...)
	if len(t.buf) > maxOutput {
		t.buf = append(make([]byte, 0, maxOutput), t.buf[len(t.buf)-maxOutput/2:]...)
		t.dropped = true
	}
}

func (t *tail) String() string {
	if t.dropped {
		return "… earlier output dropped …\n" + string(t.buf)
	}
	return string(t.buf)
}
