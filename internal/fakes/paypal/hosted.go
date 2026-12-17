package paypal

import (
	"html"
	"net/http"
	"net/url"
)

var Buyer = struct{ PayerID, Email, Given, Surname, Country string }{"DOPPELBUYER01", "buyer@example.com", "Doppel", "Buyer", "US"}

var buyerShipping = object{"address_line_1": "1 Main St", "admin_area_2": "San Jose", "admin_area_1": "CA", "postal_code": "95131", "country_code": "US"}

func (f *Fake) hosted(r *http.Request, cancel bool) reply {
	if r.Method != "GET" {
		return routeMissing(r.Method, r.URL.Path).reply()
	}
	q := r.URL.Query()
	id := q.Get("token")
	o, ok := f.data.Orders[id]
	if !ok {
		return notFound().reply()
	}
	switch o["status"] {
	case "CREATED", "PAYER_ACTION_REQUIRED", "APPROVED":
	default:
		return unprocessable("ORDER_NOT_APPROVABLE", "doppel's fake PayPal: this order is "+o["status"].(string)+"; only an order that isn't completed can be approved or cancelled.").reply()
	}
	if cancel {
		return redirect(str(o, hidden+"cancel_url"), url.Values{"token": {id}}, "The buyer cancelled order "+id+".")
	}
	funding := q.Get("funding")
	if funding != "" && funding != "declined" && funding != "denied" {
		return badRequest("funding", "INVALID_PARAMETER_VALUE", "doppel's fake PayPal approve page takes funding=declined or funding=denied, not "+funding).reply()
	}
	email := q.Get("email")
	if email == "" {
		email = str(o, hidden+"buyer")
	}
	if email == "" {
		email = Buyer.Email
	}
	name := object{"given_name": Buyer.Given, "surname": Buyer.Surname}
	o["payer"] = object{"name": name, "email_address": email, "payer_id": Buyer.PayerID, "address": object{"country_code": Buyer.Country}}
	o["payment_source"] = object{"paypal": object{"email_address": email, "account_id": Buyer.PayerID, "account_status": "VERIFIED",
		"name": copyValue(name), "address": object{"country_code": Buyer.Country}}}
	if o[hidden+"shipping_preference"] != "NO_SHIPPING" {
		for _, u := range list(o["purchase_units"]) {
			unit := obj(u)
			if unit["shipping"] == nil {
				unit["shipping"] = object{}
			}
			s := obj(unit["shipping"])
			if s["name"] == nil {
				s["name"] = object{"full_name": Buyer.Given + " " + Buyer.Surname}
			}
			if s["address"] == nil {
				s["address"] = copyValue(buyerShipping)
			}
		}
	}
	o[hidden+"funding"] = funding
	o["status"] = "APPROVED"
	o["update_time"] = f.now()
	f.emit("CHECKOUT.ORDER.APPROVED", "checkout-order", "An order has been approved by buyer", f.renderOrder(o))
	return redirect(str(o, hidden+"return_url"), url.Values{"token": {id}, "PayerID": {Buyer.PayerID}}, "The buyer approved order "+id+".")
}

func redirect(target string, params url.Values, done string) reply {
	if target == "" {
		page := "<!doctype html><title>doppel fake PayPal</title><p>" + html.EscapeString(done) + "</p>\n"
		return reply{status: 200, raw: []byte(page), contentType: "text/html; charset=utf-8"}
	}
	u, err := url.Parse(target)
	if err != nil {
		return reply{status: 302, location: target}
	}
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return reply{status: 302, location: u.String()}
}
