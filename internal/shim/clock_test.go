package shim

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clock"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const clockServer = `
const http = require("node:http");
const cp = require("node:child_process");
const { Worker } = require("node:worker_threads");
const boot = Date.now();
const srv = http.createServer((req, res) => {
  const now = Date.now();
  const child = Number(cp.execFileSync(process.execPath, ["-e", "process.stdout.write(String(Date.now()))"], { encoding: "utf8" }));
  const w = new Worker("require('node:worker_threads').parentPort.postMessage(Date.now())", { eval: true });
  w.once("message", (worker) => {
    w.terminate();
    res.end(JSON.stringify({ boot, now, child, worker, date: new Date().getTime() }));
  });
});
srv.listen(0, "127.0.0.1", () => console.log(srv.address().port));
`

type clockSeen struct {
	Boot, Now, Child, Worker, Date int64
}

func startClockServer(t *testing.T, env []string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "server.cjs"), []byte(clockServer), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "server.cjs")
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	port, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	go io.Copy(io.Discard, out)
	return "http://127.0.0.1:" + strings.TrimSpace(port)
}

func ask(t *testing.T, client *http.Client, url, number string) clockSeen {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if number != "" {
		req.Header.Set(record.RequestHeader, number)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var s clockSeen
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNodeShimSteppedClock(t *testing.T) {
	base := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	clk, err := clock.Stepped(base, time.Second, filepath.Join(t.TempDir(), clock.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer clk.Close()
	env := nodeEnv(t, "DOPPEL_SEED=s/run/1/app")
	for k, v := range clk.Env() {
		env = append(env, k+"="+v)
	}
	url := startClockServer(t, env)
	client := &http.Client{Transport: clk.Transport(nil)}
	at := func(n int64) int64 { return base.Add(time.Duration(n) * time.Second).UnixMilli() }
	check := func(what string, got clockSeen, now, child int64) {
		t.Helper()
		if got.Boot != at(0) || got.Now != at(now) || got.Worker != at(now) || got.Date != at(now) || got.Child != at(child) {
			t.Errorf("%s: %+v, want boot %d, app and worker %d, child %d", what, got, at(0), at(now), at(child))
		}
	}
	clk.At(1)
	check("unnumbered, file at 1", ask(t, client, url, ""), 1, 1)
	check("request 2", ask(t, client, url, "2"), 2, 2)
	check("delivery 2.w1", ask(t, client, url, "2.w1"), 2, 2)
	clk.At(4)
	check("unnumbered, file at 4", ask(t, client, url, ""), 2, 4)
	check("request 5", ask(t, client, url, "5"), 5, 5)
	check("request 3 after 5", ask(t, client, url, "3"), 5, 5)
}

func TestNodeShimFixedClockIgnoresRequestNumbers(t *testing.T) {
	env := nodeEnv(t, "DOPPEL_SEED=s/run/1/app", "DOPPEL_CLOCK=2026-01-05T09:00:00Z")
	url := startClockServer(t, env)
	want := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC).UnixMilli()
	for _, n := range []string{"", "1", "7", "7.w2"} {
		got := ask(t, http.DefaultClient, url, n)
		if got.Boot != want || got.Now != want || got.Child != want || got.Worker != want || got.Date != want {
			t.Errorf("request %q: %+v, want %d everywhere", n, got, want)
		}
	}
}
