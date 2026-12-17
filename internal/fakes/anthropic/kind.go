package anthropic

import (
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
)

const APIKey = "sk-ant-doppel-fake"

var Endpoints = []string{"messages"}

type Config struct {
	fake.Routing
	llm.Config
}

func (c *Config) Check([]string) error { return c.Config.Check("anthropic", Endpoints) }

var Kind = fake.Kind{
	Name:   "anthropic",
	Hosts:  func(fake.Config) []string { return []string{"api.anthropic.com"} },
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_ANTHROPIC_URL", "DOPPEL_FAKE_ANTHROPIC_API_KEY"}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(h.StateFile(), cfg.(*Config), h.Clock, h.Recorder, h.Activity)
		if err != nil {
			return nil, err
		}
		url, err := h.Serve(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return &instance{Fake: f, env: map[string]string{
			"DOPPEL_FAKE_ANTHROPIC_URL":     url,
			"DOPPEL_FAKE_ANTHROPIC_API_KEY": APIKey,
		}}, nil
	},
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }
