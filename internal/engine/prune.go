package engine

import (
	"os"
	"path/filepath"
	"sort"
	"time"
)

type PruneResult struct {
	DryRun  bool         `json:"dry_run"`
	Cutoff  time.Time    `json:"cutoff"`
	Removed []PrunedFork `json:"removed"`
	Skipped []PrunedFork `json:"skipped"`
}

type PrunedFork struct {
	Name     string    `json:"name"`
	LastUsed time.Time `json:"last_used"`
}

func (p *Project) Prune(olderThan time.Duration, dryRun bool) (*PruneResult, error) {
	if olderThan <= 0 {
		return nil, errorf(ErrUsage, "--older-than must be positive")
	}
	res := &PruneResult{DryRun: dryRun, Cutoff: time.Now().UTC().Add(-olderThan), Removed: []PrunedFork{}, Skipped: []PrunedFork{}}
	l, err := p.List()
	if err != nil {
		return nil, err
	}
	var old []PrunedFork
	for _, f := range l.Forks {
		used, err := p.lastUsed(f)
		if err != nil {
			return nil, err
		}
		if used.Before(res.Cutoff) {
			old = append(old, PrunedFork{Name: f.Name, LastUsed: used})
		}
	}
	sort.Slice(old, func(i, j int) bool { return old[i].LastUsed.Before(old[j].LastUsed) })
	var left []*leftFiles
	var failed error
	for _, f := range old {
		keepFork := func(m ForkMeta) (keep bool, err error) {
			used, err := p.lastUsed(m)
			return !used.Before(res.Cutoff), err
		}
		var removed bool
		if dryRun {
			l, err := p.lockFork(f.Name, false)
			if err == nil {
				var m *ForkMeta
				if m, err = p.LoadFork(f.Name); err == nil {
					var keep bool
					keep, err = keepFork(*m)
					removed = !keep
				}
				l.unlock()
			}
			if err != nil && !hasCode(err, ErrForkBusy) && !hasCode(err, ErrForkNotFound) {
				failed = err
				break
			}
			if hasCode(err, ErrForkBusy) {
				res.Skipped = append(res.Skipped, f)
			}
		} else {
			var l *leftFiles
			var err error
			removed, l, err = p.removeForkIf(f.Name, keepFork)
			if hasCode(err, ErrForkBusy) {
				res.Skipped = append(res.Skipped, f)
				continue
			}
			if err != nil && !hasCode(err, ErrForkNotFound) {
				failed = err
				break
			}
			if l != nil {
				left = append(left, l)
			}
		}
		if removed {
			res.Removed = append(res.Removed, f)
		}
	}
	if !dryRun {
		p.collectRetired()
		p.tidyForks()
		p.sweepStalePools()
	}
	return res, withFilesLeft(failed, left)
}

const usedFile = "last_used"

func (p *Project) touchFork(name string) {
	path := filepath.Join(p.forkDir(name), usedFile)
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		_ = os.WriteFile(path, nil, 0o644)
	}
}

func (p *Project) lastUsed(f ForkMeta) (time.Time, error) {
	used := f.CreatedAt
	if info, err := os.Stat(filepath.Join(p.forkDir(f.Name), usedFile)); err == nil && info.ModTime().After(used) {
		used = info.ModTime()
	}
	dirs, err := p.runDirs(f.Name)
	if err != nil {
		return used, err
	}
	for _, dir := range dirs {
		var r RunResult
		t := time.Time{}
		if readJSON(filepath.Join(dir, "run.json"), &r) == nil {
			t = r.StartedAt
		} else if info, err := os.Stat(dir); err == nil {
			t = info.ModTime()
		}
		if t.After(used) {
			used = t
		}
	}
	return used, nil
}
