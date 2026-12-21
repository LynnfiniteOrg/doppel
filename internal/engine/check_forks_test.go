package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
)

func TestCheckForksOverlapLargeCopies(t *testing.T) {
	for _, tc := range []struct {
		name, state   string
		bytes, forkMS int64
	}{
		{"sqlite", "sqlite", 16 << 20, 25},
		{"drained", "sqlite", 16 << 20, 25},
		{"leftovers", "sqlite", 16 << 20, 25},
		{"ready", "sqlite", 16 << 20, 35},
		{"copy-only", "sqlite", 16 << 20, 25},
		{"postgres", "postgres", 16 << 20, 25},
		{"small", "sqlite", 1 << 20, 35},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, snap := makePoolProject(t, tc.state == "postgres")
			if tc.name != "sqlite" && tc.name != "postgres" && tc.name != "small" {
				dir, err := p.ownPoolDir(snap.Name, true)
				if err != nil {
					t.Fatal(err)
				}
				current := buildTag(snap.CreatedAt)
				entries := map[string]bool{
					poolEntryName(buildTag(snap.CreatedAt.Add(-time.Hour)), clone.Copy, "old"): true,
					"building-" + current + "-copy-half":                                       true,
					claimStagingName(time.Now()):                                               true,
					poolEntryName(current, clone.Copy, "file"):                                 false,
				}
				switch tc.name {
				case "ready":
					entries[poolEntryName(current, clone.Copy, "ok")] = true
				case "copy-only":
					t.Setenv("DOPPEL_CLONE", "copy")
					entries[poolEntryName(current, clone.Reflink, "cow")] = true
				}
				if tc.name == "drained" {
					entries = nil
				}
				for name, isDir := range entries {
					path := filepath.Join(dir, name)
					if isDir {
						err = os.Mkdir(path, 0o755)
					} else {
						err = os.WriteFile(path, nil, 0o644)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			snap.State.Type = tc.state
			snap.DiskBytes = tc.bytes
			names := checkFork{"x-base", "x-branch", "x-control"}
			synctest.Test(t, func(t *testing.T) {
				var s ScenarioCheckResult
				var out scenarioOutcome
				disks := newDiskTracker()
				err := p.createCheckForks(snap, &s, names, ControlAlways, &out, disks, func(name string) (*ForkMeta, error) {
					m := &ForkMeta{Name: name, DiskBytes: 10, Method: clone.Copy}
					switch name {
					case names.base:
						time.Sleep(20 * time.Millisecond)
					case names.branch:
						time.Sleep(10 * time.Millisecond)
						m.Method = clone.Reflink
					case names.control:
						time.Sleep(5 * time.Millisecond)
					}
					return m, nil
				})
				if err != nil || s.Kept || !slices.Equal(s.Forks, []string{names.base, names.branch, names.control}) {
					t.Fatalf("forks: %+v, err %v", s, err)
				}
				if out.forkMS != tc.forkMS || out.forksCreated != 3 || out.cloneMethod != clone.Copy || out.initialDisk != 30 || disks.peakBytes() != 30 {
					t.Fatalf("cost: %+v, peak %d", out, disks.peakBytes())
				}
			})
		})
	}
}

func TestCheckForksPreservePoolOrder(t *testing.T) {
	p, snap := makePoolProject(t, false)
	ctx := context.Background()
	if _, err := p.PoolWarm(ctx, PoolWarmOptions{Snapshot: "base", Size: intPtr(1)}); err != nil {
		t.Fatal(err)
	}
	snap.State.Type = "sqlite"
	snap.DiskBytes = 16 << 20
	names := checkFork{"x-base", "x-branch", "x-control"}
	var s ScenarioCheckResult
	var out scenarioOutcome
	err := p.createCheckForks(snap, &s, names, ControlAuto, &out, newDiskTracker(), func(name string) (*ForkMeta, error) {
		m, err := p.forkBuildOf(ctx, snap, name)
		if err == nil && m.Pooled != (name == names.base) {
			t.Errorf("%s pooled = %v, want pool claimed by base", name, m.Pooled)
		}
		return m, err
	})
	if err != nil || !slices.Equal(s.Forks, []string{names.base, names.branch}) || out.forksCreated != 2 || out.pooledForks != 1 {
		t.Fatalf("forks: %+v, cost %+v, err %v", s, out, err)
	}
}

func TestCheckForksCleanup(t *testing.T) {
	names := checkFork{"x-base", "x-branch", "x-control"}
	baseErr, branchErr := errors.New("base"), errors.New("branch")
	for _, tc := range []struct {
		name               string
		base, branch, want error
		keep               []string
		busy               bool
	}{
		{"success", nil, nil, nil, []string{names.base, names.branch, names.control}, false},
		{"base", baseErr, nil, baseErr, nil, false},
		{"both", baseErr, branchErr, baseErr, nil, false},
		{"cancelled", context.Canceled, nil, context.Canceled, nil, false},
		{"branch", nil, branchErr, branchErr, []string{names.base}, false},
		{"busy", baseErr, nil, baseErr, []string{names.branch}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, snap := makePoolProject(t, false)
			snap.State.Type = "sqlite"
			snap.DiskBytes = 16 << 20
			var s ScenarioCheckResult
			var out scenarioOutcome
			disks := newDiskTracker()
			err := p.createCheckForks(snap, &s, names, ControlAlways, &out, disks, func(name string) (*ForkMeta, error) {
				if name == names.base && tc.base != nil {
					return nil, tc.base
				}
				if name == names.branch && tc.branch != nil {
					return nil, tc.branch
				}
				m, err := p.forkSnapshot(snap, name)
				if tc.busy && err == nil && name == names.branch {
					l, lockErr := p.lockFork(name, true)
					if lockErr != nil {
						return nil, lockErr
					}
					t.Cleanup(l.unlock)
				}
				return m, err
			})
			if !errors.Is(err, tc.want) || s.Kept != (tc.want != nil && len(tc.keep) != 0) || !slices.Equal(s.Forks, tc.keep) {
				t.Fatalf("forks: %+v, err %v, want %v, %v", s, err, tc.keep, tc.want)
			}
			for _, name := range []string{names.base, names.branch, names.control} {
				_, err := os.Lstat(p.forkDir(name))
				_, live := disks.live[name]
				if keep := slices.Contains(tc.keep, name); keep != live || (keep && err != nil) || (!keep && !errors.Is(err, os.ErrNotExist)) {
					t.Errorf("fork %s kept = %v, disk tracker = %v, stat: %v", name, keep, live, err)
				}
			}
		})
	}
}
