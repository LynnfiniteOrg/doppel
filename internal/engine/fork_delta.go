package engine

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/state/postgres"
)

const forkDeltaName = "state.delta.json.gz"

type forkDelta struct {
	Version  int               `json:"version"`
	State    config.State      `json:"state"`
	DumpEnv  map[string]string `json:"dump_env,omitempty"`
	Snapshot string            `json:"snapshot"`
	Built    time.Time         `json:"built"`
	Created  time.Time         `json:"created"`
	Before   string            `json:"before"`
	After    string            `json:"after"`
	Changes  diff.Changes      `json:"changes"`
	Setup    *forkSetup        `json:"setup,omitempty"`
}

type forkSetup struct {
	Baseline [sha256.Size]byte            `json:"baseline"`
	Summary  map[string]diff.SetupSummary `json:"summary"`
}

func (s *forkSetup) valid() bool {
	if s == nil {
		return true
	}
	for table, summary := range s.Summary {
		if !utf8.ValidString(table) {
			return false
		}
		for _, columns := range [][]string{summary.ColumnsAdded, summary.ColumnsRemoved} {
			for _, name := range columns {
				if !utf8.ValidString(name) {
					return false
				}
			}
		}
	}
	return s.Summary != nil
}

type deltaProof struct {
	before, after string
}

func (b *comparisonBuild) beginDelta(f *ForkMeta) *deltaProof {
	before, err := b.signature()
	if err != nil {
		return nil
	}
	after, err := deltaSignature(f.Path, b.snapshot.State)
	if err != nil {
		return nil
	}
	return &deltaProof{before: before, after: after}
}

func (b *comparisonBuild) readPostgresBaseline(ctx context.Context) ([]state.Table, error) {
	s := b.snapshot
	if _, err := b.signature(); err != nil {
		return loadState(ctx, s)
	}
	if missingSnapshotDump(s.Path) {
		pg := postgres.State{Database: s.State.Database}
		tables, verified, err := pg.DumpComparisonCopy(ctx, filepath.Join(s.Path, "state"))
		if err == nil {
			b.verifiedPG = verified
			return tables, nil
		}
	} else if tables, ok := readStateDump(s.Path, s.State); ok {
		b.verifiedPG = true
		return tables, nil
	}
	return loadState(ctx, s)
}

func (b *comparisonBuild) readPostgresChanges(ctx context.Context, f *ForkMeta) (diff.Changes, bool) {
	pg := postgres.State{Database: b.snapshot.State.Database}
	after, verified, err := pg.DumpComparisonCopy(ctx, filepath.Join(f.Path, "state"))
	if err != nil {
		return nil, false
	}
	base, err := b.tables()
	if err != nil {
		return nil, false
	}
	return diff.Compute(base, after), verified && b.verifiedPG
}

