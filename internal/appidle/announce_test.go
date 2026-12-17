package appidle

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func announce(t *testing.T, m *Monitor, key string) string {
	t.Helper()
	dir, err := m.AnnounceDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "thread-"+strings.Replace(key, "/", "-", 1))
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAnnouncedThreadIsBusyUntilItConnects(t *testing.T) {
	m := listenT(t)
	key := strconv.Itoa(os.Getpid())
	announce(t, m, key)
	start := time.Now()
	r := m.Wait(150 * time.Millisecond)
	if r.Idle || strings.Join(r.Pending, "; ") != "process "+key+" has started and not yet connected to doppel" {
		t.Fatalf("%+v", r)
	}
	if took := time.Since(start); took < 150*time.Millisecond {
		t.Fatalf("answered after %s, before the limit", took)
	}
	time.AfterFunc(100*time.Millisecond, func() { connect(t, m, key, idleAfter(50*time.Millisecond)) })
	start = time.Now()
	r = m.Wait(5 * time.Second)
	if took := time.Since(start); !r.Idle || took < 150*time.Millisecond || took > 2*time.Second {
		t.Fatalf("%+v after %s: want the thread's connection and its own wait", r, took)
	}
	if r := m.Wait(time.Second); !r.Idle {
		t.Fatalf("%+v", r)
	}
}

func TestAnnouncedWorkerIsBusyUntilItConnects(t *testing.T) {
	m := listenT(t)
	key := strconv.Itoa(os.Getpid()) + "/3"
	announce(t, m, key)
	if r := m.Wait(100 * time.Millisecond); r.Idle || !strings.Contains(strings.Join(r.Pending, ""), "process "+key+" has started") {
		t.Fatalf("%+v", r)
	}
	connect(t, m, key, idleAfter(0))
	if r := m.Wait(5 * time.Second); !r.Idle {
		t.Fatalf("%+v", r)
	}
}

func TestAnnouncementOfAProcessThatIsGone(t *testing.T) {
	m := listenT(t)
	exe := "true"
	args := []string{}
	if runtime.GOOS == "windows" {
		exe, args = "cmd.exe", []string{"/c", "exit"}
	}
	cmd := exec.Command(exe, args...)
	if err := cmd.Run(); err != nil {
		t.Skipf("can't run %s: %v", exe, err)
	}
	path := announce(t, m, strconv.Itoa(cmd.Process.Pid))
	start := time.Now()
	if r := m.Wait(2 * time.Second); !r.Idle || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("%+v after %s", r, time.Since(start))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the announcement of a process that is gone is still there: %v", err)
	}
}

func TestNothingAnnouncedIsIdle(t *testing.T) {
	m := listenT(t)
	if _, err := m.AnnounceDir(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if r := m.Wait(time.Second); !r.Idle || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("%+v after %s", r, time.Since(start))
	}
}

func TestAnnouncedChildIsNamedOnce(t *testing.T) {
	m := listenT(t)
	child := strconv.Itoa(os.Getpid())
	announce(t, m, child)
	var mu sync.Mutex
	children := []map[string]string{{"key": child, "what": "child process node (pid " + child + ")"}}
	connect(t, m, "100", func(op string, id int64, reply func(any)) {
		mu.Lock()
		defer mu.Unlock()
		reply(map[string]any{"id": id, "idle": op == "wait", "children": children})
	})
	waitConnected(t, m, 1)
	r := m.Wait(100 * time.Millisecond)
	if r.Idle || strings.Join(r.Pending, "; ") != "child process node (pid "+child+"), still running" {
		t.Fatalf("%+v", r)
	}
}

func TestCloseRemovesTheAnnouncements(t *testing.T) {
	m, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := m.AnnounceDir()
	if err != nil {
		t.Fatal(err)
	}
	announce(t, m, "1")
	m.Close()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("%s is still there: %v", dir, err)
	}
}
