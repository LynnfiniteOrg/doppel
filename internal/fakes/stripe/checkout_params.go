package stripe

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

var billingModeSpec = spec{"type": nil, "flexible": spec{"proration_discounts": nil}}

var subscriptionDataSpec = spec{"trial_period_days": nil, "metadata": free, "description": nil,
	"trial_from_plan": nil, "billing_mode": billingModeSpec, "items": []spec{{"plan": nil, "quantity": nil}}}

var imageSpec = spec{"type": nil, "file": nil, "url": nil}

var brandingSpec = spec{"background_color": nil, "border_style": nil, "button_color": nil, "display_name": nil,
	"font_family": nil, "icon": imageSpec, "logo": imageSpec}

var customFieldTextSpec = spec{"minimum_length": nil, "maximum_length": nil, "default_value": nil}

var checkoutExtraSpec = spec{
	"managed_payments":             spec{"enabled": nil},
	"automatic_tax":                spec{"enabled": nil},
	"allowed_payment_method_types": free,
	"discounts":                    []spec{{"coupon": nil, "promotion_code": nil}},
	"branding_settings":            brandingSpec,
	"shipping_address_collection":  spec{"allowed_countries": free},
	"phone_number_collection":      spec{"enabled": nil},
	"tax_id_collection":            spec{"enabled": nil, "required": nil},
	"customer_update":              spec{"address": nil, "name": nil, "shipping": nil},
	"invoice_creation":             spec{"enabled": nil, "invoice_data": spec{"metadata": free, "description": nil, "footer": nil}},
	"custom_fields": []spec{{"key": nil, "label": spec{"type": nil, "custom": nil}, "type": nil, "optional": nil,
		"text": customFieldTextSpec, "numeric": customFieldTextSpec}},
	"setup_intent_data": spec{"metadata": free, "description": nil},
	"currency":          nil,
}

func nestedBool(p map[string]any, parent, key string, required bool) (bool, *apiError) {
	m := mapParam(p, parent)
	name := parent + "[" + key + "]"
	v, set, err := boolParam(m, key)
	if err != nil {
		return false, fail(400, "invalid_request_error", "parameter_invalid_boolean", name, fmt.Sprintf("Invalid boolean: %v", m[key]))
	}
	if !set && required {
		return false, invalid(name, "Missing required param: "+name+".")
	}
	return v, nil
}

func nestedOneOf(p map[string]any, parent, key string, values ...string) (string, *apiError) {
	v, err := oneOf(mapParam(p, parent), key, values...)
	if err != nil {
		name := parent + "[" + key + "]"
		return "", fail(400, "invalid_request_error", "parameter_invalid_string", name,
			fmt.Sprintf("Invalid %s: must be one of %s", name, strings.Join(values, ", ")))
	}
	return v, nil
}

func trialFromPlan(sd map[string]any) (any, *apiError) {
	if _, ok := sd["trial_from_plan"]; !ok {
		return nil, nil
	}
	v, err := nestedBool(map[string]any{"subscription_data": sd}, "subscription_data", "trial_from_plan", false)
	if err != nil {
		return nil, err
	}
	if _, ok := sd["trial_period_days"]; ok {
		return nil, fail(400, "invalid_request_error", "", "subscription_data[trial_from_plan]",
			"You may only specify one of these parameters: subscription_data[trial_from_plan], subscription_data[trial_period_days].")
	}
	return v, nil
}

func legacyItems(sd map[string]any) []any {
	return listParam(sd["items"])
}

func notInMode(param, mode string) *apiError {
	return fail(400, "invalid_request_error", "", param, fmt.Sprintf("You can not pass `%s` in `%s` mode.", param, mode))
}

var customFieldKey = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

