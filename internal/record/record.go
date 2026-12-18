package record

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	Request  = "request"
	Webhook  = "webhook"
	Response = "response"
)

type Traffic struct {
	ProxyURL        string      `json:"proxy_url,omitempty"`
	Path            string      `json:"path"`
	NormalizedPath  string      `json:"normalized_path,omitempty"`
	Query           string      `json:"query,omitempty"`
	Headers         http.Header `json:"headers,omitempty"`
	Body            []byte      `json:"body,omitempty"`
	ResponseBody    []byte      `json:"response_body,omitempty"`
	ResponseHeaders http.Header `json:"response_headers,omitempty"`
}

type Call struct {
	Traffic *Traffic `json:"traffic,omitempty"`
	Seq     int      `json:"seq"`
	Service string   `json:"service"`
	Kind    string   `json:"kind"`
	Method  string   `json:"method"`

	Host     string `json:"host,omitempty"`
	Path     string `json:"path"`
	Query    any    `json:"query,omitempty"`
	Request  any    `json:"request,omitempty"`
	Status   int    `json:"status"`
	Response any    `json:"response,omitempty"`

	Headers map[string]any `json:"headers,omitempty"`
}

type Recorder struct {
	mu        sync.Mutex
	file      *os.File
	strayPath string
	stray     *os.File
	strays    int
	seq       int
	n         map[string]int

	replace   []string
	warnings  []*warning
	observers []func(service string, line []byte)
	obsSeq    int
	obsMu     sync.Mutex
	obsCond   *sync.Cond
	obsDone   int
}

type warning struct {
	problem, first string
	n              int
}

func Create(path string) (*Recorder, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	r := &Recorder{file: f, strayPath: filepath.Join(filepath.Dir(path), "stray.jsonl"), n: map[string]int{}}
	r.obsCond = sync.NewCond(&r.obsMu)
	return r, nil
}

func (r *Recorder) AddStray(c Call) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c = r.normalize(c)
	r.strays++
	if r.stray == nil {
		f, err := os.Create(r.strayPath)
		if err != nil {
			return
		}
		r.stray = f
	}
	line, _ := json.Marshal(c)
	r.stray.Write(append(line, '\n'))
}

func (r *Recorder) Strays() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.strays
}

func (r *Recorder) Normalize(from, to string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replace = append(r.replace, from, to)
	seen := map[string]bool{from: true}
	for _, enc := range encodings {
		if f := enc(from); !seen[f] {
			seen[f] = true
			r.replace = append(r.replace, f, enc(to))
		}
	}
	pairs := make([][2]string, 0, len(r.replace)/2)
	for i := 0; i < len(r.replace); i += 2 {
		pairs = append(pairs, [2]string{r.replace[i], r.replace[i+1]})
	}
	sort.SliceStable(pairs, func(i, j int) bool { return len(pairs[i][0]) > len(pairs[j][0]) })
	r.replace = r.replace[:0]
	for _, p := range pairs {
		r.replace = append(r.replace, p[0], p[1])
	}
}

var encodings = func() []func(string) string {
	lower := regexp.MustCompile(`%[0-9A-F]{2}`)
	js := strings.NewReplacer("+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*")
	query := url.QueryEscape
	component := func(s string) string { return js.Replace(url.QueryEscape(s)) }
	lowered := func(enc func(string) string) func(string) string {
		return func(s string) string { return lower.ReplaceAllStringFunc(enc(s), strings.ToLower) }
	}
	return []func(string) string{
		query, component, lowered(query), lowered(component),
		func(s string) string { return query(query(s)) },
		func(s string) string { return component(component(s)) },
	}
}()

func (r *Recorder) normalize(c Call) Call {
	if len(r.replace) == 0 {
		return c
	}
	rp := strings.NewReplacer(r.replace...)
	var walk func(v any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			return rp.Replace(v)
		case map[string]any:
			out := make(map[string]any, len(v))
			for k, x := range v {
				out[k] = walk(x)
			}
			return out
		case []any:
			out := make([]any, len(v))
			for i, x := range v {
				out[i] = walk(x)
			}
			return out
		}
		return v
	}
	c.Path = rp.Replace(c.Path)
	if c.Traffic != nil && c.Traffic.Path != "" {
		if norm := normalizeEscapedPath(c.Traffic.Path, rp); norm != c.Traffic.Path {
			t := *c.Traffic
			t.NormalizedPath = norm
			c.Traffic = &t
		}
	}
	c.Query = walk(c.Query)
	c.Request = walk(c.Request)
	c.Response = walk(c.Response)
	if c.Headers != nil {
		c.Headers = walk(c.Headers).(map[string]any)
	}
	return c
}

func normalizeEscapedPath(escaped string, rp *strings.Replacer) string {
	out := rp.Replace(escaped)
	segs := strings.Split(out, "/")
	for i, seg := range segs {
		if seg == "" {
			continue
		}
		if dec, err := url.PathUnescape(seg); err == nil {
			rep := rp.Replace(dec)
			if rep != dec {
				segs[i] = url.PathEscape(rep)
			}
		}
	}
	return strings.Join(segs, "/")
}

func (r *Recorder) Observe(fn func(service string, line []byte)) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	r.observers = append(r.observers, fn)
	r.mu.Unlock()
}

func (r *Recorder) Add(c Call) {
	r.mu.Lock()
	raw := c
	c = r.normalize(c)
	r.seq++
	c.Seq = r.seq
	raw.Seq = r.seq
	r.n[c.Service]++
	line, err := json.Marshal(c)
	if err != nil {
		line, _ = json.Marshal(Call{Seq: c.Seq, Service: c.Service, Kind: c.Kind, Method: c.Method, Path: c.Path, Status: c.Status, Response: "unrecordable: " + err.Error()})
	}
	r.file.Write(append(line, '\n'))
	obs := slices.Clone(r.observers)
	svc := c.Service
	var ticket int
	var rawLine []byte
	if len(obs) > 0 {
		r.obsSeq++
		ticket = r.obsSeq
		var rerr error
		rawLine, rerr = json.Marshal(raw)
		if rerr != nil {
			rawLine = slices.Clone(line)
		}
	}
	r.mu.Unlock()
	if ticket > 0 {
		r.obsMu.Lock()
		for r.obsDone+1 != ticket {
			r.obsCond.Wait()
		}
		r.obsMu.Unlock()
		func() {
			defer func() {
				r.obsMu.Lock()
				r.obsDone = ticket
				r.obsCond.Broadcast()
				r.obsMu.Unlock()
			}()
			for _, fn := range obs {
				fn(svc, slices.Clone(rawLine))
			}
		}()
	}
}

func (r *Recorder) Warn(where, problem string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, w := range r.warnings {
		if w.problem == problem {
			w.n++
			return
		}
	}
	r.warnings = append(r.warnings, &warning{problem: problem, first: where, n: 1})
}

func (r *Recorder) Warnings() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.warnings))
	for _, w := range r.warnings {
		where := w.first
		if w.n > 1 {
			where = fmt.Sprintf("%s and %d more", w.first, w.n-1)
		}
		out = append(out, where+": "+w.problem)
	}
	return out
}

func (r *Recorder) Counts() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]int, len(r.n))
	for k, v := range r.n {
		out[k] = v
	}
	return out
}

func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stray != nil {
		r.stray.Close()
	}
	return r.file.Close()
}

func Load(path string) ([]Call, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Read(f)
}

func Read(r io.Reader) ([]Call, error) {
	var calls []Call
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.UseNumber()
		var c Call
		if err := dec.Decode(&c); err != nil {
			return nil, err
		}
		calls = append(calls, c)
	}
	return calls, sc.Err()
}

type Activity struct {
	mu     sync.Mutex
	n      int
	idle   *sync.Cond
	settle func(where string)
}

func NewActivity() *Activity {
	a := &Activity{}
	a.idle = sync.NewCond(&a.mu)
	return a
}

