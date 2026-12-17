package webhooks

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const BasePath = "/hooks"

const maxText = 64 << 10

type Fake struct {
	mu   sync.Mutex
	file string
	cfg  *Config
	data data
	rec  *record.Recorder
	act  *record.Activity
	base string
}

type data struct {
	Deliveries int            `json:"deliveries"`
	Answered   map[string]int `json:"answered,omitempty"`
}

func New(file string, cfg *Config, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	if cfg == nil {
		cfg = &Config{}
	}
	f := &Fake{file: file, cfg: cfg, rec: rec, act: act, base: "http://doppel-fake-webhooks", data: data{Answered: map[string]int{}}}
	if b, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(b, &f.data); err != nil {
			return nil, fmt.Errorf("webhooks fake state: %w", err)
		}
		if f.data.Answered == nil {
			f.data.Answered = map[string]int{}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return f, nil
}

func (f *Fake) SetBaseURL(url string) {
	f.mu.Lock()
	f.base = strings.TrimSuffix(url, "/")
	f.mu.Unlock()
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.MarshalIndent(f.data, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.file, b, 0o644)
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.act.Begin()
	defer f.act.End()
	raw, _ := io.ReadAll(r.Body)
	path := r.URL.Path
	if path != BasePath && !strings.HasPrefix(path, BasePath+"/") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Doppel-Service", "fake webhooks")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "doppel's webhook sink accepts deliveries under "+BasePath+"/\n")
		f.rec.AddStray(record.Call{Service: "webhooks", Kind: record.Request, Method: r.Method, Path: path, Status: http.StatusNotFound})
		return
	}

	f.mu.Lock()
	f.data.Deliveries++
	rule := f.match(r.Method, strings.TrimPrefix(path, BasePath))
	base := f.base
	f.mu.Unlock()

	status, body, ctype := 200, []byte("{}"), "application/json"
	if rule != nil {
		status = rule.Status
		body, ctype = responseBody(rule)
		for k, v := range rule.Headers {
			w.Header().Set(k, v)
		}
	}
	if ctype != "" && w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", ctype)
	}
	w.Header().Set("Doppel-Service", "fake webhooks")
	w.WriteHeader(status)
	w.Write(body)

	req := map[string]any{"url": base + r.URL.RequestURI()}
	headers := Headers(r.Header)
	if len(headers) > 0 {
		req["headers"] = headers
	}
	if b := RecordBody(r.Header.Get("Content-Type"), raw); b != nil {
		req["body"] = b
	}
	if e := Event(r.Header, req["body"]); e != "" {
		req["event"] = e
	}
	call := record.Call{Service: "webhooks", Kind: record.Request, Method: r.Method, Path: path, Request: req, Status: status, Response: record.Body(w.Header().Get("Content-Type"), body)}
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	f.rec.Add(call)
}

func (f *Fake) match(method, rel string) *Response {
	for i := range f.cfg.Responses {
		r := &f.cfg.Responses[i]
		if r.Method != "" && r.Method != method {
			continue
		}
		if prefix := strings.TrimSuffix(r.Path, "/"); prefix != "" && rel != prefix && !strings.HasPrefix(rel, prefix+"/") {
			continue
		}
		key := strconv.Itoa(i)
		if r.Times > 0 && f.data.Answered[key] >= r.Times {
			continue
		}
		f.data.Answered[key]++
		return r
	}
	return nil
}

func responseBody(r *Response) ([]byte, string) {
	if len(r.Body) == 0 {
		if r.Status < 300 {
			return []byte("{}"), "application/json"
		}
		return nil, ""
	}
	var s string
	if json.Unmarshal(r.Body, &s) == nil {
		return []byte(s), "text/plain; charset=utf-8"
	}
	var compact bytes.Buffer
	json.Compact(&compact, r.Body)
	return compact.Bytes(), "application/json"
}

var transport = map[string]bool{
	"Accept": true, "Accept-Encoding": true, "Accept-Language": true, "Cache-Control": true,
	"Connection": true, "Content-Length": true, "Date": true, "Expect": true, "Forwarded": true,
	"Host": true, "Keep-Alive": true, "Pragma": true, "Proxy-Authorization": true,
	"Proxy-Connection": true, "Te": true, "Trailer": true, "Transfer-Encoding": true,
	"Upgrade": true, "User-Agent": true, "Via": true,
	"Traceparent": true, "Tracestate": true, "Baggage": true, "Sentry-Trace": true,
	"X-Amzn-Trace-Id": true, "X-B3-Traceid": true, "X-B3-Spanid": true, "X-B3-Parentspanid": true,
	"X-B3-Sampled": true, "X-Cloud-Trace-Context": true,
	"Doppel-Request": true,
}

func Headers(h http.Header) map[string]any {
	out := map[string]any{}
	for name, values := range h {
		canon := http.CanonicalHeaderKey(name)
		if transport[canon] || strings.HasPrefix(canon, "Sec-") || strings.HasPrefix(canon, "X-Forwarded-") {
			continue
		}
		v := strings.Join(values, ", ")
		if canon == "Authorization" {
			scheme, _, _ := strings.Cut(v, " ")
			v = scheme + " [redacted]"
		}
		out[strings.ToLower(canon)] = v
	}
	return out
}

func RecordBody(contentType string, raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	media, _, _ := mime.ParseMediaType(contentType)
	if media == "application/json" || strings.HasSuffix(media, "+json") || media == "application/x-www-form-urlencoded" {
		if v := record.Body(contentType, raw); v != nil {
			if _, isText := v.(string); !isText {
				return v
			}
		}
	}
	if !utf8.Valid(raw) || len(raw) > maxText {
		sum := sha256.Sum256(raw)
		return map[string]any{"size": len(raw), "sha256": hex.EncodeToString(sum[:])}
	}
	if t := bytes.TrimSpace(raw); len(t) > 0 && (t[0] == '{' || t[0] == '[') && json.Valid(t) {
		return record.Body("application/json", t)
	}
	return string(raw)
}

var eventHeaders = []string{
	"X-Event", "X-Event-Name", "X-Event-Type", "X-Webhook-Event", "X-Github-Event", "X-Gitlab-Event",
	"X-Gitea-Event", "X-Shopify-Topic", "X-Wc-Webhook-Topic", "X-Ghost-Event", "X-Hook-Event",
}

var eventFields = []string{"event", "type", "event_type", "eventType", "topic", "action"}

func Event(h http.Header, body any) string {
	for _, name := range eventHeaders {
		if v := h.Get(name); v != "" {
			return v
		}
	}
	if m, ok := body.(map[string]any); ok {
		for _, k := range eventFields {
			if s, ok := m[k].(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}
