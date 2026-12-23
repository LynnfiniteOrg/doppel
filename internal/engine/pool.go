package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
)

const (
	poolEntryMetaFile     = ".pool.json"
	poolLockWait          = 10 * time.Minute
	poolClaimWait         = 30 * time.Second
	abandonedPoolBuildAge = 5 * time.Minute
)

type poolEntryMeta struct {
	Snapshot          string       `json:"snapshot"`
	SnapshotCreatedAt time.Time    `json:"snapshot_created_at"`
	Method            clone.Method `json:"method"`
	CreatedAt         time.Time    `json:"created_at"`
	DiskBytes         int64        `json:"disk_bytes"`
	ConfigPath        string       `json:"config_path,omitempty"`
	// LinksChecked is missing from forks that an older doppel made ready.
	LinksChecked bool `json:"links_checked,omitempty"`
}

type PoolStatus struct {
	Snapshot     string           `json:"snapshot"`
	Target       int              `json:"target"`
	Ready        int              `json:"ready"`
	StaleEntries int              `json:"stale_entries"`
	DiskBytes    int64            `json:"disk_bytes"`
	Stale        inputs.Staleness `json:"stale,omitempty"`
	StaleInputs  []inputs.Change  `json:"stale_inputs,omitempty"`
}

type PoolWarmOptions struct {
	Snapshot string
	Size     *int
}

type PoolWarmResult struct {
	Snapshot    string       `json:"snapshot"`
	Target      int          `json:"target"`
	Created     int          `json:"created"`
	Ready       int          `json:"ready"`
	Invalidated int          `json:"invalidated"`
	Method      clone.Method `json:"method,omitempty"`
	DiskBytes   int64        `json:"disk_bytes"`
	DurationMS  int64        `json:"duration_ms"`
}

type PoolClearResult struct {
	Snapshots  []string `json:"snapshots"`
	Removed    int      `json:"removed"`
	FreedBytes int64    `json:"freed_bytes"`
}

func (p *Project) ResolvePoolSize(override *int) (int, error) {
	if override != nil {
		if *override < 0 || *override > config.MaxPoolSize {
			return 0, errorf(ErrUsage, "--size must be between 0 and %d", config.MaxPoolSize)
		}
		return *override, nil
	}
	if v := strings.TrimSpace(os.Getenv("DOPPEL_POOL_SIZE")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > config.MaxPoolSize {
			return 0, errorf(ErrUsage, "DOPPEL_POOL_SIZE=%q: want an integer between 0 and %d", v, config.MaxPoolSize)
		}
		return n, nil
	}
	if p.Config != nil {
		n := p.Config.Pool.Size
		if n < 0 || n > config.MaxPoolSize {
			return 0, errorf(ErrUsage, "pool.size must be between 0 and %d", config.MaxPoolSize)
		}
		return n, nil
	}
	return 0, nil
}

func buildTag(t time.Time) string {
	return t.UTC().Format("20060102T150405.000000000Z")
}

func claimStagingName(now time.Time) string {
	return fmt.Sprintf("claim-%d-%s", now.UnixNano(), randomHex(8))
}

func parseClaimTime(name string) (time.Time, bool) {
	rest, has := strings.CutPrefix(name, "claim-")
	if !has {
		return time.Time{}, false
	}
	nsStr, tok, ok := strings.Cut(rest, "-")
	if !ok || nsStr == "" || tok == "" {
		return time.Time{}, false
	}
	ns, err := strconv.ParseInt(nsStr, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, ns), true
}

func poolEntryName(tag string, method clone.Method, token string) string {
	return fmt.Sprintf("ready-%s-%s-%s", tag, method, token)
}

func parsePoolEntryName(name string) (tag string, method clone.Method, ok bool) {
	rest, has := strings.CutPrefix(name, "ready-")
	if !has {
		return "", "", false
	}
	parts := strings.Split(rest, "-")
	if len(parts) != 3 || parts[0] == "" || parts[2] == "" {
		return "", "", false
	}
	m := clone.Method(parts[1])
	switch m {
	case clone.Copy, clone.Reflink, clone.Clonefile:
	default:
		return "", "", false
	}
	return parts[0], m, true
}

func (p *Project) poolRoot() string {
	return filepath.Join(p.Store, "forks", ".pool")
}

func (p *Project) snapshotPoolDir(name string) string {
	return filepath.Join(p.poolRoot(), name)
}

func (p *Project) ownPoolDir(snapshot string, create bool) (string, error) {
	forks := filepath.Join(p.Store, "forks")
	pool := filepath.Join(forks, ".pool")
	dirs := []string{forks, pool}
	if snapshot != "" {
		dirs = append(dirs, filepath.Join(pool, snapshot))
	}
	for _, d := range dirs {
		if create {
			if err := os.MkdirAll(d, 0o755); err != nil {
				return "", err
			}
		}
		info, err := os.Lstat(d)
		if err != nil {
			return "", err
		}
		if !ownDirectory(info) {
			return "", fmt.Errorf("%s is not a directory of its own (a link?), so doppel won't lock or pool through it", d)
		}
	}
	return dirs[len(dirs)-1], nil
}

func (p *Project) lockPoolWarm(ctx context.Context, snapshot string) (func(), error) {
	if err := checkName("snapshot", snapshot); err != nil {
		return nil, err
	}
	dir, err := p.ownStoreDir(".locks", "pool")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, snapshot+".warm.lock")
	deadline := time.Now().Add(poolLockWait)
	delay := 5 * time.Millisecond
	for {
		l, err := lock.Try(path, true)
		if err == nil {
			return l.Unlock, nil
		}
		if !errors.Is(err, lock.ErrBusy) {
			return nil, err
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return nil, errorf(ErrSnapshotBusy, "pool warm for snapshot %q stayed locked for %s", snapshot, poolLockWait)
		}
		timer := time.NewTimer(min(delay, rem))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		delay = min(2*delay, 200*time.Millisecond)
	}
}

func (p *Project) tryLockPoolWarm(snapshot string) (func(), bool, error) {
	if err := checkName("snapshot", snapshot); err != nil {
		return nil, false, err
	}
	dir, err := p.ownStoreDir(".locks", "pool")
	if err != nil {
		return nil, false, err
	}
	l, err := lock.Try(filepath.Join(dir, snapshot+".warm.lock"), true)
	if err != nil {
		if errors.Is(err, lock.ErrBusy) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return l.Unlock, true, nil
}

func (p *Project) lockPoolClaim(snapshot string) (func(), error) {
	if err := checkName("snapshot", snapshot); err != nil {
		return nil, err
	}
	dir, err := p.ownStoreDir(".locks", "pool")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, snapshot+".claim.lock")
	deadline := time.Now().Add(poolClaimWait)
	delay := time.Millisecond
	for {
		l, err := lock.Try(path, true)
		if err == nil {
			return l.Unlock, nil
		}
		if !errors.Is(err, lock.ErrBusy) {
			return nil, err
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return nil, errorf(ErrSnapshotBusy, "pool claim for snapshot %q stayed locked for %s", snapshot, poolClaimWait)
		}
		time.Sleep(min(delay, rem))
		delay = min(2*delay, 20*time.Millisecond)
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (p *Project) movePoolEntryToTrash(path string) (int64, bool, error) {
	trashes, err := p.ownDir(".trash", true)
	if err != nil {
		return 0, false, err
	}
	trashPath := filepath.Join(trashes, "pool-"+randomHex(8))
	err = moveAway(path, trashPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	freed := dirBytes(trashPath)
	_ = removeAll(trashPath)
	return freed, true, nil
}

func (p *Project) invalidatePool(snapshot string, keepCreatedAt time.Time, cleanBuilding bool) (int, int64, error) {
	if _, err := p.ownPoolDir(snapshot, false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	trashes, err := p.ownDir(".trash", true)
	if err != nil {
		return 0, 0, err
	}
	unlockClaim, err := p.lockPoolClaim(snapshot)
	if err != nil {
		return 0, 0, err
	}
	poolDir, err := p.ownPoolDir(snapshot, false)
	if err != nil {
		unlockClaim()
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	entries, err := os.ReadDir(poolDir)
	if err != nil {
		unlockClaim()
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	keepTag := ""
	if !keepCreatedAt.IsZero() {
		keepTag = buildTag(keepCreatedAt)
	}
	var trashed []string
	var renameErr error
	for _, e := range entries {
		name := e.Name()
		full := filepath.Join(poolDir, name)
		if strings.HasPrefix(name, "building-") {
			if cleanBuilding {
				tp := filepath.Join(trashes, "pool-"+randomHex(8))
				if merr := moveAway(full, tp); merr == nil {
					trashed = append(trashed, tp)
				} else if !errors.Is(merr, os.ErrNotExist) && renameErr == nil {
					renameErr = merr
				}
			}
			continue
		}
		tag, _, ok := parsePoolEntryName(name)
		if ok && keepTag != "" && tag == keepTag {
			continue
		}
		tp := filepath.Join(trashes, "pool-"+randomHex(8))
		if merr := moveAway(full, tp); merr == nil {
			trashed = append(trashed, tp)
		} else if !errors.Is(merr, os.ErrNotExist) && renameErr == nil {
			renameErr = merr
		}
	}
	unlockClaim()
	removed := 0
	var freed int64
	for _, tp := range trashed {
		removed++
		freed += dirBytes(tp)
		_ = removeAll(tp)
	}
	return removed, freed, renameErr
}

func (p *Project) claimPoolEntry(snap *SnapshotMeta, forkName, dir string) (*ForkMeta, bool, inputs.Staleness, []inputs.Change, bool, error) {
	if snap == nil || snap.CreatedAt.IsZero() {
		return nil, false, "", nil, false, nil
	}
	if _, err := p.ownPoolDir(snap.Name, false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, "", nil, false, nil
		}
		return nil, false, "", nil, false, err
	}
	current, cerr := p.LoadSnapshot(snap.Name)
	if cerr == nil && !current.CreatedAt.Equal(snap.CreatedAt) {
		return nil, false, "", nil, false, nil
	}
	stale, staleInputs := p.staleness(snap.Inputs)
	if stale == inputs.Stale {
		if cerr == nil {
			if _, _, ierr := p.invalidatePool(snap.Name, time.Time{}, false); ierr != nil {
				return nil, false, stale, staleInputs, true, ierr
			}
		}
		return nil, false, stale, staleInputs, true, nil
	}
	unlockClaim, err := p.lockPoolClaim(snap.Name)
	if err != nil {
		return nil, false, stale, staleInputs, true, err
	}
	poolDir, err := p.ownPoolDir(snap.Name, false)
	if err != nil {
		unlockClaim()
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, stale, staleInputs, true, nil
		}
		return nil, false, stale, staleInputs, true, err
	}
	entries, err := os.ReadDir(poolDir)
	if err != nil {
		unlockClaim()
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, stale, staleInputs, true, nil
		}
		return nil, false, stale, staleInputs, true, err
	}
	claimRoot, err := p.ownDir(".claiming", true)
	if err != nil {
		unlockClaim()
		return nil, false, stale, staleInputs, true, err
	}
	var claimingDir string
	wantTag := buildTag(snap.CreatedAt)
	wantCopyOnly := os.Getenv("DOPPEL_CLONE") == string(clone.Copy)
	var claimedAt time.Time
	claimed := false
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		tag, method, ok := parsePoolEntryName(e.Name())
		if !ok || tag != wantTag {
			continue
		}
		if wantCopyOnly && method != clone.Copy {
			continue
		}
		start := time.Now()
		cand := filepath.Join(poolDir, e.Name())
		dest := filepath.Join(claimRoot, claimStagingName(start))
		if err := moveAway(cand, dest); err != nil {
			if errors.Is(err, os.ErrNotExist) || heldOpen(err) {
				continue
			}
			unlockClaim()
			return nil, false, stale, staleInputs, true, err
		}
		claimingDir = dest
		claimedAt = start
		claimed = true
		break
	}
	unlockClaim()
	if !claimed {
		return nil, false, stale, staleInputs, true, nil
	}

	metaPath := filepath.Join(claimingDir, poolEntryMetaFile)
	var pm poolEntryMeta
	if rerr := readJSON(metaPath, &pm); rerr != nil || pm.Snapshot != snap.Name || !pm.SnapshotCreatedAt.Equal(snap.CreatedAt) || !pm.LinksChecked {
		_, _, _ = p.movePoolEntryToTrash(claimingDir)
		return nil, false, stale, staleInputs, true, nil
	}
	if rerr := os.Remove(metaPath); rerr != nil {
		_, _, _ = p.movePoolEntryToTrash(claimingDir)
		return nil, false, stale, staleInputs, true, nil
	}
	disk := pm.DiskBytes
	if disk == 0 {
		disk = dirBytes(claimingDir)
	}
	meta := &ForkMeta{
		Name:              forkName,
		Snapshot:          snap.Name,
		SnapshotCreatedAt: snap.CreatedAt,
		Method:            pm.Method,
		Pooled:            true,
		CreatedAt:         time.Now().UTC(),
		DiskBytes:         disk,
		InitialDiskBytes:  disk,
		DeltaBytes:        0,
	}
	meta.DurationMS = float64(time.Since(claimedAt).Microseconds()) / 1000
	tmp := filepath.Join(claimingDir, "fork.json.tmp")
	if err := writeJSON(tmp, meta); err != nil {
		_, _, _ = p.movePoolEntryToTrash(claimingDir)
		return nil, false, stale, staleInputs, true, err
	}
	if err := moveAway(tmp, filepath.Join(claimingDir, "fork.json")); err != nil {
		_, _, _ = p.movePoolEntryToTrash(claimingDir)
		return nil, false, stale, staleInputs, true, err
	}
	if err := moveAway(claimingDir, dir); err != nil {
		_, _, _ = p.movePoolEntryToTrash(claimingDir)
		return nil, false, stale, staleInputs, true, err
	}
	meta.Path = dir
	meta.Stale = stale
	meta.StaleInputs = staleInputs
	return meta, true, stale, staleInputs, true, nil
}

func (p *Project) PoolWarm(ctx context.Context, o PoolWarmOptions) (*PoolWarmResult, error) {
	start := time.Now()
	if o.Snapshot == "" {
		o.Snapshot = "base"
	}
	if err := checkName("snapshot", o.Snapshot); err != nil {
		return nil, err
	}
	target, err := p.ResolvePoolSize(o.Size)
	if err != nil {
		return nil, err
	}
	if o.Size == nil && target == 0 {
		return nil, errorf(ErrUsage, "pool warm needs --size or configured pool.size / DOPPEL_POOL_SIZE")
	}
	snap, err := p.loadSnapshot(ctx, o.Snapshot)
	if err != nil {
		return nil, err
	}
	if snap.Name != "" {
		o.Snapshot = snap.Name
	}
	unlockPool, err := p.lockPoolWarm(ctx, o.Snapshot)
	if err != nil {
		return nil, err
	}
	defer unlockPool()

	res := &PoolWarmResult{Snapshot: o.Snapshot, Target: target}
	if target > 0 {
		if _, err := p.ownPoolDir(o.Snapshot, true); err != nil {
			return nil, err
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		created, done, method, disk, ready, invalidated, stepErr := p.warmOneStep(ctx, o.Snapshot, target)
		if created {
			res.Created++
		}
		res.Invalidated += invalidated
		res.Ready = ready
		if method != "" {
			res.Method = method
		}
		res.DiskBytes = disk
		if stepErr != nil {
			res.DurationMS = time.Since(start).Milliseconds()
			return res, stepErr
		}
		if done {
			break
		}
	}
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

func (p *Project) warmOneStep(ctx context.Context, snapshot string, target int) (created bool, done bool, method clone.Method, diskBytes int64, ready int, invalidated int, err error) {
	unlockSnap, err := p.lockSnapshot(ctx, snapshot, false)
	if err != nil {
		return false, false, "", 0, 0, 0, err
	}
	defer unlockSnap()

	snap, err := p.LoadSnapshot(snapshot)
	if err != nil {
		return false, false, "", 0, 0, 0, err
	}
	stale, _ := p.staleness(snap.Inputs)
	if stale == inputs.Stale {
		inv, _, ierr := p.invalidatePool(snapshot, time.Time{}, true)
		if ierr != nil {
			return false, false, "", 0, 0, inv, ierr
		}
		return false, false, "", 0, 0, inv, errorf(ErrSnapshotStale, "snapshot %q inputs changed since it was built; rebuild the snapshot before warming its pool", snapshot)
	}
	inv, _, ierr := p.invalidatePool(snapshot, snap.CreatedAt, true)
	if ierr != nil {
		return false, false, "", 0, 0, inv, ierr
	}
	_ = os.Remove(p.snapshotPoolDir(snapshot))

	poolDir, err := p.ownPoolDir(snapshot, target > 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && target == 0 {
			return false, true, "", 0, 0, inv, nil
		}
		return false, false, "", 0, 0, inv, err
	}

	wantTag := buildTag(snap.CreatedAt)
	copyOnly := os.Getenv("DOPPEL_CLONE") == string(clone.Copy)
	readyNames, lastMethod, curBytes, err := inspectReadyEntries(poolDir, wantTag, copyOnly)
	if err != nil {
		return false, false, "", 0, 0, inv, err
	}
	if len(readyNames) >= target {
		if len(readyNames) > target {
			trashes, err := p.ownDir(".trash", true)
			if err != nil {
				return false, false, "", 0, len(readyNames), inv, err
			}
			unlockClaim, err := p.lockPoolClaim(snapshot)
			if err != nil {
				return false, false, "", 0, len(readyNames), inv, err
			}
			var rerr error
			readyNames, lastMethod, curBytes, rerr = inspectReadyEntries(poolDir, wantTag, copyOnly)
			if rerr != nil {
				unlockClaim()
				return false, false, "", 0, 0, inv, rerr
			}
			var trashed []string
			var trimErr error
			for len(readyNames) > target {
				last := readyNames[len(readyNames)-1]
				readyNames = readyNames[:len(readyNames)-1]
				tp := filepath.Join(trashes, "pool-"+randomHex(8))
				if merr := moveAway(filepath.Join(poolDir, last), tp); merr == nil {
					trashed = append(trashed, tp)
					inv++
				} else if !errors.Is(merr, os.ErrNotExist) && trimErr == nil {
					trimErr = merr
				}
			}
			unlockClaim()
			for _, tp := range trashed {
				_ = removeAll(tp)
			}
			if rr, lm, cb, rerr := inspectReadyEntries(poolDir, wantTag, copyOnly); rerr == nil {
				readyNames, lastMethod, curBytes = rr, lm, cb
			} else if trimErr != nil {
				return false, false, lastMethod, curBytes, len(readyNames), inv, trimErr
			} else {
				return false, false, lastMethod, curBytes, len(readyNames), inv, rerr
			}
			if len(readyNames) > target && trimErr != nil {
				return false, false, lastMethod, curBytes, len(readyNames), inv, trimErr
			}
		}
		if len(readyNames) >= target {
			return false, true, lastMethod, curBytes, len(readyNames), inv, nil
		}
	}

	buildDir := filepath.Join(poolDir, "building-"+randomHex(8))
	var entryBytes int64
	method, entryBytes, err = clone.DirWithSize(snap.Path, buildDir, forkCloneOptions(snap.State.Type))
	if err != nil {
		_, _, _ = p.movePoolEntryToTrash(buildDir)
		return false, false, "", 0, len(readyNames), inv, snapshotLinkProblem(snap.Name, err)
	}
	if rerr := os.Remove(filepath.Join(buildDir, files.ManifestName)); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		_, _, _ = p.movePoolEntryToTrash(buildDir)
		return false, false, "", 0, len(readyNames), inv, rerr
	}
	if rerr := removeStateDump(buildDir); rerr != nil {
		_, _, _ = p.movePoolEntryToTrash(buildDir)
		return false, false, "", 0, len(readyNames), inv, rerr
	}
	cfgPath := ""
	if p.Config != nil && p.ConfigFile != "" {
		cfgPath = filepath.Join(p.Config.Dir, p.ConfigFile)
	}
	pm := poolEntryMeta{
		Snapshot:          snap.Name,
		SnapshotCreatedAt: snap.CreatedAt,
		Method:            method,
		CreatedAt:         time.Now().UTC(),
		DiskBytes:         entryBytes,
		ConfigPath:        cfgPath,
		LinksChecked:      true,
	}
	if werr := writeJSON(filepath.Join(buildDir, poolEntryMetaFile), pm); werr != nil {
		_, _, _ = p.movePoolEntryToTrash(buildDir)
		return false, false, "", 0, len(readyNames), inv, werr
	}
	readyName := poolEntryName(wantTag, method, randomHex(8))
	if rerr := moveAway(buildDir, filepath.Join(poolDir, readyName)); rerr != nil {
		_, _, _ = p.movePoolEntryToTrash(buildDir)
		return false, false, "", 0, len(readyNames), inv, rerr
	}
	readyNames, lastMethod, curBytes, _ = inspectReadyEntries(poolDir, wantTag, copyOnly)
	if len(readyNames) >= target {
		return true, true, lastMethod, curBytes, len(readyNames), inv, nil
	}
	return true, false, lastMethod, curBytes, len(readyNames), inv, nil
}

func inspectReadyEntries(poolDir, wantTag string, copyOnly bool) (ready []string, lastMethod clone.Method, diskBytes int64, err error) {
	entries, err := os.ReadDir(poolDir)
	if err != nil {
		return nil, "", 0, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		tag, method, ok := parsePoolEntryName(e.Name())
		if !ok || tag != wantTag {
			continue
		}
		if copyOnly && method != clone.Copy {
			continue
		}
		ready = append(ready, e.Name())
		lastMethod = method
		var pm poolEntryMeta
		entryPath := filepath.Join(poolDir, e.Name())
		if readJSON(filepath.Join(entryPath, poolEntryMetaFile), &pm) == nil && pm.DiskBytes > 0 {
			diskBytes += pm.DiskBytes
		} else {
			diskBytes += dirBytes(entryPath)
		}
	}
	sort.Strings(ready)
	return ready, lastMethod, diskBytes, nil
}

func (p *Project) PoolStatus(ctx context.Context, snapshot string) ([]PoolStatus, error) {
	target, err := p.ResolvePoolSize(nil)
	if err != nil {
		return nil, err
	}
	if snapshot != "" {
		if err := checkName("snapshot", snapshot); err != nil {
			return nil, err
		}
		snap, err := p.loadSnapshot(ctx, snapshot)
		if err != nil {
			return nil, err
		}
		if snap.Name != "" {
			snapshot = snap.Name
		}
		st, err := p.snapshotPoolStatus(snapshot, target)
		if err != nil {
			return nil, err
		}
		return []PoolStatus{st}, nil
	}
	poolRoot, poolErr := p.ownPoolDir("", false)
	if poolErr != nil && !errors.Is(poolErr, os.ErrNotExist) {
		return nil, poolErr
	}
	seen := map[string]bool{}
	var seenPoolInfo []os.FileInfo
	var names []string
	if snaps, err := os.ReadDir(filepath.Join(p.Store, "snapshots")); err == nil {
		for _, e := range snaps {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				seen[e.Name()] = true
				names = append(names, e.Name())
				if poolErr == nil {
					if info, serr := os.Lstat(filepath.Join(poolRoot, e.Name())); serr == nil {
						seenPoolInfo = append(seenPoolInfo, info)
					}
				}
			}
		}
	}
	if poolErr == nil {
		if pools, rerr := os.ReadDir(poolRoot); rerr == nil {
			for _, e := range pools {
				if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || seen[e.Name()] {
					continue
				}
				info, serr := os.Lstat(filepath.Join(poolRoot, e.Name()))
				dup := false
				if serr == nil {
					for _, prev := range seenPoolInfo {
						if os.SameFile(info, prev) {
							dup = true
							break
						}
					}
					if !dup {
						seenPoolInfo = append(seenPoolInfo, info)
					}
				}
				if !dup {
					seen[e.Name()] = true
					names = append(names, e.Name())
				}
			}
		}
	}
	sort.Strings(names)
	out := make([]PoolStatus, 0, len(names))
	for _, name := range names {
		st, err := p.snapshotPoolStatus(name, target)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func (p *Project) snapshotPoolStatus(snapshot string, target int) (PoolStatus, error) {
	st := PoolStatus{Snapshot: snapshot, Target: target}
	snap, serr := p.LoadSnapshot(snapshot)
	wantTag := ""
	stale := false
	if serr == nil {
		wantTag = buildTag(snap.CreatedAt)
		st.Stale, st.StaleInputs = p.staleness(snap.Inputs)
		stale = st.Stale == inputs.Stale
	} else if !hasCode(serr, ErrSnapshotNotFound) {
		return st, serr
	}
	poolDir, err := p.ownPoolDir(snapshot, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, err
	}
	entries, err := os.ReadDir(poolDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, err
	}
	wantCopyOnly := os.Getenv("DOPPEL_CLONE") == string(clone.Copy)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		tag, method, ok := parsePoolEntryName(e.Name())
		if !ok {
			continue
		}
		entryPath := filepath.Join(poolDir, e.Name())
		var pm poolEntryMeta
		var size int64
		if readJSON(filepath.Join(entryPath, poolEntryMetaFile), &pm) == nil && pm.DiskBytes > 0 {
			size = pm.DiskBytes
		} else {
			size = dirBytes(entryPath)
		}
		st.DiskBytes += size
		if !stale && wantTag != "" && tag == wantTag && (!wantCopyOnly || method == clone.Copy) {
			st.Ready++
		} else {
			st.StaleEntries++
		}
	}
	return st, nil
}

func (p *Project) PoolClear(ctx context.Context, snapshot string) (*PoolClearResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	res := &PoolClearResult{Snapshots: []string{}}
	if snapshot != "" {
		if err := checkName("snapshot", snapshot); err != nil {
			return nil, err
		}
		if snap, err := p.LoadSnapshot(snapshot); err == nil && snap.Name != "" {
			snapshot = snap.Name
		}
		if _, err := p.ownPoolDir("", false); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return res, nil
			}
			return nil, err
		}
		if _, err := p.ownPoolDir(snapshot, false); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return res, nil
			}
			return nil, err
		}
		unlockPool, err := p.lockPoolWarm(ctx, snapshot)
		if err != nil {
			return nil, err
		}
		defer unlockPool()
		removed, freed, err := p.invalidatePool(snapshot, time.Time{}, true)
		if err != nil {
			return nil, err
		}
		if removed > 0 {
			res.Snapshots = append(res.Snapshots, snapshot)
			res.Removed = removed
			res.FreedBytes = freed
		}
		_ = os.Remove(p.snapshotPoolDir(snapshot))
		return res, nil
	}
	poolRoot, err := p.ownPoolDir("", false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, nil
		}
		return nil, err
	}
	entries, err := os.ReadDir(poolRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return res, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		unlockPool, err := p.lockPoolWarm(ctx, e.Name())
		if err != nil {
			return nil, err
		}
		removed, freed, ierr := p.invalidatePool(e.Name(), time.Time{}, true)
		_ = os.Remove(filepath.Join(poolRoot, e.Name()))
		unlockPool()
		if ierr != nil {
			return nil, ierr
		}
		if removed > 0 {
			res.Snapshots = append(res.Snapshots, e.Name())
			res.Removed += removed
			res.FreedBytes += freed
		}
	}
	sort.Strings(res.Snapshots)
	return res, nil
}

