package appidle

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Monitor struct {
	ln      net.Listener
	addr    string
	cleanup func()

	mu      sync.Mutex
	conns   map[*conn]struct{}
	gen     int
	changed chan struct{}
	next    int64
	closed  bool
	wg      sync.WaitGroup
	dir     string
	watch   *dirWatch

	scan       sync.Mutex
	settled    bool
	settledGen int
	listings   atomic.Int64
}

type conn struct {
	c     net.Conn
	wsem  chan struct{}
	key   string
	hello chan struct{}
	gone  chan struct{}

	mu      sync.Mutex
	replies map[int64]chan reply
}

type reply struct {
	ID       int64    `json:"id"`
	Idle     bool     `json:"idle"`
	Pending  []string `json:"pending"`
	Children []child  `json:"children"`
	Hello    *string  `json:"hello"`
}

type child struct {
	Key  string `json:"key"`
	What string `json:"what"`
}

type Result struct {
	Idle    bool
	Pending []string
}

func Listen() (*Monitor, error) {
	ln, addr, cleanup, err := listen()
	if err != nil {
		return nil, fmt.Errorf("open the app's control socket: %w", err)
	}
	m := &Monitor{ln: ln, addr: addr, cleanup: cleanup, conns: map[*conn]struct{}{}, changed: make(chan struct{})}
	m.wg.Add(1)
	go m.accept()
	return m, nil
}

func (m *Monitor) Addr() string { return m.addr }

func Dial(addr string) (net.Conn, error) { return dial(addr) }

func (m *Monitor) Close() error {
	m.mu.Lock()
	m.closed = true
	conns := make([]*conn, 0, len(m.conns))
	for c := range m.conns {
		conns = append(conns, c)
	}
	m.mu.Unlock()
	err := m.ln.Close()
	for _, c := range conns {
		c.c.Close()
	}
	m.wg.Wait()
	m.cleanup()
	m.mu.Lock()
	dir, watch := m.dir, m.watch
	m.mu.Unlock()
	if watch != nil {
		watch.close()
	}
	if dir != "" {
		os.RemoveAll(dir)
	}
	return err
}

func (m *Monitor) AnnounceDir() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dir == "" {
		dir, err := os.MkdirTemp("", "doppel-threads-")
		if err != nil {
			return "", err
		}
		m.dir = dir
		m.watch = watchDir(dir)
	}
	return m.dir, nil
}

func (m *Monitor) starting(live map[string]bool, gen int) []string {
	m.mu.Lock()
	dir, watch := m.dir, m.watch
	m.mu.Unlock()
	if dir == "" {
		return nil
	}
	if watch != nil {
		m.scan.Lock()
		defer m.scan.Unlock()
		if !watch.changed() && m.settled && m.settledGen == gen {
			return nil
		}
	}
	out := m.list(dir, live)
	if watch != nil {
		m.settled, m.settledGen = len(out) == 0, gen
	}
	return out
}

func (m *Monitor) list(dir string, live map[string]bool) []string {
	m.listings.Add(1)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), "thread-")
		if !ok {
			continue
		}
		key := strings.Replace(name, "-", "/", 1)
		if live[key] {
			continue
		}
		pid, _, _ := strings.Cut(name, "-")
		if n, err := strconv.Atoi(pid); err != nil || !alive(n) {
			os.Remove(filepath.Join(dir, e.Name()))
			continue
		}
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func (m *Monitor) accept() {
	defer m.wg.Done()
	for {
		nc, err := m.ln.Accept()
		if err != nil {
			return
		}
		m.addConn(nc)
	}
}

func (m *Monitor) addConn(nc net.Conn) {
	wsem := make(chan struct{}, 1)
	wsem <- struct{}{}
	c := &conn{c: nc, wsem: wsem, hello: make(chan struct{}), gone: make(chan struct{}), replies: map[int64]chan reply{}}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		nc.Close()
		return
	}
	m.conns[c] = struct{}{}
	m.changeLocked()
	m.mu.Unlock()
	m.wg.Add(1)
	go m.read(c)
}

