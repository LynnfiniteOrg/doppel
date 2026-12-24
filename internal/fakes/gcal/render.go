package gcal

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	stateName = "state.json"
	blobsDir  = "blobs"
)

type rendered struct {
	content []byte
	meta    map[string]string
}

func renderAll(s *store) map[string]rendered {
	out := map[string]rendered{}
	for id, c := range s.Calendars {
		r := c.resource()
		delete(r, "etag")
		r["owner"] = c.Owner
		out["gcal://"+id] = rendered{indent(r), map[string]string{"kind": "calendar"}}
		for eid, e := range c.Events {
			if c.cancelled(e) {
				continue
			}
			meta := map[string]string{"kind": "event"}
			if s := str(e.R, "summary"); s != "" {
				meta["summary"] = s
			}
			out["gcal://"+id+"/"+eid] = rendered{indent(e.R), meta}
		}
		for _, e := range c.cancelledMeetings() {
			series := str(e.R, "recurringEventId")
			out["gcal://"+id+"/"+series+"/cancelled/"+strings.TrimPrefix(str(e.R, "id"), series+"_")] = renderCancelled(e)
		}
	}
	return out
}

func renderCancelled(e *event) rendered {
	original, _ := e.R["originalStartTime"].(map[string]any)
	r := map[string]any{"id": e.R["id"], "status": "cancelled", "recurringEventId": e.R["recurringEventId"], "originalStartTime": original}
	meta := map[string]string{"kind": "event", "status": "cancelled", "original_start": cmp.Or(str(original, "dateTime"), str(original, "date"))}
	if s := str(e.R, "summary"); s != "" {
		r["summary"], meta["summary"] = s, s
	}
	return rendered{indent(r), meta}
}

func indent(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ")
	return append(b, '\n')
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func loadStore(file string) (*store, error) {
	s := &store{Calendars: map[string]*calendar{}}
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, err
	}
	return s, nil
}

func Calendars(dir string) (map[string]files.File, error) {
	s, err := loadStore(filepath.Join(dir, stateName))
	if err != nil {
		return nil, err
	}
	out := map[string]files.File{}
	for name, r := range renderAll(s) {
		sum := digest(r.content)
		out[name] = files.File{Size: int64(len(r.content)), SHA256: sum, Text: len(r.content) <= files.NoiseLimit,
			Blob: filepath.Join(dir, blobsDir, sum), ContentType: "application/json", Metadata: r.meta}
	}
	return out, nil
}

func writeBlobs(dir string, s *store) error {
	blobs := filepath.Join(dir, blobsDir)
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		return err
	}
	used := map[string]bool{}
	var errs []error
	for _, r := range renderAll(s) {
		sum := digest(r.content)
		if used[sum] {
			continue
		}
		used[sum] = true
		if _, err := os.Stat(filepath.Join(blobs, sum)); err != nil {
			errs = append(errs, os.WriteFile(filepath.Join(blobs, sum), r.content, 0o644))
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

var writePath = regexp.MustCompile(`^/calendar/v3/calendars(/[^/]+(/clear|/events(/import|/[^/]+(/move)?)?)?)?$`)

func entries(c record.Call) (string, []map[string]any, bool) {
	if c.Service != service || c.Kind != record.Request || c.Status < 200 || c.Status >= 300 || c.Method == "GET" {
		return "", nil, false
	}
	path := c.Path
	if rest, ok := strings.CutPrefix(path, ControlPrefix); ok {
		if strings.HasSuffix(rest, "/invalidate-sync") {
			return "", nil, false
		}
		path = "/calendar/v3/" + rest
	}
	if !writePath.MatchString(path) || strings.HasSuffix(path, "/watch") || strings.HasSuffix(path, "/events/quickAdd") || strings.HasSuffix(path, "/instances") {
		return "", nil, false
	}
	return "", nil, true
}
