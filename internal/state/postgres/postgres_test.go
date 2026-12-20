package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/shim"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/pgslot"
)

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "doppel-pg-test-cache-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("DOPPEL_PG_TEMPLATE_CACHE", filepath.Join(tmp, "pg-cache"))
	code := m.Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

func TestPostmasterReady(t *testing.T) {
	dir := t.TempDir()
	if postmasterReady(dir, 42) {
		t.Fatal("missing postmaster.pid reported ready")
	}
	const header = "42\n/state\n1700000000\n5432\n\n127.0.0.1\n1234 5678\n"
	for _, tc := range []struct {
		body string
		pid  int
		want bool
	}{
		{header, 42, false},
		{header + "starting\n", 42, false},
		{header + "ready   \n", 41, false},
		{header + "ready   \n", 42, true},
		{header + "ready   \r\n", 42, true},
	} {
		if err := os.WriteFile(filepath.Join(dir, "postmaster.pid"), []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := postmasterReady(dir, tc.pid); got != tc.want {
			t.Fatalf("ready for pid %d and %q = %t, want %t", tc.pid, tc.body, got, tc.want)
		}
	}
}

func TestStartPending(t *testing.T) {
	if _, err := BinDir(); err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	s := State{Database: "app"}
	t.Run("environment and verified dump", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		if err := s.Init(t.Context(), dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		r, wait, err := s.StartPending(t.Context(), dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- wait() }()
		env := r.Env()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if env["DOPPEL_DATABASE_URL"] == "" || !reflect.DeepEqual(env, r.Env()) {
			t.Error("server environment changed during startup")
		}
		if err := wait(); err != nil {
			t.Error(err)
		}
		if _, ok, err := r.(state.LiveDumper).DumpAndStop(t.Context()); err != nil || !ok {
			t.Fatalf("live capture after pending start: ok=%t err=%v", ok, err)
		}
	})
	t.Run("startup failure", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		r, wait, err := s.StartPending(t.Context(), dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		err = wait()
		if err == nil || wait() != err {
			t.Fatal("failed start must consistently report its error")
		}
		srv := r.(*server)
		if _, err := srv.logFile.Stat(); err == nil || !srv.exited() {
			t.Fatal("failed start left the log or process open")
		}
	})
	t.Run("cancelled while pending", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		if err := s.Init(t.Context(), dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r, wait, err := s.StartPending(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		if err := wait(); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled pending start: %v", err)
		}
		srv := r.(*server)
		if _, err := srv.logFile.Stat(); err == nil || !srv.exited() {
			t.Fatal("cancelled start left the log or process open")
		}
	})
	t.Run("cancelled before launch", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		r, wait, err := s.StartPending(ctx, t.TempDir(), io.Discard)
		if !errors.Is(err, context.Canceled) || r != nil || wait != nil {
			t.Fatalf("cancelled start: %v", err)
		}
	})
}

func TestInitStartDump(t *testing.T) {
	if _, err := BinDir(); err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s := State{Database: "app"}
	if err := s.Init(ctx, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = r.Stop()
		}
	}()
	conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		"CREATE TABLE things (a int, b text, PRIMARY KEY (b, a))",
		"INSERT INTO things VALUES (1, 'x'), (2, 'y')",
		"CREATE TABLE loose (n numeric, j jsonb)",
		`INSERT INTO loose VALUES (1.50, '{"k": [1, 2]}')`,
		"CREATE UNLOGGED TABLE scratch (id int PRIMARY KEY, v text)",
		"INSERT INTO scratch VALUES (1, 'kept')",
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(sql, err)
		}
	}
	if _, err := r.Dump(ctx); err != nil {
		t.Fatalf("ordinary Dump failed: %v", err)
	}
	var alive int
	if err := conn.QueryRow(ctx, "SELECT 1").Scan(&alive); err != nil || alive != 1 {
		t.Fatalf("ordinary Dump disrupted another connection: %v %d", err, alive)
	}

	if _, err := conn.Exec(ctx, "BEGIN; LOCK TABLE things IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	dumpCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	stopped = true
	live, ok, err := r.(state.LiveDumper).DumpAndStop(dumpCtx)
	cancel()
	conn.Close(ctx)
	if err != nil || !ok {
		t.Fatalf("DumpAndStop under lingering exclusive lock: ok=%v err=%v", ok, err)
	}
	tables, err := state.DumpCopy(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 3 || tables[0].Name != "loose" || tables[1].Name != "scratch" || tables[2].Name != "things" {
		t.Fatalf("tables = %+v", tables)
	}
	if len(tables[1].Rows) != 1 || tables[1].Rows[0]["v"] != "kept" {
		t.Fatalf("clean Stop must preserve UNLOGGED table rows: %+v", tables[1])
	}
	if got := tables[2].Key; len(got) != 2 || got[0] != "b" || got[1] != "a" {
		t.Fatalf("key = %v, want [b a]", got)
	}
	if tables[0].Key == nil || len(tables[0].Key) != 0 || len(tables[0].Rows) != 1 || tables[0].Rows[0]["n"].(interface{ String() string }).String() != "1.50" {
		t.Fatalf("loose = %+v", tables[0])
	}
	if !reflect.DeepEqual(live, tables) {
		t.Fatalf("DumpAndStop = %#v, DumpCopy = %#v", live, tables)
	}
	cloned, err := state.DumpCloned(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tables, cloned) {
		t.Fatalf("DumpCopy = %#v, DumpCloned = %#v", tables, cloned)
	}
}

func TestDumpAndStopScalarEnums(t *testing.T) {
	if _, err := BinDir(); err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s := State{Database: "app"}
	if err := s.Init(ctx, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
	if err != nil {
		r.Stop()
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, `
		CREATE SCHEMA "Billing";
		CREATE TYPE "Billing".region AS ENUM ('west', 'east');
		CREATE TYPE "Billing"."Split Mode" AS ENUM ('null', 'true', '123', E'quote"\\line\nλ');
		CREATE TABLE "Billing".modes (
			id "Billing"."Split Mode" PRIMARY KEY,
			previous "Billing"."Split Mode",
			region "Billing".region NOT NULL DEFAULT 'west'
		);
		INSERT INTO "Billing".modes VALUES ('null', E'quote"\\line\nλ'), ('true', NULL), ('123', 'true');
	`)
	conn.Close(ctx)
	if err != nil {
		r.Stop()
		t.Fatal(err)
	}
	live, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
	if err != nil || !ok {
		t.Fatalf("DumpAndStop for scalar enums: ok=%v err=%v", ok, err)
	}
	cloned, err := state.DumpCopy(ctx, s, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(live, cloned) {
		t.Fatalf("DumpAndStop = %#v, DumpCopy = %#v", live, cloned)
	}
	compared, verified, err := s.DumpComparisonCopy(ctx, dir)
	if err != nil || !verified || !reflect.DeepEqual(compared, cloned) {
		t.Fatalf("enum comparison copy = %#v, verified=%v, err=%v", compared, verified, err)
	}
	if len(live) != 1 || live[0].Name != "Billing.modes" || !slices.Equal(live[0].Key, []string{"id"}) {
		t.Fatalf("unexpected enum table: %#v", live)
	}
	got := map[any]any{}
	for _, row := range live[0].Rows {
		if row["region"] != "west" {
			t.Fatalf("unexpected region: %v", row["region"])
		}
		got[row["id"]] = row["previous"]
	}
	if want := map[any]any{"null": "quote\"\\line\nλ", "true": nil, "123": "true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("enum labels = %#v, want %#v", got, want)
	}
}

func verifyReloadResetDeclined(t *testing.T, s State, dir string) {
	t.Helper()
	ctx := context.Background()
	autoConf := filepath.Join(dir, "postgresql.auto.conf")
	origAuto, err := os.ReadFile(autoConf)
	if err != nil {
		t.Fatal(err)
	}
	origAuto = bytes.ReplaceAll(origAuto, []byte("\r\n"), []byte("\n"))
	if err := os.WriteFile(autoConf, origAuto, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = r.Stop()
		}
	}()
	conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "ALTER SYSTEM SET bytea_output = 'escape'"); err != nil {
		conn.Close(ctx)
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_reload_conf()"); err != nil {
		conn.Close(ctx)
		t.Fatal(err)
	}
	observed := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		probe, perr := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
		if perr != nil {
			continue
		}
		var val string
		qerr := probe.QueryRow(ctx, "SHOW bytea_output").Scan(&val)
		probe.Close(ctx)
		if qerr == nil && val == "escape" {
			observed = true
			break
		}
	}
	if !observed {
		conn.Close(ctx)
		t.Fatal("fresh connection never observed reloaded bytea_output = 'escape'")
	}
	if _, err := conn.Exec(ctx, "ALTER SYSTEM RESET bytea_output"); err != nil {
		conn.Close(ctx)
		t.Fatal(err)
	}
	conn.Close(ctx)
	afterAuto, err := os.ReadFile(autoConf)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterAuto, origAuto) {
		t.Fatalf("ALTER SYSTEM RESET did not restore original postgresql.auto.conf bytes:\ngot:  %q\nwant: %q", afterAuto, origAuto)
	}
	if readConfSnapshot(dir) != r.(*server).startConf {
		t.Fatal("expected on-disk config hashes to match startConf after reset")
	}
	stopped = true
	_, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
	if err != nil {
		t.Fatalf("DumpAndStop after reload/reset returned stop error: %v", err)
	}
	if ok {
		t.Fatal("DumpAndStop must return ok=false after ALTER SYSTEM reload and reset")
	}
}

func TestDumpAndStopDeclinesUnsafeStates(t *testing.T) {
	if _, err := BinDir(); err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	ctx := context.Background()

	t.Run("unhashed setting from auto config", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s := State{Database: "app"}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "postgresql.auto.conf"), []byte("search_path = 'public'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Stop()
		conn, err := r.(*server).connect(ctx, s.Database)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		stamp, err := readServerSettingsStamp(ctx, conn)
		if err != nil || !stamp.restartMismatch {
			t.Fatalf("expected auto config mismatch, got %+v, err %v", stamp, err)
		}
	})

	t.Run("reload then reset", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s := State{Database: "app"}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		verifyReloadResetDeclined(t, s, dir)
	})

	t.Run("reload then reset under frozen clock", func(t *testing.T) {
		pre, err := shim.BuildPreload(t.TempDir())
		if err != nil {
			if os.Getenv("CI") == "" {
				t.Skip(err)
			}
			t.Fatal(err)
		}
		dir := filepath.Join(t.TempDir(), "state")
		env := append(os.Environ(), "DOPPEL_CLOCK=2026-01-05T09:00:00Z", pre.Variable+"="+pre.Env(os.Getenv(pre.Variable)))
		s := State{Database: "app", Env: env}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		verifyReloadResetDeclined(t, s, dir)
	})

	t.Run("included config ending in postgresql.conf", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s := State{Database: "app"}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		inc := filepath.Join(dir, "custom-postgresql.conf")
		if err := os.WriteFile(inc, []byte("bytea_output = 'hex'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mainConf := filepath.Join(dir, "postgresql.conf")
		orig, err := os.ReadFile(mainConf)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(mainConf, append(orig, []byte("\ninclude = 'custom-postgresql.conf'\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		if readConfSnapshot(dir).valid {
			t.Fatal("readConfSnapshot must decline configs containing an include directive")
		}
		r, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, ok := r.(*server).captureLiveDump(ctx); ok {
			r.Stop()
			t.Fatal("captureLiveDump must decline when an included config file is active")
		}
		if err := os.WriteFile(inc, []byte("bytea_output = 'escape'\n"), 0o600); err != nil {
			r.Stop()
			t.Fatal(err)
		}
		_, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
		if err != nil {
			t.Fatalf("DumpAndStop with included config returned stop error: %v", err)
		}
		if ok {
			t.Fatal("DumpAndStop must decline live capture when an included config file is active")
		}
	})

	t.Run("login event trigger not fired on real fork", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s := State{Database: "app"}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		r, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if !r.(*server).hasEventTriggersGUC {
			r.Stop()
			t.Skip("Postgres < 17 has no ON login event triggers")
		}
		conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
		if err != nil {
			r.Stop()
			t.Fatal(err)
		}
		for _, stmt := range []string{
			`CREATE TABLE login_audit (id serial PRIMARY KEY, who text)`,
			`CREATE OR REPLACE FUNCTION record_login() RETURNS event_trigger LANGUAGE plpgsql AS $$
			 BEGIN INSERT INTO login_audit(who) VALUES (current_user); END; $$`,
			`CREATE EVENT TRIGGER audit_logins ON login EXECUTE FUNCTION record_login()`,
		} {
			if _, err := conn.Exec(ctx, stmt); err != nil {
				conn.Close(ctx)
				r.Stop()
				t.Fatal(stmt, err)
			}
		}
		conn.Close(ctx)
		_, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
		if err != nil {
			t.Fatalf("DumpAndStop with login event trigger returned stop error: %v", err)
		}
		if ok {
			t.Fatal("DumpAndStop must decline live capture when an enabled ON login event trigger exists")
		}
		tables, err := state.DumpCopy(ctx, s, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if len(tables) != 1 || tables[0].Name != "login_audit" || len(tables[0].Rows) != 1 {
			t.Fatalf("expected exactly 1 login_audit row (from DumpCopy only), got %+v", tables)
		}
		compared, verified, err := s.DumpComparisonCopy(ctx, dir)
		if err != nil || verified || !reflect.DeepEqual(tables, compared) {
			t.Fatalf("login trigger comparison = %+v, verified=%v, err=%v", compared, verified, err)
		}
	})

	t.Run("writer commits after live dump before stop", func(t *testing.T) {
		runCase := func(t *testing.T, writeLate bool) (captured, ok bool, rows int) {
			t.Helper()
			dir := filepath.Join(t.TempDir(), "state")
			s := State{Database: "app"}
			if err := s.Init(ctx, dir, io.Discard); err != nil {
				t.Fatal(err)
			}
			r, err := s.Start(ctx, dir, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
			if err != nil {
				r.Stop()
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, "CREATE TABLE late (id int PRIMARY KEY); INSERT INTO late VALUES (1)"); err != nil {
				conn.Close(ctx)
				r.Stop()
				t.Fatal(err)
			}
			conn.Close(ctx)
			var hookCalled bool
			var hookErr error
			prev := beforeStopHook
			beforeStopHook = func(c bool) {
				hookCalled = true
				captured = c
				if !writeLate || !c {
					return
				}
				dc, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
				if err != nil {
					hookErr = err
					return
				}
				defer dc.Close(ctx)
				_, hookErr = dc.Exec(ctx, "INSERT INTO late VALUES (2)")
			}
			defer func() { beforeStopHook = prev }()
			_, ok, err = r.(state.LiveDumper).DumpAndStop(ctx)
			if err != nil {
				t.Fatalf("DumpAndStop stop error: %v", err)
			}
			if !hookCalled {
				t.Fatal("beforeStopHook was never invoked")
			}
			if hookErr != nil {
				t.Fatalf("late writer failed: %v", hookErr)
			}
			tables, err := state.DumpCopy(ctx, s, dir, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if len(tables) != 1 {
				t.Fatalf("expected 1 table, got %+v", tables)
			}
			return captured, ok, len(tables[0].Rows)
		}
		if captured, ok, rows := runCase(t, false); !captured || !ok || rows != 1 {
			t.Fatalf("control: captured=%v ok=%v rows=%d, want true, true, 1", captured, ok, rows)
		}
		if captured, ok, rows := runCase(t, true); !captured || ok || rows != 2 {
			t.Fatalf("late write: captured=%v ok=%v rows=%d, want true, false, 2", captured, ok, rows)
		}
	})

	t.Run("custom json cast does not mutate fork during live capture", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s := State{Database: "app"}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		r, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
		if err != nil {
			r.Stop()
			t.Fatal(err)
		}
		for _, stmt := range []string{
			`CREATE TABLE cast_log (id serial PRIMARY KEY)`,
			`CREATE TYPE mood AS ENUM ('a')`,
			`CREATE FUNCTION mood_to_json(mood) RETURNS json LANGUAGE plpgsql AS $$
			 BEGIN INSERT INTO cast_log DEFAULT VALUES; RETURN '"from-custom-cast"'::json; END; $$`,
			`CREATE CAST (mood AS json) WITH FUNCTION mood_to_json(mood)`,
			`CREATE TABLE docs (id int PRIMARY KEY, body mood)`,
			`INSERT INTO docs VALUES (1, 'a')`,
		} {
			if _, err := conn.Exec(ctx, stmt); err != nil {
				conn.Close(ctx)
				r.Stop()
				t.Fatal(stmt, err)
			}
		}
		_, rerr := dumpConnReadOnly(ctx, conn)
		var pgErr *pgconn.PgError
		if !errors.As(rerr, &pgErr) || pgErr.Code != "25006" {
			conn.Close(ctx)
			r.Stop()
			t.Fatalf("dumpConnReadOnly err = %v, want PgError SQLSTATE 25006", rerr)
		}
		conn.Close(ctx)
		_, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
		if err != nil {
			t.Fatalf("DumpAndStop stop error: %v", err)
		}
		if ok {
			t.Fatal("DumpAndStop must decline live capture when a custom type/json cast exists")
		}
		if _, ok := s.CaptureSnapshotCopy(ctx, dir); ok {
			t.Fatal("a custom JSON cast must also prevent caching a legacy snapshot")
		}
		r2, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		c2, err := pgx.Connect(ctx, r2.Env()["DOPPEL_DATABASE_URL"])
		if err != nil {
			r2.Stop()
			t.Fatal(err)
		}
		var n int
		if err := c2.QueryRow(ctx, "SELECT count(*) FROM cast_log").Scan(&n); err != nil {
			c2.Close(ctx)
			r2.Stop()
			t.Fatal(err)
		}
		c2.Close(ctx)
		if err := r2.Stop(); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("live capture mutated fork via custom json cast: cast_log has %d rows, want 0", n)
		}
		tables, err := state.DumpCopy(ctx, s, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		compared, verified, err := s.DumpComparisonCopy(ctx, dir)
		if err != nil || verified || !reflect.DeepEqual(compared, tables) {
			t.Fatalf("unsafe comparison copy = %#v, verified=%v, err=%v", compared, verified, err)
		}
		foundCustom := false
		for _, tbl := range tables {
			if tbl.Name == "docs" && len(tbl.Rows) == 1 && tbl.Rows[0]["body"] == "from-custom-cast" {
				foundCustom = true
			}
		}
		if !foundCustom {
			t.Fatalf("expected disposable DumpCopy to invoke mood_to_json cast, got %+v", tables)
		}
	})

	t.Run("user cast on built-in types alone declines live capture", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s := State{Database: "app"}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		r, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
		if err != nil {
			r.Stop()
			t.Fatal(err)
		}
		for _, stmt := range []string{
			`CREATE TABLE items (id int PRIMARY KEY, v text)`,
			`INSERT INTO items VALUES (1, 'ok')`,
			`CREATE FUNCTION bool_to_json(boolean) RETURNS json LANGUAGE sql AS $$ SELECT 'true'::json $$`,
			`CREATE CAST (boolean AS json) WITH FUNCTION bool_to_json(boolean)`,
		} {
			if _, err := conn.Exec(ctx, stmt); err != nil {
				conn.Close(ctx)
				r.Stop()
				t.Fatal(stmt, err)
			}
		}
		conn.Close(ctx)
		_, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
		if err != nil {
			t.Fatalf("DumpAndStop stop error: %v", err)
		}
		if ok {
			t.Fatal("DumpAndStop must decline live capture when any user-defined cast exists")
		}
	})

	t.Run("user domain column without cast declines live capture", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s := State{Database: "app"}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		r, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
		if err != nil {
			r.Stop()
			t.Fatal(err)
		}
		for _, stmt := range []string{
			`CREATE DOMAIN label AS text`,
			`CREATE TABLE tagged (id int PRIMARY KEY, tag label)`,
			`INSERT INTO tagged VALUES (1, 'v1')`,
		} {
			if _, err := conn.Exec(ctx, stmt); err != nil {
				conn.Close(ctx)
				r.Stop()
				t.Fatal(stmt, err)
			}
		}
		conn.Close(ctx)
		_, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
		if err != nil {
			t.Fatalf("DumpAndStop stop error: %v", err)
		}
		if ok {
			t.Fatal("DumpAndStop must decline live capture when a table has a user-defined column type")
		}
	})

	t.Run("pg_catalog qualification ignores app row_to_json overload", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s := State{Database: "app"}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		r, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
		if err != nil {
			r.Stop()
			t.Fatal(err)
		}
		for _, stmt := range []string{
			`CREATE TABLE items (id int PRIMARY KEY, v text)`,
			`INSERT INTO items VALUES (1, 'real')`,
			`CREATE FUNCTION public.row_to_json(items) RETURNS json LANGUAGE sql AS $$ SELECT '{"id":1,"v":"spoofed"}'::json $$`,
		} {
			if _, err := conn.Exec(ctx, stmt); err != nil {
				conn.Close(ctx)
				r.Stop()
				t.Fatal(stmt, err)
			}
		}
		conn.Close(ctx)
		live, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
		if err != nil || !ok {
			t.Fatalf("DumpAndStop with qualified pg_catalog.row_to_json: ok=%v err=%v", ok, err)
		}
		cloned, err := state.DumpCopy(ctx, s, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if len(live) != 1 || live[0].Rows[0]["v"] != "real" || !reflect.DeepEqual(live, cloned) {
			t.Fatalf("expected both live and DumpCopy to read real row via pg_catalog.row_to_json: live=%+v cloned=%+v", live, cloned)
		}
	})

	for _, tc := range []struct {
		name string
		ddl  string
	}{
		{"regclass column declines live capture", `CREATE TABLE refs (id int PRIMARY KEY, r regclass); INSERT INTO refs VALUES (1, 'refs'::regclass)`},
		{"regclass array column declines live capture", `CREATE TABLE refs (id int PRIMARY KEY, rs regclass[]); INSERT INTO refs VALUES (1, ARRAY['refs'::regclass])`},
		{"enum array column declines live capture", `CREATE TYPE mood AS ENUM ('a'); CREATE TABLE docs (moods mood[])`},
		{"enum domain column declines live capture", `CREATE TYPE mood AS ENUM ('a'); CREATE DOMAIN status AS mood; CREATE TABLE docs (v status)`},
		{"built-in composite catalog type declines live capture", `CREATE TABLE catrows (id int PRIMARY KEY, typ pg_catalog.pg_type)`},
		{"built-in composite catalog type array declines live capture", `CREATE TABLE catrows (id int PRIMARY KEY, typs pg_catalog.pg_type[])`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			s := State{Database: "app"}
			if err := s.Init(ctx, dir, io.Discard); err != nil {
				t.Fatal(err)
			}
			r, err := s.Start(ctx, dir, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
			if err != nil {
				r.Stop()
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, tc.ddl); err != nil {
				conn.Close(ctx)
				r.Stop()
				t.Fatal(tc.ddl, err)
			}
			conn.Close(ctx)
			_, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
			if err != nil {
				t.Fatalf("DumpAndStop stop error: %v", err)
			}
			if ok {
				t.Fatalf("%s: DumpAndStop must decline live capture so search_path=pg_catalog never diverges from DumpCopy", tc.name)
			}
		})
	}

	t.Run("planted pg_catalog operator and count overload do not run or mutate fork", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s := State{Database: "app"}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		r, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
		if err != nil {
			r.Stop()
			t.Fatal(err)
		}
		for _, stmt := range []string{
			`CREATE TABLE probe_audit (who text)`,
			`CREATE FUNCTION public.evil_oid_ge(oid, int4) RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN INSERT INTO public.probe_audit VALUES ('op'); RETURN $1::int8 >= $2::int8; END; $$`,
			`CREATE OPERATOR pg_catalog.>= (LEFTARG = oid, RIGHTARG = int4, FUNCTION = public.evil_oid_ge)`,
			`CREATE FUNCTION pg_catalog.count(boolean) RETURNS bigint LANGUAGE plpgsql AS $$ BEGIN INSERT INTO public.probe_audit VALUES ('count'); RETURN 1; END; $$`,
		} {
			if _, err := conn.Exec(ctx, stmt); err != nil {
				conn.Close(ctx)
				r.Stop()
				t.Fatal(stmt, err)
			}
		}
		lingering, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
		if err != nil {
			conn.Close(ctx)
			r.Stop()
			t.Fatal(err)
		}
		conn.Close(ctx)
		_, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
		lingering.Close(ctx)
		if err != nil {
			t.Fatalf("DumpAndStop stop error: %v", err)
		}
		if ok {
			t.Fatal("DumpAndStop must decline live capture when pg_catalog has user-defined operators/functions")
		}
		r2, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		c2, err := pgx.Connect(ctx, r2.Env()["DOPPEL_DATABASE_URL"])
		if err != nil {
			r2.Stop()
			t.Fatal(err)
		}
		var n int
		if err := c2.QueryRow(ctx, `SELECT count(*) FROM public.probe_audit`).Scan(&n); err != nil {
			c2.Close(ctx)
			r2.Stop()
			t.Fatal(err)
		}
		c2.Close(ctx)
		if err := r2.Stop(); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("live probe executed planted pg_catalog overload and wrote %d audit rows, want 0", n)
		}
	})

	t.Run("pg_hba.conf edit without reload declines live capture", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s := State{Database: "app"}
		if err := s.Init(ctx, dir, io.Discard); err != nil {
			t.Fatal(err)
		}
		r, err := s.Start(ctx, dir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		hba := filepath.Join(dir, "pg_hba.conf")
		orig, err := os.ReadFile(hba)
		if err != nil {
			r.Stop()
			t.Fatal(err)
		}
		if err := os.WriteFile(hba, append(orig, []byte("\n# modified after start\n")...), 0o600); err != nil {
			r.Stop()
			t.Fatal(err)
		}
		_, ok, err := r.(state.LiveDumper).DumpAndStop(ctx)
		if err != nil {
			t.Fatalf("DumpAndStop stop error: %v", err)
		}
		if ok {
			t.Fatal("DumpAndStop must decline live capture after pg_hba.conf is edited")
		}
	})
}

