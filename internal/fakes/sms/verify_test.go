package sms

import (
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	service1 = "VA00000000000000000000000000000001"
	ve1      = "VE00000000000000000000000000000001"
	services = "/v2/Services"
	verifs   = services + "/" + service1 + "/Verifications"
	checks   = services + "/" + service1 + "/VerificationCheck"
)

func form(kv ...string) string {
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	return v.Encode()
}

func verifyRig(t *testing.T, file string) *rig {
	g := newRig(t, file)
	if file == "" {
		if status, m := g.do("POST", services, form("FriendlyName", "Booking"), true); status != 201 {
			t.Fatalf("service: %d %v", status, m)
		}
	}
	return g
}

func TestVerifyService(t *testing.T) {
	g := newRig(t, "")
	status, m := g.do("POST", services, form("FriendlyName", "Booking", "CodeLength", "8", "LookupEnabled", "true"), true)
	if status != 201 || m["sid"] != service1 || m["account_sid"] != account || m["friendly_name"] != "Booking" ||
		m["code_length"] != float64(8) || m["lookup_enabled"] != true || m["dtmf_input_required"] != true ||
		m["date_created"] != "2026-01-05T09:00:00Z" || m["url"] != "https://verify.twilio.com/v2/Services/"+service1 {
		t.Fatalf("created: %d %v", status, m)
	}
	if links := m["links"].(map[string]any); links["verifications"] != "https://verify.twilio.com/v2/Services/"+service1+"/Verifications" {
		t.Fatalf("links: %v", links)
	}
	if status, got := g.do("GET", services+"/"+service1, "", true); status != 200 || !reflect.DeepEqual(got, m) {
		t.Fatalf("fetched: %d %v", status, got)
	}
	for body, code := range map[string]float64{
		"": 20001,
		form("FriendlyName", "x", "CodeLength", "3"): 60200,
		form("FriendlyName", "x", "Bogus", "1"):      60200,
	} {
		if status, m := g.do("POST", services, body, true); status != 400 || m["code"] != code {
			t.Errorf("%q: %d %v", body, status, m)
		}
	}
	if status, m := g.do("GET", services+"/VA00000000000000000000000000000009", "", true); status != 404 || m["code"] != float64(20404) ||
		m["message"] != "The requested resource /Services/VA00000000000000000000000000000009 was not found" {
		t.Fatalf("unknown service: %d %v", status, m)
	}
	g.do("POST", verifs, form("To", "+12025550142", "Channel", "sms"), true)
	if _, m := g.do("POST", checks, form("To", "+12025550142", "Code", "12345678"), true); m["status"] != "approved" {
		t.Fatalf("an eight-digit service's code: %v", m)
	}
	g.finish()
}

func TestVerifyStartAndCheck(t *testing.T) {
	g := verifyRig(t, "")
	status, v := g.do("POST", verifs, form("To", "+12025550142", "Channel", "sms", "Locale", "en"), true)
	want := map[string]any{
		"sid": ve1, "service_sid": service1, "account_sid": account, "to": "+12025550142", "channel": "sms",
		"status": "pending", "valid": false, "lookup": map[string]any{}, "amount": nil, "payee": nil, "sna": nil,
		"send_code_attempts": []any{map[string]any{"attempt_sid": "VL00000000000000000000000000000001", "channel": "sms", "time": "2026-01-05T09:00:00.000Z"}},
		"date_created":       "2026-01-05T09:00:00Z", "date_updated": "2026-01-05T09:00:00Z",
		"url": "https://verify.twilio.com/v2/Services/" + service1 + "/Verifications/" + ve1,
	}
	if status != 201 || !reflect.DeepEqual(v, want) {
		t.Fatalf("started: %d\n%v\nwant\n%v", status, v, want)
	}
	status, c := g.do("POST", checks, form("To", "+12025550142", "Code", "000000"), true)
	if status != 200 || c["status"] != "pending" || c["valid"] != false || c["sid"] != ve1 {
		t.Fatalf("wrong code: %d %v", status, c)
	}
	status, c = g.do("POST", checks, form("VerificationSid", ve1, "Code", "123456"), true)
	if status != 200 || c["status"] != "approved" || c["valid"] != true || c["to"] != "+12025550142" || c["channel"] != "sms" {
		t.Fatalf("right code: %d %v", status, c)
	}
	if _, ok := c["sna_attempts_error_codes"]; !ok {
		t.Fatalf("check resource: %v", c)
	}
	for _, body := range []string{form("To", "+12025550142", "Code", "123456"), form("VerificationSid", ve1, "Code", "123456")} {
		status, c = g.do("POST", checks, body, true)
		if status != 404 || c["code"] != float64(20404) || c["message"] != "The requested resource /Services/"+service1+"/VerificationCheck was not found" {
			t.Fatalf("check after approval: %d %v", status, c)
		}
	}
	if status, v := g.do("GET", verifs+"/"+ve1, "", true); status != 200 || v["status"] != "approved" || v["valid"] != true {
		t.Fatalf("fetch: %d %v", status, v)
	}
	if status, c := g.do("POST", checks, form("To", "+12025550199", "Code", "123456"), true); status != 404 {
		t.Fatalf("no verification: %d %v", status, c)
	}
	g.finish()
}

func TestVerifyResendAndLimits(t *testing.T) {
	g := verifyRig(t, "")
	to := "+12025550142"
	g.do("POST", verifs, form("To", to, "Channel", "sms"), true)
	status, v := g.do("POST", verifs, form("To", to, "Channel", "call"), true)
	attempts := v["send_code_attempts"].([]any)
	if status != 201 || v["sid"] != ve1 || v["channel"] != "call" || len(attempts) != 2 ||
		attempts[1].(map[string]any)["attempt_sid"] != "VL00000000000000000000000000000002" {
		t.Fatalf("resend: %d %v", status, v)
	}
	for i := 0; i < 3; i++ {
		g.do("POST", verifs, form("To", to, "Channel", "sms"), true)
	}
	if status, m := g.do("POST", verifs, form("To", to, "Channel", "sms"), true); status != 429 || m["code"] != float64(60203) {
		t.Fatalf("a sixth send: %d %v", status, m)
	}
	for i := 1; i <= 5; i++ {
		_, c := g.do("POST", checks, form("To", to, "Code", "999999"), true)
		want := "pending"
		if i == 5 {
			want = "max_attempts_reached"
		}
		if c["status"] != want || c["valid"] != false {
			t.Fatalf("check %d: %v", i, c)
		}
	}
	if status, m := g.do("POST", checks, form("To", to, "Code", "123456"), true); status != 429 || m["code"] != float64(60202) || m["message"] != "Max check attempts reached" {
		t.Fatalf("after max attempts, even the right code: %d %v", status, m)
	}
	if _, v := g.do("GET", verifs+"/"+ve1, "", true); v["status"] != "max_attempts_reached" {
		t.Fatalf("fetch: %v", v)
	}
	g.finish()
}

func TestVerifyUpdate(t *testing.T) {
	g := verifyRig(t, "")
	g.do("POST", verifs, form("To", "+12025550142", "Channel", "sms"), true)
	g.do("POST", verifs, form("To", "a@example.com", "Channel", "email"), true)
	ve2 := "VE00000000000000000000000000000002"
	if status, v := g.do("POST", verifs+"/"+ve1, form("Status", "canceled"), true); status != 200 || v["status"] != "canceled" || v["valid"] != false {
		t.Fatalf("cancel: %d %v", status, v)
	}
	if status, _ := g.do("POST", checks, form("To", "+12025550142", "Code", "123456"), true); status != 404 {
		t.Fatalf("check of a canceled verification: %d", status)
	}
	if status, _ := g.do("POST", verifs+"/"+ve1, form("Status", "approved"), true); status != 404 {
		t.Fatalf("update of a canceled verification: %d", status)
	}
	if status, v := g.do("POST", verifs+"/"+ve2, form("Status", "approved"), true); status != 200 || v["status"] != "approved" || v["valid"] != true {
		t.Fatalf("approve: %d %v", status, v)
	}
	for body, code := range map[string]float64{"": 20001, form("Status", "pending"): 60200} {
		if status, m := g.do("POST", verifs+"/"+ve2, body, true); status != 400 || m["code"] != code {
			t.Errorf("update %q: %d %v", body, status, m)
		}
	}
	if status, m := g.do("GET", verifs+"/VE00000000000000000000000000000009", "", true); status != 404 || m["code"] != float64(20404) {
		t.Fatalf("unknown verification: %d %v", status, m)
	}
	_, v := g.do("POST", verifs, form("To", "+12025550142", "Channel", "whatsapp"), true)
	if v["sid"] != "VE00000000000000000000000000000003" {
		t.Fatalf("a new verification after cancel: %v", v)
	}
	g.finish()
}

