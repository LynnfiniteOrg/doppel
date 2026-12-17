package mailmsg

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	netmail "net/mail"
	"net/textproto"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxDepth = 16

var mappedHeaders = map[string]bool{
	"From": true, "To": true, "Cc": true, "Bcc": true, "Subject": true, "Reply-To": true,
	"Mime-Version": true, "Content-Type": true, "Content-Transfer-Encoding": true,
}

var providerHeaders = map[string]bool{"Message-Id": true, "Date": true}

var words = &mime.WordDecoder{CharsetReader: charsetReader}

func Parse(raw []byte, rcpts []string) (email map[string]any, sent map[string]string) {
	email, sent = map[string]any{}, map[string]string{}
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		email["bcc"] = Strs(rcpts)
		email["subject"] = nil
		email["malformed"] = err.Error()
		email["size"] = len(raw)
		email["sha256"] = Digest(raw)
		return email, sent
	}
	h := msg.Header
	if v := h.Get("From"); v != "" {
		email["from"] = strings.Join(FormatAddresses(v), ", ")
	}
	named := map[string]bool{}
	for _, field := range []string{"To", "Cc", "Reply-To", "Bcc"} {
		values := h[field]
		if len(values) == 0 {
			continue
		}
		var list []string
		for _, v := range values {
			list = append(list, FormatAddresses(v)...)
		}
		email[strings.ToLower(strings.ReplaceAll(field, "-", "_"))] = Strs(list)
		if field == "To" || field == "Cc" {
			for _, v := range values {
				for _, a := range addressesOf(v) {
					named[strings.ToLower(a)] = true
				}
			}
		}
	}
	var bcc []string
	for _, r := range rcpts {
		if !named[strings.ToLower(r)] {
			bcc = append(bcc, r)
		}
	}
	if len(bcc) > 0 {
		if _, ok := email["bcc"]; !ok {
			email["bcc"] = Strs(bcc)
		}
	}
	if subject, ok := h["Subject"]; ok {
		email["subject"] = decodeHeader(subject[0])
	} else {
		email["subject"] = nil
	}
	headers := map[string]any{}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if mappedHeaders[k] {
			continue
		}
		if providerHeaders[k] {
			sent[k] = h.Get(k)
			continue
		}
		if vs := h[k]; len(vs) == 1 {
			headers[k] = decodeHeader(vs[0])
		} else {
			list := make([]any, len(vs))
			for i, v := range vs {
				list[i] = decodeHeader(v)
			}
			headers[k] = list
		}
	}
	if len(headers) > 0 {
		email["headers"] = headers
	}
	body, _ := io.ReadAll(msg.Body)
	body = trimFinalBreak(body)
	p := &parts{email: email}
	p.walk(textproto.MIMEHeader(h), body, 0)
	if len(p.attachments) > 0 {
		email["attachments"] = p.attachments
	}
	return email, sent
}

type parts struct {
	email       map[string]any
	attachments []any
}

func (p *parts) walk(h textproto.MIMEHeader, body []byte, depth int) {
	ct := h.Get("Content-Type")
	if ct == "" {
		ct = "text/plain"
	}
	media, params, err := mime.ParseMediaType(ct)
	if err != nil {
		media, params = "application/octet-stream", map[string]string{}
	}
	if strings.HasPrefix(media, "multipart/") && params["boundary"] != "" && depth < maxDepth {
		r := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := r.NextRawPart()
			if err != nil {
				return
			}
			b, _ := io.ReadAll(part)
			p.walk(part.Header, b, depth+1)
		}
	}
	content := decodeTransfer(h.Get("Content-Transfer-Encoding"), body)
	disposition, dparams, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	filename := dparams["filename"]
	if filename == "" {
		filename = params["name"]
	}
	filename = decodeHeader(filename)
	if disposition != "attachment" && filename == "" {
		field := map[string]string{"text/plain": "text", "text/html": "html"}[media]
		if _, taken := p.email[field]; field != "" && !taken {
			p.email[field] = text(params["charset"], content)
			return
		}
	}
	a := map[string]any{"content_type": media, "size": len(content), "sha256": Digest(content)}
	if filename != "" {
		a["filename"] = filename
	}
	if id := h.Get("Content-Id"); id != "" {
		a["content_id"] = strings.Trim(id, "<> ")
	}
	if disposition == "inline" {
		a["inline"] = true
	}
	p.attachments = append(p.attachments, a)
}

func decodeTransfer(encoding string, body []byte) []byte {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "quoted-printable":
		if b, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(body))); err == nil {
			return b
		}
	case "base64":
		clean := bytes.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, body)
		if b, err := base64.StdEncoding.DecodeString(string(clean)); err == nil {
			return b
		}
		if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(string(clean), "=")); err == nil {
			return b
		}
	}
	return body
}

func text(charset string, b []byte) string {
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	if r, err := charsetReader(charset, bytes.NewReader(b)); err == nil {
		if decoded, err := io.ReadAll(r); err == nil {
			b = decoded
		}
	}
	if utf8.Valid(b) {
		return string(b)
	}
	return "base64:" + base64.StdEncoding.EncodeToString(b)
}

func charsetReader(charset string, r io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.Trim(charset, `" `)) {
	case "", "utf-8", "utf8", "us-ascii", "ascii":
		return r, nil
	case "iso-8859-1", "latin1", "latin-1":
		b, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		runes := make([]rune, len(b))
		for i, c := range b {
			runes[i] = rune(c)
		}
		return strings.NewReader(string(runes)), nil
	}
	return nil, fmt.Errorf("unsupported charset %q", charset)
}

func decodeHeader(v string) string {
	if d, err := words.DecodeHeader(v); err == nil {
		return d
	}
	return v
}

var addressParser = &netmail.AddressParser{WordDecoder: words}

func FormatAddresses(v string) []string {
	list, err := addressParser.ParseList(v)
	if err != nil || len(list) == 0 {
		return []string{decodeHeader(strings.TrimSpace(v))}
	}
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = Address(a.Name, a.Address)
	}
	return out
}

func Address(name, address string) string {
	switch {
	case name == "":
		return address
	case strings.ContainsAny(name, `()<>[]:;@\,."`):
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name) + `" <` + address + ">"
	default:
		return name + " <" + address + ">"
	}
}

func addressesOf(v string) []string {
	list, err := addressParser.ParseList(v)
	if err != nil {
		return nil
	}
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.Address
	}
	return out
}

func trimFinalBreak(b []byte) []byte {
	if bytes.HasSuffix(b, []byte("\r\n")) {
		return b[:len(b)-2]
	}
	return bytes.TrimSuffix(b, []byte("\n"))
}

func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func Strs(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}
