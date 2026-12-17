package httpfake

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

type Config map[string]Service

type Service struct {
	URL string `json:"url"`
}

var serviceName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func (c *Config) Check(names []string) error {
	reserved := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == Kind.Name })
	for name, fake := range *c {
		if !serviceName.MatchString(name) || slices.Contains(reserved, name) {
			return fmt.Errorf("fakes.http name %q must use lowercase letters, digits and underscores, starting with a letter (%s reserved)", name, strings.Join(reserved, "/"))
		}
		u, err := url.Parse(fake.URL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("fakes.http.%s.url must be an http(s) origin without credentials, path, query or fragment", name)
		}
	}
	return nil
}

func (c *Config) IsZero() bool { return c == nil || len(*c) == 0 }

func Origins(cfg fake.Config) []string {
	c, _ := cfg.(*Config)
	var out []string
	if c != nil {
		for _, s := range *c {
			out = append(out, s.URL)
		}
	}
	return out
}

func varName(name string) string { return "DOPPEL_FAKE_" + strings.ToUpper(name) + "_URL" }

var Kind = fake.Kind{
	Name:   "http",
	Config: func() fake.Config { return &Config{} },
	Vars: func(cfg fake.Config) []string {
		var out []string
		if c, _ := cfg.(*Config); c != nil {
			for name := range *c {
				out = append(out, varName(name))
			}
		}
		return out
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		c := *cfg.(*Config)
		in := &instance{env: map[string]string{}}
		for _, name := range slices.Sorted(maps.Keys(c)) {
			f, err := New(filepath.Join(h.Dir, "http-"+name+".json"), name, c[name].URL, h.Record, h.Recorder, h.Activity)
			if err != nil {
				in.Close()
				return nil, err
			}
			in.fakes = append(in.fakes, f)
			url, err := h.ServeUnnamed(f)
			if err != nil {
				in.Close()
				return nil, err
			}
			in.env[varName(name)] = url + f.Prefix()
			h.Name(strings.TrimPrefix(url, "http://")+f.Prefix(), "doppel-fake-"+name)
		}
		return in, nil
	},
}

type instance struct {
	fakes []*Fake
	env   map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

func (i *instance) Close() error {
	var errs []error
	for _, f := range i.fakes {
		errs = append(errs, f.Close())
	}
	return errors.Join(errs...)
}
