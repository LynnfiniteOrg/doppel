package stripe

import "fmt"

func customerDefaults(id string) object {
	return object{
		"address": nil, "balance": int64(0), "currency": nil, "default_source": nil, "delinquent": false,
		"discount": nil, "invoice_prefix": invoicePrefix(id), "next_invoice_sequence": int64(1), "phone": nil,
		"preferred_locales": []any{}, "shipping": nil, "tax_exempt": "none", "test_clock": nil,
		"invoice_settings": object{"custom_fields": nil, "default_payment_method": nil, "footer": nil, "rendering_options": nil},
	}
}

func invoicePrefix(id string) string {
	return fmt.Sprintf("%08X", seq(id))
}

func (f *Fake) renderCustomer(out object) {
	id, _ := out["id"].(string)
	for k, v := range customerDefaults(id) {
		if _, ok := out[k]; !ok {
			out[k] = v
		}
	}
}

func (f *Fake) customerSubscriptions(customer string) object {
	var subs []object
	for _, s := range f.ofKind("sub", "subscription") {
		if s["customer"] == customer && s["status"] != "canceled" && s["status"] != "incomplete_expired" {
			subs = append(subs, s)
		}
	}
	l, _ := list("/v1/customers/"+customer+"/subscriptions", subs, map[string]any{})
	l["total_count"] = int64(len(subs))
	return f.render(l)
}
