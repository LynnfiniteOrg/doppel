package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/appidle"
	"github.com/LynnfiniteOrg/doppel/internal/inbox"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

const (
	WaitPath  = "/_doppel/wait"
	InboxPath = "/_doppel/inbox"
)

type AppIdle interface {
	Wait(limit time.Duration) appidle.Result
	WaitDeadline(deadline time.Time) appidle.Result
}

type Proxy struct {
	prefix    string
	target    string
	rec       *record.Recorder
	act       *record.Activity
	gate      *record.Gate
	client    *http.Client
	host      string
	requests  *record.Requests
	idle      AppIdle
	idleLimit time.Duration
	idleAuto  bool
	inbox     *inbox.Inbox
	predicate state.PredicateChecker
	inflight  atomic.Int32
	reqAct    *record.Activity
	marks     atomic.Int64
	clock     func(number string) time.Time
}

func New(prefix, target string, transport http.RoundTripper, rec *record.Recorder, act *record.Activity, gate *record.Gate) *Proxy {
	return &Proxy{
		prefix: strings.TrimSuffix(prefix, "/"), target: target, rec: rec, act: act, gate: gate, reqAct: record.NewActivity(), idleLimit: 2 * time.Second,
		client: &http.Client{
			Transport:     transport,
			Timeout:       5 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (p *Proxy) SetClock(reach func(number string) time.Time) { p.clock = reach }

func (p *Proxy) SetHost(host string) { p.host = strings.ToLower(host) }

func (p *Proxy) NumberRequests(requests *record.Requests) { p.requests = requests }

func (p *Proxy) SetIdle(idle AppIdle, limit time.Duration, auto bool) {
	p.idle, p.idleLimit, p.idleAuto = idle, limit, auto
}

func (p *Proxy) SetInbox(in *inbox.Inbox) { p.inbox = in }

func (p *Proxy) SetPredicate(pred state.PredicateChecker) { p.predicate = pred }

func (p *Proxy) Settle(where string) {
	p.settle(where, p.idleAuto, p.idleLimit)
}

func (p *Proxy) settle(where string, app bool, limit time.Duration) appidle.Result {
	p.act.WaitIdle(30 * time.Second)
	if !app || p.idle == nil {
		return appidle.Result{Idle: true}
	}
	deadline := time.Now().Add(limit)
	for {
		r := p.idle.Wait(time.Until(deadline))
		if !r.Idle {
			p.rec.Warn(fmt.Sprintf("%s (still pending: %s)", where, strings.Join(r.Pending, "; ")),
				fmt.Sprintf("the app was not idle within %s (app.idle.timeout), so doppel went on without it; what it did after that may happen at another point in each fork (see Ordering in docs/config.md)", limit))
			return r
		}
		if p.act.Idle() {
			return r
		}
		p.act.WaitIdle(30 * time.Second)
	}
}

func (p *Proxy) warnNotIdle(where string, pending []string, nominal time.Duration, source string) {
	p.rec.Warn(fmt.Sprintf("%s (still pending: %s)", where, strings.Join(pending, "; ")),
		fmt.Sprintf("the app was not idle within %s (%s), so doppel went on without it; what it did after that may happen at another point in each fork (see Ordering in docs/config.md)", nominal, source))
}

func (p *Proxy) settleDeadline(where string, app bool, deadline time.Time, nominal time.Duration, source string) appidle.Result {
	for {
		if !p.act.Idle() {
			rem := time.Until(deadline)
			if rem <= 0 || !p.act.WaitIdle(rem) {
				r := appidle.Result{Pending: []string{"timed out waiting for in-flight requests"}}
				p.warnNotIdle(where, r.Pending, nominal, source)
				return r
			}
		}
		if app && p.idle != nil {
			if time.Until(deadline) <= 0 {
				r := appidle.Result{Pending: []string{"timed out waiting for app to become idle"}}
				p.warnNotIdle(where, r.Pending, nominal, source)
				return r
			}
			r := p.idle.WaitDeadline(deadline)
			if !r.Idle {
				p.warnNotIdle(where, r.Pending, nominal, source)
				return r
			}
		}
		if !p.reqAct.Idle() {
			rem := time.Until(deadline)
			if rem <= 0 || !p.reqAct.WaitIdle(rem) {
				r := appidle.Result{Pending: []string{"timed out waiting for in-flight app requests"}}
				p.warnNotIdle(where, r.Pending, nominal, source)
				return r
			}
			continue
		}
		if !p.act.Idle() {
			continue
		}
		return appidle.Result{Idle: true}
	}
}

func (p *Proxy) SettleDirect(where string) {
	if p.inflight.Load() == 0 {
		p.settle(where, p.idleAuto, p.idleLimit)
		return
	}
	p.act.WaitIdle(30 * time.Second)
}

func writeProxyJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Doppel-Service", "proxy")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}

func (p *Proxy) serveInbox(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeProxyJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	filter, err := inbox.ParseFilter(r.URL.Query())
	if err != nil {
		writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	p.SettleDirect("before GET " + InboxPath)
	if p.inbox == nil {
		writeProxyJSON(w, http.StatusOK, map[string]any{"items": []inbox.Entry{}, "total": 0})
		return
	}
	items, total := p.inbox.List(filter)
	writeProxyJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}

func (p *Proxy) serveWait(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	limit := p.idleLimit
	limitSource := "app.idle.timeout"
	q := r.URL.Query()
	if v := q.Get("timeout"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 || d > 10*time.Minute {
			writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": "timeout must be a duration such as 30s, at most 10m"})
			return
		}
		limit = d
		limitSource = "/_doppel/wait timeout"
	}
	if !q.Has("for") {
		for k := range q {
			if k != "timeout" {
				writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("unknown query parameter %q", k)})
				return
			}
		}
		res := p.settleDeadline("at "+WaitPath, true, time.Now().Add(limit), limit, limitSource)
		if !res.Idle {
			pending := res.Pending
			if pending == nil {
				pending = []string{}
			}
			writeProxyJSON(w, http.StatusGatewayTimeout, map[string]any{"idle": false, "pending": pending})
			return
		}
		writeProxyJSON(w, http.StatusOK, map[string]any{"idle": true})
		return
	}
	forParam := q.Get("for")
	switch {
	case forParam == "inbox" || inbox.ValidKind(forParam):
		p.serveWaitInbox(w, r, q, forParam, limit, limitSource)
	case forParam == "sql" || state.StartsWithPredicateSQL(forParam):
		p.serveWaitSQL(w, r, q, forParam, limit, limitSource)
	default:
		writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": "for must be inbox, email, sms, webhook, slack, sql, or a SELECT/WITH SQL query"})
	}
}

func (p *Proxy) serveWaitInbox(w http.ResponseWriter, r *http.Request, q url.Values, forParam string, limit time.Duration, limitSource string) {
	filter, err := inbox.ParseFilter(q, "for", "timeout", "count")
	if err != nil {
		writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if forParam != "inbox" {
		if filter.Kind != "" && filter.Kind != forParam {
			writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("kind %q does not match for=%q", filter.Kind, forParam)})
			return
		}
		filter.Kind = forParam
	}
	count := 1
	if v := q.Get("count"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": "count must be a positive integer"})
			return
		}
		count = n
	}
	if p.inbox == nil {
		writeProxyJSON(w, http.StatusNotImplemented, map[string]string{"error": "inbox is unavailable"})
		return
	}
	deadline := time.Now().Add(limit)
	waitCtx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	items, total, matched := p.inbox.Wait(waitCtx, filter, count)
	if !matched {
		writeProxyJSON(w, http.StatusGatewayTimeout, map[string]any{
			"matched": false,
			"idle":    false,
			"items":   items,
			"total":   total,
			"error":   "timed out waiting for inbox match",
		})
		return
	}
	res := p.settleAfterMatch("at "+WaitPath, deadline, limit, limitSource)
	items, total = p.inbox.List(filter)
	resp := map[string]any{
		"matched": true,
		"idle":    res.Idle,
		"items":   items,
		"total":   total,
	}
	if !res.Idle && len(res.Pending) > 0 {
		resp["pending"] = res.Pending
	}
	writeProxyJSON(w, http.StatusOK, resp)
}

func (p *Proxy) serveWaitSQL(w http.ResponseWriter, r *http.Request, q url.Values, forParam string, limit time.Duration, limitSource string) {
	forSql := forParam == "sql"
	for k := range q {
		if k != "for" && k != "timeout" && k != "db" && (!forSql || k != "query") {
			writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("unknown query parameter %q", k)})
			return
		}
	}
	sqlQuery := forParam
	if forSql {
		sqlQuery = q.Get("query")
		if strings.TrimSpace(sqlQuery) == "" {
			writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": "query parameter is required when for=sql"})
			return
		}
	}
	if err := state.ValidatePredicateSQL(sqlQuery); err != nil {
		writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if p.predicate == nil {
		writeProxyJSON(w, http.StatusNotImplemented, map[string]string{"error": "state predicates are unavailable"})
		return
	}
	dbName := q.Get("db")
	deadline := time.Now().Add(limit)
	waitCtx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	for {
		matched, err := p.predicate.CheckPredicate(waitCtx, sqlQuery, dbName)
		if err != nil {
			switch {
			case errors.Is(err, state.ErrInvalidPredicate):
				writeProxyJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
				writeProxyJSON(w, http.StatusGatewayTimeout, map[string]any{
					"matched": false,
					"idle":    false,
					"error":   "timed out waiting for state predicate",
				})
			default:
				writeProxyJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			}
			return
		}
		if matched {
			res := p.settleAfterMatch("at "+WaitPath, deadline, limit, limitSource)
			resp := map[string]any{
				"matched": true,
				"idle":    res.Idle,
			}
			if !res.Idle && len(res.Pending) > 0 {
				resp["pending"] = res.Pending
			}
			writeProxyJSON(w, http.StatusOK, resp)
			return
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			writeProxyJSON(w, http.StatusGatewayTimeout, map[string]any{
				"matched": false,
				"idle":    false,
				"error":   "timed out waiting for state predicate",
			})
			return
		}
		timer := time.NewTimer(min(25*time.Millisecond, rem))
		select {
		case <-waitCtx.Done():
			timer.Stop()
			writeProxyJSON(w, http.StatusGatewayTimeout, map[string]any{
				"matched": false,
				"idle":    false,
				"error":   "timed out waiting for state predicate",
			})
			return
		case <-timer.C:
		}
	}
}

func (p *Proxy) settleAfterMatch(where string, deadline time.Time, nominal time.Duration, source string) appidle.Result {
	needApp := p.idleAuto && p.idle != nil
	rem := time.Until(deadline)
	if rem <= 0 {
		if !p.act.Idle() {
			r := appidle.Result{Pending: []string{"timed out waiting for in-flight requests"}}
			p.warnNotIdle(where, r.Pending, nominal, source)
			return r
		}
		if !p.reqAct.Idle() {
			r := appidle.Result{Pending: []string{"timed out waiting for in-flight app requests"}}
			p.warnNotIdle(where, r.Pending, nominal, source)
			return r
		}
		if needApp {
			r := appidle.Result{Pending: []string{"timed out waiting for app to become idle"}}
			p.warnNotIdle(where, r.Pending, nominal, source)
			return r
		}
		return appidle.Result{Idle: true}
	}
	effective := deadline
	if needApp && rem > p.idleLimit {
		effective = time.Now().Add(p.idleLimit)
		nominal = p.idleLimit
		source = "app.idle.timeout"
	}
	return p.settleDeadline(where, needApp, effective, nominal, source)
}

func (p *Proxy) toApp(v, self string) string {
	stable := "http://" + p.host
	for _, from := range []string{self + p.prefix, self} {
		if v == from {
			return stable
		}
		if rest, ok := strings.CutPrefix(v, from); ok && (strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, "?")) {
			return stable + rest
		}
	}
	return v
}

var headerURL = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*:)?//[^\s<>"',;]+`)

func (p *Proxy) fromApp(v, self string) string {
	return headerURL.ReplaceAllStringFunc(v, func(token string) string {
		u, err := url.Parse(token)
		if err != nil || u.User != nil || (u.Scheme != "" && !strings.EqualFold(u.Scheme, "http")) ||
			!strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), p.host) || (u.Port() != "" && u.Port() != "80") {
			return token
		}
		proxyURL, _ := url.Parse(self)
		u.Host = proxyURL.Host
		if u.Scheme != "" {
			u.Scheme = "http"
		}
		escaped := p.prefix + u.EscapedPath()
		u.Path, _ = url.PathUnescape(escaped)
		u.RawPath = escaped
		return u.String()
	})
}

func (p *Proxy) withoutDomain(cookie string) string {
	parts := strings.Split(cookie, ";")
	out := parts[:1]
	for _, a := range parts[1:] {
		name, value, _ := strings.Cut(strings.TrimSpace(a), "=")
		if strings.EqualFold(name, "domain") && strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(value), "."), p.host) {
			continue
		}
		out = append(out, a)
	}
	return strings.Join(out, ";")
}

