package fake

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Kind struct {
	Name   string
	Config func() Config
	Vars   func(cfg Config) []string
	Start  func(cfg Config, h *Host) (Instance, error)

	Entries      func(c record.Call) (section string, items []map[string]any, ok bool)
	Sections     []Section
	WebhookEvent string
	Files        func(fakesDir string) (map[string]files.File, error)
	Hosts        func(cfg Config) []string
	SharedHosts  map[string]string
	Versioned    *Versioned
}

type Versioned struct {
	Title    string
	Setting  string
	SameLine func(a, b string) bool
}

type Routing struct {
	RealHosts *bool `json:"real_hosts,omitempty"`
}

func (r Routing) RoutesRealHosts() bool { return r.RealHosts == nil || *r.RealHosts }

type Router interface {
	RoutesRealHosts() bool
}

type Config interface {
	Check(names []string) error
}

type DirConfig interface {
	Config
	SetDir(dir string)
}

type Instance interface {
	Env() map[string]string
	Close() error
}

type AppAware interface {
	SetApp(url string, transport http.RoundTripper)
}

type Section struct {
	Name     string   `json:"name"`
	Title    string   `json:"title"`
	Key      []string `json:"key"`
	Label    []string `json:"label"`
	Required []string `json:"required"`
}

type Host struct {
	Dir      string
	Clock    func() time.Time
	Recorder *record.Recorder
	Activity *record.Activity
	Webhooks *webhook.Queue
	Record   bool

	name    string
	shared  *shared
	hosts   []string
	claimed bool
}

type shared struct {
	servers []*http.Server
	names   [][2]string
	routes  [][2]string
	served  []served
	inbound atomic.Pointer[func()]
}

type served struct {
	fake    string
	handler http.Handler
	stable  bool
	hosts   []string
}

func NewHosts(dir string, clock func() time.Time, rec *record.Recorder, act *record.Activity, hooks *webhook.Queue, recordHTTP bool) func(name string) *Host {
	s := &shared{}
	return func(name string) *Host {
		return &Host{Dir: dir, Clock: clock, Recorder: rec, Activity: act, Webhooks: hooks, Record: recordHTTP, name: name, shared: s}
	}
}

func Fixed(t time.Time) func() time.Time { return func() time.Time { return t } }

func (h *Host) StateFile() string { return filepath.Join(h.Dir, h.name+".json") }

func (h *Host) Serve(handler http.Handler) (string, error) {
	handler = h.stepped(handler)
	url, err := h.serve(handler)
	if err == nil {
		h.Name(strings.TrimPrefix(url, "http://"), StableHost(h.name))
		s := served{fake: h.name, handler: handler}
		if !h.claimed {
			s.hosts, h.claimed = h.hosts, true
		}
		h.shared.served = append(h.shared.served, s)
	}
	return url, err
}

func (h *Host) ServeStable(handler http.Handler) (string, error) {
	url, err := h.Serve(handler)
	if err != nil {
		return "", err
	}
	name := StableHost(h.name)
	h.shared.routes = append(h.shared.routes, [2]string{name + ":80", strings.TrimPrefix(url, "http://")})
	h.shared.served[len(h.shared.served)-1].stable = true
	return "http://" + name, nil
}

func StableHost(name string) string { return "doppel-fake-" + name }

func (h *Host) Routes() [][2]string { return h.shared.routes }

func RequestHost(r *http.Request) string {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

func RequestScheme(r *http.Request) string {
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return "https"
	}
	return "http"
}

func (h *Host) RouteHosts(hosts []string) { h.hosts = hosts }

func (h *Host) TLSNames() []string {
	var out []string
	for _, s := range h.shared.served {
		out = append(out, s.names()...)
	}
	return out
}

func (s served) names() []string {
	out := slices.Clone(s.hosts)
	if s.stable {
		out = append(out, StableHost(s.fake))
	}
	return out
}

func (h *Host) ServeTLS(config func(names []string) *tls.Config) error {
	for _, s := range h.shared.served {
		names := s.names()
		if len(names) == 0 {
			continue
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		addr := l.Addr().String()
		srv := &http.Server{Handler: h.dated(s.handler), TLSConfig: config(names), ErrorLog: log.New(handshakes{h.Recorder, s.fake}, "", 0)}
		h.shared.servers = append(h.shared.servers, srv)
		go srv.ServeTLS(l, "", "")
		h.Name(addr, StableHost(s.fake))
		for _, n := range names {
			h.shared.routes = append(h.shared.routes, [2]string{n + ":443", addr})
		}
	}
	return nil
}

type handshakes struct {
	rec  *record.Recorder
	fake string
}

func (w handshakes) Write(p []byte) (int, error) {
	line := strings.TrimSpace(string(p))
	if w.rec == nil {
		log.Print(line)
		return len(p), nil
	}
	if _, why, ok := strings.Cut(line, "TLS handshake error from "); ok {
		if _, why, ok = strings.Cut(why, ": "); ok {
			if strings.HasSuffix(why, "EOF") {
				return len(p), nil
			}
			w.rec.Warn("TLS to "+StableHost(w.fake), "a TLS handshake failed ("+why+"); a client that doesn't trust doppel's certificate authority or pins certificates can't reach a fake by a real host name over HTTPS (see Outbound calls in docs/config.md)")
			return len(p), nil
		}
	}
	log.Print(line)
	return len(p), nil
}

func (h *Host) ServeUnnamed(handler http.Handler) (string, error) { return h.serve(handler) }

func (h *Host) serve(handler http.Handler) (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	srv := &http.Server{Handler: h.dated(handler)}
	h.shared.servers = append(h.shared.servers, srv)
	go srv.Serve(l)
	return "http://" + l.Addr().String(), nil
}

func (h *Host) dated(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", h.Clock().UTC().Format(http.TimeFormat))
		handler.ServeHTTP(w, r)
	})
}

const InboundPath = "/_doppel/inbound"

func (h *Host) BeforeInbound(do func()) { h.shared.inbound.Store(&do) }

func (h *Host) stepped(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == InboundPath {
			if do := h.shared.inbound.Load(); do != nil {
				(*do)()
				w.Header().Set("Date", h.Clock().UTC().Format(http.TimeFormat))
			}
		}
		handler.ServeHTTP(w, r)
	})
}

func (h *Host) Name(address, name string) {
	h.shared.names = append(h.shared.names, [2]string{address, name})
}

func (h *Host) Names() [][2]string { return h.shared.names }

func (h *Host) StopServers(ctx context.Context) error {
	var errs []error
	for _, srv := range h.shared.servers {
		errs = append(errs, srv.Shutdown(ctx))
		srv.Close()
	}
	return errors.Join(errs...)
}

var secretFields = []string{
	"routing_key",
	"api_key",
	"secret",
	"secret_key",
	"auth_token",
	"access_token",
	"private_key",
	"client_secret",
	"password",
	"authorization",
}

func SecretFields() []string { return slices.Clone(secretFields) }

func IsSecretField(k string) bool { return slices.Contains(secretFields, strings.ToLower(k)) }
