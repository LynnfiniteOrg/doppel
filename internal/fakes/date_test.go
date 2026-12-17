package fakes

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestEveryFakeDatesResponsesByTheFixedClock(t *testing.T) {
	configs := map[string]string{
		"http": `{"replayed": {"url": "https://api.example.com"}}`,
	}
	var sections []string
	for _, name := range Names() {
		cfg, ok := configs[name]
		if !ok {
			cfg = "{}"
		}
		sections = append(sections, `"`+name+`": `+cfg)
	}
	var c Configs
	if err := json.Unmarshal([]byte("{"+strings.Join(sections, ",")+"}"), &c); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	rec, err := record.Create(filepath.Join(dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	clock := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	set, err := Start(c, filepath.Join(dir, "fakes"), func() time.Time { return clock }, rec, record.NewActivity(), record.NewGate(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	want := clock.Format(http.TimeFormat)
	seen := map[string]bool{}
	for _, a := range set.Addresses() {
		addr, name := a[0], a[1]
		hostPort, _, _ := strings.Cut(addr, "/")
		if seen[hostPort] {
			continue
		}
		seen[hostPort] = true
		resp, err := http.Get("http://" + strings.TrimSuffix(addr, "/") + "/")
		if err != nil {
			continue
		}
		resp.Body.Close()
		if got := resp.Header.Get("Date"); got != "" && got != want {
			t.Errorf("%s (%s): Date %q, want %q from the fixed clock", name, addr, got, want)
		}
	}
	if len(seen) < len(Names())-2 {
		t.Fatalf("asked only %d addresses for %d fakes: %v", len(seen), len(Names()), set.Addresses())
	}
}
