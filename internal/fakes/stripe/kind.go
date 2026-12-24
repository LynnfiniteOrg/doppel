package stripe

import (
	"fmt"
	"net/http"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

type Config struct {
	fake.Routing
	WebhookPath        string `json:"webhook_path"`
	ConnectWebhookPath string `json:"connect_webhook_path,omitempty"`
	APIVersion         string `json:"api_version,omitempty"`
}

func (c *Config) Check([]string) error {
	if c.APIVersion == "" {
		return nil
	}
	if _, err := parseVersion(c.APIVersion, ""); err != nil {
		return fmt.Errorf("api_version: %s", err.body["error"].(object)["message"])
	}
	return nil
}

var Kind = fake.Kind{
	Name:   "stripe",
	Hosts:  func(fake.Config) []string { return []string{"api.stripe.com", "connect.stripe.com"} },
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_STRIPE_URL", "DOPPEL_FAKE_STRIPE_WEBHOOK_SECRET"}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(h.StateFile(), h.Clock, h.Recorder, h.Activity, h.Webhooks)
		if err != nil {
			return nil, err
		}
		if err := f.SetAPIVersion(cfg.(*Config).APIVersion); err != nil {
			f.Close()
			return nil, err
		}
		url, err := h.Serve(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		f.SetBaseURL(url)
		return &instance{Fake: f, webhookPath: cfg.(*Config).WebhookPath, connectPath: cfg.(*Config).ConnectWebhookPath, env: map[string]string{
			"DOPPEL_FAKE_STRIPE_URL":            url,
			"DOPPEL_FAKE_STRIPE_WEBHOOK_SECRET": WebhookSecret,
		}}, nil
	},
	WebhookEvent: "type",
	Versioned:    &fake.Versioned{Title: "Stripe", Setting: "fakes.stripe.api_version", SameLine: sameVersionLine},
}

type instance struct {
	*Fake
	webhookPath string
	connectPath string
	env         map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

func (i *instance) SetApp(url string, transport http.RoundTripper) {
	i.SetAppTarget(url, transport)
	if i.webhookPath != "" {
		i.SetWebhookURL(url+i.webhookPath, transport)
	}
	if i.connectPath != "" {
		i.SetConnectWebhookURL(url + i.connectPath)
	}
}
