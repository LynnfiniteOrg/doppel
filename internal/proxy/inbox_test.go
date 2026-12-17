package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/appidle"
	"github.com/LynnfiniteOrg/doppel/internal/inbox"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

type stubPredicate struct {
	mu      sync.Mutex
	calls   int
	lastDB  string
	lastSQL string
	fn      func(calls int, query, db string) (bool, error)
}

func (s *stubPredicate) CheckPredicate(ctx context.Context, query, db string) (bool, error) {
	if err := state.ValidatePredicateSQL(query); err != nil {
		return false, err
	}
	s.mu.Lock()
	s.calls++
	s.lastSQL = query
	s.lastDB = db
	n := s.calls
	fn := s.fn
	s.mu.Unlock()
	if fn == nil {
		return false, nil
	}
	return fn(n, query, db)
}

func inboxExtractor(c record.Call) (string, []map[string]any, bool) {
	switch c.Service {
	case "mail":
		if m, ok := c.Request.(map[string]any); ok {
			return "emails", []map[string]any{m}, true
		}
	case "sms":
		if m, ok := c.Request.(map[string]any); ok {
			return "sms", []map[string]any{m}, true
		}
	case "webhooks":
		if m, ok := c.Request.(map[string]any); ok {
			return "webhooks", []map[string]any{m}, true
		}
	case "slack":
		if m, ok := c.Request.(map[string]any); ok {
			return "messages", []map[string]any{m}, true
		}
	}
	return "", nil, false
}

func TestInboxEndpointAndUnrecorded(t *testing.T) {
	s := newIdleSetup(t, true, nil)
	in := inbox.New(inboxExtractor)
	in.Attach(s.rec)
	s.proxy.SetInbox(in)
	reqs := record.NewRequests()
	s.proxy.NumberRequests(reqs)

	if w := s.do(t, "POST", InboxPath); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET" {
		t.Fatalf("POST inbox = %d allow=%q", w.Code, w.Header().Get("Allow"))
	}
	for _, bad := range []string{"?bogus=1", "?kind=push", "?after=-1", "?after=abc"} {
		if w := s.do(t, "GET", InboxPath+bad); w.Code != http.StatusBadRequest {
			t.Fatalf("GET %s%s = %d", InboxPath, bad, w.Code)
		}
	}

	w := s.do(t, "GET", InboxPath)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"items":[],"total":0}` {
		t.Fatalf("empty inbox: %d %s", w.Code, w.Body.String())
	}

	s.rec.Add(record.Call{
		Service: "mail",
		Kind:    record.Request,
		Method:  "POST",
		Path:    "/emails",
		Status:  200,
		Request: map[string]any{
			"to":      []any{"Ada <ada@example.test>"},
			"subject": "Verify email",
			"text":    "https://site.test/verify?a=1&b=2",
		},
	})
	s.rec.Add(record.Call{
		Service: "slack",
		Kind:    record.Request,
		Method:  "POST",
		Path:    "/services/T/B/X",
		Status:  200,
		Request: map[string]any{"channel": "#general", "text": "Hello"},
	})

	w = s.do(t, "GET", InboxPath+"?kind=email&to=ada@example.test")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "https://site.test/verify?a=1&b=2") {
		t.Fatalf("filtered inbox: %d %s", w.Code, w.Body.String())
	}
	var res struct {
		Items []inbox.Entry `json:"items"`
		Total int           `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Total != 2 || len(res.Items) != 1 || res.Items[0].Index != 1 {
		t.Fatalf("decoded inbox: %+v err=%v", res, err)
	}

	s.do(t, "GET", "/after")
	if got := reqs.Next(); got != 2 {
		t.Fatalf("inbox requests must not advance request numbering: next=%d", got)
	}
	calls := s.recorded(t)
	if len(calls) != 3 || calls[2].Path != "/after" {
		t.Fatalf("calls must not record /_doppel/inbox: %+v", calls)
	}
	if strings.Contains(s.trace(), InboxPath) {
		t.Fatalf("app must not see %s: %s", InboxPath, s.trace())
	}
}

func TestWaitForInbox(t *testing.T) {
	idle := true
	s := newIdleSetup(t, true, func(int) appidle.Result {
		if idle {
			return appidle.Result{Idle: true}
		}
		return appidle.Result{Pending: []string{"setTimeout 10 ms (bg)"}}
	})
	if w := s.do(t, "GET", WaitPath+"?for=email"); w.Code != http.StatusNotImplemented {
		t.Fatalf("missing inbox should return 501, got %d", w.Code)
	}

	in := inbox.New(inboxExtractor)
	in.Attach(s.rec)
	s.proxy.SetInbox(in)
	reqs := record.NewRequests()
	s.proxy.NumberRequests(reqs)

	for _, bad := range []string{
		"?bogus=1",
		"?for=",
		"?for=invalid",
		"?for=email&kind=sms",
		"?for=email&count=0",
		"?for=email&count=abc",
		"?for=email&query=SELECT+1",
	} {
		if w := s.do(t, "GET", WaitPath+bad); w.Code != http.StatusBadRequest {
			t.Fatalf("GET %s%s = %d %s", WaitPath, bad, w.Code, w.Body.String())
		}
	}

	w := s.do(t, "GET", WaitPath+"?for=email&to=bob@example.test&timeout=25ms")
	if w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), `"matched":false`) {
		t.Fatalf("timeout: %d %s", w.Code, w.Body.String())
	}

	time.AfterFunc(20*time.Millisecond, func() {
		s.rec.Add(record.Call{
			Service: "mail",
			Kind:    record.Request,
			Method:  "POST",
			Path:    "/emails",
			Status:  200,
			Request: map[string]any{"to": []any{"bob@example.test"}, "subject": "One"},
		})
		s.rec.Add(record.Call{
			Service: "mail",
			Kind:    record.Request,
			Method:  "POST",
			Path:    "/emails",
			Status:  200,
			Request: map[string]any{"to": []any{"bob@example.test"}, "subject": "Two"},
		})
	})

	w = s.do(t, "GET", WaitPath+"?for=email&to=bob@example.test&count=2&timeout=1s")
	if w.Code != 200 {
		t.Fatalf("wait inbox: %d %s", w.Code, w.Body.String())
	}
	var body struct {
		Matched bool          `json:"matched"`
		Idle    bool          `json:"idle"`
		Items   []inbox.Entry `json:"items"`
		Total   int           `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body.Matched || !body.Idle || len(body.Items) != 2 || body.Total != 2 {
		t.Fatalf("unexpected wait inbox body: %+v err=%v", body, err)
	}

	idle = false
	w = s.do(t, "POST", WaitPath+"?for=inbox&kind=email&timeout=50ms")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"matched":true`) || !strings.Contains(w.Body.String(), `"idle":false`) || !strings.Contains(w.Body.String(), `"pending":["setTimeout 10 ms (bg)"]`) {
		t.Fatalf("matched while not idle: %d %s", w.Code, w.Body.String())
	}
	if len(s.rec.Warnings()) != 1 || !strings.Contains(s.rec.Warnings()[0], "within 50ms (/_doppel/wait timeout)") {
		t.Fatalf("expected 1 nominal idle warning, got %v", s.rec.Warnings())
	}

	s.act.Begin()
	in.RecordCall(record.Call{
		Service: "mail",
		Kind:    record.Request,
		Method:  "POST",
		Path:    "/emails",
		Status:  200,
		Request: map[string]any{"to": []any{"busy@example.com"}, "subject": "Busy"},
	})
	start := time.Now()
	wBusy := s.do(t, "GET", WaitPath+"?for=email&to=busy@example.com&timeout=80ms")
	elapsed := time.Since(start)
	s.act.End()
	if wBusy.Code != 200 || !strings.Contains(wBusy.Body.String(), `"matched":true`) || !strings.Contains(wBusy.Body.String(), `"idle":false`) {
		t.Fatalf("matched wait with busy act: %d %s", wBusy.Code, wBusy.Body.String())
	}
	if elapsed > 2*time.Second {
		t.Fatalf("matched wait overshot deadline onto 30s settle: %s", elapsed)
	}

	s.do(t, "GET", "/after")
	if got := reqs.Next(); got != 2 {
		t.Fatalf("wait must not advance request numbering: next=%d", got)
	}
	calls := s.recorded(t)
	if len(calls) != 3 || calls[2].Path != "/after" {
		t.Fatalf("wait must not be recorded: %+v", calls)
	}
}

func TestWaitForSQLPredicate(t *testing.T) {
	s := newIdleSetup(t, true, nil)
	if w := s.do(t, "GET", WaitPath+"?for=SELECT+1"); w.Code != http.StatusNotImplemented {
		t.Fatalf("missing predicate checker should return 501, got %d", w.Code)
	}

	pred := &stubPredicate{}
	s.proxy.SetPredicate(pred)
	reqs := record.NewRequests()
	s.proxy.NumberRequests(reqs)

	for _, bad := range []string{
		"?for=sql",
		"?for=sql&query=",
		"?for=sql&query=DELETE+FROM+x",
		"?for=SELECT+1&query=SELECT+2",
		"?for=SELECT+1&kind=email",
		"?for=UPDATE+x+SET+y=1",
	} {
		if w := s.do(t, "GET", WaitPath+bad); w.Code != http.StatusBadRequest {
			t.Fatalf("GET %s%s = %d %s", WaitPath, bad, w.Code, w.Body.String())
		}
	}

	pred.fn = func(calls int, query, db string) (bool, error) {
		return false, state.ErrInvalidPredicate
	}
	if w := s.do(t, "GET", WaitPath+"?for=SELECT+*+FROM+missing"); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid table error: %d %s", w.Code, w.Body.String())
	}

	pred.fn = func(calls int, query, db string) (bool, error) {
		return false, errors.New("db down")
	}
	if w := s.do(t, "GET", WaitPath+"?for=SELECT+1"); w.Code != http.StatusInternalServerError {
		t.Fatalf("unexpected error: %d %s", w.Code, w.Body.String())
	}

	pred.mu.Lock()
	pred.calls = 0
	pred.fn = func(calls int, query, db string) (bool, error) {
		return calls >= 3, nil
	}
	pred.mu.Unlock()

	w := s.do(t, "GET", WaitPath+"?for=sql&query=SELECT+COUNT(*)+FROM+jobs&db=app&timeout=1s")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"matched":true`) || !strings.Contains(w.Body.String(), `"idle":true`) {
		t.Fatalf("sql wait match: %d %s", w.Code, w.Body.String())
	}
	if pred.lastDB != "app" || pred.lastSQL != "SELECT COUNT(*) FROM jobs" {
		t.Fatalf("lastDB=%q lastSQL=%q", pred.lastDB, pred.lastSQL)
	}

	pred.mu.Lock()
	pred.fn = func(calls int, query, db string) (bool, error) { return false, nil }
	pred.mu.Unlock()
	if w := s.do(t, "GET", WaitPath+"?for=SELECT+1&timeout=40ms"); w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), `"matched":false`) {
		t.Fatalf("sql wait timeout: %d %s", w.Code, w.Body.String())
	}

	pred.mu.Lock()
	pred.fn = func(calls int, query, db string) (bool, error) { return true, nil }
	pred.mu.Unlock()
	w = s.do(t, "GET", WaitPath+"?for="+url.QueryEscape("/* lead */ SELECT*FROM jobs")+"&timeout=1s")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"matched":true`) {
		t.Fatalf("leading comment / no-space SELECT*: %d %s", w.Code, w.Body.String())
	}

	s.do(t, "GET", "/after")
	if got := reqs.Next(); got != 2 {
		t.Fatalf("sql wait must not advance request numbering: next=%d", got)
	}
	calls := s.recorded(t)
	if len(calls) != 1 || calls[0].Path != "/after" || filepath.Base(s.file) != "calls.jsonl" {
		t.Fatalf("sql wait must not be recorded: %+v", calls)
	}
}

func TestWaitRealMonitorDeadlineAndWarning(t *testing.T) {
	for _, replyEmptyStatus := range []bool{false, true} {
		name := "silent"
		if replyEmptyStatus {
			name = "empty-status"
		}
		t.Run(name, func(t *testing.T) {
			mon, err := appidle.Listen()
			if err != nil {
				t.Fatal(err)
			}
			defer mon.Close()

			c, err := appidle.Dial(mon.Addr())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()

			helloAck := make(chan struct{})
			_, _ = c.Write([]byte(`{"hello":"peer-1"}` + "\n"))
			go func() {
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					var msg struct {
						Op string `json:"op"`
						ID int64  `json:"id"`
					}
					if json.Unmarshal(sc.Bytes(), &msg) != nil {
						continue
					}
					if replyEmptyStatus && msg.Op == "status" {
						b, _ := json.Marshal(map[string]any{"id": msg.ID, "idle": true, "pending": []string{}})
						_, _ = c.Write(append(b, '\n'))
					}
				}
			}()
			go func() {
				for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
					if mon.Connected() == 1 {
						close(helloAck)
						return
					}
				}
			}()
			<-helloAck

			rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			defer rec.Close()
			p := New("/p", "http://127.0.0.1:1", http.DefaultTransport, rec, record.NewActivity(), record.NewGate())
			p.SetIdle(mon, 2*time.Second, true)

			start := time.Now()
			w := httptest.NewRecorder()
			p.ServeHTTP(w, httptest.NewRequest("GET", "http://proxy/p"+WaitPath+"?timeout=25ms", nil))
			took := time.Since(start)

			if w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), `"idle":false`) {
				t.Fatalf("expected 504 idle:false, got %d %s", w.Code, w.Body.String())
			}
			if took > 150*time.Millisecond {
				t.Fatalf("real monitor wait overran 25ms timeout to %s", took)
			}
			warns := rec.Warnings()
			if len(warns) != 1 || !strings.Contains(warns[0], "within 25ms (/_doppel/wait timeout)") {
				t.Fatalf("unexpected warnings: %v", warns)
			}
		})
	}

	t.Run("activity-timeout-warns", func(t *testing.T) {
		rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer rec.Close()
		act := record.NewActivity()
		act.Begin()
		defer act.End()
		p := New("/p", "http://127.0.0.1:1", http.DefaultTransport, rec, act, record.NewGate())

		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest("GET", "http://proxy/p"+WaitPath+"?timeout=30ms", nil))
		if w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), `"timed out waiting for in-flight requests"`) {
			t.Fatalf("expected 504 with pending reason, got %d %s", w.Code, w.Body.String())
		}
		warns := rec.Warnings()
		if len(warns) != 1 || !strings.Contains(warns[0], "within 30ms (/_doppel/wait timeout)") {
			t.Fatalf("expected activity timeout warning, got %v", warns)
		}
	})
}

func TestSettleAfterMatchExpiredDeadlineWarns(t *testing.T) {
	t.Run("inflight-request", func(t *testing.T) {
		rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer rec.Close()
		act := record.NewActivity()
		act.Begin()
		defer act.End()
		p := New("/p", "http://127.0.0.1:1", http.DefaultTransport, rec, act, record.NewGate())

		r := p.settleAfterMatch("after wait", time.Now().Add(-time.Millisecond), 50*time.Millisecond, "/_doppel/wait timeout")
		if r.Idle || len(r.Pending) != 1 || r.Pending[0] != "timed out waiting for in-flight requests" {
			t.Fatalf("got %+v", r)
		}
		warns := rec.Warnings()
		if len(warns) != 1 || !strings.Contains(warns[0], "within 50ms (/_doppel/wait timeout)") {
			t.Fatalf("unexpected warnings: %v", warns)
		}
	})

	t.Run("app-idle-needed", func(t *testing.T) {
		rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer rec.Close()
		mon, err := appidle.Listen()
		if err != nil {
			t.Fatal(err)
		}
		defer mon.Close()
		p := New("/p", "http://127.0.0.1:1", http.DefaultTransport, rec, record.NewActivity(), record.NewGate())
		p.SetIdle(mon, 2*time.Second, true)

		r := p.settleAfterMatch("after wait", time.Now().Add(-time.Millisecond), 50*time.Millisecond, "/_doppel/wait timeout")
		if r.Idle || len(r.Pending) != 1 || r.Pending[0] != "timed out waiting for app to become idle" {
			t.Fatalf("got %+v", r)
		}
		warns := rec.Warnings()
		if len(warns) != 1 || !strings.Contains(warns[0], "within 50ms (/_doppel/wait timeout)") {
			t.Fatalf("unexpected warnings: %v", warns)
		}
	})

	t.Run("no-app-idle-returns-idle", func(t *testing.T) {
		rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer rec.Close()
		p := New("/p", "http://127.0.0.1:1", http.DefaultTransport, rec, record.NewActivity(), record.NewGate())

		r := p.settleAfterMatch("after wait", time.Now().Add(-time.Millisecond), 50*time.Millisecond, "/_doppel/wait timeout")
		if !r.Idle || len(r.Pending) != 0 {
			t.Fatalf("got %+v", r)
		}
		if warns := rec.Warnings(); len(warns) != 0 {
			t.Fatalf("unexpected warnings: %v", warns)
		}
	})
}

func TestWaitForInboxAndSQLWhileRequestInFlight(t *testing.T) {
	runHoldCase := func(t *testing.T, withIdleMonitor bool, releaseAfter time.Duration, query string, wantIdle bool, wantPending string) {
		t.Helper()
		var s *idleSetup
		if withIdleMonitor {
			s = newIdleSetup(t, true, func(int) appidle.Result {
				if releaseAfter > 0 {
					for waitUntil := time.Now().Add(450 * time.Millisecond); time.Now().Before(waitUntil); time.Sleep(time.Millisecond) {
						if s.proxy.inflight.Load() == 0 {
							return appidle.Result{Idle: true}
						}
					}
				}
				if s.proxy.inflight.Load() > 0 {
					return appidle.Result{Pending: []string{"incoming request GET /hold"}}
				}
				return appidle.Result{Idle: true}
			})
		} else {
			s = newIdleSetup(t, false, nil)
			s.proxy.SetIdle(nil, 2*time.Second, false)
		}

		in := inbox.New(inboxExtractor)
		in.Attach(s.rec)
		s.proxy.SetInbox(in)
		in.RecordCall(record.Call{
			Service: "mail",
			Kind:    record.Request,
			Method:  "POST",
			Path:    "/emails",
			Status:  200,
			Request: map[string]any{"to": []any{"hold@example.test"}, "subject": "Hold"},
		})
		s.proxy.SetPredicate(&stubPredicate{fn: func(int, string, string) (bool, error) { return true, nil }})

		holdDone := make(chan struct{})
		var releaseOnce sync.Once
		closeRelease := func() {
			releaseOnce.Do(func() {
				close(s.release)
			})
		}
		releaseHold := func() {
			closeRelease()
			<-holdDone
		}
		defer releaseHold()

		go func() {
			s.do(t, "GET", "/hold")
			close(holdDone)
		}()
		for s.proxy.inflight.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		if releaseAfter > 0 {
			time.AfterFunc(releaseAfter, closeRelease)
		}

		w := s.do(t, "GET", WaitPath+query)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s%s = %d %s", WaitPath, query, w.Code, w.Body.String())
		}
		var body struct {
			Matched bool     `json:"matched"`
			Idle    bool     `json:"idle"`
			Pending []string `json:"pending"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal %s: %v", w.Body.String(), err)
		}
		if !body.Matched || body.Idle != wantIdle {
			t.Fatalf("unexpected body %+v (wantIdle=%v)", body, wantIdle)
		}
		if !wantIdle {
			if len(body.Pending) != 1 || body.Pending[0] != wantPending {
				t.Fatalf("pending = %v, want [%s]", body.Pending, wantPending)
			}
			if warns := s.rec.Warnings(); len(warns) != 1 {
				t.Fatalf("expected 1 warning, got %v", warns)
			}
		} else if warns := s.rec.Warnings(); len(warns) != 0 {
			t.Fatalf("unexpected warnings: %v", warns)
		}
		releaseHold()
	}

	for _, tc := range []struct {
		name            string
		withIdleMonitor bool
		releaseAfter    time.Duration
		query           string
		wantIdle        bool
		wantPending     string
	}{
		{"inbox-app-idle-busy", true, 0, "?for=email&to=hold@example.test&timeout=40ms", false, "incoming request GET /hold"},
		{"sql-app-idle-busy", true, 0, "?for=SELECT+1&timeout=40ms", false, "incoming request GET /hold"},
		{"inbox-no-monitor-inflight", false, 0, "?for=email&to=hold@example.test&timeout=40ms", false, "timed out waiting for in-flight app requests"},
		{"sql-no-monitor-inflight", false, 0, "?for=SELECT+1&timeout=40ms", false, "timed out waiting for in-flight app requests"},
		{"inbox-finishes-before-deadline", false, 20 * time.Millisecond, "?for=email&to=hold@example.test&timeout=500ms", true, ""},
		{"sql-finishes-before-deadline", true, 20 * time.Millisecond, "?for=SELECT+1&timeout=500ms", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runHoldCase(t, tc.withIdleMonitor, tc.releaseAfter, tc.query, tc.wantIdle, tc.wantPending)
		})
	}
}

func TestWaitDoesNotReportIdleDuringPreForwardSettle(t *testing.T) {
	settling := make(chan struct{})
	releaseSettle := make(chan struct{})
	var releaseOnce sync.Once
	unlockSettle := func() {
		releaseOnce.Do(func() {
			close(releaseSettle)
		})
	}
	defer unlockSettle()

	s := newIdleSetup(t, true, func(n int) appidle.Result {
		if n == 1 {
			close(settling)
			<-releaseSettle
		}
		return appidle.Result{Idle: true}
	})
	s.proxy.SetPredicate(&stubPredicate{fn: func(int, string, string) (bool, error) { return true, nil }})

	reqDone := make(chan struct{})
	go func() {
		s.do(t, "GET", "/after")
		close(reqDone)
	}()
	<-settling

	wBare := s.do(t, "GET", WaitPath+"?timeout=40ms")
	if wBare.Code != http.StatusGatewayTimeout || !strings.Contains(wBare.Body.String(), `"timed out waiting for in-flight app requests"`) {
		t.Fatalf("bare wait during pre-forward settle: %d %s", wBare.Code, wBare.Body.String())
	}

	wSQL := s.do(t, "GET", WaitPath+"?for=SELECT+1&timeout=40ms")
	if wSQL.Code != http.StatusOK || !strings.Contains(wSQL.Body.String(), `"idle":false`) || !strings.Contains(wSQL.Body.String(), `"timed out waiting for in-flight app requests"`) {
		t.Fatalf("sql wait during pre-forward settle: %d %s", wSQL.Code, wSQL.Body.String())
	}

	unlockSettle()
	<-reqDone
}
