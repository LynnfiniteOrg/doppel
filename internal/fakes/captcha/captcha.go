package captcha

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	TokenInvalid  = "doppel-invalid"
	TokenExpired  = "doppel-expired"
	TokenUsed     = "doppel-used"
	TokenLowScore = "doppel-low-score"
	SecretInvalid = "doppel-invalid-secret"
)

const (
	turnstilePass  = "1x0000000000000000000000000000000AA"
	turnstileFail  = "2x0000000000000000000000000000000AA"
	turnstileSpent = "3x0000000000000000000000000000000AA"
)

const (
	Score    = 0.9
	LowScore = 0.1
)

type Fake struct {
	cfg   *Config
	clock func() time.Time
	rec   *record.Recorder
	act   *record.Activity
}

func New(cfg *Config, clock func() time.Time, rec *record.Recorder, act *record.Activity) *Fake {
	return &Fake{cfg: cfg, clock: clock, rec: rec, act: act}
}

type provider struct {
	name      string
	params    []string
	json      bool
	multipart bool
	query     bool
}

var realHosts = map[string]string{
	"challenges.cloudflare.com": "turnstile",
	"www.google.com":            "recaptcha", "www.recaptcha.net": "recaptcha",
	"api.hcaptcha.com": "hcaptcha", "hcaptcha.com": "hcaptcha",
}

var providers = map[string]provider{
	"/turnstile/v0/siteverify":  {name: "turnstile", params: []string{"secret", "response", "remoteip", "idempotency_key"}, json: true, multipart: true},
	"/recaptcha/api/siteverify": {name: "recaptcha", params: []string{"secret", "response", "remoteip"}, query: true},
	"/siteverify":               {name: "hcaptcha", params: []string{"secret", "response", "remoteip", "sitekey"}},
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.act.Begin()
	defer f.act.End()
	raw, _ := io.ReadAll(r.Body)
	call := record.Call{Service: "captcha", Kind: record.Request, Method: r.Method, Path: r.URL.Path}
	p, known := providers[r.URL.Path]
	if owner, real := realHosts[fake.RequestHost(r)]; real && owner != p.name {
		known = false
	}
	params, bad := f.params(p, r, raw)

	call.Request = recorded(r.Header.Get("Content-Type"), raw)
	if r.URL.RawQuery != "" {
		q := r.URL.Query()
		q.Del("secret")
		call.Query = record.Form(q)
	}

	var status int
	var body object
	switch {
	case !known:
		status, body = 404, object{"success": false, "error-codes": []string{"doppel's fake CAPTCHA does not serve " + r.URL.Path}}
	case r.Method != "POST" && !(p.query && r.Method == "GET"):
		status, body = 405, failure(p, "bad-request")
		w.Header().Set("Allow", "POST")
	case bad != "":
		w.Header().Set("Doppel-Error", bad)
		status, body = 400, failure(p, "bad-request")
	default:
		status, body = 200, f.verify(p, params)
	}
	out, _ := json.Marshal(body)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Doppel-Service", "fake captcha")
	w.WriteHeader(status)
	w.Write(out)
	call.Status = status
	call.Response = record.Body("application/json", out)
	if params.Get("secret") == "" && params.Get("response") == "" {
		f.rec.AddStray(call)
		return
	}
	f.rec.Add(call)
}

type object = map[string]any

func recorded(contentType string, raw []byte) any {
	body := record.Body(contentType, raw)
	if media, params, _ := mime.ParseMediaType(contentType); media == "multipart/form-data" && len(raw) > 0 {
		form, bad := formData(raw, params["boundary"])
		if bad != "" {
			return "multipart/form-data: " + bad
		}
		body = record.Form(form)
	}
	if m, ok := body.(map[string]any); ok {
		delete(m, "secret")
	}
	return body
}

