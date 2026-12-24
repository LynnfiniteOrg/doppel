package upstash

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/files"
)

const blobsDir = "blobs"

type rendering struct {
	content  []byte
	metadata map[string]string
}

func render(e *entry) rendering {
	meta := map[string]string{"type": e.typ}
	if e.expireAt != 0 {
		meta["expires_at"] = time.UnixMilli(e.expireAt).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	var out []byte
	switch e.typ {
	case typeString:
		out = renderString(e.str)
	case typeHash:
		keys := slices.Clone(e.hash.keys)
		slices.Sort(keys)
		lines := make([]string, len(keys))
		for i, k := range keys {
			kb, _ := json.Marshal(k)
			vb, _ := json.Marshal(e.hash.values[k])
			lines[i] = string(kb) + ": " + string(vb)
		}
		out = block("{", "}", lines)
	case typeList:
		out = stringArray(e.list())
	case typeSet:
		out = stringArray(e.sortedSet())
	case typeZSet:
		var lines []string
		for _, m := range e.sortedZ() {
			mb, _ := json.Marshal(m.member)
			score := formatScore(m.score)
			if math.IsInf(m.score, 0) {
				score = `"` + score + `"`
			}
			lines = append(lines, "["+string(mb)+", "+score+"]")
		}
		out = block("[", "]", lines)
	}
	return rendering{out, meta}
}

func renderString(s string) []byte {
	t := strings.TrimSpace(s)
	if (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) && json.Valid([]byte(t)) {
		var buf bytes.Buffer
		if json.Indent(&buf, []byte(t), "", "  ") == nil {
			buf.WriteByte('\n')
			return buf.Bytes()
		}
	}
	return []byte(s)
}

func stringArray(items []string) []byte {
	lines := make([]string, len(items))
	for i, v := range items {
		b, _ := json.Marshal(v)
		lines[i] = string(b)
	}
	return block("[", "]", lines)
}

func block(open, close string, lines []string) []byte {
	if len(lines) == 0 {
		return []byte(open + close + "\n")
	}
	return []byte(open + "\n  " + strings.Join(lines, ",\n  ") + "\n" + close + "\n")
}

func fileName(db, key string) string { return "redis://" + db + "/" + key }

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func Keyspace(dir string) (map[string]files.File, error) {
	st, err := loadState(filepath.Join(dir, stateName))
	if err != nil {
		return nil, err
	}
	out := map[string]files.File{}
	for name, db := range st.dbs {
		for key, e := range db.keys {
			r := render(e)
			sum := digest(r.content)
			out[fileName(name, key)] = files.File{
				Size: int64(len(r.content)), SHA256: sum, Text: files.IsText(r.content) && len(r.content) <= files.NoiseLimit,
				Blob: filepath.Join(dir, blobsDir, sum), Metadata: r.metadata,
			}
		}
	}
	return out, nil
}

func writeBlobs(dir string, dbs map[string]*database) error {
	blobs := filepath.Join(dir, blobsDir)
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		return err
	}
	used := map[string]bool{}
	var errs []error
	for _, db := range dbs {
		for _, e := range db.keys {
			r := render(e)
			sum := digest(r.content)
			if used[sum] {
				continue
			}
			used[sum] = true
			path := filepath.Join(blobs, sum)
			if _, err := os.Stat(path); err == nil {
				continue
			}
			errs = append(errs, os.WriteFile(path, r.content, 0o644))
		}
	}
	entries, err := os.ReadDir(blobs)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !used[e.Name()] && fake.OwnBlob(e.Name()) {
			errs = append(errs, os.Remove(filepath.Join(blobs, e.Name())))
		}
	}
	return errors.Join(errs...)
}
