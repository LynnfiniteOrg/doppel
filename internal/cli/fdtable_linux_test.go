//go:build linux

package cli

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func fdTableSlots(t *testing.T) int {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Skip(err)
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if text, ok := strings.CutPrefix(line, "FDSize:"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(text))
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Skip("no FDSize in /proc/self/status")
	return 0
}

func openFDs(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip(err)
	}
	open := map[string]bool{}
	for _, e := range entries {
		open[e.Name()] = true
	}
	return open
}

func TestGrowFDTableMakesRoomWithoutLeavingADescriptor(t *testing.T) {
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil || limit.Cur < fdTableSize {
		t.Skipf("descriptor limit %d is below %d", limit.Cur, fdTableSize)
	}
	before := openFDs(t)
	if !growFDTableNow() {
		t.Fatal("the descriptor table did not grow")
	}
	if got := fdTableSlots(t); got < fdTableSize {
		t.Fatalf("descriptor table has %d slots, want at least %d", got, fdTableSize)
	}
	after := openFDs(t)
	for name := range after {
		if n, _ := strconv.Atoi(name); n >= fdTableSize-1 && !before[name] {
			t.Fatalf("descriptor %s stayed open", name)
		}
	}
	slots := fdTableSlots(t)
	if !growFDTableNow() {
		t.Fatal("growing an already large table failed")
	}
	if got := fdTableSlots(t); got != slots {
		t.Fatalf("descriptor table changed from %d to %d slots on the second call", slots, got)
	}
}

func TestFDTableSlotStaysBelowTheDescriptorLimit(t *testing.T) {
	for _, c := range []struct {
		limit uint64
		slot  int
		grow  bool
	}{
		{limit: 1 << 20, slot: fdTableSize - 1, grow: true},
		{limit: fdTableSize, slot: fdTableSize - 1, grow: true},
		{limit: 256, slot: 255, grow: true},
		{limit: 65, slot: 64, grow: true},
		{limit: 64, grow: false},
		{limit: 48, grow: false},
		{limit: 0, grow: false},
	} {
		slot, grow := fdTableSlot(c.limit)
		if grow != c.grow || grow && slot != c.slot {
			t.Errorf("limit %d: slot %d, grow %v; want slot %d, grow %v", c.limit, slot, grow, c.slot, c.grow)
		}
	}
}
