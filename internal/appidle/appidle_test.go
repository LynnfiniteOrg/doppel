package appidle

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type thread struct {
	t    *testing.T
	c    net.Conn
	mu   sync.Mutex
	seen []string
}

func connect(t *testing.T, m *Monitor, key string, answer func(op string, id int64, reply func(any))) *thread {
	t.Helper()
	c, err := dial(m.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	th := &thread{t: t, c: c}
	var wmu sync.Mutex
	send := func(v any) {
		b, _ := json.Marshal(v)
		wmu.Lock()
		c.Write(append(b, '\n'))
		wmu.Unlock()
	}
	send(map[string]string{"hello": key})
	go func() {
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			var msg struct {
				Op string `json:"op"`
				ID int64  `json:"id"`
			}
			json.Unmarshal(sc.Bytes(), &msg)
			th.mu.Lock()
			th.seen = append(th.seen, msg.Op)
			th.mu.Unlock()
			answer(msg.Op, msg.ID, send)
		}
	}()
	return th
}

func (th *thread) asked(op string) int {
	th.mu.Lock()
	defer th.mu.Unlock()
	n := 0
	for _, s := range th.seen {
		if s == op {
			n++
		}
	}
	return n
}

func listenT(t *testing.T) *Monitor {
	t.Helper()
	m, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

func waitConnected(t *testing.T, m *Monitor, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if len(m.connected()) == n {
			return
		}
	}
	t.Fatalf("want %d threads connected, have %d", n, len(m.connected()))
}

func idleAfter(d time.Duration, pending ...string) func(string, int64, func(any)) {
	return func(op string, id int64, reply func(any)) {
		switch op {
		case "wait":
			time.AfterFunc(d, func() { reply(map[string]any{"id": id, "idle": true}) })
		case "status":
			reply(map[string]any{"id": id, "idle": len(pending) == 0, "pending": pending})
		}
	}
}

func TestNothingConnectedIsIdle(t *testing.T) {
	m := listenT(t)
	start := time.Now()
	if r := m.Wait(time.Second); !r.Idle || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("%+v after %s", r, time.Since(start))
	}
}

func TestWaitsForTheAnswer(t *testing.T) {
	m := listenT(t)
	th := connect(t, m, "100", idleAfter(150*time.Millisecond))
	waitConnected(t, m, 1)
	start := time.Now()
	r := m.Wait(2 * time.Second)
	if took := time.Since(start); !r.Idle || took < 150*time.Millisecond || took > time.Second {
		t.Fatalf("%+v after %s", r, took)
	}
	if n := th.asked("wait"); n != 1 {
		t.Errorf("asked %d times", n)
	}
}

func TestLimitReportsWhatIsPending(t *testing.T) {
	m := listenT(t)
	connect(t, m, "100", idleAfter(time.Hour, "setTimeout 11 ms (refill)", "setTimeout 11 ms (refill)", "incoming request GET /events"))
	waitConnected(t, m, 1)
	start := time.Now()
	r := m.Wait(200 * time.Millisecond)
	took := time.Since(start)
	if r.Idle || strings.Join(r.Pending, "; ") != "incoming request GET /events; setTimeout 11 ms (refill) ×2" {
		t.Fatalf("%+v", r)
	}
	if took < 200*time.Millisecond || took > 200*time.Millisecond+statusWait+300*time.Millisecond {
		t.Errorf("took %s", took)
	}
}

func TestSilentThread(t *testing.T) {
	m := listenT(t)
	connect(t, m, "100", func(string, int64, func(any)) {})
	waitConnected(t, m, 1)
	r := m.Wait(100 * time.Millisecond)
	if r.Idle || len(r.Pending) != 1 || !strings.Contains(r.Pending[0], "process 100 didn't answer") {
		t.Fatalf("%+v", r)
	}
}

func TestChildCountsUntilItConnects(t *testing.T) {
	m := listenT(t)
	var mu sync.Mutex
	children := []map[string]string{{"key": "200", "what": "child process node (pid 200)"}}
	connect(t, m, "100", func(op string, id int64, reply func(any)) {
		mu.Lock()
		defer mu.Unlock()
		reply(map[string]any{"id": id, "idle": op == "wait", "children": children})
	})
	waitConnected(t, m, 1)
	r := m.Wait(100 * time.Millisecond)
	if r.Idle || strings.Join(r.Pending, "") != "child process node (pid 200), still running" {
		t.Fatalf("%+v", r)
	}
	time.AfterFunc(150*time.Millisecond, func() { connect(t, m, "200", idleAfter(100*time.Millisecond)) })
	start := time.Now()
	r = m.Wait(5 * time.Second)
	if took := time.Since(start); !r.Idle || took < 250*time.Millisecond {
		t.Fatalf("%+v after %s: want the child's connection and its own wait", r, took)
	}
}

func TestSeveralThreadsAreAskedTwice(t *testing.T) {
	m := listenT(t)
	a := connect(t, m, "100", idleAfter(0))
	b := connect(t, m, "100/1", idleAfter(0))
	waitConnected(t, m, 2)
	if r := m.Wait(time.Second); !r.Idle {
		t.Fatalf("%+v", r)
	}
	if a.asked("wait") != 2 || b.asked("wait") != 2 {
		t.Errorf("asked %d and %d times", a.asked("wait"), b.asked("wait"))
	}
}

func TestThreadThatLeaves(t *testing.T) {
	m := listenT(t)
	th := connect(t, m, "100", func(op string, id int64, reply func(any)) {})
	waitConnected(t, m, 1)
	time.AfterFunc(100*time.Millisecond, func() { th.c.Close() })
	start := time.Now()
	if r := m.Wait(5 * time.Second); !r.Idle || time.Since(start) > 2*time.Second {
		t.Fatalf("%+v after %s", r, time.Since(start))
	}
}

func TestStaleReplies(t *testing.T) {
	m := listenT(t)
	var mu sync.Mutex
	var ids []int64
	connect(t, m, "100", func(op string, id int64, reply func(any)) {
		mu.Lock()
		defer mu.Unlock()
		if op == "status" {
			reply(map[string]any{"id": id, "pending": []string{"work"}})
			return
		}
		ids = append(ids, id)
		if len(ids) == 2 {
			reply(map[string]any{"id": ids[0], "idle": true})
			reply(map[string]any{"id": ids[1], "idle": true})
		}
	})
	waitConnected(t, m, 1)
	if r := m.Wait(50 * time.Millisecond); r.Idle {
		t.Fatalf("%+v", r)
	}
	if r := m.Wait(time.Second); !r.Idle {
		t.Fatalf("%+v", r)
	}
}

func TestWaitDeadlineBoundsDiagnostics(t *testing.T) {
	m := listenT(t)
	connect(t, m, "100", func(string, int64, func(any)) {})
	waitConnected(t, m, 1)
	start := time.Now()
	r := m.WaitDeadline(start.Add(25 * time.Millisecond))
	took := time.Since(start)
	if r.Idle || len(r.Pending) == 0 {
		t.Fatalf("expected non-idle pending result, got %+v", r)
	}
	if took > 150*time.Millisecond {
		t.Fatalf("WaitDeadline overran 25ms deadline to %s", took)
	}
}

func TestTimeoutStatusWithEmptyPendingIsNotIdle(t *testing.T) {
	m := listenT(t)
	connect(t, m, "100", func(op string, id int64, reply func(any)) {
		if op == "status" {
			reply(map[string]any{"id": id, "idle": true, "pending": []string{}})
		}
	})
	waitConnected(t, m, 1)
	r := m.WaitDeadline(time.Now().Add(30 * time.Millisecond))
	if r.Idle || len(r.Pending) == 0 {
		t.Fatalf("expected Idle=false when wait timed out despite empty status, got %+v", r)
	}
}

func TestWaitDeadlineAcceptsInBudgetReply(t *testing.T) {
	m := listenT(t)
	connect(t, m, "100", func(op string, id int64, reply func(any)) {
		switch op {
		case "wait":
			time.AfterFunc(170*time.Millisecond, func() {
				reply(map[string]any{"id": id, "idle": true})
			})
		case "status":
			reply(map[string]any{"id": id, "idle": false, "pending": []string{"working"}})
		}
	})
	waitConnected(t, m, 1)
	r := m.WaitDeadline(time.Now().Add(200 * time.Millisecond))
	if !r.Idle {
		t.Fatalf("expected in-budget reply at 170ms on 200ms deadline to succeed, got %+v", r)
	}
}

type blockSecondWriteConn struct {
	net.Conn
	mu       sync.Mutex
	writes   int
	deadline time.Time
}

func (b *blockSecondWriteConn) SetWriteDeadline(t time.Time) error {
	b.mu.Lock()
	b.deadline = t
	b.mu.Unlock()
	return b.Conn.SetWriteDeadline(t)
}

func (b *blockSecondWriteConn) Write(p []byte) (int, error) {
	b.mu.Lock()
	b.writes++
	n := b.writes
	dl := b.deadline
	b.mu.Unlock()
	if n >= 2 {
		if !dl.IsZero() {
			time.Sleep(max(time.Until(dl), 0))
		}
		return 0, os.ErrDeadlineExceeded
	}
	return b.Conn.Write(p)
}

func TestWaitDeadlineBlockedWriteDoesNotOverrun(t *testing.T) {
	m := listenT(t)
	srv, cli := net.Pipe()
	t.Cleanup(func() {
		srv.Close()
		cli.Close()
	})
	m.addConn(&blockSecondWriteConn{Conn: srv})
	go func() {
		_, _ = cli.Write([]byte(`{"hello":"100"}` + "\n"))
		buf := make([]byte, 256)
		for {
			if _, err := cli.Read(buf); err != nil {
				return
			}
		}
	}()
	waitConnected(t, m, 1)

	start := time.Now()
	r := m.WaitDeadline(start.Add(25 * time.Millisecond))
	took := time.Since(start)
	if r.Idle || len(r.Pending) == 0 {
		t.Fatalf("expected non-idle result on blocked write, got %+v", r)
	}
	if took > 85*time.Millisecond {
		t.Fatalf("WaitDeadline overran 25ms deadline on blocked status write: %s", took)
	}
}

type netTimeoutErr struct{}

func (netTimeoutErr) Error() string   { return "i/o timeout" }
func (netTimeoutErr) Timeout() bool   { return true }
func (netTimeoutErr) Temporary() bool { return true }

type winioTimeoutConn struct {
	net.Conn
}

func (w *winioTimeoutConn) Write([]byte) (int, error) {
	return 0, netTimeoutErr{}
}

func TestWaitDeadlineWinioTimeoutKeepsConnOpen(t *testing.T) {
	m := listenT(t)
	srv, cli := net.Pipe()
	t.Cleanup(func() {
		srv.Close()
		cli.Close()
	})
	m.addConn(&winioTimeoutConn{Conn: srv})
	go func() {
		_, _ = cli.Write([]byte(`{"hello":"100"}` + "\n"))
		buf := make([]byte, 256)
		for {
			if _, err := cli.Read(buf); err != nil {
				return
			}
		}
	}()
	waitConnected(t, m, 1)

	r := m.WaitDeadline(time.Now().Add(300 * time.Millisecond))
	if r.Idle || len(r.Pending) == 0 {
		t.Fatalf("expected Idle=false on net.Error timeout, got %+v", r)
	}
	if got := m.Connected(); got != 1 {
		t.Fatalf("connection must remain open after write timeout, connected=%d", got)
	}
}

func TestWaitDeadlineConcurrentBlockedWriteDoesNotOverrun(t *testing.T) {
	m := listenT(t)
	srv, cli := net.Pipe()
	t.Cleanup(func() {
		srv.Close()
		cli.Close()
	})
	m.addConn(srv)
	if _, err := cli.Write([]byte(`{"hello":"100"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitConnected(t, m, 1)

	longDone := make(chan Result, 1)
	go func() {
		longDone <- m.WaitDeadline(time.Now().Add(200 * time.Millisecond))
	}()
	time.Sleep(5 * time.Millisecond)

	start := time.Now()
	shortRes := m.WaitDeadline(start.Add(25 * time.Millisecond))
	took := time.Since(start)
	if shortRes.Idle || len(shortRes.Pending) == 0 {
		t.Fatalf("expected non-idle result on concurrent blocked write, got %+v", shortRes)
	}
	if took > 65*time.Millisecond {
		t.Fatalf("concurrent 25ms WaitDeadline blocked behind longer wait: %s", took)
	}
	<-longDone
}

func TestQuestionsAreTheJSONTheyWere(t *testing.T) {
	m := listenT(t)
	c, err := dial(m.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("{\"hello\":\"100\"}\n")); err != nil {
		t.Fatal(err)
	}
	waitConnected(t, m, 1)
	lines := make(chan string, 4)
	go func() {
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	if r := m.Wait(50 * time.Millisecond); r.Idle {
		t.Fatalf("%+v", r)
	}
	for _, op := range []string{"wait", "status"} {
		select {
		case got := <-lines:
			var q struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal([]byte(got), &q); err != nil || q.ID == 0 {
				t.Fatalf("%q: %v", got, err)
			}
			want, _ := json.Marshal(map[string]any{"op": op, "id": q.ID})
			if got != string(want) {
				t.Fatalf("asked %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s question", op)
		}
	}
}

func TestOneThreadThatGoesWhileAskedIsIdle(t *testing.T) {
	m := listenT(t)
	var th *thread
	th = connect(t, m, "100", func(op string, id int64, reply func(any)) {
		if op == "wait" {
			th.c.Close()
		}
	})
	waitConnected(t, m, 1)
	start := time.Now()
	if r := m.Wait(5 * time.Second); !r.Idle || time.Since(start) > 2*time.Second {
		t.Fatalf("%+v after %s", r, time.Since(start))
	}
}

func TestOneThreadThatHasNotSaidHelloIsWaitedFor(t *testing.T) {
	m := listenT(t)
	c, err := dial(m.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if conns, _, _ := m.snapshot(); len(conns) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never connected")
		}
	}
	start := time.Now()
	r := m.Wait(100 * time.Millisecond)
	if took := time.Since(start); r.Idle || took < 100*time.Millisecond || took > 2*time.Second {
		t.Fatalf("%+v after %s", r, took)
	}
	if strings.Join(r.Pending, "; ") != "a process that was starting and hadn't said what it is doing" {
		t.Fatalf("%+v", r)
	}
}

func TestFlushWaitsForEveryThreadThatSaidHello(t *testing.T) {
	m := listenT(t)
	answer := func(delay time.Duration) func(string, int64, func(any)) {
		return func(op string, id int64, reply func(any)) {
			time.AfterFunc(delay, func() { reply(map[string]any{"id": id, "idle": true}) })
		}
	}
	a := connect(t, m, "100", answer(50*time.Millisecond))
	b := connect(t, m, "100/1", answer(120*time.Millisecond))
	waitConnected(t, m, 2)
	silent, err := dial(m.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if conns, _, _ := m.snapshot(); len(conns) == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never connected")
		}
	}
	start := time.Now()
	m.Flush(2 * time.Second)
	if took := time.Since(start); took < 120*time.Millisecond || took > time.Second {
		t.Fatalf("flush took %s", took)
	}
	if a.asked("flush") != 1 || b.asked("flush") != 1 || a.asked("wait") != 0 {
		t.Fatalf("asked a %d and b %d times, a waited %d", a.asked("flush"), b.asked("flush"), a.asked("wait"))
	}
}

func TestFlushGivesUpAtItsLimit(t *testing.T) {
	m := listenT(t)
	connect(t, m, "100", func(string, int64, func(any)) {})
	waitConnected(t, m, 1)
	start := time.Now()
	m.Flush(100 * time.Millisecond)
	if took := time.Since(start); took < 100*time.Millisecond || took > time.Second {
		t.Fatalf("flush took %s", took)
	}
}

func TestFlushWithNothingConnected(t *testing.T) {
	m := listenT(t)
	start := time.Now()
	m.Flush(time.Second)
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Fatalf("flush took %s", took)
	}
}
