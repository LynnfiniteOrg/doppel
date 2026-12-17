package sms

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	verifyHost    = "https://verify.twilio.com"
	verifyExpiry  = 10 * time.Minute
	maxChecks     = 5
	maxSends      = 5
	SMSBodyHeader = "Doppel-Sms-Body"
)

type VerifyConfig struct {
	Code     string
	Services map[string]string
}

func (f *Fake) SetVerify(c VerifyConfig) {
	f.mu.Lock()
	f.verify = c
	f.mu.Unlock()
}

type verification struct {
	Resource object `json:"resource"`
	Code     string `json:"code"`
	Checks   int    `json:"checks"`
	Created  string `json:"created"`
}

var (
	serviceSid      = regexp.MustCompile(`^VA[0-9a-fA-F]{32}$`)
	customCode      = regexp.MustCompile(`^[0-9A-Za-z]{4,10}$`)
	verificationSid = regexp.MustCompile(`^VE[0-9a-fA-F]{32}$`)
	email           = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
)

func (f *Fake) verifyID(prefix string) string {
	if f.data.VerifyCounters == nil {
		f.data.VerifyCounters = map[string]int{}
	}
	f.data.VerifyCounters[prefix]++
	return fmt.Sprintf("%s%032x", prefix, f.data.VerifyCounters[prefix])
}

func (f *Fake) verifyTime() string { return f.clock().UTC().Format(time.RFC3339) }

func missing(name string) *apiError {
	return fail(20001, "Missing required parameter %s in the post body", name)
}

func invalid(name, value string) *apiError {
	return fail(60200, "Invalid parameter `%s`: %s", name, value)
}

func notFound(path string) *apiError {
	return &apiError{status: 404, code: 20404, msg: fmt.Sprintf("The requested resource %s was not found", strings.TrimPrefix(path, "/v2"))}
}

