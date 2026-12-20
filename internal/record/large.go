package record

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"unicode/utf8"
)

const largeResponse = 128 << 10

type largeLine struct {
	digest [sha256.Size]byte
	meta   []byte
	text   string
	wire   []byte
}

type lineIndex struct {
	entries map[int]largeLine
	size    int
}

func (idx *lineIndex) add(c Call, line []byte) {
	const budget = 32 << 20
	text, ok := c.Response.(string)
	if !ok || len(text) < largeResponse || idx.size+len(text) > budget || c.Traffic == nil || c.Service != "app" || c.Kind != Response || !utf8.ValidString(text) {
		return
	}
	t := *c.Traffic
	wire := t.ResponseBody
	if idx.size+len(text)+len(wire) > budget {
		return
	}
	t.ResponseBody = nil
	c.Response = nil
	c.Traffic = &t
	if len(wire) == 0 {
		wire = nil
	}
	meta, err := json.Marshal(c)
	n := len(text) + len(wire) + len(meta)
	if err != nil || idx.size+n > budget {
		return
	}
	if idx.entries == nil {
		idx.entries = make(map[int]largeLine)
	}
	idx.entries[c.Seq] = largeLine{sha256.Sum256(line), meta, text, bytes.Clone(wire)}
	idx.size += n
}

func (r *Recorder) Load() ([]Call, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, err := os.Open(r.file.Name())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readIndexed(f, r.index.entries)
}
