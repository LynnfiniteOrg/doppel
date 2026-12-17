package paypal

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

type Config struct {
	fake.Routing
	WebhookPath  string `json:"webhook_path,omitempty"`
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	Environment  string `json:"environment,omitempty"`
}

func (c *Config) Check([]string) error {
	if c.WebhookPath != "" && !strings.HasPrefix(c.WebhookPath, "/") {
		return fmt.Errorf("fakes.paypal.webhook_path %q must start with /", c.WebhookPath)
	}
	if (c.ClientID == "") != (c.ClientSecret == "") {
		return fmt.Errorf("fakes.paypal: set both client_id and client_secret, or neither")
	}
	switch c.Environment {
	case "":
		c.Environment = "sandbox"
	case "sandbox", "live":
	default:
		return fmt.Errorf("fakes.paypal.environment %q is not supported (sandbox, live)", c.Environment)
	}
	return nil
}

var Kind = fake.Kind{
	Name: "paypal",
	Hosts: func(fake.Config) []string {
		return []string{"api-m.paypal.com", "api-m.sandbox.paypal.com", "api.paypal.com", "api.sandbox.paypal.com"}
	},
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_PAYPAL_URL", "DOPPEL_FAKE_PAYPAL_WEBHOOK_ID"}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		c := cfg.(*Config)
		f, err := New(h.StateFile(), c, h.Clock, h.Recorder, h.Activity, h.Webhooks)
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
			"DOPPEL_FAKE_PAYPAL_URL":        url,
			"DOPPEL_FAKE_PAYPAL_WEBHOOK_ID": ConfiguredWebhookID,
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
