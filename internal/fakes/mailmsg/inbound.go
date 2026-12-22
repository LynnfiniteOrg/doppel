package mailmsg

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	netmail "net/mail"
	"net/textproto"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

const InboundPath = fake.InboundPath

const SentPath = "/_doppel/sent"

const AttachmentLimit = 25 << 20

type Inbound struct {
	Path              string               `json:"path"`
	From              string               `json:"from"`
	To                List                 `json:"to"`
	Cc                List                 `json:"cc"`
	Recipient         string               `json:"recipient"`
	Sender            string               `json:"sender"`
	ReplyTo           List                 `json:"reply_to"`
	Subject           string               `json:"subject"`
	Text              string               `json:"text"`
	HTML              string               `json:"html"`
	StrippedText      *string              `json:"stripped_text"`
	StrippedSignature string               `json:"stripped_signature"`
	StrippedHTML      *string              `json:"stripped_html"`
	MessageID         string               `json:"message_id"`
	InReplyTo         string               `json:"in_reply_to"`
	References        List                 `json:"references"`
	Date              string               `json:"date"`
	Headers           map[string]List      `json:"headers"`
	Attachments       []*InboundAttachment `json:"attachments"`
	BadSignature      bool                 `json:"bad_signature"`

	Action     string `json:"action"`
	Tag        string `json:"tag"`
	SpamScore  string `json:"spam_score"`
	SpamReport string `json:"spam_report"`
}

type InboundAttachment struct {
	Filename      string  `json:"filename"`
	ContentType   string  `json:"content_type"`
	Content       *string `json:"content"`
	ContentBase64 *string `json:"content_base64"`
	File          string  `json:"file"`
	ContentID     string  `json:"content_id"`
	Inline        bool    `json:"inline"`

	Data []byte `json:"-"`
}

type List []string

func (l *List) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*l = List{s}
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return errors.New("must be a string or a list of strings")
	}
	*l = list
	return nil
}

var common = []string{"path", "from", "to", "cc", "recipient", "sender", "reply_to", "subject", "text", "html",
	"stripped_text", "stripped_signature", "stripped_html", "message_id", "in_reply_to", "references", "date",
	"headers", "attachments", "bad_signature"}

var ownFields = map[string]string{
	"From": "from", "To": "to", "Cc": "cc", "Reply-To": "reply_to", "Subject": "subject", "Date": "date",
	"Message-Id": "message_id", "In-Reply-To": "in_reply_to", "References": "references",
	"Mime-Version": "", "Content-Type": "", "Content-Transfer-Encoding": "", "Bcc": "",
}

func DecodeInbound(body []byte, provider, dir string, extra ...string) (*Inbound, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil || raw == nil {
		return nil, errors.New("the body must be a JSON object describing the email")
	}
	known := map[string]bool{}
	for _, k := range append(append([]string{}, common...), extra...) {
		known[k] = true
	}
	var unknown []string
	for k := range raw {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("doppel's fake %s does not take %q in an inbound email", provider, unknown[0])
	}
	in := &Inbound{}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(in); err != nil {
		return nil, fmt.Errorf("the inbound email is not valid: %v", err)
	}
	if err := in.check(dir); err != nil {
		return nil, err
	}
	return in, nil
}

func (in *Inbound) check(dir string) error {
	if !ValidAddresses(in.From) || len(addressesOf(in.From)) != 1 {
		return fmt.Errorf("from %q must be one address", in.From)
	}
	if len(in.To) == 0 {
		return errors.New("to is required")
	}
	for field, list := range map[string]List{"to": in.To, "cc": in.Cc, "reply_to": in.ReplyTo} {
		for _, v := range list {
			if !ValidAddresses(v) {
				return fmt.Errorf("%s %q is not a valid address", field, v)
			}
		}
	}
	for field, v := range map[string]string{"recipient": in.Recipient, "sender": in.Sender} {
		if v != "" {
			if a, err := netmail.ParseAddress(v); err != nil || a.Name != "" || a.Address != v {
				return fmt.Errorf("%s %q must be a bare address (user@host)", field, v)
			}
		}
	}
	for field, v := range map[string]string{"subject": in.Subject, "message_id": in.MessageID, "in_reply_to": in.InReplyTo, "date": in.Date} {
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("%s must be one line", field)
		}
	}
	for _, v := range in.References {
		if strings.ContainsAny(v, "\r\n") {
			return errors.New("references must be one line each")
		}
	}
	if in.Date != "" {
		if _, err := netmail.ParseDate(in.Date); err != nil {
			return fmt.Errorf("date %q is not an RFC 5322 date (Mon, 2 Jan 2006 15:04:05 -0700)", in.Date)
		}
	}
	for name, values := range in.Headers {
		if !validHeaderName(name) {
			return fmt.Errorf("headers: %q is not a header name", name)
		}
		if field, own := ownFields[textproto.CanonicalMIMEHeaderKey(name)]; own {
			if field == "" {
				return fmt.Errorf("headers: %s is written by the fake, from the message's structure", name)
			}
			return fmt.Errorf("headers: give %s as %q", name, field)
		}
		for _, v := range values {
			if strings.ContainsAny(v, "\r\n") {
				return fmt.Errorf("headers: %s must be one line", name)
			}
		}
	}
	for i, a := range in.Attachments {
		if a == nil {
			return fmt.Errorf("attachments[%d] must be an object", i)
		}
		if err := a.load(dir); err != nil {
			return fmt.Errorf("attachments[%d]: %v", i, err)
		}
	}
	return nil
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if c <= ' ' || c > '~' || c == ':' {
			return false
		}
	}
	return true
}

func (a *InboundAttachment) load(dir string) error {
	n := 0
	for _, set := range []bool{a.Content != nil, a.ContentBase64 != nil, a.File != ""} {
		if set {
			n++
		}
	}
	if n != 1 {
		return errors.New("give exactly one of content, content_base64 and file")
	}
	switch {
	case a.Content != nil:
		a.Data = []byte(*a.Content)
	case a.ContentBase64 != nil:
		b, err := base64.StdEncoding.DecodeString(*a.ContentBase64)
		if err != nil {
			return errors.New("content_base64 is not base64")
		}
		a.Data = b
	default:
		rel := filepath.FromSlash(a.File)
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("file %q must be a relative path inside the directory holding doppel.json", a.File)
		}
		if dir == "" {
			return fmt.Errorf("file %q: the fake doesn't know where doppel.json is", a.File)
		}
		f, err := os.Open(filepath.Join(dir, rel))
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("file %q: no such file", a.File)
			}
			return fmt.Errorf("file %q: %v", a.File, err)
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, AttachmentLimit+1))
		if err != nil {
			return fmt.Errorf("file %q: %v", a.File, err)
		}
		a.Data = b
		if a.Filename == "" {
			a.Filename = filepath.Base(rel)
		}
	}
	if len(a.Data) > AttachmentLimit {
		return fmt.Errorf("larger than %d MB", AttachmentLimit>>20)
	}
	if a.Filename == "" || strings.ContainsAny(a.Filename, "\r\n\"/\\") {
		return errors.New("filename is required, without quotes, slashes or line breaks")
	}
	if a.ContentType == "" {
		a.ContentType = "application/octet-stream"
	}
	if _, _, err := mime.ParseMediaType(a.ContentType); err != nil {
		return fmt.Errorf("content_type %q is not a media type", a.ContentType)
	}
	if strings.ContainsAny(a.ContentID, "\r\n<>") {
		return errors.New("content_id must be one line, without angle brackets")
	}
	if a.Inline && a.ContentID == "" {
		return errors.New("an inline attachment needs a content_id")
	}
	return nil
}

func (in *Inbound) EnvelopeRecipient() string {
	if in.Recipient != "" {
		return in.Recipient
	}
	return firstAddress(in.To[0])
}

func (in *Inbound) EnvelopeSender() string {
	if in.Sender != "" {
		return in.Sender
	}
	return firstAddress(in.From)
}

func (in *Inbound) Stripped() string {
	if in.StrippedText != nil {
		return *in.StrippedText
	}
	return in.Text
}

