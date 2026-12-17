package shim

import (
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync"
)

type Kernel struct {
	Clock     string
	ClockFile string
	Seed      string
	Request   func() string
}

type streams struct {
	mu      sync.Mutex
	key     string
	request func() string
	root    *stream
	seen    map[string]int
	byID    map[procID]*stream
	raw     map[procID]string
}

type procID struct {
	pid   int
	start uint64
}

func newStreams(key string, request func() string) *streams {
	root := newStream(key)
	root.request = request
	return &streams{key: key, request: request, root: root, seen: map[string]int{}, byID: map[procID]*stream{}, raw: map[procID]string{}}
}

func (ss *streams) known(id procID) (*stream, bool) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	s, ok := ss.byID[id]
	return s, ok
}

func (ss *streams) add(id procID, key string, own bool) *stream {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.addLocked(id, key, own)
}

func (ss *streams) rekey(id procID, key string, own bool) *stream {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if s, ok := ss.byID[id]; ok {
		if key == "" || ss.raw[id] == key {
			return s
		}
		delete(ss.byID, id)
		delete(ss.raw, id)
		own = false
	}
	return ss.addLocked(id, key, own)
}

func (ss *streams) addLocked(id procID, key string, own bool) *stream {
	if s, ok := ss.byID[id]; ok {
		return s
	}
	if key == "" {
		key = ss.key
	}
	s := ss.root
	if !own {
		ss.seen[key]++
		n := ss.seen[key]
		if key == ss.key {
			n++
		}
		name := key
		if n > 1 {
			name += "#" + strconv.Itoa(n)
		}
		s = newStream(name)
		s.request = ss.request
	}
	ss.byID[id] = s
	ss.raw[id] = key
	return s
}

type stream struct {
	mu      sync.Mutex
	name    string
	request func() string
	label   string
	seed    string
	sources map[string]*rand.ChaCha8
}

func newStream(seed string) *stream {
	return &stream{name: seed, seed: seed, sources: make(map[string]*rand.ChaCha8)}
}

func chacha(seed string) *rand.ChaCha8 {
	return rand.NewChaCha8(sha256.Sum256([]byte("doppel kernel shim\x00" + seed)))
}

func (s *stream) read(n int) []byte {
	return s.readFrom(n, "")
}

func (s *stream) getrandom(size int, flags uint32, worker string) []byte {
	source := fmt.Sprintf("\x00getrandom/%d/%d/%s", size, flags, worker)
	return s.readFrom(size, source)
}

func (s *stream) readFrom(n int, source string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.request != nil {
		if label := s.request(); label != s.label {
			s.label = label
			s.seed = s.name + "/request/" + label
			clear(s.sources)
		}
	}
	r := s.sources[source]
	if r == nil {
		r = chacha(s.seed + source)
		s.sources[source] = r
	}
	b := make([]byte, n)
	_, _ = r.Read(b)
	return b
}
