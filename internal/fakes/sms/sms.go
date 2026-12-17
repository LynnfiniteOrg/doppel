package sms

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const AuthToken = "doppel_fake_twilio_auth_token"

const apiVersion = "2010-04-01"

type Fake struct {
	mu       sync.Mutex
	file     string
	data     data
	clock    func() time.Time
	rec      *record.Recorder
	act      *record.Activity
	hooks    *webhook.Queue
	recorded chan struct{}
	appMu    sync.Mutex
	app      string
	client   *http.Client
	verify   VerifyConfig
}

type data struct {
	Counter        int                       `json:"counter"`
	Messages       map[string]map[string]any `json:"messages"`
	VerifyCounters map[string]int            `json:"verify_counters,omitempty"`
	Services       map[string]object         `json:"services,omitempty"`
	Verifications  map[string]*verification  `json:"verifications,omitempty"`
}

type object = map[string]any

func New(file string, clock func() time.Time, rec *record.Recorder, act *record.Activity, hooks *webhook.Queue) (*Fake, error) {
	f := &Fake{
		file:   file,
		data:   data{Messages: map[string]map[string]any{}},
		clock:  clock,
		rec:    rec,
		act:    act,
		hooks:  hooks,
		client: &http.Client{Timeout: 30 * time.Second},
	}
	if b, err := os.ReadFile(file); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&f.data); err != nil {
			return nil, fmt.Errorf("sms fake state: %w", err)
		}
		if f.data.Messages == nil {
			f.data.Messages = map[string]map[string]any{}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return f, nil
}

func (f *Fake) SetApp(url string, transport http.RoundTripper) {
	f.appMu.Lock()
	f.app = strings.TrimRight(url, "/")
	f.client.Transport = transport
	f.appMu.Unlock()
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.MarshalIndent(f.data, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.file, b, 0o644)
}

func writeJSON(w http.ResponseWriter, status int, v any) []byte {
	body, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Doppel-Service", "fake sms")
	w.WriteHeader(status)
	w.Write(body)
	return body
}

type apiError struct {
	status int
	code   int
	msg    string
}

func fail(code int, format string, args ...any) *apiError {
	return &apiError{status: 400, code: code, msg: fmt.Sprintf(format, args...)}
}

func (e *apiError) body() object {
	return object{"code": e.code, "message": e.msg, "more_info": fmt.Sprintf("https://www.twilio.com/docs/errors/%d", e.code), "status": e.status}
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.act.Begin()
	defer f.act.End()
	recorded := make(chan struct{})
	defer close(recorded)
	raw, _ := io.ReadAll(r.Body)
	reqBody := record.Body(r.Header.Get("Content-Type"), raw)
	call := record.Call{Service: "sms", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Request: reqBody}
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
		e := &apiError{status: 401, code: 20003, msg: "Authenticate"}
		call.Status = 401
		writeJSON(w, 401, e.body())
		f.rec.AddStray(call)
		return
	}
	form, _ := url.ParseQuery(string(raw))
	f.mu.Lock()
	f.recorded = recorded
	var out object
	var status int
	var apiErr *apiError
	if strings.HasPrefix(r.URL.Path, "/v2/") {
		account, _, _ := r.BasicAuth()
		var smsBody string
		out, status, apiErr, smsBody = f.routeVerify(r.Method, r.URL.Path, account, form)
		if smsBody != "" && apiErr == nil {
			call.Headers = map[string]any{SMSBodyHeader: smsBody}
		}
	} else {
		out, status, apiErr = f.route(r.Method, r.URL.Path, form)
	}
	f.recorded = nil
	f.mu.Unlock()
	resp := any(out)
	if apiErr != nil {
		status, resp = apiErr.status, apiErr.body()
	}
	body := writeJSON(w, status, resp)
	call.Status = status
	call.Response = record.Body("application/json", body)
	f.rec.Add(call)
}

func (f *Fake) route(method, path string, form url.Values) (object, int, *apiError) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 4 && parts[0] == apiVersion && parts[1] == "Accounts" {
		account, rest := parts[2], parts[3:]
		switch {
		case method == "POST" && len(rest) == 1 && rest[0] == "Messages.json":
			return f.send(account, form)
		case method == "GET" && len(rest) == 2 && rest[0] == "Messages" && strings.HasSuffix(rest[1], ".json"):
			return f.fetch(account, strings.TrimSuffix(rest[1], ".json"), path)
		}
	}
	return nil, 0, &apiError{status: 404, code: 20404, msg: fmt.Sprintf("doppel's fake Twilio does not support %s %s", method, path)}
}

var (
	toErrors = map[string]func(to, from string) *apiError{
		"+15005550001": func(to, _ string) *apiError {
			return fail(21211, "The 'To' number %s is not a valid phone number.", to)
		},
		"+15005550002": func(to, from string) *apiError {
			return fail(21612, "The 'To' phone number: %s, is not currently reachable using the 'From' phone number: %s via SMS.", to, from)
		},
		"+15005550003": func(to, _ string) *apiError {
			return fail(21408, "Permission to send an SMS has not been enabled for the region indicated by the 'To' number: %s.", to)
		},
		"+15005550004": func(string, string) *apiError { return fail(21610, "Attempt to send to unsubscribed recipient") },
		"+15005550009": func(to, _ string) *apiError { return fail(21614, "'To' number %s is not a valid mobile number", to) },
	}
	fromErrors = map[string]func(from string) *apiError{
		"+15005550001": func(from string) *apiError {
			return fail(21212, "The 'From' number %s is not a valid phone number, shortcode, or alphanumeric sender ID.", from)
		},
		"+15005550007": func(from string) *apiError {
			return fail(21606, "The From phone number %s is not a valid, SMS-capable Twilio phone number or alphanumeric sender ID.", from)
		},
		"+15005550008": func(string) *apiError {
			return fail(21611, "This From number has exceeded the maximum number of queued messages")
		},
	}
)

var (
	e164   = regexp.MustCompile(`^\+[1-9][0-9]{1,14}$`)
	sender = regexp.MustCompile(`^[A-Za-z0-9 ]{1,11}$`)
)

func (f *Fake) send(account string, form url.Values) (object, int, *apiError) {
	to, from, service, body := form.Get("To"), form.Get("From"), form.Get("MessagingServiceSid"), form.Get("Body")
	switch {
	case to == "":
		return nil, 0, fail(21604, "A 'To' phone number is required.")
	case from == "" && service == "":
		return nil, 0, fail(21603, "A 'From' or 'MessagingServiceSid' parameter is required.")
	case body == "" && form.Get("MediaUrl") == "" && form.Get("ContentSid") == "":
		return nil, 0, fail(21602, "Message body is required.")
	}
	number := strings.TrimPrefix(to, "whatsapp:")
	if !e164.MatchString(number) {
		return nil, 0, fail(21211, "The 'To' number %s is not a valid phone number.", to)
	}
	if from != "" && !e164.MatchString(strings.TrimPrefix(from, "whatsapp:")) && !sender.MatchString(from) {
		return nil, 0, fail(21212, "The 'From' number %s is not a valid phone number, shortcode, or alphanumeric sender ID.", from)
	}
	if e, ok := toErrors[number]; ok {
		return nil, 0, e(to, from)
	}
	if e, ok := fromErrors[from]; ok {
		return nil, 0, e(from)
	}
	callback := form.Get("StatusCallback")
	var target *url.URL
	if callback != "" {
		u, err := url.Parse(callback)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, 0, fail(21609, "The StatusCallback URL %s is not a valid URL.", callback)
		}
		target = u
	}

	f.data.Counter++
	sid := fmt.Sprintf("SM%032x", f.data.Counter)
	now := f.clock().UTC().Format(time.RFC1123Z)
	uri := fmt.Sprintf("/%s/Accounts/%s/Messages/%s.json", apiVersion, account, sid)
	msg := object{
		"account_sid": account, "api_version": apiVersion, "body": body, "date_created": now, "date_sent": nil,
		"date_updated": now, "direction": "outbound-api", "error_code": nil, "error_message": nil,
		"from": nullable(from), "messaging_service_sid": nullable(service), "num_media": strconv.Itoa(len(form["MediaUrl"])),
		"num_segments": strconv.Itoa(max(1, (len([]rune(body))+159)/160)), "price": nil, "price_unit": "USD", "sid": sid,
		"status": "queued", "to": to, "uri": uri,
		"subresource_uris": object{"media": strings.TrimSuffix(uri, ".json") + "/Media.json", "feedback": strings.TrimSuffix(uri, ".json") + "/Feedback.json"},
	}
	created := cloneObject(msg)
	msg["status"], msg["date_sent"] = "delivered", now
	f.data.Messages[sid] = msg
	if target != nil {
		f.emit(target, callback, msg, "sent")
		f.emit(target, callback, msg, "delivered")
	}
	return created, 201, nil
}

