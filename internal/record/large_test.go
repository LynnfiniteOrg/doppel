package record

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLargeResponseLogMatchesFullRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	r, err := CreateRun(path)
	if err != nil {
		t.Fatal(err)
	}
	r.Normalize("origin.test", "doppel-app")
	body := bytes.Repeat([]byte("asset: origin.test?&\n"), 9000)
	c := Call{Service: "app", Kind: Response, Method: "GET", Status: 200, Path: "/app.js", Response: string(body),
		Query: map[string]any{"test": json.Number("1.500")}, Headers: map[string]any{"cache-control": "no-cache"},
		Traffic: &Traffic{Path: "/app.js", ResponseBody: body, ResponseHeaders: http.Header{"Type": {"js"}}}}
	r.Add(Call{Service: "fake", Kind: Request, Status: 201})
	r.Add(c)
	r.Add(c)
	c.Response = string(body) + "\xff"
	r.Add(c)
	c.Response = map[string]any{"nested": string(body)}
	r.Add(c)
	clear(body)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if len(r.index.entries) != 2 {
		t.Fatalf("got %d indexed calls", len(r.index.entries))
	}
	verify := func() {
		t.Helper()
		got, err := r.Load()
		if err != nil {
			t.Fatal(err)
		}
		want, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatal("indexed read changed calls")
		}
		got[1].Traffic.ResponseBody[0] = 0
	}
	verify()
	verify()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte("doppel-app"), []byte("unseen-app"), 1)
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	verify()
	if err := os.WriteFile(path, []byte(strings.Repeat("{", largeResponse)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Load(); err == nil {
		t.Fatal("malformed log accepted")
	}
}
