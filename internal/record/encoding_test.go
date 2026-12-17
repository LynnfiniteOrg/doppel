package record

import (
	"bytes"
	"compress/gzip"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func gz(b []byte) []byte {
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	w.Write(b)
	w.Close()
	return out.Bytes()
}

func TestDecode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		encoding []string
		body     []byte
		want     string
		problem  string
	}{
		{"none", nil, []byte("plain"), "plain", ""},
		{"identity", []string{"identity"}, []byte("plain"), "plain", ""},
		{"gzip", []string{"gzip"}, gz([]byte("hi")), "hi", ""},
		{"x-gzip, any case", []string{"X-GZIP"}, gz([]byte("hi")), "hi", ""},
		{"gzip twice", []string{"gzip, gzip"}, gz(gz([]byte("hi"))), "hi", ""},
		{"empty body", []string{"gzip"}, nil, "", ""},
		{"br", []string{"br"}, []byte("xx"), "xx", `content coding "br" is not one doppel can decode (gzip, deflate)`},
		{"br under gzip", []string{"br, gzip"}, gz([]byte("xx")), "", `content coding "br" is not one doppel can decode`},
		{"garbage", []string{"gzip"}, []byte("nope"), "nope", "the body does not decode as gzip"},
		{"trailing garbage", []string{"gzip"}, append(gz([]byte("hi")), "junk"...), "", "the body does not decode as gzip"},
	} {
		got, problem := Decode(tc.encoding, tc.body)
		if !strings.HasPrefix(problem, tc.problem) || (tc.problem == "") != (problem == "") {
			t.Errorf("%s: problem %q, want %q", tc.name, problem, tc.problem)
		}
		if problem != "" && !bytes.Equal(got, tc.body) {
			t.Errorf("%s: a body that can't be decoded must come back as sent", tc.name)
		}
		if problem == "" && string(got) != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDecodeStopsAtMaxDecoded(t *testing.T) {
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	io.Copy(w, io.LimitReader(zeros{}, MaxDecoded+1))
	w.Close()
	got, problem := Decode([]string{"gzip"}, out.Bytes())
	if !strings.Contains(problem, "decodes to more than 64 MiB") || !bytes.Equal(got, out.Bytes()) {
		t.Fatalf("problem %q, %d bytes", problem, len(got))
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestAcceptDecodable(t *testing.T) {
	for _, tc := range []struct {
		in      []string
		want    string
		changed bool
	}{
		{[]string{"gzip, deflate"}, "gzip, deflate", false},
		{[]string{"gzip", "br"}, "gzip", true},
		{[]string{"br, zstd, compress"}, "identity", true},
		{[]string{"gzip;q=0, br"}, "identity", true},
		{[]string{"gzip;q=0.000, deflate;q=0.5, br"}, "gzip;q=0.000, deflate;q=0.5", true},
		{[]string{"*;q=0.1, gzip"}, "gzip", true},
	} {
		got, changed := AcceptDecodable(tc.in)
		if got != tc.want || changed != tc.changed {
			t.Errorf("%q: got %q %v, want %q %v", tc.in, got, changed, tc.want, tc.changed)
		}
	}
}

func TestWarningsCollapseByProblem(t *testing.T) {
	rec, err := Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	rec.Warn("response to GET /a", "br")
	rec.Warn("response to GET /b", "br")
	rec.Warn("response to GET /c", "br")
	rec.Warn("request POST /d", "not gzip")
	got := strings.Join(rec.Warnings(), "\n")
	if got != "response to GET /a and 2 more: br\nrequest POST /d: not gzip" {
		t.Fatalf("got\n%s", got)
	}
}
