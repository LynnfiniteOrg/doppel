package sms

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Config struct {
	fake.Routing
	Provider       string            `json:"provider"`
	VerifyCode     string            `json:"verify_code,omitempty"`
	VerifyServices map[string]string `json:"verify_services,omitempty"`
}

var verifyCode = regexp.MustCompile(`^[0-9]{4,10}$`)

func (c *Config) Check([]string) error {
	if c.Provider == "" {
		c.Provider = "twilio"
	}
	if c.Provider != "twilio" {
		return fmt.Errorf("fakes.sms.provider %q is not supported (twilio)", c.Provider)
	}
	if c.VerifyCode != "" && !verifyCode.MatchString(c.VerifyCode) {
		return fmt.Errorf("fakes.sms.verify_code %q is not 4 to 10 digits", c.VerifyCode)
	}
	sids := make([]string, 0, len(c.VerifyServices))
	for sid := range c.VerifyServices {
		sids = append(sids, sid)
	}
	sort.Strings(sids)
	for _, sid := range sids {
		if !serviceSid.MatchString(sid) {
			return fmt.Errorf("fakes.sms.verify_services key %q is not a Verify service sid (VA and 32 hex digits)", sid)
		}
		if c.VerifyServices[sid] == "" {
			return fmt.Errorf("fakes.sms.verify_services.%s needs a friendly name", sid)
		}
	}
	return nil
}

var Kind = fake.Kind{
	Name:   "sms",
	Hosts:  func(fake.Config) []string { return []string{"api.twilio.com", "verify.twilio.com"} },
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_SMS_URL", "DOPPEL_FAKE_SMS_AUTH_TOKEN"}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(h.StateFile(), h.Clock, h.Recorder, h.Activity, h.Webhooks)
		if err != nil {
			return nil, err
		}
		if c, ok := cfg.(*Config); ok {
			f.SetVerify(VerifyConfig{Code: c.VerifyCode, Services: c.VerifyServices})
		}
		url, err := h.Serve(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return &instance{Fake: f, env: map[string]string{"DOPPEL_FAKE_SMS_URL": url, "DOPPEL_FAKE_SMS_AUTH_TOKEN": AuthToken}}, nil
	},
	Entries: func(c record.Call) (string, []map[string]any, bool) {
		if c.Service != "sms" || c.Kind != record.Request {
			return "", nil, false
		}
		if isSMSSend(c) {
			return "sms", []map[string]any{smsMessage(c)}, true
		}
		if msg, ok := verifyText(c); ok {
			return "sms", []map[string]any{msg}, true
		}
		return "", nil, false
	},
	WebhookEvent: "MessageStatus",
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

func isSMSSend(c record.Call) bool {
	_, ok := c.Request.(map[string]any)
	return c.Method == "POST" && c.Status < 300 && ok && strings.HasSuffix(c.Path, "/Messages.json")
}

func smsMessage(c record.Call) map[string]any {
	msg := map[string]any{}
	for k, v := range c.Request.(map[string]any) {
		if !fake.IsSecretField(k) {
			msg[k] = v
		}
	}
	for _, k := range []string{"MediaUrl", "PersistentAction"} {
		if v, ok := msg[k]; ok {
			if _, isList := v.([]any); !isList {
				msg[k] = []any{v}
			}
		}
	}
	return msg
}

func verifyText(c record.Call) (map[string]any, bool) {
	req, ok := c.Request.(map[string]any)
	parts := strings.Split(strings.Trim(c.Path, "/"), "/")
	if !ok || c.Method != "POST" || c.Status >= 300 || len(parts) != 4 || parts[0] != "v2" || parts[1] != "Services" || parts[3] != "Verifications" {
		return nil, false
	}
	if ch := req["Channel"]; ch != "sms" && ch != "whatsapp" {
		return nil, false
	}
	msg := map[string]any{"ServiceSid": parts[2]}
	for k, v := range req {
		if !fake.IsSecretField(k) {
			msg[k] = v
		}
	}
	if body, ok := c.Headers[SMSBodyHeader]; ok {
		msg["Body"] = body
	}
	return msg, true
}
