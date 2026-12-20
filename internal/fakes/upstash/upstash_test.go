package upstash

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

var testClock = time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)

type harness struct {
	t     *testing.T
	dir   string
	f     *Fake
	srv   *httptest.Server
	rec   *record.Recorder
	calls string
	act   *record.Activity
	hooks *webhook.Queue
	at    *time.Time
}

func newHarness(t *testing.T, dir string) *harness {
	t.Helper()
	calls := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(calls)
	if err != nil {
		t.Fatal(err)
	}
	act := record.NewActivity()
	hooks := webhook.New(act, record.NewGate())
	at := testClock
	f, err := New(dir, func() time.Time { return at }, rec, act, hooks)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, dir: dir, f: f, srv: httptest.NewServer(f), rec: rec, calls: calls, act: act, hooks: hooks, at: &at}
	t.Cleanup(func() { h.close() })
	return h
}

func (h *harness) close() {
	if h.srv == nil {
		return
	}
	h.srv.Close()
	h.hooks.Close()
	if err := h.f.Close(); err != nil {
		h.t.Fatal(err)
	}
	h.rec.Close()
	h.srv = nil
}

func (h *harness) post(path string, body any, header map[string]string) (int, any) {
	h.t.Helper()
	var raw []byte
	switch b := body.(type) {
	case nil:
	case string:
		raw = []byte(b)
	default:
		raw, _ = json.Marshal(b)
	}
	req, _ := http.NewRequest("POST", h.srv.URL+path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+RedisToken)
	for k, v := range header {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	var v any
	if len(out) > 0 {
		dec := json.NewDecoder(bytes.NewReader(out))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			h.t.Fatalf("%s: not JSON: %s", path, out)
		}
	}
	return resp.StatusCode, v
}

func (h *harness) cmd(args ...any) any {
	h.t.Helper()
	status, v := h.post("/", args, nil)
	m := v.(map[string]any)
	if e, ok := m["error"]; ok {
		if status != 400 {
			h.t.Fatalf("%v: error with status %d", args, status)
		}
		return "ERR: " + e.(string)
	}
	if status != 200 {
		h.t.Fatalf("%v: status %d", args, status)
	}
	return m["result"]
}

func show(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (h *harness) expect(cases ...[2]any) {
	h.t.Helper()
	for _, c := range cases {
		args := c[0].([]any)
		if got := show(h.cmd(args...)); got != c[1].(string) {
			h.t.Errorf("%v = %s, want %s", args, got, c[1])
		}
	}
}

func a(args ...any) []any { return args }

func TestStrings(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.expect(
		[2]any{a("SET", "k", "v"), `"OK"`},
		[2]any{a("GET", "k"), `"v"`},
		[2]any{a("SET", "k", "w", "NX"), `null`},
		[2]any{a("SET", "k", "w", "XX", "GET"), `"v"`},
		[2]any{a("SET", "new", "x", "XX"), `null`},
		[2]any{a("SET", "k", "v", "NX", "XX"), `"ERR: ERR syntax error"`},
		[2]any{a("SET", "k", "v", "EX", 0), `"ERR: ERR invalid expire time in 'set' command"`},
		[2]any{a("SET", "k", "v", "EX", "ten"), `"ERR: ERR value is not an integer or out of range"`},
		[2]any{a("SET", "t", "v", "EX", 10), `"OK"`},
		[2]any{a("TTL", "t"), `10`},
		[2]any{a("PTTL", "t"), `10000`},
		[2]any{a("SET", "t", "w", "KEEPTTL"), `"OK"`},
		[2]any{a("TTL", "t"), `10`},
		[2]any{a("SET", "t", "w"), `"OK"`},
		[2]any{a("TTL", "t"), `-1`},
		[2]any{a("TTL", "missing"), `-2`},
		[2]any{a("INCR", "n"), `1`},
		[2]any{a("INCRBY", "n", 41), `42`},
		[2]any{a("DECRBY", "n", 2), `40`},
		[2]any{a("INCR", "k"), `"ERR: ERR value is not an integer or out of range"`},
		[2]any{a("SET", "big", "9223372036854775807"), `"OK"`},
		[2]any{a("INCR", "big"), `"ERR: ERR increment or decrement would overflow"`},
		[2]any{a("SET", "f", "10.1"), `"OK"`},
		[2]any{a("INCRBYFLOAT", "f", "0.2"), `"10.3"`},
		[2]any{a("INCRBYFLOAT", "f", "1.7"), `"12"`},
		[2]any{a("APPEND", "k", "xyz"), `4`},
		[2]any{a("GETRANGE", "k", 1, -1), `"xyz"`},
		[2]any{a("STRLEN", "k"), `4`},
		[2]any{a("GETDEL", "k"), `"wxyz"`},
		[2]any{a("EXISTS", "k", "n", "n"), `2`},
		[2]any{a("SETNX", "s", "1"), `1`},
		[2]any{a("SETNX", "s", "2"), `0`},
		[2]any{a("SETEX", "s", -1, "v"), `"ERR: ERR invalid expire time in 'setex' command"`},
		[2]any{a("MSET", "a", "1", "b"), `"ERR: ERR wrong number of arguments for 'mset' command"`},
		[2]any{a("MSET", "a", "1", "b", "2"), `"OK"`},
		[2]any{a("LPUSH", "list", "x"), `1`},
		[2]any{a("MGET", "a", "list", "nope", "b"), `["1",null,null,"2"]`},
		[2]any{a("GET", "list"), `"ERR: WRONGTYPE Operation against a key holding the wrong kind of value"`},
		[2]any{a("GETEX", "a", "PX", 1500), `"1"`},
		[2]any{a("PTTL", "a"), `1500`},
		[2]any{a("GETEX", "a", "PERSIST"), `"1"`},
		[2]any{a("TTL", "a"), `-1`},
		[2]any{a("GET"), `"ERR: ERR wrong number of arguments for 'get' command"`},
		[2]any{a("BLPOP", "q", 0), `"ERR: ERR unknown command 'BLPOP', with args beginning with: 'q' '0' "`},
		[2]any{a("TYPE", "list"), `"list"`},
		[2]any{a("TYPE", "nope"), `"none"`},
		[2]any{a("PING"), `"PONG"`},
		[2]any{a("TIME"), `["1767603600","0"]`},
	)
}

func TestExpiry(t *testing.T) {
	h := newHarness(t, t.TempDir())
	now := testClock.Unix()
	h.expect(
		[2]any{a("SET", "k", "v"), `"OK"`},
		[2]any{a("EXPIRE", "k", 100, "XX"), `0`},
		[2]any{a("EXPIRE", "k", 100, "NX"), `1`},
		[2]any{a("EXPIRE", "k", 50, "GT"), `0`},
		[2]any{a("EXPIRE", "k", 50, "LT"), `1`},
		[2]any{a("TTL", "k"), `50`},
		[2]any{a("EXPIRETIME", "k"), fmt.Sprint(now + 50)},
		[2]any{a("EXPIRE", "k", 1, "NX", "GT"), `"ERR: ERR NX and XX, GT or LT options at the same time are not compatible"`},
		[2]any{a("PERSIST", "k"), `1`},
		[2]any{a("PERSIST", "k"), `0`},
		[2]any{a("EXPIREAT", "k", now-1), `1`},
		[2]any{a("EXISTS", "k"), `0`},
		[2]any{a("SET", "k", "v", "PXAT", testClock.UnixMilli()+1), `"OK"`},
		[2]any{a("PTTL", "k"), `1`},
		[2]any{a("PEXPIRE", "k", 0), `1`},
		[2]any{a("GET", "k"), `null`},
	)
}

func TestCollections(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.expect(
		[2]any{a("HSET", "h", "b", "2", "a", "1"), `2`},
		[2]any{a("HSET", "h", "b", "3", "c", "4"), `1`},
		[2]any{a("HGETALL", "h"), `["b","3","a","1","c","4"]`},
		[2]any{a("HMGET", "h", "a", "zz"), `["1",null]`},
		[2]any{a("HINCRBY", "h", "a", 5), `6`},
		[2]any{a("HINCRBY", "h", "x", "y"), `"ERR: ERR value is not an integer or out of range"`},
		[2]any{a("HSETNX", "h", "a", "9"), `0`},
		[2]any{a("HDEL", "h", "a", "b", "c", "zz"), `3`},
		[2]any{a("EXISTS", "h"), `0`},
		[2]any{a("HSET", "h", "odd"), `"ERR: ERR wrong number of arguments for 'hset' command"`},
		[2]any{a("RPUSH", "l", "a", "b", "c"), `3`},
		[2]any{a("LPUSH", "l", "z"), `4`},
		[2]any{a("LRANGE", "l", 0, -1), `["z","a","b","c"]`},
		[2]any{a("LRANGE", "l", -2, 100), `["b","c"]`},
		[2]any{a("LPOP", "l"), `"z"`},
		[2]any{a("RPOP", "l", 2), `["c","b"]`},
		[2]any{a("LINSERT", "l", "AFTER", "a", "b"), `2`},
		[2]any{a("LPOS", "l", "b"), `1`},
		[2]any{a("LSET", "l", 5, "x"), `"ERR: ERR index out of range"`},
		[2]any{a("LREM", "l", 0, "a"), `1`},
		[2]any{a("LMOVE", "l", "l2", "LEFT", "RIGHT"), `"b"`},
		[2]any{a("EXISTS", "l"), `0`},
		[2]any{a("LPUSHX", "nope", "a"), `0`},
		[2]any{a("RPOP", "nope", 1), `null`},
		[2]any{a("SADD", "s", "b", "a", "c", "a"), `3`},
		[2]any{a("SMEMBERS", "s"), `["a","b","c"]`},
		[2]any{a("SMISMEMBER", "s", "a", "x"), `[1,0]`},
		[2]any{a("SADD", "t", "c", "d"), `2`},
		[2]any{a("SINTER", "s", "t"), `["c"]`},
		[2]any{a("SUNIONSTORE", "u", "s", "t"), `4`},
		[2]any{a("SDIFF", "s", "t"), `["a","b"]`},
		[2]any{a("SPOP", "s"), `"a"`},
		[2]any{a("SCARD", "s"), `2`},
		[2]any{a("ZADD", "z", 1, "a", 2, "b", 3, "c"), `3`},
		[2]any{a("ZADD", "z", "XX", "CH", 5, "a", 1, "new"), `1`},
		[2]any{a("ZADD", "z", "GT", 1, "c"), `0`},
		[2]any{a("ZADD", "z", "INCR", "1.5", "b"), `"3.5"`},
		[2]any{a("ZADD", "z", "NX", "XX", 1, "a"), `"ERR: ERR XX and NX options at the same time are not compatible"`},
		[2]any{a("ZADD", "z", "x", "a"), `"ERR: ERR value is not a valid float"`},
		[2]any{a("ZRANGE", "z", 0, -1, "WITHSCORES"), `["c","3","b","3.5","a","5"]`},
		[2]any{a("ZRANGE", "z", "(3", "+inf", "BYSCORE"), `["b","a"]`},
		[2]any{a("ZRANGE", "z", "+inf", "-inf", "BYSCORE", "REV", "LIMIT", 0, 2), `["a","b"]`},
		[2]any{a("ZRANGE", "z", 0, 1, "LIMIT", 0, 1), `"ERR: ERR syntax error, LIMIT is only supported in combination with either BYSCORE or BYLEX"`},
		[2]any{a("ZRANGEBYSCORE", "z", "-inf", "4", "WITHSCORES", "LIMIT", 1, 1), `["b","3.5"]`},
		[2]any{a("ZREVRANGE", "z", 0, 0), `["a"]`},
		[2]any{a("ZRANK", "z", "a"), `2`},
		[2]any{a("ZREVRANK", "z", "a", "WITHSCORE"), `[0,"5"]`},
		[2]any{a("ZSCORE", "z", "b"), `"3.5"`},
		[2]any{a("ZCOUNT", "z", "3", "(5"), `2`},
		[2]any{a("ZCOUNT", "z", "x", "5"), `"ERR: ERR min or max is not a float"`},
		[2]any{a("ZINCRBY", "z", 2, "c"), `"5"`},
		[2]any{a("ZPOPMIN", "z"), `["b","3.5"]`},
		[2]any{a("ZREMRANGEBYRANK", "z", 0, 0), `1`},
		[2]any{a("ZCARD", "z"), `1`},
		[2]any{a("ZADD", "lex", 0, "a", 0, "b", 0, "c"), `3`},
		[2]any{a("ZRANGEBYLEX", "lex", "(a", "+"), `["b","c"]`},
		[2]any{a("ZLEXCOUNT", "lex", "-", "[b"), `2`},
		[2]any{a("SCAN", 0, "MATCH", "l*", "COUNT", 100), `["0",["l2","lex"]]`},
		[2]any{a("KEYS", "[st]"), `["s","t"]`},
		[2]any{a("KEYS", "?2"), `["l2"]`},
	)
}

func TestRESTForms(t *testing.T) {
	h := newHarness(t, t.TempDir())
	if status, v := h.post("/set/greeting", "hello world", nil); status != 200 || show(v) != `{"result":"OK"}` {
		t.Fatalf("path form with body: %d %s", status, show(v))
	}
	if status, v := h.post("/get/greeting?_token=x", nil, map[string]string{"Authorization": ""}); status != 200 || show(v) != `{"result":"hello world"}` {
		t.Fatalf("_token: %d %s", status, show(v))
	}
	if status, v := h.post("/set/n/1?EX=60", nil, nil); status != 200 || show(v) != `{"result":"OK"}` || show(h.cmd("TTL", "n")) != "60" {
		t.Fatalf("query options: %d %s", status, show(v))
	}
	_, v := h.post("/", a("MGET", "greeting", "nope"), map[string]string{"Upstash-Encoding": "base64"})
	if show(v) != `{"result":["aGVsbG8gd29ybGQ=",null]}` {
		t.Fatalf("base64: %s", show(v))
	}
	_, v = h.post("/", a("SET", "x", "1"), map[string]string{"Upstash-Encoding": "base64"})
	if show(v) != `{"result":"OK"}` {
		t.Fatalf("OK stays OK: %s", show(v))
	}
	_, v = h.post("/", a("PING"), map[string]string{"Upstash-Encoding": "base64"})
	if show(v) != `{"result":"UE9ORw=="}` {
		t.Fatalf("status strings are encoded: %s", show(v))
	}
	status, v := h.post("/pipeline", []any{a("INCR", "p"), a("INCR", "greeting"), a("GET", "p")}, nil)
	if status != 200 || show(v) != `[{"result":1},{"error":"ERR value is not an integer or out of range"},{"result":"1"}]` {
		t.Fatalf("pipeline: %d %s", status, show(v))
	}
	status, v = h.post("/multi-exec", []any{a("INCR", "p"), a("NOSUCH")}, nil)
	if status != 400 || !strings.Contains(show(v), "EXECABORT") || show(h.cmd("GET", "p")) != `"1"` {
		t.Fatalf("an aborted transaction runs nothing: %d %s", status, show(v))
	}
	status, v = h.post("/multi-exec", []any{a("INCR", "p"), a("GET", "p")}, nil)
	if status != 200 || show(v) != `[{"result":2},{"result":"2"}]` {
		t.Fatalf("multi-exec: %d %s", status, show(v))
	}
	if status, v = h.post("/", a("GET", "x"), map[string]string{"Authorization": ""}); status != 401 {
		t.Fatalf("no token: %d %s", status, show(v))
	}
	h.expect([2]any{a("SET", "big", json.Number("9007199254740993")), `"OK"`}, [2]any{a("GET", "big"), `"9007199254740993"`})
	h.close()
	calls, err := record.Load(h.calls)
	if err != nil {
		t.Fatal(err)
	}
	first := calls[0]
	if first.Path != "/" || show(first.Request) != `["set","greeting","hello world"]` || show(first.Response) != `{"result":"OK"}` {
		t.Fatalf("the path form is recorded as a command sent to /: %+v", first)
	}
	for _, c := range calls {
		if strings.Contains(show(c), RedisToken) {
			t.Fatalf("a token was recorded: %+v", c)
		}
		if strings.Contains(show(c.Response), "aGVsbG8") {
			t.Fatalf("responses are recorded decoded: %+v", c)
		}
	}
	strays, _ := os.ReadFile(filepath.Join(filepath.Dir(h.calls), "stray.jsonl"))
	if !bytes.Contains(strays, []byte(`"status":401`)) {
		t.Fatalf("strays: %s", strays)
	}
}

type scriptFile map[string]struct {
	Versions []string `json:"versions"`
	Text     string   `json:"text"`
}

func loadScripts(t *testing.T) scriptFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "ratelimit-scripts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s scriptFile
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRatelimitScriptsKnown(t *testing.T) {
	all := loadScripts(t)
	for sha, s := range all {
		if scriptHash(s.Text) != sha {
			t.Errorf("%s is not the SHA-1 of its text", sha)
		}
		covered := false
		for _, v := range s.Versions {
			if !strings.HasPrefix(v, "1.0.") {
				covered = true
			}
		}
		if _, known := scripts[sha]; known != covered {
			t.Errorf("%s (versions %v): known %v, want %v", sha, s.Versions, known, covered)
		}
	}
	for sha := range scripts {
		if _, ok := all[sha]; !ok {
			t.Errorf("%s is not a script of any version", sha)
		}
	}
}

func (h *harness) script(sha string, keys []string, args ...any) string {
	h.t.Helper()
	cmd := []any{"EVALSHA", sha, len(keys)}
	for _, k := range keys {
		cmd = append(cmd, k)
	}
	return show(h.cmd(append(cmd, args...)...))
}

func TestScriptCache(t *testing.T) {
	h := newHarness(t, t.TempDir())
	all := loadScripts(t)
	const fixed = "b2efc02798c8e9b471a10f9b1d5745db89923ff3"
	if got := h.script(fixed, []string{"k"}, 2, 1000, 1); got != `"ERR: NOSCRIPT No matching script. Please use EVAL."` {
		t.Fatalf("an unloaded script: %s", got)
	}
	if got := show(h.cmd("EVAL", all[fixed].Text, 1, "k", 2, 1000, 1)); got != `[1,2]` {
		t.Fatalf("EVAL: %s", got)
	}
	if got := h.script(fixed, []string{"k"}, 2, 1000, 1); got != `[2,2]` {
		t.Fatalf("EVALSHA after EVAL: %s", got)
	}
	const remaining = "823cb2a5a902d69681244f5e28e5ebb8f2a89edd"
	if got := show(h.cmd("SCRIPT", "LOAD", all[remaining].Text)); got != `"`+remaining+`"` {
		t.Fatalf("SCRIPT LOAD: %s", got)
	}
	if got := show(h.cmd("SCRIPT", "EXISTS", remaining, "0000")); got != `[1,0]` {
		t.Fatalf("SCRIPT EXISTS: %s", got)
	}
	got := show(h.cmd("EVAL", "return redis.call('GET', KEYS[1])", 1, "k"))
	if !strings.Contains(got, "does not interpret Lua scripts: script "+scriptHash("return redis.call('GET', KEYS[1])")) {
		t.Fatalf("an unknown script: %s", got)
	}
	if got := show(h.cmd("SCRIPT", "LOAD", "return 1")); !strings.Contains(got, "does not interpret Lua") {
		t.Fatalf("loading an unknown script: %s", got)
	}
	if got := show(h.cmd("EVAL", all[fixed].Text, 2, "k")); got != `"ERR: ERR Number of keys can't be greater than number of args"` {
		t.Fatalf("numkeys: %s", got)
	}
}

func TestRatelimitAlgorithms(t *testing.T) {
	h := newHarness(t, t.TempDir())
	all := loadScripts(t)
	for sha, s := range all {
		if _, known := scripts[sha]; known {
			h.cmd("SCRIPT", "LOAD", s.Text)
		}
	}
	now := testClock.UnixMilli()
	run := func(name, sha string, keys []string, args []any, want ...string) {
		t.Helper()
		for i, w := range want {
			if got := h.script(sha, keys, args...); got != w {
				t.Errorf("%s call %d: %s, want %s", name, i+1, got, w)
			}
		}
	}
	run("fixed", "b2efc02798c8e9b471a10f9b1d5745db89923ff3", []string{"rl:fixed:1"}, []any{2, 60000, 1}, `[1,2]`, `[2,2]`, `[3,2]`)
	h.expect([2]any{a("PTTL", "rl:fixed:1"), `60000`})
	h.cmd("SET", "rl:dynamic", "5")
	run("fixed dynamic", "b2efc02798c8e9b471a10f9b1d5745db89923ff3", []string{"rl:fixed:2", "rl:dynamic"}, []any{2, 60000, 1}, `[1,5]`)
	run("fixed remaining", "823cb2a5a902d69681244f5e28e5ebb8f2a89edd", []string{"rl:fixed:1"}, []any{2}, `[-1,2]`)
	run("fixed v1", "b13943e359636db027ad280f1def143f02158c13", []string{"rl:fixed:3"}, []any{60000, 1}, `1`, `2`)
	run("sliding", "74740bb3d7792848093cdef586b6b6037c455fd6", []string{"rl:s:1", "rl:s:0"}, []any{2, now, 10000, 1}, `[1,2]`, `[0,2]`, `[-1,2]`)
	h.expect([2]any{a("PTTL", "rl:s:1"), `21000`})
	h.cmd("SET", "rl:s2:0", "3")
	run("sliding previous", "74740bb3d7792848093cdef586b6b6037c455fd6", []string{"rl:s2:1", "rl:s2:0"}, []any{4, now, 10000, 1}, `[0,4]`, `[-1,4]`)
	run("sliding remaining", "7ca36169e0fc9caedd81b4eef8e99854c157f9b5", []string{"rl:s2:1", "rl:s2:0"}, []any{4, now, 10000}, `[0,4]`)
	run("sliding remaining v1", "65a73ac5a05bf9712903bc304b77268980c1c417", []string{"rl:s2:1", "rl:s2:0"}, []any{now, 10000}, `4`)
	reset := fmt.Sprint(now + 1000)
	run("bucket", "d60be5bd3d83482ae229309f1f7425424f891204", []string{"rl:b"}, []any{2, 1000, 1, now, 1},
		`[1,`+reset+`,2]`, `[0,`+reset+`,2]`, `[-1,`+reset+`,2]`)
	h.expect([2]any{a("HGETALL", "rl:b"), `["refilledAt","` + fmt.Sprint(now) + `","tokens","0"]`}, [2]any{a("PTTL", "rl:b"), `2000`})
	run("bucket remaining", "40daf4a441df736f5c99f8b77bbe176c909e5de4", []string{"rl:b"}, []any{2}, `[0,`+fmt.Sprint(now)+`,2]`)
	run("bucket remaining empty", "40daf4a441df736f5c99f8b77bbe176c909e5de4", []string{"rl:none"}, []any{2}, `[2,-1,2]`)
	run("bucket remaining 1.x", "67f84c3691a7a22a78a9a3761b836ea40ef9dd0d", []string{"rl:b"}, []any{2}, `0`)
	run("cached", "1861a700bafe96c833a483af6b1c28a8897cfdb0", []string{"rl:c"}, []any{60000, "1"}, `1`, `2`)
	h.expect([2]any{a("TTL", "rl:c"), `-1`})
	run("cached remaining", "eb82f0e853d2fc9a236fa9bfbe704fda6ac2fc36", []string{"rl:c"}, nil, `"2"`)
	run("cached remaining empty", "eb82f0e853d2fc9a236fa9bfbe704fda6ac2fc36", []string{"rl:nothing"}, nil, `0`)
	run("multi fixed", "e04b753a75909b7f99aae4c04cf8869a8de02a9e", []string{"rl:m"}, []any{"req-1", 60000, 1}, `["req-1","1"]`)
	h.expect([2]any{a("PTTL", "rl:m"), `60000`})
	run("multi fixed 1.1.0", "8f7788c4a9c1632338c19094c0af5847bbd5a011", []string{"rl:m0"}, []any{"req-1", 60000, 1}, `["req-1","1"]`)
	h.expect([2]any{a("TTL", "rl:m0"), `-1`})
	run("multi sliding", "aeb4d8f381e8dafc8e69041baae1324d254ded44", []string{"rl:ms:1", "rl:ms:0"}, []any{1, now, 10000, "req-1", 1}, `[[],[],1]`)
	run("multi sliding over", "aeb4d8f381e8dafc8e69041baae1324d254ded44", []string{"rl:ms:1", "rl:ms:0"}, []any{1, now, 10000, "req-2", 1}, `[["req-1","1"],[],null]`)
	run("multi sliding remaining", "87828c1088f6a8d1f512a434ea330189982a1c0a", []string{"rl:ms:1", "rl:ms:0"}, []any{now, 10000}, `1`)
	run("reset", "54bd274ddc59fb3be0f42deee2f64322a10e2b50", []string{"rl:s:*"}, nil, `null`)
	h.expect([2]any{a("EXISTS", "rl:s:1", "rl:s:0"), `0`})
	h.cmd("SADD", "deny", "1.2.3.4")
	run("deny list", "e8062088fe7e67994f617766e5d766490de1afb8", []string{"deny", "deny:status"}, []any{"1.2.3.4", "ua"}, `[[1,0],-2]`, `[[1,0],30]`)
	h.cmd("SET", "rl:str", "x")
	if got := h.script("d60be5bd3d83482ae229309f1f7425424f891204", []string{"rl:str"}, []any{2, 1000, 1, now, 1}...); !strings.Contains(got, "WRONGTYPE") || !strings.Contains(got, "script: d60be5bd") {
		t.Errorf("a failing script: %s", got)
	}
}

func TestStateAndRendering(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	h.cmd("SET", "user:1", `{"name":"Ada","plan":"pro"}`, "EX", 60)
	h.cmd("SET", "plain", "hello")
	h.cmd("HSET", "h", "b", "2", "a", "1")
	h.cmd("ZADD", "z", 2, "y", 1, "x")
	h.cmd("RPUSH", "l", "one", "two")
	h.cmd("SADD", "s", "q", "p")
	h.cmd("SET", "gone", "x", "EX", 1)
	h.cmd("PEXPIRE", "gone", 0)
	h.close()

	got, err := Keyspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"redis://default/user:1": "{\n  \"name\": \"Ada\",\n  \"plan\": \"pro\"\n}\n",
		"redis://default/plain":  "hello",
		"redis://default/h":      "{\n  \"a\": \"1\",\n  \"b\": \"2\"\n}\n",
		"redis://default/z":      "[\n  [\"x\", 1],\n  [\"y\", 2]\n]\n",
		"redis://default/l":      "[\n  \"one\",\n  \"two\"\n]\n",
		"redis://default/s":      "[\n  \"p\",\n  \"q\"\n]\n",
	}
	if len(got) != len(want) {
		t.Fatalf("files: %v", got)
	}
	for name, content := range want {
		f, ok := got[name]
		if !ok {
			t.Fatalf("no %s in %v", name, got)
		}
		b, err := os.ReadFile(f.Blob)
		if err != nil || string(b) != content || !f.Text || f.SHA256 != digest(b) {
			t.Errorf("%s: %q (%v), want %q", name, b, err, content)
		}
	}
	if m := got["redis://default/user:1"].Metadata; m["type"] != "string" || m["expires_at"] != "2026-01-05T09:01:00.000Z" {
		t.Errorf("metadata: %v", m)
	}
	if m := got["redis://default/z"].Metadata; m["type"] != "zset" || m["expires_at"] != "" {
		t.Errorf("metadata: %v", m)
	}
	h2 := newHarness(t, dir)
	h2.expect([2]any{a("TTL", "user:1"), `60`}, [2]any{a("HGETALL", "h"), `["b","2","a","1"]`}, [2]any{a("ZRANGE", "z", 0, -1), `["x","y"]`})
	h2.cmd("DEL", "plain", "h", "z", "l", "s", "user:1")
	h2.close()
	if got, _ := Keyspace(dir); len(got) != 0 {
		t.Fatalf("after deleting every key: %v", got)
	}
	if blobs, _ := os.ReadDir(filepath.Join(dir, blobsDir)); len(blobs) != 0 {
		t.Fatalf("unused blobs stay: %v", blobs)
	}
}

