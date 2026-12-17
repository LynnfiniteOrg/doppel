package stripe

import "sort"

func portalFeatureDefaults() object {
	return object{
		"customer_update":       object{"enabled": false, "allowed_updates": []any{}},
		"invoice_history":       object{"enabled": false},
		"payment_method_update": object{"enabled": false},
		"subscription_cancel": object{"enabled": false, "mode": "at_period_end", "proration_behavior": "none",
			"cancellation_reason": object{"enabled": false, "options": []any{}}},
		"subscription_pause": object{"enabled": false},
		"subscription_update": object{"enabled": false, "default_allowed_updates": []any{}, "proration_behavior": "none",
			"products": []any{}, "schedule_at_period_end": object{"conditions": []any{}}},
	}
}

func mergeFeatures(features object, given map[string]any) {
	names := make([]string, 0, len(given))
	for name := range given {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		g, _ := given[name].(map[string]any)
		feature, _ := features[name].(map[string]any)
		if feature == nil {
			feature = object{}
			features[name] = feature
		}
		for k, v := range g {
			if sub, ok := v.(map[string]any); ok && k != "products" {
				if existing, ok := feature[k].(map[string]any); ok {
					for sk, sv := range sub {
						existing[sk] = typedForm(sk, sv)
					}
					continue
				}
			}
			if k == "products" {
				items := []any{}
				for _, item := range listParam(v) {
					items = append(items, typedForm("", item))
				}
				feature[k] = items
				continue
			}
			feature[k] = typedForm(k, v)
		}
	}
}

func (f *Fake) updatePortalConfig(id string, p map[string]any) (object, *apiError) {
	c, err := f.getKind("billing_portal.configuration", id)
	if err != nil {
		return nil, err
	}
	if err := check(p, spec{"active": nil, "business_profile": spec{"headline": nil, "privacy_policy_url": nil, "terms_of_service_url": nil},
		"features": portalFeatures, "default_return_url": nil, "metadata": free, "login_page": spec{"enabled": nil}}); err != nil {
		return nil, err
	}
	active, activeSet, err := boolParam(p, "active")
	if err != nil {
		return nil, err
	}
	if err := checkFeatureBooleans(mapParam(p, "features")); err != nil {
		return nil, err
	}
	var login, loginSet bool
	if lp := mapParam(p, "login_page"); lp != nil {
		if login, loginSet, err = boolParam(lp, "enabled"); err != nil {
			return nil, err
		}
	}
	if activeSet && !active && c["is_default"] == true {
		return nil, fail(400, "invalid_request_error", "", "active", "You cannot deactivate your default configuration.")
	}
	if activeSet {
		c["active"] = active
	}
	if bp := mapParam(p, "business_profile"); bp != nil {
		profile, _ := c["business_profile"].(map[string]any)
		if profile == nil {
			profile = object{}
			c["business_profile"] = profile
		}
		for _, k := range []string{"headline", "privacy_policy_url", "terms_of_service_url"} {
			if v, ok := bp[k].(string); ok {
				profile[k] = nullable(v)
			}
		}
	}
	if v, ok := p["default_return_url"].(string); ok {
		c["default_return_url"] = nullable(v)
	}
	if given := mapParam(p, "features"); given != nil {
		features, _ := c["features"].(map[string]any)
		if features == nil {
			features = portalFeatureDefaults()
		}
		mergeFeatures(features, given)
		c["features"] = features
	}
	if loginSet {
		c["login_page"] = object{"enabled": login, "url": nil}
	}
	mergeMetadata(c, p)
	c["updated"] = f.now()
	return c, nil
}

func checkFeatureBooleans(features map[string]any) *apiError {
	names := make([]string, 0, len(features))
	for name := range features {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		feature, _ := features[name].(map[string]any)
		if _, _, err := boolParam(feature, "enabled"); err != nil {
			err.body["error"].(map[string]any)["param"] = "features[" + name + "][enabled]"
			return err
		}
	}
	return nil
}

func renderPortalConfig(out object) {
	features, _ := out["features"].(map[string]any)
	if features == nil {
		return
	}
	for name, def := range portalFeatureDefaults() {
		feature, ok := features[name].(map[string]any)
		if !ok {
			features[name] = def
			continue
		}
		for k, v := range def.(map[string]any) {
			if _, ok := feature[k]; !ok {
				feature[k] = v
			}
		}
	}
	if _, ok := out["name"]; !ok {
		out["name"] = nil
	}
}
