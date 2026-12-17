package fcm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const StableURL = "http://doppel-fake-fcm"

const (
	TokenPath          = "/token"
	BatchAddPath       = "/iid/v1:batchAdd"
	BatchRemovePath    = "/iid/v1:batchRemove"
	UnregisterPath     = "/_doppel/tokens/unregister"
	ServiceAccountPath = "/_doppel/service-account.json"
)

const (
	TokenUnregistered = "doppel-unregistered"
	TokenInvalid      = "doppel-invalid"
	TokenMismatch     = "doppel-sender-id-mismatch"
	TokenQuota        = "doppel-quota-exceeded"
	TokenUnavailable  = "doppel-unavailable"
)

type Fake struct {
	mu      sync.Mutex
	file    string
	project string
	data    data
	clock   func() time.Time
	rec     *record.Recorder
	act     *record.Activity
	base    string
	auth    *googleauth.Auth
}

type data struct {
	Messages     int      `json:"messages"`
	Unregistered []string `json:"unregistered,omitempty"`
	Failed       []string `json:"failed,omitempty"`
}

func New(file, project string, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	f := &Fake{file: file, project: project, clock: clock, rec: rec, act: act, base: StableURL}
	if b, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(b, &f.data); err != nil {
			return nil, fmt.Errorf("fcm fake state: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	auth, err := googleauth.Open(filepath.Dir(file), clock)
	if err != nil {
		return nil, err
	}
	f.auth = auth
	auth.AddServiceAccount(project, StableURL+TokenPath)
	return f, nil
}

func (f *Fake) SetBaseURL(url string) {
	f.mu.Lock()
	f.base = strings.TrimSuffix(url, "/")
	f.mu.Unlock()
	f.auth.AddServiceAccount(f.project, f.base+TokenPath)
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.MarshalIndent(f.data, "", "  ")
	if err != nil {
		return err
	}
	return errors.Join(os.WriteFile(f.file, b, 0o644), f.auth.Close())
}

type reply struct {
	status   int
	header   http.Header
	body     []byte
	stray    bool
	request  any
	response any
}

func jsonReply(status int, v any) reply {
	b, _ := json.Marshal(v)
	return reply{status: status, body: b}
}

var statusNames = map[int]string{
	400: "INVALID_ARGUMENT", 401: "UNAUTHENTICATED", 403: "PERMISSION_DENIED", 404: "NOT_FOUND",
	405: "METHOD_NOT_ALLOWED", 409: "ALREADY_EXISTS", 429: "RESOURCE_EXHAUSTED", 500: "INTERNAL",
	501: "UNIMPLEMENTED", 503: "UNAVAILABLE",
}

func googleError(status int, fcmCode, message string, details ...any) reply {
	e := map[string]any{"code": status, "message": message, "status": statusNames[status]}
	if fcmCode != "" {
		details = append([]any{map[string]any{"@type": "type.googleapis.com/google.firebase.fcm.v1.FcmError", "errorCode": fcmCode}}, details...)
	}
	if len(details) > 0 {
		e["details"] = details
	}
	return jsonReply(status, map[string]any{"error": e})
}

func badRequest(field, message string) reply {
	return googleError(400, "INVALID_ARGUMENT", message, map[string]any{
		"@type":           "type.googleapis.com/google.rpc.BadRequest",
		"fieldViolations": []any{map[string]any{"field": field, "description": message}},
	})
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == UnregisterPath || (googleauth.Direct(r) && f.auth.UserSignIn()) {
		defer fake.Direct(f.act, nil)()
	}
	f.act.Begin()
	defer f.act.End()
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	f.mu.Lock()
	rep := f.route(r, raw)
	f.mu.Unlock()

	for k, v := range rep.header {
		w.Header()[k] = v
	}
	if len(rep.body) > 0 && w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	}
	w.WriteHeader(rep.status)
	w.Write(rep.body)

	call := record.Call{Service: "fcm", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Status: rep.status,
		Request: rep.request, Response: rep.response}
	if call.Request == nil && len(raw) > 0 {
		call.Request = record.Body(r.Header.Get("Content-Type"), raw)
	}
	if call.Response == nil {
		call.Response = record.Body("application/json", rep.body)
	}
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	if v := rep.header.Get("Retry-After"); v != "" {
		call.Headers = map[string]any{"retry-after": v}
	}
	if rep.stray {
		f.rec.AddStray(call)
	} else {
		f.rec.Add(call)
	}
}

var sendPath = regexp.MustCompile(`^/v1/projects/([^/]+)/messages:send$`)

func (f *Fake) route(r *http.Request, raw []byte) reply {
	path := r.URL.Path
	post := r.Method == http.MethodPost
	switch {
	case path == TokenPath || path == "/o/oauth2/token" || path == "/oauth2/v4/token":
		if post {
			return f.token(r, raw)
		}
	case sendPath.MatchString(path):
		if post {
			return f.send(r, sendPath.FindStringSubmatch(path)[1], raw)
		}
	case path == BatchAddPath || path == BatchRemovePath:
		if post {
			return f.batch(r, raw)
		}
	case path == UnregisterPath:
		if post {
			return f.unregister(raw)
		}
	case path == ServiceAccountPath:
		if r.Method == http.MethodGet {
			return jsonReply(200, ServiceAccount(f.project, f.base))
		}
	case strings.HasPrefix(path, "/v1/projects/") && strings.Contains(path, "/registrations/"):
		return googleError(501, "", fmt.Sprintf("doppel's fake FCM does not implement %s %s (topic subscriptions through the v1 registrations API); use the Instance ID API (iid/v1:batchAdd, firebase-admin's subscribeToTopicLegacy)", r.Method, path))
	case path == "/fcm/send" || path == "/batch":
		return googleError(404, "", fmt.Sprintf("%s is FCM's legacy API, which Google shut down in 2024; doppel's fake FCM serves the HTTP v1 API", path))
	default:
		if signIn, ok := f.auth.Serve(r, raw); ok {
			return fromSignIn(signIn)
		}
		rep := googleError(404, "", fmt.Sprintf("doppel's fake FCM does not serve %s %s", r.Method, path))
		rep.stray = r.Header.Get("Authorization") == ""
		return rep
	}
	rep := googleError(405, "", fmt.Sprintf("doppel's fake FCM does not answer %s %s", r.Method, path))
	rep.header = http.Header{"Allow": {map[bool]string{true: "GET", false: "POST"}[path == ServiceAccountPath]}}
	return rep
}

func (f *Fake) token(r *http.Request, raw []byte) reply { return fromSignIn(f.auth.Token(r, raw)) }

func fromSignIn(g googleauth.Reply) reply {
	rep := reply{status: g.Status, header: g.Header, body: g.Body, stray: g.Stray, request: g.Request, response: g.Response}
	if g.ContentType != "" && !strings.HasPrefix(g.ContentType, "application/json") {
		rep.header = rep.header.Clone()
		if rep.header == nil {
			rep.header = http.Header{}
		}
		rep.header.Set("Content-Type", g.ContentType)
	}
	return rep
}

func (f *Fake) authorize(r *http.Request) (string, *reply) {
	auth := r.Header.Get("Authorization")
	if auth == "" {
		rep := googleError(401, "", "Request is missing required authentication credential. Expected OAuth 2 access token, login cookie or other valid authentication credential. See https://developers.google.com/identity/sign-in/web/devconsole-project.")
		rep.header = http.Header{"Www-Authenticate": {`Bearer realm="https://accounts.google.com/"`}}
		rep.stray = true
		return "", &rep
	}
	scheme, tok, _ := strings.Cut(auth, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		rep := googleError(401, "", "Request had invalid authentication credentials. Expected OAuth 2 access token, login cookie or other valid authentication credential. (doppel's fake FCM takes a Bearer access token from its token endpoint; server keys are no longer accepted)")
		return "", &rep
	}
	id, err := f.auth.Check(strings.TrimSpace(tok))
	project, scopes := id.Project, id.Scopes
	if id.User {
		project = f.project
	}
	if err != nil {
		rep := googleError(401, "", "Request had invalid authentication credentials. Expected OAuth 2 access token, login cookie or other valid authentication credential. ("+err.Error()+")")
		rep.header = http.Header{"Www-Authenticate": {`Bearer realm="https://accounts.google.com/", error="invalid_token"`}}
		return "", &rep
	}
	if !slices.ContainsFunc(scopes, func(s string) bool { return slices.Contains(sendScopes, s) }) {
		rep := googleError(403, "", "Request had insufficient authentication scopes.", map[string]any{
			"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "ACCESS_TOKEN_SCOPE_INSUFFICIENT", "domain": "googleapis.com",
		})
		return "", &rep
	}
	return project, nil
}

func (f *Fake) tokenError(tok string) (status int, code, message string, once bool) {
	switch {
	case slices.Contains(f.data.Unregistered, tok) || strings.HasPrefix(tok, TokenUnregistered):
		return 404, "UNREGISTERED", "Requested entity was not found.", false
	case strings.HasPrefix(tok, TokenInvalid):
		return 400, "INVALID_ARGUMENT", "The registration token is not a valid FCM registration token", false
	case strings.HasPrefix(tok, TokenMismatch):
		return 403, "SENDER_ID_MISMATCH", "SenderId mismatch", false
	case strings.HasPrefix(tok, TokenQuota) && !slices.Contains(f.data.Failed, tok):
		return 429, "QUOTA_EXCEEDED", "Quota exceeded for quota metric 'Messages to a device' of service 'fcm.googleapis.com'.", true
	case strings.HasPrefix(tok, TokenUnavailable) && !slices.Contains(f.data.Failed, tok):
		return 503, "UNAVAILABLE", "The service is currently unavailable.", true
	}
	return 0, "", "", false
}

func (f *Fake) unregister(raw []byte) reply {
	var req struct {
		Token string `json:"token"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Token == "" {
		return googleError(400, "", `send {"token": "<device registration token>"}`)
	}
	if !slices.Contains(f.data.Unregistered, req.Token) {
		f.data.Unregistered = append(f.data.Unregistered, req.Token)
	}
	return jsonReply(200, map[string]any{"token": req.Token, "state": "unregistered"})
}

var topicName = regexp.MustCompile(`^[a-zA-Z0-9-_.~%]+$`)

func (f *Fake) batch(r *http.Request, raw []byte) reply {
	if r.Header.Get("Authorization") == "" {
		rep := jsonReply(401, map[string]string{"error": "Unauthorized"})
		rep.stray = true
		return rep
	}
	if strings.HasPrefix(r.Header.Get("Authorization"), "key=") {
		return jsonReply(401, map[string]string{"error": "Unauthorized"})
	}
	if _, rep := f.authorize(r); rep != nil {
		return *rep
	}
	if !strings.EqualFold(r.Header.Get("access_token_auth"), "true") {
		return jsonReply(401, map[string]string{"error": "Unauthorized (send access_token_auth: true with an OAuth access token)"})
	}
	var req struct {
		To     string   `json:"to"`
		Tokens []string `json:"registration_tokens"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return jsonReply(400, map[string]string{"error": "InvalidJson"})
	}
	if name, ok := strings.CutPrefix(req.To, "/topics/"); !ok || !topicName.MatchString(name) {
		return jsonReply(400, map[string]string{"error": "InvalidTopicName"})
	}
	if len(req.Tokens) == 0 || len(req.Tokens) > 1000 {
		return jsonReply(400, map[string]string{"error": "InvalidRegistrationTokens (1 to 1000 registration_tokens)"})
	}
	results := []any{}
	for _, tok := range req.Tokens {
		switch status, _, _, _ := f.tokenError(tok); status {
		case 404:
			results = append(results, map[string]string{"error": "NOT_FOUND"})
		case 400:
			results = append(results, map[string]string{"error": "INVALID_ARGUMENT"})
		default:
			results = append(results, map[string]string{})
		}
	}
	return jsonReply(200, map[string]any{"results": results})
}

var (
	messageFields      = []string{"name", "data", "notification", "android", "webpush", "apns", "fcm_options", "token", "topic", "condition", "fid"}
	notificationFields = []string{"title", "body", "image"}
	configFields       = map[string][]string{
		"android":     {"collapse_key", "priority", "ttl", "restricted_package_name", "data", "notification", "fcm_options", "direct_boot_ok", "bandwidth_constrained_ok", "restricted_satellite_ok"},
		"webpush":     {"headers", "data", "notification", "fcm_options"},
		"apns":        {"headers", "payload", "fcm_options", "live_activity_token"},
		"fcm_options": {"analytics_label"},
	}
	targets = []string{"token", "topic", "condition", "fid"}
)

func snake(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

func normalize(obj map[string]any, known []string, at string) (map[string]any, string) {
	out := map[string]any{}
	for k, v := range obj {
		name := snake(k)
		if !slices.Contains(known, name) {
			return nil, at + k
		}
		out[name] = v
	}
	return out, ""
}

func unknownField(at, name string) reply {
	parent := strings.TrimSuffix(at, ".")
	msg := fmt.Sprintf("Invalid JSON payload received. Unknown name %q at '%s': Cannot find field.", name, parent)
	if parent == "" {
		msg = fmt.Sprintf("Invalid JSON payload received. Unknown name %q: Cannot find field.", name)
	}
	return badRequest(parent, msg)
}

var ttlPattern = regexp.MustCompile(`^(\d+)(\.\d{1,9})?s$`)

func reservedData(k string) bool {
	return k == "from" || k == "message_type" || strings.HasPrefix(k, "google.") || strings.HasPrefix(k, "gcm.notification.")
}

func (f *Fake) send(r *http.Request, project string, raw []byte) reply {
	tokProject, rep := f.authorize(r)
	if rep != nil {
		return *rep
	}
	if project != f.project || tokProject != f.project {
		return googleError(403, "", fmt.Sprintf("Permission 'cloudmessaging.messages.create' denied on resource '//cloudresourcemanager.googleapis.com/projects/%s' (or it may not exist).", project))
	}
	var body map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return badRequest("", fmt.Sprintf("Invalid JSON payload received. %v", err))
	}
	body, bad := normalize(body, []string{"message", "validate_only"}, "")
	if bad != "" {
		return unknownField("", bad)
	}
	validateOnly := false
	if v, ok := body["validate_only"]; ok {
		b, isBool := v.(bool)
		if !isBool {
			return badRequest("validate_only", fmt.Sprintf("Invalid value at 'validate_only' (TYPE_BOOL), %v", v))
		}
		validateOnly = b
	}
	m, ok := body["message"].(map[string]any)
	if !ok {
		return badRequest("message", "Request contains an invalid argument. (message is required and must be an object)")
	}
	msg, bad := normalize(m, messageFields, "message.")
	if bad != "" {
		return unknownField("message.", bad[len("message."):])
	}
	delete(msg, "name")

	var target string
	for _, t := range targets {
		if _, ok := msg[t]; !ok {
			continue
		}
		if target != "" {
			return badRequest("message", fmt.Sprintf("Invalid value at 'message' (oneof field 'target' is already set. Cannot set '%s')", t))
		}
		target = t
	}
	if target == "" {
		return badRequest("message", "Recipient of the message is not set.")
	}
	to, ok := msg[target].(string)
	if !ok || to == "" {
		return badRequest("message."+target, fmt.Sprintf("Invalid value at 'message.%s' (TYPE_STRING)", target))
	}
	if target == "topic" && !topicName.MatchString(to) {
		return badRequest("message.topic", fmt.Sprintf("Invalid topic name %q: a topic name matches [a-zA-Z0-9-_.~%%]+, without the /topics/ prefix", to))
	}

	size := 0
	if d, ok := msg["data"]; ok {
		dm, ok := d.(map[string]any)
		if !ok {
			return badRequest("message.data", "Invalid value at 'message.data' (type.googleapis.com/google.protobuf.Struct)")
		}
		for k, v := range dm {
			s, ok := v.(string)
			if !ok {
				return badRequest("message.data", fmt.Sprintf("Invalid value at 'message.data[%s].value' (TYPE_STRING), %v", k, v))
			}
			if reservedData(k) {
				return badRequest("message.data", fmt.Sprintf("Invalid data payload key: %s", k))
			}
			size += len(k) + len(s)
		}
	}
	if n, ok := msg["notification"]; ok {
		nm, ok := n.(map[string]any)
		if !ok {
			return badRequest("message.notification", "Invalid value at 'message.notification'")
		}
		nm, bad := normalize(nm, notificationFields, "message.notification.")
		if bad != "" {
			return unknownField("message.notification.", bad[len("message.notification."):])
		}
		for k, v := range nm {
			s, ok := v.(string)
			if !ok {
				return badRequest("message.notification."+k, fmt.Sprintf("Invalid value at 'message.notification.%s' (TYPE_STRING), %v", k, v))
			}
			size += len(s)
		}
		msg["notification"] = nm
	}
	for name, known := range configFields {
		v, ok := msg[name]
		if !ok {
			continue
		}
		cm, ok := v.(map[string]any)
		if !ok {
			return badRequest("message."+name, fmt.Sprintf("Invalid value at 'message.%s'", name))
		}
		cm, bad := normalize(cm, known, "message."+name+".")
		if bad != "" {
			return unknownField("message."+name+".", bad[len("message."+name+"."):])
		}
		if name == "android" {
			if ttl, ok := cm["ttl"]; ok {
				s, _ := ttl.(string)
				g := ttlPattern.FindStringSubmatch(s)
				if g == nil {
					return badRequest("message.android.ttl", fmt.Sprintf("Invalid value at 'message.android.ttl' (type.googleapis.com/google.protobuf.Duration), %q", s))
				}
				secs, err := strconv.ParseInt(g[1], 10, 64)
				if err != nil || secs > 2419200 || (secs == 2419200 && strings.Trim(g[2], ".0") != "") {
					return badRequest("message.android.ttl", "The maximum time to live of an Android message is 4 weeks (2419200s).")
				}
			}
		}
		msg[name] = cm
	}
	limit := 4096
	if target == "topic" || target == "condition" {
		limit = 2048
	}
	if size > limit {
		return badRequest("message", fmt.Sprintf("Message is too big: its notification and data payload is %d bytes; the limit is %d.", size, limit))
	}

	if target == "token" || target == "fid" {
		if status, code, message, once := f.tokenError(to); status != 0 {
			if once {
				f.data.Failed = append(f.data.Failed, to)
			}
			var details []any
			if code == "QUOTA_EXCEEDED" {
				details = append(details, map[string]any{"@type": "type.googleapis.com/google.rpc.QuotaFailure",
					"violations": []any{map[string]any{"subject": "device", "description": "Device message rate exceeded."}}})
			}
			fail := googleError(status, code, message, details...)
			if status == 503 {
				fail.header = http.Header{"Retry-After": {"0"}}
			}
			fail.request = recorded(msg, validateOnly)
			return fail
		}
	}

	name := fmt.Sprintf("projects/%s/messages/fake_message_id", project)
	if !validateOnly {
		f.data.Messages++
		name = fmt.Sprintf("projects/%s/messages/0:%d%%doppel%010d", project, f.clock().UnixMicro(), f.data.Messages)
	}
	ok200 := jsonReply(200, map[string]any{"name": name})
	ok200.request = recorded(msg, validateOnly)
	return ok200
}

func recorded(msg map[string]any, validateOnly bool) map[string]any {
	out := map[string]any{"message": msg}
	if validateOnly {
		out["validate_only"] = true
	}
	return out
}
