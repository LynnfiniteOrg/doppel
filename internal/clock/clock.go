package clock

import (
	"encoding/binary"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	BaseVar = envvars.ClockBase
	StepVar = envvars.ClockStepMS
	FileVar = envvars.ClockFile
)

const FileName = "clock"

const Layout = "2006-01-02T15:04:05.000Z07:00"

type Clock struct {
	base time.Time
	step time.Duration
	held bool
	tick atomic.Int64
	mu   sync.Mutex
	file *file
	path string
}

func Fixed(t time.Time) *Clock { return &Clock{base: t} }

func Held(t time.Time) *Clock { return &Clock{base: t.Truncate(time.Millisecond), held: true} }

func Stepped(base time.Time, step time.Duration, path string) (*Clock, error) {
	if step <= 0 {
		return nil, fmt.Errorf("clock step %s must be positive", step)
	}
	base = base.Truncate(time.Millisecond)
	f, err := createFile(path, base.UnixNano())
	if err != nil {
		return nil, fmt.Errorf("clock file: %w", err)
	}
	return &Clock{base: base, step: step, file: f, path: path}, nil
}

func (c *Clock) Steps() bool { return c.step > 0 }

func (c *Clock) Numbered() bool { return c.step > 0 || c.held }

func (c *Clock) Base() time.Time { return c.base }

func (c *Clock) Step() time.Duration { return c.step }

func (c *Clock) Requests() int64 { return c.tick.Load() }

func (c *Clock) Now() time.Time {
	if c.step == 0 {
		return c.base
	}
	return c.base.Add(time.Duration(c.tick.Load()) * c.step)
}

func (c *Clock) At(n int64) {
	if c.step == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if n <= c.tick.Load() {
		return
	}
	c.tick.Store(n)
	if c.file != nil {
		c.file.store(c.Now().UnixNano())
	}
}

func (c *Clock) Reach(number string) time.Time {
	if n, ok := Number(number); ok {
		c.At(n)
	}
	return c.Now()
}

func (c *Clock) Env() map[string]string {
	if c.held {
		return map[string]string{envvars.Clock: c.base.Format(Layout)}
	}
	if c.step == 0 {
		return nil
	}
	return map[string]string{
		envvars.Clock: c.Now().Format(Layout),
		BaseVar:       c.base.Format(Layout),
		StepVar:       strconv.FormatInt(c.step.Milliseconds(), 10),
		FileVar:       c.path,
	}
}

func (c *Clock) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil {
		return nil
	}
	err := c.file.close()
	c.file = nil
	return err
}

func (c *Clock) Transport(rt http.RoundTripper) http.RoundTripper {
	if c.step == 0 {
		return rt
	}
	if rt == nil {
		rt = http.DefaultTransport
	}
	return transport{c, rt}
}

type transport struct {
	c  *Clock
	rt http.RoundTripper
}

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if n, ok := Number(r.Header.Get(record.RequestHeader)); ok {
		t.c.At(n)
	}
	return t.rt.RoundTrip(r)
}

func Number(v string) (int64, bool) {
	if i := strings.IndexByte(v, '.'); i >= 0 {
		v = v[:i]
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil && n >= 0
}

func ReadFile(path string) (time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	return readFrom(f)
}

func readFrom(f *os.File) (time.Time, error) {
	var a, b [8]byte
	for {
		if _, err := f.ReadAt(a[:], 0); err != nil {
			return time.Time{}, err
		}
		if _, err := f.ReadAt(b[:], 0); err != nil {
			return time.Time{}, err
		}
		if a == b {
			return time.Unix(0, int64(binary.LittleEndian.Uint64(a[:]))), nil
		}
	}
}

func Reader(path string, start time.Time) (now func() time.Time, done func()) {
	var mu sync.Mutex
	last := start
	f, err := os.Open(path)
	now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		if f == nil {
			return last
		}
		if t, rerr := readFrom(f); rerr == nil && t.After(last) {
			last = t
		}
		return last
	}
	done = func() {
		mu.Lock()
		defer mu.Unlock()
		if f != nil {
			f.Close()
			f = nil
		}
	}
	if err != nil {
		f = nil
	}
	return now, done
}
