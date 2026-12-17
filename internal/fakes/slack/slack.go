package slack

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Fake struct {
	mu    sync.Mutex
	file  string
	cfg   *Config
	st    *state
	clock func() time.Time
	rec   *record.Recorder
	act   *record.Activity
	base  string
}

type state struct {
	Team     Team                `json:"team"`
	Bot      botUser             `json:"bot"`
	Users    []*user             `json:"users"`
	Channels []*channel          `json:"channels"`
	Messages map[string]*message `json:"messages"`
	Files    map[string]*file    `json:"files"`
	Codes    map[string]*code    `json:"codes"`
	Tokens   map[string]*token   `json:"tokens"`
	Webhooks map[string]*hook    `json:"webhooks"`
	Counters map[string]int      `json:"counters"`
}

type botUser struct {
	Name   string `json:"name"`
	UserID string `json:"user_id"`
	BotID  string `json:"bot_id"`
	AppID  string `json:"app_id"`
}

type user struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RealName string `json:"real_name"`
	Email    string `json:"email,omitempty"`
	Admin    bool   `json:"admin,omitempty"`
	Deleted  bool   `json:"deleted,omitempty"`
	Bot      bool   `json:"bot,omitempty"`
}

type channel struct {
	ID        string   `json:"id"`
	Name      string   `json:"name,omitempty"`
	Type      string   `json:"type"`
	Archived  bool     `json:"archived,omitempty"`
	General   bool     `json:"general,omitempty"`
	Topic     string   `json:"topic,omitempty"`
	Purpose   string   `json:"purpose,omitempty"`
	Members   []string `json:"members"`
	BotMember bool     `json:"bot_member"`
	User      string   `json:"user,omitempty"`
	Created   int64    `json:"created"`
}

type message struct {
	Channel     string `json:"channel"`
	TS          string `json:"ts"`
	Text        string `json:"text"`
	Blocks      any    `json:"blocks,omitempty"`
	Attachments any    `json:"attachments,omitempty"`
	ThreadTS    string `json:"thread_ts,omitempty"`
	User        string `json:"user"`
	BotID       string `json:"bot_id,omitempty"`
	Username    string `json:"username,omitempty"`
	Edited      string `json:"edited,omitempty"`
}

type file struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Title    string `json:"title,omitempty"`
	Length   int    `json:"length"`
	Size     int    `json:"size"`
	SHA256   string `json:"sha256,omitempty"`
	Mimetype string `json:"mimetype,omitempty"`
	Uploaded bool   `json:"uploaded"`
	Done     bool   `json:"done"`
	Created  int64  `json:"created"`
}

type code struct {
	ClientID    string `json:"client_id"`
	Scope       string `json:"scope"`
	UserScope   string `json:"user_scope,omitempty"`
	RedirectURI string `json:"redirect_uri,omitempty"`
	Used        bool   `json:"used,omitempty"`
}

type token struct {
	Type  string `json:"type"`
	User  string `json:"user"`
	Scope string `json:"scope"`
}

type hook struct {
	Channel string `json:"channel"`
	Config  string `json:"configuration"`
}

type object = map[string]any

func New(file string, cfg *Config, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	if cfg == nil {
		cfg = &Config{}
		if err := cfg.Check(nil); err != nil {
			return nil, err
		}
	}
	f := &Fake{file: file, cfg: cfg, clock: clock, rec: rec, act: act, base: "http://doppel-fake-slack"}
	if b, err := os.ReadFile(file); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		f.st = &state{}
		if err := dec.Decode(f.st); err != nil {
			return nil, fmt.Errorf("slack fake state: %w", err)
		}
	} else if os.IsNotExist(err) {
		f.st = newState(cfg, clock())
	} else {
		return nil, err
	}
	return f, nil
}

func newState(cfg *Config, clock time.Time) *state {
	st := &state{
		Team: cfg.Team, Messages: map[string]*message{}, Files: map[string]*file{}, Codes: map[string]*code{},
		Tokens: map[string]*token{}, Webhooks: map[string]*hook{}, Counters: map[string]int{},
	}
	for _, u := range cfg.Users {
		st.Users = append(st.Users, &user{ID: u.ID, Name: u.Name, RealName: u.RealName, Email: u.Email, Admin: u.Admin, Deleted: u.Deleted})
	}
	st.Bot = botUser{Name: cfg.Bot.Name, UserID: st.newID("U", "UB"), BotID: st.newID("B", "B"), AppID: st.newID("A", "A")}
	st.Users = append(st.Users, &user{ID: st.Bot.UserID, Name: st.Bot.Name, RealName: st.Bot.Name, Bot: true})
	for i, c := range cfg.Channels {
		typ := "public_channel"
		if c.Private {
			typ = "private_channel"
		}
		st.Channels = append(st.Channels, &channel{
			ID: c.ID, Name: c.Name, Type: typ, Archived: c.Archived, General: i == 0 && !c.Private, Topic: c.Topic,
			Purpose: c.Purpose, Members: append([]string{}, c.Members...), BotMember: *c.BotMember, Created: clock.Unix(),
		})
	}
	ch := st.channelByName(cfg.WebhookChannel)
	st.Webhooks[st.newHookPath()] = &hook{Channel: ch.ID, Config: "default"}
	return st
}

func (st *state) newID(counter, prefix string) string {
	st.Counters[counter]++
	return fmt.Sprintf("%s%0*d", prefix, 11-len(prefix), st.Counters[counter])
}

func (st *state) newHookPath() string {
	b := st.newID("B", "B")
	return fmt.Sprintf("/services/%s/%s/%s", st.Team.ID, b, fmt.Sprintf("doppel%018d", st.Counters["B"]))
}

func (f *Fake) SetBaseURL(url string) {
	f.mu.Lock()
	f.base = strings.TrimSuffix(url, "/")
	f.mu.Unlock()
}

func (f *Fake) DefaultWebhookURL() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for path, h := range f.st.Webhooks {
		if h.Config == "default" {
			return f.base + path
		}
	}
	return ""
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, err := json.MarshalIndent(f.st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.file, b, 0o644)
}

func (st *state) channelByName(name string) *channel {
	for _, c := range st.Channels {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (st *state) channelByID(id string) *channel {
	for _, c := range st.Channels {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func (st *state) userByID(id string) *user {
	for _, u := range st.Users {
		if u.ID == id {
			return u
		}
	}
	return nil
}

func (st *state) label(c *channel) string {
	switch {
	case c.Type == "im":
		if u := st.userByID(c.User); u != nil {
			return "@" + u.Name
		}
	case c.Name != "":
		return "#" + c.Name
	}
	return c.ID
}

type reply struct {
	status  int
	body    []byte
	ctype   string
	headers map[string]string
	channel string
	stray   bool
}

func jsonReply(v any) reply {
	b, _ := json.Marshal(v)
	return reply{status: 200, body: b, ctype: "application/json; charset=utf-8"}
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/oauth/v2/authorize" {
		defer fake.Direct(f.act, nil)()
	}
	f.act.Begin()
	defer f.act.End()
	raw, _ := io.ReadAll(r.Body)
	call := record.Call{Service: "slack", Kind: record.Request, Method: r.Method, Path: r.URL.Path}
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	var rep reply
	path := r.URL.Path
	f.mu.Lock()
	switch {
	case strings.HasPrefix(path, "/api/"):
		var params object
		params, rep = f.api(r, raw)
		if params != nil {
			call.Request = params
		}
		call.Query = redactQuery(call.Query)
	case strings.HasPrefix(path, "/services/"):
		call.Request = record.Body(r.Header.Get("Content-Type"), raw)
		rep = f.webhook(r, raw)
	case path == "/oauth/v2/authorize":
		rep = f.authorize(r)
	case strings.HasPrefix(path, "/upload/v1/"):
		call.Request = blob(raw)
		rep = f.upload(r, raw)
	default:
		rep = reply{status: 404, body: []byte("<html><body>Not found</body></html>"), ctype: "text/html", stray: true}
	}
	f.mu.Unlock()

	for k, v := range rep.headers {
		w.Header().Set(k, v)
	}
	if rep.channel != "" {
		w.Header().Set(ChannelHeader, rep.channel)
	}
	if rep.ctype != "" {
		w.Header().Set("Content-Type", rep.ctype)
	}
	w.Header().Set("Doppel-Service", "fake slack")
	w.WriteHeader(rep.status)
	w.Write(rep.body)

	call.Status = rep.status
	call.Response = record.Body(rep.ctype, rep.body)
	if rep.channel != "" || len(rep.headers) > 0 {
		call.Headers = map[string]any{}
		for k, v := range rep.headers {
			call.Headers[strings.ToLower(k)] = v
		}
		if rep.channel != "" {
			call.Headers[strings.ToLower(ChannelHeader)] = rep.channel
		}
	}
	if rep.stray {
		f.rec.AddStray(call)
		return
	}
	f.rec.Add(call)
}

func redactQuery(q any) any {
	m, ok := q.(map[string]any)
	if !ok {
		return q
	}
	delete(m, "token")
	if len(m) == 0 {
		return nil
	}
	return m
}

func blob(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	sum := sha256.Sum256(raw)
	return object{"size": len(raw), "sha256": hex.EncodeToString(sum[:])}
}

func textReply(status int, body string) reply {
	return reply{status: status, body: []byte(body), ctype: "text/html"}
}

func (f *Fake) webhook(r *http.Request, raw []byte) reply {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case len(parts) < 2 || parts[1] != f.st.Team.ID:
		return textReply(404, "no_team")
	case len(parts) < 3:
		return textReply(400, "no_service_id")
	case len(parts) != 4:
		return textReply(404, "no_service")
	}
	h, ok := f.st.Webhooks[r.URL.Path]
	if !ok {
		return textReply(404, "no_service")
	}
	if r.Method != http.MethodPost {
		return textReply(400, "invalid_payload")
	}
	payload, ok := webhookPayload(r.Header.Get("Content-Type"), raw)
	if !ok {
		return textReply(400, "invalid_payload")
	}
	ch := f.st.channelByID(h.Channel)
	if ch == nil {
		return textReply(404, "channel_not_found")
	}
	if ch.Archived {
		return textReply(410, "channel_is_archived")
	}
	text, _ := payload["text"].(string)
	if text == "" && payload["blocks"] == nil && payload["attachments"] == nil {
		return textReply(400, "no_text")
	}
	if a, ok := payload["attachments"].([]any); ok && len(a) > 100 {
		return textReply(400, "too_many_attachments")
	}
	m := f.post(ch, payload)
	m.Username = str(payload, "username")
	rep := textReply(200, "ok")
	rep.channel = f.st.label(ch)
	return rep
}

func webhookPayload(contentType string, raw []byte) (object, bool) {
	media, _, _ := mime.ParseMediaType(contentType)
	if media == "application/x-www-form-urlencoded" {
		form, err := url.ParseQuery(string(raw))
		if err != nil || form.Get("payload") == "" {
			return nil, false
		}
		raw = []byte(form.Get("payload"))
	}
	var p object
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&p); err != nil || p == nil {
		return nil, false
	}
	return p, true
}

func (f *Fake) authorize(r *http.Request) reply {
	q := r.URL.Query()
	page := func(status int, msg string) reply {
		return reply{status: status, body: []byte("<html><body><h1>Slack</h1><p>" + msg + "</p></body></html>"), ctype: "text/html; charset=utf-8"}
	}
	if q.Get("client_id") == "" {
		return page(400, "invalid_client_id: the link to install this app is missing its client_id")
	}
	if q.Get("scope") == "" && q.Get("user_scope") == "" {
		return page(400, "invalid_scope: the link to install this app asks for no scopes")
	}
	redirect := q.Get("redirect_uri")
	if redirect == "" {
		return page(400, "bad_redirect_uri: doppel's fake Slack needs redirect_uri, since it has no app settings to take one from")
	}
	target, err := url.Parse(redirect)
	if err != nil || target.Host == "" {
		return page(400, "bad_redirect_uri: "+redirect+" is not a URL")
	}
	f.st.Counters["code"]++
	c := fmt.Sprintf("%s.%d.%040x", strings.TrimPrefix(f.st.Team.ID, "T"), f.clock().Unix(), f.st.Counters["code"])
	f.st.Codes[c] = &code{ClientID: q.Get("client_id"), Scope: q.Get("scope"), UserScope: q.Get("user_scope"), RedirectURI: redirect}
	back := target.Query()
	back.Set("code", c)
	if s := q.Get("state"); s != "" {
		back.Set("state", s)
	}
	target.RawQuery = back.Encode()
	return reply{status: http.StatusFound, ctype: "text/html; charset=utf-8", body: []byte{}, headers: map[string]string{"Location": target.String()}}
}

func (f *Fake) oauthAccess(r *http.Request, p object) object {
	clientID, secret := str(p, "client_id"), str(p, "client_secret")
	if id, s, ok := r.BasicAuth(); ok {
		clientID, secret = id, s
	}
	switch {
	case clientID == "":
		return fail("invalid_client_id")
	case secret == "":
		return fail("bad_client_secret")
	}
	c, ok := f.st.Codes[str(p, "code")]
	switch {
	case str(p, "code") == "" || !ok:
		return fail("invalid_code")
	case c.Used:
		return fail("invalid_code")
	case c.ClientID != clientID:
		return fail("invalid_client_id")
	case c.RedirectURI != "" && str(p, "redirect_uri") != "" && str(p, "redirect_uri") != c.RedirectURI:
		return fail("bad_redirect_uri")
	}
	c.Used = true
	installer := f.installer()
	out := object{
		"ok": true, "app_id": f.st.Bot.AppID, "team": object{"id": f.st.Team.ID, "name": f.st.Team.Name},
		"enterprise": nil, "is_enterprise_install": false,
		"authed_user": object{"id": installer.ID},
	}
	if c.Scope != "" {
		f.st.Counters["token"]++
		tok := fmt.Sprintf("xoxb-%s-%010d-doppel%018d", digits(f.st.Team.ID), f.st.Counters["token"], f.st.Counters["token"])
		f.st.Tokens[tok] = &token{Type: "bot", User: f.st.Bot.UserID, Scope: c.Scope}
		out["access_token"], out["token_type"], out["scope"], out["bot_user_id"] = tok, "bot", c.Scope, f.st.Bot.UserID
	}
	if c.UserScope != "" {
		f.st.Counters["token"]++
		tok := fmt.Sprintf("xoxp-%s-%010d-doppel%018d", digits(f.st.Team.ID), f.st.Counters["token"], f.st.Counters["token"])
		f.st.Tokens[tok] = &token{Type: "user", User: installer.ID, Scope: c.UserScope}
		out["authed_user"] = object{"id": installer.ID, "scope": c.UserScope, "access_token": tok, "token_type": "user"}
	}
	if hasScope(c.Scope, "incoming-webhook") {
		ch := f.st.channelByName(f.cfg.WebhookChannel)
		path := f.st.newHookPath()
		f.st.Webhooks[path] = &hook{Channel: ch.ID, Config: c.Scope}
		out["incoming_webhook"] = object{
			"channel": "#" + ch.Name, "channel_id": ch.ID, "url": f.base + path,
			"configuration_url": fmt.Sprintf("https://%s.slack.com/services/%s", f.st.Team.Domain, strings.Split(path, "/")[3]),
		}
	}
	return out
}

func (f *Fake) installer() *user {
	for _, u := range f.st.Users {
		if u.Admin && !u.Deleted && !u.Bot {
			return u
		}
	}
	for _, u := range f.st.Users {
		if !u.Bot {
			return u
		}
	}
	return f.st.userByID(f.st.Bot.UserID)
}

func hasScope(scopes, want string) bool {
	for _, s := range strings.Split(scopes, ",") {
		if strings.TrimSpace(s) == want {
			return true
		}
	}
	return false
}

func digits(id string) string {
	var b strings.Builder
	for _, r := range id {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (f *Fake) upload(r *http.Request, raw []byte) reply {
	id := strings.TrimPrefix(r.URL.Path, "/upload/v1/")
	fl, ok := f.st.Files[id]
	if !ok || fl.Done {
		return textReply(404, "file_not_found")
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		return textReply(405, "method_not_allowed")
	}
	data := raw
	if media, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); strings.HasPrefix(media, "multipart/") {
		mr := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
		data = nil
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			if part.FileName() != "" || data == nil {
				data, _ = io.ReadAll(part)
			}
		}
	}
	sum := sha256.Sum256(data)
	fl.Size, fl.SHA256, fl.Uploaded = len(data), hex.EncodeToString(sum[:]), true
	if mt := r.Header.Get("Content-Type"); mt != "" && !strings.HasPrefix(mt, "multipart/") {
		fl.Mimetype = mt
	}
	return reply{status: 200, body: []byte("OK - " + strconv.Itoa(len(data))), ctype: "text/plain; charset=utf-8"}
}

func str(p object, k string) string {
	switch v := p[k].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

func truthy(v any) bool {
	switch v := v.(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1"
	case json.Number:
		return v.String() != "0"
	}
	return false
}

func decodeJSON(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	var out any
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if dec.Decode(&out) != nil {
		return s
	}
	return out
}

func cursor(kind, id string) string {
	return base64.StdEncoding.EncodeToString([]byte(kind + ":" + id))
}

func uncursor(kind, c string) (string, bool) {
	b, err := base64.StdEncoding.DecodeString(c)
	if err != nil || !strings.HasPrefix(string(b), kind+":") {
		return "", false
	}
	return strings.TrimPrefix(string(b), kind+":"), true
}

func sortedChannels(cs []*channel) []*channel {
	out := append([]*channel{}, cs...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
