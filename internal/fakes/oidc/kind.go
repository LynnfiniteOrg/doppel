package oidc

import (
	"fmt"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

type Config struct {
	Users   []User   `json:"users"`
	Clients []Client `json:"clients"`
}

type User struct {
	Sub    string         `json:"sub,omitempty"`
	Email  string         `json:"email,omitempty"`
	Name   string         `json:"name,omitempty"`
	Claims map[string]any `json:"claims,omitempty"`
}

type Client struct {
	ClientID               string   `json:"client_id"`
	ClientSecret           string   `json:"client_secret,omitempty"`
	RedirectURIs           []string `json:"redirect_uris,omitempty"`
	PostLogoutRedirectURIs []string `json:"post_logout_redirect_uris,omitempty"`
}

var DefaultUser = User{Sub: "user-1", Email: "doppel-user@example.com", Name: "Doppel User"}

func (c *Config) Check([]string) error {
	if len(c.Users) == 0 {
		c.Users = []User{DefaultUser}
	}
	subs, emails := map[string]bool{}, map[string]bool{}
	for i := range c.Users {
		u := &c.Users[i]
		key := fmt.Sprintf("fakes.oidc.users[%d]", i)
		if u.Sub == "" {
			u.Sub = fmt.Sprintf("user-%d", i+1)
		}
		if subs[u.Sub] {
			return fmt.Errorf("%s.sub %q is used by another user", key, u.Sub)
		}
		subs[u.Sub] = true
		if e := strings.ToLower(u.Email); e != "" {
			if emails[e] {
				return fmt.Errorf("%s.email %q is used by another user", key, u.Email)
			}
			emails[e] = true
		}
		for k := range u.Claims {
			switch k {
			case "sub", "iss", "aud", "exp", "iat", "auth_time", "nonce", "azp", "at_hash", "sid":
				return fmt.Errorf("%s.claims.%s is set by the fake and can't be configured", key, k)
			case "email", "name":
				return fmt.Errorf("%s.claims.%s: use %s.%s", key, k, key, k)
			}
		}
	}
	ids := map[string]bool{}
	for i, cl := range c.Clients {
		if cl.ClientID == "" {
			return fmt.Errorf("fakes.oidc.clients[%d].client_id is required", i)
		}
		if ids[cl.ClientID] {
			return fmt.Errorf("fakes.oidc.clients[%d].client_id %q is listed twice", i, cl.ClientID)
		}
		ids[cl.ClientID] = true
	}
	return nil
}

var Kind = fake.Kind{
	Name:   "oidc",
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{"DOPPEL_FAKE_OIDC_URL", "DOPPEL_FAKE_OIDC_ISSUER", "DOPPEL_FAKE_OIDC_DISCOVERY_URL"}
	},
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
			"DOPPEL_FAKE_OIDC_URL":           f.baseURL(),
			"DOPPEL_FAKE_OIDC_ISSUER":        f.issuer(),
			"DOPPEL_FAKE_OIDC_DISCOVERY_URL": f.endpoint(discoveryPath),
		}}, nil
	},
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }
