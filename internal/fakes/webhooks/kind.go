package webhooks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Config struct {
	Responses []Response `json:"responses"`
}

type Response struct {
	Path    string            `json:"path"`
	Method  string            `json:"method"`
	Status  int               `json:"status"`
	Body    json.RawMessage   `json:"body"`
	Headers map[string]string `json:"headers"`
	Times   int               `json:"times"`
}

func (c *Config) Check([]string) error {
	for i := range c.Responses {
		r := &c.Responses[i]
		key := fmt.Sprintf("fakes.webhooks.responses[%d]", i)
		if !strings.HasPrefix(r.Path, "/") {
			return fmt.Errorf("%s.path %q must start with /", key, r.Path)
		}
		r.Method = strings.ToUpper(r.Method)
		if r.Status == 0 {
			r.Status = 200
		}
		if r.Status < 200 || r.Status > 599 {
			return fmt.Errorf("%s.status %d is not supported (200 to 599)", key, r.Status)
		}
		if r.Times < 0 {
			return fmt.Errorf("%s.times %d must not be negative", key, r.Times)
		}
		if len(r.Body) > 0 && !json.Valid(r.Body) {
			return fmt.Errorf("%s.body is not valid JSON", key)
		}
		for name := range r.Headers {
			if http.CanonicalHeaderKey(name) == "Content-Length" {
				return fmt.Errorf("%s.headers %q is not supported (doppel sets it)", key, name)
			}
		}
	}
	return nil
}

var Section = fake.Section{Name: "webhooks", Title: "Webhooks sent", Key: []string{"url"}, Label: []string{"url", "event"}, Required: []string{"url"}}

var Kind = fake.Kind{
	Name:   "webhooks",
	Config: func() fake.Config { return &Config{} },
	Vars:   func(fake.Config) []string { return []string{"DOPPEL_FAKE_WEBHOOKS_URL"} },
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(h.StateFile(), cfg.(*Config), h.Recorder, h.Activity)
		if err != nil {
			return nil, err
		}
		url, err := serve(h, f)
		if err != nil {
			f.Close()
			return nil, err
		}
		f.SetBaseURL(url)
		return &instance{Fake: f, env: map[string]string{"DOPPEL_FAKE_WEBHOOKS_URL": url + BasePath}}, nil
	},
	Entries:  entries,
	Sections: []fake.Section{Section},
}

func serve(h *fake.Host, f *Fake) (string, error) { return h.ServeStable(f) }

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

func entries(c record.Call) (string, []map[string]any, bool) {
	if c.Service != "webhooks" || c.Kind != record.Request {
		return "", nil, false
	}
	req, ok := c.Request.(map[string]any)
	if !ok {
		return "", nil, false
	}
	item := map[string]any{"method": c.Method, "status": c.Status}
	for _, k := range []string{"url", "event", "headers", "body"} {
		if v, ok := req[k]; ok {
			item[k] = v
		}
	}
	return "webhooks", []map[string]any{item}, true
}