func (p *Project) sweepStalePools() {
	if poolRoot, err := p.ownPoolDir("", false); err == nil {
		if entries, rerr := os.ReadDir(poolRoot); rerr == nil {
			for _, e := range entries {
				name := e.Name()
				if !e.IsDir() || strings.HasPrefix(name, ".") {
					continue
				}
				unlockWarm, ok, werr := p.tryLockPoolWarm(name)
				if werr != nil || !ok {
					continue
				}
				if _, perr := os.Lstat(p.publicationFile(name)); perr == nil {
					unlockWarm()
					continue
				}
				sl, serr := lock.Try(filepath.Join(p.Store, "snapshots", ".locks", name+".lock"), false)
				if serr != nil {
					unlockWarm()
					continue
				}
				snap, lerr := p.LoadSnapshot(name)
				keep := time.Time{}
				if lerr == nil {
					if stale, _ := p.staleness(snap.Inputs); stale != inputs.Stale {
						keep = snap.CreatedAt
					}
				}
				_, _, _ = p.invalidatePool(name, keep, true)
				if keep.IsZero() {
					_ = os.Remove(filepath.Join(poolRoot, name))
				}
				sl.Unlock()
				unlockWarm()
			}
		}
	}
	if claimRoot, err := p.ownDir(".claiming", false); err == nil {
		if claims, rerr := os.ReadDir(claimRoot); rerr == nil {
			for _, c := range claims {
				claimedAt, ok := parseClaimTime(c.Name())
				if ok && time.Since(claimedAt) >= abandonedPoolBuildAge {
					_ = removeAll(filepath.Join(claimRoot, c.Name()))
				}
			}
		}
	}
}

func (p *Project) listingPools() []PoolStatus {
	target, _ := p.ResolvePoolSize(nil)
	if _, err := p.ownPoolDir("", false); target == 0 && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	statuses, err := p.PoolStatus(context.Background(), "")
	if err != nil {
		return nil
	}
	var out []PoolStatus
	for _, st := range statuses {
		if st.Target > 0 || st.Ready > 0 || st.StaleEntries > 0 || st.DiskBytes > 0 {
			out = append(out, st)
		}
	}
	return out
}
