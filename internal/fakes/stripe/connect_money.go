package stripe

import (
	"fmt"
	"sort"
	"strings"
)

var intentConnectSpec = spec{"application_fee_amount": nil, "transfer_data": spec{"destination": nil, "amount": nil},
	"on_behalf_of": nil, "transfer_group": nil}

func (f *Fake) intentConnect(p map[string]any, prefix string, amount int64) (object, *apiError) {
	name := func(k string) string {
		if prefix == "" {
			return k
		}
		return prefix + "[" + strings.ReplaceAll(k, "[", "][") + "]"
	}
	out := object{}
	td := mapParam(p, "transfer_data")
	if td != nil {
		dest := str(td, "destination")
		if dest == "" {
			return nil, invalid(name("transfer_data[destination]"), "Missing required param: "+name("transfer_data[destination]")+".")
		}
		if _, ok := f.connected(dest); !ok {
			return nil, fail(400, "invalid_request_error", "resource_missing", name("transfer_data[destination]"), fmt.Sprintf("No such destination: '%s'", dest))
		}
		if f.conn.acting != "" {
			return nil, fail(400, "invalid_request_error", "", name("transfer_data"), "doppel's fake Stripe does not support transfer_data on a charge made with the Stripe-Account header")
		}
		data := object{"destination": dest}
		if v, ok := td["amount"]; ok {
			n, isInt := integer(v)
			if !isInt || n < 1 {
				return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", name("transfer_data[amount]"), fmt.Sprintf("Invalid integer: %v", v))
			}
			if amount > 0 && n > amount {
				return nil, fail(400, "invalid_request_error", "", name("transfer_data[amount]"), "The transfer amount must be less than or equal to the amount of the PaymentIntent.")
			}
			data["amount"] = n
		}
		out["transfer_data"] = data
	}
	if v, ok := p["application_fee_amount"]; ok && v != "" {
		fee, isInt := integer(v)
		if !isInt || fee < 0 {
			return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", name("application_fee_amount"), fmt.Sprintf("Invalid integer: %v", v))
		}
		if td == nil && f.conn.acting == "" {
			return nil, fail(400, "invalid_request_error", "", name("application_fee_amount"),
				"Can only apply an application_fee_amount when the PaymentIntent is attempting a direct payment (using an OAuth key or Stripe-Account header) or destination payment (using `transfer_data[destination]`).")
		}
		if td != nil && td["amount"] != nil {
			return nil, fail(400, "invalid_request_error", "", name("application_fee_amount"), "You may only specify one of these parameters: application_fee_amount, transfer_data[amount].")
		}
		if amount > 0 && fee > amount {
			return nil, fail(400, "invalid_request_error", "", name("application_fee_amount"), "The application fee amount must be less than or equal to the amount of the PaymentIntent.")
		}
		out["application_fee_amount"] = fee
	}
	if obo := str(p, "on_behalf_of"); obo != "" {
		if _, ok := f.connected(obo); !ok {
			return nil, fail(400, "invalid_request_error", "resource_missing", name("on_behalf_of"), fmt.Sprintf("No such account: '%s'", obo))
		}
		out["on_behalf_of"] = obo
	}
	if g := str(p, "transfer_group"); g != "" {
		out["transfer_group"] = g
	}
	return out, nil
}

func updateIntentConnect(p map[string]any) *apiError {
	for k := range intentConnectSpec {
		if _, ok := p[k]; ok {
			return fail(400, "invalid_request_error", "", k, fmt.Sprintf("doppel's fake Stripe does not support updating %s on a payment intent; set it when creating it", k))
		}
	}
	return nil
}

func (f *Fake) chargeConnect(pi, charge object) {
	td, _ := pi["transfer_data"].(map[string]any)
	_, hasFee := pi["application_fee_amount"]
	obo, _ := pi["on_behalf_of"].(string)
	if td == nil && !hasFee && obo == "" {
		return
	}
	amount := capturedAmount(charge)
	group, _ := pi["transfer_group"].(string)
	if td != nil && group == "" {
		group = "group_" + pi["id"].(string)
	}
	if obo != "" {
		charge["on_behalf_of"] = obo
	}
	if group != "" {
		charge["transfer_group"] = group
	}
	var transfer, fee object
	if td != nil {
		dest := td["destination"].(string)
		sent := amount
		if n, ok := integer(td["amount"]); ok {
			sent = min(n, amount)
		}
		charge["transfer_data"] = object{"destination": dest, "amount": td["amount"]}
		transfer = f.newTransfer(sent, charge["currency"].(string), dest, charge["id"].(string), group, object{}, nil)
		charge["transfer"] = transfer["id"]
	}
	if hasFee {
		account := f.conn.acting
		if td != nil {
			account = td["destination"].(string)
		}
		fee = f.newApplicationFee(min(jsonInt(pi["application_fee_amount"]), amount), charge, account)
		charge["application_fee"], charge["application_fee_amount"] = fee["id"], fee["amount"]
	}
	if transfer != nil {
		f.emit("transfer.created", transfer)
	}
	if fee != nil {
		f.emit("application_fee.created", fee)
	}
}

func capturedAmount(charge object) int64 {
	if n, ok := integer(charge["amount_captured"]); ok {
		return n
	}
	return jsonInt(charge["amount"])
}

func (f *Fake) refundConnect(charge object, p map[string]any) (func(amount int64), *apiError) {
	reverse, _, err := boolParam(p, "reverse_transfer")
	if err != nil {
		return nil, err
	}
	refundFee, _, err := boolParam(p, "refund_application_fee")
	if err != nil {
		return nil, err
	}
	trID, _ := charge["transfer"].(string)
	feeID, _ := charge["application_fee"].(string)
	if reverse && trID == "" {
		return nil, fail(400, "invalid_request_error", "", "reverse_transfer", fmt.Sprintf("Charge %s has no transfer to reverse: it isn't a destination charge.", charge["id"]))
	}
	if refundFee && feeID == "" {
		return nil, fail(400, "invalid_request_error", "", "refund_application_fee", fmt.Sprintf("Charge %s has no application fee to refund.", charge["id"]))
	}
	total := capturedAmount(charge)
	return func(amount int64) {
		if reverse {
			tr := f.data.Objects[trID]
			left := jsonInt(tr["amount"]) - jsonInt(tr["amount_reversed"])
			if n := min(left, jsonInt(tr["amount"])*amount/total); n > 0 {
				f.reverse(tr, n, object{}, nil)
			}
		}
		if refundFee {
			fee := f.data.Objects[feeID]
			left := jsonInt(fee["amount"]) - jsonInt(fee["amount_refunded"])
			if n := min(left, jsonInt(fee["amount"])*amount/total); n > 0 {
				f.refundFee(fee, n, object{})
			}
		}
	}, nil
}

func (f *Fake) routeMoney(method string, parts []string, p map[string]any) (obj object, err *apiError, ok bool) {
	resource, rest := parts[0], parts[1:]
	switch {
	case resource == "balance" && len(rest) == 0 && method == "GET":
		if err = check(p, retrieveParams); err == nil {
			obj = f.balance()
		}
	case resource == "transfers" && len(rest) == 0 && method == "POST":
		obj, err = f.createTransfer(p)
	case resource == "transfers" && len(rest) == 0 && method == "GET":
		obj, err = f.listOf("/v1/transfers", "tr", "transfer", p, spec{"destination": nil, "transfer_group": nil},
			map[string]func(string) filter{"destination": asFilter("destination"), "transfer_group": asFilter("transfer_group")})
	case resource == "transfers" && len(rest) == 1 && method == "GET":
		if err = check(p, retrieveParams); err == nil {
			obj, err = f.getKind("transfer", rest[0])
		}
	case resource == "transfers" && len(rest) == 1 && method == "POST":
		obj, err = f.updateMoney("transfer", rest[0], p, spec{"description": nil, "metadata": free}, "transfer.updated")
	case resource == "transfers" && len(rest) == 2 && rest[1] == "reversals" && method == "POST":
		obj, err = f.createReversal(rest[0], p)
	case resource == "transfers" && len(rest) == 2 && rest[1] == "reversals" && method == "GET":
		obj, err = f.listChildren("transfer", rest[0], "trr", "transfer_reversal", "transfer", "/reversals", p)
	case resource == "transfers" && len(rest) == 3 && rest[1] == "reversals" && method == "GET":
		if err = check(p, retrieveParams); err == nil {
			obj, err = f.child("transfer", rest[0], "transfer_reversal", rest[2], "transfer")
		}
	case resource == "transfers" && len(rest) == 3 && rest[1] == "reversals" && method == "POST":
		if obj, err = f.child("transfer", rest[0], "transfer_reversal", rest[2], "transfer"); err == nil {
			obj, err = f.updateMoney("transfer_reversal", rest[2], p, spec{"metadata": free}, "")
		}
	case resource == "application_fees" && len(rest) == 0 && method == "GET":
		obj, err = f.listOf("/v1/application_fees", "fee", "application_fee", p, spec{"charge": nil},
			map[string]func(string) filter{"charge": asFilter("charge")})
	case resource == "application_fees" && len(rest) == 1 && method == "GET":
		if err = check(p, retrieveParams); err == nil {
			obj, err = f.getKind("application_fee", rest[0])
		}
	case resource == "application_fees" && len(rest) == 2 && rest[1] == "refunds" && method == "POST":
		obj, err = f.createFeeRefund(rest[0], p)
	case resource == "application_fees" && len(rest) == 2 && rest[1] == "refunds" && method == "GET":
		obj, err = f.listChildren("application_fee", rest[0], "fr", "fee_refund", "fee", "/refunds", p)
	case resource == "application_fees" && len(rest) == 3 && rest[1] == "refunds" && method == "GET":
		if err = check(p, retrieveParams); err == nil {
			obj, err = f.child("application_fee", rest[0], "fee_refund", rest[2], "fee")
		}
	case resource == "application_fees" && len(rest) == 3 && rest[1] == "refunds" && method == "POST":
		if obj, err = f.child("application_fee", rest[0], "fee_refund", rest[2], "fee"); err == nil {
			obj, err = f.updateMoney("fee_refund", rest[2], p, spec{"metadata": free}, "")
		}
	default:
		return nil, nil, false
	}
	return obj, err, true
}

