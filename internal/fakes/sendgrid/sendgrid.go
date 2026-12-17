package sendgrid

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	service   = "sendgrid"
	sendPath  = "/v3/mail/send"
	BodyLimit = 30 << 20
	help      = "http://sendgrid.com/docs/API_Reference/Web_API_v3/Mail/errors.html"
)

type Fake struct {
	mu    sync.Mutex
	file  string
	data  state
	clock func() time.Time
	rec   *record.Recorder
	act   *record.Activity

	hooks   *webhook.Queue
	inbound Config
	dir     string
	app     mailmsg.App
}

type state struct {
	Counter        int                 `json:"counter"`
	Messages       map[string]*message `json:"messages"`
	InboundCounter int                 `json:"inbound_counter,omitempty"`
}

type message struct {
	ID         string           `json:"id"`
	CreatedAt  string           `json:"created_at"`
	Emails     []map[string]any `json:"emails"`
	MessageIDs []string         `json:"message_ids,omitempty"`
}

func New(file string, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	f := &Fake{file: file, clock: clock, rec: rec, act: act, data: state{Messages: map[string]*message{}}}
	if b, err := os.ReadFile(file); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&f.data); err != nil {
			return nil, fmt.Errorf("sendgrid fake state: %w", err)
		}
		if f.data.Messages == nil {
			f.data.Messages = map[string]*message{}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return f, nil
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

type apiError struct {
	Message string `json:"message"`
	Field   any    `json:"field"`
	Help    any    `json:"help"`
}

func fieldError(field, msg string) apiError { return apiError{Message: msg, Field: field, Help: help} }

func errorsBody(errs ...apiError) map[string]any {
	list := make([]any, len(errs))
	for i, e := range errs {
		list[i] = map[string]any{"message": e.Message, "field": e.Field, "help": e.Help}
	}
	return map[string]any{"errors": list}
}

func write(w http.ResponseWriter, status int, v any) []byte {
	w.Header().Set("Doppel-Service", "fake sendgrid")
	if v == nil {
		w.WriteHeader(status)
		return nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	body := bytes.TrimSpace(buf.Bytes())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(body)
	return body
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Date", f.clock().UTC().Format(http.TimeFormat))
	if strings.HasPrefix(r.URL.Path, "/_doppel/") {
		defer fake.Direct(f.act, nil)()
	}
	f.act.Begin()
	defer f.act.End()
	if strings.HasPrefix(r.URL.Path, "/_doppel/") {
		f.control(w, r)
		return
	}
	call := record.Call{Service: service, Kind: record.Request, Method: r.Method, Path: r.URL.Path}
	if q := r.URL.Query(); len(q) > 0 {
		call.Query = record.Form(q)
	}
	if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "Bearer ") || strings.TrimSpace(strings.TrimPrefix(auth, "Bearer ")) == "" {
		body := write(w, 401, errorsBody(apiError{Message: "authorization required"}))
		call.Status = 401
		call.Response = record.Body("application/json", body)
		f.rec.AddStray(call)
		return
	}
	if r.Method != "POST" || r.URL.Path != sendPath {
		body := write(w, 404, errorsBody(apiError{Message: fmt.Sprintf("doppel's fake SendGrid does not support %s %s", r.Method, r.URL.Path)}))
		call.Status = 404
		call.Response = record.Body("application/json", body)
		f.rec.Add(call)
		return
	}
	status, resp, request, id := f.send(r)
	if id != "" {
		w.Header().Set("X-Message-Id", id)
		call.Headers = map[string]any{"X-Message-Id": id}
	}
	body := write(w, status, resp)
	call.Status = status
	call.Request = request
	if body != nil {
		call.Response = record.Body("application/json", body)
	}
	f.rec.Add(call)
}

func (f *Fake) send(r *http.Request) (status int, resp any, request any, id string) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, BodyLimit+1))
	if err != nil {
		return 400, errorsBody(apiError{Message: "Bad Request"}), nil, ""
	}
	if len(raw) > BodyLimit {
		return 413, errorsBody(apiError{Message: "The JSON payload you have included in your request is too large. Please limit your payload to 30MB."}), nil, ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil || body == nil || dec.Decode(new(any)) != io.EOF {
		return 400, errorsBody(apiError{Message: "Bad Request"}), record.Body(r.Header.Get("Content-Type"), raw), ""
	}
	errs := sanitize(body)
	errs = append(errs, validate(body)...)
	if len(errs) > 0 {
		return 400, errorsBody(errs...), body, ""
	}
	if sandbox(body) {
		return 200, nil, body, ""
	}
	emails := Emails(body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data.Counter++
	id = fmt.Sprintf("doppelmsg%013d", f.data.Counter)
	f.data.Messages[id] = &message{ID: id, CreatedAt: f.clock().UTC().Format(time.RFC3339), Emails: emails, MessageIDs: messageIDs(body)}
	return 202, nil, body, id
}

func sandbox(body map[string]any) bool {
	settings, _ := body["mail_settings"].(map[string]any)
	sb, _ := settings["sandbox_mode"].(map[string]any)
	return sb["enable"] == true
}

func sanitize(body map[string]any) []apiError {
	list, ok := body["attachments"].([]any)
	if !ok {
		return nil
	}
	var errs []apiError
	for i, a := range list {
		m, ok := a.(map[string]any)
		if !ok {
			errs = append(errs, fieldError(fmt.Sprintf("attachments.%d", i), "The attachment must be an object."))
			continue
		}
		content, _ := m["content"].(string)
		if content == "" {
			errs = append(errs, fieldError(fmt.Sprintf("attachments.%d.content", i), "The attachment content is required."))
			continue
		}
		b, err := base64.StdEncoding.DecodeString(content)
		if err != nil {
			errs = append(errs, fieldError(fmt.Sprintf("attachments.%d.content", i), "The attachment content must be base64 encoded."))
			continue
		}
		delete(m, "content")
		m["size"] = len(b)
		m["sha256"] = mailmsg.Digest(b)
	}
	return errs
}

var fields = map[string]bool{
	"personalizations": true, "from": true, "reply_to": true, "reply_to_list": true, "subject": true,
	"content": true, "attachments": true, "template_id": true, "headers": true, "categories": true,
	"custom_args": true, "send_at": true, "batch_id": true, "asm": true, "ip_pool_name": true,
	"mail_settings": true, "tracking_settings": true,
}

var personalizationFields = map[string]bool{
	"to": true, "cc": true, "bcc": true, "from": true, "subject": true, "headers": true,
	"substitutions": true, "dynamic_template_data": true, "custom_args": true, "send_at": true,
}

var mailSettings = map[string]bool{
	"bypass_list_management": true, "bypass_spam_management": true, "bypass_bounce_management": true,
	"bypass_unsubscribe_management": true, "footer": true, "sandbox_mode": true,
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func address(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	email, _ := m["email"].(string)
	name, _ := m["name"].(string)
	if !mailmsg.ValidAddresses(email) || mailmsg.Bare(email) == "" || mailmsg.Bare(email) != strings.ToLower(strings.TrimSpace(email)) {
		return "", false
	}
	return mailmsg.Address(name, strings.TrimSpace(email)), true
}

const maxRecipients = 1000

func validate(body map[string]any) []apiError {
	errs := validateShapes(body)
	for _, k := range sortedKeys(body) {
		if !fields[k] {
			errs = append(errs, fieldError(k, fmt.Sprintf("doppel's fake SendGrid does not support the field %q", k)))
		}
	}
	if settings, ok := body["mail_settings"].(map[string]any); ok {
		for _, k := range sortedKeys(settings) {
			if !mailSettings[k] {
				errs = append(errs, fieldError("mail_settings."+k, fmt.Sprintf("doppel's fake SendGrid does not support the mail setting %q", k)))
			}
		}
	}
	_, hasTemplate := body["template_id"].(string)
	if _, ok := address(body["from"]); !ok {
		errs = append(errs, fieldError("from.email", `The from object must be provided for every email send. It is an object that requires the email parameter, but may also contain a name parameter.  e.g. {"email" : "example@example.com"}  or {"email" : "example@example.com", "name" : "Example Recipient"}.`))
	}
	if v, ok := body["reply_to"]; ok {
		if _, ok := address(v); !ok {
			errs = append(errs, fieldError("reply_to.email", "The reply_to email does not contain a valid address."))
		}
	}
	if list, ok := body["reply_to_list"].([]any); ok {
		if _, both := body["reply_to"]; both {
			errs = append(errs, fieldError("reply_to_list", "The reply_to and reply_to_list fields cannot both be set."))
		}
		for i, v := range list {
			if _, ok := address(v); !ok {
				errs = append(errs, fieldError(fmt.Sprintf("reply_to_list.%d.email", i), "Does not contain a valid address."))
			}
		}
	}
	ps, _ := body["personalizations"].([]any)
	if len(ps) == 0 {
		errs = append(errs, fieldError("personalizations", "The personalizations field is required and must have at least one personalization."))
	}
	if len(ps) > 1000 {
		errs = append(errs, fieldError("personalizations", "The personalizations field is limited to 1000 objects per request."))
	}
	everySubject := len(ps) > 0
	recipients := 0
	for i, p := range ps {
		pm, ok := p.(map[string]any)
		if !ok {
			errs = append(errs, fieldError(fmt.Sprintf("personalizations.%d", i), "The personalization must be an object."))
			continue
		}
		for _, k := range sortedKeys(pm) {
			if !personalizationFields[k] {
				errs = append(errs, fieldError(fmt.Sprintf("personalizations.%d.%s", i, k), fmt.Sprintf("doppel's fake SendGrid does not support the personalization field %q", k)))
			}
		}
		if s, _ := pm["subject"].(string); s == "" {
			everySubject = false
		}
		if v, ok := pm["from"]; ok {
			if _, ok := address(v); !ok {
				errs = append(errs, fieldError(fmt.Sprintf("personalizations.%d.from.email", i), "The from email does not contain a valid address."))
			}
		}
		seen := map[string]string{}
		for _, field := range []string{"to", "cc", "bcc"} {
			list, isList := pm[field].([]any)
			if field == "to" && len(list) == 0 {
				errs = append(errs, fieldError(fmt.Sprintf("personalizations.%d.to", i), "The to array is required for all personalization objects, and must have at least one email object with a valid email address."))
				continue
			}
			if _, present := pm[field]; present && !isList {
				errs = append(errs, fieldError(fmt.Sprintf("personalizations.%d.%s", i, field), fmt.Sprintf("The %s field must be an array.", field)))
				continue
			}
			for j, v := range list {
				a, ok := address(v)
				if !ok {
					errs = append(errs, fieldError(fmt.Sprintf("personalizations.%d.%s.%d.email", i, field, j), "Does not contain a valid address."))
					continue
				}
				recipients++
				bare := mailmsg.Bare(a)
				if _, dup := seen[bare]; dup {
					errs = append(errs, fieldError(fmt.Sprintf("personalizations.%d.%s", i, field), fmt.Sprintf("Each email address in the personalization block should be unique between to, cc, and bcc. We found the first duplicate instance of [%s] in the personalizations.%d.%s field.", bare, i, field)))
				}
				seen[bare] = field
			}
		}
		if subs, ok := pm["substitutions"].(map[string]any); ok {
			for _, k := range sortedKeys(subs) {
				if _, isString := subs[k].(string); !isString {
					errs = append(errs, fieldError(fmt.Sprintf("personalizations.%d.substitutions", i), "Substitutions must be key/value pairs of strings."))
					break
				}
			}
		}
		if _, ok := pm["dynamic_template_data"]; ok && !hasTemplate {
			errs = append(errs, fieldError(fmt.Sprintf("personalizations.%d.dynamic_template_data", i), "dynamic_template_data can only be used with a template_id."))
		}
		if v, ok := pm["send_at"]; ok {
			if _, ok := unix(v); !ok {
				errs = append(errs, fieldError(fmt.Sprintf("personalizations.%d.send_at", i), "The send_at parameter must be a Unix timestamp."))
			}
		}
	}
	if recipients > maxRecipients {
		errs = append(errs, fieldError("personalizations", "The total number of recipients must be no more than 1000."))
	}
	if s, _ := body["subject"].(string); s == "" && !everySubject && !hasTemplate {
		errs = append(errs, fieldError("subject", "The subject is required. You can get around this requirement if you use a template with a subject defined or if every personalization has a subject defined."))
	}
	content, _ := body["content"].([]any)
	if len(content) == 0 && !hasTemplate {
		errs = append(errs, fieldError("content", "Unless a valid template_id is provided, the content parameter is required. There must be at least one defined content block. We typically suggest both text/plain and text/html blocks are included, but only one block is required."))
	}
	rank := -1
	for i, c := range content {
		cm, _ := c.(map[string]any)
		t, _ := cm["type"].(string)
		v, _ := cm["value"].(string)
		if v == "" {
			errs = append(errs, fieldError(fmt.Sprintf("content.%d.value", i), "The content value must be a string at least one character in length."))
		}
		r, ok := map[string]int{"text/plain": 0, "text/html": 1, "text/x-amp-html": 2}[strings.ToLower(t)]
		if !ok {
			errs = append(errs, fieldError(fmt.Sprintf("content.%d.type", i), fmt.Sprintf("doppel's fake SendGrid does not support the content type %q (text/plain, text/html, text/x-amp-html)", t)))
			continue
		}
		if r < rank {
			errs = append(errs, fieldError("content", "If present, text/plain must be first, followed by text/html, followed by any other content."))
		}
		if r == rank {
			errs = append(errs, fieldError(fmt.Sprintf("content.%d.type", i), "If present, text/plain and text/html may only be provided once."))
		}
		rank = r
	}
	if list, ok := body["attachments"].([]any); ok {
		for i, a := range list {
			m, _ := a.(map[string]any)
			if s, _ := m["filename"].(string); s == "" {
				errs = append(errs, fieldError(fmt.Sprintf("attachments.%d.filename", i), "The attachment filename parameter is required."))
			}
			if d, ok := m["disposition"].(string); ok && d != "inline" && d != "attachment" {
				errs = append(errs, fieldError(fmt.Sprintf("attachments.%d.disposition", i), "If provided, the disposition of the attachment must be either \"inline\" or \"attachment\"."))
			}
			if m["disposition"] == "inline" {
				if s, _ := m["content_id"].(string); s == "" {
					errs = append(errs, fieldError(fmt.Sprintf("attachments.%d.content_id", i), "The content_id parameter is required if the disposition is set to \"inline\"."))
				}
			}
		}
	}
	if v, ok := body["send_at"]; ok {
		if _, ok := unix(v); !ok {
			errs = append(errs, fieldError("send_at", "The send_at parameter must be a Unix timestamp."))
		}
	}
	if cats, ok := body["categories"].([]any); ok && len(cats) > 10 {
		errs = append(errs, fieldError("categories", "Too many categories. You may only include up to 10 categories per request."))
	}
	return errs
}

func unix(v any) (time.Time, bool) {
	n, ok := v.(json.Number)
	if !ok {
		if f, isFloat := v.(float64); isFloat {
			return time.Unix(int64(f), 0), true
		}
		return time.Time{}, false
	}
	i, err := n.Int64()
	if err != nil || i < 0 {
		return time.Time{}, false
	}
	return time.Unix(i, 0), true
}
