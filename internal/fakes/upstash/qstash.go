package upstash

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const defaultRetries = 3

type qstashData struct {
	Counter   int64                 `json:"counter"`
	Pending   map[string]*qmessage  `json:"pending,omitempty"`
	Dedup     map[string]string     `json:"deduplication,omitempty"`
	Schedules map[string]*qschedule `json:"schedules,omitempty"`
	Queues    map[string]*qqueue    `json:"queues,omitempty"`
	DLQ       []*qmessage           `json:"dlq,omitempty"`
}

func newQStashData() *qstashData {
	q := &qstashData{}
	q.init()
	return q
}

func (q *qstashData) init() {
	if q.Pending == nil {
		q.Pending = map[string]*qmessage{}
	}
	if q.Dedup == nil {
		q.Dedup = map[string]string{}
	}
	if q.Schedules == nil {
		q.Schedules = map[string]*qschedule{}
	}
	if q.Queues == nil {
		q.Queues = map[string]*qqueue{}
	}
}

func (q *qstashData) next() int64 { q.Counter++; return q.Counter }

type qmessage struct {
	MessageID       string              `json:"messageId"`
	URL             string              `json:"url"`
	Method          string              `json:"method"`
	Header          map[string][]string `json:"header,omitempty"`
	Body            *bstr               `json:"body,omitempty"`
	MaxRetries      int                 `json:"maxRetries"`
	NotBefore       int64               `json:"notBefore"`
	CreatedAt       int64               `json:"createdAt"`
	Callback        string              `json:"callback,omitempty"`
	FailureCallback string              `json:"failureCallback,omitempty"`
	QueueName       string              `json:"queueName,omitempty"`
	ScheduleID      string              `json:"scheduleId,omitempty"`
	DLQID           string              `json:"dlqId,omitempty"`
	ResponseStatus  int                 `json:"responseStatus,omitempty"`
	ResponseHeader  map[string][]string `json:"responseHeader,omitempty"`
	ResponseBody    *bstr               `json:"responseBody,omitempty"`
	IsCallback      bool                `json:"-"`
}

func (m *qmessage) body() string {
	if m.Body == nil {
		return ""
	}
	return string(*m.Body)
}

func (m *qmessage) view() map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	if body := m.body(); body != "" && !utf8.ValidString(body) {
		delete(out, "body")
		out["bodyBase64"] = base64.StdEncoding.EncodeToString([]byte(body))
	}
	if rb := m.ResponseBody; rb != nil && !utf8.ValidString(string(*rb)) {
		delete(out, "responseBody")
		out["responseBodyBase64"] = base64.StdEncoding.EncodeToString([]byte(*rb))
	}
	if m.DLQID != "" {
		out["topicName"] = ""
	}
	return out
}

type qschedule struct {
	ScheduleID      string              `json:"scheduleId"`
	Cron            string              `json:"cron"`
	CreatedAt       int64               `json:"createdAt"`
	Destination     string              `json:"destination"`
	Method          string              `json:"method"`
	Header          map[string][]string `json:"header,omitempty"`
	Body            *bstr               `json:"body,omitempty"`
	Retries         int                 `json:"retries"`
	Delay           int64               `json:"delay,omitempty"`
	Callback        string              `json:"callback,omitempty"`
	FailureCallback string              `json:"failureCallback,omitempty"`
	QueueName       string              `json:"queueName,omitempty"`
	IsPaused        bool                `json:"isPaused"`
}

type qqueue struct {
	Name        string `json:"name"`
	Parallelism int    `json:"parallelism"`
	Lag         int    `json:"lag"`
	Paused      bool   `json:"paused"`
	CreatedAt   int64  `json:"createdAt"`
	UpdatedAt   int64  `json:"updatedAt"`
}

func qerror(status int, msg string) reply {
	rep := jsonReply(status, map[string]string{"error": msg})
	return rep
}

func qnotImplemented(r *http.Request) reply {
	return qerror(501, "doppel's fake QStash does not implement "+r.Method+" "+r.URL.Path)
}

func (f *Fake) qstash(r *http.Request, raw []byte, recorded chan struct{}) reply {
	if bearer(r) == "" {
		rep := qerror(401, "Unauthorized")
		rep.stray = true
		return rep
	}
	path := sentPath(r.URL)
	parts := strings.Split(strings.TrimPrefix(path, "/v2/"), "/")
	switch {
	case r.Method == "POST" && parts[0] == "publish" && len(parts) > 1:
		return f.publishRequest(r, raw, strings.TrimPrefix(path, "/v2/publish/"), "", recorded)
	case r.Method == "POST" && parts[0] == "enqueue" && len(parts) > 2:
		queue, _ := url.PathUnescape(parts[1])
		return f.publishRequest(r, raw, strings.TrimPrefix(path, "/v2/enqueue/"+parts[1]+"/"), queue, recorded)
	case r.Method == "POST" && path == "/v2/batch":
		return f.batch(raw, recorded)
	case parts[0] == "schedules":
		return f.schedules(r, raw, parts[1:], path)
	case parts[0] == "messages" && len(parts) == 2:
		return f.message(r, parts[1])
	case parts[0] == "queues":
		return f.queues(r, raw, parts[1:])
	case parts[0] == "dlq":
		return f.dlq(r, parts[1:])
	}
	return qnotImplemented(r)
}

var publishHeaders = []string{"Upstash-Method", "Upstash-Delay", "Upstash-Not-Before", "Upstash-Retries", "Upstash-Retry-Delay",
	"Upstash-Callback", "Upstash-Failure-Callback", "Upstash-Timeout", "Upstash-Deduplication-Id",
	"Upstash-Content-Based-Deduplication", "Upstash-Flow-Control-Key", "Upstash-Flow-Control-Value", "Upstash-Label",
	"Upstash-Redact-Fields", "Upstash-Cron", "Upstash-Schedule-Id", "Upstash-Queue-Name"}

var durationPattern = regexp.MustCompile(`^\d+[smhd]?$`)

type publishOptions struct {
	method, delay, retryDelay, callback, failureCallback, dedupID string
	contentDedup                                                  bool
	notBefore                                                     int64
	retries                                                       int
	forward                                                       map[string][]string
	recorded                                                      map[string]any
}

func readOptions(h http.Header) (publishOptions, string) {
	o := publishOptions{method: "POST", retries: defaultRetries, forward: map[string][]string{}, recorded: map[string]any{}}
	for name, values := range h {
		canon := http.CanonicalHeaderKey(name)
		lower := strings.ToLower(canon)
		switch {
		case strings.HasPrefix(lower, "upstash-forward-"):
			o.forward[http.CanonicalHeaderKey(canon[len("Upstash-Forward-"):])] = values
			o.recorded[canon] = strings.Join(values, ", ")
		case lower == "content-type":
			o.forward["Content-Type"] = values
		case strings.HasPrefix(lower, "upstash-telemetry-"):
		case strings.HasPrefix(lower, "upstash-"):
			if !slices.Contains(publishHeaders, canon) {
				return o, "doppel's fake QStash does not support the header " + canon
			}
			o.recorded[canon] = strings.Join(values, ", ")
		}
	}
	if m := h.Get("Upstash-Method"); m != "" {
		switch strings.ToUpper(m) {
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
			o.method = strings.ToUpper(m)
		default:
			return o, "invalid Upstash-Method: " + m
		}
	}
	if d := h.Get("Upstash-Delay"); d != "" {
		if !durationPattern.MatchString(d) {
			return o, "invalid Upstash-Delay: " + d
		}
		o.delay = d
	}
	if nb := h.Get("Upstash-Not-Before"); nb != "" {
		n, err := strconv.ParseInt(nb, 10, 64)
		if err != nil || n < 0 {
			return o, "invalid Upstash-Not-Before: " + nb
		}
		o.notBefore = n * 1000
	}
	if rs := h.Get("Upstash-Retries"); rs != "" {
		n, err := strconv.Atoi(rs)
		if err != nil || n < 0 {
			return o, "invalid Upstash-Retries: " + rs
		}
		o.retries = n
	}
	o.retryDelay = h.Get("Upstash-Retry-Delay")
	for _, cb := range []struct {
		name string
		dst  *string
	}{{"Upstash-Callback", &o.callback}, {"Upstash-Failure-Callback", &o.failureCallback}} {
		if v := h.Get(cb.name); v != "" {
			if !isHTTPURL(v) {
				return o, "invalid " + cb.name + ": " + v + " is not a URL"
			}
			*cb.dst = v
		}
	}
	o.dedupID = h.Get("Upstash-Deduplication-Id")
	o.contentDedup = strings.EqualFold(h.Get("Upstash-Content-Based-Deduplication"), "true")
	return o, ""
}

func isHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func sentPath(u *url.URL) string {
	if u.RawPath != "" {
		return u.RawPath
	}
	return u.EscapedPath()
}

func destination(given, rawQuery string) (string, string) {
	dest := given
	if !isHTTPURL(given) {
		var err error
		if dest, err = url.PathUnescape(given); err != nil {
			return "", "invalid destination " + given
		}
	}
	if rawQuery != "" {
		var keep []string
		for _, p := range strings.Split(rawQuery, "&") {
			if !strings.HasPrefix(strings.ToLower(p), "upstash-") {
				keep = append(keep, p)
			}
		}
		if len(keep) > 0 {
			dest += "?" + strings.Join(keep, "&")
		}
	}
	if !isHTTPURL(dest) {
		if strings.Contains(dest, "://") {
			return "", "invalid destination url: " + dest
		}
		return "", "doppel's fake QStash delivers only to URLs; URL groups and APIs (" + dest + ") are not implemented"
	}
	return dest, ""
}

func withoutQuery(dest string) string {
	path, _, _ := strings.Cut(dest, "?")
	return path
}

func recordedQuery(dest string) any {
	u, err := url.Parse(dest)
	if err != nil || u.RawQuery == "" {
		return nil
	}
	values, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return u.RawQuery
	}
	return record.Form(values)
}

func (f *Fake) publishRequest(r *http.Request, raw []byte, escapedDest, queue string, recorded chan struct{}) reply {
	dest, problem := destination(escapedDest, r.URL.RawQuery)
	var out map[string]any
	var status int
	if problem != "" {
		status, out = 400, map[string]any{"error": problem}
		if strings.Contains(problem, "not implemented") {
			status = 501
		}
	} else {
		status, out = f.publish(r.Header, dest, raw, queue, recorded)
	}
	rep := jsonReply(status, out)
	if problem == "" {
		rep.path = "/v2/publish/" + withoutQuery(dest)
		if strings.HasPrefix(r.URL.Path, "/v2/enqueue/") {
			rep.path = "/v2/enqueue/" + queue + "/" + withoutQuery(dest)
		}
	}
	opts, _ := readOptions(r.Header)
	if len(opts.recorded) > 0 {
		rep.headers = opts.recorded
	}
	if len(raw) > 0 {
		rep.request = record.Body(r.Header.Get("Content-Type"), raw)
	}
	return rep
}

