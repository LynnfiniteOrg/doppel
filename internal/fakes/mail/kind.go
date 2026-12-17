package mail

import (
	"fmt"
	"net"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Config struct {
	fake.Routing
	Provider string `json:"provider"`
}

func (c *Config) Check([]string) error {
	if c.Provider == "" {
		c.Provider = "resend"
	}
	if c.Provider != "resend" && c.Provider != "smtp" {
		return fmt.Errorf("fakes.mail.provider %q is not supported (resend, smtp)", c.Provider)
	}
	return nil
}

var Kind = fake.Kind{
	Name: "mail",
	Hosts: func(cfg fake.Config) []string {
		if cfg.(*Config).Provider == "resend" {
			return []string{"api.resend.com"}
		}
		return nil
	},
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_MAIL_URL", "DOPPEL_FAKE_SMTP_HOST", "DOPPEL_FAKE_SMTP_PORT"}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		if cfg.(*Config).Provider == "smtp" {
			s, err := NewSMTP(h.StateFile(), h.Clock, h.Recorder, h.Activity)
			if err != nil {
				return nil, err
			}
			host, port := s.Addr()
			h.Name(net.JoinHostPort(host, port), SMTPName)
			return &instance{closer: s, env: map[string]string{"DOPPEL_FAKE_SMTP_HOST": host, "DOPPEL_FAKE_SMTP_PORT": port}}, nil
		}
		f, err := New(h.StateFile(), h.Clock, h.Recorder, h.Activity)
		if err != nil {
			return nil, err
		}
		url, err := h.Serve(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return &instance{closer: f, env: map[string]string{"DOPPEL_FAKE_MAIL_URL": url}}, nil
	},
	Entries: func(c record.Call) (string, []map[string]any, bool) {
		if c.Service != "mail" || !isSend(c) {
			return "", nil, false
		}
		if e := emails(c); len(e) > 0 {
			return "emails", e, true
		}
		return "", nil, false
	},
}

type instance struct {
	closer interface{ Close() error }
	env    map[string]string
}

func (i *instance) Env() map[string]string { return i.env }
func (i *instance) Close() error           { return i.closer.Close() }

func isSend(c record.Call) bool {
	if c.Method == "SMTP" {
		return c.Path == "DATA" && c.Status == 250
	}
	return c.Method == "POST" && c.Status < 300 && (c.Path == "/emails" || c.Path == "/emails/batch")
}

func emails(c record.Call) []map[string]any {
	var bodies []any
	switch {
	case c.Method == "SMTP":
		bodies = []any{c.Request}
	case c.Path == "/emails":
		bodies = []any{c.Request}
	case c.Path == "/emails/batch":
		bodies, _ = c.Request.([]any)
	}
	var out []map[string]any
	for _, body := range bodies {
		m, ok := body.(map[string]any)
		if !ok {
			continue
		}
		email := map[string]any{}
		for k, v := range m {
			if !fake.IsSecretField(k) {
				email[k] = v
			}
		}
		for _, k := range []string{"to", "cc", "bcc"} {
			if v, ok := m[k]; ok {
				if _, isList := v.([]any); !isList {
					v = []any{v}
				}
				email[k] = v
			}
		}
		if _, ok := email["subject"]; !ok {
			email["subject"] = nil
		}
		out = append(out, email)
	}
	return out
}
