package shim

import (
	"bytes"
	"slices"
	"testing"
)

func TestKernelGetrandomSources(t *testing.T) {
	draws := func(extra bool) []string {
		label := "1"
		ss := newStreams("app", func() string { return label })
		s := ss.root
		first := s.getrandom(16, 0, "")
		if extra {
			s.read(16)
			s.getrandom(16, 1, "")
			s.getrandom(16, 0, "worker")
			s.getrandom(32, 0, "")
		}
		second := s.getrandom(16, 0, "")
		child := ss.add(procID{101, 1}, "app", false).getrandom(16, 0, "")
		if extra {
			s.getrandom(16, 0, "")
		}
		label = "2"
		return []string{string(first), string(second), string(child), string(s.getrandom(16, 0, "")), string(s.getrandom(16, 1, "")), string(s.read(16))}
	}
	a, b := draws(false), draws(true)
	if !slices.Equal(a, b) {
		t.Fatalf("unrelated draws moved getrandom bytes: %x vs %x", a, b)
	}
	slices.Sort(a)
	if len(slices.Compact(a)) != len(a) {
		t.Fatalf("repeated random bytes across calls, processes, requests, flags or AT_RANDOM: %x", b)
	}
}

func TestKernelStreamsPerProcess(t *testing.T) {
	first := func(s *stream) []byte { return s.read(16) }
	ss := newStreams("s/app", nil)
	own := ss.add(procID{100, 1}, "s/app", true)
	if own != ss.root {
		t.Fatal("the command's own process should read the command's stream")
	}
	keyed := first(ss.add(procID{101, 2}, "s/app/node.1", false))
	if want := first(newStream("s/app/node.1")); !bytes.Equal(keyed, want) {
		t.Errorf("a child with its own key should read that key's stream")
	}
	shared := first(ss.add(procID{102, 3}, "s/app", false))
	none := first(ss.add(procID{103, 4}, "", false))
	if !bytes.Equal(shared, first(newStream("s/app#2"))) || !bytes.Equal(none, first(newStream("s/app#3"))) {
		t.Errorf("processes sharing the command's key should read s/app#2 and s/app#3")
	}
	a := first(ss.add(procID{104, 5}, "s/app/sh.1", false))
	b := first(ss.add(procID{105, 6}, "s/app/sh.1", false))
	if !bytes.Equal(a, first(newStream("s/app/sh.1"))) || !bytes.Equal(b, first(newStream("s/app/sh.1#2"))) {
		t.Errorf("processes sharing a child's key should read it, then its #2")
	}
	if s, ok := ss.known(procID{104, 5}); !ok || s != ss.byID[procID{104, 5}] {
		t.Error("a process should keep its stream")
	}
	if _, ok := ss.known(procID{104, 7}); ok {
		t.Error("a recycled process id should be a new process")
	}
	if again := ss.add(procID{101, 2}, "ignored", false); again != ss.byID[procID{101, 2}] {
		t.Error("adding a known process again should return its stream")
	}
}

func TestKernelStreamsPerRequest(t *testing.T) {
	label := ""
	request := func() string { return label }
	first := func(name string) []byte { return newStream(name).read(16) }
	draws := func(extra bool) [][]byte {
		label = ""
		ss := newStreams("s/app", request)
		own := ss.add(procID{100, 1}, "s/app", true)
		child := ss.add(procID{101, 2}, "s/app/node.1", false)
		out := [][]byte{own.read(16)}
		label = "1"
		out = append(out, own.read(16), child.read(16))
		if extra {
			own.read(16)
		}
		label = "1.w1"
		label = "2"
		out = append(out, own.read(16), child.read(16))
		return out
	}
	a, b := draws(false), draws(true)
	want := [][]byte{first("s/app"), first("s/app/request/1"), first("s/app/node.1/request/1"), first("s/app/request/2"), first("s/app/node.1/request/2")}
	for i := range want {
		if !bytes.Equal(a[i], want[i]) {
			t.Errorf("draw %d: got %x, want %x", i, a[i], want[i])
		}
		if !bytes.Equal(a[i], b[i]) {
			t.Errorf("draw %d moved when request 1 drew once more: %x, %x", i, a[i], b[i])
		}
	}
	ss := newStreams("s/app", nil)
	own := ss.add(procID{100, 1}, "s/app", true)
	own.read(16)
	label = "3"
	s := newStream("s/app")
	s.read(16)
	if !bytes.Equal(own.read(16), s.read(16)) {
		t.Error("without a request to follow, a stream should not switch")
	}
	rekept := ss.rekey(procID{100, 1}, "s/app", true)
	if rekept != own {
		t.Error("rekey with unchanged key should keep stream")
	}
	rekeyed := ss.rekey(procID{100, 1}, "s/custom", true)
	if rekeyed == own || !bytes.Equal(rekeyed.read(16), newStream("s/custom").read(16)) {
		t.Error("rekey with new DOPPEL_SEED should switch stream")
	}
}