func (f *Fake) checkoutExtras(p map[string]any, mode, customer string) (object, *apiError) {
	out := object{}
	if _, err := oneOf(p, "billing_address_collection", "auto", "required"); err != nil {
		return nil, err
	}
	if _, ok := p["managed_payments"]; ok {
		on, err := nestedBool(p, "managed_payments", "enabled", true)
		if err != nil {
			return nil, err
		}
		if on {
			return nil, unsupportedValue("managed_payments[enabled]", "true")
		}
	}
	if _, ok := p["automatic_tax"]; ok {
		on, err := nestedBool(p, "automatic_tax", "enabled", true)
		if err != nil {
			return nil, err
		}
		if on {
			return nil, unsupportedValue("automatic_tax[enabled]", "true")
		}
		out["automatic_tax"] = object{"enabled": false, "liability": nil, "status": nil}
	}
	if _, ok := p["payment_method_types"]; ok {
		if err := checkoutStringList(p["payment_method_types"], "payment_method_types"); err != nil {
			return nil, err
		}
		types := strings_(p["payment_method_types"])
		list := []any{}
		for i, t := range types {
			if t != "card" {
				return nil, unsupportedValue(fmt.Sprintf("payment_method_types[%d]", i), t)
			}
			list = append(list, t)
		}
		out["payment_method_types"] = list
	}
	if _, err := oneOf(p, "submit_type", "auto", "book", "donate", "pay", "subscribe"); err != nil {
		return nil, err
	}
	if discounts := listParam(p["discounts"]); len(discounts) > 0 {
		if mode == "setup" {
			return nil, notInMode("discounts", mode)
		}
		if _, ok := p["allow_promotion_codes"]; ok {
			return nil, fail(400, "invalid_request_error", "", "discounts",
				"You may only specify one of these parameters: allow_promotion_codes, discounts.")
		}
		if len(discounts) > 1 {
			return nil, fail(400, "invalid_request_error", "", "discounts", "You may only specify one discount.")
		}
		d := discounts[0].(map[string]any)
		if pc := str(d, "promotion_code"); pc != "" {
			return nil, unsupportedValue("discounts[0][promotion_code]", pc)
		}
		coupon := str(d, "coupon")
		if coupon == "" {
			return nil, invalid("discounts[0][coupon]", "Missing required param: discounts[0][coupon].")
		}
		c, err := f.ref("coupon", coupon, "discounts[0][coupon]")
		if err != nil {
			return nil, err
		}
		if !f.couponValid(c) {
			return nil, fail(400, "invalid_request_error", "coupon_expired", "discounts[0][coupon]", "This coupon is no longer valid.")
		}
		out[hidden+"coupon"] = copyValue(c)
	}
	branding, err := brandingSettings(mapParam(p, "branding_settings"))
	if err != nil {
		return nil, err
	}
	if branding != nil {
		out["branding_settings"] = branding
	}
	if _, ok := p["shipping_address_collection"]; ok {
		if mode == "setup" {
			return nil, notInMode("shipping_address_collection", mode)
		}
		countries := strings_(mapParam(p, "shipping_address_collection")["allowed_countries"])
		if err := checkoutStringList(mapParam(p, "shipping_address_collection")["allowed_countries"], "shipping_address_collection[allowed_countries]"); err != nil {
			return nil, err
		}
		if len(countries) == 0 {
			return nil, invalid("shipping_address_collection[allowed_countries]",
				"Missing required param: shipping_address_collection[allowed_countries].")
		}
		list := []any{}
		for i, c := range countries {
			if !shippingCountries[c] {
				name := fmt.Sprintf("shipping_address_collection[allowed_countries][%d]", i)
				return nil, fail(400, "invalid_request_error", "parameter_invalid_string", name,
					fmt.Sprintf("Invalid %s: must be one of %s", name, strings.ReplaceAll(allowedCountries, " ", ", ")))
			}
			list = append(list, c)
		}
		out["shipping_address_collection"] = object{"allowed_countries": list}
	}
	if _, ok := p["phone_number_collection"]; ok {
		on, err := nestedBool(p, "phone_number_collection", "enabled", true)
		if err != nil {
			return nil, err
		}
		out["phone_number_collection"] = object{"enabled": on}
	}
	taxIDs := false
	if _, ok := p["tax_id_collection"]; ok {
		on, err := nestedBool(p, "tax_id_collection", "enabled", true)
		if err != nil {
			return nil, err
		}
		required, err := nestedOneOf(p, "tax_id_collection", "required", "if_supported", "never")
		if err != nil {
			return nil, err
		}
		if required == "" {
			required = "never"
		}
		if required != "never" {
			return nil, unsupportedValue("tax_id_collection[required]", required)
		}
		taxIDs = on
		out["tax_id_collection"] = object{"enabled": on, "required": required}
	}
	update := object{}
	if _, ok := p["customer_update"]; ok {
		if customer == "" {
			return nil, fail(400, "invalid_request_error", "", "customer_update", "`customer_update` can only be used with `customer`.")
		}
		for _, k := range []string{"address", "name", "shipping"} {
			v, err := nestedOneOf(p, "customer_update", k, "auto", "never")
			if err != nil {
				return nil, err
			}
			if v == "" {
				v = "never"
			}
			update[k] = v
		}
		out["customer_update"] = update
	}
	if taxIDs && customer != "" && update["name"] != "auto" {
		return nil, fail(400, "invalid_request_error", "", "tax_id_collection[enabled]",
			"Tax ID collection requires updating business name on the customer. To enable tax ID collection for an existing customer, please set `customer_update[name]` to `auto`.")
	}
	if at, set, err := intParam(p, "expires_at"); err != nil {
		return nil, err
	} else if set {
		if at < f.now()+30*60 {
			return nil, fail(400, "invalid_request_error", "", "expires_at",
				"The `expires_at` timestamp must be at least 30 minutes from Checkout Session creation.")
		}
		if at > f.now()+24*60*60 {
			return nil, fail(400, "invalid_request_error", "", "expires_at",
				"The `expires_at` timestamp must be less than 24 hours from Checkout Session creation.")
		}
		out["expires_at"] = at
	}
	if _, ok := p["invoice_creation"]; ok {
		if mode != "payment" {
			return nil, fail(400, "invalid_request_error", "", "invoice_creation", "You can only use `invoice_creation` in `payment` mode.")
		}
		on, err := nestedBool(p, "invoice_creation", "enabled", true)
		if err != nil {
			return nil, err
		}
		data := mapParam(mapParam(p, "invoice_creation"), "invoice_data")
		out["invoice_creation"] = object{"enabled": on, "invoice_data": invoiceData(data)}
	}
	if fields := listParam(p["custom_fields"]); len(fields) > 0 {
		list, err := customFields(fields)
		if err != nil {
			return nil, err
		}
		out["custom_fields"] = list
	}
	if _, ok := p["setup_intent_data"]; ok && mode != "setup" {
		return nil, notInMode("setup_intent_data", mode)
	}
	if c := str(p, "currency"); c != "" && mode != "setup" {
		out[hidden+"currency"] = strings.ToLower(c)
	}
	return out, nil
}

func invoiceData(data map[string]any) object {
	return object{"account_tax_ids": nil, "custom_fields": nil, "description": nullable(str(data, "description")),
		"footer": nullable(str(data, "footer")), "issuer": nil, "metadata": metadataOrEmpty(data), "rendering_options": nil}
}

func customFields(fields []any) ([]any, *apiError) {
	if len(fields) > 3 {
		return nil, fail(400, "invalid_request_error", "", "custom_fields", "You may only specify up to 3 custom fields.")
	}
	seen := map[string]bool{}
	var out []any
	for i, raw := range fields {
		m := raw.(map[string]any)
		prefix := fmt.Sprintf("custom_fields[%d]", i)
		key := str(m, "key")
		if key == "" {
			return nil, invalid(prefix+"[key]", "Missing required param: "+prefix+"[key].")
		}
		if len(key) > 200 || !customFieldKey.MatchString(key) {
			return nil, fail(400, "invalid_request_error", "", prefix+"[key]",
				"Invalid "+prefix+"[key]: must be alphanumeric and at most 200 characters.")
		}
		if seen[key] {
			return nil, fail(400, "invalid_request_error", "", prefix+"[key]", fmt.Sprintf("The custom field key `%s` is used more than once.", key))
		}
		seen[key] = true
		label := mapParam(m, "label")
		if label == nil {
			return nil, invalid(prefix+"[label]", "Missing required param: "+prefix+"[label].")
		}
		if t, err := oneOf(label, "type", "custom"); err != nil {
			return nil, fail(400, "invalid_request_error", "parameter_invalid_string", prefix+"[label][type]",
				"Invalid "+prefix+"[label][type]: must be one of custom")
		} else if t == "" {
			return nil, invalid(prefix+"[label][type]", "Missing required param: "+prefix+"[label][type].")
		}
		custom := str(label, "custom")
		if custom == "" {
			return nil, invalid(prefix+"[label][custom]", "Missing required param: "+prefix+"[label][custom].")
		}
		if len([]rune(custom)) > 50 {
			return nil, fail(400, "invalid_request_error", "", prefix+"[label][custom]",
				"Invalid "+prefix+"[label][custom]: must be at most 50 characters.")
		}
		typ := str(m, "type")
		switch typ {
		case "":
			return nil, invalid(prefix+"[type]", "Missing required param: "+prefix+"[type].")
		case "text", "numeric":
		case "dropdown":
			return nil, unsupportedValue(prefix+"[type]", typ)
		default:
			return nil, fail(400, "invalid_request_error", "parameter_invalid_string", prefix+"[type]",
				"Invalid "+prefix+"[type]: must be one of dropdown, numeric, text")
		}
		optional, err := nestedBool(map[string]any{prefix: m}, prefix, "optional", false)
		if err != nil {
			return nil, err
		}
		other := map[string]string{"text": "numeric", "numeric": "text"}[typ]
		if _, ok := m[other]; ok {
			return nil, fail(400, "invalid_request_error", "", prefix+"["+other+"]",
				fmt.Sprintf("You can only pass `%s` for a custom field of type `%s`.", prefix+"["+other+"]", other))
		}
		settings := object{"default_value": nil, "maximum_length": nil, "minimum_length": nil, "value": nil}
		given := mapParam(m, typ)
		for _, k := range []string{"minimum_length", "maximum_length"} {
			n, set, err := intParam(given, k)
			if err != nil {
				return nil, err
			}
			if set {
				if n < 1 || n > 255 {
					return nil, fail(400, "invalid_request_error", "parameter_invalid_integer", prefix+"["+typ+"]["+k+"]",
						"This value must be between 1 and 255.")
				}
				settings[k] = n
			}
		}
		if d := str(given, "default_value"); d != "" {
			settings["default_value"] = d
		}
		min, max := jsonInt(settings["minimum_length"]), jsonInt(settings["maximum_length"])
		if max > 0 && min > max {
			return nil, fail(400, "invalid_request_error", "", prefix+"["+typ+"]", "minimum_length cannot exceed maximum_length.")
		}
		if d := str(settings, "default_value"); d != "" {
			n := int64(len([]rune(d)))
			if n < min || (max > 0 && n > max) || n > 255 || (typ == "numeric" && strings.Trim(d, "0123456789") != "") {
				return nil, fail(400, "invalid_request_error", "", prefix+"["+typ+"][default_value]", "Invalid default value for custom field.")
			}
		}
		out = append(out, object{"key": key, "label": object{"type": "custom", "custom": custom},
			"optional": optional, "type": typ, typ: settings})
	}
	return out, nil
}

func checkoutStringList(v any, param string) *apiError {
	items := listParam(v)
	if len(items) == 0 {
		return invalid(param, "Missing required param: "+param+".")
	}
	for i, item := range items {
		if s, ok := item.(string); !ok || s == "" {
			return fail(400, "invalid_request_error", "parameter_invalid_string", fmt.Sprintf("%s[%d]", param, i), "Expected a nonempty string.")
		}
	}
	return nil
}

const accountDisplayName = "Doppel Test Account"

func defaultBranding() object {
	return object{"background_color": "#ffffff", "border_style": "rounded", "button_color": "#0074d4",
		"display_name": accountDisplayName, "font_family": "default", "icon": nil, "logo": nil}
}

var hexColor = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)

var checkoutFonts = strings.Fields("default be_vietnam_pro bitter chakra_petch hahmlet inconsolata inter lato lora " +
	"m_plus_1_code montserrat noto_sans noto_sans_jp noto_serif nunito open_sans pridi pt_sans pt_serif raleway " +
	"roboto roboto_slab source_sans_pro titillium_web ubuntu_mono zen_maru_gothic")

func brandingSettings(b map[string]any) (object, *apiError) {
	if b == nil {
		return nil, nil
	}
	out := defaultBranding()
	for _, k := range []string{"background_color", "button_color"} {
		v, ok := b[k].(string)
		if !ok {
			continue
		}
		if !hexColor.MatchString(v) {
			return nil, fail(400, "invalid_request_error", "parameter_invalid_string", "branding_settings["+k+"]",
				fmt.Sprintf("Invalid branding_settings[%s]: must be a hex color such as #0074d4", k))
		}
		out[k] = strings.ToLower(v)
	}
	if v, err := nestedOneOf(map[string]any{"branding_settings": b}, "branding_settings", "border_style", "pill", "rectangular", "rounded"); err != nil {
		return nil, err
	} else if v != "" {
		out["border_style"] = v
	}
	if v, err := nestedOneOf(map[string]any{"branding_settings": b}, "branding_settings", "font_family", checkoutFonts...); err != nil {
		return nil, err
	} else if v != "" {
		out["font_family"] = v
	}
	if v, ok := b["display_name"].(string); ok {
		if len([]rune(v)) > 100 {
			return nil, fail(400, "invalid_request_error", "", "branding_settings[display_name]",
				"Invalid branding_settings[display_name]: must be at most 100 characters.")
		}
		if v != "" {
			out["display_name"] = v
		}
	}
	for _, k := range []string{"icon", "logo"} {
		img := mapParam(b, k)
		if img == nil {
			continue
		}
		prefix := "branding_settings[" + k + "]"
		typ, err := nestedOneOf(map[string]any{prefix: img}, prefix, "type", "file", "url")
		if err != nil {
			return nil, err
		}
		switch typ {
		case "":
			return nil, invalid(prefix+"[type]", "Missing required param: "+prefix+"[type].")
		case "file":
			return nil, unsupportedValue(prefix+"[type]", typ)
		}
		link := str(img, "url")
		if link == "" {
			return nil, invalid(prefix+"[url]", "Missing required param: "+prefix+"[url].")
		}
		if u, err := url.Parse(link); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return nil, fail(400, "invalid_request_error", "url_invalid", prefix+"[url]", "Not a valid URL")
		}
		out[k] = object{"type": "url", "url": link}
	}
	return out, nil
}