func (in *Inbound) StrippedHTMLOrFull() string {
	if in.StrippedHTML != nil {
		return *in.StrippedHTML
	}
	return in.HTML
}

func firstAddress(v string) string {
	if list := addressesOf(v); len(list) > 0 {
		return list[0]
	}
	return strings.TrimSpace(v)
}

type Parsed struct{ Name, Email string }

func ParseList(list []string) []Parsed {
	var out []Parsed
	for _, v := range list {
		as, err := addressParser.ParseList(v)
		if err != nil {
			continue
		}
		for _, a := range as {
			out = append(out, Parsed{a.Name, a.Address})
		}
	}
	return out
}

type Header struct{ Name, Value string }

type Built struct {
	Raw        []byte
	Headers    []Header
	MessageID  string
	Date       string
	References []string
}

func (b *Built) Header(name string) string {
	for _, h := range b.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

func (in *Inbound) Build(clock time.Time, defaultID string) *Built {
	b := &Built{MessageID: in.MessageID, Date: in.Date}
	if b.MessageID == "" {
		b.MessageID = defaultID
	}
	if !strings.HasPrefix(b.MessageID, "<") {
		b.MessageID = "<" + strings.Trim(b.MessageID, "<>") + ">"
	}
	if b.Date == "" {
		b.Date = clock.Format("Mon, 2 Jan 2006 15:04:05 -0700")
	}
	b.References = []string(in.References)
	if len(b.References) == 0 && in.InReplyTo != "" {
		b.References = []string{in.InReplyTo}
	}
	add := func(name, value string) { b.Headers = append(b.Headers, Header{name, value}) }
	add("From", encodeAddresses([]string{in.From}))
	add("To", encodeAddresses(in.To))
	if len(in.Cc) > 0 {
		add("Cc", encodeAddresses(in.Cc))
	}
	if len(in.ReplyTo) > 0 {
		add("Reply-To", encodeAddresses(in.ReplyTo))
	}
	add("Subject", encodeText(in.Subject))
	add("Date", b.Date)
	add("Message-ID", b.MessageID)
	if in.InReplyTo != "" {
		add("In-Reply-To", in.InReplyTo)
	}
	if len(b.References) > 0 {
		add("References", strings.Join(b.References, " "))
	}
	names := make([]string, 0, len(in.Headers))
	for name := range in.Headers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, v := range in.Headers[name] {
			add(name, encodeText(v))
		}
	}
	add("MIME-Version", "1.0")
	seed := sha256.Sum256([]byte(b.MessageID))
	boundary := func(kind string) string { return "=_doppel_" + kind + "_" + hex.EncodeToString(seed[:8]) }
	ctype, body := in.body(boundary)
	for _, h := range ctype {
		add(h.Name, h.Value)
	}
	var raw bytes.Buffer
	for _, h := range b.Headers {
		raw.WriteString(h.Name + ": " + h.Value + "\r\n")
	}
	raw.WriteString("\r\n")
	raw.Write(body)
	b.Raw = raw.Bytes()
	return b
}

func (in *Inbound) body(boundary func(string) string) ([]Header, []byte) {
	var parts []part
	if in.Text != "" || in.HTML == "" {
		parts = append(parts, textPart("text/plain", in.Text))
	}
	if in.HTML != "" {
		parts = append(parts, textPart("text/html", in.HTML))
	}
	content := parts[0]
	if len(parts) == 2 {
		content = multi("alternative", boundary("alt"), parts)
	}
	if len(in.Attachments) == 0 {
		return content.headers, content.body
	}
	all := []part{content}
	for _, a := range in.Attachments {
		all = append(all, attachmentPart(a))
	}
	mixed := multi("mixed", boundary("mixed"), all)
	return mixed.headers, mixed.body
}

type part struct {
	headers []Header
	body    []byte
}