func formData(raw []byte, boundary string) (url.Values, string) {
	const unreadable = "the body is not multipart form data"
	if boundary == "" {
		return nil, unreadable
	}
	values := url.Values{}
	for parts := multipart.NewReader(bytes.NewReader(raw), boundary); ; {
		part, err := parts.NextPart()
		if err == io.EOF {
			return values, ""
		}
		if err != nil {
			return nil, unreadable
		}
		value, err := io.ReadAll(part)
		name := part.FormName()
		switch {
		case err != nil || name == "":
			return nil, unreadable
		case part.FileName() != "":
			return nil, name + " is a file, not a string"
		}
		values.Add(name, string(value))
	}
}

func (f *Fake) params(p provider, r *http.Request, raw []byte) (url.Values, string) {
	values := url.Values{}
	if p.query {
		for k, v := range r.URL.Query() {
			values[k] = v
		}
	}
	media, mediaParams, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch {
	case len(bytes.TrimSpace(raw)) == 0:
	case media == "application/json" && p.json:
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return values, "the body is not a JSON object"
		}
		for k, v := range m {
			s, ok := v.(string)
			if !ok {
				return values, k + " is not a string"
			}
			values.Set(k, s)
		}
	case media == "multipart/form-data" && p.multipart:
		form, bad := formData(raw, mediaParams["boundary"])
		if bad != "" {
			return values, bad
		}
		values = form
	case media == "application/x-www-form-urlencoded" || media == "":
		form, err := url.ParseQuery(string(raw))
		if err != nil {
			return values, "the body is not form-encoded"
		}
		for k, v := range form {
			values[k] = append(values[k], v...)
		}
	default:
		return values, "doppel's fake " + p.name + " does not accept Content-Type " + media
	}
	var unknown []string
	for k := range values {
		if !slices.Contains(p.params, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return values, "doppel's fake " + p.name + " does not know the parameter " + strings.Join(unknown, ", ")
	}
	return values, ""
}

func failure(p provider, codes ...string) object {
	out := object{"success": false, "error-codes": codes}
	if p.name == "turnstile" {
		out["messages"] = []string{}
	}
	return out
}

func (f *Fake) verify(p provider, params url.Values) object {
	secret, token := params.Get("secret"), params.Get("response")
	var missing []string
	if secret == "" {
		missing = append(missing, "missing-input-secret")
	}
	if token == "" {
		missing = append(missing, "missing-input-response")
	}
	if len(missing) > 0 {
		return failure(p, missing...)
	}
	if secret == SecretInvalid {
		return failure(p, "invalid-input-secret")
	}
	name, opts := token, url.Values{}
	if i := strings.IndexByte(token, '?'); i >= 0 {
		name = token[:i]
		opts, _ = url.ParseQuery(token[i+1:])
	}
	if p.name == "turnstile" {
		switch {
		case secret == turnstileFail:
			name = TokenInvalid
		case secret == turnstileSpent:
			name = TokenUsed
		case secret == turnstilePass:
			name = ""
		case len(token) > 2048:
			name = TokenInvalid
		}
	}
	switch name {
	case TokenInvalid:
		return failure(p, "invalid-input-response")
	case TokenExpired:
		if p.name == "hcaptcha" {
			return failure(p, "expired-input-response")
		}
		return failure(p, "timeout-or-duplicate")
	case TokenUsed:
		if p.name == "hcaptcha" {
			return failure(p, "already-seen-response")
		}
		return failure(p, "timeout-or-duplicate")
	}
	ts := f.clock().UTC().Format(time.RFC3339)
	switch p.name {
	case "turnstile":
		return object{
			"success": true, "error-codes": []string{}, "messages": []string{},
			"challenge_ts": f.clock().UTC().Format("2006-01-02T15:04:05.000Z"), "hostname": f.cfg.Hostname,
			"action": opts.Get("action"), "cdata": opts.Get("cdata"), "metadata": object{"interactive": false},
		}
	case "recaptcha":
		out := object{"success": true, "challenge_ts": ts, "hostname": f.cfg.Hostname}
		if f.cfg.Recaptcha == "v3" {
			out["action"] = opts.Get("action")
			out["score"] = Score
			if name == TokenLowScore {
				out["score"] = LowScore
			}
		}
		return out
	default:
		return object{"success": true, "challenge_ts": ts, "hostname": f.cfg.Hostname, "credit": false}
	}
}
