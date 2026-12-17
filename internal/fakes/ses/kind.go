package ses

import (
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Config struct {
	fake.Routing
}

func (c *Config) Check([]string) error { return nil }

var Kind = fake.Kind{
	Name:   "ses",
	Hosts:  func(fake.Config) []string { return []string{"email.*.amazonaws.com"} },
	Config: func() fake.Config { return &Config{} },
	Vars:   func(fake.Config) []string { return []string{"DOPPEL_FAKE_SES_URL"} },
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(h.StateFile(), h.Clock, h.Recorder, h.Activity)
		if err != nil {
			return nil, err
		}
		url, err := h.Serve(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return &instance{Fake: f, env: map[string]string{"DOPPEL_FAKE_SES_URL": url}}, nil
	},
	Entries: func(c record.Call) (string, []map[string]any, bool) {
		if c.Service != service || c.Kind != record.Request || c.Method != "POST" || c.Status != 200 {
			return "", nil, false
		}
		req, ok := c.Request.(map[string]any)
		if !ok {
			return "", nil, false
		}
		var email map[string]any
		switch c.Path {
		case v2Path:
			email = EmailV2(req)
		case "/":
			email = EmailV1(req)
		}
		if email == nil {
			return "", nil, false
		}
		return "emails", []map[string]any{email}, true
	},
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }
