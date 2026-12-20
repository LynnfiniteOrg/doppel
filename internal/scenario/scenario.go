package scenario

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type File struct {
	Version int    `json:"version"`
	Steps   []Step `json:"steps"`
}
type Step struct {
	RecordedBase string          `json:"recorded_base,omitempty"`
	Method       string          `json:"method"`
	Path         string          `json:"path"`
	Query        url.Values      `json:"query,omitempty"`
	Headers      http.Header     `json:"headers,omitempty"`
	Body         []byte          `json:"body,omitempty"`
	JSONBody     json.RawMessage `json:"json_body,omitempty"`
	Status       int             `json:"status"`
	ExpectJSON   bool            `json:"expect_json,omitempty"`
	Bindings     []Binding       `json:"bindings,omitempty"`
}

type Reference struct {
	Step    int    `json:"step"`
	Pointer string `json:"pointer"`
}

type Binding struct {
	Target  string    `json:"target"`
	Pointer string    `json:"pointer,omitempty"`
	Name    string    `json:"name,omitempty"`
	Index   int       `json:"index,omitempty"`
	Prefix  string    `json:"prefix,omitempty"`
	Suffix  string    `json:"suffix,omitempty"`
	Ref     Reference `json:"ref"`
}

type ExportResult struct {
	Steps    int      `json:"steps"`
	Bindings int      `json:"bindings"`
	Warnings []string `json:"warnings"`
}

type candidates struct {
	ref   Reference
	count int
}

func idField(name string) bool {
	name = strings.ToLower(name)
	return name == "id" || strings.HasSuffix(name, "_id") || name == "token" || strings.HasSuffix(name, "_token")
}
func scalar(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, x != ""
	case json.Number:
		return x.String(), true
	}
	return "", false
}
func decode(b []byte) (any, error) {
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("trailing JSON")
	}
	return v, nil
}
func escape(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1") }
func walk(v any, path string, visit func(string, string, any)) {
	switch v := v.(type) {
	case map[string]any:
		for _, n := range slices.Sorted(maps.Keys(v)) {
			p := path + "/" + escape(n)
			visit(p, n, v[n])
			walk(v[n], p, visit)
		}
	case []any:
		for i, x := range v {
			p := path + "/" + strconv.Itoa(i)
			visit(p, "", x)
			walk(x, p, visit)
		}
	}
}
func cleanHeaders(in http.Header) http.Header {
	out := in.Clone()
	if out == nil {
		out = http.Header{}
	}
	for _, v := range out.Values("Connection") {
		for _, n := range strings.Split(v, ",") {
			out.Del(strings.TrimSpace(n))
		}
	}
	for _, n := range []string{"Host", "Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authorization", "Proxy-Authenticate", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Content-Length", "Accept-Encoding", "Doppel-Service"} {
		out.Del(n)
	}
	return out
}

func hasContentType(headers http.Header) bool {
	for name := range headers {
		if strings.EqualFold(name, "Content-Type") {
			return true
		}
	}
	return false
}

func Export(calls []record.Call) (*File, ExportResult, error) {
	f := &File{Version: 1, Steps: []Step{}}
	result := ExportResult{Warnings: []string{}}
	byText := map[string]candidates{}
	byJSONValue := map[any]candidates{}
	managedCookies := map[string]bool{}
	for _, c := range calls {
		if c.Service != "app" || c.Kind != record.Response {
			continue
		}
		if c.Traffic == nil {
			return nil, result, fmt.Errorf("app recording has no wire traffic; record a new run or seed with this version of doppel")
		}
		t := c.Traffic
		q, err := url.ParseQuery(t.Query)
		if err != nil {
			return nil, result, err
		}
		s := Step{RecordedBase: t.ProxyURL, Method: c.Method, Path: t.Path, Query: q, Headers: cleanHeaders(t.Headers), Body: t.Body, Status: c.Status}

		cookieValues := s.Headers.Values("Cookie")
		s.Headers.Del("Cookie")
		for _, header := range cookieValues {
			keep := []string{}
			for _, part := range strings.Split(header, ";") {
				name, _, ok := strings.Cut(strings.TrimSpace(part), "=")
				if !ok || !managedCookies[name] {
					keep = append(keep, strings.TrimSpace(part))
				}
			}
			if len(keep) > 0 {
				s.Headers.Add("Cookie", strings.Join(keep, "; "))
			}
		}
		usedSources := map[string]Reference{}
		bind := func(value any, b Binding) {
			text, ok := scalar(value)
			if !ok {
				return
			}
			matches := byText[text]
			if b.Target == "json" {
				matches = byJSONValue[value]
			}
			if matches.count == 1 {
				usedSources[text] = matches.ref
				b.Ref = matches.ref
				s.Bindings = append(s.Bindings, b)
				result.Bindings++
			} else if matches.count > 1 {
				result.Warnings = append(result.Warnings, fmt.Sprintf("step %d %s %s: ambiguous ID %q left literal; add an explicit binding", len(f.Steps), b.Target, b.Pointer+b.Name, text))
			}
		}
		segments := strings.Split(s.Path, "/")
		for i, seg := range segments {
			if v, err := url.PathUnescape(seg); err == nil {
				bind(v, Binding{Target: "path", Index: i})
			}
		}
		for _, name := range slices.Sorted(maps.Keys(s.Query)) {
			for i, v := range s.Query[name] {
				bind(v, Binding{Target: "query", Name: name, Index: i})
			}
		}
		for _, name := range slices.Sorted(maps.Keys(s.Headers)) {
			for i, v := range s.Headers[name] {
				if strings.EqualFold(name, "Authorization") && strings.HasPrefix(v, "Bearer ") {
					bind(strings.TrimPrefix(v, "Bearer "), Binding{Target: "header", Name: name, Index: i, Prefix: "Bearer "})
				} else {
					bind(v, Binding{Target: "header", Name: name, Index: i})
				}
			}
		}
		if body, err := decode(s.Body); err == nil {
			walk(body, "", func(p, name string, v any) {
				if _, number := v.(json.Number); !number || idField(name) {
					bind(v, Binding{Target: "json", Pointer: p})
				}
			})
		} else if strings.HasPrefix(s.Headers.Get("Content-Type"), "application/x-www-form-urlencoded") {
			form, err := url.ParseQuery(string(s.Body))
			if err != nil {
				return nil, result, err
			}
			for _, name := range slices.Sorted(maps.Keys(form)) {
				for i, v := range form[name] {
					bind(v, Binding{Target: "form", Name: name, Index: i})
				}
			}
		}
		f.Steps = append(f.Steps, s)
		if body, err := decode(t.ResponseBody); err == nil {
			walk(body, "", func(p, name string, v any) {
				if !idField(name) {
					return
				}
				text, ok := scalar(v)
				if !ok {
					return
				}
				old := byText[text]

				_, numberErr := strconv.ParseFloat(text, 64)
				numericString := numberErr == nil || strings.Trim(text, "0123456789") == ""
				if used, ok := usedSources[text]; ok && !numericString && old.count == 1 && used == old.ref && p == used.Pointer {
					return
				}
				ref := Reference{len(f.Steps) - 1, p}
				byText[text] = candidates{ref, old.count + 1}
				byJSONValue[v] = candidates{ref, byJSONValue[v].count + 1}
			})
		}
		response := http.Response{Header: t.ResponseHeaders}
		for _, cookie := range response.Cookies() {
			managedCookies[cookie.Name] = true
		}
	}
	result.Steps = len(f.Steps)
	if result.Steps == 0 {
		return nil, result, fmt.Errorf("recording contains no app requests")
	}
	return f, result, f.Validate()
}

func (f *File) Validate() error {
	if f.Version != 1 || len(f.Steps) == 0 {
		return fmt.Errorf("scenario needs version 1 and at least one step")
	}
	for i, s := range f.Steps {
		u, err := url.Parse(s.Path)
		if err != nil || !strings.HasPrefix(s.Path, "/") || strings.HasPrefix(s.Path, "//") || u.IsAbs() || u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("step %d path must be an app-relative escaped path without query or fragment", i)
		}
		if s.Method == "" || s.Status < 100 || s.Status > 599 {
			return fmt.Errorf("step %d needs method and recorded HTTP status", i)
		}
		if s.JSONBody != nil {
			if s.Body != nil {
				return fmt.Errorf("step %d cannot set both body and json_body", i)
			}
			if !json.Valid(s.JSONBody) {
				return fmt.Errorf("step %d has an invalid json_body", i)
			}
		}
		for _, b := range s.Bindings {
			if b.Ref.Step < 0 || b.Ref.Step >= i || !strings.HasPrefix(b.Ref.Pointer, "/") {
				return fmt.Errorf("step %d reference must point into an earlier JSON response", i)
			}
			switch b.Target {
			case "path", "query", "header", "form":
				if b.Target == "form" && s.JSONBody != nil {
					return fmt.Errorf("step %d cannot bind form fields in json_body", i)
				}
				if b.Index < 0 {
					return fmt.Errorf("step %d negative binding index", i)
				}
			case "json":
				if !strings.HasPrefix(b.Pointer, "/") {
					return fmt.Errorf("step %d needs JSON target pointer", i)
				}
			default:
				return fmt.Errorf("step %d unknown binding target %q", i, b.Target)
			}
		}
	}
	return nil
}
func Load(path string) (*File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(f)
}

func Parse(r io.Reader) (*File, error) {
	var f File
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		return nil, err
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("trailing scenario JSON")
	}
	return &f, f.Validate()
}

func pointer(v any, path string) (any, error) {
	if path == "" {
		return v, nil
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for _, p := range parts {
		p = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
		switch x := v.(type) {
		case map[string]any:
			var ok bool
			v, ok = x[p]
			if !ok {
				return nil, fmt.Errorf("missing JSON pointer %s", path)
			}
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(x) {
				return nil, fmt.Errorf("invalid array pointer %s", path)
			}
			v = x[i]
		default:
			return nil, fmt.Errorf("missing JSON pointer %s", path)
		}
	}
	return v, nil
}
func setPointer(v any, path string, value any) error {
	split := strings.LastIndex(path, "/")
	parent, err := pointer(v, path[:split])
	if err != nil {
		return err
	}
	key := strings.ReplaceAll(strings.ReplaceAll(path[split+1:], "~1", "/"), "~0", "~")
	switch p := parent.(type) {
	case map[string]any:
		if _, ok := p[key]; !ok {
			return fmt.Errorf("missing target pointer %s", path)
		}
		p[key] = value
	case []any:
		i, err := strconv.Atoi(key)
		if err != nil || i < 0 || i >= len(p) {
			return fmt.Errorf("invalid target pointer %s", path)
		}
		p[i] = value
	default:
		return fmt.Errorf("missing target pointer %s", path)
	}
	return nil
}

func (f *File) Replay(ctx context.Context, base string, log io.Writer) error {
	if err := f.Validate(); err != nil {
		return err
	}
	baseURL, err := url.Parse(base)
	if err != nil || baseURL.Host == "" {
		return fmt.Errorf("invalid app proxy URL")
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Jar: appCookieJar{jar, strings.TrimSuffix(baseURL.Path, "/")}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	responses := make([]any, 0, len(f.Steps))
	for i, original := range f.Steps {
		s := original
		s.Headers = cleanHeaders(s.Headers)
		if s.JSONBody != nil {
			s.Body = s.JSONBody
			if !hasContentType(s.Headers) {
				s.Headers.Set("Content-Type", "application/json")
			}
		}
		rebindHeaders(s.Headers, s.RecordedBase, base)
		s.Query = cloneValues(s.Query)
		var body any
		hasJSON := false
		jsonChanged := false
		if v, err := decode(s.Body); err == nil {
			body = v
			hasJSON = true
		}
		form := url.Values{}
		formChanged := false
		segments := strings.Split(s.Path, "/")
		for _, b := range s.Bindings {
			value, err := pointer(responses[b.Ref.Step], b.Ref.Pointer)
			if err != nil {
				return fmt.Errorf("step %d: %w", i, err)
			}
			text, ok := scalar(value)
			if !ok {
				return fmt.Errorf("step %d reference is not a scalar ID", i)
			}
			text = b.Prefix + text + b.Suffix
			switch b.Target {
			case "json":
				jsonChanged = true
				if !hasJSON {
					return fmt.Errorf("step %d body is not JSON", i)
				}
				if err := setPointer(body, b.Pointer, value); err != nil {
					return err
				}
			case "path":
				if b.Index >= len(segments) {
					return fmt.Errorf("step %d path index out of range", i)
				}
				segments[b.Index] = url.PathEscape(text)
			case "query":
				if err := setValue(s.Query, b.Name, b.Index, text); err != nil {
					return err
				}
			case "header":
				if err := setValue(url.Values(s.Headers), b.Name, b.Index, text); err != nil {
					return err
				}
			case "form":
				if !formChanged {
					var err error
					form, err = url.ParseQuery(string(s.Body))
					if err != nil {
						return err
					}
					formChanged = true
				}
				if err := setValue(form, b.Name, b.Index, text); err != nil {
					return err
				}
			}
		}
		s.Path = strings.Join(segments, "/")
		if jsonChanged {
			s.Body, _ = json.Marshal(body)
		}
		if formChanged {
			s.Body = []byte(form.Encode())
		}
		target := strings.TrimSuffix(base, "/") + s.Path
		if len(s.Query) > 0 {
			target += "?" + s.Query.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, s.Method, target, bytes.NewReader(s.Body))
		if err != nil {
			return err
		}
		req.Header = s.Headers
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("step %d: %w", i, err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20+1))
		resp.Body.Close()
		if readErr != nil {
			return readErr
		}
		if len(raw) > 16<<20 {
			return fmt.Errorf("step %d response exceeds 16 MiB", i)
		}
		fmt.Fprintf(log, "step %d: %s %s -> %d (expected %d)\n", i, s.Method, s.Path, resp.StatusCode, s.Status)
		if resp.StatusCode != s.Status {
			return fmt.Errorf("step %d unexpected HTTP status", i)
		}
		value, err := decode(raw)
		if err != nil && s.ExpectJSON {
			return fmt.Errorf("step %d expected a JSON response: %w", i, err)
		}
		responses = append(responses, value)
	}
	return nil
}
func cloneValues(v url.Values) url.Values {
	out := url.Values{}
	for k, values := range v {
		out[k] = append([]string(nil), values...)
	}
	return out
}
func setValue(v url.Values, name string, index int, text string) error {
	if index < 0 || index >= len(v[name]) {
		return fmt.Errorf("binding value %s[%d] is absent", name, index)
	}
	v[name][index] = text
	return nil
}

type appCookieJar struct {
	jar    http.CookieJar
	prefix string
}

func (j appCookieJar) appURL(u *url.URL) *url.URL {
	v := *u
	v.Path = strings.TrimPrefix(v.Path, j.prefix)
	if v.Path == "" {
		v.Path = "/"
	}
	v.RawPath = ""
	return &v
}
func (j appCookieJar) Cookies(u *url.URL) []*http.Cookie       { return j.jar.Cookies(j.appURL(u)) }
func (j appCookieJar) SetCookies(u *url.URL, c []*http.Cookie) { j.jar.SetCookies(j.appURL(u), c) }

func rebindHeaders(headers http.Header, recorded, current string) {
	old, err := url.Parse(recorded)
	if err != nil || old.Host == "" {
		return
	}
	live, err := url.Parse(current)
	if err != nil {
		return
	}
	for _, name := range []string{"Origin", "Referer"} {
		for i, value := range headers[name] {
			u, err := url.Parse(value)
			if err != nil || !strings.EqualFold(u.Scheme, old.Scheme) || !strings.EqualFold(u.Host, old.Host) {
				continue
			}
			u.Scheme = live.Scheme
			u.Host = live.Host
			if name == "Referer" && old.Path != "" && (u.Path == old.Path || strings.HasPrefix(u.Path, strings.TrimSuffix(old.Path, "/")+"/")) {
				u.Path = strings.TrimSuffix(live.Path, "/") + strings.TrimPrefix(u.Path, strings.TrimSuffix(old.Path, "/"))
				u.RawPath = ""
			}
			headers[name][i] = u.String()
		}
	}
}
