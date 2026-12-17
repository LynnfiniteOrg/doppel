package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func TestAppStableHost(t *testing.T) {
	t.Parallel()
	goClient := buildGoProbeClient(t)
	extras := []string{}
	if goClient != "" {
		extras = append(extras, "GO_CLIENT="+goClient)
	}
	b := backend{"sqlite", "doppel.apphost.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "apphost", "", "", ""), store: filepath.Join(t.TempDir(), "store"), extras: extras}
	snap := e.snapshot("base")
	settings := map[string]any{}
	for _, table := range e.dump(filepath.Join(snap.Path, "state")) {
		if table.Name == "settings" {
			for _, row := range table.Rows {
				settings[row["key"].(string)] = row["value"]
			}
		}
	}
	if settings["url"] != "http://site.doppel.test" || settings["title"] != "Doppel Site" {
		t.Fatalf("seeded settings: %v", settings)
	}

	forks := []string{e.fork("base", "a").Name, e.fork("base", "b").Name}
	barrier := t.TempDir()
	runs := make([]runOut, len(forks))
	outs := make([][]byte, len(forks))
	errs := make([]error, len(forks))
	var wg sync.WaitGroup
	for i, fork := range forks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(bin, "run", fork, "--json", "--config", filepath.Join(e.app, b.config), "--store", e.store)
			cmd.Env = append(os.Environ(), append(extras, "BARRIER_DIR="+barrier, fmt.Sprintf("BARRIER_COUNT=%d", len(forks)))...)
			outs[i], errs[i] = cmd.CombinedOutput()
			if errs[i] == nil {
				errs[i] = json.Unmarshal(outs[i], &runs[i])
			}
		}()
	}
	wg.Wait()
	for i, r := range runs {
		if errs[i] != nil || !r.OK {
			t.Fatalf("run on %s: %v: %s", forks[i], errs[i], outs[i])
		}
		blocked := 1
		if goClient != "" {
			blocked++
		}
		if r.Calls["app"] != 3 || r.Calls["blocked"] != blocked {
			t.Fatalf("self-calls must be unrecorded on %s: calls %v", forks[i], r.Calls)
		}
		want := []string{"site.doppel.test:80"}
		if strings.Join(r.Blocked, " ") != strings.Join(want, " ") {
			t.Fatalf("run on %s: blocked %v", forks[i], r.Blocked)
		}
		var out struct {
			Foreign, Login, Dashboard int
			Location, Cookie, Link    string
			Direct, GoDirect          string
			Page                      struct {
				Site     map[string]any `json:"site"`
				Favicon  string         `json:"favicon"`
				ViaHTTP  string         `json:"via_http"`
				GoStatus *int           `json:"go_status"`
				Post     string         `json:"post"`
			}
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(r.Output)), &out); err != nil {
			t.Fatalf("run on %s: output %q: %v", forks[i], r.Output, err)
		}
		if out.Foreign != 403 || out.Login != 302 || out.Location != "${APP_URL}/dashboard" || out.Dashboard != 200 {
			t.Fatalf("run on %s: %+v", forks[i], out)
		}
		if out.Cookie != "sid=1; Path=/; HttpOnly" || out.Link != "<${APP_URL}/style.css>; rel=preload" {
			t.Fatalf("run on %s: cookie %q, link %q", forks[i], out.Cookie, out.Link)
		}
		if out.Page.Site["url"] != "http://site.doppel.test" || out.Page.Favicon != "ICO" || out.Page.ViaHTTP != "Doppel Site" || out.Page.Post != "http://site.doppel.test/posts/1" {
			t.Fatalf("run on %s: page %+v", forks[i], out.Page)
		}
		if !strings.Contains(out.Direct, "DOPPEL_APP_URL") {
			t.Fatalf("run on %s: a direct call should be refused naming DOPPEL_APP_URL: %q", forks[i], out.Direct)
		}
		if goClient != "" {
			if out.Page.GoStatus == nil || *out.Page.GoStatus != 200 {
				t.Fatalf("run on %s: the app's Go client calling itself: %+v", forks[i], out.Page.GoStatus)
			}
			if !strings.HasPrefix(out.GoDirect, "403\n") || !strings.Contains(out.GoDirect, "DOPPEL_APP_URL") {
				t.Fatalf("run on %s: the scenario's Go client: %q", forks[i], out.GoDirect)
			}
		}
	}
	tables := map[string][]state.Row{}
	for _, table := range e.dump(filepath.Join(e.store, "forks", forks[0], "state")) {
		tables[table.Name] = table.Rows
	}
	if len(tables["sessions"]) != 1 || len(tables["visits"]) != 1 || tables["visits"][0]["favicon"] != "ICO" {
		t.Fatalf("tables after the run: %v", tables)
	}
	d := e.diff(forks[0], forks[1])
	if !d.Equal || len(d.Database) != 0 {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	changed := fixtureApp(t, "apphost", "site/server.mjs", `const FAVICON = "ICO";`, `const FAVICON = "ICO2";`)
	c := e.run(e.fork("base", "c").Name, changed)
	d = e.diff(forks[0], c.Fork)
	if d.Equal || len(d.Database) == 0 {
		t.Fatalf("a different favicon must show in the diff: %+v", d)
	}
	report, _ := e.doppel("diff", forks[0], c.Fork)
	if !strings.Contains(string(report), "ICO2") {
		t.Fatalf("the diff lacks the new favicon:\n%s", report)
	}
}
