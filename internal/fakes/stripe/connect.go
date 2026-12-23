package stripe

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const ownerKey = hidden + "account"

const platformApplication = "ca_doppel_platform"

type connectRequest struct {
	acting string
	before map[string]bool
}

func (f *Fake) ownerOf(obj object) string {
	if s, ok := obj[ownerKey].(string); ok {
		return s
	}
	if f.conn.before != nil {
		if id, _ := obj["id"].(string); id != "" && !f.conn.before[id] {
			return f.conn.acting
		}
	}
	return ""
}

func (f *Fake) visible(obj object) bool { return f.ownerOf(obj) == f.conn.acting }

func (f *Fake) allOfKind(prefix, kind string) []object {
	var out []object
	for id, obj := range f.data.Objects {
		if strings.HasPrefix(id, prefix+"_") && obj["object"] == kind {
			out = append(out, obj)
		}
	}
	sortNewestFirst(out)
	return out
}

func (f *Fake) eventAccount(obj object) string {
	switch obj["object"] {
	case "account":
		id, _ := obj["id"].(string)
		return id
	case "capability":
		id, _ := obj["account"].(string)
		return id
	}
	return f.ownerOf(obj)
}

func (f *Fake) answerAs(header, auth, method, path string, params map[string]any, key string) (acting string, status int, body, newest []byte, replayed bool) {
	if strings.HasPrefix(path, "/oauth/") {
		status, body = f.oauth(method, path, params)
		return "", status, body, nil, false
	}
	acting, apiErr := f.actingAccount(header, auth)
	if apiErr == nil && acting != "" {
		apiErr = platformOnly(method, path)
	}
	if apiErr != nil {
		status, body, _ = errorAnswer(apiErr)
		return acting, status, body, nil, false
	}
	if acting == "" {
		status, body, newest, replayed = f.answer(method, path, params, key)
		return "", status, body, newest, replayed
	}
	if key != "" {
		key = acting + "/" + key
	}
	end := f.actAs(acting)
	status, body, newest, replayed = f.answer(method, path, params, key)
	end()
	return acting, status, body, newest, replayed
}

func (f *Fake) actAs(account string) func() {
	if account == "" {
		return func() {}
	}
	before := make(map[string]bool, len(f.data.Objects))
	for id := range f.data.Objects {
		before[id] = true
	}
	f.conn = connectRequest{acting: account, before: before}
	return func() {
		for id, obj := range f.data.Objects {
			if !before[id] {
				if _, owned := obj[ownerKey]; !owned {
					obj[ownerKey] = account
				}
			}
		}
		f.conn = connectRequest{}
	}
}

func errorAnswer(e *apiError) (int, []byte, bool) {
	return e.status, mustJSON(e.body), false
}

func accountInvalid(id string) *apiError {
	return fail(403, "invalid_request_error", "account_invalid", "",
		fmt.Sprintf("The provided key 'sk_test_********' does not have access to account '%s' (or that account does not exist). Application access may have been revoked.", id))
}

func (f *Fake) actingAccount(header, auth string) (string, *apiError) {
	token := strings.TrimPrefix(auth, "Bearer ")
	if strings.HasPrefix(token, oauthTokenPrefix) {
		id := strings.TrimPrefix(token, oauthTokenPrefix)
		a, ok := f.connected(id)
		if !ok || a[hidden+"oauth"] != true {
			return "", fail(401, "invalid_request_error", "", "", "Invalid API Key provided: "+token[:len(oauthTokenPrefix)]+"********")
		}
		if header != "" && header != id {
			return "", accountInvalid(header)
		}
		return id, nil
	}
	if header == "" {
		return "", nil
	}
	if _, ok := f.connected(header); !ok {
		return "", accountInvalid(header)
	}
	return header, nil
}

func platformOnly(method, path string) *apiError {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 {
		return nil
	}
	switch parts[1] {
	case "accounts", "account_links", "account_sessions", "transfers", "application_fees", "webhook_endpoints":
		return fail(400, "invalid_request_error", "", "",
			fmt.Sprintf("doppel's fake Stripe does not support %s %s with the Stripe-Account header (acting for a connected account); the platform makes this call", method, path))
	}
	return nil
}

