package slack

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	BotToken     = "xoxb-0000000001-0000000001-doppelfakeslackbottoken"
	ClientID     = "0000000001.0000000001"
	ClientSecret = "doppel_fake_slack_client_secret"
)

type Config struct {
	fake.Routing
	Team           Team      `json:"team"`
	Bot            Bot       `json:"bot"`
	Users          []User    `json:"users"`
	Channels       []Channel `json:"channels"`
	WebhookChannel string    `json:"webhook_channel"`
}

type Team struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Domain string `json:"domain"`
}

type Bot struct {
	Name string `json:"name"`
}

type User struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RealName string `json:"real_name"`
	Email    string `json:"email"`
	Admin    bool   `json:"admin"`
	Deleted  bool   `json:"deleted"`
}

type Channel struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Private   bool     `json:"private"`
	Archived  bool     `json:"archived"`
	Topic     string   `json:"topic"`
	Purpose   string   `json:"purpose"`
	Members   []string `json:"members"`
	BotMember *bool    `json:"bot_member"`
}

var (
	idPattern   = regexp.MustCompile(`^[A-Z0-9]+$`)
	namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)
)

func (c *Config) Check([]string) error {
	if c.Team.ID == "" {
		c.Team.ID = "T0000000001"
	}
	if c.Team.Name == "" {
		c.Team.Name = "Doppel"
	}
	if c.Team.Domain == "" {
		c.Team.Domain = strings.ToLower(strings.ReplaceAll(c.Team.Name, " ", "-"))
	}
	if !idPattern.MatchString(c.Team.ID) || c.Team.ID[0] != 'T' {
		return fmt.Errorf("fakes.slack.team.id %q is not a Slack team id (T and capitals or digits)", c.Team.ID)
	}
	if c.Bot.Name == "" {
		c.Bot.Name = "doppel"
	}
	if c.Users == nil {
		c.Users = []User{
			{Name: "ada", RealName: "Ada Lovelace", Email: "ada@example.com", Admin: true},
			{Name: "bob", RealName: "Bob Example", Email: "bob@example.com"},
		}
	}
	if c.Channels == nil {
		c.Channels = []Channel{
			{Name: "general", Topic: "Company-wide announcements", Purpose: "This channel is for everything"},
			{Name: "random", Purpose: "Non-work banter"},
		}
	}
	if len(c.Channels) == 0 {
		return fmt.Errorf("fakes.slack.channels must not be empty")
	}
	users := map[string]string{}
	for i := range c.Users {
		u := &c.Users[i]
		if u.ID == "" {
			u.ID = fmt.Sprintf("U%010d", i+1)
		}
		if !idPattern.MatchString(u.ID) || u.ID[0] != 'U' && u.ID[0] != 'W' {
			return fmt.Errorf("fakes.slack.users[%d].id %q is not a Slack user id (U and capitals or digits)", i, u.ID)
		}
		if !namePattern.MatchString(u.Name) {
			return fmt.Errorf("fakes.slack.users[%d].name %q is not a Slack user name (lowercase, digits, . _ -)", i, u.Name)
		}
		if users[u.ID] != "" || users[u.Name] != "" {
			return fmt.Errorf("fakes.slack.users[%d] repeats %q", i, u.Name)
		}
		if u.RealName == "" {
			u.RealName = u.Name
		}
		users[u.ID], users[u.Name] = u.ID, u.ID
	}
	seen := map[string]bool{}
	for i := range c.Channels {
		ch := &c.Channels[i]
		if ch.ID == "" {
			prefix := "C"
			ch.ID = fmt.Sprintf("%s%010d", prefix, i+1)
		}
		if !idPattern.MatchString(ch.ID) || ch.ID[0] != 'C' && ch.ID[0] != 'G' {
			return fmt.Errorf("fakes.slack.channels[%d].id %q is not a Slack channel id (C and capitals or digits)", i, ch.ID)
		}
		if !namePattern.MatchString(ch.Name) {
			return fmt.Errorf("fakes.slack.channels[%d].name %q is not a Slack channel name (lowercase, digits, . _ -)", i, ch.Name)
		}
		if seen[ch.ID] || seen[ch.Name] {
			return fmt.Errorf("fakes.slack.channels[%d] repeats %q", i, ch.Name)
		}
		seen[ch.ID], seen[ch.Name] = true, true
		for j, m := range ch.Members {
			id, ok := users[m]
			if !ok {
				return fmt.Errorf("fakes.slack.channels[%d].members[%d] %q is not one of fakes.slack.users", i, j, m)
			}
			ch.Members[j] = id
		}
		if ch.Members == nil {
			ch.Members = []string{}
			for _, u := range c.Users {
				if !u.Deleted {
					ch.Members = append(ch.Members, u.ID)
				}
			}
		}
		if ch.BotMember == nil {
			yes := true
			ch.BotMember = &yes
		}
	}
	if c.WebhookChannel == "" {
		c.WebhookChannel = c.Channels[0].Name
	}
	c.WebhookChannel = strings.TrimPrefix(c.WebhookChannel, "#")
	if !seen[c.WebhookChannel] {
		return fmt.Errorf("fakes.slack.webhook_channel %q is not one of fakes.slack.channels", c.WebhookChannel)
	}
	return nil
}