func TestVerifyErrors(t *testing.T) {
	g := verifyRig(t, "")
	for _, c := range []struct {
		body   string
		status int
		code   float64
	}{
		{form("Channel", "sms"), 400, 20001},
		{form("To", "+12025550142"), 400, 20001},
		{form("To", "+12025550142", "Channel", "pigeon"), 400, 60200},
		{form("To", "+12025550142", "Channel", "sna"), 400, 60200},
		{form("To", "12025550142", "Channel", "sms"), 400, 60200},
		{form("To", "not-an-email", "Channel", "email"), 400, 60200},
		{form("To", "+15005550001", "Channel", "sms"), 400, 60200},
		{form("To", "+15005550009", "Channel", "sms"), 400, 60205},
		{form("To", "+12025550142", "Channel", "sms", "Colour", "red"), 400, 60200},
		{form("To", "+12025550142", "Channel", "sms", "CustomCode", "1"), 400, 60200},
	} {
		status, m := g.do("POST", verifs, c.body, true)
		if status != c.status || m["code"] != c.code || !strings.HasPrefix(m["more_info"].(string), "https://www.twilio.com/docs/errors/") {
			t.Errorf("%q: %d %v", c.body, status, m)
		}
	}
	if status, _ := g.do("POST", verifs, form("To", "+15005550009", "Channel", "call"), true); status != 201 {
		t.Fatalf("a call to a landline: %d", status)
	}
	if status, m := g.do("POST", services+"/VA00000000000000000000000000000009/Verifications", form("To", "+12025550142", "Channel", "sms"), true); status != 404 || m["code"] != float64(20404) {
		t.Fatalf("unknown service: %d %v", status, m)
	}
	for body, code := range map[string]float64{form("Code", "1"): 60200, form("To", "+12025550142"): 20001, form("VerificationSid", "nope", "Code", "1"): 60200} {
		if status, m := g.do("POST", checks, body, true); status != 400 || m["code"] != code {
			t.Errorf("check %q: %d %v", body, status, m)
		}
	}
	for _, p := range []string{services + "/" + service1 + "/Webhooks", services} {
		if status, m := g.do("GET", p, "", true); status != 404 || !strings.Contains(m["message"].(string), "does not support") {
			t.Errorf("GET %s: %d %v", p, status, m)
		}
	}
	if status, _ := g.do("POST", verifs, form("To", "+12025550142", "Channel", "sms"), false); status != 401 {
		t.Fatalf("without credentials: %d", status)
	}
	g.finish()
}

