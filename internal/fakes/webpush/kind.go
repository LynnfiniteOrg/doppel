package webpush

import (
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Config struct{}

func (c *Config) Check([]string) error { return nil }

var Section = fake.Section{Name: "push", Title: "Push notifications", Key: []string{"to"}, Label: []string{"to", "title"}, Required: []string{"to"}}

var Kind = fake.Kind{
	Name:   "webpush",
	Config: func() fake.Config { return &Config{} },
	Vars:   func(fake.Config) []string { return []string{"DOPPEL_FAKE_WEBPUSH_URL"} },
	Start: func(_ fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(h.StateFile(), h.Clock, h.Recorder, h.Activity)
		if err != nil {
			return nil, err
		}
		url, err := h.ServeStable(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		f.SetBaseURL(url)
		return &instance{Fake: f, env: map[string]string{"DOPPEL_FAKE_WEBPUSH_URL": url}}, nil
	},
	Entries:  entries,
	Sections: []fake.Section{Section},
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

func entries(c record.Call) (string, []map[string]any, bool) {
	if c.Service != "webpush" || c.Kind != record.Request || !strings.HasPrefix(c.Path, PushPrefix) || c.Status != 201 {
		return "", nil, false
	}
	req, ok := c.Request.(map[string]any)
	if !ok {
		return "", nil, false
	}
	item := map[string]any{"via": "webpush"}
	for _, k := range []string{"to", "payload", "ttl", "urgency", "topic", "encoding", "vapid", "error"} {
		if v, ok := req[k]; ok {
			item[k] = v
		}
	}
	if t := title(req["payload"]); t != "" {
		item["title"] = t
	}
	return "push", []map[string]any{item}, true
}

func title(payload any) string {
	m, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	if s, ok := m["title"].(string); ok {
		return s
	}
	if n, ok := m["notification"].(map[string]any); ok {
		if s, ok := n["title"].(string); ok {
			return s
		}
	}
	return ""
}
