package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func TestResolvePoolSize(t *testing.T) {
	t.Setenv("DOPPEL_POOL_SIZE", "")
	p := &Project{Config: &config.Config{}}
	if got, err := p.ResolvePoolSize(nil); err != nil || got != 0 {
		t.Fatalf("default = (%d, %v), want (0, nil)", got, err)
	}
	p.Config.Pool.Size = 3
	if got, err := p.ResolvePoolSize(nil); err != nil || got != 3 {
		t.Fatalf("config = (%d, %v), want (3, nil)", got, err)
	}
	t.Setenv("DOPPEL_POOL_SIZE", "2")
	if got, err := p.ResolvePoolSize(nil); err != nil || got != 2 {
		t.Fatalf("env = (%d, %v), want (2, nil)", got, err)
	}
	if got, err := p.ResolvePoolSize(intPtr(5)); err != nil || got != 5 {
		t.Fatalf("override = (%d, %v), want (5, nil)", got, err)
	}
	if got, err := p.ResolvePoolSize(intPtr(0)); err != nil || got != 0 {
		t.Fatalf("override zero = (%d, %v), want (0, nil)", got, err)
	}
	for _, bad := range []*int{intPtr(-1), intPtr(config.MaxPoolSize + 1)} {
		if _, err := p.ResolvePoolSize(bad); !hasCode(err, ErrUsage) {
			t.Fatalf("override %d = %v, want %s", *bad, err, ErrUsage)
		}
	}
	for _, badEnv := range []string{"nope", "-1", "65"} {
		t.Setenv("DOPPEL_POOL_SIZE", badEnv)
		if _, err := p.ResolvePoolSize(nil); !hasCode(err, ErrUsage) {
			t.Fatalf("env %q = %v, want %s", badEnv, err, ErrUsage)
		}
	}
	t.Setenv("DOPPEL_POOL_SIZE", "")
	for _, badCfg := range []int{-1, config.MaxPoolSize + 1} {
		p.Config.Pool.Size = badCfg
		if _, err := p.ResolvePoolSize(nil); !hasCode(err, ErrUsage) {
			t.Fatalf("config %d = %v, want %s", badCfg, err, ErrUsage)
		}
	}
}

func makePoolProject(t *testing.T, extraState bool) (*Project, *SnapshotMeta) {
	t.Helper()
	dir := t.TempDir()
	seed := filepath.Join(dir, "seed.sql")
	if err := os.WriteFile(seed, []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "doppel.json")
	cfgBody := `{"name":"pooltest","state":{"type":"sqlite"},"snapshot":{"inputs":["seed.sql"]},"app":{"command":["unused"]},"scenarios":{"default":{"command":["unused"]}}}`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Open(cfgPath, filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	snap, err := p.LoadSnapshot("base")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap.Path, files.ManifestName), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap.Path, stateDumpName), []byte("dump"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap.Path, "state", "app.db"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if extraState {
		snap.State = config.State{Type: "postgres"}
		if err := os.WriteFile(filepath.Join(snap.Path, "state", "postmaster.pid"), []byte("12345\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(snap.Path, "state", "pg_stat_tmp"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(snap.Path, "state", "pg_stat_tmp", "stale.stat"), []byte("tmp"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(snap.Path, "state", "base", "pgsql_tmp"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(snap.Path, "state", "base", "pgsql_tmp", "pgsql_tmp1"), []byte("tmp"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fp, _, err := p.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	snap.Inputs = fp
	snap.DiskBytes = dirBytes(snap.Path)
	if err := writeJSON(filepath.Join(snap.Path, "snapshot.json"), snap); err != nil {
		t.Fatal(err)
	}
	return p, snap
}

func TestPoolWarmClaimStatusAndClear(t *testing.T) {
	ctx := context.Background()
	p, _ := makePoolProject(t, true)

	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base"}); !hasCode(err, ErrUsage) {
		t.Fatalf("PoolWarm without size = %v, want %s", err, ErrUsage)
	}

	st, err := p.PoolStatus(ctx, "base")
	if err != nil || len(st) != 1 || st[0].Ready != 0 || st[0].StaleEntries != 0 {
		t.Fatalf("initial status = (%+v, %v)", st, err)
	}

	warm, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(3)})
	if err != nil {
		t.Fatal(err)
	}
	if warm.Created != 3 || warm.Ready != 3 || warm.Target != 3 || warm.DiskBytes == 0 {
		t.Fatalf("warm result = %+v", warm)
	}

	listing, err := p.List()
	if err != nil || len(listing.Pool) != 1 || listing.Pool[0].Ready != 3 {
		t.Fatalf("List.Pool = (%+v, %v)", listing.Pool, err)
	}

	fork, err := p.Fork(ctx, "base", "claimed-one")
	if err != nil {
		t.Fatal(err)
	}
	if !fork.Pooled || fork.DiskBytes == 0 || fork.InitialDiskBytes != fork.DiskBytes || fork.DeltaBytes != 0 {
		t.Fatalf("claimed fork meta = %+v", fork)
	}
	for _, excluded := range []string{
		filepath.Join(fork.Path, files.ManifestName),
		filepath.Join(fork.Path, stateDumpName),
		filepath.Join(fork.Path, poolEntryMetaFile),
		filepath.Join(fork.Path, "state", "postmaster.pid"),
		filepath.Join(fork.Path, "state", "pg_stat_tmp", "stale.stat"),
		filepath.Join(fork.Path, "state", "base", "pgsql_tmp", "pgsql_tmp1"),
	} {
		if _, err := os.Stat(excluded); !os.IsNotExist(err) {
			t.Fatalf("claimed fork kept excluded file %s", excluded)
		}
	}

	st, err = p.PoolStatus(ctx, "base")
	if err != nil || len(st) != 1 || st[0].Ready != 2 {
		t.Fatalf("status after claim = (%+v, %v)", st, err)
	}

	cleared, err := p.PoolClear(ctx, "base")
	if err != nil || cleared.Removed != 2 || cleared.FreedBytes == 0 {
		t.Fatalf("PoolClear = (%+v, %v)", cleared, err)
	}
	st, err = p.PoolStatus(ctx, "base")
	if err != nil || st[0].Ready != 0 || st[0].DiskBytes != 0 {
		t.Fatalf("status after clear = (%+v, %v)", st, err)
	}
	if left := storeFiles(t, p, ".trash"); len(left) != 0 {
		t.Fatalf("trash not drained: %v", left)
	}
}

