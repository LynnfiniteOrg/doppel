package captcha

import (
	"fmt"
	"regexp"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

type Config struct {
	fake.Routing
	Hostname  string `json:"hostname"`
	Recaptcha string `json:"recaptcha"`
}

var hostname = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]+)?$`)

func (c *Config) Check([]string) error {
	if c.Hostname == "" {
		c.Hostname = "localhost"
	}
	if !hostname.MatchString(c.Hostname) {
		return fmt.Errorf("fakes.captcha.hostname %q is not a hostname", c.Hostname)
	}
	if c.Recaptcha == "" {
		c.Recaptcha = "v3"
	}
	if c.Recaptcha != "v2" && c.Recaptcha != "v3" {
		return fmt.Errorf("fakes.captcha.recaptcha %q is not supported (v2, v3)", c.Recaptcha)
	}
	return nil
}

var Kind = fake.Kind{
	Name: "captcha",
	Hosts: func(fake.Config) []string {
		return []string{"challenges.cloudflare.com", "www.google.com", "www.recaptcha.net", "api.hcaptcha.com", "hcaptcha.com"}
	},
	Config: func() fake.Config { return &Config{} },
	Vars:   func(fake.Config) []string { return []string{"DOPPEL_FAKE_CAPTCHA_URL"} },
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f := New(cfg.(*Config), h.Clock, h.Recorder, h.Activity)
		url, err := h.Serve(f)
		if err != nil {
			return nil, err
		}
		return &instance{env: map[string]string{"DOPPEL_FAKE_CAPTCHA_URL": url}}, nil
	},
}

type instance struct{ env map[string]string }

func (i *instance) Env() map[string]string { return i.env }
func (i *instance) Close() error           { return nil }