func (f *Fake) connected(id string) (object, bool) {
	a, ok := f.data.Objects[id]
	if !ok || a["object"] != "account" || !strings.HasPrefix(id, "acct_") || a[hidden+"deauthorized"] == true {
		return nil, false
	}
	return a, true
}

func (f *Fake) routeConnect(method string, parts []string, p map[string]any) (obj object, err *apiError, ok bool) {
	resource, rest := parts[0], parts[1:]
	switch {
	case resource == "account" && len(rest) == 0 && method == "GET":
		if f.conn.acting == "" {
			return nil, nil, false
		}
		if err = check(p, retrieveParams); err == nil {
			obj, _ = f.connected(f.conn.acting)
		}
	case resource == "accounts" && len(rest) == 0 && method == "POST":
		obj, err = f.createAccount(p)
	case resource == "accounts" && len(rest) == 0 && method == "GET":
		obj, err = f.listAccounts(p)
	case resource == "accounts" && len(rest) == 1 && method == "GET":
		if err = check(p, retrieveParams); err == nil {
			obj, err = f.account(rest[0])
		}
	case resource == "accounts" && len(rest) == 1 && method == "POST":
		obj, err = f.updateAccount(rest[0], p)
	case resource == "accounts" && len(rest) == 1 && method == "DELETE":
		obj, err = f.deleteAccount(rest[0], p)
	case resource == "accounts" && len(rest) == 2 && rest[1] == "capabilities" && method == "GET":
		obj, err = f.listCapabilities(rest[0], p)
	case resource == "accounts" && len(rest) == 3 && rest[1] == "capabilities" && method == "GET":
		if err = check(p, retrieveParams); err == nil {
			obj, err = f.capability(rest[0], rest[2])
		}
	case resource == "accounts" && len(rest) == 3 && rest[1] == "capabilities" && method == "POST":
		obj, err = f.updateCapability(rest[0], rest[2], p)
	case resource == "accounts" && len(rest) == 2 && rest[1] == "login_links" && method == "POST":
		obj, err = f.createLoginLink(rest[0], p)
	case resource == "accounts" && len(rest) >= 2 && (rest[1] == "external_accounts" || rest[1] == "persons" || rest[1] == "people" || rest[1] == "reject"):
		return nil, fail(404, "invalid_request_error", "", "", fmt.Sprintf("doppel's fake Stripe does not support %s /v1/accounts/{account}/%s (Connect's %s)", method, rest[1], rest[1])), true
	case resource == "account_links" && len(rest) == 0 && method == "POST":
		obj, err = f.createAccountLink(p)
	case resource == "account_sessions" && len(rest) == 0 && method == "POST":
		obj, err = f.createAccountSession(p)
	default:
		return f.routeMoney(method, parts, p)
	}
	return obj, err, true
}

var capabilityNames = strings.Fields("acss_debit_payments affirm_payments afterpay_clearpay_payments alma_payments amazon_pay_payments app_distribution au_becs_debit_payments bacs_debit_payments bancontact_payments bank_transfer_payments billie_payments bizum_payments blik_payments blik_recurring_payments boleto_payments card_issuing card_payments cartes_bancaires_payments cashapp_payments crypto_payments eps_payments fpx_payments gb_bank_transfer_payments giropay_payments grabpay_payments ideal_payments india_international_payments jcb_payments jp_bank_transfer_payments kakao_pay_payments klarna_payments konbini_payments kr_card_payments legacy_payments link_payments mb_way_payments mobilepay_payments multibanco_payments mx_bank_transfer_payments naver_pay_payments nz_bank_account_becs_debit_payments oxxo_payments pay_by_bank_payments payco_payments paynow_payments paypay_payments payto_payments pix_payments promptpay_payments revolut_pay_payments samsung_pay_payments satispay_payments scalapay_payments sepa_bank_transfer_payments sepa_debit_payments sequra_payments sofort_payments sunbit_payments swish_payments transfers treasury twint_payments upi_payments us_bank_account_ach_payments us_bank_transfer_payments wero_payments zip_payments")

var capabilitiesSpec = func() spec {
	s := spec{}
	for _, name := range capabilityNames {
		s[name] = spec{"requested": nil}
	}
	return s
}()

