package proxy

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func gzipped(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	io.WriteString(w, s)
	w.Close()
	return b.Bytes()
}

func zlibbed(s string) []byte {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	io.WriteString(w, s)
	w.Close()
	return b.Bytes()
}

func rawDeflated(s string) []byte {
	var b bytes.Buffer
	w, _ := flate.NewWriter(&b, flate.DefaultCompression)
	io.WriteString(w, s)
	w.Close()
	return b.Bytes()
}

type exchange struct {
	resp     *http.Response
	body     []byte
	call     record.Call
	warnings []string
}

func through(t *testing.T, app http.Handler, normalize [2]string, req func(base string) *http.Request) exchange {
	t.Helper()
	appSrv := httptest.NewServer(app)
	defer appSrv.Close()
	file := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	if normalize[0] != "" {
		rec.Normalize(normalize[0], normalize[1])
	}
	px := httptest.NewServer(New("/_doppel/p", appSrv.URL, nil, rec, record.NewActivity(), record.NewGate()))
	defer px.Close()
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err := client.Do(req(px.URL + "/_doppel/p"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	px.Close()
	warnings := rec.Warnings()
	rec.Close()
	calls, err := record.Load(file)
	if err != nil || len(calls) != 1 {
		t.Fatalf("calls: %+v %v", calls, err)
	}
	return exchange{resp, body, calls[0], warnings}
}

func get(acceptEncoding string) func(string) *http.Request {
	return func(base string) *http.Request {
		r, _ := http.NewRequest("GET", base+"/page", nil)
		if acceptEncoding != "" {
			r.Header.Set("Accept-Encoding", acceptEncoding)
		}
		return r
	}
}

func compressing(contentType, contentEncoding string, body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Encoding", contentEncoding)
		w.Write(body)
	}
}

func TestGzipResponseIsRecordedDecoded(t *testing.T) {
	const fake = "http://127.0.0.1:54321"
	sent := gzipped(`{"url":"` + fake + `/checkout/cs_1","ok":true}`)
	app := compressing("application/json", "gzip", sent)
	x := through(t, app, [2]string{fake, "http://doppel-fake-stripe"}, get("gzip, deflate"))
	if !bytes.Equal(x.body, sent) || x.resp.Header.Get("Content-Encoding") != "gzip" || x.resp.ContentLength != int64(len(sent)) {
		t.Fatalf("the scenario must get the bytes as sent: %d bytes, encoding %q, length %d", len(x.body), x.resp.Header.Get("Content-Encoding"), x.resp.ContentLength)
	}
	got, _ := x.call.Response.(map[string]any)
	if got["url"] != "http://doppel-fake-stripe/checkout/cs_1" || got["ok"] != true {
		t.Fatalf("recorded %#v", x.call.Response)
	}
	if x.call.Headers["content-encoding"] != "gzip" || len(x.warnings) != 0 {
		t.Fatalf("headers %v, warnings %v", x.call.Headers, x.warnings)
	}
	if !bytes.Equal(x.call.Traffic.ResponseBody, sent) {
		t.Fatal("traffic must keep the compressed bytes")
	}
}

func TestDeflateResponsesAreRecordedDecoded(t *testing.T) {
	for name, body := range map[string][]byte{"zlib": zlibbed("hello deflate"), "raw": rawDeflated("hello deflate")} {
		x := through(t, compressing("text/plain", "deflate", body), [2]string{}, get("deflate"))
		if x.call.Response != "hello deflate" || !bytes.Equal(x.body, body) || len(x.warnings) != 0 {
			t.Fatalf("%s: recorded %#v, warnings %v", name, x.call.Response, x.warnings)
		}
	}
}

func TestStackedCodingsAreUndoneInReverse(t *testing.T) {
	inner := zlibbed("twice")
	body := gzipped(string(inner))
	for name, app := range map[string]http.HandlerFunc{
		"one header": compressing("text/plain", "deflate, gzip", body),
		"two headers": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Add("Content-Encoding", "deflate")
			w.Header().Add("Content-Encoding", "gzip")
			w.Write(body)
		},
	} {
		x := through(t, app, [2]string{}, get("gzip, deflate"))
		if x.call.Response != "twice" || x.call.Headers["content-encoding"] != "deflate, gzip" {
			t.Fatalf("%s: recorded %#v %v", name, x.call.Response, x.call.Headers)
		}
	}
}

func TestAcceptEncodingOffersOnlyDecodableCodings(t *testing.T) {
	for offered, want := range map[string]string{
		"gzip, deflate, br":           "gzip, deflate",
		"br;q=1.0, gzip;q=0.8, zstd":  "gzip;q=0.8",
		"br":                          "identity",
		"*":                           "identity",
		"identity;q=0, br":            "identity",
		"gzip, deflate":               "gzip, deflate",
		"GZip ,  deflate;q=0.5, zstd": "GZip, deflate;q=0.5",
	} {
		var seen string
		app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = r.Header.Get("Accept-Encoding") })
		x := through(t, app, [2]string{}, get(offered))
		if seen != want {
			t.Errorf("offered %q: the app saw %q, want %q", offered, seen, want)
		}
		if got := x.call.Traffic.Headers.Get("Accept-Encoding"); got != offered {
			t.Errorf("offered %q: traffic recorded %q", offered, got)
		}
	}
}

func TestUndecodableBodiesAreRecordedAsSentWithAWarning(t *testing.T) {
	for name, tc := range map[string]struct {
		encoding string
		body     []byte
		warning  string
	}{
		"br":             {"br", []byte{0x0b, 0x02, 0x80, 0x68, 0x69, 0x03}, `content coding "br" is not one doppel can decode`},
		"not gzip":       {"gzip", []byte("plain text, not gzip"), "the body does not decode as gzip"},
		"truncated gzip": {"gzip", gzipped(strings.Repeat("long enough to truncate ", 20))[:30], "the body does not decode as gzip"},
	} {
		x := through(t, compressing("text/plain", tc.encoding, tc.body), [2]string{}, get("gzip"))
		if x.resp.StatusCode != 200 || !bytes.Equal(x.body, tc.body) {
			t.Fatalf("%s: the scenario got %d %q", name, x.resp.StatusCode, x.body)
		}
		if want := record.Body("text/plain", tc.body); x.call.Response != want {
			t.Fatalf("%s: recorded %#v, want the bytes as sent %#v", name, x.call.Response, want)
		}
		if len(x.warnings) != 1 || !strings.Contains(x.warnings[0], "response to GET /page: "+tc.warning) {
			t.Fatalf("%s: warnings %v", name, x.warnings)
		}
		if x.call.Headers["content-encoding"] != tc.encoding {
			t.Fatalf("%s: headers %v", name, x.call.Headers)
		}
	}
}

func TestChunkedCompressedResponsePassesThrough(t *testing.T) {
	sent := gzipped(strings.Repeat(`{"line":"streamed"}`+"\n", 500))
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "gzip")
		for i := 0; i < len(sent); i += 100 {
			w.Write(sent[i:min(i+100, len(sent))])
			w.(http.Flusher).Flush()
		}
	})
	x := through(t, app, [2]string{}, get("gzip"))
	if !bytes.Equal(x.body, sent) || x.call.Response != strings.Repeat(`{"line":"streamed"}`+"\n", 500) {
		t.Fatalf("got %d bytes, recorded %d", len(x.body), len(x.call.Response.(string)))
	}
}

func TestCompressedRequestBodyIsRecordedDecoded(t *testing.T) {
	sent := gzipped(`{"name":"Ada"}`)
	var got []byte
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got, _ = io.ReadAll(r.Body) })
	x := through(t, app, [2]string{}, func(base string) *http.Request {
		r, _ := http.NewRequest("POST", base+"/members", bytes.NewReader(sent))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Content-Encoding", "gzip")
		return r
	})
	if !bytes.Equal(got, sent) {
		t.Fatal("the app must get the compressed bytes")
	}
	if m, _ := x.call.Request.(map[string]any); m["name"] != "Ada" {
		t.Fatalf("recorded request %#v", x.call.Request)
	}
}

func TestUncompressedResponseIsRecordedAsBefore(t *testing.T) {
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	})
	x := through(t, app, [2]string{}, get("gzip, deflate"))
	if x.call.Headers != nil || len(x.warnings) != 0 {
		t.Fatalf("headers %v, warnings %v", x.call.Headers, x.warnings)
	}
	if m, _ := x.call.Response.(map[string]any); m["ok"] != true {
		t.Fatalf("recorded %#v", x.call.Response)
	}
}
