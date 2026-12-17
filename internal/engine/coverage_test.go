package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/httpfake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mail"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/stripe"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/fakerig"
)

func TestBuildCoverageAndNormalization(t *testing.T) {
	calls := []record.Call{
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/v1/health", Status: 200},
		{Service: "app", Kind: record.Response, Method: "POST", Path: "/users", Status: 201, Response: map[string]any{"id": "user-alpha"}},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/users/user-alpha", Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/users/42", Status: 404},
		{Service: "app", Kind: record.Response, Method: "POST", Path: "/bookings/ab006a5d-5cd2-4c16-acff-272932a0abb4/pay", Status: 200},
		{Service: "stripe", Kind: record.Request, Method: "POST", Path: "/v1/payment_intents/pi_doppel00000000000001/confirm", Status: 200},
		{Service: "stripe", Kind: record.Webhook, Method: "POST", Path: "/webhooks/stripe", Status: 200},
		{Service: "sms", Kind: record.Request, Method: "POST", Path: "/2010-04-01/Accounts/AC000000000000000000000000000001/Messages.json", Status: 201},
		{Service: "s3", Kind: record.Request, Method: "PUT", Path: "/invoices/ab006a5d-5cd2-4c16-acff-272932a0abb4.txt", Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/reports/42.csv", Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/reports/42.json", Status: 200},
		{Service: "blocked", Kind: record.Request, Method: "CONNECT", Host: "evil.test:443", Status: 502},
	}
	before := []state.Table{
		{Name: "users", Key: []string{"id"}, Rows: []state.Row{}},
		{Name: "rooms", Key: []string{"id"}, Rows: []state.Row{{"id": json.Number("1")}}},
		{Name: "bookings", Key: []string{"id"}, Rows: []state.Row{
			{"id": "b1", "status": "pending"},
			{"id": "b2", "status": "old"},
		}},
	}
	after := []state.Table{
		{Name: "users", Key: []string{"id"}, Rows: []state.Row{{"id": "user-alpha"}}},
		{Name: "rooms", Key: []string{"id"}, Rows: []state.Row{{"id": json.Number("1")}}},
		{Name: "bookings", Key: []string{"id"}, Rows: []state.Row{
			{"id": "b1", "status": "paid"},
		}},
	}
	cov := BuildCoverage(calls, []string{"mail", "s3", "slack", "sms", "stripe"}, before, after, true, true)
	if !cov.TablesObserved {
		t.Fatal("expected TablesObserved=true")
	}
	wantEndpoints := []EndpointCoverage{
		{Method: "POST", Path: "/bookings/:id/pay", Count: 1, Statuses: []int{200}},
		{Method: "GET", Path: "/reports/:id.csv", Count: 1, Statuses: []int{200}},
		{Method: "GET", Path: "/reports/:id.json", Count: 1, Statuses: []int{200}},
		{Method: "POST", Path: "/users", Count: 1, Statuses: []int{201}},
		{Method: "GET", Path: "/users/:id", Count: 2, Statuses: []int{200, 404}},
		{Method: "GET", Path: "/v1/health", Count: 1, Statuses: []int{200}},
	}
	if !reflect.DeepEqual(cov.Endpoints, wantEndpoints) {
		t.Fatalf("endpoints:\ngot  %+v\nwant %+v", cov.Endpoints, wantEndpoints)
	}
	wantTables := []TableCoverage{
		{Name: "bookings", Inserts: 0, Updates: 1, Deletes: 1},
		{Name: "users", Inserts: 1, Updates: 0, Deletes: 0},
	}
	if !reflect.DeepEqual(cov.Tables, wantTables) {
		t.Fatalf("tables:\ngot  %+v\nwant %+v", cov.Tables, wantTables)
	}
	if !reflect.DeepEqual(cov.UntouchedTables, []string{"rooms"}) {
		t.Fatalf("untouched_tables: %v", cov.UntouchedTables)
	}
	wantFakes := []FakeCoverage{
		{Name: "s3", Requests: 1, Webhooks: 0, Operations: []string{"PUT /invoices/:id.txt"}},
		{Name: "sms", Requests: 1, Webhooks: 0, Operations: []string{"POST /2010-04-01/Accounts/:id/Messages.json"}},
		{Name: "stripe", Requests: 1, Webhooks: 1, Operations: []string{"POST /v1/payment_intents/:id/confirm", "webhook POST /webhooks/stripe"}},
	}
	if !reflect.DeepEqual(cov.Fakes, wantFakes) {
		t.Fatalf("fakes:\ngot  %+v\nwant %+v", cov.Fakes, wantFakes)
	}
	if !reflect.DeepEqual(cov.UnusedFakes, []string{"mail", "slack"}) {
		t.Fatalf("unused_fakes: %v", cov.UnusedFakes)
	}
}

func TestMergeCoverage(t *testing.T) {
	a := &Coverage{
		Endpoints:       []EndpointCoverage{{Method: "GET", Path: "/health", Count: 1, Statuses: []int{200}}},
		Tables:          []TableCoverage{{Name: "users", Inserts: 1}},
		UntouchedTables: []string{"rooms", "bookings"},
		TablesObserved:  true,
		Fakes:           []FakeCoverage{{Name: "stripe", Requests: 1, Operations: []string{"POST /v1/charges"}}},
		UnusedFakes:     []string{"mail", "slack"},
	}
	b := &Coverage{
		Endpoints:       []EndpointCoverage{{Method: "GET", Path: "/health", Count: 2, Statuses: []int{200, 503}}},
		Tables:          []TableCoverage{{Name: "bookings", Updates: 1}, {Name: "users", Inserts: 1}},
		UntouchedTables: []string{"rooms"},
		TablesObserved:  true,
		Fakes:           []FakeCoverage{{Name: "mail", Requests: 1, Operations: []string{"POST /emails"}}},
		UnusedFakes:     []string{"slack", "stripe"},
	}
	merged := MergeCoverage(a, b)
	if merged == nil || merged.Empty() {
		t.Fatalf("unexpected nil/empty merged coverage: %+v", merged)
	}
	if merged.Incomplete {
		t.Fatalf("expected Incomplete=false when all scenarios produced coverage")
	}
	if len(merged.Endpoints) != 1 || merged.Endpoints[0].Count != 3 || !reflect.DeepEqual(merged.Endpoints[0].Statuses, []int{200, 503}) {
		t.Fatalf("merged endpoints: %+v", merged.Endpoints)
	}
	if !reflect.DeepEqual(merged.Tables, []TableCoverage{{Name: "bookings", Updates: 1}, {Name: "users", Inserts: 2}}) {
		t.Fatalf("merged tables: %+v", merged.Tables)
	}
	if !reflect.DeepEqual(merged.UntouchedTables, []string{"rooms"}) {
		t.Fatalf("merged untouched_tables: %v", merged.UntouchedTables)
	}
	if !reflect.DeepEqual(merged.UnusedFakes, []string{"slack"}) {
		t.Fatalf("merged unused_fakes: %v", merged.UnusedFakes)
	}
	if !merged.TablesObserved {
		t.Fatal("expected merged TablesObserved=true when all non-nil inputs observed tables")
	}
	incomplete := MergeCoverage(a, b, nil)
	if incomplete == nil || !incomplete.Incomplete || incomplete.TablesObserved {
		t.Fatalf("expected Incomplete=true and TablesObserved=false when nil scenario included: %+v", incomplete)
	}
	if len(incomplete.Endpoints) != 1 || incomplete.Endpoints[0].Count != 3 || len(incomplete.Fakes) != 2 {
		t.Fatalf("expected incomplete merge to retain endpoints and exercised fakes: %+v", incomplete)
	}
	if len(incomplete.Tables) != 0 || len(incomplete.UntouchedTables) != 0 || len(incomplete.UnusedFakes) != 0 {
		t.Fatalf("expected empty tables/untouched/unused_fakes on incomplete merge: %+v", incomplete)
	}
	if MergeCoverage(nil, nil) != nil {
		t.Fatal("expected nil when all inputs are nil")
	}
}

func TestCoverageEdgeCasesAndNonNilJSON(t *testing.T) {
	preseeded := []record.Call{
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/users/user-alpha", Status: 200, Response: map[string]any{"id": "user-alpha"}},
		{Service: "app", Kind: record.Response, Method: "PATCH", Path: "/users/user-alpha", Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/admin", Status: 200, Response: map[string]any{"role_id": "admin"}},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/books", Status: 200, Response: map[string]any{"category_id": "books"}},
		{Service: "app", Kind: record.Response, Method: "POST", Path: "/oauth2/v4/token", Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/v1beta1/items", Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/robots2.txt", Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/base64/encode", Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/sha256/hash", Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/covid19/stats", Status: 200},
	}
	cov := BuildCoverage(preseeded, nil, nil, []state.Table{{Name: "users", Key: []string{"id"}, Rows: []state.Row{{"id": "1"}}}}, true, true)
	if !cov.TablesObserved {
		t.Fatal("expected TablesObserved=true on 0-table -> 1-table transition")
	}
	if len(cov.Tables) != 1 || cov.Tables[0].Name != "users" || cov.Tables[0].Inserts != 1 {
		t.Fatalf("expected users +1 insert from empty baseline, got %+v", cov.Tables)
	}
	gotPaths := map[string]int{}
	for _, ep := range cov.Endpoints {
		gotPaths[ep.Method+" "+ep.Path] = ep.Count
	}
	for _, want := range []string{
		"GET /users/:id",
		"PATCH /users/:id",
		"GET /admin",
		"GET /books",
		"POST /oauth2/v4/token",
		"GET /v1beta1/items",
		"GET /robots2.txt",
		"GET /base64/encode",
		"GET /sha256/hash",
		"GET /covid19/stats",
	} {
		if gotPaths[want] != 1 {
			t.Fatalf("expected endpoint %q count=1, got map=%v", want, gotPaths)
		}
	}

	unobserved := BuildCoverage(nil, []string{"stripe", "mail"}, nil, nil, false, false)
	if unobserved.TablesObserved {
		t.Fatal("expected TablesObserved=false when dumps unavailable")
	}
	if len(unobserved.UnusedFakes) != 0 {
		t.Fatalf("expected UnusedFakes withheld when callsOK=false, got %v", unobserved.UnusedFakes)
	}
	if unobserved.Empty() {
		t.Fatal("unobserved table state should make Empty()=false so CLI surfaces unavailable")
	}

	mergedEmpty := MergeCoverage(
		&Coverage{Tables: []TableCoverage{{Name: "users", Inserts: 1}}, UntouchedTables: []string{"rooms"}, TablesObserved: true, Fakes: []FakeCoverage{{Name: "stripe", Requests: 1}}, UnusedFakes: []string{"mail"}},
		&Coverage{Tables: []TableCoverage{{Name: "rooms", Updates: 1}}, UntouchedTables: []string{"users"}, TablesObserved: true, Fakes: []FakeCoverage{{Name: "mail", Requests: 1}}, UnusedFakes: []string{"stripe"}},
	)
	raw, err := json.Marshal(mergedEmpty)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `:null`) {
		t.Fatalf("MergeCoverage serialized empty slices as null:\n%s", raw)
	}
	if !slices.Equal(mergedEmpty.UntouchedTables, []string{}) || !slices.Equal(mergedEmpty.UnusedFakes, []string{}) {
		t.Fatalf("expected empty non-nil slices, got untouched=%#v unused=%#v", mergedEmpty.UntouchedTables, mergedEmpty.UnusedFakes)
	}

	mixed := MergeCoverage(
		&Coverage{Tables: []TableCoverage{{Name: "users", Inserts: 1}}, UntouchedTables: []string{"rooms"}, TablesObserved: true},
		&Coverage{TablesObserved: false},
	)
	if mixed.TablesObserved {
		t.Fatal("expected mixed merged TablesObserved=false")
	}
	if len(mixed.Tables) != 0 || len(mixed.UntouchedTables) != 0 {
		t.Fatalf("expected empty Tables/UntouchedTables when TablesObserved=false, got tables=%+v untouched=%+v", mixed.Tables, mixed.UntouchedTables)
	}

	escapedCalls := []record.Call{
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/items/foo?bar", Traffic: &record.Traffic{Path: "/items/foo%3Fbar"}, Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/items/foo", Traffic: &record.Traffic{Path: "/items/foo"}, Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/items/foo/bar", Traffic: &record.Traffic{Path: "/items/foo%2Fbar"}, Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/items/foo%2Fbar", Traffic: &record.Traffic{Path: "/items/foo%252Fbar"}, Status: 201},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/items/foo/bar", Traffic: &record.Traffic{Path: "/items/foo/bar"}, Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/users/user-alpha", Traffic: &record.Traffic{Path: "/users/user-alpha"}, Status: 200, Response: map[string]any{"id": "user-alpha"}},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/reports/42.csv/preview", Traffic: &record.Traffic{Path: "/reports/42.csv%2Fpreview"}, Status: 404},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/reports/42.csv/preview", Traffic: &record.Traffic{Path: "/reports/42.csv/preview"}, Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/reports/42.a?b", Traffic: &record.Traffic{Path: "/reports/42.a%3Fb"}, Status: 404},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/reports/42./", Traffic: &record.Traffic{Path: "/reports/42.%2F"}, Status: 404},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/api/1.0/users", Traffic: &record.Traffic{Path: "/api/1.0/users"}, Status: 200},
	}
	escCov := BuildCoverage(escapedCalls, nil, nil, nil, true, false)
	escMap := map[string]int{}
	for _, ep := range escCov.Endpoints {
		escMap[ep.Method+" "+ep.Path] = ep.Count
	}
	for _, want := range []string{
		"GET /items/foo%3Fbar", "GET /items/foo", "GET /items/foo%2Fbar", "GET /items/foo%252Fbar", "GET /items/foo/bar",
		"GET /users/:id", "GET /reports/42.csv%2Fpreview", "GET /reports/:id.csv/preview",
		"GET /reports/42.a%3Fb", "GET /reports/42.%2F", "GET /api/1.0/users",
	} {
		if escMap[want] != 1 {
			t.Fatalf("expected %q count=1, got map=%v", want, escMap)
		}
	}

	normRecCalls := []record.Call{
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/echo/doppel-app/item/doppel-app", Traffic: &record.Traffic{Path: "/echo/127.0.0.1:54321%2Fitem/127.0.0.1:54321", NormalizedPath: "/echo/doppel-app%2Fitem/doppel-app"}, Status: 200},
		{Service: "app", Kind: record.Response, Method: "GET", Path: "/echo/doppel-app/item/doppel-app", Traffic: &record.Traffic{Path: "/echo/127.0.0.1:54399%2fitem/127.0.0.1:54399", NormalizedPath: "/echo/doppel-app%2fitem/doppel-app"}, Status: 200},
	}
	normCov := BuildCoverage(normRecCalls, nil, nil, nil, true, false)
	if len(normCov.Endpoints) != 1 || normCov.Endpoints[0].Path != "/echo/doppel-app%2Fitem/doppel-app" || normCov.Endpoints[0].Count != 2 {
		t.Fatalf("expected merged normalized escaped endpoints across forks, got %+v", normCov.Endpoints)
	}
}

func TestSQLiteCoverageHelper(t *testing.T) {
	role := os.Getenv("COVERAGE_TEST_HELPER_ROLE")
	if role == "" {
		return
	}
	switch role {
	case "setup":
		db, err := sql.Open("sqlite", os.Getenv(envvars.SQLitePath))
		if err != nil {
			os.Exit(2)
		}
		if _, err := db.Exec("CREATE TABLE items(id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items VALUES(1, 'init');"); err != nil {
			db.Close()
			os.Exit(2)
		}
		if err := db.Close(); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	case "app":
		l, err := listenTestAppSocket(os.Getenv(envvars.AppSocket))
		if err != nil {
			os.Exit(2)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		})
		mux.HandleFunc("/wal", func(w http.ResponseWriter, r *http.Request) {
			if _, err := os.Stat(os.Getenv(envvars.SQLitePath) + "-wal"); err != nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("present"))
		})
		_ = http.Serve(l, mux)
		os.Exit(0)
	case "scenario":
		resp, err := http.Get(os.Getenv(envvars.AppURL) + os.Getenv("COVERAGE_TEST_HELPER_PATH"))
		if err != nil {
			os.Exit(2)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func TestRunPreMutatedSQLiteForkAndWALPreservation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rawCfg, err := json.Marshal(map[string]any{
		"name":  "sqlite-cov",
		"state": map[string]any{"type": "sqlite", "databases": []string{"app.db"}},
		"snapshot": map[string]any{
			"setup": [][]string{{exe, "-test.run=^TestSQLiteCoverageHelper$"}},
		},
		"env": map[string]any{"COVERAGE_TEST_HELPER_ROLE": "setup"},
		"app": map[string]any{
			"command": []string{exe, "-test.run=^TestSQLiteCoverageHelper$"},
			"env":     map[string]any{"COVERAGE_TEST_HELPER_ROLE": "app"},
			"ready":   map[string]any{"path": "/health", "timeout": "10s"},
		},
		"scenarios": map[string]any{
			"health": map[string]any{
				"command": []string{exe, "-test.run=^TestSQLiteCoverageHelper$"},
				"env":     map[string]any{"COVERAGE_TEST_HELPER_ROLE": "scenario", "COVERAGE_TEST_HELPER_PATH": "/health"},
			},
			"wal": map[string]any{
				"command": []string{exe, "-test.run=^TestSQLiteCoverageHelper$"},
				"env":     map[string]any{"COVERAGE_TEST_HELPER_ROLE": "scenario", "COVERAGE_TEST_HELPER_PATH": "/wal"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := openProject(t, string(rawCfg))
	ctx := context.Background()
	if _, err := p.Snapshot(ctx, "base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fork(ctx, "base", "f1"); err != nil {
		t.Fatal(err)
	}

	forkDBPath := filepath.Join(p.forkDir("f1"), "state", "app.db")
	db, err := sql.Open("sqlite", forkDBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO items VALUES(2, 'preexisting')"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	r1, err := p.Run(ctx, "f1", "health", "")
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	if !r1.OK || r1.Coverage == nil || !r1.Coverage.TablesObserved {
		t.Fatalf("unexpected run 1 result: %+v cov=%+v", r1, r1.Coverage)
	}
	if len(r1.Coverage.Tables) != 0 || !slices.Equal(r1.Coverage.UntouchedTables, []string{"items"}) {
		t.Fatalf("pre-run mutation misattributed to run 1: tables=%+v untouched=%v", r1.Coverage.Tables, r1.Coverage.UntouchedTables)
	}

	walSeedDir := t.TempDir()
	walSeedDB := filepath.Join(walSeedDir, "app.db")
	for _, sfx := range []string{"", "-wal", "-shm"} {
		data, rerr := os.ReadFile(forkDBPath + sfx)
		if rerr == nil {
			if werr := os.WriteFile(walSeedDB+sfx, data, 0o600); werr != nil {
				t.Fatal(werr)
			}
		}
	}
	wdb, err := sql.Open("sqlite", walSeedDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wdb.Exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; INSERT INTO items VALUES(3, 'wal-row');"); err != nil {
		wdb.Close()
		t.Fatal(err)
	}
	walBytes, err := os.ReadFile(walSeedDB + "-wal")
	if err != nil || len(walBytes) == 0 {
		wdb.Close()
		t.Fatalf("expected non-empty seeded -wal file, len=%d err=%v", len(walBytes), err)
	}
	dbBytes, err := os.ReadFile(walSeedDB)
	if err != nil {
		wdb.Close()
		t.Fatal(err)
	}
	shmBytes, shmErr := os.ReadFile(walSeedDB + "-shm")
	_ = wdb.Close()
	if err := os.WriteFile(forkDBPath, dbBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(forkDBPath+"-wal", walBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if shmErr == nil {
		if err := os.WriteFile(forkDBPath+"-shm", shmBytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	r2, err := p.Run(ctx, "f1", "wal", "")
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	if !r2.OK {
		t.Fatalf("expected /wal to return 200 on repeat run, got exit=%d output=%q", r2.ExitCode, r2.Output)
	}
	if r2.Coverage == nil || !r2.Coverage.TablesObserved || len(r2.Coverage.Tables) != 0 || !slices.Equal(r2.Coverage.UntouchedTables, []string{"items"}) {
		t.Fatalf("expected read-only wal check to keep items untouched, got cov=%+v", r2.Coverage)
	}
}

func TestConfiguredServices(t *testing.T) {
	cfg := fakes.Configs{
		"stripe": &stripe.Config{},
		"mail":   &mail.Config{Provider: "resend"},
		"http":   &httpfake.Config{"weather": {URL: "https://api.weather.test"}},
	}
	got := fakes.ConfiguredServices(cfg)
	want := []string{"http.weather", "mail", "stripe"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

type mockDumpState struct {
	readOnlyCalls int
	liveCalls     int
}

func (m *mockDumpState) Init(context.Context, string, io.Writer) error { return nil }
func (m *mockDumpState) Start(context.Context, string, io.Writer) (state.Running, error) {
	return m, nil
}
func (m *mockDumpState) Env() map[string]string { return nil }
func (m *mockDumpState) Stop() error            { return nil }
func (m *mockDumpState) DumpReadOnly(context.Context, string, io.Writer) ([]state.Table, error) {
	m.readOnlyCalls++
	return []state.Table{{Name: "ro"}}, nil
}
func (m *mockDumpState) Dump(context.Context) ([]state.Table, error) {
	m.liveCalls++
	return []state.Table{{Name: "live"}}, nil
}
func (m *mockDumpState) DumpAndStop(context.Context) ([]state.Table, bool, error) {
	return nil, true, nil
}

type mockSQLiteState struct {
	readOnlyCalls int
	liveCalls     int
}

func (m *mockSQLiteState) Init(context.Context, string, io.Writer) error { return nil }
func (m *mockSQLiteState) Start(context.Context, string, io.Writer) (state.Running, error) {
	return m, nil
}
func (m *mockSQLiteState) Env() map[string]string { return nil }
func (m *mockSQLiteState) Stop() error            { return nil }
func (m *mockSQLiteState) DumpReadOnly(context.Context, string, io.Writer) ([]state.Table, error) {
	m.readOnlyCalls++
	return []state.Table{{Name: "ro"}}, nil
}
func (m *mockSQLiteState) Dump(context.Context) ([]state.Table, error) {
	m.liveCalls++
	return []state.Table{{Name: "live"}}, nil
}

func TestDumpRunningBeforeUsesLiveDumpForPostgres(t *testing.T) {
	ctx := context.Background()
	pg := &mockDumpState{}
	tables, err := dumpRunningBefore(ctx, "postgres", pg, pg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if pg.readOnlyCalls != 0 || pg.liveCalls != 1 || len(tables) != 1 || tables[0].Name != "live" {
		t.Fatalf("postgres dumpRunningBefore called DumpReadOnly=%d live=%d tables=%+v", pg.readOnlyCalls, pg.liveCalls, tables)
	}

	pgNonLive := &mockSQLiteState{}
	tables2, err := dumpRunningBefore(ctx, "postgres", pgNonLive, pgNonLive, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if pgNonLive.readOnlyCalls != 0 || pgNonLive.liveCalls != 1 || len(tables2) != 1 || tables2[0].Name != "live" {
		t.Fatalf("non-sqlite dumpRunningBefore called DumpReadOnly=%d live=%d", pgNonLive.readOnlyCalls, pgNonLive.liveCalls)
	}

	sq := &mockSQLiteState{}
	tables3, err := dumpRunningBefore(ctx, "sqlite", sq, sq, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if sq.readOnlyCalls != 1 || sq.liveCalls != 0 || len(tables3) != 1 || tables3[0].Name != "ro" {
		t.Fatalf("sqlite dumpRunningBefore called DumpReadOnly=%d live=%d tables=%+v", sq.readOnlyCalls, sq.liveCalls, tables3)
	}
}

func TestBuildCoverageCallsUnavailableMarksIncomplete(t *testing.T) {
	before := []state.Table{{Name: "users", Key: []string{"id"}, Rows: []state.Row{}}}
	after := []state.Table{{Name: "users", Key: []string{"id"}, Rows: []state.Row{{"id": "u1"}}}}
	unreadable := BuildCoverage(nil, []string{"stripe", "mail"}, before, after, false, true)
	if !unreadable.Incomplete || unreadable.Empty() {
		t.Fatalf("expected Incomplete=true and !Empty() when callsOK=false, got %+v", unreadable)
	}
	if !unreadable.TablesObserved || len(unreadable.Tables) != 1 {
		t.Fatalf("expected observed tables even when callsOK=false, got %+v", unreadable)
	}
	if len(unreadable.UnusedFakes) != 0 {
		t.Fatalf("expected empty UnusedFakes when callsOK=false, got %v", unreadable.UnusedFakes)
	}
	normal := &Coverage{
		Endpoints:       []EndpointCoverage{{Method: "GET", Path: "/ok", Count: 1, Statuses: []int{200}}},
		Tables:          []TableCoverage{{Name: "orders", Inserts: 1}},
		UntouchedTables: []string{},
		TablesObserved:  true,
		Fakes:           []FakeCoverage{{Name: "stripe", Requests: 1, Operations: []string{"POST /v1/charges"}}},
		UnusedFakes:     []string{"mail"},
	}
	merged := MergeCoverage(unreadable, normal)
	if !merged.Incomplete {
		t.Fatalf("expected merged coverage Incomplete=true when any scenario has callsOK=false")
	}
	if !merged.TablesObserved || len(merged.Tables) != 2 {
		t.Fatalf("expected merged tables preserved when DB dumps succeeded, got %+v", merged)
	}
	if len(merged.UnusedFakes) != 0 {
		t.Fatalf("expected merged UnusedFakes withheld when Incomplete=true, got %v", merged.UnusedFakes)
	}
}

func TestHTTPFakeEscapedPathsDistinctInCoverage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	rig := fakerig.New(t)
	file := filepath.Join(t.TempDir(), "cassette.json")
	f, err := httpfake.New(file, "obj", upstream.URL, true, rig.Rec, rig.Act)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/objects/a", "/objects/a%3Fb", "/objects/a/b", "/objects/a%2Fb"} {
		req := httptest.NewRequest(http.MethodGet, "http://fake"+f.Prefix()+p, nil)
		w := httptest.NewRecorder()
		f.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", p, w.Code, w.Body.String())
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	cov := BuildCoverage(rig.Calls(), []string{"http.obj"}, nil, nil, true, false)
	if len(cov.Fakes) != 1 || cov.Fakes[0].Requests != 4 {
		t.Fatalf("expected 4 requests for http.obj, got %+v", cov.Fakes)
	}
	wantOps := []string{"GET /objects/a", "GET /objects/a%2Fb", "GET /objects/a%3Fb", "GET /objects/a/b"}
	if !reflect.DeepEqual(cov.Fakes[0].Operations, wantOps) {
		t.Fatalf("http.obj operations = %v, want %v", cov.Fakes[0].Operations, wantOps)
	}
}