func TestVerifyConfig(t *testing.T) {
	g := newRig(t, "")
	preset := "VA0123456789abcdef0123456789abcdef"
	g.f.SetVerify(VerifyConfig{Code: "4242", Services: map[string]string{preset: "Console app"}})
	if status, m := g.do("GET", services+"/"+preset, "", true); status != 200 || m["friendly_name"] != "Console app" || m["code_length"] != float64(6) {
		t.Fatalf("configured service: %d %v", status, m)
	}
	p := services + "/" + preset
	g.do("POST", p+"/Verifications", form("To", "+12025550142", "Channel", "sms"), true)
	if _, c := g.do("POST", p+"/VerificationCheck", form("To", "+12025550142", "Code", "123456"), true); c["status"] != "pending" {
		t.Fatalf("the default code must not pass when one is configured: %v", c)
	}
	if _, c := g.do("POST", p+"/VerificationCheck", form("To", "+12025550142", "Code", "4242"), true); c["status"] != "approved" {
		t.Fatalf("configured code: %v", c)
	}
	g.do("POST", p+"/Verifications", form("To", "+12025550143", "Channel", "sms", "CustomCode", "777777"), true)
	if _, c := g.do("POST", p+"/VerificationCheck", form("To", "+12025550143", "Code", "777777"), true); c["status"] != "approved" {
		t.Fatalf("custom code: %v", c)
	}
	g.finish()

	for _, c := range []Config{{VerifyCode: "12"}, {VerifyCode: "abcd"}, {VerifyServices: map[string]string{"VA1": "x"}}, {VerifyServices: map[string]string{preset: ""}}} {
		if err := c.Check(nil); err == nil || !strings.Contains(err.Error(), "fakes.sms.verify_") {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestVerifyStateAndExpiry(t *testing.T) {
	g := verifyRig(t, "")
	g.do("POST", verifs, form("To", "+12025550142", "Channel", "sms"), true)
	g.do("POST", verifs, form("To", "+12025550143", "Channel", "sms"), true)
	g.finish()

	g2 := newRig(t, g.file)
	if _, c := g2.do("POST", checks, form("To", "+12025550142", "Code", "123456"), true); c["status"] != "approved" {
		t.Fatalf("a check in a fork: %v", c)
	}
	if _, v := g2.do("POST", verifs, form("To", "+12025550144", "Channel", "sms"), true); v["sid"] != "VE00000000000000000000000000000003" {
		t.Fatalf("counters: %v", v)
	}
	g2.finish()

	g3 := newRig(t, g.file)
	g3.f.clock = func() time.Time { return clock.Add(10 * time.Minute) }
	if status, _ := g3.do("POST", checks, form("To", "+12025550143", "Code", "123456"), true); status != 404 {
		t.Fatalf("a check ten minutes later: %d", status)
	}
	if _, v := g3.do("GET", verifs+"/VE00000000000000000000000000000002", "", true); v["status"] != "expired" {
		t.Fatalf("fetch ten minutes later: %v", v)
	}
	g3.finish()
}

func TestVerifyEntries(t *testing.T) {
	g := verifyRig(t, "")
	r := httptest.NewRequest("POST", "http://fake"+verifs, strings.NewReader(form("To", "+12025550142", "Channel", "sms", "CustomFriendlyName", "Acme")))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetBasicAuth(account, "token")
	w := httptest.NewRecorder()
	g.f.ServeHTTP(w, r)
	if got := w.Header().Get(SMSBodyHeader); got != "" {
		t.Fatalf("the response tells the app the text: %q", got)
	}
	g.do("POST", verifs, form("To", "a@example.com", "Channel", "email"), true)
	g.do("POST", checks, form("To", "+12025550142", "Code", "123456"), true)
	g.do("POST", verifs, form("To", "+12025550143", "Channel", "whatsapp"), true)
	calls := g.finish()
	var recorded any
	for _, c := range calls {
		if strings.HasSuffix(c.Path, "/Verifications") {
			recorded = c.Headers[SMSBodyHeader]
			break
		}
	}
	if recorded != "Your Acme verification code is: 123456" {
		t.Fatalf("recorded text: %v", recorded)
	}
	var texts []map[string]any
	inCalls := 0
	for _, c := range calls {
		section, items, ok := Kind.Entries(c)
		switch {
		case ok && section == "sms":
			texts = append(texts, items...)
		case !ok:
			inCalls++
		default:
			t.Fatalf("%+v went to %q", c, section)
		}
	}
	want := []map[string]any{
		{"ServiceSid": service1, "To": "+12025550142", "Channel": "sms", "CustomFriendlyName": "Acme", "Body": "Your Acme verification code is: 123456"},
		{"ServiceSid": service1, "To": "+12025550143", "Channel": "whatsapp", "Body": "Your Booking verification code is: 123456"},
	}
	if !reflect.DeepEqual(texts, want) {
		t.Fatalf("texts\n%v\nwant\n%v", texts, want)
	}
	if inCalls != 3 {
		t.Fatalf("calls: %d", inCalls)
	}
}