func (m *Monitor) changeLocked() {
	m.gen++
	close(m.changed)
	m.changed = make(chan struct{})
}

func (m *Monitor) read(c *conn) {
	defer m.wg.Done()
	defer func() {
		c.c.Close()
		close(c.gone)
		m.mu.Lock()
		delete(m.conns, c)
		m.changeLocked()
		m.mu.Unlock()
	}()
	sc := bufio.NewScanner(c.c)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	greeted := false
	for sc.Scan() {
		var r reply
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if r.Hello != nil {
			if greeted {
				continue
			}
			greeted = true
			c.key = *r.Hello
			m.mu.Lock()
			close(c.hello)
			m.changeLocked()
			m.mu.Unlock()
			continue
		}
		c.mu.Lock()
		ch := c.replies[r.ID]
		delete(c.replies, r.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- r
		}
	}
}

func isWriteTimeout(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (c *conn) send(op string, id int64, deadline time.Time) error {
	frame := make([]byte, 0, 48)
	frame = append(frame, `{"id":`...)
	frame = strconv.AppendInt(frame, id, 10)
	frame = append(frame, `,"op":`...)
	frame = strconv.AppendQuote(frame, op)
	frame = append(frame, '}', '\n')
	if deadline.IsZero() {
		select {
		case <-c.wsem:
		case <-c.gone:
			return net.ErrClosed
		}
	} else {
		rem := time.Until(deadline)
		if rem <= 0 {
			return context.DeadlineExceeded
		}
		t := time.NewTimer(rem)
		select {
		case <-c.wsem:
			t.Stop()
		case <-c.gone:
			t.Stop()
			return net.ErrClosed
		case <-t.C:
			return context.DeadlineExceeded
		}
	}
	defer func() { c.wsem <- struct{}{} }()
	now := time.Now()
	if !deadline.IsZero() && !now.Before(deadline) {
		return context.DeadlineExceeded
	}
	writeDeadline := now.Add(100 * time.Millisecond)
	if !deadline.IsZero() && deadline.Before(writeDeadline) {
		writeDeadline = deadline
	}
	_ = c.c.SetWriteDeadline(writeDeadline)
	n, err := c.c.Write(frame)
	if err != nil && n > 0 && n < len(frame) {
		_ = c.c.Close()
	}
	return err
}

func (m *Monitor) ask(c *conn, op string, deadline time.Time) (chan reply, func()) {
	if !deadline.IsZero() && time.Until(deadline) <= 0 {
		return nil, func() {}
	}
	select {
	case <-c.hello:
	case <-c.gone:
		return nil, func() {}
	default:
		rem := time.Until(deadline)
		if rem <= 0 {
			return nil, func() {}
		}
		t := time.NewTimer(rem)
		select {
		case <-c.hello:
			t.Stop()
		case <-c.gone:
			t.Stop()
			return nil, func() {}
		case <-t.C:
			return nil, func() {}
		}
	}
	m.mu.Lock()
	m.next++
	id := m.next
	m.mu.Unlock()
	ch := make(chan reply, 1)
	c.mu.Lock()
	c.replies[id] = ch
	c.mu.Unlock()
	if err := c.send(op, id, deadline); err != nil {
		c.mu.Lock()
		delete(c.replies, id)
		c.mu.Unlock()
		if !isWriteTimeout(err) && (deadline.IsZero() || time.Until(deadline) > 0) {
			wait := 50 * time.Millisecond
			if !deadline.IsZero() {
				wait = min(wait, time.Until(deadline))
			}
			t := time.NewTimer(max(wait, 0))
			select {
			case <-c.gone:
				t.Stop()
			case <-t.C:
				_ = c.c.Close()
				if deadline.IsZero() {
					<-c.gone
				} else if rem := time.Until(deadline); rem > 0 {
					t2 := time.NewTimer(rem)
					select {
					case <-c.gone:
						t2.Stop()
					case <-t2.C:
					}
				}
			}
		}
		return nil, func() {}
	}
	return ch, func() {
		c.mu.Lock()
		delete(c.replies, id)
		c.mu.Unlock()
	}
}

func (m *Monitor) snapshot() ([]*conn, int, chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	conns := make([]*conn, 0, len(m.conns))
	for c := range m.conns {
		conns = append(conns, c)
	}
	return conns, m.gen, m.changed
}

func (m *Monitor) Connected() int { return len(m.connected()) }

func (m *Monitor) connected() map[string]bool {
	live, _ := m.view()
	return live
}

func (m *Monitor) view() (map[string]bool, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connectedLocked(), m.gen
}

func (m *Monitor) connectedLocked() map[string]bool {
	out := make(map[string]bool, len(m.conns))
	for c := range m.conns {
		select {
		case <-c.hello:
			out[c.key] = true
		default:
		}
	}
	return out
}

func (m *Monitor) Wait(limit time.Duration) Result {
	return m.waitUntil(time.Now().Add(limit), func(conns []*conn) Result {
		return m.collectNotIdle(conns, time.Now().Add(min(statusWait, max(limit, time.Millisecond))), nil)
	})
}

func (m *Monitor) WaitDeadline(deadline time.Time) Result {
	rem := time.Until(deadline)
	if rem <= 0 {
		return Result{Pending: []string{"timed out waiting for app to become idle"}}
	}
	probeDelay := rem - min(statusWait, rem/4)
	done := make(chan struct{})
	defer close(done)
	var probeStarted atomic.Bool
	probeDone := make(chan Result, 1)
	go func() {
		timer := time.NewTimer(probeDelay)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-timer.C:
		}
		probeStarted.Store(true)
		conns, _, _ := m.snapshot()
		probeDone <- m.collectNotIdle(conns, deadline, done)
	}()
	return m.waitUntil(deadline, func(conns []*conn) Result {
		if probeStarted.Load() {
			var r Result
			var ok bool
			if rem := time.Until(deadline); rem <= 0 {
				select {
				case r = <-probeDone:
					ok = true
				default:
				}
			} else {
				t := time.NewTimer(rem)
				select {
				case r = <-probeDone:
					t.Stop()
					ok = true
				case <-t.C:
				}
			}
			if ok && !r.Idle && len(r.Pending) > 0 {
				return r
			}
		}
		return m.collectNotIdle(conns, deadline, nil)
	})
}

