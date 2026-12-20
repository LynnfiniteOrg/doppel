package mailgun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const service = "mailgun"

const BodyLimit = 32 << 20

var (
	messagesPath = regexp.MustCompile(`^/v3/([^/]+)/messages$`)
	mimePath     = regexp.MustCompile(`^/v3/([^/]+)/messages\.mime$`)
	eventsPath   = regexp.MustCompile(`^/v3/([^/]+)/events(?:/([^/]+))?$`)
)

type Fake struct {
	mu    sync.Mutex
	file  string
	data  state
	clock func() time.Time
	rec   *record.Recorder
	act   *record.Activity
	self  string

	hooks       *webhook.Queue
	inboundPath string
	dir         string
	app         mailmsg.App
}

type state struct {
	Counter        int                                           `json:"counter"`
	EventCounter   int                                           `json:"event_counter"`
	Messages       map[string]*message                           `json:"messages"`
	Events         []*event                                      `json:"events"`
	Suppressions   map[string]map[string]map[string]*suppression `json:"suppressions,omitempty"`
	InboundCounter int                                           `json:"inbound_counter,omitempty"`
	Stored         map[string]*storedMessage                     `json:"stored,omitempty"`
}

type message struct {
	ID          string            `json:"id"`
	Domain      string            `json:"domain"`
	Emails      []map[string]any  `json:"emails"`
	SentHeaders map[string]string `json:"sent_headers,omitempty"`
}

type event struct {
	Domain string         `json:"domain"`
	Seq    int            `json:"seq"`
	Item   map[string]any `json:"item"`
}

func New(file string, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	f := &Fake{file: file, clock: clock, rec: rec, act: act, data: state{Messages: map[string]*message{}}}
	if b, err := os.ReadFile(file); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&f.data); err != nil {
			return nil, fmt.Errorf("mailgun fake state: %w", err)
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
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(f.data); err != nil {
		return err
	}
	return os.WriteFile(f.file, buf.Bytes(), 0o644)
}

type apiError struct {
	status int
	msg    string
}

func badRequest(msg string) *apiError { return &apiError{400, msg} }

func (f *Fake) url(r *http.Request) string {
	if f.self != "" {
		return f.self
	}
	return "http://" + r.Host
}

func writeJSON(w http.ResponseWriter, status int, v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	body := bytes.TrimSpace(buf.Bytes())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Doppel-Service", "fake mailgun")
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
	if user, key, ok := r.BasicAuth(); !ok || user != "api" || key == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Doppel-Service", "fake mailgun")
		w.WriteHeader(401)
		io.WriteString(w, "Forbidden")
		call.Status = 401
		call.Response = "Forbidden"
		f.rec.AddStray(call)
		return
	}
	if status, out, raw, ctype, ok := f.storedRoute(r); ok {
		call.Status = status
		if raw != nil {
			w.Header().Set("Content-Type", ctype)
			w.Header().Set("Doppel-Service", "fake mailgun")
			w.WriteHeader(status)
			w.Write(raw)
			call.Response = out
		} else {
			call.Response = record.Body("application/json", writeJSON(w, status, out))
		}
		f.rec.Add(call)
		return
	}
	status, out, request := f.route(r)
	body := writeJSON(w, status, out)
	call.Status = status
	call.Request = request
	call.Response = record.Body("application/json", body)
	f.rec.Add(call)
}

func (f *Fake) route(r *http.Request) (int, any, any) {
	var m []string
	switch {
	case r.Method == "POST" && messagesPath.MatchString(r.URL.Path):
		m = messagesPath.FindStringSubmatch(r.URL.Path)
		return f.send(r, m[1], false)
	case r.Method == "POST" && mimePath.MatchString(r.URL.Path):
		m = mimePath.FindStringSubmatch(r.URL.Path)
		return f.send(r, m[1], true)
	case suppressionPath.MatchString(r.URL.Path) || suppressionsPath.MatchString(r.URL.Path):
		return f.suppression(r)
	case r.Method == "GET" && eventsPath.MatchString(r.URL.Path):
		m = eventsPath.FindStringSubmatch(r.URL.Path)
		out, err := f.events(r, m[1], m[2])
		if err != nil {
			return err.status, map[string]any{"message": err.msg}, nil
		}
		return 200, out, nil
	}
	return 404, map[string]any{"message": fmt.Sprintf("doppel's fake Mailgun does not support %s %s", r.Method, r.URL.Path)}, nil
}

func readForm(r *http.Request, isMIME bool) (form map[string]any, sent map[string]string, e *apiError) {
	r.Body = http.MaxBytesReader(nil, r.Body, BodyLimit)
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var err error
	switch media {
	case "multipart/form-data":
		err = r.ParseMultipartForm(BodyLimit)
	case "application/x-www-form-urlencoded":
		err = r.ParseForm()
	default:
		return nil, nil, badRequest(fmt.Sprintf("doppel's fake Mailgun reads multipart/form-data or application/x-www-form-urlencoded, not %q", media))
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, nil, &apiError{413, fmt.Sprintf("Request is larger than doppel's fake Mailgun accepts (%d bytes)", BodyLimit)}
		}
		return nil, nil, badRequest("could not parse the form: " + err.Error())
	}
	form = map[string]any{}
	for k, vs := range r.PostForm {
		if len(vs) == 1 {
			form[k] = vs[0]
		} else {
			form[k] = mailmsg.Strs(vs)
		}
	}
	var raw []byte
	haveRaw := false
	if isMIME {
		if s, ok := form["message"].(string); ok {
			raw, haveRaw = []byte(s), true
		}
	}
	for _, k := range []string{"attachment", "inline"} {
		var atts []any
		for _, s := range values(form, k) {
			a := mailmsg.Attachment("", "", []byte(s))
			if k == "inline" {
				a["inline"] = true
			}
			atts = append(atts, a)
		}
		if len(atts) > 0 {
			form[k] = atts
		}
	}
	if r.MultipartForm != nil {
		for k, fhs := range r.MultipartForm.File {
			for _, fh := range fhs {
				file, err := fh.Open()
				if err != nil {
					return nil, nil, badRequest("could not read the file " + k)
				}
				content, err := io.ReadAll(file)
				file.Close()
				if err != nil {
					return nil, nil, badRequest("could not read the file " + k)
				}
				switch {
				case k == "attachment" || k == "inline":
					a := mailmsg.Attachment(fh.Filename, fh.Header.Get("Content-Type"), content)
					if k == "inline" {
						a["content_id"] = fh.Filename
						a["inline"] = true
					}
					list, _ := form[k].([]any)
					form[k] = append(list, a)
				case k == "message" && isMIME:
					raw, haveRaw = content, true
				default:
					return nil, nil, badRequest(fmt.Sprintf("doppel's fake Mailgun does not support the file parameter %q", k))
				}
			}
		}
	}
	if haveRaw {
		email, s := mailmsg.Parse(raw, bareAll(values(form, "to")))
		form["message"] = email
		sent = s
	}
	return form, sent, nil
}

func bareAll(list []string) []string {
	var out []string
	for _, v := range mailmsg.Addresses(list...) {
		if b := mailmsg.Bare(v.(string)); b != "" {
			out = append(out, b)
		}
	}
	return out
}

func (f *Fake) send(r *http.Request, domain string, isMIME bool) (int, any, any) {
	form, sent, e := readForm(r, isMIME)
	if e == nil {
		e = validate(form, isMIME)
	}
	if e != nil {
		return e.status, map[string]any{"message": e.msg}, form
	}
	var emails []map[string]any
	if isMIME {
		emails = MIMEEmails(form)
	} else {
		emails = Emails(form)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data.Counter++
	id := fmt.Sprintf("<%s.%06d@%s>", f.clock().UTC().Format("20060102150405"), f.data.Counter, domain)
	m := &message{ID: id, Domain: domain, Emails: emails}
	for k, v := range sentHeaders(form) {
		if sent == nil {
			sent = map[string]string{}
		}
		sent[k] = v
	}
	if len(sent) > 0 {
		m.SentHeaders = sent
	}
	f.data.Messages[id] = m
	testMode := false
	if v, ok := value(form, "o:testmode"); ok {
		testMode = strings.EqualFold(v, "yes") || strings.EqualFold(v, "true")
	}
	for _, email := range emails {
		f.addEvents(domain, id, email, testMode)
	}
	return 200, map[string]any{"id": id, "message": "Queued. Thank you."}, form
}
