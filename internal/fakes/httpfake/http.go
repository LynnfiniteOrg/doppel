package httpfake

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const bodyLimit = 16 << 20

type exchange struct {
	Status  int         `json:"status"`
	Headers http.Header `json:"headers"`
	Body    []byte      `json:"body"`
}
type cassette struct {
	URL       string                `json:"url"`
	Responses map[string][]exchange `json:"responses"`
}

type Fake struct {
	mu                    sync.Mutex
	file, service, prefix string
	upstream              *url.URL
	data                  cassette
	cursor                map[string]int
	online                bool
	transport             *http.Transport
	rec                   *record.Recorder
	act                   *record.Activity
	failures              []error
}

func New(file, name, origin string, online bool, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("HTTP fake %s needs an http(s) origin without credentials, path, query or fragment", name)
	}
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return nil, err
	}
	f := &Fake{file: file, service: "http." + name, prefix: "/_doppel/" + hex.EncodeToString(token), upstream: u, online: online, rec: rec, act: act, cursor: map[string]int{}, data: cassette{URL: origin, Responses: map[string][]exchange{}}}
	if data, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(data, &f.data); err != nil {
			return nil, fmt.Errorf("HTTP cassette %s: %w", name, err)
		}
		if f.data.URL != origin {
			return nil, fmt.Errorf("HTTP cassette %s was recorded for %s, config uses %s", name, f.data.URL, origin)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if f.data.Responses == nil {
		f.data.Responses = map[string][]exchange{}
	}
	if online {
		f.transport = &http.Transport{Proxy: nil, ResponseHeaderTimeout: 30 * time.Second}
		if socket := os.Getenv("DOPPEL_INTERNAL_CAPTURE_SOCKET"); socket != "" {
			f.transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			}
		}
	}
	return f, nil
}

func (f *Fake) Prefix() string { return f.prefix }

func key(r *http.Request, raw []byte) (string, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", err
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var body any = raw
	switch {
	case (media == "application/json" || strings.HasSuffix(media, "+json")) && json.Valid(raw):
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			return "", err
		}
	case media == "application/x-www-form-urlencoded":
		form, err := url.ParseQuery(string(raw))
		if err != nil {
			return "", err
		}
		body = form.Encode()
	}
	data, err := json.Marshal([]any{r.Method, r.URL.EscapedPath(), query.Encode(), media, body})
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:]), nil
}

var hop = map[string]bool{"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true, "Proxy-Connection": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true}

func headers(in http.Header) http.Header {
	out := in.Clone()
	for _, v := range out.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			out.Del(strings.TrimSpace(name))
		}
	}
	for name := range hop {
		out.Del(name)
	}
	out.Del("Content-Length")
	return out
}

func responseHeaders(in http.Header, method string, status int) http.Header {
	out := headers(in)
	if method == http.MethodHead || status == http.StatusNotModified {
		if length := in.Get("Content-Length"); length != "" {
			out.Set("Content-Length", length)
		}
	}
	return out
}

func readBody(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, bodyLimit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > bodyLimit {
		return nil, fmt.Errorf("HTTP cassette body exceeds %d bytes", bodyLimit)
	}
	return b, nil
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.act.Begin()
	defer f.act.End()
	path, ok := strings.CutPrefix(r.URL.Path, f.prefix+"/")
	if !ok {
		f.rec.AddStray(record.Call{Service: f.service, Kind: record.Request, Method: r.Method, Path: r.URL.Path, Status: 403})
		http.Error(w, "doppel: use the configured fake URL", 403)
		return
	}
	r = r.Clone(r.Context())
	escaped := strings.TrimPrefix(r.URL.EscapedPath(), f.prefix)
	r.URL.Path = "/" + path
	r.URL.RawPath = escaped
	raw, bodyErr := readBody(r.Body)
	call := record.Call{Service: f.service, Kind: record.Request, Method: r.Method, Path: r.URL.EscapedPath(), Request: f.recorded(r.Header, raw, "request "+r.Method+" "+r.URL.Path)}
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	k, keyErr := key(r, raw)
	if err := errors.Join(bodyErr, keyErr); err != nil {
		call.Status = 400
		call.Query = r.URL.RawQuery
		call.Response = map[string]any{"error": "invalid_http_request"}
		f.rec.Add(call)
		http.Error(w, err.Error(), 400)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out exchange
	if f.online {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		target := *f.upstream
		target.Path = r.URL.Path
		target.RawPath = r.URL.RawPath
		target.RawQuery = r.URL.RawQuery
		req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), bytes.NewReader(raw))
		if err == nil {
			req.Header = headers(r.Header)
			err = f.capture(req, k, &out)
		}
		if err != nil {
			f.failures = append(f.failures, err)
			out = exchange{Status: 502, Headers: http.Header{"Content-Type": []string{"application/json"}}, Body: []byte(`{"error":"upstream_record_failed"}`)}
		}
	} else {
		i := f.cursor[k]
		entries := f.data.Responses[k]
		if i < len(entries) {
			out = entries[i]
			f.cursor[k] = i + 1
		} else {
			out = exchange{Status: 502, Headers: http.Header{"Content-Type": []string{"application/json"}}, Body: []byte(`{"error":"` + unmatched + `"}`)}
		}
	}
	for name, values := range out.Headers {
		w.Header()[name] = append([]string(nil), values...)
	}
	if location := out.Headers.Get("Location"); location != "" {
		if ref, err := url.Parse(location); err == nil {
			current := *f.upstream
			current.Path = r.URL.Path
			current.RawPath = r.URL.RawPath
			current.RawQuery = r.URL.RawQuery
			target := current.ResolveReference(ref)
			if strings.EqualFold(target.Scheme, f.upstream.Scheme) && strings.EqualFold(target.Host, f.upstream.Host) {
				target.Scheme = ""
				target.Host = ""
				target.User = nil
				if target.Path == "" {
					target.Path = "/"
				}
				target.Path = f.prefix + target.Path
				if target.RawPath != "" {
					target.RawPath = f.prefix + target.RawPath
				}
				w.Header().Set("Location", target.String())
			}
		}
	}
	w.Header().Set("Doppel-Service", f.service)
	call.Status = out.Status
	call.Response = f.recorded(out.Headers, out.Body, "response to "+r.Method+" "+r.URL.Path)
	if location := out.Headers.Get("Location"); location != "" {
		call.Headers = map[string]any{"Location": location}
	}
	if ce := out.Headers.Values("Content-Encoding"); len(ce) > 0 {
		if call.Headers == nil {
			call.Headers = map[string]any{}
		}
		call.Headers["Content-Encoding"] = strings.Join(ce, ", ")
	}
	f.rec.Add(call)
	w.WriteHeader(out.Status)
	w.Write(out.Body)
}

func (f *Fake) capture(req *http.Request, k string, out *exchange) error {
	if os.Getenv("DOPPEL_INTERNAL_CAPTURE_SOCKET") != "" {
		req.Header.Set("Doppel-Capture-Target", req.URL.String())
		target := *req.URL
		target.Scheme = "http"
		target.Host = "doppel-capture"
		req.URL = &target
	}
	resp, err := f.transport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if os.Getenv("DOPPEL_INTERNAL_CAPTURE_SOCKET") != "" && resp.Header.Get("Doppel-Capture-Error") == "1" {
		return fmt.Errorf("capture relay failed: status %d", resp.StatusCode)
	}
	body, err := readBody(resp.Body)
	if err != nil {
		return err
	}
	*out = exchange{Status: resp.StatusCode, Headers: responseHeaders(resp.Header, req.Method, resp.StatusCode), Body: body}
	f.data.Responses[k] = append(f.data.Responses[k], *out)
	return nil
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.transport != nil {
		f.transport.CloseIdleConnections()
	}
	if len(f.failures) > 0 {
		return fmt.Errorf("record HTTP service: %w", errors.Join(f.failures...))
	}
	if !f.online {
		return nil
	}
	data, err := json.MarshalIndent(f.data, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.file, append(data, '\n'), 0o600)
}

func (f *Fake) recorded(h http.Header, body []byte, where string) any {
	v, problem := record.DecodedBody(h, body)
	if problem != "" {
		f.rec.Warn(f.service+" "+where, problem+", so it is recorded as sent")
	}
	return v
}

const unmatched = "unmatched_http_request"

func Unmatched(c record.Call) bool {
	reply, _ := c.Response.(map[string]any)
	return strings.HasPrefix(c.Service, "http.") && c.Status == http.StatusBadGateway && reply["error"] == unmatched
}
