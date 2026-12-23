package stripe

func (f *Fake) getSetupIntent(id string, p map[string]any) (object, *apiError) {
	if err := check(p, retrieveParams); err != nil {
		return nil, err
	}
	return f.getKind("setup_intent", id)
}

func (f *Fake) attachPaymentMethod(id string, p map[string]any) (object, *apiError) {
	if err := check(p, spec{"customer": nil}); err != nil {
		return nil, err
	}
	customer := str(p, "customer")
	if customer == "" {
		return nil, invalid("customer", "Missing required param: customer.")
	}
	if _, err := f.ref("customer", customer, "customer"); err != nil {
		return nil, err
	}
	pm, ok := f.data.Objects[id]
	if !ok || pm["object"] != "payment_method" {
		if _, known := testCards[id]; !known && !contains(unsupportedCards, id) {
			return nil, missing("payment_method", id)
		}
		created, err := f.paymentMethod(id, customer, "payment_method")
		if err != nil {
			return nil, err
		}
		f.emit("payment_method.attached", created)
		return created, nil
	}
	switch pm["customer"] {
	case customer:
		return pm, nil
	case nil:
		pm["customer"] = customer
		f.emit("payment_method.attached", pm)
		return pm, nil
	}
	return nil, fail(400, "invalid_request_error", "payment_method_unexpected_state", "",
		"The payment method you provided has already been attached to a customer.")
}