func unknownParams(form url.Values, known []string) *apiError {
	var bad []string
	for k := range form {
		if !slices.Contains(known, k) {
			bad = append(bad, k)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	sort.Strings(bad)
	return fail(60200, "Invalid parameter `%s`: doppel's fake Twilio Verify does not know it", strings.Join(bad, "`, `"))
}

func (f *Fake) routeVerify(method, path, account string, form url.Values) (out object, status int, e *apiError, body string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case len(parts) == 2 && parts[1] == "Services" && method == "POST":
		out, status, e = f.createService(account, form)
		return
	case len(parts) == 3 && parts[1] == "Services" && method == "GET":
		svc, ok := f.service(parts[2], account)
		if !ok {
			return nil, 0, notFound(path), ""
		}
		return svc, 200, nil, ""
	case len(parts) >= 4 && parts[1] == "Services":
		svc, ok := f.service(parts[2], account)
		rest := parts[3:]
		switch {
		case len(rest) == 1 && rest[0] == "Verifications" && method == "POST":
			if !ok {
				return nil, 0, notFound(path), ""
			}
			return f.startVerification(svc, form)
		case len(rest) == 2 && rest[0] == "Verifications" && (method == "GET" || method == "POST"):
			if !ok {
				return nil, 0, notFound(path), ""
			}
			out, status, e = f.verificationBySid(svc, rest[1], method, path, form)
			return
		case len(rest) == 1 && rest[0] == "VerificationCheck" && method == "POST":
			if !ok {
				return nil, 0, notFound(path), ""
			}
			out, status, e = f.check(svc, path, form)
			return
		}
	}
	return nil, 0, &apiError{status: 404, code: 20404, msg: fmt.Sprintf("doppel's fake Twilio does not support %s %s", method, path)}, ""
}

var serviceParams = []string{
	"FriendlyName", "CodeLength", "LookupEnabled", "SkipSmsToLandlines", "DtmfInputRequired", "TtsName", "Psd2Enabled",
	"DoNotShareWarningEnabled", "CustomCodeEnabled", "Push.IncludeDate", "Push.ApnCredentialSid", "Push.FcmCredentialSid",
	"Totp.Issuer", "Totp.TimeStep", "Totp.CodeLength", "Totp.Skew", "DefaultTemplateSid", "Whatsapp.MsgServiceSid",
	"Whatsapp.From", "Passkeys.RelyingParty.Id", "Passkeys.RelyingParty.Name", "Passkeys.RelyingParty.Origins",
	"Passkeys.AuthenticatorAttachment", "Passkeys.DiscoverableCredentials", "Passkeys.UserVerification",
	"VerifyEventSubscriptionEnabled",
}

func (f *Fake) createService(account string, form url.Values) (object, int, *apiError) {
	if e := unknownParams(form, serviceParams); e != nil {
		return nil, 0, e
	}
	name := form.Get("FriendlyName")
	if name == "" {
		return nil, 0, missing("FriendlyName")
	}
	length := 6
	if s := form.Get("CodeLength"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 4 || n > 10 {
			return nil, 0, invalid("CodeLength", s)
		}
		length = n
	}
	flags := map[string]bool{}
	for _, k := range []string{"LookupEnabled", "SkipSmsToLandlines", "DtmfInputRequired", "Psd2Enabled", "DoNotShareWarningEnabled", "CustomCodeEnabled", "VerifyEventSubscriptionEnabled", "Push.IncludeDate"} {
		def := k == "DtmfInputRequired" || k == "Push.IncludeDate"
		switch v := form.Get(k); v {
		case "":
			flags[k] = def
		case "true", "false":
			flags[k] = v == "true"
		default:
			return nil, 0, invalid(k, v)
		}
	}
	if f.data.Services == nil {
		f.data.Services = map[string]object{}
	}
	sid := f.verifyID("VA")
	svc := newService(sid, account, name, length, f.verifyTime(), flags, form)
	f.data.Services[sid] = svc
	return svc, 201, nil
}

func newService(sid, account, name string, length int, now string, flags map[string]bool, form url.Values) object {
	url := verifyHost + "/v2/Services/" + sid
	links := object{}
	for k, p := range map[string]string{
		"verification_checks": "VerificationCheck", "verifications": "Verifications", "access_tokens": "AccessTokens",
		"rate_limits": "RateLimits", "messaging_configurations": "MessagingConfigurations", "entities": "Entities",
		"webhooks": "Webhooks",
	} {
		links[k] = url + "/" + p
	}
	str := func(k string) any { return nullable(form.Get(k)) }
	return object{
		"sid": sid, "account_sid": account, "friendly_name": name, "code_length": length,
		"lookup_enabled": flags["LookupEnabled"], "psd2_enabled": flags["Psd2Enabled"],
		"skip_sms_to_landlines": flags["SkipSmsToLandlines"], "dtmf_input_required": flags["DtmfInputRequired"],
		"tts_name": str("TtsName"), "do_not_share_warning_enabled": flags["DoNotShareWarningEnabled"],
		"custom_code_enabled":               flags["CustomCodeEnabled"],
		"push":                              object{"include_date": flags["Push.IncludeDate"], "apn_credential_sid": str("Push.ApnCredentialSid"), "fcm_credential_sid": str("Push.FcmCredentialSid")},
		"totp":                              object{"issuer": str("Totp.Issuer"), "time_step": 30, "code_length": 6, "skew": 1},
		"default_template_sid":              str("DefaultTemplateSid"),
		"whatsapp":                          object{"msg_service_sid": str("Whatsapp.MsgServiceSid"), "from": str("Whatsapp.From")},
		"verify_event_subscription_enabled": flags["VerifyEventSubscriptionEnabled"],
		"date_created":                      now, "date_updated": now, "url": url, "links": links,
	}
}

func (f *Fake) service(sid, account string) (object, bool) {
	if svc, ok := f.data.Services[sid]; ok {
		return svc, true
	}
	if name, ok := f.verify.Services[sid]; ok {
		flags := map[string]bool{"DtmfInputRequired": true, "Push.IncludeDate": true}
		return newService(sid, account, name, 6, f.verifyTime(), flags, url.Values{}), true
	}
	return nil, false
}

func (f *Fake) code(svc object) string {
	if f.verify.Code != "" {
		return f.verify.Code
	}
	n, _ := strconv.Atoi(fmt.Sprint(svc["code_length"]))
	return "1234567890"[:max(4, min(10, n))]
}

var verificationParams = []string{
	"To", "Channel", "CustomFriendlyName", "CustomMessage", "SendDigits", "Locale", "CustomCode", "Amount", "Payee",
	"RateLimits", "ChannelConfiguration", "AppHash", "TemplateSid", "TemplateCustomSubstitutions", "Templates", "DeviceIp",
	"EnableSnaClientToken", "RiskCheck", "Tags",
}

func (f *Fake) startVerification(svc object, form url.Values) (object, int, *apiError, string) {
	if e := unknownParams(form, verificationParams); e != nil {
		return nil, 0, e, ""
	}
	to, channel := form.Get("To"), form.Get("Channel")
	switch {
	case to == "":
		return nil, 0, missing("To"), ""
	case channel == "":
		return nil, 0, missing("Channel"), ""
	}
	switch channel {
	case "sms", "call", "whatsapp":
		if !e164.MatchString(to) || to == "+15005550001" {
			return nil, 0, invalid("To", to), ""
		}
		if to == "+15005550009" && channel == "sms" {
			return nil, 0, fail(60205, "SMS is not supported by landline phone number"), ""
		}
	case "email":
		if !email.MatchString(to) {
			return nil, 0, invalid("To", to), ""
		}
	case "sna", "auto", "rcs":
		return nil, 0, fail(60200, "Invalid parameter `Channel`: doppel's fake Twilio Verify does not support Channel=%s", channel), ""
	default:
		return nil, 0, invalid("Channel", channel), ""
	}
	if s := form.Get("EnableSnaClientToken"); s == "true" {
		return nil, 0, fail(60200, "Invalid parameter `EnableSnaClientToken`: doppel's fake Twilio Verify does not support silent network auth"), ""
	}
	if code := form.Get("CustomCode"); code != "" && !customCode.MatchString(code) {
		return nil, 0, invalid("CustomCode", code), ""
	}
	sid, _ := svc["sid"].(string)
	now := f.verifyTime()
	attempt := func() object {
		return object{"attempt_sid": f.verifyID("VL"), "channel": channel, "time": f.clock().UTC().Format("2006-01-02T15:04:05.000Z")}
	}

	v := f.pending(sid, to)
	status := 201
	if v != nil {
		attempts, _ := v.Resource["send_code_attempts"].([]any)
		if len(attempts) >= maxSends {
			return nil, 0, &apiError{status: 429, code: 60203, msg: "Max send attempts reached"}, ""
		}
		v.Resource["send_code_attempts"] = append(attempts, attempt())
		v.Resource["channel"] = channel
		v.Resource["date_updated"] = now
	} else {
		ve := f.verifyID("VE")
		code := form.Get("CustomCode")
		if code == "" {
			code = f.code(svc)
		}
		v = &verification{Code: code, Created: now, Resource: object{
			"sid": ve, "service_sid": sid, "account_sid": svc["account_sid"], "to": to, "channel": channel,
			"status": "pending", "valid": false, "lookup": object{}, "amount": nullable(form.Get("Amount")),
			"payee": nullable(form.Get("Payee")), "send_code_attempts": []any{attempt()}, "date_created": now,
			"date_updated": now, "sna": nil, "url": verifyHost + "/v2/Services/" + sid + "/Verifications/" + ve,
		}}
		if f.data.Verifications == nil {
			f.data.Verifications = map[string]*verification{}
		}
		f.data.Verifications[ve] = v
	}
	var body string
	if channel == "sms" || channel == "whatsapp" {
		name := form.Get("CustomFriendlyName")
		if name == "" {
			name, _ = svc["friendly_name"].(string)
		}
		body = fmt.Sprintf("Your %s verification code is: %s", name, v.Code)
	}
	return cloneObject(v.Resource), status, nil, body
}

func (f *Fake) expire(v *verification) {
	st := v.Resource["status"]
	if st != "pending" && st != "max_attempts_reached" {
		return
	}
	created, err := time.Parse(time.RFC3339, v.Created)
	if err == nil && !f.clock().Before(created.Add(verifyExpiry)) {
		v.Resource["status"] = "expired"
	}
}

func (f *Fake) pending(service, to string) *verification {
	sids := make([]string, 0, len(f.data.Verifications))
	for sid := range f.data.Verifications {
		sids = append(sids, sid)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(sids)))
	for _, sid := range sids {
		v := f.data.Verifications[sid]
		if v.Resource["service_sid"] != service || v.Resource["to"] != to {
			continue
		}
		f.expire(v)
		if st := v.Resource["status"]; st == "pending" || st == "max_attempts_reached" {
			return v
		}
	}
	return nil
}