var businessProfileSpec = spec{"mcc": nil, "name": nil, "product_description": nil, "support_address": free,
	"support_email": nil, "support_phone": nil, "support_url": nil, "url": nil, "annual_revenue": free,
	"estimated_worker_count": nil, "minority_owned_business_designation": free, "monthly_estimated_revenue": free}

var accountSettingsSpec = spec{
	"payouts":   spec{"schedule": spec{"interval": nil, "delay_days": nil, "weekly_anchor": nil, "monthly_anchor": nil}, "statement_descriptor": nil, "debit_negative_balances": nil},
	"payments":  spec{"statement_descriptor": nil, "statement_descriptor_kana": nil, "statement_descriptor_kanji": nil},
	"branding":  spec{"icon": nil, "logo": nil, "primary_color": nil, "secondary_color": nil},
	"dashboard": spec{"display_name": nil, "timezone": nil},
}

var accountUpdateSpec = spec{"business_profile": businessProfileSpec, "business_type": nil, "capabilities": capabilitiesSpec,
	"company": free, "individual": free, "default_currency": nil, "email": nil, "metadata": free,
	"settings": accountSettingsSpec, "tos_acceptance": spec{"date": nil, "ip": nil, "user_agent": nil, "service_agreement": nil},
	"external_account": free, "documents": free, "account_token": free, "groups": free}

var accountCreateSpec = merge(accountUpdateSpec, spec{"type": nil, "country": nil,
	"controller": spec{"fees": spec{"payer": nil}, "losses": spec{"payments": nil}, "requirement_collection": nil,
		"stripe_dashboard": spec{"type": nil}}})

var onboardingRequirements = []string{"business_profile.mcc", "business_profile.url", "business_type",
	"external_account", "representative.first_name", "representative.last_name", "tos_acceptance.date", "tos_acceptance.ip"}

var currencyCode = regexp.MustCompile(`^[a-z]{3}$`)

func (f *Fake) createAccount(p map[string]any) (object, *apiError) {
	if err := check(p, accountCreateSpec); err != nil {
		return nil, err
	}
	if err := refuseAccountParams(p); err != nil {
		return nil, err
	}
	typ, err := oneOf(p, "type", "standard", "express", "custom")
	if err != nil {
		return nil, err
	}
	if typ != "" && p["controller"] != nil {
		return nil, fail(400, "invalid_request_error", "", "controller", "You may only specify one of these parameters: controller, type.")
	}
	controller, err := controllerOf(typ, mapParam(p, "controller"))
	if err != nil {
		return nil, err
	}
	if typ == "" {
		typ = "none"
		if p["controller"] == nil {
			typ = "standard"
		}
	}
	country := str(p, "country")
	if country == "" {
		country = "US"
	}
	if !shippingCountries[country] {
		return nil, fail(400, "invalid_request_error", "", "country", fmt.Sprintf("Country '%s' is unknown. Try using a 2-character alphanumeric country code instead, such as 'US', 'EG', or 'GB'.", country))
	}
	currency := strings.ToLower(str(p, "default_currency"))
	if currency == "" {
		currency = defaultCurrency(country)
	}
	values, err := accountValues(p)
	if err != nil {
		return nil, err
	}
	id := f.newID("acct")
	a := object{
		"id": id, "object": "account", "type": typ, "country": country, "default_currency": currency,
		"created": f.now(), "email": nil, "business_type": nil, "metadata": metadata(p),
		"charges_enabled": false, "payouts_enabled": false, "details_submitted": false, "controller": controller,
		"business_profile": object{"mcc": nil, "name": nil, "product_description": nil, "support_address": nil,
			"support_email": nil, "support_phone": nil, "support_url": nil, "url": nil},
		"settings": object{
			"branding":  object{"icon": nil, "logo": nil, "primary_color": nil, "secondary_color": nil},
			"dashboard": object{"display_name": nil, "timezone": "Etc/UTC"},
			"payments":  object{"statement_descriptor": nil},
			"payouts":   object{"debit_negative_balances": false, "schedule": object{"delay_days": int64(2), "interval": "daily"}, "statement_descriptor": nil},
		},
		"tos_acceptance":        object{"date": nil, "ip": nil, "user_agent": nil},
		"external_accounts":     object{"object": "list", "data": []any{}, "has_more": false, "total_count": int64(0), "url": "/v1/accounts/" + id + "/external_accounts"},
		hidden + "capabilities": object{},
	}
	f.applyAccount(a, values)
	f.fillStatementDescriptor(a, p)
	if _, ok := p["capabilities"]; !ok && typ == "standard" {
		a[hidden+"capabilities"] = object{"card_payments": object{"requested": true, "requested_at": f.now()},
			"transfers": object{"requested": true, "requested_at": f.now()}}
	}
	f.data.Objects[id] = a
	return a, nil
}

