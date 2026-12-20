package record

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestNormalizeEncodedForms(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	r, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	r.Normalize("127.0.0.1:20799", "doppel-app")
	r.Normalize("127.0.0.1:20800/_doppel/ab12", "doppel-app")
	r.Normalize("127.0.0.1:20800", "doppel-app")
	r.Normalize(`C:\Users\a b\files`, "${DOPPEL_FILES_DIR}")
	redirect := "http://127.0.0.1:20799/auth/callback"
	inner := "http://idp.test/authorize?redirect_uri=" + url.QueryEscape(redirect)
	r.Add(Call{Service: "oidc", Kind: Request, Path: "/authorize", Query: map[string]any{
		"plain":     redirect,
		"go":        "redirect_uri=" + url.QueryEscape(redirect),
		"lower":     "redirect_uri=http%3a%2f%2f127.0.0.1%3a20799%2fauth%2fcallback",
		"double":    "return_to=" + url.QueryEscape(inner),
		"prefixed":  "next=" + url.QueryEscape("http://127.0.0.1:20800/_doppel/ab12/home"),
		"path_go":   url.QueryEscape(`C:\Users\a b\files\r.txt`),
		"path_js":   `C%3A%5CUsers%5Ca%20b%5Cfiles%5Cr.txt`,
		"unrelated": "redirect_uri=http%3A%2F%2F127.0.0.1%3A2079",
	}})
	r.Close()
	calls, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := calls[0].Query.(map[string]any)
	want := map[string]string{
		"plain":     "http://doppel-app/auth/callback",
		"go":        "redirect_uri=http%3A%2F%2Fdoppel-app%2Fauth%2Fcallback",
		"lower":     "redirect_uri=http%3a%2f%2fdoppel-app%2fauth%2fcallback",
		"double":    "return_to=" + url.QueryEscape("http://idp.test/authorize?redirect_uri="+url.QueryEscape("http://doppel-app/auth/callback")),
		"prefixed":  "next=" + url.QueryEscape("http://doppel-app/home"),
		"path_go":   url.QueryEscape(`${DOPPEL_FILES_DIR}\r.txt`),
		"path_js":   `%24%7BDOPPEL_FILES_DIR%7D%5Cr.txt`,
		"unrelated": "redirect_uri=http%3A%2F%2F127.0.0.1%3A2079",
	}
	for k, v := range want {
		if got[k] != v {
			b, _ := json.Marshal(got[k])
			t.Errorf("%s = %s, want %q", k, b, v)
		}
	}
}

func FuzzReplacements(f *testing.F) {
	f.Add("app/login", "app/logout", "app", "app/login app/lo app/logout app")
	f.Add("a", "abc", "ab", "abcaba")
	f.Add("abc", "abc", "", "abcd")
	f.Add("", "α", "αβ", "αβγ")
	f.Fuzz(func(t *testing.T, a, b, c, input string) {
		var r replacements
		var rules [][2]string
		for _, pair := range [][2]string{{a, b}, {b, "second"}, {c, ""}, {a, "last"}} {
			r.add(pair[0], pair[1])
			rules = append(rules, pair)
			sort.SliceStable(rules, func(i, j int) bool { return len(rules[i][0]) > len(rules[j][0]) })
			var args []string
			for _, rule := range rules {
				args = append(args, rule[0], rule[1])
			}
			want := strings.NewReplacer(args...).Replace(input)
			if got := r.Replace(input); got != want {
				t.Fatalf("rules %q on %q: got %q, want %q", rules, input, got, want)
			}
		}
	})
}

func TestNormalizeNestedValuesPreservesRawInput(t *testing.T) {
	r := &Recorder{}
	r.Normalize("host.local", "app")
	orig := map[string]any{"payload": []any{
		"host.local", "untouched",
		map[string]any{"first": "host.local/1", "second": "host.local/2"},
		[]any(nil), map[string]any(nil),
	}}
	call := r.normalize(Call{Request: orig, Headers: map[string]any{"origin": "host.local"}})
	got, _ := json.Marshal(call.Request)
	if string(got) != `{"payload":["app","untouched",{"first":"app/1","second":"app/2"},[],{}]}` || call.Headers["origin"] != "app" {
		t.Fatalf("normalized call: %s %v", got, call.Headers)
	}
	raw, _ := json.Marshal(orig)
	if string(raw) != `{"payload":["host.local","untouched",{"first":"host.local/1","second":"host.local/2"},null,null]}` {
		t.Fatalf("modified raw request: %s", raw)
	}
}

func BenchmarkNormalizePipeline(b *testing.B) {
	r := &Recorder{}
	r.Normalize("127.0.0.1:51432", "doppel-app")
	list := make([]any, 50000)
	for i := range list {
		list[i] = []any{"RPOPLPUSH", "ready", "busy"}
	}
	c := Call{Request: list, Response: map[string]any{"path": "127.0.0.1:51432/queue"}}
	b.ReportAllocs()
	for b.Loop() {
		if r.normalize(c).Response.(map[string]any)["path"] != "doppel-app/queue" {
			b.Fatal("missing substitution")
		}
	}
}
