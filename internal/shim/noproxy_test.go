package shim

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/outbound"
)

const noProxyNode = `
const fs = require("node:fs");
if (process.env.DOTENV) {
  for (const line of fs.readFileSync(process.env.DOTENV, "utf8").split("\n").filter(Boolean)) {
    const eq = line.indexOf("=");
    process.env[line.slice(0, eq)] = line.slice(eq + 1);
  }
  delete process.env.DOTENV;
}
if (process.env.CHILD) {
  delete process.env.CHILD;
  const r = require("node:child_process").spawnSync(process.execPath, [__filename], { stdio: "inherit" });
  process.exit(r.status);
}
const lookup = (host, opts, cb) => opts.all ? cb(null, [{ address: "127.0.0.1", family: 4 }]) : cb(null, "127.0.0.1", 4);
const get = (url) => new Promise((resolve) => {
  const options = new URL(url).hostname.endsWith(".test") ? { lookup } : {};
  require("node:http").get(url, options, (res) => {
    let body = "";
    res.on("data", (d) => (body += d)).on("end", () => resolve(res.statusCode === 200 ? body : "failed"));
  }).on("error", () => resolve("failed"));
});
(async () => {
  const out = {};
  for (const [name, url] of Object.entries(JSON.parse(process.env.URLS))) out[name] = await get(url);
  console.log(JSON.stringify(out));
})();
`

const noProxyPython = `
import http.client, json, os, subprocess, sys, urllib.parse, urllib.request
if os.environ.get("DOTENV"):
    with open(os.environ.pop("DOTENV")) as f:
        os.environ.update(line.rstrip("\n").split("=", 1) for line in f)
if os.environ.pop("CHILD", ""):
    sys.exit(subprocess.run([sys.executable, __file__]).returncode)
out = {}
for name, url in json.loads(os.environ["URLS"]).items():
    try:
        if name == "direct":  # a client that doesn't look for a proxy
            c = http.client.HTTPConnection(urllib.parse.urlsplit(url).netloc, timeout=10)
            c.request("GET", "/")
            out[name] = c.getresponse().read().decode()
            continue
        with urllib.request.urlopen(url, timeout=10) as r:
            out[name] = r.read().decode()
    except OSError:
        out[name] = "failed"
print(json.dumps(out))
`

const noProxyRuby = `
require "json"
require "net/http"
require "rbconfig"
if (file = ENV.delete("DOTENV"))
  vars = File.readlines(file, chomp: true).to_h { |line| line.split("=", 2) }
  case ENV["LOAD"]
  when "store" then vars.each { |k, v| ENV.store(k, v) }
  when "update" then ENV.update(vars)
  when "merge!" then ENV.respond_to?(:merge!) ? ENV.merge!(vars) : ENV.update(vars)
  when "replace" then ENV.replace(ENV.to_h.merge(vars))
  else vars.each { |k, v| ENV[k] = v }
  end
end
exit(system(RbConfig.ruby, __FILE__) ? 0 : 1) if ENV.delete("CHILD")
out = JSON.parse(ENV["URLS"]).to_h do |name, url|
  res = Net::HTTP.get_response(URI(url))
  [name, res.code == "200" ? res.body : "failed"]
rescue SystemCallError, SocketError, IOError, Timeout::Error
  [name, "failed"]
end
puts JSON.generate(out)
`

type noProxyRuntime struct {
	name, file, script string
	command            func(t *testing.T, script string) *exec.Cmd
}

