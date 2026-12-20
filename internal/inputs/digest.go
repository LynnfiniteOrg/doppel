package inputs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"sync"
)

const maxDigestBytes = 40 << 20

type DigestCache struct {
	mu      sync.Mutex
	entries map[string]*fileImage
	used    int64
}

type fileImage struct {
	ready chan struct{}
	data  []byte
	sum   string
}

func (c *DigestCache) image(path string, size int64) (*fileImage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[path]; e != nil {
		return e, false
	}
	if size > maxDigestBytes-c.used {
		return nil, false
	}
	if c.entries == nil {
		c.entries = make(map[string]*fileImage)
	}
	e := &fileImage{ready: make(chan struct{})}
	c.entries[path] = e
	c.used += size
	return e, true
}

func (c *DigestCache) sum(f *os.File) string {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1<<20 {
		return ""
	}
	size := info.Size()
	e, first := c.image(f.Name(), size)
	if e == nil {
		return ""
	}
	atEnd := func() bool {
		var extra [1]byte
		_, err := f.ReadAt(extra[:], size)
		return err == io.EOF
	}
	if first {
		defer close(e.ready)
		data := make([]byte, size)
		if _, err := f.ReadAt(data, 0); err != nil || !atEnd() {
			return ""
		}
		checksum := sha256.Sum256(data)
		e.data = data
		e.sum = hex.EncodeToString(checksum[:])
		return e.sum
	}
	<-e.ready
	if int64(len(e.data)) != size {
		return ""
	}
	buf := make([]byte, 128<<10)
	for pos := 0; pos < len(e.data); {
		end := min(pos+len(buf), len(e.data))
		chunk := buf[:end-pos]
		if _, err := f.ReadAt(chunk, int64(pos)); err != nil || !bytes.Equal(e.data[pos:end], chunk) {
			return ""
		}
		pos = end
	}
	if !atEnd() {
		return ""
	}
	return e.sum
}
