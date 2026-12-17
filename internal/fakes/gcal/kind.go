package gcal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
	"github.com/LynnfiniteOrg/doppel/internal/files"
)

const DefaultProject = "doppel-fake-project"

type Config struct {
	fake.Routing
	ProjectID string            `json:"project_id"`
	Users     []googleauth.User `json:"users"`
	TimeZone  string            `json:"time_zone"`
}

var projectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

func (c *Config) Check([]string) error {
	if c.ProjectID == "" {
		c.ProjectID = DefaultProject
	}
	if !projectID.MatchString(c.ProjectID) {
		return fmt.Errorf("fakes.gcal.project_id %q is not a Google Cloud project id (6 to 30 lowercase letters, digits and hyphens, starting with a letter)", c.ProjectID)
	}
	seen := map[string]bool{}
	for i, u := range c.Users {
		if !strings.Contains(u.Email, "@") {
			return fmt.Errorf("fakes.gcal.users[%d].email %q is not an email address", i, u.Email)
		}
		if seen[strings.ToLower(u.Email)] {
			return fmt.Errorf("fakes.gcal.users[%d].email %q is listed twice", i, u.Email)
		}
		seen[strings.ToLower(u.Email)] = true
	}
	if c.TimeZone == "" {
		c.TimeZone = "UTC"
	}
	if _, err := time.LoadLocation(c.TimeZone); err != nil {
		return fmt.Errorf("fakes.gcal.time_zone %q is not a time zone name (such as Europe/London)", c.TimeZone)
	}
	return nil
}

const (
	VarURL            = "DOPPEL_FAKE_GCAL_URL"
	VarServiceAccount = "DOPPEL_FAKE_GCAL_SERVICE_ACCOUNT"
	VarProjectID      = "DOPPEL_FAKE_GCAL_PROJECT_ID"
	VarClientID       = "DOPPEL_FAKE_GCAL_CLIENT_ID"
	VarClientSecret   = "DOPPEL_FAKE_GCAL_CLIENT_SECRET"
)

const (
	ClientID     = "100000000000-doppelgcal.apps.googleusercontent.com"
	ClientSecret = "GOCSPX-doppel-gcal-client-secret"
)

const KeyID = "doppel0google0service0account0key01"

func ServiceAccount(project, base string) map[string]string {
	email := googleauth.ClientEmail(project)
	return map[string]string{
		"type": "service_account", "project_id": project, "private_key_id": KeyID, "private_key": googleauth.KeyPEM,
		"client_email": email, "client_id": "100000000000000000002", "auth_uri": base + "/o/oauth2/auth",
		"token_uri": base + "/token", "auth_provider_x509_cert_url": base + "/oauth2/v1/certs",
		"client_x509_cert_url": base + "/robot/v1/metadata/x509/" + strings.ReplaceAll(email, "@", "%40"),
		"universe_domain":      "googleapis.com",
	}
}

var Kind = fake.Kind{
	Name: "gcal",
	Hosts: func(fake.Config) []string {
		return []string{"www.googleapis.com", "calendar.googleapis.com", googleauth.AccountsHost, googleauth.TokenHost, googleauth.UserinfoHost}
	},
	SharedHosts: map[string]string{googleauth.AccountsHost: googleauth.Key, googleauth.TokenHost: googleauth.Key, googleauth.UserinfoHost: googleauth.Key},
	Config:      func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{VarURL, VarServiceAccount, VarProjectID, VarClientID, VarClientSecret}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		c := cfg.(*Config)
		clock := h.Clock
		auth, err := googleauth.Open(h.Dir, clock)
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(h.Dir, "gcal")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			auth.Close()
			return nil, err
		}
		f, err := New(filepath.Join(dir, stateName), clock, h.Recorder, h.Activity, h.Webhooks, auth, c.TimeZone)
		if err != nil {
			auth.Close()
			return nil, err
		}
		f.users = c.Users
		url, err := h.ServeStable(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		auth.AddServiceAccount(c.ProjectID, url+"/token")
		auth.EnableUserSignIn(c.Users)
		sa, _ := json.Marshal(ServiceAccount(c.ProjectID, url))
		return &instance{Fake: f, env: map[string]string{
			VarURL: url, VarServiceAccount: string(sa), VarProjectID: c.ProjectID, VarClientID: ClientID, VarClientSecret: ClientSecret,
		}}, nil
	},
	Entries: entries,
	Files: func(fakesDir string) (map[string]files.File, error) {
		return Calendars(filepath.Join(fakesDir, "gcal"))
	},
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

func (i *instance) SetApp(url string, transport http.RoundTripper) { i.Fake.SetApp(url, transport) }
