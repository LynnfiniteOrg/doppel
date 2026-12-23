package outbound

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/certs"
	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const Service = "blocked"

const NoProxy = "localhost,127.0.0.1,::1"

const AppHostVar = envvars.OutboundAppHost

const RoutesVar = envvars.OutboundRoutes

var TrustVars = []string{"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "AWS_CA_BUNDLE", "DENO_CERT"}

type Proxy struct {
	rec    *record.Recorder
	srv    *http.Server
	url    string
	mu     sync.Mutex
	hosts  map[string]int
	routes [][2]string
	conns  map[net.Conn]bool
	direct *http.Transport
	secure *http.Transport
	trust  string

	appHost string
	appURL  string
	appSrv  *http.Server
	appDial func(ctx context.Context) (net.Conn, error)
	toApp   *http.Transport
}

func Start(rec *record.Recorder) (*Proxy, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{
		rec: rec, url: "http://" + l.Addr().String(), hosts: map[string]int{}, conns: map[net.Conn]bool{},
		direct: &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext},
		secure: &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}
	p.srv = &http.Server{Handler: p}
	go p.srv.Serve(l)
	return p, nil
}

func (p *Proxy) AppHost(host string) error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.appHost, p.appURL = strings.ToLower(host), "http://"+l.Addr().String()
	p.appSrv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.serve(w, r, true) })}
	p.toApp = &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		p.mu.Lock()
		dial := p.appDial
		p.mu.Unlock()
		if dial == nil {
			return nil, errors.New("doppel: the app hasn't started")
		}
		return dial(ctx)
	}}
	srv := p.appSrv
	p.mu.Unlock()
	go srv.Serve(l)
	return nil
}

func (p *Proxy) ReachApp(dial func(ctx context.Context) (net.Conn, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.appDial = dial
}

func (p *Proxy) AppEnv() map[string]string {
	env := p.Env()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.appURL != "" {
		for _, k := range []string{envvars.OutboundProxy, envvars.HTTPProxy, envvars.HTTPSProxy, envvars.HTTPProxyLower, envvars.HTTPSProxyLower} {
			env[k] = p.appURL
		}
	}
	return env
}

func (p *Proxy) Env() map[string]string {
	env := map[string]string{
		envvars.OutboundProxy:   p.url,
		envvars.HTTPProxy:       p.url,
		envvars.HTTPSProxy:      p.url,
		envvars.HTTPProxyLower:  p.url,
		envvars.HTTPSProxyLower: p.url,
		envvars.NoProxy:         NoProxy,
		envvars.NoProxyLower:    NoProxy,
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.routes) > 0 {
		entries := make([]string, len(p.routes))
		for i, r := range p.routes {
			entries[i] = r[0] + "=" + r[1]
		}
		env[RoutesVar] = strings.Join(entries, ",")
	}
	if p.appHost != "" {
		env[AppHostVar] = p.appHost
	}
	if p.trust != "" {
		for _, k := range TrustVars {
			env[k] = p.trust
		}
	}
	return env
}

func (p *Proxy) Trust(file string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.trust = file
}

func (p *Proxy) Route(host, addr string) {
	key := routeKey(host)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.routes = slices.DeleteFunc(p.routes, func(r [2]string) bool { return r[0] == key })
	p.routes = append(p.routes, [2]string{key, addr})
}

func (p *Proxy) route(target string) (string, bool) {
	key := routeKey(target)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.routes {
		if r[0] == key {
			return r[1], true
		}
	}
	host, port, err := net.SplitHostPort(key)
	if err != nil {
		return "", false
	}
	for _, r := range p.routes {
		if pattern, rport, err := net.SplitHostPort(r[0]); err == nil && rport == port && strings.Contains(pattern, "*") && certs.Match(pattern, host) {
			return r[1], true
		}
	}
	return "", false
}

func routeKey(target string) string {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return strings.ToLower(target)
	}
	return net.JoinHostPort(strings.TrimSuffix(strings.ToLower(host), "."), port)
}

func (p *Proxy) Hosts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.hosts))
	for h := range p.hosts {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

func (p *Proxy) Calls() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.hosts)
}

func (p *Proxy) Close() error {
	err := p.srv.Close()
	p.mu.Lock()
	if p.appSrv != nil {
		p.appSrv.Close()
		p.toApp.CloseIdleConnections()
	}
	for c := range p.conns {
		c.Close()
	}
	p.mu.Unlock()
	p.direct.CloseIdleConnections()
	p.secure.CloseIdleConnections()
	return err
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) { p.serve(w, r, false) }

func (p *Proxy) serve(w http.ResponseWriter, r *http.Request, fromApp bool) {
	w.Header().Set("Doppel-Service", "outbound")
	var target string
	switch {
	case r.Method == http.MethodConnect:
		target = r.Host
	case r.URL.IsAbs():
		target = r.URL.Host
		if r.URL.Port() == "" {
			port := "80"
			if r.URL.Scheme == "https" {
				port = "443"
			}
			target = net.JoinHostPort(r.URL.Hostname(), port)
		}
	default:

		p.rec.AddStray(record.Call{Service: Service, Kind: record.Request, Method: r.Method, Path: r.URL.Path, Status: http.StatusBadRequest})
		http.Error(w, "doppel: this is a proxy for outbound calls", http.StatusBadRequest)
		return
	}
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		http.Error(w, "doppel: bad proxy target "+target, http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	appHost := p.appHost
	p.mu.Unlock()
	isApp := appHost != "" && strings.TrimSuffix(strings.ToLower(host), ".") == appHost
	if isApp && fromApp && strings.HasSuffix(routeKey(target), ":80") {
		if r.Method == http.MethodConnect {
			p.tunnel(w, func() (net.Conn, error) { return p.toApp.DialContext(r.Context(), "tcp", target) })
		} else {
			p.forward(w, r, "", p.toApp)
		}
		return
	}
	addr, routed := p.route(target)
	if routed || Loopback(host) {
		if r.Method == http.MethodConnect {
			if !routed {
				addr = target
			}
			p.tunnel(w, func() (net.Conn, error) { return net.DialTimeout("tcp", addr, 10*time.Second) })
		} else if routed && r.URL.Scheme == "https" {
			p.forward(w, r, addr, p.secure)
		} else {
			p.forward(w, r, addr, p.direct)
		}
		return
	}
	body, _ := io.ReadAll(r.Body)
	call := record.Call{Service: Service, Kind: record.Request, Method: r.Method, Host: strings.ToLower(target), Status: http.StatusForbidden}
	if r.Method != http.MethodConnect {
		call.Path = r.URL.Path
		if r.URL.RawQuery != "" {
			call.Query = record.Form(r.URL.Query())
		}
		v, problem := record.DecodedBody(r.Header, body)
		if problem != "" {
			p.rec.Warn("blocked request "+r.Method+" "+call.Host+r.URL.Path, problem+", so it is recorded as sent")
		}
		call.Request = v
	}

	p.mu.Lock()
	p.hosts[call.Host]++
	p.mu.Unlock()
	p.rec.Add(call)
	if isApp {
		http.Error(w, "doppel: blocked a call to "+target+": "+appHost+" is the app's stable address, which only the app's own processes reach; seed and scenario commands reach the app through DOPPEL_APP_URL", http.StatusForbidden)
		return
	}
	http.Error(w, "doppel: blocked a call to "+target+", a host doppel doesn't fake", http.StatusForbidden)
}

func (p *Proxy) tunnel(w http.ResponseWriter, dial func() (net.Conn, error)) {
	up, err := dial()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "doppel: can't tunnel", http.StatusInternalServerError)
		return
	}
	down, buf, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	p.mu.Lock()
	p.conns[up], p.conns[down] = true, true
	p.mu.Unlock()
	down.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
	done := make(chan struct{}, 2)
	go func() {
		if n := buf.Reader.Buffered(); n > 0 {
			b, _ := buf.Reader.Peek(n)
			up.Write(b)
		}
		io.Copy(up, down)
		done <- struct{}{}
	}()
	go func() {
		io.Copy(down, up)
		done <- struct{}{}
	}()
	go func() {
		<-done
		up.Close()
		down.Close()
		p.mu.Lock()
		delete(p.conns, up)
		delete(p.conns, down)
		p.mu.Unlock()
	}()
}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, addr string, transport *http.Transport) {
	body, _ := io.ReadAll(r.Body)
	u := *r.URL
	if addr != "" {
		u.Host = addr
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, u.String(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	for k, vs := range r.Header {
		if !hopHeaders[k] {
			out.Header[k] = vs
		}
	}
	out.Host = r.Host
	resp, err := transport.RoundTrip(out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Del("Doppel-Service")
	for k, vs := range resp.Header {
		if !hopHeaders[k] {
			w.Header()[k] = vs
		}
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

var hopHeaders = map[string]bool{"Connection": true, "Keep-Alive": true, "Proxy-Authorization": true, "Proxy-Connection": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true}

func Loopback(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}