func refuseAccountParams(p map[string]any) *apiError {
	for _, k := range []string{"external_account", "documents", "account_token", "groups"} {
		if _, ok := p[k]; ok {
			return fail(400, "invalid_request_error", "", k, fmt.Sprintf("doppel's fake Stripe does not support %s on connected accounts", k))
		}
	}
	return nil
}

func defaultCurrency(country string) string {
	switch country {
	case "US":
		return "usd"
	case "GB":
		return "gbp"
	case "CA":
		return "cad"
	case "AU":
		return "aud"
	case "JP":
		return "jpy"
	case "AT", "BE", "CY", "DE", "EE", "ES", "FI", "FR", "GR", "HR", "IE", "IT", "LT", "LU", "LV", "MT", "NL", "PT", "SI", "SK":
		return "eur"
	}
	return "usd"
}

func controllerOf(typ string, given map[string]any) (object, *apiError) {
	c := object{"type": "application", "is_controller": true}
	switch typ {
	case "standard", "":
		c["requirement_collection"], c["fees"], c["losses"], c["stripe_dashboard"] = "stripe", object{"payer": "account"}, object{"payments": "stripe"}, object{"type": "full"}
	case "express":
		c["requirement_collection"], c["fees"], c["losses"], c["stripe_dashboard"] = "stripe", object{"payer": "application_express"}, object{"payments": "application"}, object{"type": "express"}
	case "custom":
		c["requirement_collection"], c["fees"], c["losses"], c["stripe_dashboard"] = "application", object{"payer": "application_custom"}, object{"payments": "application"}, object{"type": "none"}
	}
	if given == nil {
		return c, nil
	}
	values := []struct {
		parent, key, field string
		allowed            []string
	}{
		{"fees", "payer", "fees", []string{"account", "application"}},
		{"losses", "payments", "losses", []string{"application", "stripe"}},
		{"stripe_dashboard", "type", "stripe_dashboard", []string{"express", "full", "none"}},
	}
	for _, v := range values {
		got, err := oneOf(mapParam(given, v.parent), v.key, v.allowed...)
		if err != nil {
			err.body["error"].(object)["param"] = "controller[" + v.parent + "][" + v.key + "]"
			return nil, err
		}
		if got != "" {
			c[v.field] = object{v.key: got}
		}
	}
	rc, err := oneOf(given, "requirement_collection", "application", "stripe")
	if err != nil {
		return nil, err
	}
	if rc != "" {
		c["requirement_collection"] = rc
	}
	return c, nil
}

func accountValues(p map[string]any) (object, *apiError) {
	out := object{}
	if v, ok := p["email"]; ok {
		out["email"] = nullable(fmt.Sprint(v))
	}
	if _, ok := p["business_type"]; ok {
		bt, err := oneOf(p, "business_type", "company", "government_entity", "individual", "non_profit")
		if err != nil {
			return nil, err
		}
		out["business_type"] = nullable(bt)
	}
	if c, ok := p["default_currency"]; ok {
		cur := strings.ToLower(fmt.Sprint(c))
		if !currencyCode.MatchString(cur) {
			return nil, fail(400, "invalid_request_error", "", "default_currency", fmt.Sprintf("Invalid currency: %s", c))
		}
		out["default_currency"] = cur
	}
	for name, raw := range mapParam(p, "capabilities") {
		requested, _, err := boolParam(raw.(map[string]any), "requested")
		if err != nil {
			return nil, fail(400, "invalid_request_error", "parameter_invalid_boolean", "capabilities["+name+"][requested]", fmt.Sprintf("Invalid boolean: %v", raw.(map[string]any)["requested"]))
		}
		out["capability."+name] = requested
	}
	for _, k := range []string{"business_profile", "company", "individual", "settings", "tos_acceptance"} {
		if m := mapParam(p, k); m != nil {
			out[k] = m
		}
	}
	return out, nil
}

