package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/proc"
)

func TestDashboardEndToEnd(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := filepath.Join(dir, ".doppel")
	runDir := filepath.Join(store, "forks", "agent", "runs", "0001")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	forkMeta, _ := json.Marshal(engine.ForkMeta{Name: "agent", Snapshot: "base", CreatedAt: time.Now().UTC()})
	if err := os.WriteFile(filepath.Join(store, "forks", "agent", "fork.json"), forkMeta, 0o600); err != nil {
		t.Fatal(err)
	}
	runMeta, _ := json.Marshal(engine.RunResult{Fork: "agent", Run: 1, OK: true, StartedAt: time.Now().UTC(), Scenario: "default"})
	if err := os.WriteFile(filepath.Join(runDir, "run.json"), runMeta, 0o600); err != nil {
		t.Fatal(err)
	}

	logFile, err := os.Create(filepath.Join(dir, "dashboard.log"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := proc.Start([]string{bin, "dashboard", "--store", store, "--listen", "127.0.0.1:0", "--json"}, dir, os.Environ(), logFile, nil)
	if err != nil {
		_ = logFile.Close()
		t.Fatalf("start doppel dashboard: %v", err)
	}
	defer func() {
		p.Stop(3 * time.Second)
		_ = logFile.Close()
	}()

	var startup struct {
		URL   string   `json:"url"`
		Roots []string `json:"roots"`
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(filepath.Join(dir, "dashboard.log"))
		sc := bufio.NewScanner(bytes.NewReader(b))
		if sc.Scan() && json.Unmarshal(sc.Bytes(), &startup) == nil && startup.URL != "" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if startup.URL == "" {
		b, _ := os.ReadFile(filepath.Join(dir, "dashboard.log"))
		t.Fatalf("doppel dashboard did not report startup url; output: %s", string(b))
	}

	resp, err := http.Get(startup.URL + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state: %v", err)
	}
	var st struct {
		Stores []any `json:"stores"`
		Forks  []any `json:"forks"`
		Runs   []any `json:"runs"`
	}
	err = json.NewDecoder(resp.Body).Decode(&st)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || len(st.Stores) != 1 || len(st.Forks) != 1 || len(st.Runs) != 1 {
		t.Fatalf("unexpected /api/state (status=%d err=%v): %+v", resp.StatusCode, err, st)
	}

	req, _ := http.NewRequest(http.MethodGet, startup.URL+"/api/state", nil)
	req.Header.Set("Origin", "https://evil.example")
	crossResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("cross-origin GET: %v", err)
	}
	_ = crossResp.Body.Close()
	if crossResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d, want 403", crossResp.StatusCode)
	}
}
