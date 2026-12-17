package fcm

import (
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const DefaultProject = "doppel-fake-project"

type Config struct {
	fake.Routing
	ProjectID string `json:"project_id"`
}

var projectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

func (c *Config) Check([]string) error {
	if c.ProjectID == "" {
		c.ProjectID = DefaultProject
	}
	if !projectID.MatchString(c.ProjectID) {
		return fmt.Errorf("fakes.fcm.project_id %q is not a Google Cloud project id (6 to 30 lowercase letters, digits and hyphens, starting with a letter)", c.ProjectID)
	}
	return nil
}

var Section = fake.Section{Name: "push", Title: "Push notifications", Key: []string{"to"}, Label: []string{"to", "title"}, Required: []string{"to"}}

var Kind = fake.Kind{
	Name: "fcm",
	Hosts: func(fake.Config) []string {
		return []string{"fcm.googleapis.com", "iid.googleapis.com", googleauth.TokenHost}
	},
	SharedHosts: map[string]string{googleauth.TokenHost: googleauth.Key},
	Config:      func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_FCM_URL", "DOPPEL_FAKE_FCM_PROJECT_ID", "DOPPEL_FAKE_FCM_SERVICE_ACCOUNT"}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		c := cfg.(*Config)
		f, err := New(h.StateFile(), c.ProjectID, h.Clock, h.Recorder, h.Activity)
		if err != nil {
			return nil, err
		}
		url, err := h.ServeStable(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		f.SetBaseURL(url)
		sa, _ := json.Marshal(ServiceAccount(c.ProjectID, url))
		return &instance{Fake: f, env: map[string]string{
			"DOPPEL_FAKE_FCM_URL":             url,
			"DOPPEL_FAKE_FCM_PROJECT_ID":      c.ProjectID,
			"DOPPEL_FAKE_FCM_SERVICE_ACCOUNT": string(sa),
		}}, nil
	},
	Entries:  entries,
	Sections: []fake.Section{Section},
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

func entries(c record.Call) (string, []map[string]any, bool) {
	if c.Service != "fcm" || c.Kind != record.Request || c.Status != 200 || !sendPath.MatchString(c.Path) {
		return "", nil, false
	}
	req, ok := c.Request.(map[string]any)
	if !ok || req["validate_only"] == true {
		return "", nil, false
	}
	msg, ok := req["message"].(map[string]any)
	if !ok {
		return "", nil, false
	}
	item := map[string]any{"via": "fcm"}
	switch {
	case msg["token"] != nil:
		item["to"] = msg["token"]
	case msg["fid"] != nil:
		item["to"] = msg["fid"]
	case msg["topic"] != nil:
		item["to"] = fmt.Sprint("/topics/", msg["topic"])
	case msg["condition"] != nil:
		item["to"] = msg["condition"]
	}
	for _, k := range []string{"notification", "data", "android", "webpush", "apns", "fcm_options"} {
		if v, ok := msg[k]; ok {
			item[k] = v
		}
	}
	if n, ok := msg["notification"].(map[string]any); ok {
		if t, ok := n["title"].(string); ok {
			item["title"] = t
		}
	}
	return "push", []map[string]any{item}, true
}