func deltaSignature(dir string, st config.State) (string, error) {
	r, err := openStateRoot(filepath.Join(dir, "state"))
	if err != nil {
		return "", err
	}
	defer r.Close()
	h := sha256.New()
	var record [24]byte
	budget := int64(16 << 20)
	err = fs.WalkDir(r.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fs.ErrInvalid
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		binary.LittleEndian.PutUint64(record[:], uint64(len(name)))
		binary.LittleEndian.PutUint64(record[8:], uint64(info.Size()))
		binary.LittleEndian.PutUint64(record[16:], uint64(info.ModTime().UnixNano()))
		h.Write(record[:])
		io.WriteString(h, name)
		if st.Type == "sqlite" {
			budget -= info.Size()
			if budget < 0 {
				return errStateDumpTooLarge
			}
			f, err := r.Open(filepath.FromSlash(name))
			if err != nil {
				return err
			}
			n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
			f.Close()
			if err != nil || n != info.Size() {
				return fs.ErrInvalid
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func cacheableChanges(changes diff.Changes) bool {
	var size int64
	for name, t := range changes {
		if !utf8.ValidString(name) || t == nil {
			return false
		}
		size += int64(len(name))
		for _, key := range t.Key {
			if !utf8.ValidString(key) {
				return false
			}
			size += int64(len(key))
		}
		for k, ch := range t.Changes {
			size += int64(len(k)) + 16
			if ch.Before != nil && len(ch.Before) == 0 || ch.After != nil && len(ch.After) == 0 ||
				!utf8.ValidString(k) || checkValueCacheable(map[string]any(ch.Before), &size, maxStateDumpBytes) != nil ||
				checkValueCacheable(map[string]any(ch.After), &size, maxStateDumpBytes) != nil {
				return false
			}
		}
	}
	return changes != nil && size <= maxStateDumpBytes
}

func missingSnapshotDump(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, stateDumpName))
	return errors.Is(err, fs.ErrNotExist)
}

func captureMissingPostgresDump(ctx context.Context, s *SnapshotMeta) ([]state.Table, bool) {
	dir := filepath.Join(s.Path, "state")
	source, err := scanStateMetadata(dir)
	if err != nil {
		return nil, false
	}
	pg := postgres.State{Database: s.State.Database}
	tables, ok := pg.CaptureSnapshotCopy(ctx, dir)
	if !ok || !stateFilesMatchMeta(dir, source) || writeStateDump(s.Path, s.State, tables) != nil {
		return nil, false
	}
	return tables, true
}

func (p *Project) lockDeltaBaseline(ctx context.Context, snap *SnapshotMeta, exclusive bool) (*SnapshotMeta, func()) {
	unlock, err := p.lockSnapshot(ctx, snap.Name, exclusive)
	if err != nil {
		return nil, nil
	}
	s, _, err := p.snapshotBuild(snap.Name, snap.CreatedAt)
	if err != nil {
		unlock()
		return nil, nil
	}
	return s, unlock
}

func (p *Project) cacheForkDelta(ctx context.Context, snap *SnapshotMeta, f *ForkMeta, changes diff.Changes, after []state.Table) {
	if stateDumpEnvBypassed(snap.State) {
		return
	}
	s, unlock := p.lockDeltaBaseline(ctx, snap, false)
	if s == nil {
		return
	}
	upgrade := changes == nil && s.State.Type == "postgres" && missingSnapshotDump(s.Path)
	if upgrade {
		unlock()
		if checkTablesCacheable(after, maxStateDumpBytes) != nil {
			return
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		s, unlock = p.lockDeltaBaseline(ctx, s, true)
		if s == nil {
			return
		}
	}
	defer unlock()
	if changes == nil {
		base, ok := readStateDump(s.Path, s.State)
		if !ok && upgrade && s.State.Type == "postgres" && missingSnapshotDump(s.Path) {
			base, ok = captureMissingPostgresDump(ctx, s)
		}
		if !ok {
			return
		}
		changes = diff.Compute(base, after)
	}
	writeForkDelta(s, f, changes)
}

func writeForkDelta(s *SnapshotMeta, f *ForkMeta, changes diff.Changes) bool {
	return saveForkDelta(s, f, changes, nil, nil)
}

func saveForkDelta(s *SnapshotMeta, f *ForkMeta, changes diff.Changes, setup *forkSetup, initial *deltaProof) bool {
	if stateDumpEnvBypassed(s.State) || !cacheableChanges(changes) || !setup.valid() {
		return false
	}
	before, err := deltaSignature(s.Path, s.State)
	if err != nil || initial != nil && initial.before != before {
		return false
	}
	after, err := deltaSignature(f.Path, s.State)
	if err != nil || initial != nil && initial.after != after {
		return false
	}
	return publishDumpFile(f.Path, forkDeltaName, forkDelta{
		Version: 1, State: s.State, DumpEnv: currentStateDumpEnv(s.State),
		Snapshot: s.Name, Built: s.CreatedAt, Created: f.CreatedAt,
		Before: before, After: after, Changes: changes, Setup: setup,
	}, initial != nil) == nil
}

func readForkDelta(s *SnapshotMeta, f *ForkMeta, base func() (string, error)) *forkDelta {
	if f.Runs != 1 || f.FailedRuns != 0 || stateDumpEnvBypassed(s.State) {
		return nil
	}
	var d forkDelta
	var ok bool
	var wg sync.WaitGroup
	wg.Go(func() { ok = readDumpFile(f.Path, forkDeltaName, &d) })
	after, err := deltaSignature(f.Path, s.State)
	wg.Wait()
	if err != nil || !ok || after != d.After || d.Version != 1 || d.Changes == nil ||
		d.Snapshot != s.Name || !d.Built.Equal(s.CreatedAt) || !d.Created.Equal(f.CreatedAt) ||
		!reflect.DeepEqual(d.State, s.State) || !maps.Equal(d.DumpEnv, currentStateDumpEnv(s.State)) {
		return nil
	}
	before, err := base()
	if err != nil || before != d.Before {
		return nil
	}
	return &d
}