func (f *Fake) applyAccount(a object, values object) {
	caps := a[hidden+"capabilities"].(map[string]any)
	for k, v := range values {
		switch {
		case strings.HasPrefix(k, "capability."):
			name := strings.TrimPrefix(k, "capability.")
			c, _ := caps[name].(map[string]any)
			if c == nil {
				c = object{}
				caps[name] = c
			}
			c["requested"] = v
			if v == true && c["requested_at"] == nil {
				c["requested_at"] = f.now()
			}
		case k == "business_profile" || k == "settings" || k == "tos_acceptance":
			existing, _ := a[k].(map[string]any)
			if existing == nil {
				existing = object{}
			}
			mergeTyped(existing, v.(map[string]any))
			a[k] = existing
		default:
			a[k] = v
		}
	}
}

func mergeTyped(dst, src map[string]any) {
	for k, v := range src {
		if m, ok := v.(map[string]any); ok {
			d, _ := dst[k].(map[string]any)
			if d == nil {
				d = object{}
			}
			mergeTyped(d, m)
			dst[k] = d
			continue
		}
		switch x := v.(type) {
		case string:
			if n, ok := integer(x); ok && (k == "delay_days" || k == "monthly_anchor" || k == "estimated_worker_count" || k == "date") {
				dst[k] = n
			} else if x == "true" || x == "false" {
				dst[k] = x == "true"
			} else {
				dst[k] = x
			}
		default:
			dst[k] = v
		}
	}
}

func (f *Fake) account(id string) (object, *apiError) {
	a, ok := f.connected(id)
	if !ok {
		return nil, missing("account", id)
	}
	return a, nil
}

func (f *Fake) listAccounts(p map[string]any) (object, *apiError) {
	if err := check(p, merge(listParams, spec{"created": free})); err != nil {
		return nil, err
	}
	if _, ok := p["created"]; ok {
		return nil, unsupportedValue("created", fmt.Sprint(p["created"]))
	}
	var items []object
	for _, a := range f.allOfKind("acct", "account") {
		if _, ok := f.connected(a["id"].(string)); ok {
			items = append(items, a)
		}
	}
	return list("/v1/accounts", items, p)
}

func (f *Fake) updateAccount(id string, p map[string]any) (object, *apiError) {
	a, err := f.account(id)
	if err != nil {
		return nil, err
	}
	if err := check(p, accountUpdateSpec); err != nil {
		return nil, err
	}
	if err := refuseAccountParams(p); err != nil {
		return nil, err
	}
	values, err := accountValues(p)
	if err != nil {
		return nil, err
	}
	before := f.views(a)
	f.applyAccount(a, values)
	f.fillStatementDescriptor(a, p)
	mergeMetadata(a, p)
	if f.changedSince(before, a) {
		f.emitChange("account.updated", a, before)
	}
	return a, nil
}

func changed(before, after object) object {
	out := object{}
	for k, v := range before {
		if !equalJSON(v, after[k]) {
			out[k] = v
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			out[k] = nil
		}
	}
	return out
}

func (f *Fake) deleteAccount(id string, p map[string]any) (object, *apiError) {
	if err := check(p, retrieveParams); err != nil {
		return nil, err
	}
	if _, err := f.account(id); err != nil {
		return nil, err
	}
	delete(f.data.Objects, id)
	return object{"id": id, "object": "account", "deleted": true}, nil
}

func onboarded(a object) bool { return a["details_submitted"] == true }

func (f *Fake) renderAccount(out object) {
	id, _ := out["id"].(string)
	a, _ := f.data.Objects[id]
	caps, _ := a[hidden+"capabilities"].(map[string]any)
	statuses := object{}
	for name, c := range caps {
		if c.(map[string]any)["requested"] == true {
			statuses[name] = capabilityStatus(a)
		}
	}
	out["capabilities"] = statuses
	due := []any{}
	disabled := any("requirements.past_due")
	if !onboarded(out) {
		for _, r := range onboardingRequirements {
			due = append(due, r)
		}
	} else {
		disabled = nil
	}
	out["requirements"] = object{"alternatives": []any{}, "current_deadline": nil, "currently_due": due, "disabled_reason": disabled,
		"errors": []any{}, "eventually_due": due, "past_due": due, "pending_verification": []any{}}
	out["future_requirements"] = object{"alternatives": []any{}, "current_deadline": nil, "currently_due": []any{}, "disabled_reason": nil,
		"errors": []any{}, "eventually_due": []any{}, "past_due": []any{}, "pending_verification": []any{}}
}

func capabilityStatus(a object) string {
	if onboarded(a) {
		return "active"
	}
	return "inactive"
}

func (f *Fake) capabilityObject(a object, name string) object {
	c, _ := a[hidden+"capabilities"].(map[string]any)[name].(map[string]any)
	requested, at := false, any(nil)
	if c != nil {
		requested, at = c["requested"] == true, c["requested_at"]
	}
	status := "inactive"
	if requested {
		status = capabilityStatus(a)
	}
	due := []any{}
	if requested && !onboarded(a) {
		for _, r := range onboardingRequirements {
			due = append(due, r)
		}
	}
	var disabled any
	if len(due) > 0 {
		disabled = "requirements.past_due"
	}
	return object{"id": name, "object": "capability", "account": a["id"], "requested": requested, "requested_at": at, "status": status,
		"requirements": object{"alternatives": []any{}, "current_deadline": nil, "currently_due": due, "disabled_reason": disabled,
			"errors": []any{}, "eventually_due": due, "past_due": due, "pending_verification": []any{}},
		"future_requirements": object{"alternatives": []any{}, "current_deadline": nil, "currently_due": []any{}, "disabled_reason": nil,
			"errors": []any{}, "eventually_due": []any{}, "past_due": []any{}, "pending_verification": []any{}}}
}

func (f *Fake) capability(account, name string) (object, *apiError) {
	a, err := f.account(account)
	if err != nil {
		return nil, err
	}
	if !contains(capabilityNames, name) {
		return nil, missing("capability", name)
	}
	return f.capabilityObject(a, name), nil
}

func (f *Fake) listCapabilities(account string, p map[string]any) (object, *apiError) {
	a, err := f.account(account)
	if err != nil {
		return nil, err
	}
	if err := check(p, retrieveParams); err != nil {
		return nil, err
	}
	caps := a[hidden+"capabilities"].(map[string]any)
	names := make([]string, 0, len(caps))
	for name := range caps {
		names = append(names, name)
	}
	sort.Strings(names)
	data := []any{}
	for _, name := range names {
		data = append(data, f.capabilityObject(a, name))
	}
	return object{"object": "list", "data": data, "has_more": false, "url": "/v1/accounts/" + account + "/capabilities"}, nil
}

func (f *Fake) updateCapability(account, name string, p map[string]any) (object, *apiError) {
	a, err := f.account(account)
	if err != nil {
		return nil, err
	}
	if !contains(capabilityNames, name) {
		return nil, missing("capability", name)
	}
	if err := check(p, spec{"requested": nil}); err != nil {
		return nil, err
	}
	requested, set, err := boolParam(p, "requested")
	if err != nil {
		return nil, err
	}
	before := f.views(f.capabilityObject(a, name))
	if set {
		f.applyAccount(a, object{"capability." + name: requested})
	}
	after := f.capabilityObject(a, name)
	if f.changedSince(before, after) {
		f.emitChange("capability.updated", after, before)
	}
	return after, nil
}