func (m *Monitor) waitUntil(deadline time.Time, onTimeout func([]*conn) Result) Result {
	confirmed := false
	for {
		conns, gen, changed := m.snapshot()
		if len(conns) == 0 && len(m.starting(m.view())) == 0 {
			return Result{Idle: true}
		}
		var replies []reply
		if len(conns) > 0 {
			var ok bool
			if replies, ok = m.round(conns, "wait", deadline); !ok {
				return onTimeout(conns)
			}
		}
		live, liveGen := m.view()
		waiting := len(m.starting(live, liveGen)) > 0
		for _, r := range replies {
			for _, ch := range r.Children {
				if !live[ch.Key] {
					waiting = true
				}
			}
		}
		m.mu.Lock()
		moved := m.gen != gen
		m.mu.Unlock()
		if waiting || moved {
			confirmed = false
			if rem := time.Until(deadline); rem > 0 {
				waitTick := time.NewTimer(min(2*time.Millisecond, rem))
				select {
				case <-changed:
					waitTick.Stop()
				case <-waitTick.C:
				}
			}
			if !time.Now().Before(deadline) {
				return onTimeout(conns)
			}
			continue
		}
		if len(conns) > 1 && !confirmed {
			confirmed = true
			continue
		}
		return Result{Idle: true}
	}
}

func (m *Monitor) Flush(limit time.Duration) {
	conns, _, _ := m.snapshot()
	greeted := conns[:0]
	for _, c := range conns {
		select {
		case <-c.hello:
			greeted = append(greeted, c)
		default:
		}
	}
	if len(greeted) > 0 {
		m.round(greeted, "flush", time.Now().Add(limit))
	}
}

