package pgslot

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSlotsAreBounded(t *testing.T) {
	dir := t.TempDir()
	one, err := acquire(dir, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	two, err := acquire(dir, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquire(dir, 2, 150*time.Millisecond); err == nil || !strings.Contains(err.Error(), Env) {
		t.Fatalf("a third taker should wait and then fail, naming %s: %v", Env, err)
	}
	one()
	three, err := acquire(dir, 2, time.Second)
	if err != nil {
		t.Fatalf("a released slot should be free: %v", err)
	}
	two()
	three()
}

func TestSlotsEnv(t *testing.T) {
	for v, want := range map[string]int{"0": 0, "1": 1, "4": 4} {
		t.Setenv(Env, v)
		if n, err := Slots(); err != nil || n != want {
			t.Fatalf("%s=%s: %d, %v", Env, v, n, err)
		}
	}
	for _, v := range []string{"-1", "two", "1.5"} {
		t.Setenv(Env, v)
		if _, err := Slots(); err == nil {
			t.Fatalf("%s=%s should be refused", Env, v)
		}
	}
}

func TestAcquireWithoutBound(t *testing.T) {
	t.Setenv(Env, "0")
	Acquire(t)
	mu.Lock()
	defer mu.Unlock()
	if holders != 0 {
		t.Fatalf("holders = %d with no bound", holders)
	}
}

func TestSuitesDoNotOverlap(t *testing.T) {
	if os.Getenv("PGSLOT_CHILD") != "" {
		return
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestChildSuite$")
			cmd.Env = append(os.Environ(), "PGSLOT_CHILD="+dir, Env+"=1")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("child: %v\n%s", err, out)
			}
		}()
	}
	wg.Wait()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}

	lines := strings.Fields(string(b))
	if len(lines) != 6 {
		t.Fatalf("log: %q", b)
	}
	for i, l := range lines {
		if want := []string{"in", "out"}[i%2]; l != want {
			t.Fatalf("holds overlapped: %v", lines)
		}
	}
}

func TestChildSuite(t *testing.T) {
	dir := os.Getenv("PGSLOT_CHILD")
	if dir == "" {
		t.Skip("run by TestSuitesDoNotOverlap")
	}
	release, err := acquire(filepath.Join(dir, "slots"), 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	write := func(s string) {
		f, err := os.OpenFile(filepath.Join(dir, "log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(f, s)
		f.Close()
	}
	write("in")
	time.Sleep(200 * time.Millisecond)
	write("out")
}
