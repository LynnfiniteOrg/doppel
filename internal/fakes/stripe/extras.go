package stripe

func (f *Fake) routeExtra(method string, parts []string, p map[string]any) (obj object, err *apiError, ok bool) {
	resource, rest := parts[0], parts[1:]
	if resource == "billing_portal" && len(rest) > 0 {
		resource, rest = resource+"/"+rest[0], rest[1:]
	}
	switch {
	case resource == "coupons" && len(rest) == 0 && method == "POST":
		obj, err = f.createCoupon(p)
	case resource == "coupons" && len(rest) == 1 && method == "GET":
		if err = check(p, retrieveParams); err == nil {
			obj, err = f.getKind("coupon", rest[0])
		}
	case resource == "coupons" && len(rest) == 1 && method == "DELETE":
		obj, err = f.deleteCoupon(rest[0], p)
	case resource == "webhook_endpoints" && len(rest) == 0 && method == "POST":
		obj, err = f.createEndpoint(p)
	case resource == "webhook_endpoints" && len(rest) == 0 && method == "GET":
		obj, err = f.listOf("/v1/webhook_endpoints", "we", "webhook_endpoint", p, retrieveParams, nil)
	case resource == "webhook_endpoints" && len(rest) == 1 && method == "GET":
		if err = check(p, retrieveParams); err == nil {
			obj, err = f.getKind("webhook_endpoint", rest[0])
		}
	case resource == "webhook_endpoints" && len(rest) == 1 && method == "POST":
		obj, err = f.updateEndpoint(rest[0], p)
	case resource == "webhook_endpoints" && len(rest) == 1 && method == "DELETE":
		obj, err = f.deleteEndpoint(rest[0], p)
	case resource == "billing_portal/configurations" && len(rest) == 1 && method == "POST":
		obj, err = f.updatePortalConfig(rest[0], p)
	case resource == "setup_intents" && len(rest) == 1 && method == "GET":
		obj, err = f.getSetupIntent(rest[0], p)
	case resource == "payment_methods" && len(rest) == 2 && rest[1] == "attach" && method == "POST":
		obj, err = f.attachPaymentMethod(rest[0], p)
	default:
		return nil, nil, false
	}
	return obj, err, true
}

func (f *Fake) renderExtras(out object) {
	switch out["object"] {
	case "payment_intent":
		f.renderIntent(out)
	case "coupon":
		out["valid"] = f.couponValid(out)
	case "billing_portal.configuration":
		renderPortalConfig(out)
	case "checkout.session":
		renderSession(out)
	}
	f.renderConnect(out)
}