func TestBinaryState(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, dir)
	h.cmd("SET", "bin", "x")
	h.f.mu.Lock()
	h.f.dbs[defaultDatabase].keys["bin"].str = "\xff\x00\xfe"
	h.f.mu.Unlock()
	h.close()
	h2 := newHarness(t, dir)
	h2.f.mu.Lock()
	v := h2.f.dbs[defaultDatabase].keys["bin"].str
	h2.f.mu.Unlock()
	if v != "\xff\x00\xfe" {
		t.Fatalf("binary value: %q", v)
	}
	h2.close()
	files, _ := Keyspace(dir)
	if f := files["redis://default/bin"]; f.Text || f.Size != 3 {
		t.Fatalf("binary file: %+v", f)
	}
}

func TestEntries(t *testing.T) {
	call := func(path string, req, resp any) record.Call {
		return record.Call{Service: "upstash", Kind: record.Request, Method: "POST", Path: path, Status: 200, Request: req, Response: resp}
	}
	for _, c := range []struct {
		call record.Call
		out  bool
	}{
		{call("/", a("SET", "k", "v"), map[string]any{"result": "OK"}), true},
		{call("/", a("set", "k", "v", "get"), map[string]any{"result": nil}), false},
		{call("/", a("GET", "k"), map[string]any{"result": "v"}), false},
		{call("/", a("EVALSHA", "x", 0), map[string]any{"result": 1}), false},
		{call("/", a("LPOP", "k"), map[string]any{"result": "v"}), false},
		{call("/pipeline", []any{a("INCR", "a"), a("EXPIRE", "a", 10)}, []any{map[string]any{"result": 1}, map[string]any{"result": 1}}), true},
		{call("/pipeline", []any{a("INCR", "a"), a("GET", "a")}, []any{map[string]any{"result": 1}, map[string]any{"result": "1"}}), false},
		{call("/pipeline", []any{a("INCR", "a")}, []any{map[string]any{"error": "ERR"}}), false},
		{call("/v2/publish/https://x.test/a", nil, nil), false},
	} {
		section, items, ok := entries(c.call)
		if ok != c.out || section != "" || items != nil {
			t.Errorf("%s %v: out of calls %v, want %v", c.call.Path, c.call.Request, ok, c.out)
		}
	}
	other := call("/", a("SET", "k", "v"), map[string]any{"result": "OK"})
	other.Service = "s3"
	if _, _, ok := entries(other); ok {
		t.Error("another fake's call")
	}
}