var hopHeaders = map[string]bool{"Connection": true, "Keep-Alive": true, "Proxy-Connection": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, fromScenario := strings.CutPrefix(r.URL.Path, p.prefix)
	if !fromScenario || (path != "" && !strings.HasPrefix(path, "/")) {
		path, fromScenario = r.URL.Path, false
	}
	if path == "" {
		path = "/"
	}
	if !fromScenario {
		p.rec.AddStray(record.Call{Service: "app", Kind: record.Response, Method: r.Method, Path: path, Status: http.StatusNotFound})
		w.Header().Set("Doppel-Service", "proxy")
		http.NotFound(w, r)
		return
	}
	if path == WaitPath {
		p.serveWait(w, r)
		return
	}
	if path == InboxPath {
		p.serveInbox(w, r)
		return
	}
	span := &record.Span{Start: int(p.marks.Add(1))}
	p.reqAct.Begin()
	defer p.reqAct.End()
	if p.inflight.Load() == 0 {
		p.settle("before "+r.Method+" "+path, p.idleAuto, p.idleLimit)
	} else {
		p.act.WaitIdle(30 * time.Second)
	}
	p.inflight.Add(1)
	defer p.inflight.Add(-1)
	p.gate.Enter()
	defer p.gate.Leave()
	reqBody, _ := io.ReadAll(r.Body)
	escapedPath := strings.TrimPrefix(r.URL.EscapedPath(), p.prefix)
	if escapedPath == "" {
		escapedPath = "/"
	}
	uri := escapedPath
	if r.URL.RawQuery != "" {
		uri += "?" + r.URL.RawQuery
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, p.target+uri, bytes.NewReader(reqBody))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	for k, vs := range r.Header {
		if !hopHeaders[k] {
			out.Header[k] = vs
		}
	}
	if vs := out.Header.Values("Accept-Encoding"); len(vs) > 0 {
		if h, changed := record.AcceptDecodable(vs); changed {
			out.Header.Set("Accept-Encoding", h)
		}
	}
	if p.requests != nil {
		out.Header.Set(record.RequestHeader, p.requests.Number(r, reqBody))
	}
	out.Host = r.Host
	self := "http://" + r.Host
	if p.host != "" {
		out.Host = p.host
		for _, k := range []string{"Origin", "Referer"} {
			if v := out.Header.Get(k); v != "" {
				out.Header.Set(k, p.toApp(v, self))
			}
		}
	}
	call := record.Call{Traffic: &record.Traffic{ProxyURL: "http://" + r.Host + p.prefix, Path: escapedPath, Query: r.URL.RawQuery, Headers: r.Header.Clone(), Body: reqBody}, Service: "app", Kind: record.Response, Method: r.Method, Path: path, Span: span}
	call.Request = p.recorded(r.Header, reqBody, "request "+r.Method+" "+path)
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	finish := func() {
		if p.clock != nil {
			span.To = p.clock("")
		}
		span.Finish = int(p.marks.Add(1))
	}
	if p.clock != nil {
		span.From = p.clock(out.Header.Get(record.RequestHeader))
	}
	resp, err := p.client.Do(out)
	if err != nil {
		finish()
		call.Status = http.StatusBadGateway
		call.Response = "proxy: app did not answer"
		p.rec.Add(call)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	finish()
	for k, vs := range resp.Header {
		if !hopHeaders[k] && k != "Content-Length" {
			w.Header()[k] = vs
		}
	}
	if p.host != "" {
		for _, k := range []string{"Location", "Content-Location", "Link", "Refresh"} {
			if vs := w.Header().Values(k); len(vs) > 0 {
				out := make([]string, len(vs))
				for i, v := range vs {
					out[i] = p.fromApp(v, self)
				}
				w.Header()[k] = out
			}
		}
		if w.Header().Get("Access-Control-Allow-Origin") == "http://"+p.host {
			w.Header().Set("Access-Control-Allow-Origin", self)
		}
		if vs := w.Header().Values("Set-Cookie"); len(vs) > 0 {
			out := make([]string, len(vs))
			for i, v := range vs {
				out[i] = p.withoutDomain(v)
			}
			w.Header()["Set-Cookie"] = out
		}
	}
	if loc := w.Header().Get("Location"); loc != "" {
		switch {
		case strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//"):
			w.Header().Set("Location", p.prefix+loc)
		case strings.HasPrefix(loc, self+"/") && !strings.HasPrefix(loc, self+p.prefix):
			w.Header().Set("Location", self+p.prefix+strings.TrimPrefix(loc, self))
		}
	}
	w.Header().Set("Doppel-Service", "proxy")
	w.WriteHeader(resp.StatusCode)
	w.Write(body)
	call.Traffic.ResponseBody = body
	call.Traffic.ResponseHeaders = resp.Header.Clone()
	call.Status = resp.StatusCode
	call.Response = p.recorded(resp.Header, body, "response to "+r.Method+" "+path)
	if loc := resp.Header.Get("Location"); loc != "" {
		call.Headers = map[string]any{"location": loc}
	}
	for _, name := range []string{"Content-Encoding", "Cache-Control"} {
		values := resp.Header.Values(name)
		if len(values) == 0 {
			continue
		}
		if call.Headers == nil {
			call.Headers = map[string]any{}
		}
		call.Headers[strings.ToLower(name)] = strings.Join(values, ", ")
	}
	p.rec.Add(call)
}

func (p *Proxy) recorded(h http.Header, body []byte, where string) any {
	v, problem := record.DecodedBody(h, body)
	if problem != "" {
		p.rec.Warn(where, problem+", so it is recorded as sent")
	}
	return v
}