func TestPoolConcurrentAtomicClaims(t *testing.T) {
	ctx := context.Background()
	p, _ := makePoolProject(t, false)
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(4)}); err != nil {
		t.Fatal(err)
	}

	const workers = 6
	metas := make([]*ForkMeta, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			metas[i], errs[i] = p.Fork(ctx, "base", fmt.Sprintf("f-%d", i))
		})
	}
	wg.Wait()

	pooled := 0
	direct := 0
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d: %v", i, errs[i])
		}
		loaded, err := p.LoadFork(metas[i].Name)
		if err != nil {
			t.Fatalf("LoadFork(%s): %v", metas[i].Name, err)
		}
		if loaded.Pooled {
			pooled++
		} else {
			direct++
		}
	}
	if pooled != 4 || direct != 2 {
		t.Fatalf("pooled=%d direct=%d, want pooled=4 direct=2", pooled, direct)
	}
	st, err := p.PoolStatus(ctx, "base")
	if err != nil || len(st) != 1 || st[0].Ready != 0 {
		t.Fatalf("status after exhausting pool = (%+v, %v)", st, err)
	}
}

func TestPoolInvalidationOnInputChangeReplaceAndRemove(t *testing.T) {
	ctx := context.Background()
	p, first := makePoolProject(t, false)
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(2)}); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(p.Config.Dir, "seed.sql"), []byte("SELECT 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := p.PoolStatus(ctx, "base")
	if err != nil || st[0].Stale != inputs.Stale || st[0].Ready != 0 || st[0].StaleEntries != 2 {
		t.Fatalf("stale PoolStatus = (%+v, %v)", st, err)
	}
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(2)}); !hasCode(err, ErrSnapshotStale) {
		t.Fatalf("PoolWarm stale = %v, want %s", err, ErrSnapshotStale)
	}
	st, err = p.PoolStatus(ctx, "base")
	if err != nil || st[0].Ready != 0 || st[0].StaleEntries != 0 {
		t.Fatalf("status after stale invalidation = (%+v, %v)", st, err)
	}

	_ = buildFixture(t, p, "base", first.CreatedAt.Add(time.Second), replaceExisting)
	second, err := p.LoadSnapshot("base")
	if err != nil {
		t.Fatal(err)
	}
	fp, _, err := p.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	second.Inputs = fp
	if err := writeJSON(filepath.Join(second.Path, "snapshot.json"), second); err != nil {
		t.Fatal(err)
	}
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(2)}); err != nil {
		t.Fatal(err)
	}

	_ = buildFixture(t, p, "base", second.CreatedAt.Add(time.Second), replaceExisting)
	third, err := p.LoadSnapshot("base")
	if err != nil {
		t.Fatal(err)
	}
	third.Inputs = fp
	if err := writeJSON(filepath.Join(third.Path, "snapshot.json"), third); err != nil {
		t.Fatal(err)
	}
	st, err = p.PoolStatus(ctx, "base")
	if err != nil || st[0].Ready != 0 || st[0].StaleEntries != 0 {
		t.Fatalf("replaceExisting did not invalidate old pool: %+v %v", st, err)
	}

	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(2)}); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveSnapshot(ctx, "base"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.snapshotPoolDir("base")); !os.IsNotExist(err) {
		t.Fatalf("RemoveSnapshot left pool dir: %v", err)
	}
}

func TestPoolRetiredBuildSafetyForForkBuildOf(t *testing.T) {
	ctx := context.Background()
	p, first := makePoolProject(t, false)
	if _, err := p.Fork(ctx, "base", "pinned"); err != nil {
		t.Fatal(err)
	}
	_ = buildFixture(t, p, "base", first.CreatedAt.Add(time.Second), replaceExisting)
	second, err := p.LoadSnapshot("base")
	if err != nil {
		t.Fatal(err)
	}
	second.Inputs = first.Inputs
	if err := writeJSON(filepath.Join(second.Path, "snapshot.json"), second); err != nil {
		t.Fatal(err)
	}
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(2)}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Config.Dir, "seed.sql"), []byte("SELECT 3;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctrl, err := p.forkBuildOf(ctx, first, "ctrl")
	if err != nil {
		t.Fatal(err)
	}
	if !ctrl.SnapshotCreatedAt.Equal(first.CreatedAt) || ctrl.Pooled {
		t.Fatalf("control fork = %+v, want retired build non-pooled", ctrl)
	}
	entries, err := os.ReadDir(p.snapshotPoolDir("base"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("forkBuildOf disturbed current build pool entries: entries=%v err=%v", entries, err)
	}
}

func TestPoolRespectsCopyEnvOverride(t *testing.T) {
	ctx := context.Background()
	p, snap := makePoolProject(t, false)
	fakePool := filepath.Join(p.snapshotPoolDir("base"), poolEntryName(buildTag(snap.CreatedAt), clone.Clonefile, "deadbeef"))
	if err := os.MkdirAll(filepath.Join(fakePool, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(fakePool, poolEntryMetaFile), poolEntryMeta{
		Snapshot:          snap.Name,
		SnapshotCreatedAt: snap.CreatedAt,
		Method:            clone.Clonefile,
		CreatedAt:         time.Now().UTC(),
		DiskBytes:         128,
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOPPEL_CLONE", "copy")
	fork, err := p.Fork(ctx, "base", "direct-copy")
	if err != nil {
		t.Fatal(err)
	}
	if fork.Pooled || fork.Method != clone.Copy {
		t.Fatalf("DOPPEL_CLONE=copy claimed non-copy pool entry: %+v", fork)
	}
}

func TestPoolRejectsSymlink(t *testing.T) {
	ctx := context.Background()
	p, _ := makePoolProject(t, false)
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.forksRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	linkDirectory(t, outside, p.poolRoot())
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(1)}); err == nil {
		t.Fatal("PoolWarm succeeded through symlinked .pool directory")
	}
	if _, err := p.PoolStatus(ctx, "base"); err == nil {
		t.Fatal("PoolStatus succeeded through symlinked .pool directory")
	}
	if _, err := p.PoolClear(ctx, "base"); err == nil {
		t.Fatal("PoolClear succeeded through symlinked .pool directory")
	}
	if _, err := p.Fork(ctx, "base", "victim"); err == nil {
		t.Fatal("Fork succeeded with symlinked .pool directory")
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("sentinel deleted via symlink: %v", err)
	}
}

func TestPoolWarmCopyOnlyIgnoresCoWEntries(t *testing.T) {
	ctx := context.Background()
	p, snap := makePoolProject(t, false)
	fakePool := filepath.Join(p.snapshotPoolDir("base"), poolEntryName(buildTag(snap.CreatedAt), clone.Clonefile, "deadbeef"))
	if err := os.MkdirAll(filepath.Join(fakePool, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(fakePool, poolEntryMetaFile), poolEntryMeta{
		Snapshot:          snap.Name,
		SnapshotCreatedAt: snap.CreatedAt,
		Method:            clone.Clonefile,
		CreatedAt:         time.Now().UTC(),
		DiskBytes:         128,
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOPPEL_CLONE", "copy")
	st, err := p.PoolStatus(ctx, "base")
	if err != nil || len(st) != 1 || st[0].Ready != 0 || st[0].StaleEntries != 1 {
		t.Fatalf("PoolStatus under DOPPEL_CLONE=copy = (%+v, %v), want Ready=0 StaleEntries=1", st, err)
	}
	warm, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(1)})
	if err != nil {
		t.Fatal(err)
	}
	if warm.Created != 1 || warm.Ready != 1 || warm.Method != clone.Copy {
		t.Fatalf("PoolWarm under DOPPEL_CLONE=copy = %+v, want Created=1 Ready=1 Method=copy", warm)
	}
	fork, err := p.Fork(ctx, "base", "claimed-copy")
	if err != nil {
		t.Fatal(err)
	}
	if !fork.Pooled || fork.Method != clone.Copy {
		t.Fatalf("Fork under DOPPEL_CLONE=copy = %+v, want Pooled=true Method=copy", fork)
	}
}

func TestPoolClearRemovesFreshBuildingDirImmediately(t *testing.T) {
	ctx := context.Background()
	p, _ := makePoolProject(t, false)
	buildDir := filepath.Join(p.snapshotPoolDir("base"), "building-deadbeef", "state")
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := p.PoolClear(ctx, "base")
	if err != nil {
		t.Fatal(err)
	}
	if res.Removed != 1 {
		t.Fatalf("PoolClear Removed = %d, want 1", res.Removed)
	}
	if _, err := os.Stat(p.snapshotPoolDir("base")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot pool dir still exists after PoolClear: %v", err)
	}
}

func TestPoolSweepSkipsBusyWarmAndPublish(t *testing.T) {
	ctx := context.Background()
	p, snap := makePoolProject(t, false)
	oldEntry := filepath.Join(p.snapshotPoolDir("base"), poolEntryName(buildTag(snap.CreatedAt.Add(-time.Hour)), clone.Copy, "deadbeef"))
	if err := os.MkdirAll(filepath.Join(oldEntry, "state"), 0o755); err != nil {
		t.Fatal(err)
	}

	unlockWarm, ok, err := p.tryLockPoolWarm("base")
	if err != nil || !ok {
		t.Fatalf("tryLockPoolWarm = (%v, %v)", ok, err)
	}
	p.sweepStalePools()
	unlockWarm()
	if _, err := os.Stat(oldEntry); err != nil {
		t.Fatalf("sweepStalePools removed entry while warm lock held: %v", err)
	}

	unlockSnap, err := p.lockSnapshot(ctx, "base", true)
	if err != nil {
		t.Fatal(err)
	}
	p.sweepStalePools()
	unlockSnap()
	if _, err := os.Stat(oldEntry); err != nil {
		t.Fatalf("sweepStalePools removed entry while exclusive snapshot lock held: %v", err)
	}

	p.sweepStalePools()
	if _, err := os.Stat(oldEntry); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sweepStalePools did not remove stale unlocked entry: %v", err)
	}
}

func TestPoolClaimCorruptEntryFallsBackCleanly(t *testing.T) {
	ctx := context.Background()
	p, snap := makePoolProject(t, false)
	badPool := filepath.Join(p.snapshotPoolDir("base"), poolEntryName(buildTag(snap.CreatedAt), clone.Copy, "badmeta"))
	if err := os.MkdirAll(filepath.Join(badPool, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badPool, poolEntryMetaFile), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	fork, err := p.Fork(ctx, "base", "fallback-fork")
	if err != nil {
		t.Fatal(err)
	}
	if fork.Pooled {
		t.Fatalf("fork.Pooled = true after corrupt pool metadata, want fallback direct fork")
	}
	if left := storeFiles(t, p, ".claiming"); len(left) != 0 {
		t.Fatalf(".claiming not empty after corrupt entry fallback: %v", left)
	}
}

func TestPoolSweepKeepsOldMtimeActiveClaimAndSweepsExpiredClaim(t *testing.T) {
	ctx := context.Background()
	p, _ := makePoolProject(t, false)

	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(1)}); err != nil {
		t.Fatal(err)
	}
	poolDir := p.snapshotPoolDir("base")
	entries, err := os.ReadDir(poolDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = (%v, %v), want 1 ready entry", entries, err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(poolDir, entries[0].Name()), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	fork, err := p.Fork(ctx, "base", "aged-claim")
	if err != nil {
		t.Fatal(err)
	}
	if !fork.Pooled {
		t.Fatalf("aged-claim Pooled = false, want true")
	}

	claimRoot, err := p.ownDir(".claiming", true)
	if err != nil {
		t.Fatal(err)
	}
	activeClaim := filepath.Join(claimRoot, claimStagingName(time.Now()))
	if err := os.MkdirAll(filepath.Join(activeClaim, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(activeClaim, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	expiredClaim := filepath.Join(claimRoot, claimStagingName(time.Now().Add(-10*time.Minute)))
	if err := os.MkdirAll(filepath.Join(expiredClaim, "state"), 0o755); err != nil {
		t.Fatal(err)
	}

	p.sweepStalePools()

	if _, err := os.Stat(activeClaim); err != nil {
		t.Fatalf("sweepStalePools deleted fresh active claim despite recent claim name: %v", err)
	}
	if _, err := os.Stat(expiredClaim); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sweepStalePools did not remove expired claim: %v", err)
	}
	if _, err := os.Stat(claimRoot); err != nil {
		t.Fatalf("sweepStalePools removed .claiming root: %v", err)
	}
}

func TestPoolWarmTrimShrinksToTargetAndZero(t *testing.T) {
	ctx := context.Background()
	p, _ := makePoolProject(t, false)
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(3)}); err != nil {
		t.Fatal(err)
	}
	shrink, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(1)})
	if err != nil {
		t.Fatal(err)
	}
	if shrink.Ready != 1 || shrink.Invalidated != 2 {
		t.Fatalf("shrink to 1 = %+v, want Ready=1 Invalidated=2", shrink)
	}
	zero, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(0)})
	if err != nil {
		t.Fatal(err)
	}
	if zero.Ready != 0 || zero.Invalidated != 1 {
		t.Fatalf("shrink to 0 = %+v, want Ready=0 Invalidated=1", zero)
	}
}

func TestListComputesDiskBytesForLegacyMetadata(t *testing.T) {
	p, snap := makePoolProject(t, false)
	ctx := context.Background()
	fork, err := p.Fork(ctx, "base", "legacy-fork")
	if err != nil {
		t.Fatal(err)
	}

	snap.DiskBytes = 0
	snap.Path = ""
	if err := writeJSONAtomic(filepath.Join(p.snapshotDir("base"), "snapshot.json"), snap); err != nil {
		t.Fatal(err)
	}
	fork.DiskBytes = 0
	fork.Path = ""
	if err := writeJSONAtomic(filepath.Join(p.forkDir("legacy-fork"), "fork.json"), fork); err != nil {
		t.Fatal(err)
	}

	l, err := p.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Snapshots) != 1 || l.Snapshots[0].DiskBytes <= 0 {
		t.Fatalf("Snapshots legacy DiskBytes = %+v, want > 0", l.Snapshots)
	}
	if len(l.Forks) != 1 || l.Forks[0].DiskBytes <= 0 {
		t.Fatalf("Forks legacy DiskBytes = %+v, want > 0", l.Forks)
	}
}

func TestPoolCanonicalizesSnapshotCase(t *testing.T) {
	dir := t.TempDir()
	seed := filepath.Join(dir, "seed.sql")
	if err := os.WriteFile(seed, []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "doppel.json")
	cfgBody := `{"name":"poolcase","state":{"type":"sqlite"},"snapshot":{"inputs":["seed.sql"]},"app":{"command":["unused"]},"scenarios":{"default":{"command":["unused"]}}}`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Open(cfgPath, filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = buildFixture(t, p, "Base", time.Now().UTC(), keepExisting)
	snap, err := p.LoadSnapshot("Base")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap.Path, "state", "app.db"), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	fp, _, err := p.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	snap.Inputs = fp
	snap.DiskBytes = dirBytes(snap.Path)
	if err := writeJSON(filepath.Join(snap.Path, "snapshot.json"), snap); err != nil {
		t.Fatal(err)
	}
	if _, err := p.LoadSnapshot("base"); err != nil {
		t.Skip("filesystem is case-sensitive")
	}

	ctx := context.Background()
	warm, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(1)})
	if err != nil {
		t.Fatal(err)
	}
	if warm.Snapshot != "Base" || warm.Ready != 1 {
		t.Fatalf("PoolWarm = %+v, want Snapshot=Base Ready=1", warm)
	}
	statuses, err := p.PoolStatus(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].Snapshot != "Base" || statuses[0].Ready != 1 {
		t.Fatalf("PoolStatus = %+v, want single row for Base", statuses)
	}
	cleared, err := p.PoolClear(ctx, "base")
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Removed != 1 || len(cleared.Snapshots) != 1 || cleared.Snapshots[0] != "Base" {
		t.Fatalf("PoolClear = %+v, want Snapshots=[Base] Removed=1", cleared)
	}
}

func TestPoolCaseOnlySnapshotReplaceDoesNotDuplicateStatus(t *testing.T) {
	dir := t.TempDir()
	probeA := filepath.Join(dir, "caseProbeA")
	if err := os.WriteFile(probeA, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	infoA, errA := os.Stat(probeA)
	infoB, errB := os.Stat(filepath.Join(dir, "caseprobea"))
	caseInsensitive := errA == nil && errB == nil && os.SameFile(infoA, infoB)

	if err := os.WriteFile(filepath.Join(dir, "seed.sql"), []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "doppel.json")
	cfgBody := fmt.Sprintf(`{"name":"poolreplacecase","state":{"type":"sqlite"},"snapshot":{"inputs":["seed.sql"]},"app":{"command":[%q,"-test.run=^TestConcurrencyHelperApp$"],"ready":{"path":"/health","timeout":"10s"}},"scenarios":{"default":{"command":[%q,"-test.run=^TestConcurrencyHelperScenario$"]}}}`, os.Args[0], os.Args[0])
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Open(cfgPath, filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := p.Snapshot(ctx, "Base", SnapshotOptions{}); err != nil {
		t.Fatal(err)
	}
	one := 1
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "Base", Size: &one}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Snapshot(ctx, "base", SnapshotOptions{Replace: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: &one}); err != nil {
		t.Fatal(err)
	}
	statuses, err := p.PoolStatus(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	list, err := p.List()
	if err != nil {
		t.Fatal(err)
	}
	if !caseInsensitive {
		if len(statuses) != 2 || statuses[0].Snapshot != "Base" || statuses[0].Ready != 1 || statuses[1].Snapshot != "base" || statuses[1].Ready != 1 {
			t.Fatalf("PoolStatus on case-sensitive FS = %+v, want two distinct rows Base and base with Ready=1", statuses)
		}
		if len(list.Snapshots) != 2 || len(list.Pool) != 2 || list.Pool[0].Ready != 1 || list.Pool[1].Ready != 1 {
			t.Fatalf("List on case-sensitive FS = snapshots:%+v pool:%+v", list.Snapshots, list.Pool)
		}
		return
	}
	if len(statuses) != 1 || statuses[0].Snapshot != "base" || statuses[0].Ready != 1 {
		t.Fatalf("PoolStatus after case-only replace = %+v, want single row base Ready=1", statuses)
	}
	if len(list.Snapshots) != 1 || list.Snapshots[0].Name != "base" || len(list.Pool) != 1 || list.Pool[0].Snapshot != "base" || list.Pool[0].Ready != 1 {
		t.Fatalf("List after case-only replace = snapshots:%+v pool:%+v", list.Snapshots, list.Pool)
	}

	if _, err := p.PoolClear(ctx, "base"); err != nil {
		t.Fatal(err)
	}
	snap, err := p.LoadSnapshot("base")
	if err != nil {
		t.Fatal(err)
	}
	legacyPoolDir := filepath.Join(p.Store, "forks", ".pool", "Base")
	readyEntry := filepath.Join(legacyPoolDir, poolEntryName(buildTag(snap.CreatedAt), clone.Copy, "legacy01"))
	if err := os.MkdirAll(readyEntry, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(readyEntry, poolEntryMetaFile), poolEntryMeta{
		Snapshot:          snap.Name,
		SnapshotCreatedAt: snap.CreatedAt,
		Method:            clone.Copy,
		CreatedAt:         time.Now().UTC(),
		DiskBytes:         512,
		ConfigPath:        cfgPath,
	}); err != nil {
		t.Fatal(err)
	}
	statuses, err = p.PoolStatus(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0].Snapshot != "base" || statuses[0].Ready != 1 {
		t.Fatalf("PoolStatus with mismatched pool dir case = %+v, want single row base Ready=1", statuses)
	}
}