func (f *Fake) publish(h http.Header, dest string, body []byte, queue string, recorded chan struct{}) (int, map[string]any) {
	o, problem := readOptions(h)
	if problem != "" {
		return 400, map[string]any{"error": problem}
	}
	dedup := ""
	switch {
	case o.dedupID != "":
		dedup = "id:" + o.dedupID
	case o.contentDedup:
		keys := make([]string, 0, len(o.forward))
		for k := range o.forward {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var b strings.Builder
		b.WriteString(dest + "\n" + o.method + "\n")
		for _, k := range keys {
			b.WriteString(k + ": " + strings.Join(o.forward[k], ",") + "\n")
		}
		b.Write(body)
		dedup = "content:" + digest([]byte(b.String()))
	}
	if id, seen := f.q.Dedup[dedup]; dedup != "" && seen {
		return 201, map[string]any{"messageId": id, "url": dest, "deduplicated": true}
	}
	if queue != "" && f.q.Queues[queue] == nil {
		f.q.Queues[queue] = &qqueue{Name: queue, Parallelism: 1, CreatedAt: f.now(), UpdatedAt: f.now()}
	}
	m := &qmessage{MessageID: fmt.Sprintf("msg_doppel%016d", f.q.next()), URL: dest, Method: o.method, MaxRetries: o.retries,
		NotBefore: o.notBefore, CreatedAt: f.now(), Callback: o.callback, FailureCallback: o.failureCallback, QueueName: queue}
	if len(o.forward) > 0 {
		m.Header = o.forward
	}
	if len(body) > 0 {
		b := bstr(body)
		m.Body = &b
	}
	if m.NotBefore == 0 {
		m.NotBefore = f.now()
	}
	if dedup != "" {
		f.q.Dedup[dedup] = m.MessageID
	}
	f.q.Pending[m.MessageID] = m
	f.enqueue(m.MessageID, recorded)
	return 201, map[string]any{"messageId": m.MessageID, "url": dest}
}

func (f *Fake) batch(raw []byte, recorded chan struct{}) reply {
	var items []struct {
		Destination string            `json:"destination"`
		Headers     map[string]string `json:"headers"`
		Body        *string           `json:"body"`
		Queue       string            `json:"queue"`
	}
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		rep := qerror(400, "the batch must be a JSON array of messages")
		rep.request = record.Body("application/json", raw)
		return rep
	}
	type checked struct {
		dest string
		h    http.Header
		body []byte
	}
	var all []checked
	for i, it := range items {
		dest, problem := destination(it.Destination, "")
		h := http.Header{}
		for k, v := range it.Headers {
			h.Set(k, v)
		}
		if problem == "" {
			_, problem = readOptions(h)
		}
		if problem != "" {
			rep := qerror(400, fmt.Sprintf("message %d: %s", i, problem))
			rep.request = record.Body("application/json", raw)
			return rep
		}
		var body []byte
		if it.Body != nil {
			body = []byte(*it.Body)
		}
		all = append(all, checked{dest, h, body})
	}
	out := []any{}
	for i, c := range all {
		_, res := f.publish(c.h, c.dest, c.body, items[i].Queue, recorded)
		out = append(out, res)
	}
	rep := jsonReply(201, out)
	rep.request = record.Body("application/json", raw)
	return rep
}

func (f *Fake) enqueue(id string, recorded chan struct{}) {
	f.hooks.Push(func() {
		if recorded != nil {
			<-recorded
		}
		f.deliver(id)
	})
}

