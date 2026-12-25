package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/upstash"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func keyspace(t *testing.T, dir string) map[string]string {
	t.Helper()
	got, err := upstash.Keyspace(filepath.Join(dir, "fakes", "upstash"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for name, f := range got {
		b, err := os.ReadFile(f.Blob)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = string(b)
	}
	return out
}

func TestUpstashFake(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.upstash.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "upstash", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	snap := e.snapshot("base")
	seeded := keyspace(t, snap.Path)
	for _, k := range []string{"redis://default/order:1", "redis://default/customer:carol", "redis://default/leaderboard", "redis://default/ratelimit:carol:29460060"} {
		if _, ok := seeded[k]; !ok {
			t.Fatalf("the seed's key %s is not in the snapshot: %v", k, seeded)
		}
	}
	if !strings.Contains(seeded["redis://default/order:1"], `"status": "fulfilled"`) {
		t.Fatalf("the seed's order was not fulfilled through QStash: %s", seeded["redis://default/order:1"])
	}

	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")
	for _, r := range []runOut{a, other} {
		if len(r.Blocked) != 0 {
			t.Fatalf("fork %s blocked %v", r.Fork, r.Blocked)
		}
		calls := serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "upstash")
		var publishes, deliveries, evals int
		for _, c := range calls {
			switch {
			case c.Kind == record.Webhook:
				deliveries++
				if c.Path != "/api/fulfil" || c.Status != 200 || mustJSON(t, c.Headers) != fmt.Sprintf(`{"Upstash-Message-Id":"%s","Upstash-Retried":"0"}`, c.Headers["Upstash-Message-Id"]) {
					t.Fatalf("fork %s delivery: %+v", r.Fork, c)
				}
			case c.Path == "/v2/publish/https://shop.example.com/api/fulfil":
				publishes++
				if c.Status != 201 || mustJSON(t, c.Headers) != `{"Upstash-Delay":"30s","Upstash-Retries":"2"}` {
					t.Fatalf("fork %s publish: %+v", r.Fork, c)
				}
			case c.Path == "/" && strings.HasPrefix(mustJSON(t, c.Request), `["EVAL`):
				evals++
				if !strings.HasPrefix(mustJSON(t, c.Request), `["EVALSHA","b2efc02798c8e9b471a10f9b1d5745db89923ff3",1,`) && !strings.HasPrefix(mustJSON(t, c.Request), `["EVALSHA","b2efc02798c8e9b471a10f9b1d5745db89923ff3","1"`) {
					t.Fatalf("fork %s script call: %s", r.Fork, mustJSON(t, c.Request))
				}
			}
		}
		if publishes != 4 || deliveries != 4 || evals != 5 {
			t.Fatalf("fork %s: %d publishes, %d deliveries, %d rate limit checks\n%s", r.Fork, publishes, deliveries, evals, strings.Join(serviceTrace(t, r, "upstash"), "\n"))
		}
	}

	var orders []string
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		if table.Name != "orders" {
			continue
		}
		for _, row := range table.Rows {
			orders = append(orders, fmt.Sprint(row["id"], " ", row["customer"], " ", row["item"], " ", row["fulfilled"], " ", row["verified"], " ", row["retried"]))
		}
	}
	want := "1 carol lamp 1 yes 0, 2 ada chair 1 yes 0, 3 ada desk 1 yes 0, 4 bob chair 1 yes 0, 5 ada rug 1 yes 0"
	if got := strings.Join(orders, ", "); got != want {
		t.Fatalf("orders: %s\nwant %s", got, want)
	}
	keys := keyspace(t, filepath.Join(e.store, "forks", a.Fork))
	if keys["redis://default/ratelimit:ada:29460060"] != "1" || !strings.Contains(keys["redis://default/customer:ada"], `"orders": "3"`) ||
		keys["redis://default/leaderboard"] != "[\n  [\"carol\", 1],\n  [\"ada\", 4],\n  [\"bob\", 4]\n]\n" {
		t.Fatalf("fork a's keyspace: %v", keys)
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.Database) != 0 || d.Files == nil || len(d.Files) != 0 {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	shipped := fixtureApp(t, "upstash", "shop/server.mjs", `status: "fulfilled"`, `status: "shipped"`)
	c := e.run(e.fork("base", "c").Name, shipped)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Database)+len(d.Responses)+len(d.Calls) != 0 {
		t.Fatalf("only the cached orders may differ: %+v", d)
	}
	var changed []string
	for _, f := range d.Files {
		changed = append(changed, f.Path)
		if f.A == nil || f.B == nil || f.A.Metadata["type"] != "string" || !strings.Contains(f.Text, `-  "status": "fulfilled"`) || !strings.Contains(f.Text, `+  "status": "shipped"`) {
			t.Fatalf("changed key: %+v", f)
		}
	}
	if strings.Join(changed, " ") != "redis://default/order:2 redis://default/order:3 redis://default/order:4 redis://default/order:5" {
		t.Fatalf("changed keys: %v", changed)
	}

	looser := fixtureApp(t, "upstash", "shop/server.mjs", "const LIMIT = 2;", "const LIMIT = 3;")
	m := e.run(e.fork("base", "m").Name, looser)
	d = e.diff(a.Fork, m.Fork)
	if d.Equal || len(d.Responses) == 0 || len(d.Database) == 0 || len(d.Calls) == 0 {
		t.Fatalf("a looser rate limit must show: %+v", d)
	}
	var paths []string
	for _, f := range d.Files {
		paths = append(paths, f.Path)
	}
	for _, p := range []string{"redis://default/customer:ada", "redis://default/order:6", "redis://default/leaderboard"} {
		if !slices.Contains(paths, p) {
			t.Fatalf("%s is not among the changed keys %v", p, paths)
		}
	}
}

func TestUpstashAddresses(t *testing.T) {
	t.Parallel()
	e := &env{t: t, b: backend{"sqlite", "doppel.upstash-address.json"}, app: fixtureApp(t, "upstash", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	const server = "shop/server.mjs"
	for _, c := range []struct {
		name, old, new string
		calls          int
	}{
		{"same code", "", "", 0},
		{"slash in the name", "${encodeURIComponent(name)}", "${name}", 2},
		{"schedule's query", "report?page=1", "report?page=2", 1},
	} {
		file := server
		if c.old == "" {
			file = ""
		}
		want := min(c.calls, 1)
		got := e.check(want, "--code", fixtureApp(t, "upstash", file, c.old, c.new), "--snapshot", "base")
		if got.Changed != (want == 1) {
			t.Fatalf("%s: %+v", c.name, got)
		}
		d := got.Diff
		if len(d.Calls) < want || len(d.Calls) > 2*c.calls || len(d.Database)+len(d.Responses)+len(d.Files) != 0 {
			t.Fatalf("%s: %+v", c.name, d)
		}
	}
}

func TestUpstashClockStep(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.upstash-step.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "upstash", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	var orders []string
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		if table.Name == "orders" {
			for _, row := range table.Rows {
				orders = append(orders, fmt.Sprint(row["customer"], " ", row["item"], " ", row["fulfilled"], " ", row["verified"]))
			}
		}
	}
	if got := strings.Join(orders, ", "); got != "carol lamp 1 yes, ada chair 1 yes, ada desk 1 yes, ada rug 1 yes" {
		t.Fatalf("orders, fulfilled through QStash and verified on a moving clock: %s", got)
	}
	keys := keyspace(t, filepath.Join(e.store, "forks", a.Fork))
	var names []string
	for k := range keys {
		names = append(names, k)
	}
	slices.Sort(names)
	if keys["redis://default/ratelimit:ada:5892013"] != "1" || keys["redis://default/ratelimit:ada:5892012"] != "" ||
		keys["redis://default/ratelimit:carol:5892012"] != "" || keys["redis://default/flash"] != "" {
		t.Fatalf("fork a's keys: %v", names)
	}
	var stamps []string
	for _, c := range serviceCalls(t, filepath.Join(a.Dir, "calls.jsonl"), "upstash") {
		if c.Kind == record.Webhook && c.Status != 200 {
			t.Fatalf("a delivery the app refused: %+v", c)
		}
		if c.Path == "/v2/publish/https://shop.example.com/api/fulfil" {
			stamps = append(stamps, fmt.Sprint(c.Response))
		}
	}
	if len(stamps) != 3 {
		t.Fatalf("publishes: %v", stamps)
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.Database) != 0 || d.Files == nil || len(d.Files) != 0 {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}
}
