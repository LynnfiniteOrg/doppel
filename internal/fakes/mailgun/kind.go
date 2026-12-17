package mailgun

import (
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Config struct {
	fake.Routing
	InboundPath string `json:"inbound_path,omitempty"`

	dir string
}

func (c *Config) SetDir(dir string) { c.dir = dir }

func (c *Config) Check([]string) error { return mailmsg.CheckPath("mailgun", c.InboundPath) }

var Kind = fake.Kind{
	Name:   "mailgun",
	Hosts:  func(fake.Config) []string { return []string{"api.mailgun.net", "api.eu.mailgun.net"} },
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_MAILGUN_URL", "DOPPEL_FAKE_MAILGUN_WEBHOOK_SIGNING_KEY"}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(h.StateFile(), h.Clock, h.Recorder, h.Activity)
		if err != nil {
			return nil, err
		}
		url, err := h.ServeStable(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		f.self = url
		c := cfg.(*Config)
		f.SetInbound(h.Webhooks, c.InboundPath, c.dir)
		return &instance{Fake: f, env: map[string]string{
			"DOPPEL_FAKE_MAILGUN_URL":                 url,
			"DOPPEL_FAKE_MAILGUN_WEBHOOK_SIGNING_KEY": WebhookSigningKey,
		}}, nil
	},
	Entries: func(c record.Call) (string, []map[string]any, bool) {
		if c.Service != service || c.Kind != record.Request || c.Method != "POST" || c.Status != 200 {
			return "", nil, false
		}
		form, ok := c.Request.(map[string]any)
		if !ok {
			return "", nil, false
		}
		var emails []map[string]any
		switch {
		case messagesPath.MatchString(c.Path):
			emails = Emails(form)
		case mimePath.MatchString(c.Path):
			emails = MIMEEmails(form)
		}
		if len(emails) == 0 {
			return "", nil, false
		}
		return "emails", emails, true
	},
	WebhookEvent: "recipient",
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }
