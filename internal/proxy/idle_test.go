package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/appidle"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type fakeIdle struct {
	mu     sync.Mutex
	log    *[]string
	limits []time.Duration
	answer func(n int) appidle.Result
}

func (f *fakeIdle) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.limits)
}

type idleSetup struct {
	proxy   *Proxy
	rec     *record.Recorder
	file    string
	idle    *fakeIdle
	act     *record.Activity
	mu      *sync.Mutex
	log     *[]string
	held    chan struct{}
	release chan struct{}
}

func newIdleSetup(t *testing.T, auto bool, answer func(int) appidle.Result) *idleSetup {
	t.Helper()
	var mu sync.Mutex
	log := &[]string{}
	held := make(chan struct{})
	release := make(chan struct{})
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*log = append(*log, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/hold" {
			close(held)
			<-release
		}
		io.WriteString(w, "ok")
	}))
	t.Cleanup(app.Close)
	file := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	act := record.NewActivity()
	idle := &fakeIdle{log: log, answer: answer}
	p := New("/p", app.URL, nil, rec, act, record.NewGate())
	p.SetIdle(lockedIdle{idle, &mu}, 2*time.Second, auto)
	return &idleSetup{proxy: p, rec: rec, file: file, idle: idle, act: act, mu: &mu, log: log, held: held, release: release}
}

type lockedIdle struct {
	f  *fakeIdle
	mu *sync.Mutex
}

func (l lockedIdle) Wait(limit time.Duration) appidle.Result {
	l.mu.Lock()
	l.f.mu.Lock()
	l.f.limits = append(l.f.limits, limit)
	n := len(l.f.limits)
	*l.f.log = append(*l.f.log, "wait")
	l.f.mu.Unlock()
	l.mu.Unlock()
	if l.f.answer == nil {
		return appidle.Result{Idle: true}
	}
	return l.f.answer(n)
}

func (l lockedIdle) WaitDeadline(deadline time.Time) appidle.Result {
	return l.Wait(time.Until(deadline))
}

func (s *idleSetup) do(t *testing.T, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.proxy.ServeHTTP(w, httptest.NewRequest(method, "http://proxy/p"+path, nil))
	return w
}

func (s *idleSetup) trace() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(*s.log, ", ")
}

func (s *idleSetup) recorded(t *testing.T) []record.Call {
	t.Helper()
	s.rec.Close()
	calls, err := record.Load(s.file)
	if err != nil {
		t.Fatal(err)
	}
	return calls
}

func TestWaitsForTheAppBeforeEachRequest(t *testing.T) {
	s := newIdleSetup(t, true, nil)
	s.do(t, "POST", "/publish")
	s.do(t, "GET", "/status")
	s.proxy.Settle("the end of the run")
	if got := s.trace(); got != "wait, POST /publish, wait, GET /status, wait" {
		t.Fatalf("got %s", got)
	}
	if len(s.rec.Warnings()) != 0 {
		t.Fatalf("warnings: %v", s.rec.Warnings())
	}
}

func (s *idleSetup) hold(t *testing.T) func() {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.do(t, "GET", "/hold")
	}()
	release := sync.OnceFunc(func() {
		close(s.release)
		<-done
	})
	t.Cleanup(release)
	select {
	case <-s.held:
	case <-done:
		t.Fatal("/hold returned before reaching the app")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for /hold to reach the app")
	}
	return release
}

func TestConcurrentRequestsDontWaitForEachOther(t *testing.T) {
	s := newIdleSetup(t, true, nil)
	release := s.hold(t)
	s.do(t, "GET", "/other")
	release()
	if got := s.trace(); got != "wait, GET /hold, GET /other" {
		t.Fatalf("got %s", got)
	}
}

