package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/appidle"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func idleThread(tb testing.TB, mon *appidle.Monitor) {
	tb.Helper()
	dir, err := mon.AnnounceDir()
	if err != nil {
		tb.Fatal(err)
	}
	key := strconv.Itoa(os.Getpid())
	if err := os.WriteFile(filepath.Join(dir, "thread-"+key), nil, 0o644); err != nil {
		tb.Fatal(err)
	}
	c, err := appidle.Dial(mon.Addr())
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { c.Close() })
	fmt.Fprintf(c, "{\"hello\":%q}\n", key)
	go func() {
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			var msg struct {
				Op string `json:"op"`
				ID int64  `json:"id"`
			}
			if json.Unmarshal(sc.Bytes(), &msg) == nil && msg.Op == "wait" {
				fmt.Fprintf(c, "{\"id\":%d,\"idle\":true,\"children\":[]}\n", msg.ID)
			}
		}
	}()
	for deadline := time.Now().Add(5 * time.Second); mon.Connected() != 1; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			tb.Fatal("the thread never connected")
		}
	}
}

func BenchmarkScenarioRequest(b *testing.B) {
	dir, err := os.MkdirTemp("", "dp")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "app.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		b.Skip("no Unix sockets here: ", err)
	}
	app := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"n":1,"echo":7}`)
	})}
	go app.Serve(ln)
	b.Cleanup(func() { app.Close() })
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}
	b.Cleanup(transport.CloseIdleConnections)

	rec, err := record.CreateRun(filepath.Join(b.TempDir(), "calls.jsonl"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { rec.Close() })
	mon, err := appidle.Listen()
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { mon.Close() })
	idleThread(b, mon)
	act := record.NewActivity()
	p := New("/_doppel/0123456789abcdef", "http://127.0.0.1:1", transport, rec, act, record.NewGate())
	p.NumberRequests(record.NewRequests())
	p.SetIdle(mon, 2*time.Second, true)
	act.SetSettle(p.SettleDirect)
	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	srv := &http.Server{Handler: p}
	go srv.Serve(front)
	b.Cleanup(func() { srv.Close() })
	rec.Normalize(front.Addr().String()+"/_doppel/0123456789abcdef", "doppel-app")
	rec.Normalize(front.Addr().String(), "doppel-app")

	client := &http.Client{Transport: &http.Transport{}}
	b.Cleanup(client.CloseIdleConnections)
	url := "http://" + front.Addr().String() + "/_doppel/0123456789abcdef/hit"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := client.Post(url, "application/json", strings.NewReader(`{"i":1}`))
		if err != nil {
			b.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != `{"n":1,"echo":7}` {
			b.Fatalf("%d %s", resp.StatusCode, body)
		}
	}
}
