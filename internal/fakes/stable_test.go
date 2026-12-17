package fakes

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/probefake"
)

func TestStableAddressRecordsLikeThePort(t *testing.T) {
	remove, err := Register(probefake.Kind)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	rec, err := record.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	set, err := Start(Configs{"probe": &probefake.Config{}}, filepath.Join(t.TempDir(), "fakes"), time.Now, rec, record.NewActivity(), record.NewGate(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	if got := set.Env()["DOPPEL_FAKE_PROBE_URL"]; got != "http://doppel-fake-probe" {
		t.Fatalf("DOPPEL_FAKE_PROBE_URL = %q", got)
	}
	routes, names := set.Routes(), set.Addresses()
	if len(routes) != 1 || routes[0][0] != "doppel-fake-probe:80" || len(names) != 1 || names[0] != [2]string{routes[0][1], "doppel-fake-probe"} {
		t.Fatalf("routes %v, names %v", routes, names)
	}
	for _, a := range names {
		rec.Normalize(a[0], a[1])
	}
	out, err := outbound.Start(rec)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	for _, r := range routes {
		out.Route(r[0], r[1])
	}
	proxy, _ := url.Parse(out.Env()["HTTP_PROXY"])
	byName := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}
	send := func(c *http.Client, u, auth string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest("POST", u, strings.NewReader(`{"event":"booked"}`))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		var v map[string]any
		json.Unmarshal(b, &v)
		return v
	}
	viaName := send(byName, "http://doppel-fake-probe/hooks", "Bearer probe")
	viaPort := send(http.DefaultClient, "http://"+routes[0][1]+"/hooks", "Bearer probe")
	if viaName["host"] != "doppel-fake-probe" || viaPort["host"] != routes[0][1] {
		t.Fatalf("hosts seen: by name %v, by port %v", viaName["host"], viaPort["host"])
	}
	send(byName, "http://doppel-fake-probe/hooks", "")
	if rec.Strays() != 1 || rec.Counts()["probe"] != 2 || rec.Counts()[outbound.Service] != 0 {
		t.Fatalf("strays %d, counts %v", rec.Strays(), rec.Counts())
	}
	rec.Close()
	calls, err := record.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("calls %+v", calls)
	}
	calls[1].Seq = calls[0].Seq
	a, _ := json.Marshal(calls[0])
	b, _ := json.Marshal(calls[1])
	b = []byte(strings.Replace(string(b), `"n":2`, `"n":1`, 1))
	if string(a) != string(b) {
		t.Fatalf("a call by the name and one by the port are recorded differently:\n%s\n%s", a, b)
	}
	if !strings.Contains(string(a), `"host":"doppel-fake-probe"`) || !strings.Contains(string(a), `"self":"http://doppel-fake-probe/self"`) || strings.Contains(string(a), "doppel-fake-doppel") {
		t.Fatalf("recorded %s", a)
	}
}
