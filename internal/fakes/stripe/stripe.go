package stripe

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const WebhookSecret = "whsec_doppel_fake_stripe_signing_secret"

type Fake struct {
	mu               sync.Mutex
	file             string
	data             data
	customersByEmail map[string][]object
	clock            func() time.Time
	rec              *record.Recorder
	act              *record.Activity
	hooks            *webhook.Queue
	recorded         chan struct{}
	webhook          string
	appBase          string
	webhookMu        sync.Mutex
	client           *http.Client
	base             string
	idempotent       map[string]*idempotentResult
	conn             connectRequest
	connectWebhook   string
	versions         versioning
	index            *readIndex
}

type data struct {
	Counters    map[string]int            `json:"counters"`
	Objects     map[string]map[string]any `json:"objects"`
	APIVersion  string                    `json:"api_version,omitempty"`
	APIVersions []string                  `json:"api_versions,omitempty"`
}

type object = map[string]any

func New(file string, clock func() time.Time, rec *record.Recorder, act *record.Activity, hooks *webhook.Queue) (*Fake, error) {
	f := &Fake{
		file:   file,
		data:   data{Counters: map[string]int{}, Objects: map[string]map[string]any{}},
		clock:  clock,
		rec:    rec,
		act:    act,
		hooks:  hooks,
		client: &http.Client{Timeout: 30 * time.Second},
	}
	if b, err := os.ReadFile(file); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&f.data); err != nil {
			return nil, fmt.Errorf("stripe fake state: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	f.loadVersions()
	return f, nil
}

func (f *Fake) SetWebhookURL(url string, transport http.RoundTripper) {
	f.webhookMu.Lock()
	f.webhook = url
	f.appBase = webhookOrigin(url)
	f.client.Transport = transport
	f.webhookMu.Unlock()
}

func (f *Fake) SetBaseURL(url string) {
	f.mu.Lock()
	f.base = strings.TrimSuffix(url, "/")
	f.mu.Unlock()
}

func (f *Fake) baseURL() string {
	if f.base == "" {
		return "http://doppel-fake-stripe"
	}
	return f.base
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

func writeJSON(w http.ResponseWriter, status int, v any) []byte {
	body, _ := json.Marshal(v)
	writeBody(w, status, body)
	return body
}

func writeBody(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Request-Id", "req_doppel")
	w.Header().Set("Doppel-Service", "fake stripe")
	w.WriteHeader(status)
	w.Write(body)
}

type apiError struct {
	status int
	body   object
}

func fail(status int, typ, code, param, message string) *apiError {
	e := object{"type": typ, "message": message}
	if code != "" {
		e["code"] = code
	}
	if param != "" {
		e["param"] = param
	}
	return &apiError{status: status, body: object{"error": e}}
}

func invalid(param, message string) *apiError {
	return fail(400, "invalid_request_error", "parameter_missing", param, message)
}

func missing(kind, id string) *apiError {
	return fail(404, "invalid_request_error", "resource_missing", "id", fmt.Sprintf("No such %s: '%s'", kind, id))
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := hostedPage(r.URL.Path); ok {
		defer fake.Direct(f.act, f.hooks)()
	} else if _, _, ok := connectPage(r.URL.Path); ok {
		defer fake.Direct(f.act, f.hooks)()
	}
	f.act.Begin()
	defer f.act.End()
	recorded := make(chan struct{})
	defer close(recorded)
	if f.serveWrongHost(w, r) || f.serveHosted(w, r, recorded) || f.serveConnectPage(w, r, recorded) {
		return
	}
	raw, _ := io.ReadAll(r.Body)
	reqBody := record.Body(r.Header.Get("Content-Type"), raw)
	params, _ := copyValue(reqBody).(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	var query any
	if len(r.URL.RawQuery) > 0 {
		query = record.Form(r.URL.Query())
	}
	call := record.Call{Service: "stripe", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Query: query, Request: reqBody}
	call.NoteIdempotencyKey(r.Header)
	if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "Bearer ") && !strings.HasPrefix(auth, "Basic ") {
		call.Status = 401
		writeJSON(w, 401, object{"error": object{"type": "invalid_request_error", "message": "You did not provide an API key."}})
		f.rec.AddStray(call)
		return
	}
	if q, ok := query.(map[string]any); ok && (r.Method == "GET" || r.Method == "DELETE") {
		for k, v := range q {
			params[k] = copyValue(v)
		}
	}
	key := ""
	if r.Method == "POST" {
		key = r.Header.Get("Idempotency-Key")
	}
	f.mu.Lock()
	f.recorded = recorded
	version, warnings, refused := f.requestVersion(r.Header.Get("Stripe-Version"))
	if refused != nil {
		f.recorded = nil
		f.mu.Unlock()
		call.Status = refused.status
		call.Response = record.Body("application/json", writeJSON(w, refused.status, refused.body))
		f.rec.Add(call)
		return
	}
	endRequest := f.beginRequest(version, strings.TrimSpace(r.Header.Get("Stripe-Version")) != "")
	acting, status, body, newest, replayed := f.answerAs(r.Header.Get("Stripe-Account"), r.Header.Get("Authorization"), r.Method, r.URL.Path, params, key)
	endRequest()
	warnings = append(warnings, f.takeNotes()...)
	f.recorded = nil
	f.mu.Unlock()
	if acting != "" {
		w.Header().Set("Stripe-Account", acting)
		call.Headers = map[string]any{"stripe-account": acting}
	}
	if key != "" {
		w.Header().Set("Idempotency-Key", key)
	}
	if replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	writeBody(w, status, body)
	call.Status = status
	call.Response = record.HideIdempotencyKey(record.Body("application/json", body))
	f.noteOnCall(&call, version, warnings, newest)
	f.rec.Add(call)
}

func (f *Fake) route(method, path string, p map[string]any) (object, *apiError) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 || parts[0] != "v1" {
		return nil, unsupported(method, path)
	}
	resource, rest := parts[1], parts[2:]
	if len(rest) == 1 && rest[0] == "search" {
		if resource == "customers" && method == "GET" {
			return f.searchCustomers(p)
		}
		return nil, unsupported(method, path)
	}
	switch {
	case resource == "customers" && len(rest) == 0 && method == "POST":
		return f.createCustomer(p), nil
	case resource == "customers" && len(rest) == 1 && method == "GET":
		if err := check(p, retrieveParams); err != nil {
			return nil, err
		}
		return f.get("cus", "customer", rest[0])
	case resource == "payment_intents" && len(rest) == 0 && method == "POST":
		return f.requestIntent(p)
	case resource == "payment_intents" && len(rest) == 1 && method == "GET":
		if err := check(p, retrieveParams); err != nil {
			return nil, err
		}
		return f.get("pi", "payment_intent", rest[0])
	case resource == "payment_intents" && len(rest) == 1 && method == "POST":
		return f.updateIntent(rest[0], p)
	case resource == "payment_intents" && len(rest) == 2 && rest[1] == "confirm" && method == "POST":
		return f.requestConfirmation(rest[0], p)
	case resource == "payment_intents" && len(rest) == 2 && rest[1] == "cancel" && method == "POST":
		return f.requestCancellation(rest[0], p)
	case resource == "payment_intents" && len(rest) == 2 && rest[1] == "capture" && method == "POST":
		return f.captureIntent(rest[0], p)
	case resource == "charges" && len(rest) == 1 && method == "GET":
		if err := check(p, retrieveParams); err != nil {
			return nil, err
		}
		return f.get("ch", "charge", rest[0])
	case resource == "refunds" && len(rest) == 0 && method == "POST":
		return f.createRefund(p)
	case resource == "refunds" && len(rest) == 1 && method == "GET":
		if err := check(p, retrieveParams); err != nil {
			return nil, err
		}
		return f.get("re", "refund", rest[0])
	}
	if obj, err, ok := f.routeConnect(method, parts[1:], p); ok {
		return obj, err
	}
	if obj, err, ok := f.routeExtra(method, parts[1:], p); ok {
		return obj, err
	}
	if obj, err, ok := f.routeBilling(method, parts[1:], p); ok {
		return obj, err
	}
	return nil, unsupported(method, path)
}

func unsupported(method, path string) *apiError {
	return fail(404, "invalid_request_error", "", "", fmt.Sprintf("doppel's fake Stripe does not support %s %s", method, path))
}

func (f *Fake) newID(prefix string) string {
	f.data.Counters[prefix]++
	id := fmt.Sprintf("%s_doppel%014d", prefix, f.data.Counters[prefix])
	if f.versions.request.asked != "" {
		f.versions.created = append(f.versions.created, id)
	}
	return id
}

func (f *Fake) now() int64 { return f.clock().Unix() }

func (f *Fake) get(prefix, kind, id string) (object, *apiError) {
	obj, ok := f.data.Objects[id]
	if !ok || !strings.HasPrefix(id, prefix+"_") || !f.visible(obj) {
		return nil, missing(kind, id)
	}
	return obj, nil
}

func str(p map[string]any, key string) string {
	s, _ := p[key].(string)
	return s
}

func integer(v any) (int64, bool) {
	switch v := v.(type) {
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case int64:
		return v, true
	case int:
		return int64(v), true
	case float64:
		return int64(v), true
	}
	return 0, false
}

func metadata(p map[string]any) object {
	if m, ok := p["metadata"].(map[string]any); ok {
		return m
	}
	return object{}
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (f *Fake) createCustomer(p map[string]any) object {
	c := object{
		"id": f.newID("cus"), "object": "customer", "created": f.now(), "livemode": false,
		"email": nullable(str(p, "email")), "name": nullable(str(p, "name")),
		"description": nullable(str(p, "description")), "metadata": metadata(p),
	}
	f.data.Objects[c["id"].(string)] = c
	if f.customersByEmail != nil {
		f.indexCustomer(c)
	}
	return c
}

func (f *Fake) createIntent(p map[string]any) (object, *apiError) {
	amount, ok := integer(p["amount"])
	if !ok || amount < 1 {
		return nil, invalid("amount", "Missing required param: amount.")
	}
	currency := strings.ToLower(str(p, "currency"))
	if currency == "" {
		return nil, invalid("currency", "Missing required param: currency.")
	}
	connect, apiErr := f.intentConnect(p, "", amount)
	if apiErr != nil {
		return nil, apiErr
	}
	options, apiErr := paymentOptions(p)
	if apiErr != nil {
		return nil, apiErr
	}
	pm := str(p, "payment_method")
	if pm != "" {
		if _, _, err := f.cardFor(pm, "payment_method"); err != nil {
			return nil, err
		}
	}
	id := f.newID("pi")
	pi := object{
		"id": id, "object": "payment_intent", "amount": amount, "amount_capturable": int64(0), "amount_received": int64(0),
		"currency": currency, "status": "requires_payment_method", "client_secret": id + "_secret_doppel",
		"metadata": metadata(p), "payment_method": nil, "latest_charge": nil, "created": f.now(),
		"livemode": false, "customer": nullable(str(p, "customer")), "description": nullable(str(p, "description")),
		"capture_method": "automatic_async", "confirmation_method": "automatic",
		"payment_method_types": []any{"card"}, "last_payment_error": nil, "next_action": nil,
	}
	if !f.since(v2024Apr) {
		pi["capture_method"] = "automatic"
	}
	if automatic := mapParam(p, "automatic_payment_methods"); automatic["enabled"] == true {
		pi["automatic_payment_methods"] = automatic
	}
	if v, ok := p[mayRedirectKey]; ok {
		pi[mayRedirectKey] = v
	}
	if pm != "" {
		pi["payment_method"] = pm
		pi["status"] = "requires_confirmation"
	}
	for _, values := range []object{connect, options} {
		for k, v := range values {
			pi[k] = v
		}
	}
	f.data.Objects[id] = pi
	if str(p, "confirm") == "true" {
		attempt := map[string]any{}
		for _, k := range []string{"off_session", "error_on_requires_action"} {
			if v, ok := p[k]; ok {
				attempt[k] = v
			}
		}
		return f.confirmIntent(id, attempt)
	}
	return pi, nil
}

func (f *Fake) updateIntent(id string, p map[string]any) (object, *apiError) {
	pi, err := f.get("pi", "payment_intent", id)
	if err != nil {
		return nil, err
	}
	if err := updateIntentConnect(p); err != nil {
		return nil, err
	}
	options, err := paymentOptions(p)
	if err != nil {
		return nil, err
	}
	if choosesMethods(p) && !unconfirmed(pi) {
		return nil, intentState(pi, "updated")
	}
	if len(options) > 0 && !unconfirmed(pi) {
		return nil, intentState(pi, "updated")
	}
	if p["amount"] != nil && pi["status"] == "requires_capture" {
		return nil, intentState(pi, "updated")
	}
	if pm := str(p, "payment_method"); pm != "" {
		if !unconfirmed(pi) {
			return nil, intentState(pi, "updated")
		}
		if _, _, err := f.cardFor(pm, "payment_method"); err != nil {
			return nil, err
		}
		pi["payment_method"], pi["status"], pi["next_action"] = pm, "requires_confirmation", nil
	}
	if choosesMethods(p) {
		useChosenMethods(pi)
	}
	for k, v := range options {
		pi[k] = v
	}
	if amount, ok := integer(p["amount"]); ok {
		pi["amount"] = amount
	}
	if m, ok := p["metadata"].(map[string]any); ok {
		existing, _ := pi["metadata"].(map[string]any)
		if existing == nil {
			existing = object{}
		}
		for k, v := range m {
			existing[k] = v
		}
		pi["metadata"] = existing
	}
	if d := str(p, "description"); d != "" {
		pi["description"] = d
	}
	return pi, nil
}

func (f *Fake) createRefund(p map[string]any) (object, *apiError) {
	chargeID := str(p, "charge")
	piID := str(p, "payment_intent")
	if chargeID == "" && piID != "" {
		pi, err := f.get("pi", "payment_intent", piID)
		if err != nil {
			return nil, err
		}
		chargeID, _ = pi["latest_charge"].(string)
		if chargeID == "" {
			return nil, fail(400, "invalid_request_error", "charge_not_refundable", "payment_intent",
				fmt.Sprintf("PaymentIntent %s has no successful charge to refund.", piID))
		}
	}
	if chargeID == "" {
		return nil, invalid("charge", "One of the following params should be provided for this request: payment_intent or charge.")
	}
	charge, err := f.get("ch", "charge", chargeID)
	if err != nil {
		return nil, err
	}
	total := capturedAmount(charge)
	released := jsonInt(charge[releasedKey])
	refunded := jsonInt(charge["amount_refunded"]) - released
	amount := total - refunded
	if v, ok := integer(p["amount"]); ok {
		amount = v
	}
	if charge["status"] == "failed" || charge["captured"] == false {
		return nil, fail(400, "invalid_request_error", "charge_not_refundable", "",
			fmt.Sprintf("Charge %s was never captured, so it can't be refunded. Cancel its PaymentIntent to release a hold.", chargeID))
	}
	if refunded >= total {
		return nil, fail(400, "invalid_request_error", "charge_already_refunded", "", fmt.Sprintf("Charge %s has already been refunded.", chargeID))
	}
	if amount < 1 || amount > total-refunded {
		return nil, fail(400, "invalid_request_error", "amount_too_large", "amount",
			fmt.Sprintf("Refund amount (%d) is greater than unrefunded amount on charge (%d)", amount, total-refunded))
	}
	connected, apiErr := f.refundConnect(charge, p)
	if apiErr != nil {
		return nil, apiErr
	}
	refund := object{
		"id": f.newID("re"), "object": "refund", "amount": amount, "charge": chargeID,
		"payment_intent": charge["payment_intent"], "currency": charge["currency"], "status": "succeeded",
		"reason": nullable(str(p, "reason")), "metadata": metadata(p), "created": f.now(),
	}
	f.data.Objects[refund["id"].(string)] = refund
	charge["amount_refunded"] = released + refunded + amount
	charge["refunded"] = refunded+amount == total
	f.emit("charge.refunded", charge)
	connected(amount)
	return refund, nil
}

func (f *Fake) emit(typ string, obj object) {
	f.emitChange(typ, obj, nil)
}

func (f *Fake) emitChange(typ string, obj object, before views) {
	event := object{
		"id": f.newID("evt"), "object": "event", "api_version": nil, "created": f.now(),
		"type": typ, "livemode": false,
		"request": object{"id": nil, "idempotency_key": nil},
	}
	account := f.eventAccount(obj)
	if account != "" {
		event["account"] = account
	}
	recorded := f.recorded
	recipients := f.eventRecipients(typ, account)
	event["pending_webhooks"] = len(recipients)
	for _, recipient := range recipients {
		version, from := f.eventVersion(recipient.version, obj)
		event["api_version"] = version.asked
		payload := f.eventPayload(event, obj, before, version.shape)
		var newest []byte
		if latest := latestVersion().shape; version.asked != latest {
			event["api_version"] = latest
			newest = f.eventPayload(event, obj, before, latest)
		}
		call := record.Call{Service: "stripe", Kind: record.Webhook, APIVersionFrom: from}
		f.noteOnCall(&call, version, version.warnings(), newest)
		f.hooks.Push(func() {
			if recorded != nil {
				<-recorded
			}
			f.deliverTo(call, payload, recipient.url, recipient.secret)
		})
	}
}

func Sign(payload []byte, secret string, t time.Time) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.", t.Unix())
	mac.Write(payload)
	return fmt.Sprintf("t=%d,v1=%s", t.Unix(), hex.EncodeToString(mac.Sum(nil)))
}

func (f *Fake) deliverTo(call record.Call, payload []byte, url, secret string) {
	f.webhookMu.Lock()
	client := &http.Client{Timeout: f.client.Timeout, Transport: f.client.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	f.webhookMu.Unlock()
	if url == "" {
		return
	}
	req, err := http.NewRequest("POST", url, bytes.NewReader(payload))
	if err != nil {
		return
	}
	call.Method, call.Path, call.Request = "POST", req.URL.Path, record.Body("application/json", payload)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "Stripe/1.0 (+https://stripe.com/docs/webhooks)")
	req.Header.Set("Stripe-Signature", Sign(payload, secret, f.clock()))
	resp, err := client.Do(req)
	if err != nil {
		call.Response = "delivery failed: " + err.Error()
		f.rec.Add(call)
		return
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	call.Status = resp.StatusCode
	call.Response = record.Body(resp.Header.Get("Content-Type"), body)
	f.rec.Add(call)
}
