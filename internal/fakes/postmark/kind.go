package postmark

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
	InboundUser string `json:"inbound_user,omitempty"`

	dir string
}

func (c *Config) SetDir(dir string) { c.dir = dir }

func (c *Config) Check([]string) error {
	if strings.ContainsAny(c.InboundUser, ":@/") {
		return fmt.Errorf("fakes.postmark.inbound_user %q must be a user name, without ':', '@' or '/'", c.InboundUser)
	}
	return mailmsg.CheckPath("postmark", c.InboundPath)
}

var Kind = fake.Kind{
	Name:   "postmark",
	Hosts:  func(fake.Config) []string { return []string{"api.postmarkapp.com"} },
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_POSTMARK_URL", "DOPPEL_FAKE_POSTMARK_INBOUND_PASSWORD"}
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
			"DOPPEL_FAKE_POSTMARK_URL":              url,
			"DOPPEL_FAKE_POSTMARK_INBOUND_PASSWORD": InboundPassword,
		}}, nil
	},
	Entries: func(c record.Call) (string, []map[string]any, bool) {
		if c.Service != service || c.Kind != record.Request || c.Method != "POST" || c.Status != 200 {
			return "", nil, false
		}
		if emails := Emails(c.Path, c.Request, c.Response); len(emails) > 0 {
			return "emails", emails, true
		}
		return "", nil, false
	},
	WebhookEvent: "OriginalRecipient",
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }
