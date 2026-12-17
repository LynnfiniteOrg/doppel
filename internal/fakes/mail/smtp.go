package mail

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/mailmsg"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	MaxMessage     = 32 << 20
	maxRecipients  = 1000
	maxLine        = 4096
	helloTimeout   = 10 * time.Second
	commandTimeout = 5 * time.Minute
)

const SMTPName = "doppel-fake-smtp"

type SMTP struct {
	*store
	rec *record.Recorder
	act *record.Activity
	l   net.Listener
	ids map[string]string

	cmu    sync.Mutex
	conns  map[net.Conn]bool
	closed bool
	wg     sync.WaitGroup
}

func NewSMTP(file string, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*SMTP, error) {
	st, err := loadStore(file, clock)
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &SMTP{store: st, rec: rec, act: act, l: l, conns: map[net.Conn]bool{}, ids: map[string]string{}}
	for _, e := range st.data.Emails {
		if sent, ok := e["sent_headers"].(map[string]any); ok {
			if orig, ok := sent["Message-Id"].(string); ok {
				if id, ok := e["message_id"].(string); ok {
					s.ids[orig] = id
				}
			}
		}
	}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

func (s *SMTP) Addr() (host, port string) {
	host, port, _ = net.SplitHostPort(s.l.Addr().String())
	return host, port
}

func (s *SMTP) Close() error {
	s.cmu.Lock()
	s.closed = true
	for c := range s.conns {
		c.Close()
	}
	s.cmu.Unlock()
	s.l.Close()
	s.wg.Wait()
	return s.save()
}

func (s *SMTP) accept() {
	defer s.wg.Done()
	for {
		c, err := s.l.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return
		}
		s.cmu.Lock()
		if s.closed {
			s.cmu.Unlock()
			c.Close()
			return
		}
		s.conns[c] = true
		s.wg.Add(1)
		s.cmu.Unlock()
		s.act.Begin()
		go func() {
			defer s.wg.Done()
			sess := &session{s: s, c: c, br: bufio.NewReaderSize(c, maxLine), w: bufio.NewWriter(c), busy: true}
			sess.serve()
			sess.setBusy(false)
			c.Close()
			s.cmu.Lock()
			delete(s.conns, c)
			s.cmu.Unlock()
		}()
	}
}

type session struct {
	s     *SMTP
	c     net.Conn
	br    *bufio.Reader
	w     *bufio.Writer
	hello bool
	busy  bool
	from  *string
	rcpts []string
}

func (ss *session) setBusy(busy bool) {
	if busy == ss.busy {
		return
	}
	ss.busy = busy
	if busy {
		ss.s.act.Begin()
	} else {
		ss.s.act.End()
	}
}

func (ss *session) reply(code int, lines ...string) {
	for i, l := range lines {
		sep := " "
		if i < len(lines)-1 {
			sep = "-"
		}
		fmt.Fprintf(ss.w, "%d%s%s\r\n", code, sep, l)
	}
	ss.w.Flush()
}

func (ss *session) reset() {
	ss.from, ss.rcpts = nil, nil
}

var errLineTooLong = errors.New("line too long")

func (ss *session) readLine() (string, error) {
	timeout := commandTimeout
	if !ss.hello {
		timeout = helloTimeout
	}
	ss.c.SetReadDeadline(time.Now().Add(timeout))
	line, err := ss.br.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = ss.br.ReadSlice('\n')
		}
		if err == nil {
			err = errLineTooLong
		}
		return "", err
	}
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(line), "\r\n"), nil
}

func (ss *session) serve() {
	ss.reply(220, SMTPName+" ESMTP doppel's fake mail server")
	for {
		line, err := ss.readLine()
		if errors.Is(err, errLineTooLong) && ss.hello {
			ss.fail("", "", 500, "5.5.2 Line too long")
			continue
		}
		if errors.Is(err, errLineTooLong) {
			ss.stray("")
			return
		}
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		verb = strings.ToUpper(verb)
		arg = strings.TrimSpace(arg)
		if !ss.hello && verb != "EHLO" && verb != "HELO" && verb != "NOOP" && verb != "RSET" && verb != "QUIT" {
			ss.stray(line)
			return
		}
		if !ss.command(verb, arg) {
			return
		}
	}
}

func (ss *session) stray(line string) {
	ss.s.rec.AddStray(record.Call{Service: "mail", Kind: record.Request, Method: "SMTP", Path: firstWord(line), Status: 500})
	ss.reply(500, "5.5.1 Not an SMTP command; say EHLO first")
}

func firstWord(line string) string {
	w, _, _ := strings.Cut(line, " ")
	if len(w) > 64 {
		w = w[:64]
	}
	return w
}

func (ss *session) fail(verb, arg string, code int, text string) {
	ss.reply(code, text)
	call := record.Call{Service: "mail", Kind: record.Request, Method: "SMTP", Path: verb, Status: code, Response: strconv.Itoa(code) + " " + text}
	if arg != "" {
		call.Request = arg
	}
	ss.s.rec.Add(call)
}

func (ss *session) command(verb, arg string) bool {
	switch verb {
	case "EHLO":
		ss.reset()
		ss.hello = true
		ss.reply(250, SMTPName+" greets "+orUnknown(arg), "PIPELINING", "8BITMIME", "SMTPUTF8",
			"SIZE "+strconv.Itoa(MaxMessage), "AUTH PLAIN LOGIN")
	case "HELO":
		ss.reset()
		ss.hello = true
		ss.reply(250, SMTPName+" greets "+orUnknown(arg))
	case "NOOP":
		ss.reply(250, "2.0.0 OK")
	case "RSET":
		ss.reset()
		if ss.hello {
			ss.setBusy(false)
		}
		ss.reply(250, "2.0.0 OK")
	case "QUIT":
		ss.reply(221, "2.0.0 Bye")
		return false
	case "AUTH":
		return ss.auth(arg)
	case "MAIL":
		addr, params, ok := path(arg, "FROM:")
		switch {
		case ss.from != nil:
			ss.fail(verb, arg, 503, "5.5.1 Nested MAIL command")
		case !ok:
			ss.fail(verb, arg, 501, "5.5.4 Syntax: MAIL FROM:<address>")
		case tooBig(params):
			ss.fail(verb, arg, 552, "5.3.4 Message size exceeds fixed limit")
		default:
			ss.setBusy(true)
			ss.from = &addr
			ss.reply(250, "2.1.0 OK")
		}
	case "RCPT":
		addr, _, ok := path(arg, "TO:")
		switch {
		case ss.from == nil:
			ss.fail(verb, arg, 503, "5.5.1 Need MAIL before RCPT")
		case !ok || addr == "":
			ss.fail(verb, arg, 501, "5.5.4 Syntax: RCPT TO:<address>")
		case len(ss.rcpts) >= maxRecipients:
			ss.fail(verb, arg, 452, "4.5.3 Too many recipients")
		default:
			ss.rcpts = append(ss.rcpts, addr)
			ss.reply(250, "2.1.5 OK")
		}
	case "DATA":
		switch {
		case ss.from == nil:
			ss.fail(verb, "", 503, "5.5.1 Need MAIL before DATA")
		case len(ss.rcpts) == 0:
			ss.fail(verb, "", 554, "5.5.1 No valid recipients")
		default:
			return ss.data()
		}
	case "STARTTLS":
		ss.fail(verb, "", 502, "5.5.1 TLS is not offered: turn TLS off in the app's SMTP settings")
	case "VRFY":
		ss.reply(252, "2.5.0 Cannot verify the user, but will accept the message")
	case "HELP":
		ss.reply(214, "2.0.0 doppel's fake SMTP server: EHLO HELO AUTH MAIL RCPT DATA RSET NOOP QUIT")
	default:
		ss.fail(verb, "", 500, "5.5.2 Command not recognized")
	}
	return true
}

func orUnknown(s string) string {
	if s == "" {
		return "client"
	}
	return s
}

func path(arg, prefix string) (addr string, params []string, ok bool) {
	if len(arg) < len(prefix) || !strings.EqualFold(arg[:len(prefix)], prefix) {
		return "", nil, false
	}
	rest := strings.TrimSpace(arg[len(prefix):])
	if !strings.HasPrefix(rest, "<") {
		f := strings.Fields(rest)
		if len(f) == 0 {
			return "", nil, false
		}
		return f[0], f[1:], true
	}
	end := strings.IndexByte(rest, '>')
	if end < 0 {
		return "", nil, false
	}
	addr = rest[1:end]
	if strings.HasPrefix(addr, "@") {
		if _, after, found := strings.Cut(addr, ":"); found {
			addr = after
		}
	}
	return addr, strings.Fields(rest[end+1:]), true
}

func tooBig(params []string) bool {
	for _, p := range params {
		if k, v, ok := strings.Cut(p, "="); ok && strings.EqualFold(k, "SIZE") {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > MaxMessage {
				return true
			}
		}
	}
	return false
}

func (ss *session) auth(arg string) bool {
	mech, initial, _ := strings.Cut(arg, " ")
	mech = strings.ToUpper(mech)
	if ss.from != nil {
		ss.fail("AUTH", mech, 503, "5.5.1 AUTH not allowed during a mail transaction")
		return true
	}
	var prompts []string
	switch mech {
	case "PLAIN":
		if initial == "" {
			prompts = []string{""}
		}
	case "LOGIN":
		prompts = []string{"VXNlcm5hbWU6", "UGFzc3dvcmQ6"}
		if initial != "" {
			prompts = prompts[1:]
		}
	default:
		ss.fail("AUTH", mech, 504, "5.5.4 Unrecognized authentication type (PLAIN and LOGIN are offered)")
		return true
	}
	for _, p := range prompts {
		ss.reply(334, p)
		line, err := ss.readLine()
		if err != nil && !errors.Is(err, errLineTooLong) {
			return false
		}
		if line == "*" {
			ss.fail("AUTH", mech, 501, "5.0.0 Authentication cancelled")
			return true
		}
		if _, err := base64.StdEncoding.DecodeString(line); err != nil {
			ss.fail("AUTH", mech, 501, "5.5.2 Cannot decode the response")
			return true
		}
	}
	ss.reply(235, "2.7.0 Authentication successful")
	return true
}

func (ss *session) data() bool {
	ss.reply(354, "End data with <CR><LF>.<CR><LF>")
	ss.c.SetReadDeadline(time.Now().Add(commandTimeout))
	dot := textproto.NewReader(ss.br).DotReader()
	raw, err := io.ReadAll(io.LimitReader(dot, MaxMessage+1))
	if err == nil && len(raw) > MaxMessage {
		_, err = io.Copy(io.Discard, dot)
		if err == nil {
			ss.fail("DATA", "", 552, "5.3.4 Message size exceeds fixed limit")
			ss.reset()
			ss.setBusy(false)
			return true
		}
	}
	if err != nil {
		ss.s.rec.Add(record.Call{Service: "mail", Kind: record.Request, Method: "SMTP", Path: "DATA", Status: 0, Response: "connection closed before the message was complete"})
		return false
	}
	email, sent := mailmsg.Parse(raw, ss.rcpts)
	id := ss.s.keep(email, sent)
	ss.s.rec.Add(record.Call{Service: "mail", Kind: record.Request, Method: "SMTP", Path: "DATA", Request: email, Status: 250, Response: map[string]any{"id": id}})
	ss.reply(250, "2.0.0 OK: queued as "+id)
	ss.reset()
	ss.setBusy(false)
	return true
}

var messageIDs = regexp.MustCompile(`<[^<>\s]*>`)

func (s *SMTP) keep(email map[string]any, sent map[string]string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if headers, ok := email["headers"].(map[string]any); ok {
		for _, k := range []string{"In-Reply-To", "References"} {
			switch v := headers[k].(type) {
			case string:
				headers[k] = s.knownIDs(v)
			case []any:
				for i, x := range v {
					if str, ok := x.(string); ok {
						v[i] = s.knownIDs(str)
					}
				}
			}
		}
	}
	extra := map[string]any{}
	if len(sent) > 0 {
		m := map[string]any{}
		for k, v := range sent {
			m[k] = v
		}
		extra["sent_headers"] = m
	}
	id, n := s.add(email, extra)
	messageID := fmt.Sprintf("<%d@%s>", n, SMTPName)
	s.data.Emails[id]["message_id"] = messageID
	if orig := strings.TrimSpace(sent["Message-Id"]); orig != "" {
		s.ids[orig] = messageID
		s.rec.Normalize(orig, messageID)
		if bare := strings.Trim(orig, "<>"); bare != "" && bare != orig {
			s.rec.Normalize(bare, strings.Trim(messageID, "<>"))
		}
	}
	return id
}

func (s *SMTP) knownIDs(v string) string {
	return messageIDs.ReplaceAllStringFunc(v, func(id string) string {
		if mapped, ok := s.ids[id]; ok {
			return mapped
		}
		return id
	})
}