func TestIdleLimitWarnsOnce(t *testing.T) {
	s := newIdleSetup(t, true, func(int) appidle.Result {
		return appidle.Result{Pending: []string{"setTimeout 11 ms (refill)"}}
	})
	for _, p := range []string{"/a", "/b", "/c"} {
		if w := s.do(t, "GET", p); w.Code != 200 {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	w := s.rec.Warnings()
	want := "before GET /a (still pending: setTimeout 11 ms (refill)) and 2 more: the app was not idle within 2s (app.idle.timeout), so doppel went on without it"
	if len(w) != 1 || !strings.HasPrefix(w[0], want) {
		t.Fatalf("warnings %q, want one starting %q", w, want)
	}
	if calls := s.recorded(t); len(calls) != 3 {
		t.Fatalf("recorded %d calls", len(calls))
	}
}

func TestIdleWaitOff(t *testing.T) {
	s := newIdleSetup(t, false, nil)
	s.do(t, "POST", "/publish")
	s.proxy.Settle("the end of the run")
	if s.idle.calls() != 0 {
		t.Fatalf("waited %d times", s.idle.calls())
	}
	if w := s.do(t, "GET", WaitPath); w.Code != 200 || s.idle.calls() != 1 {
		t.Fatalf("endpoint: %d, %d waits", w.Code, s.idle.calls())
	}
}

func TestWaitEndpoint(t *testing.T) {
	idle := true
	s := newIdleSetup(t, true, func(int) appidle.Result {
		if idle {
			return appidle.Result{Idle: true}
		}
		return appidle.Result{Pending: []string{"incoming request GET /events"}}
	})
	w := s.do(t, "GET", WaitPath)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"idle":true}` || w.Header().Get("Doppel-Service") != "proxy" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := s.do(t, "POST", WaitPath+"?timeout=30s"); w.Code != 200 || s.idle.limits[1] > 30*time.Second || s.idle.limits[1] < 29*time.Second {
		t.Fatalf("%d, limits %v", w.Code, s.idle.limits)
	}
	for _, bad := range []string{"soon", "-1s", "11m"} {
		if w := s.do(t, "GET", WaitPath+"?timeout="+bad); w.Code != 400 {
			t.Fatalf("timeout=%s: %d", bad, w.Code)
		}
	}
	idle = false
	w = s.do(t, "GET", WaitPath+"?timeout=10ms")
	var body struct {
		Idle    bool     `json:"idle"`
		Pending []string `json:"pending"`
	}
	json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusGatewayTimeout || body.Idle || strings.Join(body.Pending, "") != "incoming request GET /events" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !strings.HasPrefix(strings.Join(s.rec.Warnings(), ""), "at /_doppel/wait (still pending: incoming request GET /events): the app was not idle within 10ms") {
		t.Fatalf("warnings %q", s.rec.Warnings())
	}
	idle = true
	s.do(t, "GET", "/after")
	calls := s.recorded(t)
	if len(calls) != 1 || calls[0].Path != "/after" || calls[0].Seq != 1 {
		t.Fatalf("recorded %+v", calls)
	}
	if got := s.trace(); strings.Contains(got, WaitPath) {
		t.Fatalf("the app saw the wait endpoint: %s", got)
	}
}

func TestWebhookStartedWorkIsWaitedFor(t *testing.T) {
	var s *idleSetup
	s = newIdleSetup(t, true, func(n int) appidle.Result {
		if n == 1 {
			s.act.Begin()
			time.AfterFunc(50*time.Millisecond, s.act.End)
		}
		return appidle.Result{Idle: true}
	})
	s.proxy.Settle("the end of the run")
	if s.idle.calls() != 2 || !s.act.Idle() {
		t.Fatalf("waited for the app %d times", s.idle.calls())
	}
}

func TestDirectRequestsWaitForTheApp(t *testing.T) {
	busy := func(int) appidle.Result { return appidle.Result{Pending: []string{"setTimeout 100 ms (announce)"}} }
	s := newIdleSetup(t, true, busy)
	s.act.SetSettle(s.proxy.SettleDirect)
	s.act.Settle("before a request sent straight to a fake", time.Minute)
	if s.idle.calls() != 1 {
		t.Fatalf("the app was asked %d times, want once", s.idle.calls())
	}
	if w := s.rec.Warnings(); len(w) != 1 || !strings.Contains(w[0], "before a request sent straight to a fake (still pending: setTimeout 100 ms (announce))") {
		t.Fatalf("warnings: %v", w)
	}
	off := newIdleSetup(t, false, busy)
	off.act.Settle("before a request sent straight to a fake", time.Minute)
	if off.idle.calls() != 0 || len(off.rec.Warnings()) != 0 {
		t.Fatalf("without the wait the app was asked %d times: %v", off.idle.calls(), off.rec.Warnings())
	}
}

func TestDirectRequestDuringAScenarioRequestWaitsForTheFakesOnly(t *testing.T) {
	s := newIdleSetup(t, true, nil)
	s.act.SetSettle(s.proxy.SettleDirect)
	s.hold(t)
	before := s.idle.calls()
	s.act.Settle("before a request sent straight to a fake", time.Minute)
	if s.idle.calls() != before {
		t.Fatalf("the app was asked while a scenario request was in flight")
	}
}
