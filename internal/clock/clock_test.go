package clock

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var base = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

func TestFixedNeverMoves(t *testing.T) {
	loc := time.FixedZone("x", 3600)
	c := Fixed(base.In(loc))
	c.At(5)
	if !c.Now().Equal(base) || c.Now().Location() != loc || c.Steps() || c.Env() != nil {
		t.Fatalf("fixed clock moved or changed: %v %v", c.Now(), c.Env())
	}
	if rt := c.Transport(http.DefaultTransport); rt != http.DefaultTransport {
		t.Fatal("a fixed clock must not wrap the transport")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSteppedMovesWithRequestsAndTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	c, err := Stepped(base.Add(1500*time.Microsecond), time.Second, path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := base.Add(time.Millisecond)
	if !c.Now().Equal(start) || !c.Base().Equal(start) {
		t.Fatalf("start %v", c.Now())
	}
	if got, err := ReadFile(path); err != nil || !got.Equal(start) {
		t.Fatalf("file %v %v", got, err)
	}
	c.At(3)
	c.At(2)
	want := start.Add(3 * time.Second)
	if !c.Now().Equal(want) || c.Requests() != 3 {
		t.Fatalf("at 3: %v", c.Now())
	}
	if got, _ := ReadFile(path); !got.Equal(want) {
		t.Fatalf("file at 3: %v", got)
	}
	env := c.Env()
	if env["DOPPEL_CLOCK"] != "2026-01-05T09:00:03.001Z" || env[BaseVar] != "2026-01-05T09:00:00.001Z" ||
		env[StepVar] != "1000" || env[FileVar] != path {
		t.Fatalf("env %v", env)
	}
	read, done := Reader(path, start)
	defer done()
	c.At(4)
	if got := read(); !got.Equal(start.Add(4 * time.Second)) {
		t.Fatalf("reader %v", got)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c.At(9)
	if got, _ := ReadFile(path); !got.Equal(start.Add(4 * time.Second)) {
		t.Fatalf("file after close %v", got)
	}
}

func TestNumber(t *testing.T) {
	for v, want := range map[string]int64{"1": 1, "12": 12, "3.w2": 3, "0.w1": 0, "7.p4": 7} {
		if n, ok := Number(v); !ok || n != want {
			t.Errorf("Number(%q) = %d %v", v, n, ok)
		}
	}
	for _, v := range []string{"", "x", "-1", ".w1"} {
		if _, ok := Number(v); ok {
			t.Errorf("Number(%q) accepted", v)
		}
	}
}

func TestTransportMovesTheClockBeforeTheApp(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	c, err := Stepped(base, 500*time.Millisecond, path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var seen []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, _ := ReadFile(path)
		seen = append(seen, r.Header.Get(record.RequestHeader)+" "+c.Now().Format(Layout)+" "+f.UTC().Format(Layout))
	}))
	defer app.Close()
	client := &http.Client{Transport: c.Transport(nil)}
	for _, h := range []string{"1", "1.w1", "2", "", "4"} {
		req, _ := http.NewRequest("GET", app.URL, nil)
		if h != "" {
			req.Header.Set(record.RequestHeader, h)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	want := []string{
		"1 2026-01-05T09:00:00.500Z 2026-01-05T09:00:00.500Z",
		"1.w1 2026-01-05T09:00:00.500Z 2026-01-05T09:00:00.500Z",
		"2 2026-01-05T09:00:01.000Z 2026-01-05T09:00:01.000Z",
		" 2026-01-05T09:00:01.000Z 2026-01-05T09:00:01.000Z",
		"4 2026-01-05T09:00:02.000Z 2026-01-05T09:00:02.000Z",
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Errorf("request %d: %q, want %q", i, seen[i], want[i])
		}
	}
}