func (f *Fake) applyCheckoutExtras(s object, extras object) *apiError {
	if c, ok := extras[hidden+"currency"].(string); ok && c != s["currency"] {
		return fail(400, "invalid_request_error", "", "currency",
			fmt.Sprintf("The currency `%s` does not match the currency of the line items (`%s`).", c, s["currency"]))
	}
	delete(extras, hidden+"currency")
	for k, v := range extras {
		s[k] = v
	}
	return f.applySessionDiscount(s)
}

func renderSession(out object) {
	defaults := object{
		"automatic_tax": object{"enabled": false, "liability": nil, "status": nil}, "branding_settings": defaultBranding(),
		"custom_fields": []any{}, "consent": nil, "consent_collection": nil, "payment_method_collection": "always",
		"custom_text":             object{"after_submit": nil, "shipping_address": nil, "submit": nil, "terms_of_service_acceptance": nil},
		"phone_number_collection": object{"enabled": false}, "shipping_address_collection": nil, "shipping": nil,
		"shipping_details": nil, "collected_information": nil, "shipping_cost": nil, "shipping_options": []any{},
		"tax_id_collection": object{"enabled": false, "required": "never"}, "setup_intent": nil, "invoice_creation": nil,
	}
	if out["mode"] == "payment" {
		defaults["invoice_creation"] = object{"enabled": false, "invoice_data": invoiceData(nil)}
	}
	for k, v := range defaults {
		if _, ok := out[k]; !ok {
			out[k] = v
		}
	}
}

type visitor struct {
	email, name, phone string
	fields             map[string]string
}

func visitorOf(q url.Values) (visitor, *apiError) {
	v := visitor{fields: map[string]string{}}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch {
		case k == "email":
			v.email = q.Get(k)
		case k == "name":
			v.name = q.Get(k)
		case k == "phone":
			v.phone = q.Get(k)
		case strings.HasPrefix(k, "custom_fields[") && strings.HasSuffix(k, "]") && len(k) > len("custom_fields[]"):
			v.fields[k[len("custom_fields["):len(k)-1]] = q.Get(k)
		default:
			return v, fail(400, "invalid_request_error", "parameter_unknown", k, fmt.Sprintf("Received unknown parameter: %s", k))
		}
	}
	return v, nil
}

func enabled(v any) bool {
	m, _ := v.(map[string]any)
	return m != nil && m["enabled"] == true
}

func checkVisitor(s object, v visitor) *apiError {
	if v.phone != "" && !enabled(s["phone_number_collection"]) {
		return fail(400, "invalid_request_error", "", "phone", "This Checkout Session doesn't collect a phone number.")
	}
	known := map[string]map[string]any{}
	for _, raw := range listParam(s["custom_fields"]) {
		field := raw.(map[string]any)
		known[field["key"].(string)] = field
	}
	keys := make([]string, 0, len(v.fields))
	for k := range v.fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		field, ok := known[k]
		if !ok {
			return fail(400, "invalid_request_error", "", "custom_fields["+k+"]", fmt.Sprintf("This Checkout Session has no custom field %s.", k))
		}
		value := v.fields[k]
		settings, _ := field[field["type"].(string)].(map[string]any)
		if field["type"] == "numeric" && strings.Trim(value, "0123456789") != "" {
			return fail(400, "invalid_request_error", "", "custom_fields["+k+"]", fmt.Sprintf("The custom field %s takes digits only.", k))
		}
		if n, ok := integer(settings["minimum_length"]); ok && value != "" && int64(len([]rune(value))) < n {
			return fail(400, "invalid_request_error", "", "custom_fields["+k+"]", fmt.Sprintf("The custom field %s needs at least %d characters.", k, n))
		}
		if n, ok := integer(settings["maximum_length"]); ok && int64(len([]rune(value))) > n {
			return fail(400, "invalid_request_error", "", "custom_fields["+k+"]", fmt.Sprintf("The custom field %s takes at most %d characters.", k, n))
		}
	}
	for _, raw := range listParam(s["custom_fields"]) {
		field := raw.(map[string]any)
		key := field["key"].(string)
		settings, _ := field[field["type"].(string)].(map[string]any)
		if field["optional"] != true && v.fields[key] == "" && settings["default_value"] == nil {
			return fail(400, "invalid_request_error", "", "custom_fields["+key+"]",
				fmt.Sprintf("This Checkout Session's custom field %s is required: give it as ?custom_fields[%s]=...", key, key))
		}
	}
	return nil
}

const testPhone = "+15555550100"

func testAddress(country string) object {
	return object{"city": "Testville", "country": country, "line1": "1 Test Street", "line2": nil, "postal_code": "00000", "state": nil}
}

