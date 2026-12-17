package slack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

func fail(code string) object { return object{"ok": false, "error": code} }

func invalidArguments(msg string) object {
	return object{"ok": false, "error": "invalid_arguments", "response_metadata": object{"messages": []string{"[ERROR] " + msg}}}
}

type caller struct {
	tok  string
	info *token
}

var methods = map[string]func(f *Fake, c caller, p object) (object, string){
	"auth.test":                    (*Fake).authTest,
	"chat.postMessage":             (*Fake).chatPostMessage,
	"chat.update":                  (*Fake).chatUpdate,
	"chat.delete":                  (*Fake).chatDelete,
	"chat.postEphemeral":           (*Fake).chatPostEphemeral,
	"conversations.list":           (*Fake).conversationsList,
	"conversations.info":           (*Fake).conversationsInfo,
	"conversations.join":           (*Fake).conversationsJoin,
	"conversations.open":           (*Fake).conversationsOpen,
	"users.list":                   (*Fake).usersList,
	"users.info":                   (*Fake).usersInfo,
	"users.lookupByEmail":          (*Fake).usersLookupByEmail,
	"files.getUploadURLExternal":   (*Fake).filesGetUploadURL,
	"files.completeUploadExternal": (*Fake).filesCompleteUpload,
}

func (f *Fake) api(r *http.Request, raw []byte) (object, reply) {
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	params, jsonBody, err := apiParams(r, raw)
	if err != nil {
		return nil, jsonReply(fail("invalid_form_data"))
	}
	tok := ""
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		tok = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	} else if !jsonBody {
		tok = str(params, "token")
	}
	delete(params, "token")
	if method == "oauth.v2.access" {
		if str(params, "client_id") == "" && r.Header.Get("Authorization") == "" {
			rep := jsonReply(fail("invalid_client_id"))
			rep.stray = true
			return params, rep
		}
		rep := jsonReply(f.oauthAccess(r, params))
		delete(params, "client_secret")
		return params, rep
	}
	if method == "api.test" {
		return params, jsonReply(object{"ok": true, "args": params})
	}
	if tok == "" {
		rep := jsonReply(fail("not_authed"))
		rep.stray = true
		return params, rep
	}
	info := f.st.Tokens[tok]
	if info == nil {
		switch {
		case strings.HasPrefix(tok, "xoxb-"):
			info = &token{Type: "bot", User: f.st.Bot.UserID}
		case strings.HasPrefix(tok, "xoxp-"):
			info = &token{Type: "user", User: f.installer().ID}
		default:
			return params, jsonReply(fail("invalid_auth"))
		}
	}
	m, ok := methods[method]
	if !ok {
		out := fail("unknown_method")
		out["req_method"] = method
		out["response_metadata"] = object{"messages": []string{"doppel's fake Slack does not implement " + method}}
		return params, jsonReply(out)
	}
	out, channel := m(f, caller{tok: tok, info: info}, params)
	rep := jsonReply(out)
	if out["ok"] == true {
		rep.channel = channel
	}
	return params, rep
}

func apiParams(r *http.Request, raw []byte) (object, bool, error) {
	p := object{}
	for k, v := range r.URL.Query() {
		p[k] = v[len(v)-1]
	}
	media, mp, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch {
	case len(bytes.TrimSpace(raw)) == 0:
	case media == "application/json":
		var body object
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			return nil, true, err
		}
		for k, v := range body {
			p[k] = v
		}
		return p, true, nil
	case strings.HasPrefix(media, "multipart/"):
		form, err := multipart.NewReader(bytes.NewReader(raw), mp["boundary"]).ReadForm(32 << 20)
		if err != nil {
			return nil, false, err
		}
		for k, v := range form.Value {
			p[k] = v[len(v)-1]
		}
	default:
		form, err := url.ParseQuery(string(raw))
		if err != nil {
			return nil, false, err
		}
		for k, v := range form {
			p[k] = v[len(v)-1]
		}
	}
	return p, false, nil
}

func (f *Fake) authTest(c caller, _ object) (object, string) {
	u := f.st.userByID(c.info.User)
	out := object{
		"ok": true, "url": "https://" + f.st.Team.Domain + ".slack.com/", "team": f.st.Team.Name, "team_id": f.st.Team.ID,
		"user": u.Name, "user_id": u.ID, "is_enterprise_install": false,
	}
	if c.info.Type == "bot" {
		out["bot_id"] = f.st.Bot.BotID
	}
	return out, ""
}

func (f *Fake) resolve(c caller, arg string, openIM bool) *channel {
	if arg == "" {
		return nil
	}
	var ch *channel
	if strings.HasPrefix(arg, "U") || strings.HasPrefix(arg, "W") {
		if !openIM {
			return nil
		}
		u := f.st.userByID(arg)
		if u == nil || u.Deleted {
			return nil
		}
		ch, _ = f.openIM(u)
		return ch
	}
	if ch = f.st.channelByID(arg); ch == nil {
		ch = f.st.channelByName(strings.TrimPrefix(arg, "#"))
	}
	if ch == nil || !f.visible(c, ch) {
		return nil
	}
	return ch
}

func (f *Fake) visible(c caller, ch *channel) bool {
	if ch.Type == "public_channel" {
		return true
	}
	return f.member(c, ch)
}

func (f *Fake) member(c caller, ch *channel) bool {
	if c.info.Type == "bot" {
		return ch.BotMember
	}
	for _, m := range ch.Members {
		if m == c.info.User {
			return true
		}
	}
	return false
}

func (f *Fake) openIM(u *user) (*channel, bool) {
	for _, ch := range f.st.Channels {
		if ch.Type == "im" && ch.User == u.ID {
			return ch, true
		}
	}
	ch := &channel{ID: f.st.newID("D", "D"), Type: "im", User: u.ID, Members: []string{u.ID}, BotMember: true, Created: f.clock().Unix()}
	f.st.Channels = append(f.st.Channels, ch)
	return ch, false
}

func (f *Fake) conversation(c caller, ch *channel, numMembers bool) object {
	if ch.Type == "im" {
		return object{"id": ch.ID, "created": ch.Created, "is_im": true, "is_org_shared": false, "user": ch.User, "is_user_deleted": false, "priority": 0}
	}
	creator := f.installer().ID
	out := object{
		"id": ch.ID, "name": ch.Name, "name_normalized": ch.Name, "created": ch.Created, "creator": creator,
		"is_channel": ch.Type != "mpim", "is_group": false, "is_im": false, "is_mpim": ch.Type == "mpim",
		"is_private": ch.Type != "public_channel", "is_archived": ch.Archived, "is_general": ch.General,
		"unlinked": 0, "is_shared": false, "is_org_shared": false, "is_ext_shared": false, "is_pending_ext_shared": false,
		"pending_shared": []any{}, "context_team_id": f.st.Team.ID, "updated": ch.Created * 1000,
		"parent_conversation": nil, "shared_team_ids": []string{f.st.Team.ID}, "is_member": f.member(c, ch),
		"topic":          object{"value": ch.Topic, "creator": topicCreator(ch.Topic, creator), "last_set": lastSet(ch.Topic, ch.Created)},
		"purpose":        object{"value": ch.Purpose, "creator": topicCreator(ch.Purpose, creator), "last_set": lastSet(ch.Purpose, ch.Created)},
		"previous_names": []any{},
	}
	if numMembers {
		out["num_members"] = f.numMembers(ch)
	}
	return out
}

func (f *Fake) numMembers(ch *channel) int {
	n := len(ch.Members)
	if ch.BotMember {
		n++
	}
	return n
}

func topicCreator(v, creator string) string {
	if v == "" {
		return ""
	}
	return creator
}

func lastSet(v string, at int64) int64 {
	if v == "" {
		return 0
	}
	return at
}

