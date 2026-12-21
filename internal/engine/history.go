package engine

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
)

const HistoryVersion = 1
const HistoryLimit = 4 << 20

type RunHistory struct {
	SchemaVersion int `json:"schema_version"`
	RunResult
}

type ComparisonHistory struct {
	SchemaVersion int              `json:"schema_version"`
	CreatedAt     time.Time        `json:"created_at"`
	DurationMS    int64            `json:"duration_ms"`
	A             string           `json:"a"`
	B             string           `json:"b"`
	Control       string           `json:"control,omitempty"`
	Equal         bool             `json:"equal"`
	Changes       map[string]int   `json:"changes"`
	Report        *diff.Report     `json:"report"`
	Cost          *diff.ReportCost `json:"cost,omitempty"`
	Warnings      []string         `json:"warnings,omitempty"`
}

type historyWrites struct {
	wg      sync.WaitGroup
	mu      sync.Mutex
	pending []*historyWrite
}

type historyWrite struct {
	err    error
	failed func(error)
}

func (w *historyWrites) add(write func() error, failed func(error)) {
	e := &historyWrite{failed: failed}
	w.mu.Lock()
	w.pending = append(w.pending, e)
	w.mu.Unlock()
	w.wg.Go(func() { e.err = write() })
}

func (w *historyWrites) wait() {
	if w == nil {
		return
	}
	w.wg.Wait()
	w.mu.Lock()
	pending := w.pending
	w.pending = nil
	w.mu.Unlock()
	for _, e := range pending {
		if e.err != nil {
			e.failed(e.err)
		}
	}
}

func runHistoryWarning(err error) string { return "record run history: " + err.Error() }

func (p *Project) recordRun(r *RunResult) error {
	copy := *r
	copy.Output = ""
	b, err := historyEvent(RunHistory{HistoryVersion, copy})
	if err != nil {
		return err
	}
	if p.history == nil {
		return p.writeHistory("runs", b)
	}
	at := len(r.Warnings)
	p.history.add(func() error { return p.writeHistory("runs", b) }, func(err error) {
		r.Warnings = slices.Insert(r.Warnings, min(at, len(r.Warnings)), runHistoryWarning(err))
		report := filepath.Join(r.Dir, "run.json")
		if _, statErr := os.Lstat(report); statErr == nil {
			_ = writeJSON(report, r)
		}
	})
	return nil
}

func comparisonEvent(r *diff.Report, took time.Duration) ([]byte, error) {
	report := *r
	report.Expectations = nil
	h := ComparisonHistory{SchemaVersion: HistoryVersion, CreatedAt: time.Now().UTC(), DurationMS: took.Milliseconds(), A: r.A, B: r.B, Control: r.Control, Equal: r.Equal, Report: &report, Cost: r.Cost, Changes: map[string]int{"database": len(r.Database), "files": len(r.Files), "calls": len(r.Calls), "emails": len(r.Emails), "sms": len(r.SMS), "responses": len(r.Responses), "blocked": len(r.Blocked), "setup": len(r.Setup)}}
	for name, items := range r.Extra {
		if len(items) > 0 {
			h.Changes[name] = len(items)
		}
	}
	b, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	if len(b) <= HistoryLimit {
		return b, nil
	}
	warning := "comparison report exceeds 4 MiB; history retains summary only"
	r.Warnings = append(r.Warnings, warning)
	h.Report = nil
	h.Warnings = append(h.Warnings, warning)
	return historyEvent(h)
}

func (p *Project) recordComparison(r *diff.Report, took time.Duration) error {
	b, err := comparisonEvent(r, took)
	if err != nil {
		return err
	}
	return p.writeHistory("comparisons", b)
}

func historyEvent(value any) ([]byte, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(b) > HistoryLimit {
		return nil, fmt.Errorf("history event exceeds 4 MiB")
	}
	return b, nil
}

func (p *Project) writeHistory(kind string, b []byte) error {
	root, err := os.OpenRoot(p.Store)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Join("history", kind)
	if err = root.MkdirAll(dir, 0700); err != nil {
		return err
	}
	token := make([]byte, 16)
	if _, err = rand.Read(token); err != nil {
		return err
	}
	name := filepath.Join(dir, hex.EncodeToString(token))
	f, err := root.OpenFile(name+".tmp", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(name + ".tmp")
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := root.Rename(name+".tmp", name+".json"); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		directory, err := root.Open(dir)
		if err != nil {
			return err
		}
		defer directory.Close()
		return directory.Sync()
	}
	return nil
}

type ActiveRun struct {
	SchemaVersion int `json:"schema_version"`
	PID           int `json:"pid"`

	Container bool `json:"container,omitempty"`
	HostPID   int  `json:"host_pid,omitempty"`
	RunResult
}