func (m *Monitor) round(conns []*conn, op string, deadline time.Time) ([]reply, bool) {
	type result struct {
		r  reply
		ok bool
	}
	timeout := time.NewTimer(max(time.Until(deadline), 0))
	defer timeout.Stop()
	if len(conns) == 1 {
		c := conns[0]
		ch, cleanup := m.ask(c, op, deadline)
		if ch == nil {
			select {
			case <-c.gone:
				return []reply{{}}, true
			default:
				return nil, false
			}
		}
		defer cleanup()
		select {
		case r := <-ch:
			return []reply{r}, true
		case <-c.gone:
			return []reply{{}}, true
		case <-timeout.C:
			return nil, false
		}
	}
	results := make(chan result, len(conns))
	stop := make(chan struct{})
	defer close(stop)
	for _, c := range conns {
		go func() {
			ch, cleanup := m.ask(c, op, deadline)
			if ch == nil {
				select {
				case <-c.gone:
					results <- result{ok: true}
				default:
					results <- result{}
				}
				return
			}
			defer cleanup()
			select {
			case r := <-ch:
				results <- result{r: r, ok: true}
			case <-c.gone:
				results <- result{ok: true}
			case <-stop:
				results <- result{}
			}
		}()
	}
	var out []reply
	for range conns {
		select {
		case res := <-results:
			if !res.ok {
				return nil, false
			}
			out = append(out, res.r)
		case <-timeout.C:
			return nil, false
		}
	}
	return out, true
}

const statusWait = 250 * time.Millisecond

func (m *Monitor) collectNotIdle(conns []*conn, diagDeadline time.Time, stop <-chan struct{}) Result {
	var mu sync.Mutex
	var wg sync.WaitGroup
	counts := map[string]int{}
	var order []string
	add := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		if counts[s] == 0 {
			order = append(order, s)
		}
		counts[s]++
	}
	live := m.connected()
	listed := map[string]bool{}
	many := len(conns) > 1
	for _, c := range conns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rem := time.Until(diagDeadline)
			if rem <= 0 {
				select {
				case <-c.gone:
				case <-c.hello:
					add("process " + c.key + " didn't answer: its event loop is busy (running JavaScript without a pause)")
				default:
					add("a process that was starting and hadn't said what it is doing")
				}
				return
			}
			ch, cleanup := m.ask(c, "status", diagDeadline)
			if ch == nil {
				select {
				case <-c.gone:
				case <-c.hello:
					add("process " + c.key + " didn't answer: its event loop is busy (running JavaScript without a pause)")
				default:
					add("a process that was starting and hadn't said what it is doing")
				}
				return
			}
			defer cleanup()
			timer := time.NewTimer(max(time.Until(diagDeadline), 0))
			defer timer.Stop()
			select {
			case <-stop:
				return
			case r := <-ch:
				prefix := ""
				if many {
					prefix = "process " + c.key + ": "
				}
				for _, p := range r.Pending {
					add(prefix + p)
				}
				for _, ch := range r.Children {
					if !live[ch.Key] {
						add(ch.What + ", still running")
						mu.Lock()
						listed[ch.Key] = true
						mu.Unlock()
					}
				}
			case <-c.gone:
			case <-timer.C:
				add("process " + c.key + " didn't answer: its event loop is busy (running JavaScript without a pause)")
			}
		}()
	}
	wg.Wait()
	for _, key := range m.starting(m.view()) {
		if !listed[key] {
			add("process " + key + " has started and not yet connected to doppel")
		}
	}
	out := make([]string, 0, len(order))
	for _, s := range order {
		if n := counts[s]; n > 1 {
			s = fmt.Sprintf("%s ×%d", s, n)
		}
		out = append(out, s)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return Result{Pending: []string{"timed out waiting for app to become idle"}}
	}
	return Result{Pending: out}
}
