package ses

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/awsauth"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	service       = "ses"
	v2Path        = "/v2/email/outbound-emails"
	BodyLimit     = 56 << 20
	maxRecipients = 50
	xmlns         = "http://ses.amazonaws.com/doc/2010-12-01/"
)

type Fake struct {
	mu    sync.Mutex
	file  string
	data  state
	clock func() time.Time
	rec   *record.Recorder
	act   *record.Activity
}

type state struct {
	Counter  int                       `json:"counter"`
	Requests int                       `json:"requests"`
	Emails   map[string]map[string]any `json:"emails"`
}

func New(file string, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	f := &Fake{file: file, clock: clock, rec: rec, act: act, data: state{Emails: map[string]map[string]any{}}}
	if b, err := os.ReadFile(file); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&f.data); err != nil {
			return nil, fmt.Errorf("ses fake state: %w", err)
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
	code   string
	msg    string
}

func badRequest(msg string) *apiError { return &apiError{400, "BadRequestException", msg} }
func invalidParam(msg string) *apiError {
	return &apiError{400, "InvalidParameterValue", msg}
}

func (f *Fake) requestID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data.Requests++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", f.data.Requests)
}

func (f *Fake) keep(email map[string]any, sent any) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data.Counter++
	id := fmt.Sprintf("0100%012x-00000000-0000-4000-8000-%012d-000000", f.clock().UnixMilli(), f.data.Counter)
	stored := map[string]any{"message_id": id, "created_at": f.clock().UTC().Format(time.RFC3339)}
	for k, v := range email {
		stored[k] = v
	}
	if sent != nil {
		stored["sent_headers"] = sent
	}
	f.data.Emails[id] = stored
	return id
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Date", f.clock().UTC().Format(http.TimeFormat))
	f.act.Begin()
	defer f.act.End()
	query := r.URL.Query()
	call := record.Call{Service: service, Kind: record.Request, Method: r.Method, Path: r.URL.Path}
	if q := recordedQuery(query); len(q) > 0 {
		call.Query = record.Form(q)
	}
	v2 := strings.HasPrefix(r.URL.Path, "/v2/")
	if !awsauth.Signed(r, query) {
		e := &apiError{403, "MissingAuthenticationTokenException", "Missing Authentication Token"}
		if !v2 {
			e.code = "MissingAuthenticationToken"
		}
		call.Status = e.status
		call.Response = map[string]any{"Code": e.code, "Message": e.msg}
		f.writeError(w, e, v2, "")
		f.rec.AddStray(call)
		return
	}
	rid := f.requestID()
	var request any
	var id string
	var e *apiError
	switch {
	case v2 && r.Method == "POST" && r.URL.Path == v2Path:
		request, id, e = f.sendV2(r)
	case v2:
		e = &apiError{404, "NotFoundException", fmt.Sprintf("doppel's fake SES does not support %s %s", r.Method, r.URL.Path)}
	case r.Method == "POST" && r.URL.Path == "/":
		var action string
		request, action, id, e = f.sendV1(r)
		if e == nil {
			w.Header().Set("Content-Type", "text/xml")
			w.Header().Set("Doppel-Service", "fake ses")
			w.Header().Set("X-Amzn-Requestid", rid)
			w.WriteHeader(200)
			fmt.Fprintf(w, `<%sResponse xmlns="%s"><%sResult><MessageId>%s</MessageId></%sResult><ResponseMetadata><RequestId>%s</RequestId></ResponseMetadata></%sResponse>`,
				action, xmlns, action, id, action, rid, action)
			call.Status, call.Request, call.Response = 200, request, map[string]any{"MessageId": id}
			f.rec.Add(call)
			return
		}
	default:
		e = &apiError{400, "InvalidAction", fmt.Sprintf("doppel's fake SES does not support %s %s", r.Method, r.URL.Path)}
	}
	call.Request = request
	if e != nil {
		call.Status = e.status
		call.Response = map[string]any{"Code": e.code, "Message": e.msg}
		f.writeError(w, e, v2, rid)
		f.rec.Add(call)
		return
	}
	body, _ := json.Marshal(map[string]any{"MessageId": id})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Doppel-Service", "fake ses")
	w.Header().Set("X-Amzn-Requestid", rid)
	w.WriteHeader(200)
	w.Write(body)
	call.Status = 200
	call.Response = map[string]any{"MessageId": id}
	f.rec.Add(call)
}

func (f *Fake) writeError(w http.ResponseWriter, e *apiError, v2 bool, rid string) {
	w.Header().Set("Doppel-Service", "fake ses")
	if rid != "" {
		w.Header().Set("X-Amzn-Requestid", rid)
	}
	if v2 {
		body, _ := json.Marshal(map[string]any{"message": e.msg})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Amzn-ErrorType", e.code)
		w.WriteHeader(e.status)
		w.Write(body)
		return
	}
	var msg bytes.Buffer
	xml.EscapeText(&msg, []byte(e.msg))
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(e.status)
	fmt.Fprintf(w, `<ErrorResponse xmlns="%s"><Error><Type>Sender</Type><Code>%s</Code><Message>%s</Message></Error><RequestId>%s</RequestId></ErrorResponse>`,
		xmlns, e.code, msg.String(), rid)
}

func recordedQuery(q url.Values) url.Values {
	out := url.Values{}
	for k, v := range q {
		if strings.HasPrefix(strings.ToLower(k), "x-amz-") {
			continue
		}
		out[k] = v
	}
	return out
}

func readBody(r *http.Request) ([]byte, *apiError) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, BodyLimit+1))
	if err != nil {
		return nil, badRequest("could not read the request")
	}
	if len(raw) > BodyLimit {
		return nil, &apiError{400, "MessageRejected", "Message length is more than 40 MB."}
	}
	return raw, nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func checkAddresses(list []string, n *int) *apiError {
	for _, a := range list {
		if !mailmsg.ValidAddresses(a) {
			return &apiError{400, "", "Illegal address"}
		}
		*n += len(mailmsg.Addresses(a))
	}
	return nil
}

func decodeData(s string) ([]byte, bool) {
	b, err := base64.StdEncoding.DecodeString(s)
	return b, err == nil
}

func validJSON(s string) bool {
	var v any
	return json.Unmarshal([]byte(s), &v) == nil
}

var v2Fields = map[string]bool{
	"FromEmailAddress": true, "FromEmailAddressIdentityArn": true, "Destination": true, "ReplyToAddresses": true,
	"FeedbackForwardingEmailAddress": true, "FeedbackForwardingEmailAddressIdentityArn": true, "Content": true,
	"EmailTags": true, "ConfigurationSetName": true, "ListManagementOptions": true,
}

func strList(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (f *Fake) sendV2(r *http.Request) (any, string, *apiError) {
	raw, e := readBody(r)
	if e != nil {
		return nil, "", e
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil || body == nil || dec.Decode(new(any)) != io.EOF {
		return record.Body(r.Header.Get("Content-Type"), raw), "", &apiError{400, "SerializationException", "Could not parse the request body as JSON."}
	}
	if e := f.validateV2(body); e != nil {
		return body, "", e
	}
	var sent any
	if content, ok := body["Content"].(map[string]any); ok {
		if rawContent, ok := content["Raw"].(map[string]any); ok {
			sent = rawContent["SentHeaders"]
			delete(rawContent, "SentHeaders")
		}
	}
	return body, f.keep(EmailV2(body), sent), nil
}

func (f *Fake) validateV2(body map[string]any) *apiError {
	if e := validateShapes(body); e != nil {
		return e
	}
	for _, k := range sortedKeys(body) {
		if !v2Fields[k] {
			return badRequest(fmt.Sprintf("doppel's fake SES does not support the field %q", k))
		}
	}
	content, _ := body["Content"].(map[string]any)
	kinds := 0
	for _, k := range sortedKeys(content) {
		if k != "Simple" && k != "Raw" && k != "Template" {
			return badRequest(fmt.Sprintf("doppel's fake SES does not support the content %q", k))
		}
		kinds++
	}
	if kinds != 1 {
		return badRequest("Content must contain exactly one of Simple, Raw or Template.")
	}
	from, hasFrom := body["FromEmailAddress"].(string)
	if hasFrom && !mailmsg.ValidAddresses(from) {
		return badRequest("Illegal address")
	}
	dest, _ := body["Destination"].(map[string]any)
	for _, k := range sortedKeys(dest) {
		if k != "ToAddresses" && k != "CcAddresses" && k != "BccAddresses" {
			return badRequest(fmt.Sprintf("doppel's fake SES does not support the field %q", "Destination."+k))
		}
	}
	n := 0
	for _, k := range []string{"ToAddresses", "CcAddresses", "BccAddresses"} {
		if e := checkAddresses(strList(dest[k]), &n); e != nil {
			return badRequest(e.msg)
		}
	}
	if e := checkAddresses(strList(body["ReplyToAddresses"]), new(int)); e != nil {
		return badRequest(e.msg)
	}
	if n > maxRecipients {
		return &apiError{400, "MessageRejected", fmt.Sprintf("Recipient count exceeds %d.", maxRecipients)}
	}
	if tags, ok := body["EmailTags"].([]any); ok {
		for _, t := range tags {
			tm, _ := t.(map[string]any)
			if name, _ := tm["Name"].(string); name == "" {
				return badRequest("1 validation error detected: Value null at 'emailTags.member.name' failed to satisfy constraint: Member must not be null")
			}
		}
	}
	if rawContent, ok := content["Raw"].(map[string]any); ok {
		data, _ := rawContent["Data"].(string)
		b, ok := decodeData(data)
		if data == "" || !ok {
			return badRequest("Content.Raw.Data must be a base64-encoded MIME message.")
		}
		msg, sent := mailmsg.Parse(b, nil)
		if e := checkRaw(msg, n); e != nil {
			return e
		}
		delete(rawContent, "Data")
		rawContent["Message"] = msg
		if !hasFrom {
			if _, ok := msg["from"]; !ok {
				return &apiError{400, "MessageRejected", "Missing required header 'From'."}
			}
		}
		if n == 0 && msg["to"] == nil && msg["cc"] == nil && msg["bcc"] == nil {
			return &apiError{400, "MessageRejected", "Missing final '@domain'"}
		}
		if len(sent) > 0 {
			rawContent["SentHeaders"] = sent
		}
		return nil
	}
	if !hasFrom {
		return badRequest("1 validation error detected: Value null at 'fromEmailAddress' failed to satisfy constraint: Member must not be null")
	}
	if n == 0 {
		return badRequest("Missing destination: at least one of ToAddresses, CcAddresses or BccAddresses is required.")
	}
	if simple, ok := content["Simple"].(map[string]any); ok {
		for _, k := range sortedKeys(simple) {
			if k != "Subject" && k != "Body" && k != "Headers" && k != "Attachments" {
				return badRequest(fmt.Sprintf("doppel's fake SES does not support the field %q", "Content.Simple."+k))
			}
		}
		subject, _ := simple["Subject"].(map[string]any)
		if _, ok := subject["Data"].(string); !ok {
			return badRequest("1 validation error detected: Value null at 'content.simple.subject' failed to satisfy constraint: Member must not be null")
		}
		b, _ := simple["Body"].(map[string]any)
		text, _ := b["Text"].(map[string]any)
		html, _ := b["Html"].(map[string]any)
		if text["Data"] == nil && html["Data"] == nil {
			return badRequest("1 validation error detected: Value null at 'content.simple.body' failed to satisfy constraint: Member must contain Text or Html")
		}
		return checkParts(simple)
	}
	template, _ := content["Template"].(map[string]any)
	for _, k := range sortedKeys(template) {
		switch k {
		case "TemplateName", "TemplateArn", "TemplateData", "TemplateContent", "Headers", "Attachments":
		default:
			return badRequest(fmt.Sprintf("doppel's fake SES does not support the field %q", "Content.Template."+k))
		}
	}
	if template["TemplateName"] == nil && template["TemplateArn"] == nil && template["TemplateContent"] == nil {
		return badRequest("Template must have a TemplateName, TemplateArn or TemplateContent.")
	}
	data, ok := template["TemplateData"].(string)
	if !ok {
		return badRequest("1 validation error detected: Value null at 'content.template.templateData' failed to satisfy constraint: Member must not be null")
	}
	if !validJSON(data) {
		return badRequest("TemplateData is not valid JSON.")
	}
	return checkParts(template)
}

func checkParts(c map[string]any) *apiError {
	if v, ok := c["Headers"]; ok {
		list, _ := v.([]any)
		for _, h := range list {
			hm, _ := h.(map[string]any)
			if name, _ := hm["Name"].(string); name == "" {
				return badRequest("Each header must have a Name.")
			}
		}
	}
	if v, ok := c["Attachments"]; ok {
		list, _ := v.([]any)
		for _, a := range list {
			am, _ := a.(map[string]any)
			name, _ := am["FileName"].(string)
			if name == "" {
				return badRequest("1 validation error detected: Value null at 'attachments.member.fileName' failed to satisfy constraint: Member must not be null")
			}
			content, _ := am["RawContent"].(string)
			b, ok := decodeData(content)
			if !ok {
				return badRequest(fmt.Sprintf("Attachment %s RawContent must be base64 encoded.", name))
			}
			delete(am, "RawContent")
			am["Size"] = len(b)
			am["Sha256"] = mailmsg.Digest(b)
		}
	}
	return nil
}

func destinations(dest map[string]any) []string {
	var out []string
	for _, k := range []string{"ToAddresses", "CcAddresses", "BccAddresses"} {
		out = append(out, bare(strList(dest[k]))...)
	}
	return out
}

func bare(list []string) []string {
	var out []string
	for _, a := range mailmsg.Addresses(list...) {
		if b := mailmsg.Bare(a.(string)); b != "" {
			out = append(out, b)
		}
	}
	return out
}

var v1Actions = map[string]map[string]bool{
	"SendEmail": {
		"Source": true, "SourceArn": true, "ReturnPath": true, "ReturnPathArn": true, "ConfigurationSetName": true,
		"Message.Subject.Data": true, "Message.Subject.Charset": true, "Message.Body.Text.Data": true,
		"Message.Body.Text.Charset": true, "Message.Body.Html.Data": true, "Message.Body.Html.Charset": true,
	},
	"SendRawEmail": {
		"Source": true, "SourceArn": true, "FromArn": true, "ReturnPathArn": true, "ConfigurationSetName": true,
		"RawMessage.Data": true,
	},
	"SendTemplatedEmail": {
		"Source": true, "SourceArn": true, "ReturnPath": true, "ReturnPathArn": true, "ConfigurationSetName": true,
		"Template": true, "TemplateArn": true, "TemplateData": true,
	},
}

var v1Lists = map[string][]string{
	"SendEmail":          {"Destination.ToAddresses", "Destination.CcAddresses", "Destination.BccAddresses", "ReplyToAddresses", "Tags"},
	"SendRawEmail":       {"Destinations", "Tags"},
	"SendTemplatedEmail": {"Destination.ToAddresses", "Destination.CcAddresses", "Destination.BccAddresses", "ReplyToAddresses", "Tags"},
}

func knownV1(action, key string, value any) bool {
	if key == "Action" || key == "Version" || v1Actions[action][key] {
		return true
	}
	for _, l := range v1Lists[action] {
		if key == l {
			return value == ""
		}
		rest, ok := strings.CutPrefix(key, l+".member.")
		if !ok {
			continue
		}
		n, field, _ := strings.Cut(rest, ".")
		if i, err := strconv.Atoi(n); err != nil || i < 1 {
			return false
		}
		return (l == "Tags" && (field == "Name" || field == "Value")) || (l != "Tags" && field == "")
	}
	return false
}

func (f *Fake) sendV1(r *http.Request) (any, string, string, *apiError) {
	raw, e := readBody(r)
	if e != nil {
		return nil, "", "", e
	}
	values, err := url.ParseQuery(string(raw))
	if err != nil {
		return string(raw), "", "", invalidParam("could not parse the form")
	}
	form := map[string]any{}
	for k, vs := range values {
		form[k] = vs[len(vs)-1]
	}
	action, _ := form["Action"].(string)
	if _, ok := v1Actions[action]; !ok {
		return form, action, "", &apiError{400, "InvalidAction", fmt.Sprintf("The action %s is not valid for this web service (doppel's fake SES implements SendEmail, SendRawEmail and SendTemplatedEmail).", action)}
	}
	if v, _ := form["Version"].(string); v != "2010-12-01" {
		return form, action, "", invalidParam(fmt.Sprintf("doppel's fake SES speaks Version 2010-12-01, not %q", v))
	}
	for _, k := range sortedKeys(form) {
		if !knownV1(action, k, form[k]) {
			return form, action, "", invalidParam(fmt.Sprintf("doppel's fake SES does not support the parameter %q for %s", k, action))
		}
	}
	for _, l := range v1Lists[action] {
		_, empty := form[l]
		for _, k := range sortedKeys(form) {
			if rest, ok := strings.CutPrefix(k, l+".member."); ok {
				if empty {
					return form, action, "", invalidParam(l + " is sent both empty and with members")
				}
				index, _, _ := strings.Cut(rest, ".")
				i, _ := strconv.Atoi(index)
				if i > 1 {
					previous := fmt.Sprintf("%s.member.%d", l, i-1)
					if l == "Tags" {
						previous += ".Name"
					}
					if _, ok := form[previous]; !ok {
						return form, action, "", invalidParam("List indices must be contiguous starting at 1: " + l)
					}
				}
			}
		}
	}
	if e := validateV1(action, form); e != nil {
		return form, action, "", e
	}
	sent := form["RawMessage.SentHeaders"]
	delete(form, "RawMessage.SentHeaders")
	return form, action, f.keep(EmailV1(form), sent), nil
}

func missing(name string) *apiError {
	return &apiError{400, "ValidationError", fmt.Sprintf("1 validation error detected: Value null at '%s' failed to satisfy constraint: Member must not be null", name)}
}

func validateV1(action string, form map[string]any) *apiError {
	str := func(k string) string { s, _ := form[k].(string); return s }
	if s := str("Source"); s != "" && !mailmsg.ValidAddresses(s) {
		return invalidParam("Illegal address")
	}
	n := 0
	for _, l := range []string{"Destination.ToAddresses", "Destination.CcAddresses", "Destination.BccAddresses", "Destinations"} {
		if e := checkAddresses(members(form, l), &n); e != nil {
			return invalidParam(e.msg)
		}
	}
	if e := checkAddresses(members(form, "ReplyToAddresses"), new(int)); e != nil {
		return invalidParam(e.msg)
	}
	if n > maxRecipients {
		return &apiError{400, "MessageRejected", fmt.Sprintf("Recipient count exceeds %d.", maxRecipients)}
	}
	for i := 1; ; i++ {
		_, hasName := form[fmt.Sprintf("Tags.member.%d.Name", i)]
		_, hasValue := form[fmt.Sprintf("Tags.member.%d.Value", i)]
		if !hasName && !hasValue {
			break
		}
		if !hasName || !hasValue {
			return missing(fmt.Sprintf("tags.%d.member.name", i))
		}
	}
	switch action {
	case "SendEmail", "SendTemplatedEmail":
		if str("Source") == "" {
			return missing("source")
		}
		if n == 0 {
			return invalidParam("Missing destination: at least one of ToAddresses, CcAddresses or BccAddresses is required.")
		}
		if action == "SendEmail" {
			if _, ok := form["Message.Subject.Data"]; !ok {
				return missing("message.subject")
			}
			if form["Message.Body.Text.Data"] == nil && form["Message.Body.Html.Data"] == nil {
				return missing("message.body")
			}
			return nil
		}
		if str("Template") == "" && str("TemplateArn") == "" {
			return missing("template")
		}
		if _, ok := form["TemplateData"]; !ok {
			return missing("templateData")
		}
		if !validJSON(str("TemplateData")) {
			return &apiError{400, "InvalidTemplateData", "TemplateData is not valid JSON."}
		}
	case "SendRawEmail":
		data, ok := form["RawMessage.Data"].(string)
		if !ok {
			return missing("rawMessage")
		}
		b, ok := decodeData(data)
		if !ok {
			return invalidParam("RawMessage.Data must be base64-encoded.")
		}
		msg, sent := mailmsg.Parse(b, nil)
		if e := checkRaw(msg, n); e != nil {
			return e
		}
		delete(form, "RawMessage.Data")
		form["RawMessage.Message"] = msg
		if str("Source") == "" {
			if _, ok := msg["from"]; !ok {
				return &apiError{400, "MessageRejected", "Missing required header 'From'."}
			}
		}
		if len(sent) > 0 {
			sh := map[string]any{}
			for k, v := range sent {
				sh[k] = v
			}
			form["RawMessage.SentHeaders"] = sh
		}
	}
	return nil
}

func checkRaw(msg map[string]any, envelopeRecipients int) *apiError {
	if _, malformed := msg["malformed"]; malformed {
		return &apiError{400, "MessageRejected", "RawMessage must be a valid MIME message."}
	}
	if envelopeRecipients > 0 {
		return nil
	}
	n := 0
	for _, k := range []string{"to", "cc", "bcc"} {
		xs, _ := msg[k].([]any)
		n += len(xs)
	}
	if n == 0 {
		return &apiError{400, "MessageRejected", "Missing destination: raw message has no recipients."}
	}
	if n > maxRecipients {
		return &apiError{400, "MessageRejected", fmt.Sprintf("Recipient count exceeds %d.", maxRecipients)}
	}
	return nil
}

func members(form map[string]any, name string) []string {
	var out []string
	for i := 1; ; i++ {
		v, ok := form[fmt.Sprintf("%s.member.%d", name, i)].(string)
		if !ok {
			return out
		}
		out = append(out, v)
	}
}