type app struct {
	mu       sync.Mutex
	srv      *httptest.Server
	got      []delivery
	statuses map[string][]int
}

type delivery struct {
	method, path string
	header       http.Header
	body         string
}

func newApp(t *testing.T) *app {
	ap := &app{statuses: map[string][]int{}}
	ap.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ap.mu.Lock()
		ap.got = append(ap.got, delivery{r.Method, r.URL.RequestURI(), r.Header.Clone(), string(b)})
		status := 200
		if s := ap.statuses[r.URL.Path]; len(s) > 0 {
			status, ap.statuses[r.URL.Path] = s[0], s[1:]
		}
		ap.mu.Unlock()
		w.WriteHeader(status)
		fmt.Fprintf(w, "status %d", status)
	}))
	t.Cleanup(ap.srv.Close)
	return ap
}

func verify(t *testing.T, sig, key, url, body string) {
	t.Helper()
	parts := strings.Split(sig, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %s", sig)
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) != parts[2] {
		t.Fatalf("bad signature")
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iss, Sub, Body string
		Exp, Nbf, Iat  int64
	}
	json.Unmarshal(raw, &c)
	sum := sha256.Sum256([]byte(body))
	if c.Iss != "Upstash" || c.Sub != url || strings.TrimRight(c.Body, "=") != base64.RawURLEncoding.EncodeToString(sum[:]) ||
		c.Nbf != testClock.Unix() || c.Exp != testClock.Unix()+300 {
		t.Fatalf("claims %s", raw)
	}
}

func (h *harness) qpost(path string, body string, header map[string]string) (int, string) {
	h.t.Helper()
	req, _ := http.NewRequest("POST", h.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+QStashToken)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	h.act.WaitIdle(10 * time.Second)
	return resp.StatusCode, string(out)
}

func TestQStashPublish(t *testing.T) {
	h := newHarness(t, t.TempDir())
	ap := newApp(t)
	h.f.SetApp(ap.srv.URL, nil)
	ap.statuses["/api/flaky"] = []int{500, 503}
	status, out := h.qpost("/v2/publish/https://shop.example.com/api/flaky?order=7", `{"order":7}`, map[string]string{
		"Content-Type": "application/json", "Upstash-Delay": "10m", "Upstash-Forward-X-Shop": "north",
		"Upstash-Callback": "https://shop.example.com/api/callback", "Upstash-Telemetry-Sdk": "upstash-qstash-js@2.12.2",
	})
	if status != 201 || out != `{"messageId":"msg_doppel0000000000000001","url":"https://shop.example.com/api/flaky?order=7"}` {
		t.Fatalf("publish: %d %s", status, out)
	}
	if len(ap.got) != 4 {
		t.Fatalf("want three attempts and a callback: %+v", ap.got)
	}
	for i, d := range ap.got[:3] {
		if d.path != "/api/flaky?order=7" || d.body != `{"order":7}` || d.header.Get("Upstash-Retried") != fmt.Sprint(i) ||
			d.header.Get("Upstash-Message-Id") != "msg_doppel0000000000000001" || d.header.Get("X-Shop") != "north" ||
			d.header.Get("Content-Type") != "application/json" {
			t.Fatalf("attempt %d: %+v", i, d)
		}
		verify(t, d.header.Get("Upstash-Signature"), QStashCurrentSigningKey, "https://shop.example.com/api/flaky?order=7", d.body)
	}
	cb := ap.got[3]
	if cb.path != "/api/callback" {
		t.Fatalf("callback: %+v", cb)
	}
	verify(t, cb.header.Get("Upstash-Signature"), QStashCurrentSigningKey, "https://shop.example.com/api/callback", cb.body)
	var payload map[string]any
	json.Unmarshal([]byte(cb.body), &payload)
	if payload["status"] != float64(200) || payload["retried"] != float64(2) || payload["sourceMessageId"] != "msg_doppel0000000000000001" ||
		payload["body"] != base64.StdEncoding.EncodeToString([]byte("status 200")) {
		t.Fatalf("callback body: %s", cb.body)
	}

	ap.got = nil
	ap.statuses["/api/broken"] = []int{500, 500}
	h.qpost("/v2/publish/https://shop.example.com/api/broken", "x", map[string]string{
		"Upstash-Retries": "1", "Upstash-Failure-Callback": "https://shop.example.com/api/failed"})
	if len(ap.got) != 3 || ap.got[2].path != "/api/failed" || !strings.Contains(ap.got[2].body, `"dlqId"`) {
		t.Fatalf("failure: %+v", ap.got)
	}
	req, _ := http.NewRequest("GET", h.srv.URL+"/v2/dlq", nil)
	req.Header.Set("Authorization", "Bearer x")
	resp, _ := http.DefaultClient.Do(req)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `"responseStatus":500`) || !strings.Contains(string(b), `"url":"https://shop.example.com/api/broken"`) {
		t.Fatalf("dlq: %s", b)
	}

	ap.got = nil
	_, first := h.qpost("/v2/publish/https://shop.example.com/api/once", "a", map[string]string{"Upstash-Deduplication-Id": "d1"})
	_, again := h.qpost("/v2/publish/https://shop.example.com/api/once", "a", map[string]string{"Upstash-Deduplication-Id": "d1"})
	if len(ap.got) != 1 || !strings.Contains(again, `"deduplicated":true`) || !strings.Contains(again, `"messageId":"msg_doppel0000000000000013"`) || !strings.Contains(first, `"messageId":"msg_doppel0000000000000013"`) {
		t.Fatalf("dedup: %s / %s / %+v", first, again, ap.got)
	}

	if status, out := h.qpost("/v2/publish/my-url-group", "x", nil); status != 501 || !strings.Contains(out, "URL groups") {
		t.Fatalf("url group: %d %s", status, out)
	}
	if status, out := h.qpost("/v2/publish/https://x.test/a", "x", map[string]string{"Upstash-Trigger-Thing": "1"}); status != 400 || !strings.Contains(out, "Upstash-Trigger-Thing") {
		t.Fatalf("unknown header: %d %s", status, out)
	}
	if status, _ := h.qpost("/v2/publish/https://x.test/a", "x", map[string]string{"Authorization": ""}); status != 401 {
		t.Fatalf("no token: %d", status)
	}

	ap.got = nil
	status, out = h.qpost("/v2/batch", `[{"destination":"https://x.test/b1","body":"1"},{"destination":"https://x.test/b2","headers":{"Upstash-Method":"PUT"},"body":"2"}]`, nil)
	if status != 201 || len(ap.got) != 2 || ap.got[1].method != "PUT" || ap.got[1].path != "/b2" {
		t.Fatalf("batch: %d %s %+v", status, out, ap.got)
	}
	ap.got = nil
	if status, _ = h.qpost("/v2/enqueue/emails/https://x.test/q", "q", nil); status != 201 || len(ap.got) != 1 {
		t.Fatalf("enqueue: %d %+v", status, ap.got)
	}
	h.close()
	calls, _ := record.Load(h.calls)
	var webhooks int
	for _, c := range calls {
		if c.Kind == record.Webhook {
			webhooks++
		}
		if c.Path == "/v2/publish/https://shop.example.com/api/flaky" && show(c.Headers) != `{"Upstash-Callback":"https://shop.example.com/api/callback","Upstash-Delay":"10m","Upstash-Forward-X-Shop":"north"}` {
			t.Errorf("publish headers recorded: %v", c.Headers)
		}
	}
	if webhooks != 11 {
		t.Errorf("webhook calls: %d", webhooks)
	}
}

func TestQStashSchedules(t *testing.T) {
	h := newHarness(t, t.TempDir())
	ap := newApp(t)
	h.f.SetApp(ap.srv.URL, nil)
	if status, out := h.qpost("/v2/schedules/https://x.test/nightly", "run", map[string]string{"Upstash-Cron": "not cron"}); status != 400 {
		t.Fatalf("bad cron: %d %s", status, out)
	}
	status, out := h.qpost("/v2/schedules/https://x.test/nightly", "run", map[string]string{"Upstash-Cron": "0 3 * * *"})
	if status != 201 || out != `{"scheduleId":"scd_doppel0000000000000001"}` || len(ap.got) != 0 {
		t.Fatalf("create: %d %s %v", status, out, ap.got)
	}
	status, out = h.qpost("/_doppel/qstash/schedules/scd_doppel0000000000000001/trigger", "", nil)
	if status != 200 || len(ap.got) != 1 || ap.got[0].header.Get("Upstash-Schedule-Id") != "scd_doppel0000000000000001" || ap.got[0].body != "run" {
		t.Fatalf("trigger: %d %s %+v", status, out, ap.got)
	}
	req, _ := http.NewRequest("GET", h.srv.URL+"/v2/schedules", nil)
	req.Header.Set("Authorization", "Bearer x")
	resp, _ := http.DefaultClient.Do(req)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `"cron":"0 3 * * *"`) || !strings.Contains(string(b), `"isPaused":false`) {
		t.Fatalf("list: %s", b)
	}
	req, _ = http.NewRequest("DELETE", h.srv.URL+"/v2/schedules/scd_doppel0000000000000001", nil)
	req.Header.Set("Authorization", "Bearer x")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if status, _ = h.qpost("/_doppel/qstash/schedules/scd_doppel0000000000000001/trigger", "", nil); status != 404 || resp.StatusCode != 200 {
		t.Fatalf("after delete: %d", status)
	}
}

func TestControlExpire(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.cmd("SET", "rl:1", "3", "PX", 1000)
	h.cmd("SET", "rl:2", "1", "EX", 60)
	h.cmd("SET", "keep", "1")
	status, out := h.qpost("/_doppel/redis/expire", `{"keys":["rl:2","keep"]}`, nil)
	if status != 200 || out != `{"expired":["redis://default/rl:2"]}` {
		t.Fatalf("listed keys: %d %s", status, out)
	}
	status, out = h.qpost("/_doppel/redis/expire", "", nil)
	if status != 200 || out != `{"expired":["redis://default/rl:1"]}` {
		t.Fatalf("every key: %d %s", status, out)
	}
	h.expect([2]any{a("KEYS", "*"), `["keep"]`})
	if status, _ = h.qpost("/_doppel/nope", "", nil); status != 404 {
		t.Fatalf("unknown control: %d", status)
	}
}

func TestHosts(t *testing.T) {
	h := newHarness(t, t.TempDir())
	send := func(host, path, body string) (int, string) {
		req, _ := http.NewRequest("POST", h.srv.URL+path, strings.NewReader(body))
		req.Host = host
		req.Header.Set("Authorization", "Bearer x")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	send("us1-a.upstash.io", "/", `["SET","k","a"]`)
	send("eu2-b.upstash.io", "/", `["SET","k","b"]`)
	if _, out := send("us1-a.upstash.io", "/", `["GET","k"]`); out != `{"result":"a"}` {
		t.Fatalf("database a: %s", out)
	}
	if _, out := h.post("/", a("GET", "k"), nil); show(out) != `{"result":null}` {
		t.Fatalf("the default database: %s", show(out))
	}
	if status, out := send("qstash.upstash.io", "/", `["GET","k"]`); status != 501 {
		t.Fatalf("Redis on QStash's host: %d %s", status, out)
	}
	if status, out := send("us1-a.upstash.io", "/v2/publish/https://x.test/a", "x"); status != 400 {
		t.Fatalf("QStash on a Redis host: %d %s", status, out)
	}
	h.close()
	files, _ := Keyspace(h.dir)
	if len(files) != 2 || files["redis://us1-a.upstash.io/k"].Size != 1 {
		t.Fatalf("files: %v", files)
	}
}

func TestMovingClock(t *testing.T) {
	h := newHarness(t, t.TempDir())
	all := loadScripts(t)
	const fixed = "b2efc02798c8e9b471a10f9b1d5745db89923ff3"
	h.expect(
		[2]any{a("SET", "flash", "hi", "EX", 30), `"OK"`},
		[2]any{a("EVAL", all[fixed].Text, 1, "rl:w", 1, 60000, 1), `[1,1]`},
		[2]any{a("EVALSHA", fixed, 1, "rl:w", 1, 60000, 1), `[2,1]`},
	)
	*h.at = testClock.Add(29 * time.Second)
	h.expect([2]any{a("TTL", "flash"), `1`}, [2]any{a("GET", "flash"), `"hi"`})
	*h.at = testClock.Add(30 * time.Second)
	h.expect([2]any{a("GET", "flash"), `null`}, [2]any{a("TTL", "flash"), `-2`})
	*h.at = testClock.Add(60 * time.Second)
	h.expect([2]any{a("EVALSHA", fixed, 1, "rl:w", 1, 60000, 1), `[1,1]`}, [2]any{a("PTTL", "rl:w"), `60000`})

	ap := newApp(t)
	h.f.SetApp(ap.srv.URL, nil)
	*h.at = testClock.Add(time.Hour)
	h.qpost("/v2/publish/https://shop.example.com/api/later", "x", nil)
	if len(ap.got) != 1 {
		t.Fatalf("deliveries %+v", ap.got)
	}
	parts := strings.Split(ap.got[0].header.Get("Upstash-Signature"), ".")
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct{ Iat, Nbf, Exp int64 }
	json.Unmarshal(raw, &claims)
	if want := testClock.Add(time.Hour).Unix(); claims.Iat != want || claims.Nbf != want || claims.Exp != want+300 {
		t.Fatalf("claims %s", raw)
	}
	h.close()
	if files, _ := Keyspace(h.dir); len(files) != 0 {
		t.Fatalf("keys expired by the time the run ends are not saved: %v", files)
	}
}

func TestPipelineRecordsMixedArguments(t *testing.T) {
	for _, path := range []string{"/pipeline", "/multi-exec"} {
		t.Run(path[1:], func(t *testing.T) {
			h := newHarness(t, t.TempDir())
			long := strings.Repeat("x", recordLimit+1)
			cmds := []any{a("SET", "n", 42), a("SET", "b", true), a("SET", "v", long), a("GET", "n"), a("GET", "unknown")}
			status, reply := h.post(path, cmds, map[string]string{"Upstash-Encoding": "base64"})
			raw, _ := json.Marshal(reply)
			if status != 200 || string(raw) != `[{"result":"OK"},{"result":"OK"},{"result":"OK"},{"result":"NDI="},{"result":null}]` {
				t.Fatalf("reply = %d %s", status, raw)
			}
			h.close()
			calls, err := record.Load(h.calls)
			if err != nil || len(calls) != 1 {
				t.Fatalf("recording: %v (%d)", err, len(calls))
			}
			want, _ := json.Marshal([]any{a("SET", "n", "42"), a("SET", "b", "true"), a("SET", "v", recordString(long)), a("GET", "n"), a("GET", "unknown")})
			got, _ := json.Marshal(calls[0].Request)
			resp, _ := json.Marshal(calls[0].Response)
			if string(got) != string(want) || string(resp) != `[{"result":"OK"},{"result":"OK"},{"result":"OK"},{"result":"42"},{"result":null}]` {
				t.Fatalf("recorded request %s and reply %s", got, resp)
			}
		})
	}
}
