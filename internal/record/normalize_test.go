package record

import (
	"encoding/json"
	"net/url"
	"path/filepath"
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
