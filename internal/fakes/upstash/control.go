package upstash

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

func (f *Fake) control(r *http.Request, raw []byte, recorded chan struct{}) reply {
	if r.Method != http.MethodPost {
		return jsonReply(405, map[string]string{"error": "the control endpoints take POST"})
	}
	switch {
	case r.URL.Path == controlExpirePath:
		rep := f.expire(raw)
		if len(raw) > 0 {
			rep.request = decodeRecorded(raw)
		}
		return rep
	case strings.HasPrefix(r.URL.Path, controlSchedulePrefix) && strings.HasSuffix(r.URL.Path, "/trigger"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, controlSchedulePrefix), "/trigger")
		status, out := f.fire(id, recorded)
		return jsonReply(status, out)
	}
	return jsonReply(404, map[string]string{"error": "doppel's fake Upstash has no control endpoint " + r.URL.Path})
}

func decodeRecorded(raw []byte) any {
	var v any
	if decodeJSON(raw, &v) != nil {
		return string(raw)
	}
	return v
}

func (f *Fake) expire(raw []byte) reply {
	var req struct {
		Database string   `json:"database"`
		Keys     []string `json:"keys"`
	}
	if len(raw) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return jsonReply(400, map[string]string{"error": "the body is {\"database\": ..., \"keys\": [...]}, both optional: " + err.Error()})
		}
	}
	var names []string
	if req.Database != "" {
		if f.dbs[req.Database] == nil {
			return jsonReply(404, map[string]string{"error": "no database " + req.Database})
		}
		names = []string{req.Database}
	} else {
		for name := range f.dbs {
			names = append(names, name)
		}
		slices.Sort(names)
	}
	expired := []string{}
	now := f.now()
	for _, name := range names {
		db := f.dbs[name]
		keys := req.Keys
		if keys == nil {
			keys = db.sortedKeys(now)
		}
		for _, k := range keys {
			if e := db.lookup(k, now); e != nil && e.expireAt != 0 {
				delete(db.keys, k)
				expired = append(expired, fileName(name, k))
			}
		}
	}
	return jsonReply(200, map[string]any{"expired": expired})
}