func (f *Fake) newTransfer(amount int64, currency, dest, source, group string, meta object, description any) object {
	id := f.newID("tr")
	t := object{"id": id, "object": "transfer", "amount": amount, "amount_reversed": int64(0), "balance_transaction": nil,
		"created": f.now(), "currency": currency, "description": description, "destination": dest, "livemode": false,
		"metadata": meta, "reversed": false, "source_transaction": nullable(source), "transfer_group": nullable(group),
		ownerKey: ""}
	f.data.Objects[id] = t
	return t
}

func (f *Fake) createTransfer(p map[string]any) (object, *apiError) {
	if err := check(p, spec{"amount": nil, "currency": nil, "destination": nil, "description": nil, "metadata": free,
		"source_transaction": nil, "source_type": nil, "transfer_group": nil}); err != nil {
		return nil, err
	}
	amount, set, err := intParam(p, "amount")
	if err != nil {
		return nil, err
	}
	if !set {
		return nil, invalid("amount", "Missing required param: amount.")
	}
	if amount < 1 {
		return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", "amount", "This value must be greater than or equal to 1.")
	}
	currency := strings.ToLower(str(p, "currency"))
	if currency == "" {
		return nil, invalid("currency", "Missing required param: currency.")
	}
	dest := str(p, "destination")
	if dest == "" {
		return nil, invalid("destination", "Missing required param: destination.")
	}
	if st := str(p, "source_type"); st != "" {
		return nil, unsupportedValue("source_type", st)
	}
	a, ok := f.connected(dest)
	if !ok {
		return nil, fail(400, "invalid_request_error", "resource_missing", "destination", fmt.Sprintf("No such destination: '%s'", dest))
	}
	if f.capabilityObject(a, "transfers")["status"] != "active" && f.capabilityObject(a, "crypto_transfers")["status"] != "active" &&
		f.capabilityObject(a, "legacy_payments")["status"] != "active" {
		return nil, fail(400, "invalid_request_error", "", "destination",
			"Your destination account needs to have at least one of the following capabilities enabled: transfers, crypto_transfers, legacy_payments")
	}
	source := str(p, "source_transaction")
	if source != "" {
		ch, err := f.ref("charge", source, "source_transaction")
		if err != nil {
			return nil, err
		}
		if ch["currency"] != currency {
			return nil, fail(400, "invalid_request_error", "", "currency", fmt.Sprintf("The currency of source_transaction's balance transaction (%s) must be the same as the transfer currency (%s)", ch["currency"], currency))
		}
	}
	t := f.newTransfer(amount, currency, dest, source, str(p, "transfer_group"), metadata(p), nullable(str(p, "description")))
	f.emit("transfer.created", t)
	return t, nil
}

func (f *Fake) createReversal(id string, p map[string]any) (object, *apiError) {
	t, err := f.getKind("transfer", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, spec{"amount": nil, "description": nil, "metadata": free, "refund_application_fee": nil}); err != nil {
		return nil, err
	}
	left := jsonInt(t["amount"]) - jsonInt(t["amount_reversed"])
	amount, set, err := intParam(p, "amount")
	if err != nil {
		return nil, err
	}
	if !set {
		amount = left
	}
	if left == 0 {
		return nil, fail(400, "invalid_request_error", "", "", fmt.Sprintf("Transfer %s has already been fully reversed.", id))
	}
	if amount < 1 || amount > left {
		return nil, fail(400, "invalid_request_error", "", "amount",
			fmt.Sprintf("Transfer reversal amount (%d) is greater than the amount remaining on the transfer (%d).", amount, left))
	}
	refundFee, _, err := boolParam(p, "refund_application_fee")
	if err != nil {
		return nil, err
	}
	var fee object
	if refundFee {
		if source, _ := t["source_transaction"].(string); source != "" {
			if feeID, _ := f.data.Objects[source]["application_fee"].(string); feeID != "" {
				fee = f.data.Objects[feeID]
			}
		}
		if fee == nil {
			return nil, fail(400, "invalid_request_error", "", "refund_application_fee", fmt.Sprintf("Transfer %s did not come from a charge with an application fee.", id))
		}
	}
	r := f.reverse(t, amount, metadata(p), fee)
	return r, nil
}

func (f *Fake) reverse(t object, amount int64, meta object, fee object) object {
	id := f.newID("trr")
	r := object{"id": id, "object": "transfer_reversal", "amount": amount, "balance_transaction": nil, "created": f.now(),
		"currency": t["currency"], "destination_payment_refund": nil, "metadata": meta, "source_refund": nil,
		"transfer": t["id"], ownerKey: ""}
	f.data.Objects[id] = r
	t["amount_reversed"] = jsonInt(t["amount_reversed"]) + amount
	t["reversed"] = jsonInt(t["amount_reversed"]) == jsonInt(t["amount"])
	f.emit("transfer.reversed", t)
	if fee != nil {
		left := jsonInt(fee["amount"]) - jsonInt(fee["amount_refunded"])
		if n := min(left, jsonInt(fee["amount"])*amount/jsonInt(t["amount"])); n > 0 {
			f.refundFee(fee, n, object{})
		}
	}
	return r
}

func (f *Fake) newApplicationFee(amount int64, charge object, account string) object {
	id := f.newID("fee")
	fee := object{"id": id, "object": "application_fee", "account": account, "amount": amount, "amount_refunded": int64(0),
		"application": platformApplication, "balance_transaction": nil, "charge": charge["id"], "created": f.now(),
		"currency": charge["currency"], "fee_source": object{"type": "charge", "charge": charge["id"]}, "livemode": false,
		"originating_transaction": charge["id"], "refunded": false, ownerKey: ""}
	f.data.Objects[id] = fee
	return fee
}

func (f *Fake) createFeeRefund(id string, p map[string]any) (object, *apiError) {
	fee, err := f.getKind("application_fee", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, spec{"amount": nil, "metadata": free}); err != nil {
		return nil, err
	}
	left := jsonInt(fee["amount"]) - jsonInt(fee["amount_refunded"])
	amount, set, err := intParam(p, "amount")
	if err != nil {
		return nil, err
	}
	if !set {
		amount = left
	}
	if left == 0 {
		return nil, fail(400, "invalid_request_error", "", "", fmt.Sprintf("Application fee %s has already been refunded.", id))
	}
	if amount < 1 || amount > left {
		return nil, fail(400, "invalid_request_error", "", "amount",
			fmt.Sprintf("Refund amount (%d) is greater than the amount remaining on the application fee (%d).", amount, left))
	}
	return f.refundFee(fee, amount, metadata(p)), nil
}

func (f *Fake) refundFee(fee object, amount int64, meta object) object {
	id := f.newID("fr")
	r := object{"id": id, "object": "fee_refund", "amount": amount, "balance_transaction": nil, "created": f.now(),
		"currency": fee["currency"], "fee": fee["id"], "metadata": meta, ownerKey: ""}
	f.data.Objects[id] = r
	fee["amount_refunded"] = jsonInt(fee["amount_refunded"]) + amount
	fee["refunded"] = jsonInt(fee["amount_refunded"]) == jsonInt(fee["amount"])
	f.emit("application_fee.refunded", fee)
	return r
}

func (f *Fake) updateMoney(kind, id string, p map[string]any, s spec, event string) (object, *apiError) {
	obj, err := f.getKind(kind, id)
	if err != nil {
		return nil, err
	}
	if err := check(p, s); err != nil {
		return nil, err
	}
	before := f.render(obj)
	if d, ok := p["description"]; ok {
		obj["description"] = nullable(fmt.Sprint(d))
	}
	mergeMetadata(obj, p)
	if event != "" {
		if previous := changed(before, f.render(obj)); len(previous) > 0 {
			f.emitChange(event, obj, previous)
		}
	}
	return obj, nil
}

func (f *Fake) child(parentKind, parent, kind, id, field string) (object, *apiError) {
	if _, err := f.getKind(parentKind, parent); err != nil {
		return nil, err
	}
	obj, err := f.getKind(kind, id)
	if err != nil || obj[field] != parent {
		return nil, missing(kind, id)
	}
	return obj, nil
}

func (f *Fake) listChildren(parentKind, parent, prefix, kind, field, suffix string, p map[string]any) (object, *apiError) {
	if _, err := f.getKind(parentKind, parent); err != nil {
		return nil, err
	}
	if err := check(p, listParams); err != nil {
		return nil, err
	}
	var items []object
	for _, o := range f.ofKind(prefix, kind) {
		if o[field] == parent {
			items = append(items, o)
		}
	}
	return list("/v1/"+parentKind+"s/"+parent+suffix, items, p)
}

func (f *Fake) children(prefix, kind, field, parent, url string) object {
	var items []object
	for _, o := range f.allOfKind(prefix, kind) {
		if o[field] == parent {
			items = append(items, o)
		}
	}
	l, _ := list(url, items, map[string]any{"limit": "10"})
	l["total_count"] = int64(len(items))
	return f.render(l)
}

func (f *Fake) renderConnect(out object) {
	switch out["object"] {
	case "account":
		f.renderAccount(out)
	case "account_link":
		f.renderAccountLink(out)
	case "transfer":
		out["reversals"] = f.children("trr", "transfer_reversal", "transfer", out["id"].(string), "/v1/transfers/"+out["id"].(string)+"/reversals")
	case "application_fee":
		out["refunds"] = f.children("fr", "fee_refund", "fee", out["id"].(string), "/v1/application_fees/"+out["id"].(string)+"/refunds")
	}
}

func (f *Fake) balance() object {
	me := f.conn.acting
	totals := map[string]int64{}
	add := func(currency any, n int64) {
		totals[fmt.Sprint(currency)] += n
	}
	for _, o := range f.data.Objects {
		switch o["object"] {
		case "charge":
			if f.ownerOf(o) == me && o["status"] == "succeeded" {
				add(o["currency"], capturedAmount(o)-jsonInt(o["amount_refunded"]))
			}
		case "transfer":
			net := jsonInt(o["amount"]) - jsonInt(o["amount_reversed"])
			switch {
			case me == "":
				add(o["currency"], -net)
			case o["destination"] == me:
				add(o["currency"], net)
			}
		case "application_fee":
			net := jsonInt(o["amount"]) - jsonInt(o["amount_refunded"])
			switch {
			case me == "":
				add(o["currency"], net)
			case o["account"] == me:
				add(o["currency"], -net)
			}
		}
	}
	if len(totals) == 0 {
		totals["usd"] = 0
	}
	currencies := make([]string, 0, len(totals))
	for c := range totals {
		currencies = append(currencies, c)
	}
	sort.Strings(currencies)
	var available, pending []any
	for _, c := range currencies {
		available = append(available, object{"amount": totals[c], "currency": c, "source_types": object{"card": totals[c]}})
		pending = append(pending, object{"amount": int64(0), "currency": c, "source_types": object{"card": int64(0)}})
	}
	return object{"object": "balance", "available": available, "pending": pending, "livemode": false}
}