func (f *Fake) collect(s object, customer string, v visitor) {
	details := s["customer_details"].(map[string]any)
	details["name"] = nullable(v.name)
	if enabled(s["phone_number_collection"]) {
		details["phone"] = v.phone
		if v.phone == "" {
			details["phone"] = testPhone
		}
	}
	if s["billing_address_collection"] == "required" {
		details["address"] = testAddress("US")
	}
	for _, raw := range listParam(s["custom_fields"]) {
		field := raw.(map[string]any)
		settings := field[field["type"].(string)].(map[string]any)
		value := any(nullable(v.fields[field["key"].(string)]))
		if value == nil {
			value = settings["default_value"]
		}
		settings["value"] = value
	}
	var shipping object
	if sac, ok := s["shipping_address_collection"].(map[string]any); ok {
		countries := strings_(sac["allowed_countries"])
		country := countries[0]
		if contains(countries, "US") {
			country = "US"
		}
		name := v.name
		if name == "" {
			name = "Doppel Customer"
		}
		shipping = object{"address": testAddress(country), "name": name}
		s["shipping"] = shipping
		s["shipping_details"] = copyValue(shipping)
		s["collected_information"] = object{"business_name": nil, "individual_name": nil, "shipping_details": copyValue(shipping)}
	}
	update, _ := s["customer_update"].(map[string]any)
	c := f.data.Objects[customer]
	if update == nil || c == nil {
		return
	}
	if update["name"] == "auto" && v.name != "" {
		c["name"] = v.name
	}
	if update["address"] == "auto" && details["address"] != nil {
		c["address"] = copyValue(details["address"])
	}
	if update["shipping"] == "auto" && shipping != nil {
		c["shipping"] = object{"address": copyValue(shipping["address"]), "name": shipping["name"], "phone": nil}
	}
}

func invoiceCreation(s object) bool { return enabled(s["invoice_creation"]) }

func (f *Fake) invoicePayment(s object, pi object) func() {
	if !invoiceCreation(s) {
		return nil
	}
	id := f.newID("in")
	items, _ := f.lineItems(s)
	var lines []any
	var subtotal int64
	for _, it := range items {
		amount := jsonInt(it["amount_subtotal"])
		subtotal += amount
		lines = append(lines, object{
			"id": f.newID("il"), "object": "line_item", "amount": amount, "currency": it["currency"],
			"description": it["description"], "discountable": true, "discounts": []any{}, "invoice": id, "livemode": false,
			"metadata": object{}, "period": object{"start": f.now(), "end": f.now()}, "price": it["price"],
			"proration": false, "quantity": it["quantity"], "subscription": nil, "subscription_item": nil, "type": "invoiceitem",
		})
	}
	customerID, _ := s["customer"].(string)
	customer := f.data.Objects[customerID]
	data, _ := s["invoice_creation"].(map[string]any)["invoice_data"].(map[string]any)
	total := jsonInt(s["amount_total"])
	f.data.Counters["_doppel_invoice_number"]++
	inv := object{
		"id": id, "object": "invoice", "account_country": "US", "amount_due": total, "amount_paid": total,
		"amount_remaining": int64(0), "attempt_count": int64(0), "attempted": true,
		"billing_reason": "manual", "collection_method": "charge_automatically", "created": f.now(),
		"currency": s["currency"], "customer": nullable(customerID), "customer_email": customer["email"],
		"customer_name": customer["name"], "default_payment_method": nil, "description": data["description"],
		"discounts": []any{}, "footer": data["footer"], "hosted_invoice_url": nil, "invoice_pdf": nil, "livemode": false,
		"metadata": copyValue(data["metadata"]),
		"lines":    object{"object": "list", "data": orEmpty(lines), "has_more": false, "url": "/v1/invoices/" + id + "/lines"},
		"number":   fmt.Sprintf("DOPPEL-%04d", f.data.Counters["_doppel_invoice_number"]),
		"paid":     true, "paid_out_of_band": false, "payment_intent": pi["id"], "charge": pi["latest_charge"],
		"period_start": f.now(), "period_end": f.now(), "status": "paid", "subscription": nil,
		"subtotal": subtotal, "total": total, "parent": nil,
		"status_transitions": object{"finalized_at": f.now(), "paid_at": f.now(), "marked_uncollectible_at": nil, "voided_at": nil},
	}
	if c := mapParam(s, hidden+"coupon"); c != nil {
		invoiceDiscount(inv, f.newDiscount(c, customerID, ""), couponAmount(c, subtotal))
	}
	f.data.Objects[id] = inv
	s["invoice"] = id
	return func() {
		f.emit("invoice.paid", inv)
		f.emit("invoice.payment_succeeded", inv)
	}
}

