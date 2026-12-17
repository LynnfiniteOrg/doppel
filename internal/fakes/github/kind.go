package github

import (
	"fmt"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

type Config struct {
	fake.Routing
	Users   []User   `json:"users"`
	Clients []Client `json:"clients"`
}

type User struct {
	Login  string         `json:"login"`
	ID     int64          `json:"id,omitempty"`
	Name   string         `json:"name,omitempty"`
	Email  string         `json:"email,omitempty"`
	Emails []Email        `json:"emails,omitempty"`
	Orgs   []Org          `json:"orgs,omitempty"`
	Teams  []Team         `json:"teams,omitempty"`
	Fields map[string]any `json:"fields,omitempty"`
}

type Email struct {
	Email      string `json:"email"`
	Primary    bool   `json:"primary,omitempty"`
	Verified   bool   `json:"verified,omitempty"`
	Visibility string `json:"visibility,omitempty"`
}

type Org struct {
	Login       string `json:"login"`
	ID          int64  `json:"id,omitempty"`
	Description string `json:"description,omitempty"`
	Private     bool   `json:"private,omitempty"`
}

type Team struct {
	Org         string `json:"org"`
	Slug        string `json:"slug"`
	Name        string `json:"name,omitempty"`
	ID          int64  `json:"id,omitempty"`
	Description string `json:"description,omitempty"`
	Permission  string `json:"permission,omitempty"`
	Privacy     string `json:"privacy,omitempty"`
}

type Client struct {
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	RedirectURIs []string `json:"redirect_uris,omitempty"`
}

var DefaultUser = User{Login: "doppel-user", Name: "Doppel User", Email: "doppel-user@example.com"}

func (c *Config) Check([]string) error {
	if len(c.Users) == 0 {
		c.Users = []User{DefaultUser}
	}
	ids := map[int64]bool{}
	logins := map[string]bool{}
	orgIDs := map[string]int64{}
	teamIDs := map[string]int64{}
	for i := range c.Users {
		u := &c.Users[i]
		key := fmt.Sprintf("fakes.github.users[%d]", i)
		if u.Login == "" {
			return fmt.Errorf("%s.login is required", key)
		}
		if logins[strings.ToLower(u.Login)] {
			return fmt.Errorf("%s.login %q is listed twice", key, u.Login)
		}
		logins[strings.ToLower(u.Login)] = true
		if u.ID == 0 {
			u.ID = int64(i + 1)
		}
		if ids[u.ID] {
			return fmt.Errorf("%s.id %d is used by another user", key, u.ID)
		}
		ids[u.ID] = true
		if len(u.Emails) == 0 && u.Email != "" {
			u.Emails = []Email{{Email: u.Email, Primary: true, Verified: true, Visibility: "public"}}
		}
		primary := false
		for j, e := range u.Emails {
			if e.Email == "" {
				return fmt.Errorf("%s.emails[%d].email is required", key, j)
			}
			if e.Visibility != "" && e.Visibility != "public" && e.Visibility != "private" {
				return fmt.Errorf("%s.emails[%d].visibility %q is not supported (public, private)", key, j, e.Visibility)
			}
			if e.Primary && primary {
				return fmt.Errorf("%s.emails[%d] is a second primary email", key, j)
			}
			primary = primary || e.Primary
		}
		if !primary && len(u.Emails) > 0 {
			u.Emails[0].Primary = true
		}
		orgs := map[string]bool{}
		for j := range u.Orgs {
			o := &u.Orgs[j]
			if o.Login == "" {
				return fmt.Errorf("%s.orgs[%d].login is required", key, j)
			}
			if o.ID == 0 {
				if id, ok := orgIDs[o.Login]; ok {
					o.ID = id
				} else {
					o.ID = int64(1000 + len(orgIDs) + 1)
				}
			}
			orgIDs[o.Login] = o.ID
			orgs[o.Login] = true
		}
		for j := range u.Teams {
			t := &u.Teams[j]
			if t.Org == "" || t.Slug == "" {
				return fmt.Errorf("%s.teams[%d] needs org and slug", key, j)
			}
			if !orgs[t.Org] {
				return fmt.Errorf("%s.teams[%d].org %q is not one of the user's orgs", key, j, t.Org)
			}
			if t.Name == "" {
				t.Name = t.Slug
			}
			if t.Permission == "" {
				t.Permission = "pull"
			}
			if t.Privacy == "" {
				t.Privacy = "closed"
			}
			if t.Privacy != "closed" && t.Privacy != "secret" {
				return fmt.Errorf("%s.teams[%d].privacy %q is not supported (closed, secret)", key, j, t.Privacy)
			}
			if t.ID == 0 {
				k := t.Org + "/" + t.Slug
				if id, ok := teamIDs[k]; ok {
					t.ID = id
				} else {
					t.ID = int64(2000 + len(teamIDs) + 1)
				}
			}
			teamIDs[t.Org+"/"+t.Slug] = t.ID
		}
	}
	clients := map[string]bool{}
	for i, cl := range c.Clients {
		if cl.ClientID == "" {
			return fmt.Errorf("fakes.github.clients[%d].client_id is required", i)
		}
		if clients[cl.ClientID] {
			return fmt.Errorf("fakes.github.clients[%d].client_id %q is listed twice", i, cl.ClientID)
		}
		clients[cl.ClientID] = true
	}
	return nil
}

var Kind = fake.Kind{
	Name:   "github",
	Hosts:  func(fake.Config) []string { return []string{"github.com", "api.github.com"} },
	Config: func() fake.Config { return &Config{} },
	Vars:   func(fake.Config) []string { return []string{"DOPPEL_FAKE_GITHUB_URL", "DOPPEL_FAKE_GITHUB_API_URL"} },
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(h.StateFile(), cfg.(*Config), h.Clock, h.Recorder, h.Activity)
		if err != nil {
			return nil, err
		}
		url, err := h.ServeStable(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		f.SetBaseURL(url)
		return &instance{Fake: f, env: map[string]string{
			"DOPPEL_FAKE_GITHUB_URL":     url,
			"DOPPEL_FAKE_GITHUB_API_URL": url + "/api/v3",
		}}, nil
	},
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }
