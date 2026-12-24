package stripe

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

func (f *Fake) createCoupon(p object) (object, *apiError) {
	if err := check(p, spec{"id": nil, "name": nil, "duration": nil, "duration_in_months": nil, "amount_off": nil, "percent_off": nil, "currency": nil, "max_redemptions": nil, "redeem_by": nil, "metadata": free}); err != nil {
		return nil, err
	}
	duration, err := oneOf(p, "duration", "once", "forever", "repeating")
	if err != nil {
		return nil, err
	}
	if duration == "" {
		return nil, invalid("duration", "Missing required param: duration.")
	}
	months, hasMonths, err := intParam(p, "duration_in_months")
	if err != nil {
		return nil, err
	}
	if duration == "repeating" && (!hasMonths || months < 1) {
		return nil, invalid("duration_in_months", "A repeating coupon requires duration_in_months greater than zero.")
	}
	if duration != "repeating" && hasMonths {
		return nil, fail(400, "invalid_request_error", "", "duration_in_months", "duration_in_months is only valid for repeating coupons.")
	}
	amount, hasAmount, err := intParam(p, "amount_off")
	if err != nil {
		return nil, err
	}
	_, hasPercent := p["percent_off"]
	if hasAmount == hasPercent {
		return nil, fail(400, "invalid_request_error", "", "percent_off", "You must specify exactly one of amount_off and percent_off.")
	}
	var percent any
	if hasPercent {
		n, err := strconv.ParseFloat(fmt.Sprint(p["percent_off"]), 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 || n > 100 {
			return nil, fail(400, "invalid_request_error", "", "percent_off", "percent_off must be greater than 0 and at most 100.")
		}
		percent = n
	}
	currency := strings.ToLower(str(p, "currency"))
	if hasAmount && amount < 1 {
		return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", "amount_off", "amount_off must be greater than zero.")
	}
	if hasAmount && currency == "" {
		return nil, invalid("currency", "Missing required param: currency.")
	}
	if !hasAmount && currency != "" {
		return nil, fail(400, "invalid_request_error", "", "currency", "currency is only valid with amount_off.")
	}
	maxRedemptions, hasMax, err := intParam(p, "max_redemptions")
	if err != nil {
		return nil, err
	}
	if hasMax && maxRedemptions < 1 {
		return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", "max_redemptions", "max_redemptions must be greater than zero.")
	}
	redeemBy, hasRedeemBy, err := intParam(p, "redeem_by")
	if err != nil {
		return nil, err
	}
	if hasRedeemBy && redeemBy <= f.now() {
		return nil, fail(400, "invalid_request_error", "", "redeem_by", "redeem_by must be in the future.")
	}
	id := str(p, "id")
	if id == "" {
		id = f.newID("coupon")
	}
	if _, exists := f.data.Objects[id]; exists {
		return nil, fail(400, "invalid_request_error", "resource_already_exists", "id", "Coupon already exists.")
	}
	c := object{"id": id, "object": "coupon", "created": f.now(), "livemode": false, "name": nullable(str(p, "name")), "metadata": metadata(p),
		"duration": duration, "duration_in_months": nil, "amount_off": nil, "percent_off": percent, "currency": nullable(currency),
		"max_redemptions": nil, "redeem_by": nil, "times_redeemed": int64(0), "valid": true}
	if hasAmount {
		c["amount_off"] = amount
	}
	if hasMonths {
		c["duration_in_months"] = months
	}
	if hasMax {
		c["max_redemptions"] = maxRedemptions
	}
	if hasRedeemBy {
		c["redeem_by"] = redeemBy
	}
	f.data.Objects[id] = c
	return c, nil
}

func (f *Fake) couponValid(c object) bool {
	if at, ok := integer(c["redeem_by"]); ok && at <= f.now() {
		return false
	}
	if n, ok := integer(c["max_redemptions"]); ok && jsonInt(c["times_redeemed"]) >= n {
		return false
	}
	return c["deleted"] != true
}

func (f *Fake) deleteCoupon(id string, p object) (object, *apiError) {
	if err := check(p, retrieveParams); err != nil {
		return nil, err
	}
	if _, err := f.getKind("coupon", id); err != nil {
		return nil, err
	}
	delete(f.data.Objects, id)
	f.markCouponDeleted(id)
	return object{"id": id, "object": "coupon", "deleted": true}, nil
}

func couponAmount(c object, subtotal int64) int64 {
	if c == nil {
		return 0
	}
	if amount, ok := integer(c["amount_off"]); ok {
		return min(subtotal, amount)
	}
	percent, _ := strconv.ParseFloat(fmt.Sprint(c["percent_off"]), 64)
	return min(subtotal, int64(math.Round(float64(subtotal)*percent/100)))
}

func (f *Fake) applySessionDiscount(s object) *apiError {
	c := mapParam(s, hidden+"coupon")
	if c == nil {
		return nil
	}
	if c["currency"] != nil && c["currency"] != s["currency"] {
		return fail(400, "invalid_request_error", "", "discounts[0][coupon]", "Coupon and prices must have the same currency.")
	}
	amount := couponAmount(c, jsonInt(s["amount_subtotal"]))
	s["amount_total"] = jsonInt(s["amount_subtotal"]) - amount
	s["total_details"].(object)["amount_discount"] = amount
	s["discounts"] = []any{object{"coupon": c["id"], "promotion_code": nil}}
	remaining, total := amount, jsonInt(s["amount_subtotal"])
	for _, raw := range listParam(s[hidden+"line_items"]) {
		it := raw.(object)
		line := jsonInt(it["amount"])
		off := int64(0)
		if total > 0 {
			off = min(line, int64(math.Round(float64(remaining)*float64(line)/float64(total))))
		}
		it[hidden+"discount"] = off
		remaining -= off
		total -= line
	}
	return nil
}

func (f *Fake) newDiscount(c object, customer, subscription string) object {
	var end any
	if c["duration"] == "repeating" {
		end = f.clock().AddDate(0, int(jsonInt(c["duration_in_months"])), 0).Unix()
	}
	d := object{"id": f.newID("di"), "object": "discount", "coupon": copyValue(c), "customer": nullable(customer), "subscription": nullable(subscription), "start": f.now(), "end": end, "checkout_session": nil, "invoice": nil, "invoice_item": nil, "promotion_code": nil}
	if stored := f.data.Objects[str(c, "id")]; stored != nil {
		stored["times_redeemed"] = jsonInt(stored["times_redeemed"]) + 1
		stored["valid"] = f.couponValid(stored)
	}
	return d
}

func invoiceDiscount(inv object, discount object, amount int64) {
	if discount == nil {
		return
	}
	inv["discount"] = copyValue(discount)
	inv["discounts"] = []any{discount["id"]}
	inv["total_discount_amounts"] = []any{object{"amount": amount, "discount": discount["id"]}}
	inv["total"] = jsonInt(inv["subtotal"]) - amount
	remaining, total := amount, jsonInt(inv["subtotal"])
	for _, raw := range inv["lines"].(object)["data"].([]any) {
		line := raw.(object)
		subtotal := jsonInt(line["amount"])
		off := int64(0)
		if total > 0 {
			off = min(subtotal, int64(math.Round(float64(remaining)*float64(subtotal)/float64(total))))
		}
		line["discount_amounts"] = []any{object{"amount": off, "discount": discount["id"]}}
		remaining -= off
		total -= subtotal
	}
}