func limit(p object, def int) (int, bool) {
	s := str(p, "limit")
	if s == "" {
		return def, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	if n == 0 {
		n = def
	}
	return min(n, 1000), true
}

func (f *Fake) conversationsList(c caller, p object) (object, string) {
	types := map[string]bool{}
	for _, t := range strings.Split(str(p, "types"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			if t != "public_channel" && t != "private_channel" && t != "im" && t != "mpim" {
				return fail("invalid_types"), ""
			}
			types[t] = true
		}
	}
	if len(types) == 0 {
		types["public_channel"] = true
	}
	n, ok := limit(p, 100)
	if !ok {
		return fail("invalid_limit"), ""
	}
	var list []*channel
	for _, ch := range sortedChannels(f.st.Channels) {
		if types[ch.Type] && f.visible(c, ch) && !(truthy(p["exclude_archived"]) && ch.Archived) {
			list = append(list, ch)
		}
	}
	page, next, ok := paginate(list, func(ch *channel) string { return ch.ID }, "team", str(p, "cursor"), n)
	if !ok {
		return fail("invalid_cursor"), ""
	}
	out := []object{}
	for _, ch := range page {
		out = append(out, f.conversation(c, ch, true))
	}
	return object{"ok": true, "channels": out, "response_metadata": object{"next_cursor": next}}, ""
}

func paginate[T any](list []T, id func(T) string, kind, cur string, n int) ([]T, string, bool) {
	start := 0
	if cur != "" {
		want, ok := uncursor(kind, cur)
		if !ok {
			return nil, "", false
		}
		start = len(list)
		for i, x := range list {
			if id(x) >= want {
				start = i
				break
			}
		}
	}
	end := min(start+n, len(list))
	next := ""
	if end < len(list) {
		next = cursor(kind, id(list[end]))
	}
	return list[start:end], next, true
}

func (f *Fake) conversationsInfo(c caller, p object) (object, string) {
	ch := f.resolve(c, str(p, "channel"), false)
	if ch == nil {
		return fail("channel_not_found"), ""
	}
	return object{"ok": true, "channel": f.conversation(c, ch, truthy(p["include_num_members"]))}, ""
}

func (f *Fake) conversationsJoin(c caller, p object) (object, string) {
	ch := f.resolve(c, str(p, "channel"), false)
	switch {
	case ch == nil:
		return fail("channel_not_found"), ""
	case ch.Type != "public_channel":
		return fail("method_not_supported_for_channel_type"), ""
	case ch.Archived:
		return fail("is_archived"), ""
	}
	already := f.member(c, ch)
	if !already {
		if c.info.Type == "bot" {
			ch.BotMember = true
		} else {
			ch.Members = append(ch.Members, c.info.User)
		}
	}
	out := object{"ok": true, "channel": f.conversation(c, ch, false)}
	if already {
		out["warning"] = "already_in_channel"
		out["response_metadata"] = object{"warnings": []string{"already_in_channel"}}
	}
	return out, ""
}

func (f *Fake) conversationsOpen(c caller, p object) (object, string) {
	if id := str(p, "channel"); id != "" {
		ch := f.st.channelByID(id)
		if ch == nil || (ch.Type != "im" && ch.Type != "mpim") || !f.visible(c, ch) {
			return fail("channel_not_found"), ""
		}
		return object{"ok": true, "no_op": true, "already_open": true, "channel": f.openResult(c, ch, p)}, ""
	}
	var ids []string
	for _, id := range strings.Split(str(p, "users"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	switch {
	case len(ids) == 0:
		return fail("users_list_not_supplied"), ""
	case len(ids) > 8:
		return fail("too_many_users"), ""
	}
	var users []*user
	for _, id := range ids {
		u := f.st.userByID(id)
		if u == nil || u.Deleted {
			return fail("user_not_found"), ""
		}
		users = append(users, u)
	}
	if len(users) == 1 {
		ch, existed := f.openIM(users[0])
		out := object{"ok": true, "channel": f.openResult(c, ch, p)}
		if existed {
			out["no_op"], out["already_open"] = true, true
		}
		return out, ""
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	key := strings.Join(ids, ",")
	for _, ch := range f.st.Channels {
		if ch.Type == "mpim" && strings.Join(ch.Members, ",") == key {
			return object{"ok": true, "no_op": true, "already_open": true, "channel": f.openResult(c, ch, p)}, ""
		}
	}
	names := []string{f.st.Bot.Name}
	for _, u := range users {
		names = append(names, u.Name)
	}
	ch := &channel{ID: f.st.newID("G", "G"), Name: "mpdm-" + strings.Join(names, "--") + "-1", Type: "mpim", Members: ids, BotMember: true, Created: f.clock().Unix()}
	f.st.Channels = append(f.st.Channels, ch)
	return object{"ok": true, "channel": f.openResult(c, ch, p)}, ""
}

func (f *Fake) openResult(c caller, ch *channel, p object) object {
	if truthy(p["return_im"]) {
		return f.conversation(c, ch, false)
	}
	return object{"id": ch.ID}
}

func (f *Fake) userObject(u *user) object {
	profile := object{
		"real_name": u.RealName, "real_name_normalized": u.RealName, "display_name": u.Name,
		"display_name_normalized": u.Name, "team": f.st.Team.ID, "status_text": "", "status_emoji": "",
	}
	if u.Email != "" {
		profile["email"] = u.Email
	}
	out := object{
		"id": u.ID, "team_id": f.st.Team.ID, "name": u.Name, "deleted": u.Deleted, "real_name": u.RealName,
		"tz": "Etc/UTC", "tz_label": "Coordinated Universal Time", "tz_offset": 0, "profile": profile,
		"is_admin": u.Admin, "is_owner": u.Admin, "is_primary_owner": false, "is_restricted": false,
		"is_ultra_restricted": false, "is_bot": u.Bot, "is_app_user": false, "updated": f.clock().Unix(),
		"is_email_confirmed": u.Email != "",
	}
	if u.Bot {
		profile["bot_id"], profile["api_app_id"], profile["always_active"] = f.st.Bot.BotID, f.st.Bot.AppID, true
	}
	return out
}

func (f *Fake) usersList(_ caller, p object) (object, string) {
	n, ok := limit(p, 1000)
	if !ok {
		return fail("invalid_limit"), ""
	}
	users := append([]*user{}, f.st.Users...)
	sort.SliceStable(users, func(i, j int) bool { return users[i].ID < users[j].ID })
	page, next, ok := paginate(users, func(u *user) string { return u.ID }, "user", str(p, "cursor"), n)
	if !ok {
		return fail("invalid_cursor"), ""
	}
	members := []object{}
	for _, u := range page {
		members = append(members, f.userObject(u))
	}
	return object{"ok": true, "members": members, "cache_ts": f.clock().Unix(), "response_metadata": object{"next_cursor": next}}, ""
}

func (f *Fake) usersInfo(_ caller, p object) (object, string) {
	u := f.st.userByID(str(p, "user"))
	if u == nil {
		return fail("user_not_found"), ""
	}
	return object{"ok": true, "user": f.userObject(u)}, ""
}

func (f *Fake) usersLookupByEmail(_ caller, p object) (object, string) {
	email := strings.ToLower(str(p, "email"))
	for _, u := range f.st.Users {
		if email != "" && strings.ToLower(u.Email) == email && !u.Deleted {
			return object{"ok": true, "user": f.userObject(u)}, ""
		}
	}
	return fail("users_not_found"), ""
}

func (f *Fake) nextTS() string {
	f.st.Counters["ts"]++
	return fmt.Sprintf("%d.%06d", f.clock().Unix(), f.st.Counters["ts"])
}

func (f *Fake) post(ch *channel, p object) *message {
	m := &message{Channel: ch.ID, TS: f.nextTS(), Text: str(p, "text"), User: f.st.Bot.UserID, BotID: f.st.Bot.BotID, ThreadTS: str(p, "thread_ts")}
	if v, ok := p["blocks"]; ok {
		m.Blocks = decodeJSON(v)
	}
	if v, ok := p["attachments"]; ok {
		m.Attachments = decodeJSON(v)
	}
	f.st.Messages[ch.ID+"/"+m.TS] = m
	return m
}

func (f *Fake) messageObject(m *message) object {
	out := object{
		"type": "message", "text": m.Text, "user": m.User, "ts": m.TS, "team": f.st.Team.ID,
		"bot_id": m.BotID, "app_id": f.st.Bot.AppID,
		"bot_profile": object{"id": m.BotID, "app_id": f.st.Bot.AppID, "name": f.st.Bot.Name, "deleted": false, "team_id": f.st.Team.ID, "updated": f.clock().Unix()},
	}
	if m.Blocks != nil {
		out["blocks"] = m.Blocks
	}
	if m.Attachments != nil {
		out["attachments"] = m.Attachments
	}
	if m.ThreadTS != "" {
		out["thread_ts"] = m.ThreadTS
	}
	if m.Username != "" {
		out["username"] = m.Username
	}
	if m.Edited != "" {
		out["edited"] = object{"user": m.User, "ts": m.Edited}
	}
	return out
}

func content(p object) object {
	text := str(p, "text")
	_, hasBlocks := p["blocks"]
	_, hasAttachments := p["attachments"]
	if text == "" && !hasBlocks && !hasAttachments {
		return fail("no_text")
	}
	if utf8.RuneCountInString(text) > 40000 {
		return fail("msg_too_long")
	}
	if hasBlocks {
		if _, ok := decodeJSON(p["blocks"]).([]any); !ok {
			return fail("invalid_blocks")
		}
	}
	if hasAttachments {
		a, ok := decodeJSON(p["attachments"]).([]any)
		if !ok {
			return fail("invalid_attachments")
		}
		if len(a) > 100 {
			return fail("too_many_attachments")
		}
	}
	return nil
}

func (f *Fake) postable(c caller, arg string) (*channel, object) {
	ch := f.resolve(c, arg, true)
	switch {
	case ch == nil:
		return nil, fail("channel_not_found")
	case ch.Archived:
		return nil, fail("is_archived")
	case !f.member(c, ch) && !(ch.Type == "public_channel" && c.info.Type == "bot" && f.scoped(c, "chat:write.public")):
		return nil, fail("not_in_channel")
	}
	return ch, nil
}

func (f *Fake) scoped(c caller, scope string) bool {
	if _, issued := f.st.Tokens[c.tok]; !issued {
		return true
	}
	return hasScope(c.info.Scope, scope)
}

func (f *Fake) chatPostMessage(c caller, p object) (object, string) {
	ch, e := f.postable(c, str(p, "channel"))
	if e != nil {
		return e, ""
	}
	if e := content(p); e != nil {
		return e, ""
	}
	m := f.post(ch, p)
	m.Username = str(p, "username")
	return object{"ok": true, "channel": ch.ID, "ts": m.TS, "message": f.messageObject(m)}, f.st.label(ch)
}

func (f *Fake) ownMessage(c caller, p object, notOwn string) (*channel, *message, object) {
	ch := f.resolve(c, str(p, "channel"), false)
	if ch == nil {
		return nil, nil, fail("channel_not_found")
	}
	m := f.st.Messages[ch.ID+"/"+str(p, "ts")]
	if m == nil {
		return nil, nil, fail("message_not_found")
	}
	if m.User != c.info.User {
		return nil, nil, fail(notOwn)
	}
	return ch, m, nil
}

func (f *Fake) chatUpdate(c caller, p object) (object, string) {
	ch, m, e := f.ownMessage(c, p, "cant_update_message")
	if e != nil {
		return e, ""
	}
	if e := content(p); e != nil {
		return e, ""
	}
	if _, ok := p["text"]; ok {
		m.Text = str(p, "text")
	}
	if v, ok := p["blocks"]; ok {
		m.Blocks = decodeJSON(v)
	}
	if v, ok := p["attachments"]; ok {
		m.Attachments = decodeJSON(v)
	}
	f.st.Counters["edit"]++
	m.Edited = fmt.Sprintf("%d.%06d", f.clock().Unix(), f.st.Counters["edit"])
	msg := f.messageObject(m)
	return object{"ok": true, "channel": ch.ID, "ts": m.TS, "text": m.Text, "message": msg}, ""
}

func (f *Fake) chatDelete(c caller, p object) (object, string) {
	ch, m, e := f.ownMessage(c, p, "cant_delete_message")
	if e != nil {
		return e, ""
	}
	delete(f.st.Messages, ch.ID+"/"+m.TS)
	return object{"ok": true, "channel": ch.ID, "ts": m.TS}, ""
}

func (f *Fake) chatPostEphemeral(c caller, p object) (object, string) {
	ch, e := f.postable(c, str(p, "channel"))
	if e != nil {
		return e, ""
	}
	u := f.st.userByID(str(p, "user"))
	if u == nil {
		return fail("user_not_found"), ""
	}
	in := ch.Type == "im" && ch.User == u.ID
	for _, m := range ch.Members {
		in = in || m == u.ID
	}
	if !in {
		return fail("user_not_in_channel"), ""
	}
	if e := content(p); e != nil {
		return e, ""
	}
	return object{"ok": true, "message_ts": f.nextTS()}, f.st.label(ch)
}

func (f *Fake) filesGetUploadURL(_ caller, p object) (object, string) {
	name := str(p, "filename")
	if name == "" {
		return invalidArguments("missing required field: filename"), ""
	}
	if str(p, "length") == "" {
		return invalidArguments("missing required field: length"), ""
	}
	n, err := strconv.Atoi(str(p, "length"))
	if err != nil || n < 0 {
		return invalidArguments("invalid value for field: length"), ""
	}
	fl := &file{ID: f.st.newID("F", "F"), Name: name, Length: n, Created: f.clock().Unix()}
	f.st.Files[fl.ID] = fl
	return object{"ok": true, "upload_url": f.base + "/upload/v1/" + fl.ID, "file_id": fl.ID}, ""
}

func (f *Fake) filesCompleteUpload(c caller, p object) (object, string) {
	list, ok := decodeJSON(p["files"]).([]any)
	if !ok || len(list) == 0 {
		return invalidArguments("missing required field: files"), ""
	}
	var files []*file
	for _, x := range list {
		item, _ := x.(map[string]any)
		fl := f.st.Files[str(item, "id")]
		if fl == nil || fl.Done {
			return fail("file_not_found"), ""
		}
		if !fl.Uploaded {
			return fail("file_upload_not_completed"), ""
		}
		if t := str(item, "title"); t != "" {
			fl.Title = t
		}
		files = append(files, fl)
	}
	target := str(p, "channel_id")
	if target == "" {
		target = strings.Split(str(p, "channels"), ",")[0]
	}
	var ch *channel
	if target != "" {
		var e object
		if ch, e = f.postable(c, target); e != nil {
			return e, ""
		}
	}
	u := f.st.userByID(c.info.User)
	out := []object{}
	for _, fl := range files {
		fl.Done = true
		if fl.Title == "" {
			fl.Title = fl.Name
		}
		if fl.Mimetype == "" {
			fl.Mimetype = "application/octet-stream"
		}
		ext := ""
		if i := strings.LastIndex(fl.Name, "."); i >= 0 {
			ext = strings.ToLower(fl.Name[i+1:])
		}
		o := object{
			"id": fl.ID, "created": fl.Created, "timestamp": fl.Created, "name": fl.Name, "title": fl.Title,
			"mimetype": fl.Mimetype, "filetype": ext, "pretty_type": strings.ToUpper(ext), "user": u.ID,
			"user_team": f.st.Team.ID, "editable": false, "size": fl.Size, "mode": "hosted", "is_external": false,
			"external_type": "", "is_public": ch != nil && ch.Type == "public_channel", "public_url_shared": false,
			"display_as_bot": false, "username": "",
			"url_private":          fmt.Sprintf("https://files.slack.com/files-pri/%s-%s/%s", f.st.Team.ID, fl.ID, url.PathEscape(fl.Name)),
			"url_private_download": fmt.Sprintf("https://files.slack.com/files-pri/%s-%s/download/%s", f.st.Team.ID, fl.ID, url.PathEscape(fl.Name)),
			"permalink":            fmt.Sprintf("https://%s.slack.com/files/%s/%s/%s", f.st.Team.Domain, u.ID, fl.ID, url.PathEscape(fl.Name)),
			"comments_count":       0, "is_starred": false, "shares": object{}, "channels": []string{}, "groups": []string{}, "ims": []string{},
			"has_rich_preview": false, "file_access": "visible",
		}
		out = append(out, o)
	}
	label := ""
	if ch != nil {
		m := f.post(ch, object{"text": str(p, "initial_comment"), "thread_ts": str(p, "thread_ts")})
		label = f.st.label(ch)
		share := []object{{"ts": m.TS, "channel_name": ch.Name, "team_id": f.st.Team.ID, "share_user_id": u.ID, "source": "UNKNOWN"}}
		kind := "public"
		if ch.Type != "public_channel" {
			kind = "private"
		}
		for _, o := range out {
			o["shares"] = object{kind: object{ch.ID: share}}
			switch ch.Type {
			case "public_channel":
				o["channels"] = []string{ch.ID}
			case "im":
				o["ims"] = []string{ch.ID}
			default:
				o["groups"] = []string{ch.ID}
			}
		}
	}
	return object{"ok": true, "files": out}, label
}
