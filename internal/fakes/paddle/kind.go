package paddle

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

type Config struct {
	fake.Routing
	WebhookPath        string `json:"webhook_path,omitempty"`
	DefaultPaymentLink string `json:"default_payment_link,omitempty"`
}

func (c *Config) Check([]string) error {
	if c.WebhookPath != "" && !strings.HasPrefix(c.WebhookPath, "/") {
		return fmt.Errorf("fakes.paddle.webhook_path %q must start with /", c.WebhookPath)
	}
	if c.DefaultPaymentLink != "" {
		u, err := url.Parse(c.DefaultPaymentLink)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("fakes.paddle.default_payment_link %q is not an http or https URL", c.DefaultPaymentLink)
		}
	}
	return nil
}

var Kind = fake.Kind{
	Name:   "paddle",
	Hosts:  func(fake.Config) []string { return []string{"api.paddle.com", "sandbox-api.paddle.com"} },
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_PADDLE_URL", "DOPPEL_FAKE_PADDLE_WEBHOOK_SECRET"}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(h.StateFile(), cfg.(*Config), h.Clock, h.Recorder, h.Activity, h.Webhooks)
		if err != nil {
			return nil, err
		}
		url, err := h.ServeStable(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		f.SetBaseURL(url)
		return &instance{Fake: f, env: map[string]string{
			"DOPPEL_FAKE_PADDLE_URL":            url,
			"DOPPEL_FAKE_PADDLE_WEBHOOK_SECRET": WebhookSecret,
		}}, nil
	},
	WebhookEvent: "event_type",
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

func (i *instance) SetApp(url string, transport http.RoundTripper) { i.Fake.SetApp(url, transport) }
