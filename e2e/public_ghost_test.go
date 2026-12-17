package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicGhost(t *testing.T) {
	if os.Getenv("DOPPEL_PUBLIC_APPS") == "" {
		t.Skip("set DOPPEL_PUBLIC_APPS=1 to download and test the public apps")
	}
	out, err := exec.Command("node", "--version").Output()
	if err != nil {
		t.Skip("node is not installed")
	}
	if v := strings.TrimSpace(string(out)); !strings.HasPrefix(v, "v22.") && !strings.HasPrefix(v, "v24.") {
		t.Skipf("Ghost 6.77 needs Node 22 or 24 on PATH, not %s", v)
	}
	code := filepath.Join(publicCache(t), "ghost-6.77.0")
	sh(t, repoRoot, nil, "node", filepath.Join("examples", "public", "ghost", "get-ghost.mjs"), code)
	changed := filepath.Join(t.TempDir(), "ghost-planted")
	sh(t, repoRoot, nil, "node", filepath.Join("scripts", "plant-ghost-change.mjs"), code, changed)

	e := &env{t: t, b: backend{"sqlite", "doppel.json"}, app: code, store: filepath.Join(t.TempDir(), "store")}
	same := e.check(0, "--code", code, "--scenario", "all", "--parallel", "2", "--control=off")
	if len(same.Scenarios) != 6 {
		t.Fatalf("want six scenarios: %+v", same.Scenarios)
	}
	for _, s := range same.Scenarios {
		if s.Changed || s.Error != nil || !s.Base.OK || !s.Branch.OK || len(s.Base.Blocked) != 0 {
			t.Fatalf("scenario %s: want it to pass with an empty diff and no blocked hosts: %+v %+v %+v", s.Name, s.Error, s.Base, s.Diff)
		}
	}
	calls := map[string]map[string]int{}
	for _, s := range same.Scenarios {
		calls[s.Name] = s.Base.Calls
	}
	for scenario, fake := range map[string]string{"checkout": "stripe", "newsletter": "mailgun", "signup": "mail", "webhook": "webhooks"} {
		if calls[scenario][fake] == 0 {
			t.Errorf("scenario %s made no %s calls: %v", scenario, fake, calls[scenario])
		}
	}

	planted := e.check(1, "--code", changed, "--scenario", "browse", "--control=off")
	d := planted.Scenarios[0].Diff
	if d == nil || len(d.Responses) != 11 || len(d.Database)+len(d.Files)+len(d.Calls)+len(d.Emails) != 0 {
		t.Fatalf("want exactly the 11 HTML pages to change: %+v", d)
	}
	for _, r := range d.Responses {
		a, _ := r["a"].(map[string]any)
		fields, _ := r["fields"].([]any)
		var text string
		if len(fields) == 1 {
			f, _ := fields[0].(map[string]any)
			text, _ = f["text"].(string)
		}
		removed, added := 0, 0
		lines := strings.Split(text, "\n")
		for _, line := range lines[min(2, len(lines)):] {
			switch {
			case strings.HasPrefix(line, "-"):
				removed++
			case strings.HasPrefix(line, "+"):
				added++
			}
		}
		if !strings.Contains(text, "\n-") || !strings.Contains(text, `"@context": "https://schema.org"`) || !strings.Contains(text, "og:title") || removed == 0 || added != 0 {
			t.Fatalf("%v: want the structured data gone and nothing else: %d lines removed, %d added:\n%s", a["path"], removed, added, text)
		}
	}
}
