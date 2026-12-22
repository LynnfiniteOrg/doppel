package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPRecordReplayOffline(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.Path != "/quote" || r.URL.Query().Get("a") != "1" || !strings.Contains(string(body), "currency") {
			http.Error(w, "unexpected request", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"amount":123,"currency":"usd"}`)
	}))
	defer upstream.Close()
	httpReplayLoop(t, upstream.URL, upstream.Close, "")
	if requests.Load() != 1 {
		t.Fatalf("want one upstream call and no replay network, got %d", requests.Load())
	}
}

func httpReplayLoop(t *testing.T, origin string, stop func(), image string) {
	t.Helper()
	e := newEnv(t, backends[0])
	if image != "" {
		e.app = wholeApp(t)
	}
	server := filepath.Join(e.app, "src", "server.ts")
	data, err := os.ReadFile(server)
	if err != nil {
		t.Fatal(err)
	}
	extra := `await fetch(process.env.QUOTES_URL + "/quote?b=2&a=1", {method:"POST",headers:{"content-type":"application/json"},body:'{"currency":"usd","amount":123}'}).then(r=>r.json());` + "\n"
	if err := os.WriteFile(server, append([]byte(extra), data...), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(e.app, e.b.config)
	data, err = os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["fakes"].(map[string]any)["http"] = map[string]any{"quotes": map[string]any{"url": origin}}
	cfg["env"].(map[string]any)["QUOTES_URL"] = "${DOPPEL_FAKE_QUOTES_URL}"
	if image != "" {
		cfg["runtime"] = map[string]any{"image": image}

		script := `import socket,sys,urllib.parse
u=urllib.parse.urlparse(sys.argv[1])
try:
 s=socket.create_connection((u.hostname,u.port),1)
except OSError:
 pass
else:
 s.close()
 raise RuntimeError("app namespace gained network during capture")
`
		snap := cfg["snapshot"].(map[string]any)
		seed, _ := snap["seed"].([]any)
		snap["seed"] = append(seed, []string{"python3", "-c", script, origin})
	}
	data, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := e.doppel("snapshot", "--record")
	if code != 0 {
		t.Fatalf("record exit %d: %s", code, out)
	}
	stop()
	for _, name := range []string{"one", "two", "changed"} {
		e.fork("base", name)
	}
	e.run("one", "")
	e.run("two", "")
	if d := e.diff("one", "two"); !d.Equal {
		t.Fatalf("same replay differs: %+v", d)
	}
	branch := filepath.Join(t.TempDir(), "branch")
	linked := depsFor(t)
	if image != "" {
		linked = nil
	}
	if err := copyApp(e.app, branch, linked); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(branch, "src", "server.ts")
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), "/quote?b=2&a=1", "/new-endpoint?b=2&a=1", 1))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if c := e.check(1, "--code", branch); len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "/new-endpoint to http.quotes") {
		t.Fatalf("want a warning that names the unrecorded request: %q", c.Warnings)
	}
	e.run("changed", branch)
	d := e.diff("one", "changed")
	if d.Equal || len(d.Calls) != 2 {
		t.Fatalf("want missing matched call and new unmatched call: %+v", d)
	}
	found := false
	for _, call := range d.Calls {
		b, _ := call["b"].(map[string]any)
		response, _ := b["response"].(map[string]any)
		if b["path"] == "/new-endpoint" && response["error"] == "unmatched_http_request" {
			found = true
		}
	}
	if !found {
		t.Fatalf("new endpoint not reported as unmatched: %+v", d.Calls)
	}
}

func TestContainerHTTPCapture(t *testing.T) {
	t.Parallel()
	image := requireContainer(t)
	script := `require("http").createServer((req,res)=>{res.setHeader("content-type","application/json");res.end('{"amount":123,"currency":"usd"}');}).listen(8080,"0.0.0.0",()=>console.log("ready"));`
	out, err := exec.Command("docker", "run", "-d", "--network", "bridge", "--entrypoint", "node", image, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("upstream container: %v: %s", err, out)
	}
	id := strings.TrimSpace(string(out))
	stop := func() { exec.Command("docker", "rm", "--force", id).Run() }
	defer stop()
	out, err = exec.Command("docker", "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", id).CombinedOutput()
	if err != nil {
		t.Fatalf("upstream address: %v: %s", err, out)
	}
	origin := fmt.Sprintf("http://%s:8080", strings.TrimSpace(string(out)))
	deadline := time.Now().Add(20 * time.Second)
	for {
		logs, _ := exec.Command("docker", "logs", id).CombinedOutput()
		if strings.Contains(string(logs), "ready") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("upstream not ready: %s", logs)
		}
		time.Sleep(100 * time.Millisecond)
	}
	httpReplayLoop(t, origin, stop, image)
}