var MessagesSection = fake.Section{Name: "messages", Title: "Messages sent", Key: []string{"channel"}, Label: []string{"channel", "text"}, Required: []string{"channel"}}

var Kind = fake.Kind{
	Name:   "slack",
	Hosts:  func(fake.Config) []string { return []string{"slack.com", "hooks.slack.com"} },
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_SLACK_URL", "DOPPEL_FAKE_SLACK_API_URL", "DOPPEL_FAKE_SLACK_BOT_TOKEN", "DOPPEL_FAKE_SLACK_WEBHOOK_URL", "DOPPEL_FAKE_SLACK_CLIENT_ID", "DOPPEL_FAKE_SLACK_CLIENT_SECRET"}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(h.StateFile(), cfg.(*Config), h.Clock, h.Recorder, h.Activity)
		if err != nil {
			return nil, err
		}
		url, err := serve(h, f)
		if err != nil {
			f.Close()
			return nil, err
		}
		f.SetBaseURL(url)
		return &instance{Fake: f, env: map[string]string{
			"DOPPEL_FAKE_SLACK_URL":           url,
			"DOPPEL_FAKE_SLACK_API_URL":       url + "/api/",
			"DOPPEL_FAKE_SLACK_BOT_TOKEN":     BotToken,
			"DOPPEL_FAKE_SLACK_WEBHOOK_URL":   f.DefaultWebhookURL(),
			"DOPPEL_FAKE_SLACK_CLIENT_ID":     ClientID,
			"DOPPEL_FAKE_SLACK_CLIENT_SECRET": ClientSecret,
		}}, nil
	},
	Entries:  entries,
	Sections: []fake.Section{MessagesSection},
}

func serve(h *fake.Host, f *Fake) (string, error) { return h.ServeStable(f) }

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

const ChannelHeader = "Doppel-Slack-Channel"

func entries(c record.Call) (string, []map[string]any, bool) {
	if c.Service != "slack" || c.Kind != record.Request {
		return "", nil, false
	}
	channel, _ := c.Headers[strings.ToLower(ChannelHeader)].(string)
	if channel == "" {
		return "", nil, false
	}
	req, _ := c.Request.(map[string]any)
	if strings.HasPrefix(c.Path, "/services/") {
		if c.Status != http.StatusOK {
			return "", nil, false
		}
		if p, ok := decodeJSON(req["payload"]).(map[string]any); ok {
			req = p
		}
		return "messages", []map[string]any{sentMessage(channel, "webhook", req)}, true
	}
	resp, _ := c.Response.(map[string]any)
	if resp["ok"] != true {
		return "", nil, false
	}
	msg := sentMessage(channel, "api", req)
	switch c.Path {
	case "/api/chat.postEphemeral":
		if u, ok := req["user"].(string); ok {
			msg["visible_to"] = u
		}
	case "/api/files.completeUploadExternal":
		delete(msg, "text")
		if s, ok := req["initial_comment"].(string); ok {
			msg["text"] = s
		}
		var files []any
		list, _ := resp["files"].([]any)
		for _, f := range list {
			if f, ok := f.(map[string]any); ok {
				files = append(files, map[string]any{"name": f["name"], "title": f["title"], "size": f["size"]})
			}
		}
		msg["files"] = files
	}
	return "messages", []map[string]any{msg}, true
}

func sentMessage(channel, via string, p map[string]any) map[string]any {
	msg := map[string]any{"channel": channel, "via": via}
	for from, to := range map[string]string{"text": "text", "thread_ts": "thread", "username": "username"} {
		if v, ok := p[from]; ok && v != "" {
			msg[to] = v
		}
	}
	for _, k := range []string{"blocks", "attachments", "metadata"} {
		if v, ok := p[k]; ok && v != "" {
			msg[k] = decodeJSON(v)
		}
	}
	if v, ok := p["icon_emoji"].(string); ok && v != "" {
		msg["icon"] = v
	} else if v, ok := p["icon_url"].(string); ok && v != "" {
		msg["icon"] = v
	}
	if v, ok := p["reply_broadcast"]; ok && truthy(v) {
		msg["broadcast"] = true
	}
	for _, k := range []string{"unfurl_links", "unfurl_media", "mrkdwn", "link_names", "parse"} {
		if v, ok := p[k]; ok && v != "" {
			msg[k] = v
		}
	}
	return msg
}