func noProxyRuntimes() []noProxyRuntime {
	return []noProxyRuntime{
		{"node", "app.cjs", noProxyNode, func(t *testing.T, script string) *exec.Cmd {
			if _, err := exec.LookPath("node"); err != nil {
				t.Skip("node is not installed")
			}
			opts, err := NodeOptions(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("node", script)
			cmd.Env = append(os.Environ(), "NODE_OPTIONS="+opts)
			return cmd
		}},
		{"python", "app.py", noProxyPython, func(t *testing.T, script string) *exec.Cmd {
			cmd := exec.Command(findPython(t), script)
			cmd.Env = pythonEnv(t)
			return cmd
		}},
		{"ruby", "app.rb", noProxyRuby, func(t *testing.T, script string) *exec.Cmd {
			cmd := rubyCommand(t, findRuby(t), "", "DOPPEL_SEED=s")
			cmd.Args = []string{cmd.Args[0], script}
			return cmd
		}},
	}
}

func counter(t *testing.T, name, addr string) (port string, hits *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", addr)
	if err != nil {
		if strings.HasPrefix(addr, "[::1]") {
			return "", nil
		}
		t.Fatal(err)
	}
	if strings.HasPrefix(addr, "[::1]") {
		_, port, _ = net.SplitHostPort(l.Addr().String())
		reserved, err := net.Listen("tcp", "127.0.0.1:"+port)
		if err != nil {
			l.Close()
			return counter(t, name, addr)
		}
		t.Cleanup(func() { reserved.Close() })
	}
	hits = new(atomic.Int32)
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, name)
	})}}
	srv.Start()
	t.Cleanup(srv.Close)
	_, port, _ = net.SplitHostPort(l.Addr().String())
	return port, hits
}

func TestShimsIgnoreTheAppsNoProxy(t *testing.T) {
	both := func(v string) []string { return []string{"NO_PROXY=" + v, "no_proxy=" + v} }
	type testCase struct {
		name string
		vars []string
		load string
		only string
	}
	var cases []testCase
	for _, v := range []struct {
		name string
		vars []string
	}{
		{"star", both("*")},
		{"host", both("outside.vendor.test,faked.vendor.test")},
		{"pattern", both("localhost, .vendor.test")},
		{"star pattern", both("*.vendor.test")},
		{"host and port", both("outside.vendor.test:80,faked.vendor.test:80")},
		{"upper case", []string{"NO_PROXY=*,.vendor.test"}},
		{"lower case", []string{"no_proxy=*,.vendor.test"}},
	} {
		cases = append(cases, testCase{"start command/" + v.name, v.vars, "", ""}, testCase{"loaded/" + v.name, v.vars, "[]=", ""})
	}
	for _, load := range []string{"store", "update", "merge!", "replace"} {
		cases = append(cases, testCase{"loaded with " + load, both(".vendor.test"), load, "ruby"})
	}

	for _, rt := range noProxyRuntimes() {
		t.Run(rt.name, func(t *testing.T) {
			for _, tc := range cases {
				if tc.only != "" && tc.only != rt.name {
					continue
				}
				for _, child := range []bool{false, true} {
					name := tc.name
					if child {
						name += "/child process"
					}
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						checkNoProxyIgnored(t, rt, tc.vars, tc.load, child)
					})
				}
			}
		})
	}
}

