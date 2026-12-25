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
  when "merge!" then ENV.merge!(vars)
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

func TestRubyKeepsOtherVariables(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has one variable for both spellings")
	}
	ruby := findRuby(t)
	got := runRuby(t, ruby, "", `
ENV["A"] = "1"
ENV.update("B" => "2") { |*| raise }
ENV.update("B" => "3") { |_, old, new| old + new }
print [ENV["A"], ENV["B"], ENV["NO_PROXY"], ENV.key?("no_proxy")].inspect
ENV["NO_PROXY"] = "x.test"
ENV["no_proxy"] = nil
print [ENV["NO_PROXY"], ENV.replace("NO_PROXY" => "*").equal?(ENV), ENV.to_h].inspect
`, "DOPPEL_SEED=s", "DOPPEL_OUTBOUND_PROXY=http://127.0.0.1:9", "NO_PROXY=")
	list := `"` + outbound.NoProxy + `"`
	want := `["1", "23", ` + list + `, false][` + list + `, true, {"NO_PROXY"=>` + list + `}]`
	if strings.ReplaceAll(got, " => ", "=>") != want {
		t.Errorf("got %s, want %s", got, want)
	}

	got = runRuby(t, ruby, "", `ENV["NO_PROXY"] = "x.test"; print ENV["NO_PROXY"]`, "DOPPEL_SEED=s")
	if got != "x.test" {
		t.Errorf("without an outbound proxy NO_PROXY = %q", got)
	}
}