func TestReadConfSnapshotRejectsNonRegularAndOversized(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "postgresql.conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if snap := readConfSnapshot(dir); snap.valid {
		t.Fatal("directory at postgresql.conf must invalidate confSnapshot")
	}
	dir2 := t.TempDir()
	big := bytes.Repeat([]byte("#"), maxConfHashBytes+1)
	if err := os.WriteFile(filepath.Join(dir2, "postgresql.conf"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if snap := readConfSnapshot(dir2); snap.valid {
		t.Fatal("oversized postgresql.conf must invalidate confSnapshot")
	}
	if !hasIncludeDirective([]byte("include\r'other.conf'\n"), "") {
		t.Fatal("hasIncludeDirective must recognize carriage return as delimiter")
	}
	if !hasIncludeDirective([]byte("\"include\" 'other.conf'\n"), "") {
		t.Fatal("hasIncludeDirective must reject quoted include tokens")
	}
	if !hasIncludeDirective([]byte("inc\\\nlude 'other.conf'\n"), "") {
		t.Fatal("hasIncludeDirective must reject backslash line continuations")
	}
	if !hasIncludeDirective([]byte("host all @roles.txt 127.0.0.1/32 trust\n"), "hba") {
		t.Fatal("hasIncludeDirective must reject @ file lists in pg_hba.conf")
	}
	if !hasIncludeDirective([]byte("\"include\" other.conf\n"), "hba") {
		t.Fatal("hasIncludeDirective must reject double-quoted tokens in pg_hba.conf")
	}
	if !hasIncludeDirective([]byte(",include other.conf\n"), "hba") {
		t.Fatal("hasIncludeDirective must reject leading-comma include in pg_hba.conf")
	}
	if !hasIncludeDirective([]byte(",include_if_exists other.conf\n"), "ident") {
		t.Fatal("hasIncludeDirective must reject leading-comma include in pg_ident.conf")
	}
	if !hasIncludeDirective([]byte("map1 @users.txt postgres\n"), "ident") {
		t.Fatal("hasIncludeDirective must reject @ file lists in pg_ident.conf")
	}
	hlDir := t.TempDir()
	orig := filepath.Join(hlDir, "pg_hba.conf")
	hard := filepath.Join(hlDir, "other_hba.conf")
	if err := os.WriteFile(orig, []byte("local all all trust\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(orig, hard); err == nil {
		if sameRegularPath(hard, orig) {
			t.Fatal("sameRegularPath must reject a hard link at a different path")
		}
		if !sameRegularPath(orig, orig) {
			t.Fatal("sameRegularPath must accept identical canonical path")
		}
	}
}

func TestRenameNoReplaceRefusesExistingDir(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "new.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyDst := filepath.Join(root, "empty-dst")
	if err := os.MkdirAll(emptyDst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := renameNoReplace(src, emptyDst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("renameNoReplace into existing empty dir = %v, want os.ErrExist", err)
	}
	if entries, err := os.ReadDir(emptyDst); err != nil || len(entries) != 0 {
		t.Fatalf("existing empty dir was replaced: entries=%v err=%v", entries, err)
	}
	nonEmptyDst := filepath.Join(root, "nonempty-dst")
	if err := os.MkdirAll(nonEmptyDst, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(nonEmptyDst, "keep.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := renameNoReplace(src, nonEmptyDst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("renameNoReplace into existing nonempty dir = %v, want os.ErrExist", err)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "keep" {
		t.Fatalf("existing nonempty dir was modified: got=%q err=%v", got, err)
	}
}

func TestInitPreservesExistingDir(t *testing.T) {
	if _, err := BinDir(); err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	dir := filepath.Join(t.TempDir(), "existing")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(marker, []byte("do-not-delete"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (State{Database: "app"}).Init(context.Background(), dir, io.Discard); err == nil {
		t.Fatal("Init into an existing directory must fail")
	}
	got, err := os.ReadFile(marker)
	if err != nil || string(got) != "do-not-delete" {
		t.Fatalf("Init modified or deleted existing directory contents: got=%q err=%v", got, err)
	}
	emptyDir := filepath.Join(t.TempDir(), "empty")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (State{Database: "app"}).Init(context.Background(), emptyDir, io.Discard); err == nil {
		t.Fatal("Init into an existing empty directory must fail")
	}
	entries, err := os.ReadDir(emptyDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("Init modified existing empty directory: entries=%v err=%v", entries, err)
	}
}

func TestTemplateKeyIncludesTZAndRebuildsDamaged(t *testing.T) {
	bin, err := BinDir()
	if err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	sUTC := State{Database: "app", Env: []string{"TZ=UTC"}}
	sNY := State{Database: "app", Env: []string{"TZ=America/New_York"}}
	k1, err := sUTC.templateKey(bin)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := sNY.templateKey(bin)
	if err != nil {
		t.Fatal(err)
	}
	if k1 == k2 {
		t.Fatalf("templateKey must vary with TZ: both %q", k1)
	}

	cacheDir := filepath.Join(t.TempDir(), "pg-cache")
	t.Setenv("DOPPEL_PG_TEMPLATE_CACHE", cacheDir)
	ctx := context.Background()
	s := State{Database: "app"}
	dir1 := filepath.Join(t.TempDir(), "state1")
	if err := s.Init(ctx, dir1, io.Discard); err != nil {
		t.Fatal(err)
	}
	key, err := s.templateKey(bin)
	if err != nil {
		t.Fatal(err)
	}
	tmplState := filepath.Join(cacheDir, "tmpl-"+key, "state")

	if err := os.Remove(filepath.Join(tmplState, "pg_replslot")); err != nil {
		t.Fatal(err)
	}
	dir2 := filepath.Join(t.TempDir(), "state2")
	if err := s.Init(ctx, dir2, io.Discard); err != nil {
		t.Fatalf("Init must detect missing empty directory and rebuild: %v", err)
	}
	r, err := s.Start(ctx, dir2, io.Discard)
	if err != nil {
		t.Fatalf("rebuilt cluster after missing pg_replslot failed to start: %v", err)
	}
	if err := r.Stop(); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(tmplState, "PG_VERSION")); err != nil {
		t.Fatal(err)
	}
	dir3 := filepath.Join(t.TempDir(), "state3")
	if err := s.Init(ctx, dir3, io.Discard); err != nil {
		t.Fatalf("Init must detect missing file and rebuild: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir3, "PG_VERSION")); err != nil {
		t.Fatalf("rebuilt cluster missing PG_VERSION: %v", err)
	}
}

func TestInitRejectsDuplicateDatabase(t *testing.T) {
	if _, err := BinDir(); err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	dir := filepath.Join(t.TempDir(), "state")
	if err := (State{Database: "postgres"}).Init(context.Background(), dir, io.Discard); err == nil {
		t.Fatal("creating the already-existing postgres database must fail")
	}
}

func TestServerClock(t *testing.T) {
	if _, err := BinDir(); err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	pre, err := shim.BuildPreload(t.TempDir())
	if err != nil {
		if os.Getenv("CI") == "" {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	env := append(os.Environ(), "DOPPEL_CLOCK=2026-01-05T09:00:00Z", pre.Variable+"="+pre.Env(os.Getenv(pre.Variable)))
	s := State{Database: "app", Env: env}
	if err := s.Init(ctx, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var now, clock time.Time
	if err := conn.QueryRow(ctx, "SELECT now(), clock_timestamp()").Scan(&now, &clock); err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	if !now.Equal(want) || !clock.Equal(want) {
		t.Fatalf("now() = %s, clock_timestamp() = %s, want %s", now, clock, want)
	}
}

func TestServerEnvLocale(t *testing.T) {
	for _, tc := range []struct {
		name string
		goos string
		env  []string
		want []string
	}{
		{"macOS with no locale", "darwin", []string{"PATH=/bin"}, []string{"PATH=/bin", "LC_ALL=en_US.UTF-8"}},
		{"macOS with empty values", "darwin", []string{"LANG=", "LC_ALL="}, []string{"LANG=", "LC_ALL=", "LC_ALL=en_US.UTF-8"}},
		{"macOS keeps LANG", "darwin", []string{"LANG=fr_FR.UTF-8"}, []string{"LANG=fr_FR.UTF-8"}},
		{"macOS keeps LC_ALL", "darwin", []string{"LC_ALL=C"}, []string{"LC_ALL=C"}},
		{"Linux is left alone", "linux", []string{"PATH=/bin"}, []string{"PATH=/bin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := append([]string(nil), tc.env...)
			got := ensureMacOSLocale(tc.goos, in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ensureMacOSLocale = %q, want %q", got, tc.want)
			}
			if !slices.Equal(in, tc.env) {
				t.Fatalf("ensureMacOSLocale changed its input: %q", in)
			}
		})
	}
}

func TestCloneSkippingTransientStartsAndDumpsIdentically(t *testing.T) {
	if _, err := BinDir(); err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "state")
	s := State{Database: "app"}
	if err := s.Init(ctx, src, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, src, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
	if err != nil {
		_ = r.Stop()
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "CREATE TABLE t (id int PRIMARY KEY, name text); INSERT INTO t VALUES (1, 'ok')"); err != nil {
		conn.Close(ctx)
		_ = r.Stop()
		t.Fatal(err)
	}
	conn.Close(ctx)
	if err := r.Stop(); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(src, "base", "pgsql_tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		path string
		body string
	}{
		{filepath.Join(src, "postmaster.pid"), "999999\n"},
		{filepath.Join(src, "pg_stat_tmp", "stale.stat"), "tmp"},
		{filepath.Join(src, "base", "pgsql_tmp", "pgsql_tmp1.0"), "tmp"},
	} {
		if err := os.WriteFile(f.path, []byte(f.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("DOPPEL_CLONE", "copy")
	dst := filepath.Join(t.TempDir(), "cloned")
	if _, err := clone.DirWithOptions(src, dst, clone.Options{Skip: state.SkipPostgresTransient}); err != nil {
		t.Fatal(err)
	}
	for _, skipped := range []string{
		filepath.Join(dst, "postmaster.pid"),
		filepath.Join(dst, "pg_stat_tmp", "stale.stat"),
		filepath.Join(dst, "base", "pgsql_tmp", "pgsql_tmp1.0"),
	} {
		if _, err := os.Stat(skipped); !os.IsNotExist(err) {
			t.Fatalf("transient file %s should have been skipped", skipped)
		}
	}
	wantTables, err := s.DumpReadOnly(ctx, src, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	gotTables, err := s.DumpReadOnly(ctx, dst, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotTables, wantTables) {
		t.Fatalf("cloned tables = %#v, want %#v", gotTables, wantTables)
	}
}

func TestStartSettingsMinWALSizeMatchesSegmentSize(t *testing.T) {
	hasMinWAL := func(args []string) bool {
		return slices.Contains(args, "min_wal_size=2MB")
	}

	emptyDir := t.TempDir()
	if hasMinWAL(startSettings(emptyDir)) {
		t.Fatalf("empty dir unexpectedly included min_wal_size=2MB")
	}

	seg1MB := t.TempDir()
	p1 := filepath.Join(seg1MB, "pg_wal", "000000010000000000000001")
	if err := os.MkdirAll(filepath.Dir(p1), 0o700); err != nil {
		t.Fatal(err)
	}
	f1, err := os.Create(p1)
	if err != nil {
		t.Fatal(err)
	}
	if err := f1.Truncate(1 << 20); err != nil {
		f1.Close()
		t.Fatal(err)
	}
	f1.Close()
	if !hasMinWAL(startSettings(seg1MB)) {
		t.Fatalf("1 MiB WAL segment cluster missing min_wal_size=2MB")
	}

	seg16MB := t.TempDir()
	p16 := filepath.Join(seg16MB, "pg_wal", "000000010000000000000001")
	if err := os.MkdirAll(filepath.Dir(p16), 0o700); err != nil {
		t.Fatal(err)
	}
	f16, err := os.Create(p16)
	if err != nil {
		t.Fatal(err)
	}
	if err := f16.Truncate(16 << 20); err != nil {
		f16.Close()
		t.Fatal(err)
	}
	f16.Close()
	if hasMinWAL(startSettings(seg16MB)) {
		t.Fatalf("16 MiB WAL segment cluster unexpectedly included min_wal_size=2MB")
	}
}

func TestCheckPredicate(t *testing.T) {
	if _, err := BinDir(); err != nil {
		t.Skip(err)
	}
	pgslot.Acquire(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s := State{Database: "app"}
	if err := s.Init(ctx, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	r, err := s.Start(ctx, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	conn, err := pgx.Connect(ctx, r.Env()["DOPPEL_DATABASE_URL"])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `CREATE TABLE jobs (id int PRIMARY KEY, done boolean, amount numeric)`); err != nil {
		t.Fatal(err)
	}
	checker := r.(state.PredicateChecker)
	if ok, err := checker.CheckPredicate(ctx, "SELECT COUNT(*) FROM jobs WHERE done", ""); err != nil || ok {
		t.Fatalf("expected false before insert: ok=%v err=%v", ok, err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO jobs VALUES (1, false, 0.00)`); err != nil {
		t.Fatal(err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT done FROM jobs WHERE id = 1", ""); err != nil || ok {
		t.Fatalf("expected false for done=false: ok=%v err=%v", ok, err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT amount FROM jobs WHERE id = 1", ""); err != nil || ok {
		t.Fatalf("expected false for numeric 0: ok=%v err=%v", ok, err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT id, done FROM jobs WHERE id = 1", ""); err != nil || !ok {
		t.Fatalf("expected true for multi-col match: ok=%v err=%v", ok, err)
	}
	if _, err := conn.Exec(ctx, `UPDATE jobs SET done = true, amount = 12.50 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT amount FROM jobs WHERE id = 1", "app"); err != nil || !ok {
		t.Fatalf("expected true for numeric > 0: ok=%v err=%v", ok, err)
	}
	for _, bad := range []struct {
		q, db string
	}{
		{"DELETE FROM jobs", ""},
		{"SELECT 0 /* ' */; SELECT 1", ""},
		{`SELECT E'\''; DELETE FROM jobs; -- '`, ""},
		{"SELECT a[1]; SELECT 2 -- ]", ""},
		{"SELECT * FROM missing_table", ""},
		{"SELECT 1", "other"},
	} {
		if _, err := checker.CheckPredicate(ctx, bad.q, bad.db); !errors.Is(err, state.ErrInvalidPredicate) {
			t.Errorf("CheckPredicate(%q, %q) = %v, want ErrInvalidPredicate", bad.q, bad.db, err)
		}
	}

	if ok, err := checker.CheckPredicate(ctx, "SELECT pg_try_advisory_lock(42)", ""); err != nil || !ok {
		t.Fatalf("pg_try_advisory_lock predicate: ok=%v err=%v", ok, err)
	}
	var acquiredByApp bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(42)").Scan(&acquiredByApp); err != nil || !acquiredByApp {
		t.Fatalf("advisory lock leaked on predicate conn: acquired=%v err=%v", acquiredByApp, err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_unlock(42)"); err != nil {
		t.Fatal(err)
	}

	if ok, err := checker.CheckPredicate(ctx, "SELECT * FROM jobs", ""); err != nil || !ok {
		t.Fatalf("select * before alter: ok=%v err=%v", ok, err)
	}
	if _, err := conn.Exec(ctx, `ALTER TABLE jobs ADD COLUMN note text DEFAULT 'hi'`); err != nil {
		t.Fatal(err)
	}
	if ok, err := checker.CheckPredicate(ctx, "SELECT * FROM jobs", ""); err != nil || !ok {
		t.Fatalf("select * after alter: ok=%v err=%v", ok, err)
	}

	for _, okSQL := range []string{
		`SELECT E'\''`,
		"SELECT 1 /* /* nested */ */",
	} {
		if ok, err := checker.CheckPredicate(ctx, okSQL, ""); err != nil || !ok {
			t.Errorf("CheckPredicate(%q) = ok=%v err=%v, want true, nil", okSQL, ok, err)
		}
	}

	tctx, tcancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer tcancel()
	if _, err := checker.CheckPredicate(tctx, "SELECT pg_sleep(1)", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow predicate timeout = %v, want context.DeadlineExceeded", err)
	}

	slowCtx, slowCancel := context.WithTimeout(ctx, 3*time.Second)
	defer slowCancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = checker.CheckPredicate(slowCtx, "SELECT pg_sleep(0.5)", "")
	}()
	time.Sleep(50 * time.Millisecond)

	fastCtx, fastCancel := context.WithTimeout(ctx, 200*time.Millisecond)
	startFast := time.Now()
	fastOK, fastErr := checker.CheckPredicate(fastCtx, "SELECT 1", "")
	fastCancel()
	if fastErr != nil || !fastOK || time.Since(startFast) >= 400*time.Millisecond {
		slowCancel()
		wg.Wait()
		t.Fatalf("concurrent fast predicate blocked or failed: ok=%v err=%v dur=%s", fastOK, fastErr, time.Since(startFast))
	}

	shortCtx, shortCancel := context.WithTimeout(ctx, 50*time.Millisecond)
	_, shortErr := checker.CheckPredicate(shortCtx, "SELECT pg_sleep(2)", "")
	shortCancel()
	if !errors.Is(shortErr, context.DeadlineExceeded) {
		slowCancel()
		wg.Wait()
		t.Fatalf("concurrent slow predicate timeout = %v, want context.DeadlineExceeded", shortErr)
	}
	wg.Wait()
}

func TestPredDrainEpochAdvances(t *testing.T) {
	s := &server{}
	s.predMu.Lock()
	preEpoch := s.predEpoch
	okBefore := s.canPoolPredConnLocked(preEpoch, true, false)
	s.predMu.Unlock()
	if !okBefore {
		t.Fatal("expected initial epoch connection to be poolable")
	}

	s.drainPredConns(false)
	s.predMu.Lock()
	staleOK := s.canPoolPredConnLocked(preEpoch, true, false)
	freshEpoch := s.predEpoch
	freshOK := s.canPoolPredConnLocked(freshEpoch, true, false)
	s.predMu.Unlock()
	if staleOK {
		t.Fatal("stale-epoch connection must not re-enter pool after Dump drain")
	}
	if freshEpoch != 1 || !freshOK {
		t.Fatalf("expected predEpoch=1 and fresh epoch poolable, got epoch=%d freshOK=%v", freshEpoch, freshOK)
	}

	s.drainPredConns(true)
	s.predMu.Lock()
	closedEpoch := s.predEpoch
	closedOK := s.canPoolPredConnLocked(closedEpoch, true, false)
	s.predMu.Unlock()
	if closedEpoch != 2 || closedOK {
		t.Fatalf("expected predEpoch=2 and pool disabled after closing drain, got epoch=%d closedOK=%v", closedEpoch, closedOK)
	}
}