func checkNoProxyIgnored(t *testing.T, rt noProxyRuntime, vars []string, load string, child bool) {
	dir := t.TempDir()
	script := filepath.Join(dir, rt.file)
	if err := os.WriteFile(script, []byte(rt.script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := rt.command(t, script)

	p, _ := startProxy(t)
	fakePort, faked := counter(t, "fake", "127.0.0.1:0")
	p.Route("faked.vendor.test:80", "127.0.0.1:"+fakePort)
	outsidePort, outside := counter(t, "outside", "127.0.0.1:0")
	urls := map[string]string{
		"outside":   "http://outside.vendor.test:" + outsidePort + "/",
		"faked":     "http://faked.vendor.test/",
		"127.0.0.1": "http://127.0.0.1:" + fakePort + "/",
		"localhost": "http://localhost:" + fakePort + "/",
	}
	want := map[string]string{"outside": "failed", "faked": "fake", "127.0.0.1": "fake", "localhost": "fake"}
	if port, _ := counter(t, "six", "[::1]:0"); port != "" {
		urls["::1"], want["::1"] = "http://[::1]:"+port+"/", "six"
	}
	blocked := 1
	if rt.name == "python" {
		urls["direct"], want["direct"], blocked = urls["outside"], "failed", 2
	}
	b, _ := json.Marshal(urls)
	cmd.Env = append(cmd.Env, "URLS="+string(b))
	for k, v := range p.Env() {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if load == "" {
		cmd.Env = append(cmd.Env, vars...)
	} else {
		file := filepath.Join(dir, "vars.env")
		if err := os.WriteFile(file, []byte(strings.Join(vars, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd.Env = append(cmd.Env, "DOTENV="+file, "LOAD="+load)
	}
	if child {
		cmd.Env = append(cmd.Env, "CHILD=1")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad output: %s", out)
	}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if n := outside.Load(); n != 0 {
		t.Errorf("%d calls got past doppel", n)
	}
	if n := faked.Load(); n != 3 {
		t.Errorf("the fake's server saw %d calls, want 3", n)
	}
	if calls := p.Calls(); !maps.Equal(calls, map[string]int{"outside.vendor.test:" + outsidePort: blocked}) {
		t.Errorf("blocked calls %v", calls)
	}
}

const rubyNoProxyEnv = `
require "json"
out, pins = [], []
try = lambda do |name, &call|
  result = begin
    r = call.call
    r.equal?(ENV) ? "ENV" : r
  rescue StandardError => e
    [e.class, e.message]
  end
  out << [name, result]
  pins << [name, ENV["NO_PROXY"], ENV["no_proxy"]]
end
seen = []
note = lambda { |*args| seen << args }
ENV["B"] = "1"
try.("[]=") { ENV.send(:[]=, "NO_PROXY", "x.test") }
try.("store") { ENV.store("no_proxy", "x.test") }
try.("delete by nil") { ENV.store("B", nil) }
try.("bad key") { ENV["A\0"] = "x" }
try.("bad value") { ENV["NO_PROXY"] = "x\0" }
try.("wide value") { ENV["NO_PROXY"] = "x".encode("UTF-16LE") }
try.("not a string") { ENV["NO_PROXY"] = 5 }
like = Object.new
def like.to_str
  "x.test"
end
try.("like a string") { ENV["NO_PROXY"] = like; 1 }
methods = [:update]
methods << :merge! if ENV.respond_to?(:merge!)
methods.each do |m|
  ENV["B"] = "1"
  ENV["NO_PROXY"] = ENV["no_proxy"] = "localhost,127.0.0.1"
  vars = { "NO_PROXY" => "x.test", "no_proxy" => "y.test", "B" => "2" }
  try.("#{m} block") { ENV.send(m, vars) { |key, old, new| note.(m, key, old, new); old + new } }
  ENV["NO_PROXY"] = ENV["no_proxy"] = "localhost,127.0.0.1"
  try.("#{m} raise") { ENV.send(m, vars) { |key, *| raise "stop at #{key}" if key == "B"; "*" } }
  try.("#{m} break") { ENV.send(m, vars) { |key, *| break 7 if key == "B"; "*" } }
  try.("#{m} next") { ENV.send(m, vars) { |*| next "n.test" } }
  try.("#{m} bad key") { ENV.send(m, vars.merge("A\0" => "x")) }
  try.("#{m} like a string, then a bad key") { ENV.send(m, "NO_PROXY" => like, "A\0" => "x") }
  try.("#{m} not a hash") { ENV.send(m, 5) }
  try.("#{m} plain") { ENV.send(m, vars) }
  out << [ENV["B"], vars]
end
vars = ENV.to_h.merge("NO_PROXY" => "x.test")
try.("replace bad") { ENV.replace(vars.merge("A" => 5)) }
try.("replace") { ENV.replace(vars) }
try.("replace not a hash") { ENV.replace(nil) }
out << vars["NO_PROXY"] << seen
puts JSON.generate("Results" => out, "Pins" => pins)
`

func TestRubyEnvKeepsDoppelsNoProxy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has one variable for both spellings")
	}
	for _, k := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	ruby := findRuby(t)
	type output struct {
		Results []json.RawMessage
		Pins    [][]string
	}
	run := func(env ...string) (o output) {
		t.Helper()
		out := runRuby(t, ruby, "", rubyNoProxyEnv, append(env, "DOPPEL_SEED=s")...)
		if err := json.Unmarshal([]byte(out), &o); err != nil {
			t.Fatalf("bad output: %s", out)
		}
		return o
	}
	plain, got := run(), run("DOPPEL_OUTBOUND_PROXY=http://127.0.0.1:9")
	for _, p := range got.Pins {
		if p[1] != "localhost,127.0.0.1" || p[2] != p[1] {
			t.Errorf("after %s the app has %q", p[0], p[1:])
		}
	}
	for i, want := range plain.Results {
		if string(got.Results[i]) != string(want) {
			t.Errorf("result, block arguments or error:\n got %s\nwant %s", got.Results[i], want)
		}
	}
}

func TestRubyBlocksACallDuringAnUpdate(t *testing.T) {
	ruby := findRuby(t)
	p, _ := startProxy(t)
	env := []string{"DOPPEL_SEED=s"}
	for k, v := range p.Env() {
		env = append(env, k+"="+v)
	}
	got := runRuby(t, ruby, "", `
require "delegate"
require "json"
require "net/http"
out = {}
get = lambda do |name|
  host = "#{name}.vendor.test"
  out[host + ":80"] = begin
    Net::HTTP.get_response(URI("http://#{host}/")).code
  rescue SocketError, SystemCallError => e
    e.class.name
  end
end
list = ".vendor.test"
cases = {
  "plain" => [{ "NO_PROXY" => list, "no_proxy" => list, "B" => "2" }],
  "delegator" => [{ "NO_PROXY" => SimpleDelegator.new(list), "no_proxy" => SimpleDelegator.new(list), "B" => "2" }]
}
several = Gem::Version.new(RUBY_VERSION) >= Gem::Version.new("3.2")
cases["deleted"] = [{ "NO_PROXY" => nil, "no_proxy" => nil }, { "no_proxy" => list, "B" => "2" }] if several
methods = [:update]
methods << :merge! if ENV.respond_to?(:merge!)
methods.product(cases.to_a) do |m, (name, vars)|
  ENV["B"] = "1"
  ENV.send(m, *vars) do |key, _, new|
    Thread.new { get.("#{name}-#{m.to_s.tr("!", "")}") }.join if key == "B"
    new
  end
end
direct = Net::HTTP.new("argument.vendor.test", 80, URI(ENV["http_proxy"]).host, URI(ENV["http_proxy"]).port, nil, nil, list)
out["argument.vendor.test:80"] = direct.get("/").code rescue out["argument.vendor.test:80"] = $!.class.name
own = ENV.to_h.merge("no_proxy" => list)
out["find_proxy"] = URI("http://own.vendor.test/").find_proxy(own) ? "403" : "direct"
puts JSON.generate(out)
`, env...)
	var codes map[string]string
	if err := json.Unmarshal([]byte(got), &codes); err != nil || len(codes) < 4 {
		t.Fatalf("bad output: %s", got)
	}
	want := map[string]int{}
	for host, code := range codes {
		if code != "403" {
			t.Errorf("%s: %s, want doppel's 403", host, code)
		}
		if host != "find_proxy" {
			want[host] = 1
		}
	}
	if calls := p.Calls(); !maps.Equal(calls, want) {
		t.Errorf("blocked calls %v, want %v", calls, want)
	}
}

func TestRubyCallsAddressesEndingInOne(t *testing.T) {
	ruby := findRuby(t)
	for _, vars := range []map[string]string{nil, {"NO_PROXY": outbound.NoProxy, "no_proxy": outbound.NoProxy}} {
		p, _ := startProxy(t)
		four, _ := counter(t, "four", "127.0.0.1:0")
		local := []string{"http://127.0.0.1:" + four, "http://localhost:" + four}
		if six, _ := counter(t, "six", "[::1]:0"); six != "" {
			local = append(local, "http://[::1]:"+six)
		}
		var children [][]string
		for _, u := range local {
			children = append(children, []string{findPython(t), "-c", "import sys, urllib.request as r; print(r.urlopen(sys.argv[1], timeout=10).read().decode(), end='')", u})
			if curl, err := exec.LookPath("curl"); err == nil {
				children = append(children, []string{curl, "-gsS", "-m", "10", u})
			}
		}
		input, _ := json.Marshal(map[string]any{"vars": vars, "local": local, "children": children})
		env := []string{"DOPPEL_SEED=s", "INPUT=" + string(input)}
		for k, v := range p.Env() {
			env = append(env, k+"="+v)
		}
		out := runRuby(t, ruby, "", `
require "json"
require "net/http"
input = JSON.parse(ENV["INPUT"])
(input["vars"] || {}).each { |k, v| ENV[k] = v }
puts JSON.generate(
  "outside" => %w[10.0.0.1 203.0.113.1].map { |h| Net::HTTP.get_response(URI("http://#{h}/")).code },
  "local" => input["local"].map { |u| [URI(u).find_proxy.nil?, Net::HTTP.get(URI(u))] },
  "children" => input["children"].map { |c| IO.popen(c, &:read) }
)
`, env...)
		var got struct {
			Outside  []string
			Local    [][]any
			Children []string
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("bad output: %s", out)
		}
		if !slices.Equal(got.Outside, []string{"403", "403"}) {
			t.Errorf("other machines answered %v", got.Outside)
		}
		if calls := p.Calls(); !maps.Equal(calls, map[string]int{"10.0.0.1:80": 1, "203.0.113.1:80": 1}) {
			t.Errorf("blocked calls %v", calls)
		}
		name := func(u string) string {
			if strings.Contains(u, "[::1]") {
				return "six"
			}
			return "four"
		}
		for i, u := range local {
			if got.Local[i][0] != true || got.Local[i][1] != name(u) {
				t.Errorf("%s: directly and its answer: %v", u, got.Local[i])
			}
		}
		for i, c := range children {
			if u := c[len(c)-1]; got.Children[i] != name(u) {
				t.Errorf("%s to %s got %q", c[0], u, got.Children[i])
			}
		}
	}
}

func TestPythonRefusesListedAddresses(t *testing.T) {
	p, _ := startProxy(t)
	env := pythonEnv(t)
	for k, v := range p.Env() {
		env = append(env, k+"="+v)
	}
	list := "10.1.2.3,[2001:db8::1],2001:db8::1"
	got := runPythonJSON(t, findPython(t), append(env, "NO_PROXY="+list, "no_proxy="+list), t.TempDir(), `
import http.client, json, socket
out = {}
def attempt(name, call):
    try:
        call()
        out[name] = "passed"
    except socket.gaierror:
        out[name] = "no address"
    except OSError as e:
        out[name] = "refused by doppel" if "doppel" in str(e) else str(e)
def connect():
    with socket.socket() as s:
        s.settimeout(5)
        s.connect(("10.1.2.3", 81))
attempt("client", lambda: http.client.HTTPConnection("10.1.2.3", 80, timeout=5).request("GET", "/"))
attempt("socket", connect)
attempt("lookup", lambda: socket.getaddrinfo("2001:db8::1", 82, socket.AF_INET6, socket.SOCK_STREAM))
print(json.dumps(out))
`)
	if got["client"] != "refused by doppel" || got["socket"] != "refused by doppel" || got["lookup"] != "no address" {
		t.Errorf("got %v", got)
	}
	if calls := p.Calls(); !maps.Equal(calls, map[string]int{"10.1.2.3:80": 1, "10.1.2.3:81": 1}) {
		t.Errorf("blocked calls %v", calls)
	}
}
