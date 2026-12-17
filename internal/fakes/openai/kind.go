package openai

import (
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/llm"
)

const APIKey = "sk-doppel-fake-openai"

var Endpoints = []string{"chat.completions", "responses", "embeddings", "moderations"}

type Config struct {
	fake.Routing
	llm.Config
}

func (c *Config) Check([]string) error { return c.Config.Check("openai", Endpoints) }

var Kind = fake.Kind{
	Name:   "openai",
	Hosts:  func(fake.Config) []string { return []string{"api.openai.com"} },
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_OPENAI_URL", "DOPPEL_FAKE_OPENAI_API_KEY"}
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
			"DOPPEL_FAKE_OPENAI_URL":     url + "/v1",
			"DOPPEL_FAKE_OPENAI_API_KEY": APIKey,
		}}, nil
	},
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }
