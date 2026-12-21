package record

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestForm(t *testing.T) {
	values, _ := url.ParseQuery("amount=500&metadata[booking_id]=b1&expand[]=x&expand[]=y&items[0][price]=p&items[1][price]=q&0=zero")
	got, _ := json.Marshal(Form(values))
	want := `{"0":"zero","amount":"500","expand":["x","y"],"items":[{"price":"p"},{"price":"q"}],"metadata":{"booking_id":"b1"}}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestBody(t *testing.T) {
	if v := Body("application/json; charset=utf-8", []byte(`{"n": 1.50}`)); v.(map[string]any)["n"].(json.Number).String() != "1.50" {
		t.Fatalf("json numbers must keep their text: %v", v)
	}
	if v := Body("text/plain", []byte("hi")); v != "hi" {
		t.Fatalf("text: %v", v)
	}
	if v := Body("application/octet-stream", []byte{0xff, 0x00}); v != "base64:/wA=" {
		t.Fatalf("binary: %v", v)
	}
	if v := Body("application/json", nil); v != nil {
		t.Fatalf("empty: %v", v)
	}
}

func TestFormRepeatedKeys(t *testing.T) {
	values, _ := url.ParseQuery("seats=A1&seats=B2&one=x")
	got, _ := json.Marshal(Form(values))
	if string(got) != `{"one":"x","seats":["A1","B2"]}` {
		t.Fatalf("got %s", got)
	}
}

func TestNormalizeSetsTrafficNormalizedPathWithoutMutatingRawPath(t *testing.T) {
	dir := t.TempDir()
	callsPath := dir + "/calls.jsonl"
	rec, err := Create(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	rec.Normalize("127.0.0.1:54321", "doppel-app")
	rawTrafficPath := "/echo/127.0.0.1:54321%2Fitem/127.0.0.1%3A54321"
	rec.Add(Call{
		Service: "app",
		Kind:    Response,
		Method:  "GET",
		Path:    "/echo/127.0.0.1:54321/item/127.0.0.1:54321",
		Status:  200,
		Traffic: &Traffic{Path: rawTrafficPath},
	})
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	calls, err := Load(callsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Traffic == nil {
		t.Fatalf("unexpected loaded calls: %+v", calls)
	}
	if calls[0].Path != "/echo/doppel-app/item/doppel-app" {
		t.Fatalf("c.Path = %q", calls[0].Path)
	}
	if calls[0].Traffic.Path != rawTrafficPath {
		t.Fatalf("c.Traffic.Path mutated: %q", calls[0].Traffic.Path)
	}
	if calls[0].Traffic.NormalizedPath != "/echo/doppel-app%2Fitem/doppel-app" {
		t.Fatalf("c.Traffic.NormalizedPath = %q", calls[0].Traffic.NormalizedPath)
	}
}

func TestObserve(t *testing.T) {
	rec, err := Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	rec.Normalize("http://127.0.0.1:44444", "doppel-fake-mail")

	var gotServices []string
	var gotLines []string
	var countsDuring int
	rec.Observe(func(service string, line []byte) {
		gotServices = append(gotServices, service)
		gotLines = append(gotLines, string(line))
		countsDuring = rec.Counts()[service]
	})

	rec.AddStray(Call{Service: "mail", Kind: Request, Method: "POST", Path: "/stray", Status: 401})
	if len(gotServices) != 0 {
		t.Fatalf("stray must not notify observers: %v", gotServices)
	}

	rec.Add(Call{
		Service: "mail",
		Kind:    Request,
		Method:  "POST",
		Path:    "/emails",
		Status:  200,
		Request: map[string]any{"link": "http://127.0.0.1:44444/confirm"},
	})
	if len(gotServices) != 1 || gotServices[0] != "mail" || countsDuring != 1 {
		t.Fatalf("observer services=%v countsDuring=%d", gotServices, countsDuring)
	}
	if !strings.Contains(gotLines[0], "http://127.0.0.1:44444/confirm") {
		t.Fatalf("observer must receive raw unnormalized URL: %s", gotLines[0])
	}
	loaded, err := Load(rec.file.Name())
	if err != nil || len(loaded) != 1 {
		t.Fatalf("load calls: %v %+v", err, loaded)
	}
	reqMap, _ := loaded[0].Request.(map[string]any)
	if link, _ := reqMap["link"].(string); !strings.Contains(link, "doppel-fake-mail/confirm") || strings.Contains(link, "44444") {
		t.Fatalf("calls.jsonl must still record normalized URL: %+v", loaded[0])
	}

	var seqMu sync.Mutex
	var obsSeqs []int
	rec2, err := Create(filepath.Join(t.TempDir(), "seq.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec2.Close()
	rec2.Observe(func(_ string, line []byte) {
		var c Call
		if err := json.Unmarshal(line, &c); err != nil {
			t.Error(err)
			return
		}
		seqMu.Lock()
		obsSeqs = append(obsSeqs, c.Seq)
		seqMu.Unlock()
	})
	var wg sync.WaitGroup
	for i := range 25 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			rec2.Add(Call{Service: "mail", Kind: Request, Method: "POST", Path: "/emails", Status: 200, Request: map[string]any{"n": n}})
		}(i)
	}
	wg.Wait()
	if len(obsSeqs) != 25 {
		t.Fatalf("got %d observer calls, want 25", len(obsSeqs))
	}
	for i, s := range obsSeqs {
		if s != i+1 {
			t.Fatalf("observer order mismatch at %d: %v", i, obsSeqs)
		}
	}
}

func TestObserveServices(t *testing.T) {
	rec, err := Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	rec.Normalize("server.local", "doppel-app")
	filter := map[string]bool{"mail": true}
	var events []string
	rec.ObserveServices(filter, func(service string, line []byte) {
		if !strings.Contains(string(line), "server.local") {
			t.Errorf("filtered observer received normalized data: %s", line)
		}
		events = append(events, "filtered-"+service)
		line[0] = '!'
	})
	delete(filter, "mail")
	rec.Add(Call{Service: "upstash"})
	if rec.obsSeq != 0 {
		t.Fatal("unobserved service queued a raw notification")
	}
	rec.Observe(func(service string, line []byte) {
		if !json.Valid(line) {
			t.Errorf("observer received a shared buffer: %s", line)
		}
		events = append(events, service)
	})
	rec.Add(Call{Service: "mail", Path: "server.local"})
	rec.Add(Call{Service: "stripe"})
	if got := strings.Join(events, ","); got != "filtered-mail,mail,stripe" {
		t.Fatalf("unexpected notifications: %s", got)
	}
	calls, err := Load(rec.file.Name())
	if err != nil || len(calls) != 3 || calls[0].Service != "upstash" || calls[1].Path != "doppel-app" || calls[2].Seq != 3 {
		t.Fatalf("recorded calls: %+v, %v", calls, err)
	}
}

func TestActivityWaitIdle(t *testing.T) {
	a := NewActivity()
	if !a.Idle() || !a.WaitIdle(0) {
		t.Fatal("nothing has begun: idle at once, whatever the limit")
	}
	a.Begin()
	a.Begin()
	start := time.Now()
	if a.Idle() || a.WaitIdle(30*time.Millisecond) {
		t.Fatal("idle with two things in flight")
	}
	if took := time.Since(start); took < 30*time.Millisecond {
		t.Fatalf("gave up after %s, before the limit", took)
	}
	a.End()
	time.AfterFunc(30*time.Millisecond, a.End)
	start = time.Now()
	if !a.WaitIdle(10 * time.Second) {
		t.Fatal("never idle")
	}
	if took := time.Since(start); took < 30*time.Millisecond || took > 5*time.Second {
		t.Fatalf("idle after %s: want it when the last thing ended", took)
	}
	if !a.WaitIdle(0) {
		t.Fatal("idle again")
	}
}

func TestGateWait(t *testing.T) {
	g := NewGate()
	start := time.Now()
	g.Wait(10 * time.Second)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("an open gate held for %s", took)
	}
	g.Enter()
	start = time.Now()
	g.Wait(30 * time.Millisecond)
	if took := time.Since(start); took < 30*time.Millisecond {
		t.Fatalf("passed a closed gate after %s, before the limit", took)
	}
	time.AfterFunc(30*time.Millisecond, g.Leave)
	start = time.Now()
	g.Wait(10 * time.Second)
	if took := time.Since(start); took < 30*time.Millisecond || took > 5*time.Second {
		t.Fatalf("passed after %s: want it when the request left", took)
	}
}