func (f *Fake) createAccountLink(p map[string]any) (object, *apiError) {
	if err := check(p, spec{"account": nil, "type": nil, "refresh_url": nil, "return_url": nil, "collect": nil,
		"collection_options": spec{"fields": nil, "future_requirements": nil}}); err != nil {
		return nil, err
	}
	id := str(p, "account")
	if id == "" {
		return nil, invalid("account", "Missing required param: account.")
	}
	a, ok := f.connected(id)
	if !ok {
		return nil, fail(400, "invalid_request_error", "resource_missing", "account", fmt.Sprintf("No such account: '%s'", id))
	}
	typ, err := oneOf(p, "type", "account_onboarding", "account_update")
	if err != nil {
		return nil, err
	}
	if typ == "" {
		return nil, invalid("type", "Missing required param: type.")
	}
	if _, err := oneOf(p, "collect", "currently_due", "eventually_due"); err != nil {
		return nil, err
	}
	if typ == "account_update" && a["controller"].(map[string]any)["requirement_collection"] != "application" {
		return nil, fail(400, "invalid_request_error", "", "type",
			"You can only create `account_update` links for accounts where your platform collects requirements (controller[requirement_collection]=application).")
	}
	for _, k := range []string{"refresh_url", "return_url"} {
		if u := str(p, k); u != "" && !validURL(u) {
			return nil, fail(400, "invalid_request_error", "url_invalid", k, "Not a valid URL")
		}
	}
	link := object{"id": f.newID("acctlink"), "object": "account_link", "account": id, "type": typ,
		"refresh_url": nullable(str(p, "refresh_url")), "return_url": nullable(str(p, "return_url")),
		"created": f.now(), "expires_at": f.now() + 300, hidden + "used": false}
	f.data.Objects[link["id"].(string)] = link
	return link, nil
}

func (f *Fake) renderAccountLink(out object) {
	id := out["id"].(string)
	url := f.baseURL() + onboardingPath + id
	for k := range out {
		delete(out, k)
	}
	stored := f.data.Objects[id]
	out["object"], out["created"], out["expires_at"], out["url"] = "account_link", stored["created"], stored["expires_at"], url
}

var accountSessionComponents = strings.Fields("account_management account_onboarding balance_report balances disputes_list documents financial_account financial_account_transactions instant_payouts_promotion issuing_card issuing_cards_list notification_banner payment_details payment_disputes payment_method_settings payments payout_details payout_reconciliation_report payouts payouts_list reporting_chart tax_registrations tax_settings terminal_hardware_orders terminal_hardware_shop")

var accountSessionSpec = func() spec {
	components := spec{}
	for _, c := range accountSessionComponents {
		components[c] = spec{"enabled": nil, "features": free}
	}
	return spec{"account": nil, "components": components}
}()

func (f *Fake) createAccountSession(p map[string]any) (object, *apiError) {
	if err := check(p, accountSessionSpec); err != nil {
		return nil, err
	}
	id := str(p, "account")
	if id == "" {
		return nil, invalid("account", "Missing required param: account.")
	}
	if _, ok := f.connected(id); !ok {
		return nil, fail(400, "invalid_request_error", "resource_missing", "account", fmt.Sprintf("No such account: '%s'", id))
	}
	given := mapParam(p, "components")
	if len(given) == 0 {
		return nil, invalid("components", "Missing required param: components.")
	}
	components := object{}
	for name, raw := range given {
		m := raw.(map[string]any)
		enabled, set, err := boolParam(m, "enabled")
		if err != nil {
			return nil, err
		}
		if !set {
			param := "components[" + name + "][enabled]"
			return nil, invalid(param, "Missing required param: "+param+".")
		}
		features := object{}
		if fm, ok := m["features"].(map[string]any); ok {
			mergeTyped(features, fm)
		}
		components[name] = object{"enabled": enabled, "features": features}
	}
	n := f.newID("accs")
	return object{"object": "account_session", "account": id, "client_secret": n + "_secret_doppel",
		"expires_at": f.now() + 3600, "livemode": false, "components": components}, nil
}

func (f *Fake) createLoginLink(account string, p map[string]any) (object, *apiError) {
	a, err := f.account(account)
	if err != nil {
		return nil, err
	}
	if err := check(p, retrieveParams); err != nil {
		return nil, err
	}
	if a["controller"].(map[string]any)["stripe_dashboard"].(map[string]any)["type"] != "express" {
		return nil, fail(400, "invalid_request_error", "", "account",
			"You can only create login links for accounts that use the Express Dashboard and are connected to your platform.")
	}
	return object{"object": "login_link", "created": f.now(), "url": f.baseURL() + expressDashboardPath + account}, nil
}

func (f *Fake) SetConnectWebhookURL(url string) {
	f.webhookMu.Lock()
	f.connectWebhook = url
	f.webhookMu.Unlock()
}
