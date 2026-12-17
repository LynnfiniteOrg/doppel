package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func buildFixture(t *testing.T, p *Project, name string, at time.Time, mode publishMode) *SnapshotMeta {
	t.Helper()
	tmp, err := os.MkdirTemp(p.Store, "build-")
	if err != nil {
		t.Fatal(err)
	}
	m := &SnapshotMeta{Name: name, CreatedAt: at, Inputs: &inputs.Fingerprint{Version: inputs.Version, Config: map[string]string{}, Files: map[string]string{}}}
	if err := writeJSON(filepath.Join(tmp, "snapshot.json"), m); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(tmp, "state"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := p.publish(context.Background(), name, tmp, m, mode); err != nil {
		t.Fatal(err)
	}
	return m
}
func TestRetainsAndCollectsOriginalBuild(t *testing.T) {
	p := newStore(t)
	first := buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	f, err := p.Fork(context.Background(), "base", "old")
	if err != nil {
		t.Fatal(err)
	}
	buildFixture(t, p, "base", first.CreatedAt.Add(time.Second), replaceExisting)
	p.collectRetired()
	m, current, err := p.snapshotBuild("base", f.SnapshotCreatedAt)
	if err != nil || current || !m.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("original build: %v %v %v", m, current, err)
	}
	retired := m.Path
	if err := p.RemoveFork("old"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(retired); !os.IsNotExist(err) {
		t.Fatalf("unused build remains: %v", err)
	}
	if _, err := p.LoadSnapshot("base"); err != nil {
		t.Fatal(err)
	}
}

func TestMissingBuildIsSnapshotChanged(t *testing.T) {
	p := newStore(t)
	first := buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	f, err := p.Fork(context.Background(), "base", "old")
	if err != nil {
		t.Fatal(err)
	}
	buildFixture(t, p, "base", first.CreatedAt.Add(time.Second), replaceExisting)
	if err := os.RemoveAll(p.retiredDir("base", first.CreatedAt)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.snapshotBuild("base", f.SnapshotCreatedAt); !hasCode(err, "snapshot_changed") {
		t.Fatalf("want snapshot_changed, got %v", err)
	}
}

func TestForkMissingSnapshotLeavesNoLock(t *testing.T) {
	p := newStore(t)
	if _, err := p.Fork(context.Background(), "nope", "x"); !hasCode(err, "snapshot_not_found") {
		t.Fatalf("want snapshot_not_found, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.Store, "snapshots")); !os.IsNotExist(err) {
		t.Fatalf("forking a missing snapshot wrote to the store: %v", err)
	}
}

func TestSnapshotLockHonorsCancellation(t *testing.T) {
	p := &Project{Store: t.TempDir()}
	release, err := p.lockSnapshot(context.Background(), "base", false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.lockSnapshot(ctx, "base", true); err != context.Canceled {
		t.Fatalf("want cancellation, got %v", err)
	}
}

func TestLegacyForkRetainsBuild(t *testing.T) {
	p := newStore(t)
	first := buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	f, err := p.Fork(context.Background(), "base", "legacy")
	if err != nil {
		t.Fatal(err)
	}
	f.SnapshotCreatedAt = time.Time{}
	if err := writeJSON(filepath.Join(f.Path, "fork.json"), f); err != nil {
		t.Fatal(err)
	}
	buildFixture(t, p, "base", first.CreatedAt.Add(time.Second), replaceExisting)
	p.collectRetired()
	name, made, ok := p.forkBuild("legacy")
	if !ok || name != "base" || !made.Equal(first.CreatedAt) {
		t.Fatalf("legacy fork lost its build: %s %v %v", name, made, ok)
	}
	if _, _, err := p.snapshotBuild(name, made); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveFork("legacy"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.retiredDir(name, made)); !os.IsNotExist(err) {
		t.Fatalf("unused build remains: %v", err)
	}
}

func TestPublicationRestoresBuildOnRenameFailure(t *testing.T) {
	p := &Project{Store: t.TempDir()}
	first := buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	_, err := p.publish(context.Background(), "base", filepath.Join(p.Store, "missing"), &SnapshotMeta{}, replaceExisting)
	if err == nil {
		t.Fatal("publishing a nonexistent directory must fail")
	}
	restored, err := p.LoadSnapshot("base")
	if err != nil || !restored.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("lost original build: %v %v", restored, err)
	}
}

func TestOfflineRebuildPreservesConcurrentRecording(t *testing.T) {
	p := &Project{Store: t.TempDir()}
	first := buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	first.HTTPRecorded = true
	first.Inputs.Config["seed"] = "new-recorded-input"
	if err := writeJSON(filepath.Join(p.snapshotDir("base"), "snapshot.json"), first); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(p.Store, "offline-build")
	if err := os.Mkdir(tmp, 0755); err != nil {
		t.Fatal(err)
	}
	offline := &SnapshotMeta{Inputs: &inputs.Fingerprint{Version: inputs.Version, Config: map[string]string{"seed": "old-offline-input"}, Files: map[string]string{}}}
	if _, err := p.publish(context.Background(), "base", tmp, offline, replaceUnlessSame); !hasCode(err, "snapshot_stale") {
		t.Fatalf("offline rebuild replaced recordings: %v", err)
	}
	saved, err := p.LoadSnapshot("base")
	if err != nil || !saved.HTTPRecorded || !saved.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("lost recording: %v %v", saved, err)
	}

	offline.Inputs = first.Inputs
	if _, err := p.publish(context.Background(), "base", tmp, offline, replaceUnlessSame); !hasCode(err, "snapshot_exists") {
		t.Fatalf("matching recording not reused: %v", err)
	}
}

func TestPublicationCrashHelper(t *testing.T) {
	store := os.Getenv("DOPPEL_TEST_PUBLICATION_STORE")
	if store == "" {
		return
	}
	p := &Project{Store: store}
	unlock, err := p.lockSnapshot(context.Background(), "base", true)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	current, err := p.LoadSnapshot("base")
	if err != nil {
		t.Fatal(err)
	}
	retired := p.retiredDir("base", current.CreatedAt)
	if err := os.MkdirAll(filepath.Dir(retired), 0755); err != nil {
		t.Fatal(err)
	}
	if err := p.recordPublication("base", filepath.Base(retired)); err != nil {
		t.Fatal(err)
	}
	phase := os.Getenv("DOPPEL_TEST_PUBLICATION_PHASE")
	if phase == "journal" {
		os.Exit(91)
	}
	if err := os.Rename(p.snapshotDir("base"), retired); err != nil {
		t.Fatal(err)
	}
	if phase == "published" {
		if err := os.Rename(filepath.Join(store, "new-build"), p.snapshotDir("base")); err != nil {
			t.Fatal(err)
		}
	}
	os.Exit(91)
}

func TestPublicationRecoversAfterProcessDeath(t *testing.T) {
	for _, phase := range []string{"journal", "retired", "published"} {
		for _, action := range []string{"check", "snapshot", "fork", "list", "collect"} {
			t.Run(phase+"/"+action, func(t *testing.T) {
				c := &config.Config{Dir: t.TempDir(), State: config.State{Type: "sqlite"}, App: config.App{Command: []string{"unused"}}, Scenarios: map[string]config.Scenario{"default": {Command: []string{"unused"}}}}
				p := &Project{Store: t.TempDir(), Config: c}
				first := buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
				fingerprint, _, err := p.fingerprint()
				if err != nil {
					t.Fatal(err)
				}
				first.Inputs, first.State, first.HTTPRecorded = fingerprint, c.State, true
				if err := writeJSON(filepath.Join(p.snapshotDir("base"), "snapshot.json"), first); err != nil {
					t.Fatal(err)
				}
				if _, err := p.Fork(context.Background(), "base", "existing"); err != nil {
					t.Fatal(err)
				}
				newer := *first
				newer.CreatedAt = first.CreatedAt.Add(time.Second)
				if err := os.Mkdir(filepath.Join(p.Store, "new-build"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := writeJSON(filepath.Join(p.Store, "new-build", "snapshot.json"), &newer); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(p.Store, "new-build", "state"), 0755); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command(os.Args[0], "-test.run=^TestPublicationCrashHelper$")
				cmd.Env = append(os.Environ(), "DOPPEL_TEST_PUBLICATION_STORE="+p.Store, "DOPPEL_TEST_PUBLICATION_PHASE="+phase)
				out, err := cmd.CombinedOutput()
				if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 91 {
					t.Fatalf("crashing publisher: %v: %s", err, out)
				}
				if _, err := os.Stat(p.publicationFile("base")); err != nil {
					t.Fatalf("missing crash journal: %v", err)
				}
				expected := first.CreatedAt
				if phase == "published" {
					expected = newer.CreatedAt
				}
				c.Seed = "changed since recording"
				switch action {
				case "snapshot":
					c.State.Databases = []string{"app.db"}
					c.Snapshot.Setup = []config.Command{{filepath.Join(t.TempDir(), "must-not-run")}}
					if _, err := p.Snapshot(t.Context(), "base", SnapshotOptions{}); !hasCode(err, ErrSnapshotExists) {
						t.Fatalf("expected existing snapshot before setup, got %v", err)
					}
				case "check":
					result, err := p.Check(context.Background(), CheckOptions{Code: c.Dir})
					if !hasCode(err, "snapshot_stale") || result == nil || result.SnapshotBuilt {
						t.Fatalf("offline check bypassed recovered recordings: %v %+v", err, result)
					}
				case "fork":
					fork, err := p.Fork(context.Background(), "base", "after")
					if err != nil || !fork.SnapshotCreatedAt.Equal(expected) {
						t.Fatalf("fork after crash: %v %v", fork, err)
					}
				case "list":
					listing, err := p.List()
					if err != nil || len(listing.Snapshots) != 1 || !listing.Snapshots[0].CreatedAt.Equal(expected) {
						t.Fatalf("list after crash: %v %v", listing, err)
					}
				case "collect":
					p.collectRetired()
				}
				recovered, err := p.LoadSnapshot("base")
				if err != nil || !recovered.HTTPRecorded || !recovered.CreatedAt.Equal(expected) {
					t.Fatalf("wrong recovered build: %v %v", recovered, err)
				}
				if _, err := os.Stat(p.publicationFile("base")); !os.IsNotExist(err) {
					t.Fatalf("recovery left pending journal: %v", err)
				}

				p.collectRetired()
				if _, _, err := p.snapshotBuild("base", first.CreatedAt); err != nil {
					t.Fatalf("existing fork lost its baseline: %v", err)
				}
			})
		}
	}
}

func TestSnapshotCorruptMetadataSuggestsReplace(t *testing.T) {
	p := newStore(t)
	buildFixture(t, p, "base", time.Now().UTC(), keepExisting)
	path := filepath.Join(p.snapshotDir("base"), "snapshot.json")
	for _, data := range []string{`{`, `{"created_at":"invalid"}`} {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := p.Snapshot(t.Context(), "base", SnapshotOptions{})
		if !hasCode(err, ErrSnapshotExists) || !strings.Contains(err.Error(), "snapshot.json") || !strings.Contains(err.Error(), "--replace") {
			t.Fatalf("expected a rebuild hint for %q, got %v", data, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != data {
			t.Fatalf("snapshot metadata changed without --replace: %q, %v", got, err)
		}
	}
}

func TestInvalidPublicationJournalStopsAutomaticRebuild(t *testing.T) {
	p := &Project{Store: t.TempDir(), Config: &config.Config{Dir: t.TempDir(), Scenarios: map[string]config.Scenario{"default": {Command: []string{"unused"}}}}}
	unlock, err := p.lockSnapshot(context.Background(), "base", true)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := writeJSON(p.publicationFile("base"), snapshotPublication{Retired: "../other"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(context.Background(), CheckOptions{Code: p.Config.Dir}); !hasCode(err, ErrSnapshotRecoveryFailed) {
		t.Fatalf("invalid journal allowed a rebuild: %v", err)
	}
	buildPath := p.snapshotDir("base")
	if err := os.MkdirAll(buildPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(buildPath, "snapshot.json"), SnapshotMeta{Name: "base"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Snapshot(t.Context(), "base", SnapshotOptions{}); !hasCode(err, ErrSnapshotRecoveryFailed) {
		t.Fatalf("existing snapshot masked publication failure: %v", err)
	}
	if _, err := os.Stat(p.publicationFile("base")); err != nil {
		t.Fatalf("invalid journal was discarded: %v", err)
	}
}
