package paypal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const service = "paypal"

const StableURL = "http://doppel-fake-paypal"

type Fake struct {
	mu       sync.Mutex
	file     string
	cfg      *Config
	data     data
	clock    func() time.Time
	rec      *record.Recorder
	act      *record.Activity
	recorded chan struct{}
	hooks    *webhook.Queue
	base     string
	appMu    sync.Mutex
	appBase  string
	client   *http.Client
	requests map[string]*idempotent
}

type data struct {
	Counters       map[string]int           `json:"counters"`
	Tokens         map[string]string        `json:"tokens"`
	Orders         map[string]object        `json:"orders"`
	Captures       map[string]object        `json:"captures"`
	Authorizations map[string]object        `json:"authorizations"`
	Refunds        map[string]object        `json:"refunds"`
	Webhooks       []object                 `json:"webhooks"`
	Events         map[string]object        `json:"events"`
	Transmissions  map[string]*transmission `json:"transmissions"`
}

type object = map[string]any

func New(file string, cfg *Config, clock func() time.Time, rec *record.Recorder, act *record.Activity, hooks *webhook.Queue) (*Fake, error) {
	f := &Fake{file: file, cfg: cfg, clock: func() time.Time { return clock().UTC() }, rec: rec, act: act, hooks: hooks,
		client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		data: data{Counters: map[string]int{}, Tokens: map[string]string{}, Orders: map[string]object{},
			Captures: map[string]object{}, Authorizations: map[string]object{}, Refunds: map[string]object{},
			Events: map[string]object{}, Transmissions: map[string]*transmission{}}}
	if b, err := os.ReadFile(file); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&f.data); err != nil {
			return nil, fmt.Errorf("paypal fake state: %w", err)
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

func (f *Fake) baseURL() string {
	if f.base == "" {
		return StableURL
	}
	return f.base
}

func (f *Fake) SetApp(url string, transport http.RoundTripper) {
	f.appMu.Lock()
	f.appBase = strings.TrimSuffix(url, "/")
	f.client.Transport = transport
	f.appMu.Unlock()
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

func (f *Fake) newID(kind string) string {
	f.data.Counters[kind]++
	n := f.data.Counters[kind]
	switch kind {
	case "token":
		return fmt.Sprintf("A21AADOPPEL%021d", n)
	case "event":
		return fmt.Sprintf("WH-DOPPEL%010d-%017d", n, n)
	case "transmission":
		return fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
	}
	return fmt.Sprintf("%sDOPPEL%010d", strings.ToUpper(kind[:1]), n)
}

func (f *Fake) now() string { return f.clock().Format(time.RFC3339) }

func (f *Fake) apiHost() string {
	if f.cfg.Environment == "live" {
		return "https://api.paypal.com"
	}
	return "https://api.sandbox.paypal.com"
}

type reply struct {
	status      int
	body        any
	raw         []byte
	contentType string
	location    string
	header      http.Header
	stray       bool
}

type apiError struct {
	status int
	body   object
}

var messages = map[string]string{
	"INVALID_REQUEST":        "Request is not well-formed, syntactically incorrect, or violates schema.",
	"AUTHENTICATION_FAILURE": "Authentication failed due to invalid authentication credentials or a missing Authorization header.",
	"RESOURCE_NOT_FOUND":     "The specified resource does not exist.",
	"UNPROCESSABLE_ENTITY":   "The requested action could not be performed, semantically incorrect, or failed business validation.",
	"NOT_AUTHORIZED":         "Authorization failed due to insufficient permissions.",
}

const debugID = "d0ppe1f4ked3b9"

func failure(status int, name string, detail object) *apiError {
	body := object{"name": name, "message": messages[name], "debug_id": debugID}
	if detail != nil {
		body["details"] = []any{detail}
		if issue, _ := detail["issue"].(string); issue != "" {
			body["links"] = []any{object{"href": "https://developer.paypal.com/docs/api/orders/v2/#error-" + issue, "rel": "information_link", "method": "GET"}}
		}
	}
	return &apiError{status: status, body: body}
}

func detail(field, location, issue, description string) object {
	d := object{"issue": issue, "description": description}
	if field != "" {
		d["field"] = field
	}
	if location != "" {
		d["location"] = location
	}
	return d
}

func unprocessable(issue, description string) *apiError {
	return failure(422, "UNPROCESSABLE_ENTITY", detail("", "", issue, description))
}

func badRequest(field, issue, description string) *apiError {
	return failure(400, "INVALID_REQUEST", detail(field, "body", issue, description))
}

func missingField(field string) *apiError {
	return badRequest(field, "MISSING_REQUIRED_PARAMETER", "A required field / parameter is missing.")
}

func invalidValue(field string, value any) *apiError {
	e := badRequest(field, "INVALID_PARAMETER_VALUE", "The value of a field is invalid.")
	e.body["details"].([]any)[0].(object)["value"] = fmt.Sprint(value)
	return e
}

func unsupported(field, what string) *apiError {
	return badRequest(field, "NOT_SUPPORTED_BY_DOPPEL", "doppel's fake PayPal does not support "+what)
}

func notFound() *apiError {
	return failure(404, "RESOURCE_NOT_FOUND", detail("", "path", "INVALID_RESOURCE_ID",
		"Specified resource ID does not exist. Please check the resource ID and try again."))
}

func routeMissing(method, path string) *apiError {
	return &apiError{status: 404, body: object{"name": "RESOURCE_NOT_FOUND", "debug_id": debugID,
		"message": fmt.Sprintf("doppel's fake PayPal does not support %s %s", method, path)}}
}

func (e *apiError) reply() reply { return reply{status: e.status, body: e.body} }

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if hostedPage(r) {
		defer fake.Direct(f.act, f.hooks)()
	}
	f.act.Begin()
	defer f.act.End()
	recorded := make(chan struct{})
	defer close(recorded)
	raw, _ := io.ReadAll(r.Body)
	call := record.Call{Service: service, Kind: record.Request, Method: r.Method, Path: r.URL.Path}
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	if len(raw) > 0 {
		call.Request = record.Body(r.Header.Get("Content-Type"), raw)
	}
	headers := map[string]any{}
	for _, h := range []string{"PayPal-Request-Id", "PayPal-Mock-Response", "Prefer"} {
		if v := r.Header.Get(h); v != "" {
			headers[h] = v
		}
	}
	if len(headers) > 0 {
		call.Headers = headers
	}
	f.mu.Lock()
	f.recorded = recorded
	rep := f.serve(r, raw)
	f.mu.Unlock()
	for k, v := range rep.header {
		w.Header()[k] = v
	}
	w.Header().Set("Paypal-Debug-Id", debugID)
	call.Status = rep.status
	switch {
	case rep.location != "":
		w.Header().Set("Location", rep.location)
		w.WriteHeader(rep.status)
		call.Response = object{"location": rep.location}
	case rep.raw != nil:
		w.Header().Set("Content-Type", rep.contentType)
		w.WriteHeader(rep.status)
		w.Write(rep.raw)
		call.Response = record.Body(rep.contentType, rep.raw)
	case rep.body != nil:
		b, _ := json.Marshal(rep.body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rep.status)
		w.Write(b)
		call.Response = record.Body("application/json", b)
	default:
		w.WriteHeader(rep.status)
	}
	if rep.stray {
		f.rec.AddStray(call)
	} else {
		f.rec.Add(call)
	}
}

func hostedPage(r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	return (path == "/checkoutnow" || path == "/checkoutnow/cancel") && !realHost(r)
}

func realHost(r *http.Request) bool {
	return strings.HasSuffix(fake.RequestHost(r), "paypal.com")
}

func (f *Fake) serve(r *http.Request, raw []byte) reply {
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch {
	case hostedPage(r):
		return f.hosted(r, path == "/checkoutnow/cancel")
	case strings.HasPrefix(path, "/v1/notifications/certs/"):
		return f.certificate(r, strings.TrimPrefix(path, "/v1/notifications/certs/"))
	case path == "/v1/oauth2/token":
		return f.token(r, raw)
	}
	client, rep := f.authenticate(r)
	if client == "" {
		return rep
	}
	return f.api(r, path, raw)
}

func (f *Fake) authenticate(r *http.Request) (client string, rep reply) {
	auth := r.Header.Get("Authorization")
	fail := failure(401, "AUTHENTICATION_FAILURE", nil).reply()
	fail.body.(object)["links"] = []any{object{"href": "https://developer.paypal.com/docs/api/overview/#error", "rel": "information_link"}}
	if auth == "" {
		fail.stray = true
		return "", fail
	}
	if token, ok := strings.CutPrefix(auth, "Bearer "); ok {
		if client, ok := f.data.Tokens[strings.TrimSpace(token)]; ok {
			return client, reply{}
		}
		return "", fail
	}
	if id, secret, ok := r.BasicAuth(); ok && f.credentialsOK(id, secret) {
		return id, reply{}
	}
	return "", fail
}

func (f *Fake) credentialsOK(id, secret string) bool {
	if id == "" || secret == "" {
		return false
	}
	return f.cfg.ClientID == "" || (id == f.cfg.ClientID && secret == f.cfg.ClientSecret)
}

func (f *Fake) token(r *http.Request, raw []byte) reply {
	oauth := func(status int, code, description string) reply {
		return reply{status: status, body: object{"error": code, "error_description": description}}
	}
	if r.Method != "POST" {
		return routeMissing(r.Method, r.URL.Path).reply()
	}
	id, secret, ok := r.BasicAuth()
	if !ok {
		rep := oauth(401, "invalid_client", "Client Authentication failed")
		rep.stray = r.Header.Get("Authorization") == ""
		return rep
	}
	if !f.credentialsOK(id, secret) {
		return oauth(401, "invalid_client", "Client Authentication failed")
	}
	form, _ := record.Body(r.Header.Get("Content-Type"), raw).(map[string]any)
	grant, _ := form["grant_type"].(string)
	switch grant {
	case "client_credentials":
	case "":
		return oauth(400, "unsupported_grant_type", "Grant Type is NULL")
	default:
		return oauth(400, "unsupported_grant_type", "doppel's fake PayPal supports only grant_type=client_credentials, not "+grant)
	}
	token := f.newID("token")
	f.data.Tokens[token] = id
	return reply{status: 200, body: object{
		"scope":        "https://uri.paypal.com/services/payments/payment/authcapture https://uri.paypal.com/services/payments/refund https://uri.paypal.com/services/applications/webhooks openid",
		"access_token": token,
		"token_type":   "Bearer",
		"app_id":       "APP-DOPPEL0000000001",
		"expires_in":   32400,
		"nonce":        f.now() + base64.RawURLEncoding.EncodeToString([]byte(token))[:16],
	}}
}

func (f *Fake) api(r *http.Request, path string, raw []byte) reply {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	method := r.Method
	if len(parts) < 3 {
		return routeMissing(method, path).reply()
	}
	if len(r.URL.Query()) > 0 && !(len(parts) == 3 && parts[2] == "webhooks" && method == "GET") {
		return unsupported("", fmt.Sprintf("query parameters on %s %s", method, path)).reply()
	}
	var body any
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			return failure(400, "INVALID_REQUEST", detail("", "body", "MALFORMED_REQUEST_JSON", "The request JSON is not well formed.")).reply()
		}
	}
	prefix := parts[0] + "/" + parts[1]
	switch prefix {
	case "v2/checkout", "v2/payments":
		if mock := r.Header.Get("PayPal-Mock-Response"); mock != "" {
			if err := mockResponse(mock); err != nil {
				return err.reply()
			}
		}
		return f.idempotently(r, raw, func() reply { return f.payments(method, parts, body, r.Header.Get("Prefer")) })
	case "v1/notifications":
		return f.notifications(r, method, parts[2:], body)
	}
	return routeMissing(method, path).reply()
}

func (f *Fake) payments(method string, parts []string, body any, prefer string) reply {
	full := strings.Contains(prefer, "return=representation")
	path := "/" + strings.Join(parts, "/")
	rest := parts[2:]
	var (
		status = 200
		obj    object
		err    *apiError
	)
	switch {
	case parts[1] == "checkout" && rest[0] == "orders" && len(rest) == 1 && method == "POST":
		status = 201
		obj, err = f.createOrder(body, full)
	case parts[1] == "checkout" && rest[0] == "orders" && len(rest) == 2 && method == "GET":
		obj, err = f.getOrder(rest[1])
	case parts[1] == "checkout" && rest[0] == "orders" && len(rest) == 2 && method == "PATCH":
		if err = f.patchOrder(rest[1], body); err == nil {
			return reply{status: 204}
		}
	case parts[1] == "checkout" && rest[0] == "orders" && len(rest) == 3 && rest[2] == "capture" && method == "POST":
		status = 201
		obj, err = f.completeOrder(rest[1], "CAPTURE", body, full)
	case parts[1] == "checkout" && rest[0] == "orders" && len(rest) == 3 && rest[2] == "authorize" && method == "POST":
		status = 201
		obj, err = f.completeOrder(rest[1], "AUTHORIZE", body, full)
	case parts[1] == "payments" && rest[0] == "captures" && len(rest) == 2 && method == "GET":
		obj, err = f.getPayment("capture", rest[1])
	case parts[1] == "payments" && rest[0] == "captures" && len(rest) == 3 && rest[2] == "refund" && method == "POST":
		status = 201
		obj, err = f.refund(rest[1], body, full)
	case parts[1] == "payments" && rest[0] == "refunds" && len(rest) == 2 && method == "GET":
		obj, err = f.getPayment("refund", rest[1])
	case parts[1] == "payments" && rest[0] == "authorizations" && len(rest) == 2 && method == "GET":
		obj, err = f.getPayment("authorization", rest[1])
	case parts[1] == "payments" && rest[0] == "authorizations" && len(rest) == 3 && rest[2] == "capture" && method == "POST":
		status = 201
		obj, err = f.captureAuthorization(rest[1], body, full)
	case parts[1] == "payments" && rest[0] == "authorizations" && len(rest) == 3 && rest[2] == "void" && method == "POST":
		obj, err = f.voidAuthorization(rest[1], body, full)
		if err == nil && obj == nil {
			return reply{status: 204}
		}
	default:
		err = routeMissing(method, path)
	}
	if err != nil {
		return err.reply()
	}
	return reply{status: status, body: obj}
}
