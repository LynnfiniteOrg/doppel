package fakes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/certs"
	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/httpfake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const S3Dir = "s3"

var (
	mu    sync.RWMutex
	kinds = mustValidate(registered)
)

func mustValidate(ks []fake.Kind) []fake.Kind {
	if err := validate(ks); err != nil {
		panic("fakes: " + err.Error())
	}
	return slices.Clone(ks)
}

func all() []fake.Kind {
	mu.RLock()
	defer mu.RUnlock()
	return kinds
}

func Register(k fake.Kind) (remove func(), err error) {
	mu.Lock()
	defer mu.Unlock()
	next := append(slices.Clone(kinds), k)
	if err := validate(next); err != nil {
		return nil, err
	}
	kinds = next
	return func() {
		mu.Lock()
		defer mu.Unlock()
		kinds = slices.DeleteFunc(slices.Clone(kinds), func(x fake.Kind) bool { return x.Name == k.Name })
	}, nil
}

var (
	kindName         = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	sectionName      = regexp.MustCompile(`^[a-z][a-z_]*$`)
	reservedSections = []string{"stale", "stale_inputs", "a", "b", "control", "equal", "summary", "setup", "database", "files", "calls", "emails", "sms", "responses", "blocked", "noise", "warnings", "notes", "expectations", "scenario"}
)

func validate(ks []fake.Kind) error {
	seen := map[string]bool{}
	sections := map[string]fake.Section{}
	owner := map[string]string{}
	for _, k := range ks {
		if !kindName.MatchString(k.Name) || seen[k.Name] {
			return fmt.Errorf("fake name %q must be unique, lowercase letters, digits and underscores", k.Name)
		}
		seen[k.Name] = true
		if k.Config == nil || k.Vars == nil || k.Start == nil {
			return fmt.Errorf("fake %s needs Config, Vars and Start", k.Name)
		}
		if k.Hosts != nil {
			if _, ok := k.Config().(fake.Router); !ok {
				return fmt.Errorf("fake %s has Hosts, so its config must embed fake.Routing", k.Name)
			}
		}
		if len(k.Sections) > 0 && k.Entries == nil {
			return fmt.Errorf("fake %s declares sections but has no Entries", k.Name)
		}
		for _, s := range k.Sections {
			if !sectionName.MatchString(s.Name) || slices.Contains(reservedSections, s.Name) {
				return fmt.Errorf("fake %s: section name %q must be lowercase letters and underscores, and not one of %s", k.Name, s.Name, strings.Join(reservedSections, ", "))
			}
			if s.Title == "" || len(s.Key) == 0 || len(s.Label) == 0 || len(s.Required) == 0 {
				return fmt.Errorf("fake %s: section %s needs a Title, Key, Label and Required", k.Name, s.Name)
			}
			if prev, ok := sections[s.Name]; ok {
				a, _ := json.Marshal(prev)
				b, _ := json.Marshal(s)
				if !bytes.Equal(a, b) {
					return fmt.Errorf("section %s is declared differently by fakes %s (%s) and %s (%s); a shared section must be declared identically", s.Name, owner[s.Name], a, k.Name, b)
				}
				continue
			}
			sections[s.Name], owner[s.Name] = s, k.Name
		}
	}
	return nil
}

func Names() []string {
	var out []string
	for _, k := range all() {
		out = append(out, k.Name)
	}
	return out
}

func VersionedKind(service string) *fake.Versioned {
	for _, k := range all() {
		if k.Name == service {
			return k.Versioned
		}
	}
	return nil
}

func Sections() []fake.Section {
	byName := map[string]fake.Section{}
	for _, k := range all() {
		for _, s := range k.Sections {
			byName[s.Name] = s
		}
	}
	out := make([]fake.Section, 0, len(byName))
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		out = append(out, byName[name])
	}
	return out
}

func Entries(c record.Call) (section string, items []map[string]any, ok bool) {
	for _, k := range all() {
		if k.Entries != nil {
			if section, items, ok := k.Entries(c); ok {
				return section, items, true
			}
		}
	}
	return "", nil, false
}

type WebhookField struct{ Fake, Field string }

func WebhookFields() []WebhookField {
	var out []WebhookField
	for _, k := range all() {
		if k.WebhookEvent != "" {
			out = append(out, WebhookField{k.Name, k.WebhookEvent})
		}
	}
	return out
}

func Files(fakesDir string) (map[string]files.File, error) {
	out := map[string]files.File{}
	for _, k := range all() {
		if k.Files == nil {
			continue
		}
		f, err := k.Files(fakesDir)
		if err != nil {
			return nil, err
		}
		maps.Copy(out, f)
	}
	return out, nil
}

func ConfiguredServices(c Configs) []string {
	if len(c) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	for _, k := range all() {
		cfg := c[k.Name]
		if cfg == nil {
			continue
		}
		if k.Name == httpfake.Kind.Name {
			if hc, ok := cfg.(*httpfake.Config); ok && hc != nil {
				for name := range *hc {
					add("http." + name)
				}
			}
			continue
		}
		add(k.Name)
	}
	slices.Sort(out)
	return out
}

func VarFor(kindName string, cfg fake.Config, suffix string) string {
	for _, k := range all() {
		if k.Name != kindName {
			continue
		}
		if cfg == nil {
			cfg = k.Config()
		}
		var match string
		for _, v := range k.Vars(cfg) {
			if strings.HasSuffix(v, suffix) {
				if match != "" {
					panic(fmt.Sprintf("fakes.VarFor(%q, %q): ambiguous suffix (%s, %s)", kindName, suffix, match, v))
				}
				match = v
			}
		}
		if match == "" {
			panic(fmt.Sprintf("fakes.VarFor(%q, %q): no matching var", kindName, suffix))
		}
		return match
	}
	panic(fmt.Sprintf("fakes.VarFor(%q, %q): unknown fake kind", kindName, suffix))
}

func Generated(c Configs, k string) bool {
	for _, kind := range all() {
		if slices.Contains(kind.Vars(c[kind.Name]), k) {
			return true
		}
	}
	return false
}

type Configs map[string]fake.Config

func (c *Configs) UnmarshalJSON(b []byte) error {
	if string(bytes.TrimSpace(b)) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return fmt.Errorf("json: cannot unmarshal %s into Go struct field Config.fakes of type config.Fakes", jsonKind(tok))
	}
	if *c == nil {
		*c = Configs{}
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
		var kind *fake.Kind
		for _, k := range all() {
			if strings.EqualFold(k.Name, key) {
				kind = &k
				break
			}
		}
		if kind == nil {
			return fmt.Errorf("json: unknown field %q", key)
		}
		if string(bytes.TrimSpace(raw)) == "null" {
			delete(*c, kind.Name)
			continue
		}
		cfg := kind.Config()
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(cfg); err != nil {
			var te *json.UnmarshalTypeError
			if errors.As(err, &te) {
				field := "fakes." + kind.Name
				if te.Field != "" {
					field += "." + te.Field
				}
				return fmt.Errorf("json: cannot unmarshal %s into Go struct field Config.%s of type %s", te.Value, field, te.Type)
			}
			return err
		}
		(*c)[kind.Name] = cfg
	}
	_, err = dec.Token()
	return err
}

func jsonKind(tok json.Token) string {
	switch tok.(type) {
	case json.Delim:
		if tok == json.Delim('[') {
			return "array"
		}
	case string:
		return "string"
	case float64, json.Number:
		return "number"
	case bool:
		return "bool"
	}
	return "value"
}

func (c Configs) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for _, k := range all() {
		cfg, ok := c[k.Name]
		if !ok || cfg == nil {
			continue
		}
		if z, ok := cfg.(interface{ IsZero() bool }); ok && z.IsZero() {
			continue
		}
		b, err := json.Marshal(cfg)
		if err != nil {
			return nil, err
		}
		if buf.Len() > 1 {
			buf.WriteByte(',')
		}
		name, _ := json.Marshal(k.Name)
		buf.Write(name)
		buf.WriteByte(':')
		buf.Write(b)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func (c Configs) Check() error {
	names := Names()
	for _, k := range all() {
		if cfg := c[k.Name]; cfg != nil {
			if err := cfg.Check(names); err != nil {
				return err
			}
		}
	}
	type claim struct{ fake, host, key string }
	var claims []claim
	for _, k := range all() {
		for _, host := range realHosts(k, c[k.Name]) {
			if err := certs.Valid(host); err != nil {
				return fmt.Errorf("fake %s: %w", k.Name, err)
			}
			key := k.SharedHosts[host]
			if key != "" && strings.Contains(host, "*") {
				return fmt.Errorf("fake %s: shared host %s must be a literal name", k.Name, host)
			}
			for _, o := range claims {
				if o.fake != k.Name && (o.host == host || certs.Match(o.host, host) || certs.Match(host, o.host)) && !sharedHost(o.host, o.key, host, key) {
					return fmt.Errorf("fakes.%s and fakes.%s both stand for %s; set \"real_hosts\": false on one of them", o.fake, k.Name, host)
				}
			}
			claims = append(claims, claim{k.Name, host, key})
		}
	}
	return nil
}

func sharedHost(host, key, otherHost, otherKey string) bool {
	return host == otherHost && key != "" && key == otherKey
}

func routedHosts(k fake.Kind, cfg fake.Config, routed map[string]bool) []string {
	var out []string
	for _, h := range realHosts(k, cfg) {
		if k.SharedHosts[h] != "" {
			if routed[h] {
				continue
			}
			routed[h] = true
		}
		out = append(out, h)
	}
	return out
}

func realHosts(k fake.Kind, cfg fake.Config) []string {
	if cfg == nil || k.Hosts == nil {
		return nil
	}
	if r, ok := cfg.(fake.Router); ok && !r.RoutesRealHosts() {
		return nil
	}
	return k.Hosts(cfg)
}

func RealHosts(c Configs) map[string][]string {
	out := map[string][]string{}
	for _, k := range all() {
		if hosts := realHosts(k, c[k.Name]); len(hosts) > 0 {
			out[k.Name] = hosts
		}
	}
	return out
}

type Set struct {
	dir     string
	host    *fake.Host
	running []fake.Instance
	hooks   *webhook.Queue
	env     map[string]string
	clock   func() time.Time
	steps   bool
}

func Start(c Configs, dir string, clock func() time.Time, rec *record.Recorder, act *record.Activity, gate *record.Gate, recordHTTP bool) (*Set, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Set{dir: dir, env: map[string]string{}, hooks: webhook.New(act, gate), clock: clock}
	hosts := fake.NewHosts(dir, clock, rec, act, s.hooks, recordHTTP)
	s.host = hosts("")
	routed := map[string]bool{}
	for _, k := range all() {
		cfg := c[k.Name]
		if cfg == nil {
			continue
		}
		h := hosts(k.Name)
		h.RouteHosts(routedHosts(k, cfg, routed))
		f, err := k.Start(cfg, h)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.running = append(s.running, f)
		maps.Copy(s.env, f.Env())
	}
	return s, nil
}

func (s *Set) Env() map[string]string { return s.env }

func (s *Set) Addresses() [][2]string { return s.host.Names() }

func (s *Set) Routes() [][2]string { return s.host.Routes() }

func (s *Set) ServeTLS(load func() (*certs.Authority, error), now time.Time) ([]byte, error) {
	names := s.host.TLSNames()
	if len(names) == 0 {
		return nil, nil
	}
	ca, err := load()
	if err != nil {
		return nil, fmt.Errorf("doppel's certificate authority: %w", err)
	}
	var root *certs.Root
	if s.steps {
		root, err = ca.SteppingRoot(names, s.clock, now)
	} else {
		root, err = ca.Root(names, s.clock(), now)
	}
	if err != nil {
		return nil, err
	}
	if err := s.host.ServeTLS(root.Config); err != nil {
		return nil, err
	}
	return root.PEM(), nil
}

func (s *Set) SteppingClock() { s.steps = true }

func (s *Set) BeforeInbound(do func()) { s.host.BeforeInbound(do) }

func (s *Set) SetApp(url string, transport http.RoundTripper) {
	for _, f := range s.running {
		if a, ok := f.(fake.AppAware); ok {
			a.SetApp(url, transport)
		}
	}
}

func (s *Set) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	errs := []error{s.host.StopServers(ctx)}
	s.hooks.Close()
	if err := noLinks(s.dir); err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, f := range s.running {
		errs = append(errs, f.Close())
	}
	return errors.Join(errs...)
}

func noLinks(dir string) error {
	links, unlisted := []string{"."}, []string(nil)
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !clone.IsLink(info.Mode()) {
		found := clone.Look(dir)
		links, unlisted = found.Links, found.Unlisted
	}
	name := func(rel string) string { return path.Join(filepath.Base(dir), filepath.ToSlash(rel)) }
	for _, rel := range links {
		target, err := os.Readlink(filepath.Join(dir, rel))
		if err != nil {
			return err
		}
		return &clone.LinkError{Link: name(rel), Target: target, Final: filepath.Clean(target)}
	}
	if len(unlisted) > 0 {
		return fmt.Errorf("doppel can't list its own folder %s, so it didn't save the fakes", name(unlisted[0]))
	}
	return nil
}
