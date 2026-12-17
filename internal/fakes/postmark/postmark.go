package postmark

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	service       = "postmark"
	testToken     = "POSTMARK_API_TEST"
	testMessageID = "00000000-0000-0000-0000-000000000000"
	singleLimit   = 10 << 20
	batchLimit    = 50 << 20
	maxBatch      = 500
	maxRecipients = 50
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
	Counter        int                       `json:"counter"`
	Emails         map[string]map[string]any `json:"emails"`
	InboundCounter int                       `json:"inbound_counter,omitempty"`
}

func New(file string, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	f := &Fake{file: file, clock: clock, rec: rec, act: act, data: state{Emails: map[string]map[string]any{}}}
	if b, err := os.ReadFile(file); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&f.data); err != nil {
			return nil, fmt.Errorf("postmark fake state: %w", err)
		}
		if f.data.Emails == nil {
			f.data.Emails = map[string]map[string]any{}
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
	status int
	code   int
	msg    string
}

func (e *apiError) body() map[string]any {
	return map[string]any{"ErrorCode": e.code, "Message": e.msg}
}

func invalid(msg string) *apiError { return &apiError{422, 300, msg} }

func write(w http.ResponseWriter, status int, v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	body := bytes.TrimSpace(buf.Bytes())
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Doppel-Service", "fake postmark")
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
	token := r.Header.Get("X-Postmark-Server-Token")
	if token == "" {
		e := &apiError{401, 10, "Request does not contain a valid Server token."}
		w.Header().Set("X-PM-ApiErrorCode", "10")
		body := write(w, e.status, e.body())
		call.Status = e.status
		call.Response = record.Body("application/json", body)
		if r.Header.Get("X-Postmark-Account-Token") != "" {
			f.rec.Add(call)
		} else {
			f.rec.AddStray(call)
		}
		return
	}
	status, out, request := f.route(r, token == testToken)
	if e, ok := out.(*apiError); ok {
		w.Header().Set("X-PM-ApiErrorCode", strconv.Itoa(e.code))
		out = e.body()
	}
	body := write(w, status, out)
	call.Status = status
	call.Request = request
	call.Response = record.Body("application/json", body)
	f.rec.Add(call)
}

func (f *Fake) route(r *http.Request, test bool) (int, any, any) {
	if r.Method == "POST" {
		switch r.URL.Path {
		case "/email":
			return f.single(r, false, test)
		case "/email/withTemplate":
			return f.single(r, true, test)
		case "/email/batch":
			return f.batch(r, false, test)
		case "/email/batchWithTemplates":
			return f.batch(r, true, test)
		}
	}
	e := &apiError{404, 404, fmt.Sprintf("doppel's fake Postmark does not support %s %s", r.Method, r.URL.Path)}
	return e.status, e, nil
}

func readJSON(r *http.Request, limit int) (any, any, *apiError) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	if err != nil {
		return nil, nil, &apiError{422, 402, "Received invalid JSON input."}
	}
	if len(raw) > limit {
		return nil, nil, &apiError{413, 300, fmt.Sprintf("The request exceeded Postmark's size limit of %d MB.", limit>>20)}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.Decode(new(any)) != io.EOF {
		return nil, record.Body(r.Header.Get("Content-Type"), raw), &apiError{422, 402, "Received invalid JSON input."}
	}
	return v, nil, nil
}

func (f *Fake) single(r *http.Request, template, test bool) (int, any, any) {
	v, raw, e := readJSON(r, singleLimit)
	if e != nil {
		return e.status, e, raw
	}
	m, ok := v.(map[string]any)
	if !ok {
		e := &apiError{422, 402, "Received invalid JSON input."}
		return e.status, e, v
	}
	result, e := f.message(m, template, test)
	if e != nil {
		return e.status, e, m
	}
	return 200, result, m
}

func (f *Fake) batch(r *http.Request, template, test bool) (int, any, any) {
	v, raw, e := readJSON(r, batchLimit)
	if e != nil {
		return e.status, e, raw
	}
	var list []any
	if template {
		obj, ok := v.(map[string]any)
		if !ok {
			e := &apiError{422, 402, "Received invalid JSON input."}
			return e.status, e, v
		}
		if bad := unknown(obj, map[string]bool{"Messages": true}); bad != nil {
			return bad.status, bad, v
		}
		list, ok = obj["Messages"].([]any)
		if !ok {
			e := &apiError{422, 1109, "No template data received."}
			return e.status, e, v
		}
	} else {
		var ok bool
		if list, ok = v.([]any); !ok {
			e := &apiError{422, 402, "Received invalid JSON input."}
			return e.status, e, v
		}
	}
	if len(list) > maxBatch {
		e := &apiError{422, 410, "You may only send up to 500 messages in a single batched request."}
		return e.status, e, v
	}
	results := make([]any, len(list))
	for i, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			results[i] = (&apiError{422, 402, "Received invalid JSON input."}).body()
			continue
		}
		result, e := f.message(m, template, test)
		if e != nil {
			results[i] = e.body()
			continue
		}
		results[i] = result
	}
	return 200, results, v
}

var fields = map[string]bool{
	"From": true, "To": true, "Cc": true, "Bcc": true, "Subject": true, "Tag": true, "HtmlBody": true,
	"TextBody": true, "ReplyTo": true, "Headers": true, "TrackOpens": true, "TrackLinks": true,
	"Metadata": true, "Attachments": true, "MessageStream": true,
}

