package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/shim"
)

const nativeGoApp = `package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	// An empty file is an empty SQLite database.
	f, err := os.OpenFile(os.Getenv("DOPPEL_SQLITE_PATH"), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	f.Close()
	l, err := net.Listen("unix", os.Getenv("DOPPEL_APP_SOCKET"))
	if err != nil {
		panic(err)
	}
	println("APP_READY")
	http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		salt := make([]byte, 16)
		rand.Read(salt)
		json.NewEncoder(w).Encode(map[string]string{
			"id":      rand.Text(),
			"salt":    hex.EncodeToString(salt),
			"created": time.Now().UTC().Format(time.RFC3339Nano),
		})
	}))
}
`

func TestNativeGoAppIsDeterministic(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the native and kernel shims cover macOS and Linux")
	}
	if err := shim.KernelAvailable(); runtime.GOOS == "linux" && err != nil {
		if os.Getenv("CI") == "" {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not installed")
	}
	src := t.TempDir()
	for name, data := range map[string]string{"main.go": nativeGoApp, "go.mod": "module app\n\ngo 1.24\n"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(t.TempDir(), "app")
	build := exec.Command(goBin, "build", "-o", bin, ".")
	build.Dir = src
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=mod")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	e := trafficEnv(t, []string{bin}, map[string]any{"log": "APP_READY"}, false, map[string]string{})
	e.run("a", "")
	e.run("b", "")
	if d := e.diff("a", "b"); !d.Equal {
		t.Fatalf("same code should give an empty diff without a control fork: %+v", d)
	}
}

const urandomUserID = `const { openSync, readSync, closeSync } = await import("node:fs");
  const fd = openSync("/dev/urandom", "r");
  const bytes = Buffer.alloc(16);
  readSync(fd, bytes, 0, bytes.length, null);
  closeSync(fd);
  const user = { id: bytes.toString("hex"), email, name, phone, created_at: now() };`

func TestURandomReadsAreDeterministic(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("the native shim covers macOS and Linux")
	}
	if err := shim.KernelAvailable(); runtime.GOOS == "linux" && err != nil {
		if os.Getenv("CI") == "" {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	e := &env{t: t, b: backends[0], app: appCopy(t, "src/server.ts", userID, urandomUserID), store: filepath.Join(t.TempDir(), "store")}
	same := appCopy(t, "src/server.ts", userID, urandomUserID)
	if c := e.check(0, "--code", same); c.Changed || !c.Diff.Equal || c.Control != nil {
		t.Fatalf("the same code should give an empty diff without a control fork: %+v", c)
	}
}

const nativeRubyApp = `require "socket"
require "json"
require "time"
require "date"
require "securerandom"

$stdout.sync = true
trap("TERM") { exit 0 }
trap("INT") { exit 0 }

File.open(ENV["DOPPEL_SQLITE_PATH"], "wb") {}
server = TCPServer.new("127.0.0.1", Integer(ENV.fetch("PORT")))
puts "APP_READY"

loop do
  client = server.accept
  begin
    req_line = client.gets
    next unless req_line
    while (line = client.gets)
      break if line == "\r\n" || line == "\n"
    end
    body = JSON.generate({
      id: SecureRandom.uuid,
      token: SecureRandom.hex(16),
      rand: rand(1_000_000),
      random_new: Random.new.rand(1_000_000),
      sample: [1, 2, 3, 4, 5, 6].sample(3),
      shuffle: [1, 2, 3, 4, 5, 6].shuffle,
      created: Time.now.utc.iso8601(6),
      today: Date.today.iso8601,
      rt_ns: Process.clock_gettime(Process::CLOCK_REALTIME, :nanosecond)
    })
    client.write("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: #{body.bytesize}\r\nConnection: close\r\n\r\n#{body}")
  ensure
    client.close unless client.closed?
  end
end
`

const nativeRubyScenario = `require "net/http"
require "uri"
require "json"

base = ENV["DOPPEL_APP_URL"]
fetch = lambda do |path|
  uri = URI.parse(base + path)
  res = Net::HTTP.get_response(uri)
  raise "unexpected status #{res.code}" unless res.code == "200"
  JSON.parse(res.body)
end

first = fetch.call("/first")
second = fetch.call("/second")
puts JSON.generate({ first: first, second: second })
`

func writeRubyProject(t *testing.T, rubyBin, appSrc string) string {
	t.Helper()
	dir := t.TempDir()
	cfg := map[string]any{
		"name":       "ruby-native",
		"state":      map[string]any{"type": "sqlite"},
		"clock":      "2026-01-05T09:00:00Z",
		"clock_step": "1s",
		"seed":       "doppel",
		"app": map[string]any{
			"command": []string{rubyBin, "app.rb"},
			"env":     map[string]string{"PORT": "${DOPPEL_PORT}"},
			"ready":   map[string]any{"log": "APP_READY", "timeout": "15s"},
		},
		"scenarios": map[string]any{
			"default": map[string]any{"command": []string{rubyBin, "scenario.rb"}},
		},
	}
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"doppel.json": string(cfgBytes),
		"app.rb":      appSrc,
		"scenario.rb": nativeRubyScenario,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestNativeRubyAppIsDeterministic(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("host Unix socket Ruby test runs on macOS and Linux")
	}
	rubyBin, err := exec.LookPath("ruby")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("ruby is not installed on CI")
		}
		t.Skip("ruby is not installed")
	}
	baseDir := writeRubyProject(t, rubyBin, nativeRubyApp)
	sameDir := writeRubyProject(t, rubyBin, nativeRubyApp)
	e := &env{
		t:     t,
		b:     backend{"sqlite", "doppel.json"},
		app:   baseDir,
		store: filepath.Join(t.TempDir(), "store"),
	}
	c := e.check(0, "--code", sameDir)
	if c.Changed || c.Control != nil || c.ControlMode != "off" || c.Diff == nil || !c.Diff.Equal {
		t.Fatalf("same Ruby code without --control should produce an empty diff: %+v", c)
	}
	if c.Base == nil || !c.Base.OK {
		t.Fatalf("expected base run to succeed: %+v", c.Base)
	}
	var out struct {
		First  map[string]any `json:"first"`
		Second map[string]any `json:"second"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(c.Base.Output)), &out); err != nil {
		t.Fatalf("parse ruby scenario output %q: %v", c.Base.Output, err)
	}
	if out.First["today"] != "2026-01-05" || out.First["created"] == out.Second["created"] {
		t.Fatalf("expected fixed date and advancing clock_step: first=%v second=%v", out.First, out.Second)
	}
	if out.First["id"] == out.Second["id"] || out.First["token"] == out.Second["token"] {
		t.Fatalf("expected distinct random values across requests: first=%v second=%v", out.First, out.Second)
	}

	changedApp := strings.Replace(nativeRubyApp, "token: SecureRandom.hex(16),", `token: "planted-change",`, 1)
	changedDir := writeRubyProject(t, rubyBin, changedApp)
	changed := e.check(1, "--code", changedDir)
	if !changed.Changed || changed.Diff == nil || changed.Diff.Equal {
		t.Fatalf("planted Ruby change should produce a diff: %+v", changed)
	}
}

func TestNativeRubyWaitForResponseBody(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("host Ruby sockets require Unix")
	}
	ruby, err := exec.LookPath("ruby")
	if err != nil || exec.Command(ruby, "-rwebrick", "-e", "exit").Run() != nil {
		t.Skip("WEBrick is not installed")
	}
	dir := writeRubyProject(t, ruby, `
require "webrick"
$stdout.sync = true
File.open(ENV.fetch("DOPPEL_SQLITE_PATH"), "wb") {}
server = WEBrick::HTTPServer.new(Port: Integer(ENV.fetch("PORT")), StartCallback: proc { puts "APP_READY" })
trap("TERM") { server.shutdown }
server.mount_proc("/") do |req, res|
  raise "internal header leaked" if req["Doppel-Request"]
  res.content_length = 2
  res.body = proc do |io|
    io.write("ok")
    sleep 0.01 until File.exist?(File.join(ENV.fetch("DOPPEL_FILES_DIR"), "release"))
  end
end
server.start
`)
	scenario := `
require "net/http"
require "json"
def get(path)
  Net::HTTP.get_response(URI(ENV.fetch("DOPPEL_APP_URL") + path))
end
begin
  raise unless get("/hold").body == "ok"
  busy = get("/_doppel/wait?timeout=500ms")
  raise busy.body unless busy.code == "504" && JSON.parse(busy.body)["pending"].include?("incoming request GET /hold")
ensure
  File.write(File.join(ENV.fetch("DOPPEL_FILES_DIR"), "release"), "")
end
idle = get("/_doppel/wait?timeout=5s")
raise idle.body unless idle.code == "200" && JSON.parse(idle.body)["idle"]
`
	if err := os.WriteFile(filepath.Join(dir, "scenario.rb"), []byte(scenario), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, b: backend{"sqlite", "doppel.json"}, app: dir, store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	e.fork("base", "test")
	e.run("test", "")
}
