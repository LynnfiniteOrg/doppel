package paddle

import (
	"encoding/json"
	"html"
	"net/http"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const CheckoutPath = "/_doppel/checkout/"

type checkoutOptions struct {
	Email       string `json:"email"`
	Name        string `json:"name"`
	CountryCode string `json:"country_code"`
	PostalCode  string `json:"postal_code"`
	Outcome     string `json:"outcome"`
}

func (f *Fake) serveControl(w http.ResponseWriter, r *http.Request, raw []byte, call *record.Call, recorded chan struct{}) bool {
	var id string
	var opts checkoutOptions
	page := false
	switch {
	case control(r) && r.URL.Path != "/pay":
		id = strings.TrimPrefix(r.URL.Path, CheckoutPath)
		if r.Method != "POST" {
			f.controlError(w, call, 405, "POST "+CheckoutPath+"{transaction} completes a checkout")
			return true
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&opts); err != nil {
				f.controlError(w, call, 400, "checkout options: "+err.Error()+" (email, name, country_code, postal_code, outcome)")
				return true
			}
		}
	case control(r):
		page = true
		q := r.URL.Query()
		id = q.Get("_ptxn")
		for k := range q {
			switch k {
			case "_ptxn", "email", "name", "country_code", "postal_code", "outcome":
			default:
				f.controlError(w, call, 400, "doppel's fake Paddle payment page does not take "+k+" (email, name, country_code, postal_code, outcome)")
				return true
			}
		}
		opts = checkoutOptions{Email: q.Get("email"), Name: q.Get("name"), CountryCode: q.Get("country_code"), PostalCode: q.Get("postal_code"), Outcome: q.Get("outcome")}
		if r.Method != "GET" {
			f.controlError(w, call, 405, "GET /pay?_ptxn={transaction} pays a transaction")
			return true
		}
	default:
		return false
	}
	f.mu.Lock()
	f.recorded = recorded
	t, err := f.completeCheckout(id, opts)
	var body []byte
	if err == nil {
		body, _ = json.Marshal(object{"data": f.renderTransaction(t, nil)})
	} else {
		body, _ = json.Marshal(err.body("00000000-0000-4000-8000-000000000000"))
	}
	f.mu.Unlock()
	status := 200
	if err != nil {
		status = err.status
	}
	call.Status = status
	if page && err == nil {
		msg := "Transaction " + id + " is " + t["status"].(string) + "."
		out := "<!doctype html><title>doppel fake Paddle</title><p>" + html.EscapeString(msg) + "</p>\n"
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(200)
		w.Write([]byte(out))
		call.Response = out
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(body)
	call.Response = record.Body("application/json", body)
	return true
}

func (f *Fake) controlError(w http.ResponseWriter, call *record.Call, status int, message string) {
	body, _ := json.Marshal(requestError(status, "bad_request", message).body("00000000-0000-4000-8000-000000000000"))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(body)
	call.Status = status
	call.Response = record.Body("application/json", body)
}

const buyerEmail = "buyer@example.com"

func (f *Fake) completeCheckout(id string, opts checkoutOptions) (object, *apiError) {
	t, err := f.get("txn", id)
	if err != nil {
		return nil, err
	}
	if t["status"] != "draft" && t["status"] != "ready" {
		return nil, requestError(400, "transaction_immutable", "transaction "+id+" can't be paid: its status is "+t["status"].(string))
	}
	if t["collection_mode"] != "automatic" {
		return nil, requestError(400, "bad_request", "transaction "+id+" is collected manually, not by checkout")
	}
	switch opts.Outcome {
	case "", "paid", "declined":
	default:
		return nil, requestError(400, "bad_request", "outcome "+opts.Outcome+" is not one of paid, declined")
	}
	if opts.CountryCode == "" {
		opts.CountryCode = "US"
	}
	if opts.PostalCode == "" {
		opts.PostalCode = "10001"
	}
	if !countryPattern.MatchString(opts.CountryCode) {
		return nil, requestError(400, "bad_request", "country_code must be a two-letter country code")
	}
	changed := false
	if str(t, "customer_id") == "" {
		email := opts.Email
		if email == "" {
			email = buyerEmail
		}
		var customer object
		for _, c := range f.ofKind("ctm") {
			if strings.EqualFold(str(c, "email"), email) {
				customer = c
			}
		}
		if customer == nil {
			res := f.createEntity("ctm", "customer", "", object{"email": email, "name": nullable(opts.Name)})
			if res.err != nil {
				return nil, res.err
			}
			customer = f.data.Objects[res.data.(object)["id"].(string)]
		}
		t["customer_id"] = customer["id"]
		changed = true
	}
	if str(t, "address_id") == "" {
		res := f.createEntity("add", "address", t["customer_id"].(string), object{"country_code": opts.CountryCode, "postal_code": opts.PostalCode})
		if res.err != nil {
			return nil, res.err
		}
		t["address_id"] = res.data.(object)["id"]
		changed = true
	}
	if changed {
		t["updated_at"] = f.now()
		f.emit("transaction.updated", f.renderTransaction(t, nil))
	}
	if f.readyUp(t) {
		f.emit("transaction.ready", f.renderTransaction(t, nil))
	}
	grand := amountOf(obj(f.details(t)["totals"])["grand_total"])
	attempt := object{"payment_attempt_id": f.uuid("payment"), "stored_payment_method_id": f.uuid("stored"),
		"payment_method_id": nil, "amount": itoa(grand), "status": "captured", "error_code": nil,
		"method_details": object{"type": "card", "card": object{"type": "visa", "last4": "4242", "expiry_month": 1, "expiry_year": 2030, "cardholder_name": nullable(opts.Name)}},
		"created_at":     f.now(), "captured_at": f.now()}
	if opts.Outcome == "declined" {
		attempt["status"], attempt["error_code"], attempt["captured_at"] = "error", "declined", nil
		t["payments"] = append([]any{attempt}, list(t["payments"])...)
		t["updated_at"] = f.now()
		f.emit("transaction.payment_failed", f.renderTransaction(t, nil))
		return t, nil
	}
	attempt["payment_method_id"] = f.newID("paymtd")
	t["payments"] = append([]any{attempt}, list(t["payments"])...)
	f.pay(t)
	if t["subscription_id"] == nil && hasRecurring(t) {
		sub := f.newSubscription(t)
		f.emit("subscription.created", f.renderSubscription(sub, nil))
		if sub["status"] == "trialing" {
			f.emit("subscription.trialing", f.renderSubscription(sub, nil))
		} else {
			f.emit("subscription.activated", f.renderSubscription(sub, nil))
		}
		t["subscription_id"] = sub["id"]
		t["billing_period"] = copyValue(sub["current_billing_period"])
		t["updated_at"] = f.now()
		f.emit("transaction.updated", f.renderTransaction(t, nil))
	}
	f.complete(t)
	return t, nil
}

func (f *Fake) pay(t object) {
	t["status"] = "paid"
	t["billed_at"] = f.now()
	t["invoice_id"] = f.newID("inv")
	f.data.Counters["invoice_number"]++
	t["invoice_number"] = "100-" + pad5(f.data.Counters["invoice_number"])
	t["updated_at"] = f.now()
	f.emit("transaction.paid", f.renderTransaction(t, nil))
}

func (f *Fake) complete(t object) {
	t["status"] = "completed"
	t["updated_at"] = f.now()
	f.emit("transaction.completed", f.renderTransaction(t, nil))
}

func pad5(n int) string {
	s := itoa(int64(n))
	for len(s) < 5 {
		s = "0" + s
	}
	return s
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func hasRecurring(t object) bool {
	for _, it := range list(t["items"]) {
		if obj(obj(it)["price"])["billing_cycle"] != nil {
			return true
		}
	}
	return false
}