func (f *Fake) fetch(account, sid, path string) (object, int, *apiError) {
	msg, ok := f.data.Messages[sid]
	if !ok || msg["account_sid"] != account {
		return nil, 0, &apiError{status: 404, code: 20404, msg: fmt.Sprintf("The requested resource %s was not found", path)}
	}
	return msg, 200, nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func cloneObject(m object) object {
	out := make(object, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (f *Fake) emit(target *url.URL, callbackURL string, msg object, status string) {
	params := url.Values{
		"AccountSid": {msg["account_sid"].(string)}, "ApiVersion": {apiVersion}, "MessageSid": {msg["sid"].(string)},
		"MessageStatus": {status}, "SmsSid": {msg["sid"].(string)}, "SmsStatus": {status}, "To": {msg["to"].(string)},
	}
	if from, ok := msg["from"].(string); ok {
		params.Set("From", from)
	}
	if service, ok := msg["messaging_service_sid"].(string); ok {
		params.Set("MessagingServiceSid", service)
	}
	payload := params.Encode()
	signature := Sign(AuthToken, callbackURL, params)
	recorded := f.recorded
	f.hooks.Push(func() {
		if recorded != nil {
			<-recorded
		}
		f.deliver(target, payload, signature)
	})
}

func Sign(authToken, callbackURL string, params url.Values) string {
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	sort.Strings(names)
	mac := hmac.New(sha1.New, []byte(authToken))
	mac.Write([]byte(callbackURL))
	for _, name := range names {
		for _, v := range params[name] {
			mac.Write([]byte(name + v))
		}
	}
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func (f *Fake) deliver(target *url.URL, payload, signature string) {
	f.appMu.Lock()
	app, client := f.app, &http.Client{Timeout: f.client.Timeout, Transport: f.client.Transport}
	f.appMu.Unlock()
	if app == "" {
		return
	}
	dest := app + target.EscapedPath()
	if target.RawQuery != "" {
		dest += "?" + target.RawQuery
	}
	req, err := http.NewRequest("POST", dest, strings.NewReader(payload))
	if err != nil {
		return
	}
	call := record.Call{Service: "sms", Kind: record.Webhook, Method: "POST", Path: target.Path, Request: record.Body("application/x-www-form-urlencoded", []byte(payload))}
	if target.RawQuery != "" {
		call.Query = record.Form(target.Query())
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "TwilioProxy/1.1")
	req.Header.Set("X-Twilio-Signature", signature)
	resp, err := client.Do(req)
	if err != nil {
		call.Response = "delivery failed: " + err.Error()
		f.rec.Add(call)
		return
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	call.Status = resp.StatusCode
	call.Response = record.Body(resp.Header.Get("Content-Type"), body)
	f.rec.Add(call)
}