func (f *Fake) createSetupSession(p map[string]any, customer, email string) (object, *apiError) {
	for _, k := range []string{"line_items", "subscription_data", "payment_intent_data", "customer_creation", "invoice_creation", "submit_type"} {
		if _, ok := p[k]; ok {
			return nil, notInMode(k, "setup")
		}
	}
	if _, ok := p["payment_method_types"]; !ok && str(p, "currency") == "" {
		return nil, invalid("currency", "You must provide `currency` when using `setup` mode without `payment_method_types`.")
	}
	extras, err := f.checkoutExtras(p, "setup", customer)
	if err != nil {
		return nil, err
	}
	promo, _, err := boolParam(p, "allow_promotion_codes")
	if err != nil {
		return nil, err
	}
	s := object{
		"id": f.newID("cs"), "object": "checkout.session", "mode": "setup", "status": "open",
		"payment_status": "no_payment_required", "amount_subtotal": nil, "amount_total": nil,
		"currency": nullable(strings.ToLower(str(p, "currency"))), "created": f.now(), "expires_at": f.now() + 24*60*60,
		"livemode": false, "customer": nullable(customer), "customer_email": nullable(email), "customer_creation": nil,
		"customer_details": nil, "client_reference_id": nullable(str(p, "client_reference_id")), "metadata": metadata(p),
		"success_url": str(p, "success_url"), "cancel_url": nullable(str(p, "cancel_url")),
		"payment_intent": nil, "subscription": nil, "invoice": nil, "setup_intent": nil, "payment_method_types": []any{"card"},
		"allow_promotion_codes": nullOr(promo, p["allow_promotion_codes"] != nil), "locale": nullable(str(p, "locale")),
		"billing_address_collection": nullable(str(p, "billing_address_collection")), "ui_mode": "hosted",
		"submit_type": nil, "after_expiration": nil, "url": nil, "total_details": nil,
		hidden + "setup_intent_data": mapParam(p, "setup_intent_data"),
	}
	if err := f.applyCheckoutExtras(s, extras); err != nil {
		return nil, err
	}
	f.data.Objects[s["id"].(string)] = s
	return s, nil
}

func (f *Fake) completeSetup(s object, pm object) func() {
	customer, _ := s["customer"].(string)
	sid := mapParam(s, hidden+"setup_intent_data")
	id := f.newID("seti")
	si := object{
		"id": id, "object": "setup_intent", "application": nil, "automatic_payment_methods": nil,
		"cancellation_reason": nil, "client_secret": id + "_secret_doppel", "created": f.now(),
		"customer": nullable(customer), "description": nullable(str(sid, "description")), "flow_directions": nil,
		"last_setup_error": nil, "latest_attempt": nil, "livemode": false, "mandate": nil, "metadata": metadataOrEmpty(sid),
		"next_action": nil, "on_behalf_of": nil, "payment_method": pm["id"], "payment_method_configuration_details": nil,
		"payment_method_options": object{"card": object{"mandate_options": nil, "network": nil, "request_three_d_secure": "automatic"}},
		"payment_method_types":   []any{"card"}, "single_use_mandate": nil, "status": "succeeded", "usage": "off_session",
	}
	f.data.Objects[id] = si
	s["setup_intent"] = id
	if customer != "" {
		f.emit("payment_method.attached", pm)
	}
	f.emit("setup_intent.succeeded", si)
	return nil
}
