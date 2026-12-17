package stripe

import (
	"net/http"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

type Config struct {
	fake.Routing
	WebhookPath        string `json:"webhook_path"`
	ConnectWebhookPath string `json:"connect_webhook_path,omitempty"`
}

func (c *Config) Check([]string) error { return nil }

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