func (f *Fake) deliver(id string) {
	f.mu.Lock()
	m := f.q.Pending[id]
	f.mu.Unlock()
	if m == nil {
		return
	}
	var last attempt
	for retried := 0; retried <= m.MaxRetries; retried++ {
		last = f.send(m, retried)
		if last.status >= 200 && last.status < 300 {
			f.mu.Lock()
			delete(f.q.Pending, id)
			if m.Callback != "" && !m.IsCallback {
				f.callback(m, m.Callback, last, retried, "")
			}
			f.mu.Unlock()
			return
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.q.Pending, id)
	dead := *m
	dead.DLQID = fmt.Sprintf("%d-%d", f.now(), f.q.next())
	dead.ResponseStatus, dead.ResponseHeader = last.status, last.header
	if last.body != "" {
		b := bstr(last.body)
		dead.ResponseBody = &b
	}
	f.q.DLQ = append(f.q.DLQ, &dead)
	if m.FailureCallback != "" && !m.IsCallback {
		f.callback(m, m.FailureCallback, last, m.MaxRetries, dead.DLQID)
	}
}

func (f *Fake) callback(m *qmessage, target string, last attempt, retried int, dlqID string) {
	sourceHeader := map[string][]string{}
	for k, v := range m.Header {
		sourceHeader[k] = v
	}
	payload := map[string]any{
		"status": last.status, "header": last.header, "body": base64.StdEncoding.EncodeToString([]byte(last.body)),
		"retried": retried, "maxRetries": m.MaxRetries, "sourceMessageId": m.MessageID, "url": m.URL, "method": m.Method,
		"sourceHeader": sourceHeader, "sourceBody": base64.StdEncoding.EncodeToString([]byte(m.body())),
		"notBefore": strconv.FormatInt(m.NotBefore, 10), "createdAt": strconv.FormatInt(m.CreatedAt, 10),
		"scheduleId": m.ScheduleID, "callerIP": "127.0.0.1",
	}
	if dlqID != "" {
		payload["dlqId"] = dlqID
	}
	body, _ := json.Marshal(payload)
	b := bstr(body)
	cb := &qmessage{MessageID: fmt.Sprintf("msg_doppel%016d", f.q.next()), URL: target, Method: "POST", MaxRetries: defaultRetries,
		NotBefore: f.now(), CreatedAt: f.now(), Body: &b, Header: map[string][]string{"Content-Type": {"application/json"}}, IsCallback: true}
	f.q.Pending[cb.MessageID] = cb
	f.enqueue(cb.MessageID, nil)
}

type attempt struct {
	status int
	header map[string][]string
	body   string
}

var hopHeaders = []string{"Connection", "Keep-Alive", "Transfer-Encoding", "Content-Length", "Date"}

func (f *Fake) send(m *qmessage, retried int) attempt {
	f.appMu.Lock()
	base := f.appBase
	client := &http.Client{Timeout: f.client.Timeout, Transport: f.client.Transport, CheckRedirect: f.client.CheckRedirect}
	f.appMu.Unlock()
	f.mu.Lock()
	jti := fmt.Sprintf("jwt_doppel%016d", f.q.next())
	f.mu.Unlock()
	u, _ := url.Parse(m.URL)
	body := m.body()
	call := record.Call{Service: service, Kind: record.Webhook, Method: m.Method, Path: u.EscapedPath(),
		Headers: map[string]any{"Upstash-Message-Id": m.MessageID, "Upstash-Retried": strconv.Itoa(retried)}}
	if u.RawQuery != "" {
		call.Query = record.Form(u.Query())
	}
	contentType := ""
	if ct := m.Header["Content-Type"]; len(ct) > 0 {
		contentType = ct[0]
	}
	if body != "" {
		call.Request = record.Body(contentType, []byte(body))
	}
	if base == "" {
		call.Response = "delivery failed: doppel gave the fake no app address"
		f.rec.Add(call)
		return attempt{status: 0}
	}
	var reader io.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	}
	req, err := http.NewRequest(m.Method, base+u.RequestURI(), reader)
	if err != nil {
		call.Response = "delivery failed: " + err.Error()
		f.rec.Add(call)
		return attempt{}
	}
	for k, v := range m.Header {
		req.Header[k] = v
	}
	req.Header.Set("User-Agent", "Upstash-QStash")
	req.Header.Set("Upstash-Message-Id", m.MessageID)
	req.Header.Set("Upstash-Retried", strconv.Itoa(retried))
	if m.ScheduleID != "" {
		req.Header.Set("Upstash-Schedule-Id", m.ScheduleID)
	}
	req.Header.Set("Upstash-Signature", Sign(QStashCurrentSigningKey, m.URL, []byte(body), f.clock().Unix(), jti))
	resp, err := client.Do(req)
	if err != nil {
		call.Response = "delivery failed: " + err.Error()
		f.rec.Add(call)
		return attempt{}
	}
	out, _ := io.ReadAll(io.LimitReader(resp.Body, bodyLimit))
	resp.Body.Close()
	call.Status = resp.StatusCode
	call.Response = record.Body(resp.Header.Get("Content-Type"), out)
	f.rec.Add(call)
	header := map[string][]string{}
	for k, v := range resp.Header {
		if !slices.Contains(hopHeaders, k) {
			header[k] = v
		}
	}
	return attempt{status: resp.StatusCode, header: header, body: string(out)}
}

