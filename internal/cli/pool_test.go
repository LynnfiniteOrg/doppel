package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

func TestPoolCLIUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"pool", "--json"},
		{"pool", "bogus", "--json"},
		{"pool", "status", "--size", "2", "--json"},
		{"pool", "clear", "--size", "2", "--json"},
		{"pool", "warm", "--size", "-1", "--json"},
		{"pool", "warm", "--size", "65", "--json"},
		{"pool", "status", "extra", "--json"},
		{"run", "f", "--max-concurrent-runs", "-1", "--json"},
		{"run", "f", "--max-concurrent-runs", "257", "--json"},
		{"check", "--code", "unused", "--max-concurrent-runs", "-1", "--json"},
		{"check", "--code", "unused", "--max-concurrent-runs", "257", "--json"},
	} {
		var out, stderr bytes.Buffer
		code := Main(args, &out, &stderr)
		var got struct{ Error engine.Error }
		if json.Unmarshal(out.Bytes(), &got) != nil || code != ExitError || got.Error.Code != "usage" {
			t.Fatalf("%v: exit %d: %s", args, code, out.String())
		}
	}
}

func TestPoolCLIStatusWarmClearAndForkText(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	cfgPath := filepath.Join(dir, "doppel.json")
	cfg := `{"name":"poolcli","state":{"type":"sqlite"},"app":{"command":["unused"]},"scenarios":{"default":{"command":["unused"]}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	snapDir := filepath.Join(store, "snapshots", "base")
	if err := os.MkdirAll(filepath.Join(snapDir, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapDir, "state", "app.db"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(engine.SnapshotMeta{
		Name:      "base",
		Project:   "poolcli",
		CreatedAt: time.Now().UTC(),
		DiskBytes: 2048,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapDir, "snapshot.json"), meta, 0o644); err != nil {
		t.Fatal(err)
	}

	var out, stderr bytes.Buffer
	code := Main([]string{"pool", "warm", "--size", "2", "--config", cfgPath, "--store", store, "--json"}, &out, &stderr)
	if code != ExitOK {
		t.Fatalf("pool warm exit %d: out=%s err=%s", code, out.String(), stderr.String())
	}
	var warmRes engine.PoolWarmResult
	if err := json.Unmarshal(out.Bytes(), &warmRes); err != nil {
		t.Fatal(err)
	}
	if warmRes.Ready != 2 || warmRes.Created != 2 {
		t.Fatalf("warmRes = %+v", warmRes)
	}

	out.Reset()
	stderr.Reset()
	code = Main([]string{"pool", "status", "--config", cfgPath, "--store", store}, &out, &stderr)
	if code != ExitOK || !strings.Contains(out.String(), "SNAPSHOT") || !strings.Contains(out.String(), "base") {
		t.Fatalf("pool status text: exit=%d out=%q err=%q", code, out.String(), stderr.String())
	}

	out.Reset()
	stderr.Reset()
	code = Main([]string{"fork", "base", "claimed", "--config", cfgPath, "--store", store}, &out, &stderr)
	if code != ExitOK || !strings.Contains(out.String(), "pooled") {
		t.Fatalf("fork text missing pooled badge: exit=%d out=%q err=%q", code, out.String(), stderr.String())
	}

	out.Reset()
	stderr.Reset()
	code = Main([]string{"list", "--config", cfgPath, "--store", store}, &out, &stderr)
	if code != ExitOK || !strings.Contains(out.String(), "POOL") || !strings.Contains(out.String(), "DISK") {
		t.Fatalf("list text missing POOL/DISK: exit=%d out=%q err=%q", code, out.String(), stderr.String())
	}

	out.Reset()
	stderr.Reset()
	code = Main([]string{"pool", "clear", "--config", cfgPath, "--store", store, "--json"}, &out, &stderr)
	if code != ExitOK {
		t.Fatalf("pool clear exit %d: out=%s err=%s", code, out.String(), stderr.String())
	}
	var clearRes engine.PoolClearResult
	if err := json.Unmarshal(out.Bytes(), &clearRes); err != nil {
		t.Fatal(err)
	}
	if clearRes.Removed != 1 {
		t.Fatalf("clearRes = %+v, want Removed=1", clearRes)
	}
}

func TestFormatBytes(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{2048, "2.0 KiB"},
		{3 * 1024 * 1024, "3.0 MiB"},
	} {
		if got := formatBytes(tc.n); got != tc.want {
			t.Fatalf("formatBytes(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}
