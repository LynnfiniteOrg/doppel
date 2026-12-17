package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const migration = `import { open } from "./db.ts";
const db = await open();
try {
  await db.run("ALTER TABLE bookings ADD COLUMN notes TEXT NOT NULL DEFAULT ''");
} catch (err) {
  if (!/duplicate column|already exists/i.test(String(err))) throw err;
}
await db.close();
`

func migratingBranch(t *testing.T, b backend, writes bool) string {
	t.Helper()
	dir := appCopy(t, "", "", "")
	if writes {
		dir = appCopy(t, "src/server.ts",
			`"INSERT INTO bookings (id, user_id, slot_id, status, amount_cents, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
      [row.id, row.user_id, row.slot_id, row.status, row.amount_cents, row.created_at, row.created_at],`,
			`"INSERT INTO bookings (id, user_id, slot_id, status, amount_cents, created_at, updated_at, notes) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
      [row.id, row.user_id, row.slot_id, row.status, row.amount_cents, row.created_at, row.created_at, "booked online"],`)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "migrate.ts"), []byte(migration), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, b.config)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["run"] = map[string]any{"setup": [][]string{{"node", "--experimental-strip-types", "--experimental-sqlite", "--no-warnings", "src/migrate.ts"}}}
	if data, err = json.Marshal(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunSetupMigratesTheFork(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		main := e.fork("base", forkName(t, "main")).Name
		agent := e.fork("base", forkName(t, "agent")).Name
		e.run(main, "")
		branch := migratingBranch(t, b, true)
		e.run(agent, branch)
		d := e.diff(main, agent)
		if len(d.Setup) != 1 || len(d.Calls)+len(d.Emails)+len(d.Blocked) != 0 {
			t.Fatalf("want one setup difference and no calls or emails: %+v", d)
		}

		for _, r := range d.Responses {
			fields, _ := r["fields"].([]any)
			for _, f := range fields {
				if p, _ := f.(map[string]any)["path"].(string); !strings.HasSuffix(p, ".notes") {
					t.Fatalf("want only notes to differ in responses: %+v", r)
				}
			}
		}
		s := d.Setup[0]
		bSide, _ := s["b"].(map[string]any)
		added, _ := bSide["columns_added"].([]any)
		if s["table"] != "bookings" || s["a"] != nil || len(added) != 1 || added[0] != "notes" || bSide["updated"] != nil {
			t.Fatalf("want bookings.notes added by the agent's setup only, no rows counted as updated: %+v", s)
		}
		if len(d.Database) == 0 {
			t.Fatalf("want migrated booking rows to differ: %+v", d.Database)
		}
		found := false
		for _, row := range d.Database {
			if row["table"] != "bookings" {
				t.Fatalf("want booking rows: %+v", row)
			}
			fields, _ := row["fields"].([]any)
			for _, raw := range fields {
				f, _ := raw.(map[string]any)
				if f["path"] == "after.notes" && f["b"] == "booked online" {
					found = true
				}
			}
		}
		if !found {
			t.Fatal("missing the new booking's notes write")
		}

		again := e.fork("base", forkName(t, "again")).Name
		e.run(again, branch)
		if d := e.diff(agent, again); !d.Equal {
			t.Fatalf("same code with run setup should give an empty diff: %+v", d)
		}
	})
}

func TestRunSetupFailureIsReported(t *testing.T) {
	t.Parallel()
	e := sharedSnapshot(t, backends[0])
	f := e.fork("base", forkName(t, "f")).Name
	branch := migratingBranch(t, backends[0], false)
	if err := os.WriteFile(filepath.Join(branch, "src", "migrate.ts"), []byte(`throw new Error("migration exploded");`), 0o644); err != nil {
		t.Fatal(err)
	}
	got := e.expectError("run_setup_failed", "run", f, "--code", branch)
	if got.Error.Message == "" {
		t.Fatalf("want a message: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(branch, "src", "migrate.ts"), []byte(migration), 0o644); err != nil {
		t.Fatal(err)
	}
	e.run(f, branch)
	fresh := e.fork("base", forkName(t, "fresh")).Name
	e.run(fresh, branch)
	if d := e.diff(f, fresh); len(d.Setup) != 0 {
		t.Fatalf("successful retry must retain the same setup summary as a fresh fork: %+v", d.Setup)
	}
}

func TestRunSetupRetainsMigrationValues(t *testing.T) {
	t.Parallel()
	forBackends(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		forks := []string{}
		for _, value := range []string{"alpha", "beta"} {
			dir := migratingBranch(t, b, false)
			script := strings.Replace(migration, "await db.close();", "await db.run(\"UPDATE bookings SET notes = '"+value+"' WHERE id = (SELECT id FROM bookings ORDER BY id LIMIT 1)\");\nawait db.close();", 1)
			if err := os.WriteFile(filepath.Join(dir, "src", "migrate.ts"), []byte(script), 0o644); err != nil {
				t.Fatal(err)
			}
			f := e.fork("base", forkName(t, value)).Name
			e.run(f, dir)
			forks = append(forks, f)
		}
		d := e.diff(forks[0], forks[1])
		if d.Equal || len(d.Database) == 0 {
			t.Fatalf("migration values were hidden: %+v", d)
		}
	})
}