func Sign(key, destination string, body []byte, now int64, jti string) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	sum := sha256.Sum256(body)
	claims, _ := json.Marshal(struct {
		Iss  string `json:"iss"`
		Sub  string `json:"sub"`
		Exp  int64  `json:"exp"`
		Nbf  int64  `json:"nbf"`
		Iat  int64  `json:"iat"`
		Jti  string `json:"jti"`
		Body string `json:"body"`
	}{"Upstash", destination, now + 300, now, now, jti, base64.URLEncoding.EncodeToString(sum[:])})
	input := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

var cronField = regexp.MustCompile(`^[0-9*,/\-A-Za-z?LW#]+$`)

func validCron(expr string) bool {
	fields := strings.Fields(expr)
	if len(fields) > 0 && (strings.HasPrefix(fields[0], "CRON_TZ=") || strings.HasPrefix(fields[0], "TZ=")) {
		fields = fields[1:]
	}
	if len(fields) != 5 {
		return false
	}
	for _, f := range fields {
		if !cronField.MatchString(f) {
			return false
		}
	}
	return true
}

func (f *Fake) schedules(r *http.Request, raw []byte, parts []string, path string) reply {
	switch {
	case r.Method == "GET" && (len(parts) == 0 || (len(parts) == 1 && parts[0] == "")):
		ids := make([]string, 0, len(f.q.Schedules))
		for id := range f.q.Schedules {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		out := []any{}
		for _, id := range ids {
			out = append(out, f.q.Schedules[id])
		}
		return jsonReply(200, out)
	case r.Method == "POST" && len(parts) > 1:
		dest, problem := destination(strings.TrimPrefix(path, "/v2/schedules/"), r.URL.RawQuery)
		if problem != "" {
			return qerror(400, problem)
		}
		at := func(rep reply) reply {
			rep.path, rep.query = "/v2/schedules/"+withoutQuery(dest), recordedQuery(dest)
			return rep
		}
		cron := r.Header.Get("Upstash-Cron")
		if cron == "" {
			return at(qerror(400, "Upstash-Cron header is required"))
		}
		if !validCron(cron) {
			return at(qerror(400, "invalid cron expression: "+cron))
		}
		o, problem := readOptions(r.Header)
		if problem != "" {
			return at(qerror(400, problem))
		}
		id := r.Header.Get("Upstash-Schedule-Id")
		if id == "" {
			id = fmt.Sprintf("scd_doppel%016d", f.q.next())
		}
		s := &qschedule{ScheduleID: id, Cron: cron, CreatedAt: f.now(), Destination: dest, Method: o.method, Retries: o.retries,
			Callback: o.callback, FailureCallback: o.failureCallback, QueueName: r.Header.Get("Upstash-Queue-Name")}
		if old := f.q.Schedules[id]; old != nil {
			s.CreatedAt = old.CreatedAt
		}
		if len(o.forward) > 0 {
			s.Header = o.forward
		}
		if d := o.delay; d != "" {
			s.Delay = delaySeconds(d)
		}
		if len(raw) > 0 {
			b := bstr(raw)
			s.Body = &b
		}
		f.q.Schedules[id] = s
		rep := jsonReply(201, map[string]string{"scheduleId": id})
		rep.headers = o.recorded
		if len(raw) > 0 {
			rep.request = record.Body(r.Header.Get("Content-Type"), raw)
		}
		return at(rep)
	case len(parts) >= 1 && parts[0] != "":
		s := f.q.Schedules[parts[0]]
		if s == nil {
			return qerror(404, "schedule "+parts[0]+" not found")
		}
		switch {
		case r.Method == "GET" && len(parts) == 1:
			return jsonReply(200, s)
		case r.Method == "DELETE" && len(parts) == 1:
			delete(f.q.Schedules, parts[0])
			return reply{status: 200}
		case r.Method == "PATCH" && len(parts) == 2 && (parts[1] == "pause" || parts[1] == "resume"):
			s.IsPaused = parts[1] == "pause"
			return reply{status: 200}
		}
	}
	return qnotImplemented(r)
}

func delaySeconds(d string) int64 {
	unit := int64(1)
	switch d[len(d)-1] {
	case 'm':
		unit = 60
	case 'h':
		unit = 3600
	case 'd':
		unit = 86400
	}
	n, _ := strconv.ParseInt(strings.TrimRight(d, "smhd"), 10, 64)
	return n * unit
}

func (f *Fake) fire(id string, recorded chan struct{}) (int, map[string]any) {
	s := f.q.Schedules[id]
	if s == nil {
		return 404, map[string]any{"error": "schedule " + id + " not found"}
	}
	if s.IsPaused {
		return 409, map[string]any{"error": "schedule " + id + " is paused"}
	}
	m := &qmessage{MessageID: fmt.Sprintf("msg_doppel%016d", f.q.next()), URL: s.Destination, Method: s.Method, Header: s.Header,
		Body: s.Body, MaxRetries: s.Retries, NotBefore: f.now(), CreatedAt: f.now(), Callback: s.Callback,
		FailureCallback: s.FailureCallback, QueueName: s.QueueName, ScheduleID: s.ScheduleID}
	f.q.Pending[m.MessageID] = m
	f.enqueue(m.MessageID, recorded)
	return 200, map[string]any{"messageId": m.MessageID, "scheduleId": id}
}

func (f *Fake) message(r *http.Request, id string) reply {
	m := f.q.Pending[id]
	if m == nil {
		return qerror(404, "message "+id+" not found")
	}
	switch r.Method {
	case "GET":
		return jsonReply(200, m.view())
	case "DELETE":
		delete(f.q.Pending, id)
		return reply{status: 202}
	}
	return qnotImplemented(r)
}

func (f *Fake) queues(r *http.Request, raw []byte, parts []string) reply {
	name := ""
	if len(parts) > 0 {
		name, _ = url.PathUnescape(parts[0])
	}
	switch {
	case r.Method == "POST" && name == "":
		var req struct {
			QueueName   string `json:"queueName"`
			Parallelism *int   `json:"parallelism"`
			Paused      bool   `json:"paused"`
		}
		if err := json.Unmarshal(raw, &req); err != nil || req.QueueName == "" {
			return qerror(400, "queueName is required")
		}
		q := f.q.Queues[req.QueueName]
		if q == nil {
			q = &qqueue{Name: req.QueueName, Parallelism: 1, CreatedAt: f.now()}
			f.q.Queues[req.QueueName] = q
		}
		if req.Parallelism != nil {
			q.Parallelism = *req.Parallelism
		}
		q.Paused, q.UpdatedAt = req.Paused, f.now()
		rep := reply{status: 200}
		rep.request = record.Body("application/json", raw)
		return rep
	case r.Method == "GET" && name == "":
		names := make([]string, 0, len(f.q.Queues))
		for n := range f.q.Queues {
			names = append(names, n)
		}
		slices.Sort(names)
		out := []any{}
		for _, n := range names {
			out = append(out, f.q.Queues[n])
		}
		return jsonReply(200, out)
	case len(parts) == 1 && name != "":
		q := f.q.Queues[name]
		if q == nil {
			return qerror(404, "queue "+name+" not found")
		}
		switch r.Method {
		case "GET":
			return jsonReply(200, q)
		case "DELETE":
			delete(f.q.Queues, name)
			return reply{status: 200}
		}
	}
	return qnotImplemented(r)
}

func (f *Fake) dlq(r *http.Request, parts []string) reply {
	switch {
	case r.Method == "GET" && (len(parts) == 0 || parts[0] == ""):
		if len(r.URL.Query()) > 0 {
			return qerror(501, "doppel's fake QStash lists the whole DLQ; it does not filter or page it ("+r.URL.RawQuery+")")
		}
		out := []any{}
		for _, m := range f.q.DLQ {
			out = append(out, m.view())
		}
		return jsonReply(200, map[string]any{"messages": out})
	case r.Method == "DELETE" && len(parts) == 1 && parts[0] != "":
		for i, m := range f.q.DLQ {
			if m.DLQID == parts[0] {
				f.q.DLQ = slices.Delete(f.q.DLQ, i, i+1)
				return reply{status: 200}
			}
		}
		return qerror(404, "dlq message "+parts[0]+" not found")
	}
	return qnotImplemented(r)
}
