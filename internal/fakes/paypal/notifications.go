package paypal

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const ConfiguredWebhookID = "WDOPPEL0000000000"

const CertName = "CERT-d0ppe1fa-4e000000-00000001"

var (
	//go:embed webhook-key.pem
	keyPEM []byte
	//go:embed webhook-cert.pem
	CertPEM []byte
	signer  = sync.OnceValue(func() *rsa.PrivateKey {
		b, _ := pem.Decode(keyPEM)
		k, err := x509.ParsePKCS1PrivateKey(b.Bytes)
		if err != nil {
			panic(err)
		}
		return k
	})
)

type transmission struct {
	WebhookID string `json:"webhook_id"`
	EventID   string `json:"event_id"`
	Time      string `json:"time"`
	Sig       string `json:"sig"`
}

func Sign(transmissionID, time, webhookID string, body []byte) string {
	msg := fmt.Sprintf("%s|%s|%s|%d", transmissionID, time, webhookID, crc32.ChecksumIEEE(body))
	digest := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(nil, signer(), crypto.SHA256, digest[:])
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func (f *Fake) certURL() string { return f.apiHost() + "/v1/notifications/certs/" + CertName }

func (f *Fake) certificate(r *http.Request, name string) reply {
	if r.Method != "GET" || name != CertName {
		return routeMissing(r.Method, r.URL.Path).reply()
	}
	return reply{status: 200, raw: CertPEM, contentType: "application/x-pem-file"}
}

var eventTypes = map[string]string{
	"*":                                   "ALL",
	"CHECKOUT.ORDER.APPROVED":             "An order has been approved by buyer.",
	"CHECKOUT.ORDER.COMPLETED":            "Checkout Order Completed",
	"CHECKOUT.ORDER.SAVED":                "Checkout Order Saved",
	"CHECKOUT.ORDER.VOIDED":               "Checkout Order Voided",
	"CHECKOUT.PAYMENT-APPROVAL.REVERSED":  "A problem occurred after the buyer approved the order but before you captured the payment.",
	"PAYMENT.AUTHORIZATION.CREATED":       "A payment authorization is created, approved, executed, or a future payment authorization is created.",
	"PAYMENT.AUTHORIZATION.VOIDED":        "A payment authorization is voided.",
	"PAYMENT.CAPTURE.COMPLETED":           "A payment capture completes.",
	"PAYMENT.CAPTURE.DECLINED":            "A payment capture is declined.",
	"PAYMENT.CAPTURE.DENIED":              "A payment capture is denied.",
	"PAYMENT.CAPTURE.PENDING":             "The state of a payment capture changes to pending.",
	"PAYMENT.CAPTURE.REFUNDED":            "A merchant refunds a payment capture.",
	"PAYMENT.CAPTURE.REVERSED":            "PayPal reverses a payment capture.",
	"PAYMENT.REFUND.PENDING":              "A refund is pending.",
	"PAYMENT.REFUND.FAILED":               "A refund failed.",
	"PAYMENT.SALE.COMPLETED":              "A sale completes.",
	"PAYMENT.SALE.REFUNDED":               "A merchant refunds a sale.",
	"PAYMENT.SALE.REVERSED":               "PayPal reverses a sale.",
	"PAYMENT.SALE.DENIED":                 "The state of a sale changes from pending to denied.",
	"PAYMENT.SALE.PENDING":                "The state of a sale changes to pending.",
	"BILLING.SUBSCRIPTION.ACTIVATED":      "A subscription is activated.",
	"BILLING.SUBSCRIPTION.CANCELLED":      "A subscription is cancelled.",
	"BILLING.SUBSCRIPTION.CREATED":        "A subscription is created.",
	"BILLING.SUBSCRIPTION.EXPIRED":        "A subscription is expired.",
	"BILLING.SUBSCRIPTION.PAYMENT.FAILED": "Payment failed on subscription.",
	"BILLING.SUBSCRIPTION.SUSPENDED":      "A subscription is suspended.",
	"BILLING.SUBSCRIPTION.UPDATED":        "A subscription is updated.",
	"CUSTOMER.DISPUTE.CREATED":            "A dispute is created.",
	"CUSTOMER.DISPUTE.RESOLVED":           "A dispute is resolved.",
	"CUSTOMER.DISPUTE.UPDATED":            "A dispute is updated.",
	"INVOICING.INVOICE.PAID":              "A merchant or customer pays an invoice.",
	"VAULT.PAYMENT-TOKEN.CREATED":         "A payment token is created to save a payment method.",
	"VAULT.PAYMENT-TOKEN.DELETED":         "A payment token is deleted.",
}

func v1Error(status int, name, message, field, issue string) *apiError {
	body := object{"name": name, "message": message, "debug_id": debugID,
		"information_link": "https://developer.paypal.com/docs/api/webhooks/#errors"}
	if issue != "" {
		body["details"] = []any{object{"field": field, "issue": issue}}
	}
	return &apiError{status: status, body: body}
}

func validation(field, issue string) *apiError {
	return v1Error(400, "VALIDATION_ERROR", "Invalid data provided", field, issue)
}

func webhookMissing() *apiError {
	return v1Error(404, "INVALID_RESOURCE_ID", "Resource id is invalid.", "", "")
}

func (f *Fake) configured() object {
	if f.cfg.WebhookPath == "" {
		return nil
	}
	f.appMu.Lock()
	base := f.appBase
	f.appMu.Unlock()
	return object{"id": ConfiguredWebhookID, "url": base + f.cfg.WebhookPath, "event_types": []any{object{"name": "*"}}}
}

func (f *Fake) webhooks() []object {
	var out []object
	if c := f.configured(); c != nil {
		out = append(out, c)
	}
	return append(out, f.data.Webhooks...)
}

func (f *Fake) renderWebhook(w object) object {
	out := visible(w)
	var types []any
	for _, t := range list(w["event_types"]) {
		name := str(obj(t), "name")
		types = append(types, object{"name": name, "description": eventTypes[name]})
	}
	out["event_types"] = types
	self := f.apiHost() + "/v1/notifications/webhooks/" + w["id"].(string)
	out["links"] = []any{link(self, "self", "GET"), link(self, "update", "PATCH"), link(self, "delete", "DELETE")}
	return out
}

var webhookSpec = spec{"url": nil, "event_types": []spec{{"name": nil, "description": nil}}}

func checkWebhook(w object) *apiError {
	u, err := url.Parse(str(w, "url"))
	if str(w, "url") == "" {
		return validation("url", "Required field missing")
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return validation("url", "Invalid URL")
	}
	types := list(w["event_types"])
	if len(types) == 0 {
		return validation("event_types", "Required field missing")
	}
	for i, t := range types {
		name := str(obj(t), "name")
		if _, ok := eventTypes[name]; !ok {
			return validation(fmt.Sprintf("event_types[%d].name", i), "Event type '"+name+"' is not a known event type")
		}
	}
	return nil
}

func (f *Fake) notifications(r *http.Request, method string, rest []string, body any) reply {
	path := r.URL.Path
	var (
		out    object
		err    *apiError
		status = 200
	)
	switch {
	case rest[0] == "webhooks" && len(rest) == 1 && method == "POST":
		status = 201
		out, err = f.createWebhook(body)
	case rest[0] == "webhooks" && len(rest) == 1 && method == "GET":
		for k, v := range r.URL.Query() {
			if k != "anchor_type" || (v[0] != "APPLICATION" && v[0] != "ACCOUNT") {
				return unsupported(k, "the query parameter "+k+"="+v[0]).reply()
			}
		}
		hooks := []any{}
		for _, w := range f.webhooks() {
			hooks = append(hooks, f.renderWebhook(w))
		}
		out = object{"webhooks": hooks}
	case rest[0] == "webhooks" && len(rest) == 2 && method == "GET":
		var w object
		if w, err = f.webhook(rest[1]); err == nil {
			out = f.renderWebhook(w)
		}
	case rest[0] == "webhooks" && len(rest) == 3 && rest[2] == "event-types" && method == "GET":
		var w object
		if w, err = f.webhook(rest[1]); err == nil {
			out = object{"event_types": f.renderWebhook(w)["event_types"]}
		}
	case rest[0] == "webhooks" && len(rest) == 2 && method == "PATCH":
		out, err = f.patchWebhook(rest[1], body)
	case rest[0] == "webhooks" && len(rest) == 2 && method == "DELETE":
		if err = f.deleteWebhook(rest[1]); err == nil {
			return reply{status: 204}
		}
	case rest[0] == "webhooks-events" && len(rest) == 2 && method == "GET":
		e, ok := f.data.Events[rest[1]]
		if !ok {
			err = webhookMissing()
		} else {
			out = copyValue(e).(object)
		}
	case rest[0] == "verify-webhook-signature" && len(rest) == 1 && method == "POST":
		out, err = f.verify(body)
	default:
		err = routeMissing(method, path)
	}
	if err != nil {
		return err.reply()
	}
	return reply{status: status, body: out}
}

func (f *Fake) webhook(id string) (object, *apiError) {
	for _, w := range f.webhooks() {
		if w["id"] == id {
			return w, nil
		}
	}
	return nil, webhookMissing()
}

func (f *Fake) createWebhook(body any) (object, *apiError) {
	if err := check(body, webhookSpec, ""); err != nil {
		return nil, err
	}
	req := obj(body)
	if req == nil {
		return nil, validation("url", "Required field missing")
	}
	if err := checkWebhook(req); err != nil {
		return nil, err
	}
	for _, w := range f.webhooks() {
		if w["url"] == req["url"] {
			return nil, v1Error(400, "WEBHOOK_URL_ALREADY_EXISTS", "Webhook URL already exists", "", "")
		}
	}
	if len(f.webhooks()) >= 10 {
		return nil, v1Error(400, "WEBHOOK_NUMBER_LIMIT_EXCEEDED", "Maximum number of webhooks allowed is 10", "", "")
	}
	w := object{"id": f.newID("webhook"), "url": req["url"], "event_types": names(req["event_types"])}
	f.data.Webhooks = append(f.data.Webhooks, w)
	return f.renderWebhook(w), nil
}

func names(types any) []any {
	var out []any
	for _, t := range list(types) {
		out = append(out, object{"name": str(obj(t), "name")})
	}
	return out
}

func (f *Fake) patchWebhook(id string, body any) (object, *apiError) {
	if id == ConfiguredWebhookID && f.configured() != nil {
		return nil, unsupported("", "changing the webhook fakes.paypal.webhook_path configures")
	}
	w, err := f.webhook(id)
	if err != nil {
		return nil, err
	}
	ops, ok := body.([]any)
	if !ok || len(ops) == 0 {
		return nil, validation("", "Invalid JSON Patch")
	}
	next := copyValue(w).(object)
	for i, op := range ops {
		p := obj(op)
		if err := check(p, spec{"op": nil, "path": nil, "value": anyValue{}}, fmt.Sprintf("/%d", i)); err != nil {
			return nil, err
		}
		if str(p, "op") != "replace" {
			return nil, validation("op", "Only the replace operation is supported")
		}
		switch str(p, "path") {
		case "/url":
			next["url"] = p["value"]
		case "/event_types":
			next["event_types"] = names(p["value"])
		default:
			return nil, validation("path", "Path "+str(p, "path")+" can't be patched")
		}
	}
	if err := checkWebhook(next); err != nil {
		return nil, err
	}
	for i, x := range f.data.Webhooks {
		if x["id"] == id {
			f.data.Webhooks[i] = next
		}
	}
	return f.renderWebhook(next), nil
}

func (f *Fake) deleteWebhook(id string) *apiError {
	if id == ConfiguredWebhookID && f.configured() != nil {
		return unsupported("", "deleting the webhook fakes.paypal.webhook_path configures")
	}
	for i, w := range f.data.Webhooks {
		if w["id"] == id {
			f.data.Webhooks = append(f.data.Webhooks[:i:i], f.data.Webhooks[i+1:]...)
			return nil
		}
	}
	return webhookMissing()
}

var verifySpec = spec{"auth_algo": nil, "cert_url": nil, "transmission_id": nil, "transmission_sig": nil,
	"transmission_time": nil, "webhook_id": nil, "webhook_event": anyValue{}}

func (f *Fake) verify(body any) (object, *apiError) {
	if err := check(body, verifySpec, ""); err != nil {
		return nil, err
	}
	req := obj(body)
	for _, k := range []string{"auth_algo", "cert_url", "transmission_id", "transmission_sig", "transmission_time", "webhook_id", "webhook_event"} {
		if req[k] == nil || req[k] == "" {
			return nil, validation(k, "Required field missing")
		}
	}
	result := "FAILURE"
	t, ok := f.data.Transmissions[str(req, "transmission_id")]
	if ok && t.WebhookID == str(req, "webhook_id") && t.Sig == str(req, "transmission_sig") && t.Time == str(req, "transmission_time") &&
		str(req, "auth_algo") == "SHA256withRSA" && str(req, "cert_url") == f.certURL() &&
		sameJSON(req["webhook_event"], f.data.Events[t.EventID]) {
		result = "SUCCESS"
	}
	return object{"verification_status": result}, nil
}

func (f *Fake) emitPayment(typ string, o object) {
	amt := obj(o["amount"])
	money := str(amt, "value") + " " + str(amt, "currency_code")
	switch typ {
	case "PAYMENT.CAPTURE.COMPLETED":
		f.emit(typ, "capture", "Payment completed for "+money, f.renderCapture(o))
	case "PAYMENT.CAPTURE.DENIED":
		f.emit(typ, "capture", "Payment denied for "+money, f.renderCapture(o))
	case "PAYMENT.CAPTURE.REFUNDED":
		f.emit(typ, "refund", "A "+money+" capture payment was refunded", f.renderRefund(o))
	case "PAYMENT.AUTHORIZATION.CREATED":
		f.emit(typ, "authorization", "A payment authorization was created", f.renderAuthorization(o))
	case "PAYMENT.AUTHORIZATION.VOIDED":
		f.emit(typ, "authorization", "A payment authorization was voided", f.renderAuthorization(o))
	}
}

func (f *Fake) emit(typ, resourceType, summary string, resource object) {
	id := f.newID("event")
	self := f.apiHost() + "/v1/notifications/webhooks-events/" + id
	event := object{"id": id, "event_version": "1.0", "create_time": f.now(), "resource_type": resourceType,
		"resource_version": "2.0", "event_type": typ, "summary": summary, "resource": resource,
		"links": []any{link(self, "self", "GET"), link(self+"/resend", "resend", "POST")}}
	f.data.Events[id] = event
	payload, err := json.Marshal(event)
	if err != nil {
		return
	}
	for _, w := range f.webhooks() {
		subscribed := false
		for _, t := range list(w["event_types"]) {
			if n := str(obj(t), "name"); n == typ || n == "*" {
				subscribed = true
			}
		}
		if !subscribed {
			continue
		}
		tid := f.newID("transmission")
		webhookID := w["id"].(string)
		sig := Sign(tid, f.now(), webhookID, payload)
		f.data.Transmissions[tid] = &transmission{WebhookID: webhookID, EventID: id, Time: f.now(), Sig: sig}
		headers := map[string]string{
			"Content-Type":             "application/json",
			"User-Agent":               "PayPal/AUHD-214.0-doppel",
			"Paypal-Transmission-Id":   tid,
			"Paypal-Transmission-Time": f.now(),
			"Paypal-Transmission-Sig":  sig,
			"Paypal-Cert-Url":          f.certURL(),
			"Paypal-Auth-Algo":         "SHA256withRSA",
			"Paypal-Auth-Version":      "v2",
		}
		target := str(w, "url")
		recorded := f.recorded
		f.hooks.Push(func() {
			if recorded != nil {
				<-recorded
			}
			f.deliver(target, payload, headers)
		})
	}
}

func (f *Fake) deliver(target string, payload []byte, headers map[string]string) {
	f.appMu.Lock()
	base, client := f.appBase, &http.Client{Timeout: f.client.Timeout, Transport: f.client.Transport, CheckRedirect: f.client.CheckRedirect}
	f.appMu.Unlock()
	if base == "" {
		return
	}
	u, err := url.Parse(target)
	if err != nil {
		return
	}
	req, err := http.NewRequest("POST", base+u.RequestURI(), bytes.NewReader(payload))
	if err != nil {
		return
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	call := record.Call{Service: service, Kind: record.Webhook, Method: "POST", Path: req.URL.Path, Request: record.Body("application/json", payload)}
	if req.URL.RawQuery != "" {
		call.Query = record.Form(req.URL.Query())
	}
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

var mockCodes = map[string]string{
	"INSTRUMENT_DECLINED":                     "The instrument presented  was either declined by the processor or bank, or it can't be used for this payment.",
	"TRANSACTION_REFUSED":                     "The request was refused.",
	"PAYER_ACTION_REQUIRED":                   "Transaction cannot complete successfully, instruct the buyer to return to PayPal.",
	"ORDER_NOT_APPROVED":                      "Payer has not yet approved the Order for payment.",
	"ORDER_ALREADY_CAPTURED":                  "Order already captured.If 'intent=CAPTURE' only one capture per order is allowed.",
	"DUPLICATE_INVOICE_ID":                    "Duplicate Invoice ID detected. To avoid a potential duplicate transaction your account setting requires that Invoice Id be unique for each transaction.",
	"MAX_NUMBER_OF_PAYMENT_ATTEMPTS_EXCEEDED": "You have exceeded the maximum number of payment attempts.",
	"CAPTURE_FULLY_REFUNDED":                  "The capture has already been fully refunded.",
	"REFUND_AMOUNT_EXCEEDED":                  "The refund amount must be less than or equal to the capture amount that has not yet been refunded.",
	"PREVIOUSLY_CAPTURED":                     "Authorization has been previously captured and hence cannot be voided.",
	"PREVIOUSLY_VOIDED":                       "Authorization has been previously voided and hence cannot be voided again.",
	"AUTHORIZATION_VOIDED":                    "A voided authorization cannot be captured or reauthorized.",
}

func mockResponse(header string) *apiError {
	var m map[string]any
	if err := json.Unmarshal([]byte(header), &m); err != nil {
		return badRequest("PayPal-Mock-Response", "INVALID_PARAMETER_SYNTAX", "The value of a field does not conform to the expected format.")
	}
	code, _ := m["mock_application_codes"].(string)
	if code == "INTERNAL_SERVER_ERROR" {
		return &apiError{status: 500, body: object{"name": "INTERNAL_SERVER_ERROR", "message": "An internal server error has occurred.", "debug_id": debugID}}
	}
	desc, ok := mockCodes[code]
	if !ok || len(m) != 1 {
		keys := make([]string, 0, len(mockCodes))
		for k := range mockCodes {
			keys = append(keys, k)
		}
		return unsupported("PayPal-Mock-Response", fmt.Sprintf("the mock response %s (mock_application_codes: one of %s, INTERNAL_SERVER_ERROR)", header, strings.Join(sorted(keys), ", ")))
	}
	return unprocessable(code, desc)
}
