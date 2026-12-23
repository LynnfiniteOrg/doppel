package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/lock"
)

var runSlotWait = 10 * time.Minute

func (p *Project) ResolveMaxConcurrentRuns(override *int) (int, error) {
	if override != nil {
		if *override < 0 || *override > config.MaxConcurrentRunsLimit {
			return 0, errorf(ErrUsage, "--max-concurrent-runs must be between 0 and %d", config.MaxConcurrentRunsLimit)
		}
		return *override, nil
	}
	if v := strings.TrimSpace(os.Getenv("DOPPEL_MAX_CONCURRENT_RUNS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > config.MaxConcurrentRunsLimit {
			return 0, errorf(ErrUsage, "DOPPEL_MAX_CONCURRENT_RUNS=%q: want an integer between 0 and %d", v, config.MaxConcurrentRunsLimit)
		}
		return n, nil
	}
	if p.Config != nil {
		n := p.Config.Limits.MaxConcurrentRuns
		if n < 0 || n > config.MaxConcurrentRunsLimit {
			return 0, errorf(ErrUsage, "limits.max_concurrent_runs must be between 0 and %d", config.MaxConcurrentRunsLimit)
		}
		return n, nil
	}
	return 0, nil
}

func (p *Project) limitsRuns(override *int) bool {
	n, err := p.ResolveMaxConcurrentRuns(override)
	return err != nil || n > 0
}

func (p *Project) ownStoreDir(parts ...string) (string, error) {
	cur := p.Store
	if err := os.MkdirAll(cur, 0o755); err != nil {
		return "", err
	}
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		if err := os.MkdirAll(cur, 0o755); err != nil {
			return "", err
		}
		info, err := os.Lstat(cur)
		if err != nil {
			return "", err
		}
		if !ownDirectory(info) {
			return "", fmt.Errorf("%s is not a directory of its own (a link?), so doppel won't lock or write through it", cur)
		}
	}
	return cur, nil
}

func touchSlotProgress(dir string) {
	path := filepath.Join(dir, ".progress")
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		if f, oerr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644); oerr == nil {
			_ = f.Close()
			_ = os.Chtimes(path, now, now)
		}
	}
}

func readSlotProgress(dir string) time.Time {
	info, err := os.Stat(filepath.Join(dir, ".progress"))
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

func (p *Project) acquireRunSlot(ctx context.Context, cap int) (func(), time.Duration, error) {
	if cap <= 0 {
		return func() {}, 0, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	dir, err := p.ownStoreDir(".locks", "runs")
	if err != nil {
		return nil, 0, err
	}
	start := time.Now()
	lastMtime := readSlotProgress(dir)
	deadline := start.Add(runSlotWait)
	delay := 5 * time.Millisecond
	offset := os.Getpid() % cap
	for attempt := 0; ; attempt++ {
		for j := 0; j < cap; j++ {
			slot := (offset + attempt + j) % cap
			l, err := lock.Try(filepath.Join(dir, fmt.Sprintf("slot-%d.lock", slot)), true)
			if err == nil {
				touchSlotProgress(dir)
				release := func() {
					touchSlotProgress(dir)
					l.Unlock()
				}
				return release, time.Since(start), nil
			}
			if !errors.Is(err, lock.ErrBusy) {
				return nil, 0, err
			}
		}
		if curMtime := readSlotProgress(dir); curMtime.After(lastMtime) {
			lastMtime = curMtime
			deadline = time.Now().Add(runSlotWait)
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return nil, 0, errorf(ErrConcurrencyBusy, "all %d concurrent run slots in %s stayed busy with no progress for %s", cap, dir, runSlotWait)
		}
		wait := min(delay, rem)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, 0, ctx.Err()
		case <-timer.C:
		}
		delay = min(delay*2, 50*time.Millisecond)
	}
}