func (a *Activity) Begin() {
	a.mu.Lock()
	a.n++
	a.mu.Unlock()
}

func (a *Activity) End() {
	a.mu.Lock()
	a.n--
	if a.n == 0 {
		a.idle.Broadcast()
	}
	a.mu.Unlock()
}

func (a *Activity) SetSettle(settle func(where string)) {
	a.mu.Lock()
	a.settle = settle
	a.mu.Unlock()
}

func (a *Activity) Settle(where string, limit time.Duration) {
	a.mu.Lock()
	settle := a.settle
	a.mu.Unlock()
	if settle == nil {
		a.WaitIdle(limit)
		return
	}
	settle(where)
}

func (a *Activity) Idle() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.n == 0
}

func (a *Activity) WaitIdle(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		a.mu.Lock()
		for a.n > 0 {
			a.idle.Wait()
		}
		a.mu.Unlock()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

type Gate struct {
	mu       sync.Mutex
	inflight int
	open     *sync.Cond
}

func NewGate() *Gate {
	g := &Gate{}
	g.open = sync.NewCond(&g.mu)
	return g
}

func (g *Gate) Enter() {
	g.mu.Lock()
	g.inflight++
	g.mu.Unlock()
}

func (g *Gate) Leave() {
	g.mu.Lock()
	g.inflight--
	if g.inflight == 0 {
		g.open.Broadcast()
	}
	g.mu.Unlock()
}

func (g *Gate) Wait(limit time.Duration) {
	done := make(chan struct{})
	go func() {
		g.mu.Lock()
		for g.inflight > 0 {
			g.open.Wait()
		}
		g.mu.Unlock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(limit):
	}
}

func Body(contentType string, body []byte) any {
	return parseBody(contentType, body, false)
}

func parseBody(contentType string, body []byte, requireSingleJSON bool) any {
	if len(body) == 0 {
		return nil
	}
	media, _, _ := mime.ParseMediaType(contentType)
	switch {
	case media == "application/json" || strings.HasSuffix(media, "+json"):
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err == nil {
			if requireSingleJSON && len(bytes.Trim(body[dec.InputOffset():], " \t\r\n")) != 0 {
				break
			}
			return v
		}
	case media == "application/x-www-form-urlencoded":
		if values, err := url.ParseQuery(string(body)); err == nil {
			return Form(values)
		}
	}
	if utf8.Valid(body) {
		return string(body)
	}
	return "base64:" + base64.StdEncoding.EncodeToString(body)
}

func Form(values url.Values) map[string]any {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	root := map[string]any{}
	for _, k := range keys {
		parts := splitKey(k)

		if len(values[k]) > 1 && parts[len(parts)-1] != "" {
			parts = append(parts, "")
		}
		for _, v := range values[k] {
			insert(root, parts, v)
		}
	}
	for k, child := range root {
		root[k] = listify(child)
	}
	return root
}

func splitKey(k string) []string {
	i := strings.IndexByte(k, '[')
	if i < 0 {
		return []string{k}
	}
	parts := []string{k[:i]}
	for rest := k[i:]; strings.HasPrefix(rest, "["); {
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			break
		}
		parts = append(parts, rest[1:end])
		rest = rest[end+1:]
	}
	return parts
}

func insert(m map[string]any, parts []string, v string) {
	k := parts[0]
	if len(parts) == 1 {
		if k == "" {
			k = strconvItoa(len(m))
		}
		m[k] = v
		return
	}
	if k == "" {
		k = strconvItoa(len(m))
	}
	child, ok := m[k].(map[string]any)
	if !ok {
		child = map[string]any{}
		m[k] = child
	}
	insert(child, parts[1:], v)
}

func strconvItoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func listify(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for k, child := range m {
		m[k] = listify(child)
	}
	if len(m) == 0 {
		return m
	}
	list := make([]any, len(m))
	for i := range list {
		child, ok := m[strconvItoa(i)]
		if !ok {
			return m
		}
		list[i] = child
	}
	return list
}
