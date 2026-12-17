package e2e

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestDNSLookupSSRFCompat(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.dns.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "dns", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	fa, fb := e.fork("base", "a").Name, e.fork("base", "b").Name
	ra := e.run(fa, "")
	e.run(fb, "")

	var out struct {
		OK  bool              `json:"ok"`
		IPs map[string]string `json:"ips"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(ra.Output)), &out); err != nil || !out.OK {
		t.Fatalf("unexpected scenario output %q: %v", ra.Output, err)
	}
	for _, k := range []string{"hook", "slack", "self"} {
		if !strings.HasPrefix(out.IPs[k], "198.51.100.") {
			t.Fatalf("%s IP want TEST-NET-2, got %q", k, out.IPs[k])
		}
	}
	if len(ra.Blocked) != 0 {
		t.Fatalf("expected no blocked calls, got %v", ra.Blocked)
	}
	d := e.diff(fa, fb)
	if !d.Equal || len(d.Blocked) != 0 || len(d.Calls) != 0 {
		t.Fatalf("same code across two forks must produce an empty diff: %+v", d)
	}
}