func (f *Fake) verificationBySid(svc object, sid, method, path string, form url.Values) (object, int, *apiError) {
	v, ok := f.data.Verifications[sid]
	if !ok || v.Resource["service_sid"] != svc["sid"] {
		return nil, 0, notFound(path)
	}
	f.expire(v)
	if method == "GET" {
		return cloneObject(v.Resource), 200, nil
	}
	if e := unknownParams(form, []string{"Status"}); e != nil {
		return nil, 0, e
	}
	status := form.Get("Status")
	switch {
	case status == "":
		return nil, 0, missing("Status")
	case status != "canceled" && status != "approved":
		return nil, 0, invalid("Status", status)
	}
	if st := v.Resource["status"]; st != "pending" && st != "max_attempts_reached" {
		return nil, 0, notFound(path)
	}
	v.Resource["status"] = status
	v.Resource["valid"] = status == "approved"
	v.Resource["date_updated"] = f.verifyTime()
	return cloneObject(v.Resource), 200, nil
}

func (f *Fake) check(svc object, path string, form url.Values) (object, int, *apiError) {
	if e := unknownParams(form, []string{"Code", "To", "VerificationSid", "Amount", "Payee", "SnaClientToken"}); e != nil {
		return nil, 0, e
	}
	code, to, sid := form.Get("Code"), form.Get("To"), form.Get("VerificationSid")
	switch {
	case form.Get("SnaClientToken") != "":
		return nil, 0, fail(60200, "Invalid parameter `SnaClientToken`: doppel's fake Twilio Verify does not support silent network auth")
	case to == "" && sid == "":
		return nil, 0, fail(60200, "Invalid parameter: Either a `To` or a `VerificationSid` must be specified")
	case code == "":
		return nil, 0, missing("Code")
	case sid != "" && !verificationSid.MatchString(sid):
		return nil, 0, invalid("VerificationSid", sid)
	}
	var v *verification
	if sid != "" {
		if found, ok := f.data.Verifications[sid]; ok && found.Resource["service_sid"] == svc["sid"] && (to == "" || found.Resource["to"] == to) {
			f.expire(found)
			if st := found.Resource["status"]; st == "pending" || st == "max_attempts_reached" {
				v = found
			}
		}
	} else {
		v = f.pending(svc["sid"].(string), to)
	}
	if v == nil {
		return nil, 0, notFound(path)
	}
	if v.Resource["status"] == "max_attempts_reached" {
		return nil, 0, &apiError{status: 429, code: 60202, msg: "Max check attempts reached"}
	}
	r := v.Resource
	if code == v.Code {
		r["status"], r["valid"] = "approved", true
	} else if v.Checks++; v.Checks >= maxChecks {
		r["status"] = "max_attempts_reached"
	}
	r["date_updated"] = f.verifyTime()
	return object{
		"sid": r["sid"], "service_sid": r["service_sid"], "account_sid": r["account_sid"], "to": r["to"],
		"channel": r["channel"], "status": r["status"], "valid": r["valid"], "amount": r["amount"], "payee": r["payee"],
		"date_created": r["date_created"], "date_updated": r["date_updated"], "sna_attempts_error_codes": []any{},
	}, 200, nil
}
