package mailmsg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type App struct {
	mu        sync.Mutex
	base      string
	transport http.RoundTripper
}

func (a *App) Set(base string, transport http.RoundTripper) {
	a.mu.Lock()
	a.base = strings.TrimSuffix(base, "/")
	a.transport = transport
	a.mu.Unlock()
}

func (a *App) Target(where string) (target string, user *url.Userinfo, err error) {
	a.mu.Lock()
	base := a.base
	a.mu.Unlock()
	if base == "" {
		return "", nil, errors.New("doppel hasn't told the fake where the app is yet")
	}
	if strings.HasPrefix(where, "/") {
		u, err := url.Parse(where)
		if err != nil || u.Host != "" {
			return "", nil, fmt.Errorf("path %q is not a path", where)
		}
		return base + u.RequestURI(), nil, nil
	}
	u, err := url.Parse(where)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", nil, fmt.Errorf("path %q must be a path on the app (/inbound) or an http(s) URL", where)
	}
	return base + u.RequestURI(), u.User, nil
}

type Delivery struct {
	Service  string
	Target   string
	Header   http.Header
	Body     []byte
	Recorded any
}

type Result struct {
	Path     string `json:"path"`
	Status   int    `json:"status,omitempty"`
	Response any    `json:"response,omitempty"`
	Error    string `json:"error,omitempty"`
}

func (a *App) Deliver(q *webhook.Queue, rec *record.Recorder, d Delivery) Result {
	done := make(chan Result, 1)
	q.Push(func() { done <- a.send(rec, d) })
	return <-done
}

func (a *App) send(rec *record.Recorder, d Delivery) Result {
	a.mu.Lock()
	transport := a.transport
	a.mu.Unlock()
	client := &http.Client{Timeout: 30 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(record.FromScenario(context.Background()), "POST", d.Target, bytes.NewReader(d.Body))
	if err != nil {
		return Result{Error: "delivery failed: " + err.Error()}
	}
	for k, vs := range d.Header {
		req.Header[k] = vs
	}
	call := record.Call{Service: d.Service, Kind: record.Webhook, Method: "POST", Path: req.URL.Path, Request: d.Recorded}
	if q := req.URL.Query(); len(q) > 0 {
		call.Query = record.Form(q)
	}
	res := Result{Path: req.URL.RequestURI()}
	resp, err := client.Do(req)
	if err != nil {
		call.Response = "delivery failed: " + err.Error()
		rec.Add(call)
		res.Error = call.Response.(string)
		return res
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	call.Status = resp.StatusCode
	call.Response = record.Body(resp.Header.Get("Content-Type"), body)
	rec.Add(call)
	res.Status = resp.StatusCode
	res.Response = call.Response
	return res
}

func WriteControl(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(bytes.TrimSpace(buf.Bytes()))
}

func ControlError(w http.ResponseWriter, status int, msg string) {
	WriteControl(w, status, map[string]any{"error": msg})
}

func Delivered(w http.ResponseWriter, res Result, extra map[string]any) {
	out := map[string]any{"delivered": res.Error == "", "path": res.Path}
	if res.Error != "" {
		out["error"] = res.Error
	} else {
		out["status"] = res.Status
		out["response"] = res.Response
	}
	for k, v := range extra {
		out[k] = v
	}
	status := 200
	if res.Error != "" {
		status = 502
	}
	WriteControl(w, status, out)
}

func ReadControl(r *http.Request, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("the request is larger than %d MB", limit>>20)
	}
	return b, nil
}

type SentEmail struct {
	ID        string `json:"id"`
	MessageID any    `json:"message_id"`
	From      any    `json:"from"`
	To        any    `json:"to"`
	Cc        any    `json:"cc,omitempty"`
	ReplyTo   any    `json:"reply_to,omitempty"`
	Subject   any    `json:"subject"`
	Headers   any    `json:"headers,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

func WriteSent(w http.ResponseWriter, r *http.Request, emails []SentEmail) {
	if r.Method != "GET" {
		ControlError(w, 405, "GET "+SentPath+" lists the emails the fake sent")
		return
	}
	to := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("to")))
	out := []SentEmail{}
	for _, e := range emails {
		if to == "" || sentTo(e, to) {
			out = append(out, e)
		}
	}
	WriteControl(w, 200, map[string]any{"emails": out})
}

func sentTo(e SentEmail, to string) bool {
	for _, field := range []any{e.To, e.Cc} {
		list, _ := field.([]any)
		for _, v := range list {
			if s, ok := v.(string); ok && Bare(s) == to {
				return true
			}
		}
	}
	return false
}

func CheckPath(fake, path string) error {
	if path == "" {
		return nil
	}
	if u, err := url.Parse(path); err != nil || !strings.HasPrefix(path, "/") || u.Host != "" {
		return fmt.Errorf("fakes.%s.inbound_path %q must be a path on the app, such as /inbound", fake, path)
	}
	return nil
}

func JSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return strings.TrimSuffix(buf.String(), "\n")
}