var templateFields = map[string]bool{
	"From": true, "To": true, "Cc": true, "Bcc": true, "Tag": true, "ReplyTo": true, "Headers": true,
	"TrackOpens": true, "TrackLinks": true, "Metadata": true, "Attachments": true, "MessageStream": true,
	"TemplateId": true, "TemplateAlias": true, "TemplateModel": true, "InlineCss": true,
}

func unknown(m map[string]any, known map[string]bool) *apiError {
	var bad []string
	for k := range m {
		if !known[k] {
			bad = append(bad, "'"+k+"'")
		}
	}
	if len(bad) == 0 {
		return nil
	}
	sort.Strings(bad)
	return &apiError{422, 403, "Invalid request field(s): " + strings.Join(bad, ", ") + "."}
}

func (f *Fake) message(m map[string]any, template, test bool) (map[string]any, *apiError) {
	if e := validateShapes(m); e != nil {
		return nil, e
	}
	known := fields
	if template {
		known = templateFields
	}
	if e := unknown(m, known); e != nil {
		return nil, e
	}
	from, _ := m["From"].(string)
	if !mailmsg.ValidAddresses(from) {
		return nil, invalid(fmt.Sprintf("Invalid 'From' address: '%s'.", from))
	}
	n := 0
	for _, field := range []string{"To", "Cc", "Bcc", "ReplyTo"} {
		v, present := m[field]
		s, isString := v.(string)
		if !present || (isString && strings.TrimSpace(s) == "") {
			continue
		}
		if !isString || !mailmsg.ValidAddresses(s) {
			return nil, invalid(fmt.Sprintf("Invalid '%s' address: '%v'.", field, v))
		}
		if field != "ReplyTo" {
			n += len(mailmsg.Addresses(s))
		}
	}
	if n == 0 {
		return nil, invalid("Zero recipients specified")
	}
	if n > maxRecipients {
		return nil, invalid(fmt.Sprintf("You may only send to up to %d recipients (To, Cc and Bcc combined) per message.", maxRecipients))
	}
	if template {
		id, hasID := m["TemplateId"]
		alias, _ := m["TemplateAlias"].(string)
		if (!hasID || id == nil) && alias == "" {
			return nil, &apiError{422, 1101, "The request specifies neither TemplateId nor TemplateAlias."}
		}
		if _, ok := m["TemplateModel"].(map[string]any); !ok {
			return nil, &apiError{422, 1120, "The 'TemplateModel' field is required."}
		}
	} else {
		text, _ := m["TextBody"].(string)
		html, _ := m["HtmlBody"].(string)
		if text == "" && html == "" {
			return nil, invalid("Provide either email TextBody or HtmlBody or both.")
		}
	}
	if v, ok := m["TrackLinks"]; ok {
		if s, _ := v.(string); s != "None" && s != "HtmlAndText" && s != "HtmlOnly" && s != "TextOnly" {
			return nil, invalid(fmt.Sprintf("Invalid 'TrackLinks' value: '%v'. Use None, HtmlAndText, HtmlOnly or TextOnly.", v))
		}
	}
	if v, ok := m["Headers"]; ok && v != nil {
		list, ok := v.([]any)
		if !ok {
			return nil, invalid("Headers must be a list of {Name, Value} objects.")
		}
		for _, h := range list {
			hm, _ := h.(map[string]any)
			if name, _ := hm["Name"].(string); name == "" {
				return nil, invalid("Each header must have a Name.")
			}
		}
	}
	if v, ok := m["Metadata"]; ok && v != nil {
		if _, ok := v.(map[string]any); !ok {
			return nil, invalid("Metadata must be an object of string values.")
		}
	}
	if v, ok := m["Attachments"]; ok && v != nil {
		list, ok := v.([]any)
		if !ok {
			return nil, invalid("Attachments must be a list.")
		}
		for _, a := range list {
			am, _ := a.(map[string]any)
			name, _ := am["Name"].(string)
			content, _ := am["Content"].(string)
			if name == "" || content == "" {
				return nil, invalid("Attachments must have a Name and Content.")
			}
			b, err := base64.StdEncoding.DecodeString(content)
			if err != nil {
				return nil, invalid(fmt.Sprintf("Attachment '%s' content must be base64 encoded.", name))
			}
			delete(am, "Content")
			am["Size"] = len(b)
			am["Sha256"] = mailmsg.Digest(b)
		}
	}
	to, _ := m["To"].(string)
	submitted := f.clock().UTC().Format("2006-01-02T15:04:05.0000000Z07:00")
	if test {
		return map[string]any{"To": to, "SubmittedAt": submitted, "MessageID": testMessageID, "ErrorCode": 0, "Message": "Test job accepted"}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data.Counter++
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", f.data.Counter)
	stored := email(m)
	stored["MessageID"] = id
	stored["SubmittedAt"] = submitted
	if v := sentMessageID(m); v != "" {
		stored["SentMessageID"] = v
	}
	f.data.Emails[id] = stored
	return map[string]any{"To": to, "SubmittedAt": submitted, "MessageID": id, "ErrorCode": 0, "Message": "OK"}, nil
}
