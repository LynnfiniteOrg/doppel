package sendgrid

import (
	"fmt"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Config struct {
	fake.Routing
	InboundPath string `json:"inbound_path,omitempty"`
	InboundRaw  bool   `json:"inbound_raw,omitempty"`
	InboundUser string `json:"inbound_user,omitempty"`

	dir string
}

func (c *Config) SetDir(dir string) { c.dir = dir }

func (c *Config) Check([]string) error {
	if strings.ContainsAny(c.InboundUser, ":@/") {
		return fmt.Errorf("fakes.sendgrid.inbound_user %q must be a user name, without ':', '@' or '/'", c.InboundUser)
	}
	return mailmsg.CheckPath("sendgrid", c.InboundPath)
}

var Kind = fake.Kind{
	Name:   "sendgrid",
	Hosts:  func(fake.Config) []string { return []string{"api.sendgrid.com"} },
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_SENDGRID_URL", "DOPPEL_FAKE_SENDGRID_INBOUND_PASSWORD", "DOPPEL_FAKE_SENDGRID_INBOUND_PUBLIC_KEY"}
	},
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
		c := cfg.(*Config)
		f.SetInbound(h.Webhooks, c, c.dir)
		return &instance{Fake: f, env: map[string]string{
			"DOPPEL_FAKE_SENDGRID_URL":                url,
			"DOPPEL_FAKE_SENDGRID_INBOUND_PASSWORD":   InboundPassword,
			"DOPPEL_FAKE_SENDGRID_INBOUND_PUBLIC_KEY": PublicKey,
		}}, nil
	},
	Entries: func(c record.Call) (string, []map[string]any, bool) {
		if c.Service != service || c.Kind != record.Request || c.Method != "POST" || c.Path != sendPath || c.Status != 202 {
			return "", nil, false
		}
		body, ok := c.Request.(map[string]any)
		if !ok {
			return "", nil, false
		}
		if emails := Emails(body); len(emails) > 0 {
			return "emails", emails, true
		}
		return "", nil, false
	},
	WebhookEvent: "to",
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }
