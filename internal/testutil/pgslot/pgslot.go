package pgslot

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/lock"
)

const (
	Env = "DOPPEL_PG_SLOTS"

	waitLimit = 20 * time.Minute
)

var (
	mu      sync.Mutex
	holders int
	held    func()
)

func Acquire(t testing.TB) {
	t.Helper()
	slots, err := Slots()
	if err != nil {
		t.Fatal(err)
	}
	if slots == 0 {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if holders == 0 {
		release, err := acquire(filepath.Join(os.TempDir(), "doppel-pg-slots"), slots, waitLimit)
		if err != nil {
			t.Fatal(err)
		}
		held = release
	}
	holders++
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if holders--; holders == 0 {
			held()
		}
	})
}

func Slots() (int, error) {
	v := os.Getenv(Env)
	if v == "" {
		if runtime.GOOS == "darwin" {
			return 2, nil
		}
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s=%q: want a number of slots, 0 or more", Env, v)
	}
	return n, nil
}

func acquire(dir string, slots int, limit time.Duration) (release func(), err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(limit)
	for {
		for i := 0; i < slots; i++ {
			l, err := lock.Try(filepath.Join(dir, fmt.Sprintf("slot-%d.lock", i)), true)
			if err == nil {
				return l.Unlock, nil
			}
			if err != lock.ErrBusy {
				return nil, err
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("no free Postgres slot in %s after %s: other suites on this host hold all %d; "+
				"wait for them, or set %s to a larger number (0 for no bound)", dir, limit, slots, Env)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