func textPart(media, text string) part {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
	plain := true
	for _, line := range strings.Split(text, "\r\n") {
		if len(line) > 998 {
			plain = false
		}
	}
	for i := 0; i < len(text); i++ {
		if text[i] >= 0x80 || (text[i] < ' ' && text[i] != '\r' && text[i] != '\n' && text[i] != '\t') {
			plain = false
		}
	}
	h := []Header{{"Content-Type", media + "; charset=utf-8"}}
	if plain {
		return part{append(h, Header{"Content-Transfer-Encoding", "7bit"}), []byte(text)}
	}
	var buf bytes.Buffer
	w := quotedprintable.NewWriter(&buf)
	io.WriteString(w, text)
	w.Close()
	return part{append(h, Header{"Content-Transfer-Encoding", "quoted-printable"}), buf.Bytes()}
}

func attachmentPart(a *InboundAttachment) part {
	disposition := "attachment"
	if a.Inline {
		disposition = "inline"
	}
	h := []Header{
		{"Content-Type", mime.FormatMediaType(a.ContentType, map[string]string{"name": a.Filename})},
		{"Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": a.Filename})},
		{"Content-Transfer-Encoding", "base64"},
	}
	if a.ContentID != "" {
		h = append(h, Header{"Content-ID", "<" + a.ContentID + ">"})
	}
	enc := base64.StdEncoding.EncodeToString(a.Data)
	var buf bytes.Buffer
	for len(enc) > 76 {
		buf.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	buf.WriteString(enc)
	return part{h, buf.Bytes()}
}

func multi(kind, boundary string, parts []part) part {
	var buf bytes.Buffer
	for _, p := range parts {
		buf.WriteString("--" + boundary + "\r\n")
		for _, h := range p.headers {
			buf.WriteString(h.Name + ": " + h.Value + "\r\n")
		}
		buf.WriteString("\r\n")
		buf.Write(p.body)
		buf.WriteString("\r\n")
	}
	buf.WriteString("--" + boundary + "--\r\n")
	return part{[]Header{{"Content-Type", mime.FormatMediaType("multipart/"+kind, map[string]string{"boundary": boundary})}}, buf.Bytes()}
}

func encodeText(v string) string {
	if isASCII(v) {
		return v
	}
	return mime.QEncoding.Encode("utf-8", v)
}

func encodeAddresses(list []string) string {
	out := make([]string, 0, len(list))
	for _, v := range list {
		if isASCII(v) {
			out = append(out, strings.TrimSpace(v))
			continue
		}
		as, err := addressParser.ParseList(v)
		if err != nil {
			out = append(out, encodeText(v))
			continue
		}
		for _, a := range as {
			if a.Name == "" {
				out = append(out, a.Address)
			} else {
				out = append(out, mime.QEncoding.Encode("utf-8", a.Name)+" <"+a.Address+">")
			}
		}
	}
	return strings.Join(out, ", ")
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return utf8.ValidString(s)
}

func Domain(address string) string {
	if i := strings.LastIndexByte(address, '@'); i >= 0 {
		return strings.Trim(address[i+1:], "> ")
	}
	return ""
}

func (b *Built) HeaderBlock() string {
	var s strings.Builder
	for _, h := range b.Headers {
		s.WriteString(h.Name + ": " + h.Value + "\n")
	}
	return s.String()
}

func Form(seed string, fields [][2]string, files []FormFile) ([]byte, string) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	sum := sha256.Sum256([]byte(seed))
	w.SetBoundary("doppelform" + hex.EncodeToString(sum[:12]))
	for _, f := range fields {
		w.WriteField(f[0], f[1])
	}
	for _, f := range files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": f.Field, "filename": f.Filename}))
		h.Set("Content-Type", f.ContentType)
		p, _ := w.CreatePart(h)
		p.Write(f.Data)
	}
	w.Close()
	return buf.Bytes(), w.FormDataContentType()
}

type FormFile struct {
	Field, Filename, ContentType string
	Data                         []byte
}

func RecordForm(fields [][2]string, files []FormFile) map[string]any {
	out := map[string]any{}
	for _, f := range fields {
		switch prev := out[f[0]].(type) {
		case nil:
			out[f[0]] = f[1]
		case string:
			out[f[0]] = []any{prev, f[1]}
		case []any:
			out[f[0]] = append(prev, f[1])
		}
	}
	for _, f := range files {
		out[f.Field] = Attachment(f.Filename, f.ContentType, f.Data)
	}
	return out
}
