package paddle

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const WebhookSecret = "pdl_ntfset_01doppel000000000000000000_doppelfakepaddlewebhooksecret"

const ConfiguredDestinationID = "ntfset_01doppel000000000000000000"

var eventTypes = map[string]string{
	"address.created": "Occurs when an address is created.", "address.updated": "Occurs when an address is updated.",
	"address.imported":     "Occurs when an address is imported.",
	"adjustment.created":   "Occurs when an adjustment is created.",
	"adjustment.updated":   "Occurs when an adjustment is updated.",
	"business.created":     "Occurs when a business is created.",
	"business.updated":     "Occurs when a business is updated.",
	"business.imported":    "Occurs when a business is imported.",
	"customer.created":     "Occurs when a customer is created.",
	"customer.updated":     "Occurs when a customer is updated.",
	"customer.imported":    "Occurs when a customer is imported.",
	"discount.created":     "Occurs when a discount is created.",
	"discount.updated":     "Occurs when a discount is updated.",
	"discount.imported":    "Occurs when a discount is imported.",
	"payment_method.saved": "Occurs when a customer saves a payment method.", "payment_method.deleted": "Occurs when a saved payment method is deleted.",
	"payout.created": "Occurs when a payout is created.", "payout.paid": "Occurs when a payout is paid.",
	"price.created": "Occurs when a price is created.", "price.updated": "Occurs when a price is updated.",
	"price.imported": "Occurs when a price is imported.", "product.created": "Occurs when a product is created.",
	"product.updated": "Occurs when a product is updated.", "product.imported": "Occurs when a product is imported.",
	"report.created": "Occurs when a report is created.", "report.updated": "Occurs when a report is updated.",
	"subscription.activated": "Occurs when a subscription becomes active.", "subscription.canceled": "Occurs when a subscription is canceled.",
	"subscription.created": "Occurs when a subscription is created.", "subscription.imported": "Occurs when a subscription is imported.",
	"subscription.past_due": "Occurs when a subscription has an unsuccessful payment.", "subscription.paused": "Occurs when a subscription is paused.",
	"subscription.resumed": "Occurs when a subscription is resumed.", "subscription.trialing": "Occurs when a subscription enters trial period.",
	"subscription.updated": "Occurs when a subscription is updated.", "transaction.billed": "Occurs when a transaction is billed.",
	"transaction.canceled": "Occurs when a transaction is canceled.", "transaction.completed": "Occurs when a transaction is completed.",
	"transaction.created": "Occurs when a transaction is created.", "transaction.paid": "Occurs when a transaction is paid.",
	"transaction.past_due": "Occurs when a transaction becomes past due.", "transaction.payment_failed": "Occurs when a payment fails for a transaction.",
	"transaction.ready": "Occurs when a transaction is ready to be billed.", "transaction.updated": "Occurs when a transaction is updated.",
	"transaction.revised": "Occurs when a transaction is revised.",
}

var settingSpec = spec{"description": nil, "destination": nil, "subscribed_events": free, "type": nil, "api_version": nil,
	"include_sensitive_fields": nil, "traffic_source": nil, "active": nil}

func (f *Fake) configured() object {
	if f.cfg.WebhookPath == "" {
		return nil
	}
	f.appMu.Lock()
	base := f.appBase
	f.appMu.Unlock()
	names := make([]any, 0, len(eventTypes))
	for k := range eventTypes {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool { return names[i].(string) < names[j].(string) })
	return object{"id": ConfiguredDestinationID, "description": "doppel.json fakes.paddle.webhook_path", "type": "url",
		"destination": base + f.cfg.WebhookPath, "active": true, "api_version": 1, "include_sensitive_fields": false,
		"subscribed_events": names, "endpoint_secret_key": WebhookSecret, "traffic_source": "platform"}
}

func (f *Fake) destinations() []object {
	var out []object
	if c := f.configured(); c != nil {
		out = append(out, c)
	}
	return append(out, f.ofKind("ntfset")...)
}

func renderSetting(s object) object {
	out := visible(s)
	var events []any
	for _, n := range list(s["subscribed_events"]) {
		name, _ := n.(string)
		group := strings.Split(name, ".")[0]
		events = append(events, object{"name": name, "description": eventTypes[name], "group": strings.ToUpper(group[:1]) + group[1:], "available_versions": []any{1}})
	}
	out["subscribed_events"] = events
	return out
}

func (f *Fake) notificationSettings(q request) result {
	p := q.parts
	switch {
	case len(p) == 1 && q.method == "GET":
		for k := range q.query {
			if k != "active" {
				return failed(unsupported(k, "the query parameter "+k+" on "+q.path))
			}
		}
		out := []any{}
		for _, s := range f.destinations() {
			if a := q.query.Get("active"); a == "" || a == fmt.Sprint(s["active"]) {
				out = append(out, renderSetting(s))
			}
		}
		return ok(out)
	case len(p) == 1 && q.method == "POST":
		return f.createSetting(q.body)
	case len(p) == 2:
		if p[1] == ConfiguredDestinationID && f.configured() != nil {
			if q.method == "GET" {
				return ok(renderSetting(f.configured()))
			}
			return failed(unsupported("", "changing the destination fakes.paddle.webhook_path configures"))
		}
		s, err := f.get("ntfset", p[1])
		if err != nil {
			return failed(err)
		}
		switch q.method {
		case "GET":
			return ok(renderSetting(s))
		case "PATCH":
			return f.updateSetting(s, q.body)
		case "DELETE":
			delete(f.data.Objects, p[1])
			return result{noContent: true}
		}
	}
	return failed(routeMissing(q.method, q.path))
}

func checkSetting(b object, create bool) *apiError {
	if create {
		for _, k := range []string{"description", "destination", "subscribed_events", "type"} {
			if b[k] == nil {
				return invalidField(k, "is required")
			}
		}
	}
	if err := oneOf(b, "type", "url", "email"); err != nil {
		return err
	}
	if b["type"] == "email" {
		return unsupported("type", "email destinations")
	}
	if err := oneOf(b, "traffic_source", "platform", "simulation", "all"); err != nil {
		return err
	}
	if v, present := b["api_version"]; present {
		if n, valid := intOf(v); !valid || n != 1 {
			return invalidField("api_version", "must be 1")
		}
	}
	if v, present := b["destination"]; present {
		u, err := url.Parse(fmt.Sprint(v))
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
			return invalidField("destination", "must be a URL")
		}
	}
	if v, present := b["subscribed_events"]; present {
		events, isList := v.([]any)
		if !isList || len(events) == 0 {
			return invalidField("subscribed_events", "must be a list of event type names")
		}
		for i, e := range events {
			name, _ := e.(string)
			if _, known := eventTypes[name]; !known {
				return invalidField(fmt.Sprintf("subscribed_events[%d]", i), fmt.Sprintf("%q is not an event type", e))
			}
		}
	}
	for _, k := range []string{"include_sensitive_fields", "active"} {
		if v, present := b[k]; present && v != true && v != false {
			return invalidField(k, "must be a boolean")
		}
	}
	return nil
}

func (f *Fake) createSetting(body any) result {
	if err := check(body, settingSpec); err != nil {
		return failed(err)
	}
	b := obj(body)
	if b == nil {
		return failed(invalidField("destination", "is required"))
	}
	if err := checkSetting(b, true); err != nil {
		return failed(err)
	}
	id := f.newID("ntfset")
	digest := sha256.Sum256([]byte(WebhookSecret + "/" + id))
	s := object{"id": id, "active": true, "api_version": 1, "include_sensitive_fields": false, "traffic_source": "platform",
		"endpoint_secret_key": "pdl_" + id + "_" + hex.EncodeToString(digest[:16])}
	for k, v := range b {
		s[k] = copyValue(v)
	}
	f.data.Objects[id] = s
	return created(renderSetting(s))
}

func (f *Fake) updateSetting(s object, body any) result {
	if err := check(body, settingSpec); err != nil {
		return failed(err)
	}
	b := obj(body)
	if err := checkSetting(b, false); err != nil {
		return failed(err)
	}
	for k, v := range b {
		s[k] = copyValue(v)
	}
	return ok(renderSetting(s))
}

func Sign(body []byte, secret string, ts int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d:", ts)
	mac.Write(body)
	return fmt.Sprintf("ts=%d;h1=%s", ts, hex.EncodeToString(mac.Sum(nil)))
}

func (f *Fake) emit(typ string, entity object) {
	eventID := f.newID("evt")
	for _, d := range f.destinations() {
		if d["active"] != true || d["traffic_source"] == "simulation" {
			continue
		}
		subscribed := false
		for _, n := range list(d["subscribed_events"]) {
			subscribed = subscribed || n == typ
		}
		if !subscribed {
			continue
		}
		payload, err := json.Marshal(object{"event_id": eventID, "event_type": typ, "occurred_at": f.now(),
			"notification_id": f.newID("ntf"), "data": entity})
		if err != nil {
			return
		}
		target, secret := str(d, "destination"), str(d, "endpoint_secret_key")
		sig := Sign(payload, secret, f.clock().Unix())
		recorded := f.recorded
		f.hooks.Push(func() {
			if recorded != nil {
				<-recorded
			}
			f.deliver(target, payload, sig)
		})
	}
}

func (f *Fake) deliver(target string, payload []byte, sig string) {
	f.appMu.Lock()
	base, client := f.appBase, &http.Client{Timeout: f.client.Timeout, Transport: f.client.Transport, CheckRedirect: f.client.CheckRedirect}
	f.appMu.Unlock()
	u, err := url.Parse(target)
	if base == "" || err != nil {
		return
	}
	req, err := http.NewRequest("POST", base+u.RequestURI(), bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Paddle")
	req.Header.Set("Paddle-Signature", sig)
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
