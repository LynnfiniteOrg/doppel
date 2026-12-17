package github

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const ControlPath = "/_doppel/next-sign-in"

const (
	docsREST     = "https://docs.github.com/rest"
	docsAuthErr  = "https://docs.github.com/apps/managing-oauth-apps/troubleshooting-authorization-request-errors"
	docsTokenErr = "https://docs.github.com/apps/managing-oauth-apps/troubleshooting-oauth-app-access-token-request-errors"
)

type Fake struct {
	mu    sync.Mutex
	file  string
	cfg   *Config
	data  data
	clock func() time.Time
	rec   *record.Recorder
	act   *record.Activity
	base  string
}

type data struct {
	Counters map[string]int    `json:"counters"`
	Codes    map[string]*grant `json:"codes"`
	Tokens   map[string]*grant `json:"tokens"`
	Next     *next             `json:"next,omitempty"`
}

type grant struct {
	ClientID    string   `json:"client_id"`
	Login       string   `json:"login"`
	Scopes      []string `json:"scopes"`
	RedirectURI string   `json:"redirect_uri,omitempty"`
	Challenge   string   `json:"code_challenge,omitempty"`
	Used        bool     `json:"used,omitempty"`
}

type next struct {
	User  string `json:"user,omitempty"`
	Error string `json:"error,omitempty"`
}

func New(file string, cfg *Config, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	f := &Fake{file: file, cfg: cfg, clock: clock, rec: rec, act: act,
		data: data{Counters: map[string]int{}, Codes: map[string]*grant{}, Tokens: map[string]*grant{}}}
	if b, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(b, &f.data); err != nil {
			return nil, fmt.Errorf("github fake state: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return f, nil
}

func (f *Fake) SetBaseURL(url string) {
	f.mu.Lock()
	f.base = strings.TrimSuffix(url, "/")
	f.mu.Unlock()
}

func (f *Fake) baseURL() string {
	if f.base == "" {
		return "http://doppel-fake-github"
	}
	return f.base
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

type reply struct {
	status      int
	contentType string
	body        []byte
	location    string
	header      http.Header
	stray       bool
}

func jsonReply(status int, v any) reply {
	b, _ := json.Marshal(v)
	return reply{status: status, contentType: "application/json; charset=utf-8", body: b}
}

func apiError(status int, message, docs string) reply {
	return jsonReply(status, map[string]any{"message": message, "documentation_url": docs, "status": strconv.Itoa(status)})
}

func page(status int, message string) reply {
	b := fmt.Sprintf("<!DOCTYPE html><html><head><title>GitHub</title></head><body><h1>%s</h1><p>%s</p></body></html>",
		http.StatusText(status), html.EscapeString(message))
	return reply{status: status, contentType: "text/html; charset=utf-8", body: []byte(b)}
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if fake.RequestHost(r) != "api.github.com" && (r.URL.Path == "/login/oauth/authorize" || r.URL.Path == ControlPath) {
		defer fake.Direct(f.act, nil)()
	}
	f.act.Begin()
	defer f.act.End()
	raw, _ := io.ReadAll(r.Body)
	call := record.Call{Service: "github", Kind: record.Request, Method: r.Method, Path: r.URL.Path}
	if r.URL.RawQuery != "" {
		call.Query = redact(record.Form(r.URL.Query()))
	}
	if len(raw) > 0 {
		call.Request = redact(record.Body(r.Header.Get("Content-Type"), raw))
	}
	f.mu.Lock()
	var rep reply
	host := fake.RequestHost(r)
	switch path := r.URL.Path; {
	case host == "github.com" && path != "/login/oauth/authorize" && path != "/login/oauth/access_token":
		rep = page(http.StatusNotFound, "doppel's fake GitHub serves only /login/oauth/authorize and /login/oauth/access_token on github.com; the API is on api.github.com")
	case host == "api.github.com":
		rep = f.api(r)
	case path == "/login/oauth/authorize":
		rep = f.authorize(r)
	case path == "/login/oauth/access_token":
		rep = f.accessToken(r, raw)
	case path == ControlPath:
		rep = f.control(r, raw)
	default:
		rep = f.api(r)
	}
	f.mu.Unlock()
	for k, v := range rep.header {
		w.Header()[http.CanonicalHeaderKey(k)] = v
	}
	call.Status = rep.status
	if rep.location != "" {
		w.Header().Set("Location", rep.location)
		w.WriteHeader(rep.status)
		call.Response = map[string]any{"location": rep.location}
	} else {
		w.Header().Set("Content-Type", rep.contentType)
		w.WriteHeader(rep.status)
		w.Write(rep.body)
		call.Response = record.Body(rep.contentType, rep.body)
	}
	if rep.stray {
		f.rec.AddStray(call)
	} else {
		f.rec.Add(call)
	}
}

func redact(v any) any {
	if m, ok := v.(map[string]any); ok {
		if _, ok := m["client_secret"]; ok {
			m["client_secret"] = "[redacted]"
		}
	}
	return v
}

func (f *Fake) newID(kind string) int {
	f.data.Counters[kind]++
	return f.data.Counters[kind]
}

func (f *Fake) client(id string) (*Client, bool) {
	for i := range f.cfg.Clients {
		if f.cfg.Clients[i].ClientID == id {
			return &f.cfg.Clients[i], true
		}
	}
	return nil, len(f.cfg.Clients) == 0
}

func (f *Fake) user(login string) *User {
	for i := range f.cfg.Users {
		if strings.EqualFold(f.cfg.Users[i].Login, login) {
			return &f.cfg.Users[i]
		}
	}
	return nil
}

func redirectAllowed(registered []string, uri string) bool {
	if len(registered) == 0 {
		return true
	}
	u, err := url.Parse(uri)
	if err != nil {
		return false
	}
	for _, reg := range registered {
		ru, err := url.Parse(reg)
		if err != nil {
			continue
		}
		under := func(path, base string) bool {
			return path == base || strings.HasPrefix(path, strings.TrimSuffix(base, "/")+"/")
		}
		if strings.HasPrefix(reg, "/") {
			for p := u.Path; ; {
				if under(p, ru.Path) {
					return true
				}
				i := strings.Index(strings.TrimPrefix(p, "/"), "/")
				if i < 0 {
					break
				}
				p = p[i+1:]
			}
			continue
		}
		if ru.Scheme == u.Scheme && ru.Host == u.Host && under(u.Path, ru.Path) {
			return true
		}
	}
	return false
}

func withQuery(uri string, params url.Values) string {
	u, err := url.Parse(uri)
	if err != nil {
		return uri
	}
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func scopes(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' }) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func (f *Fake) authorize(r *http.Request) reply {
	if r.Method != http.MethodGet {
		return page(404, fmt.Sprintf("doppel's fake GitHub answers GET %s only", r.URL.Path))
	}
	q := r.URL.Query()
	clientID := q.Get("client_id")
	cl, ok := f.client(clientID)
	if clientID == "" || !ok {
		return page(404, "No OAuth app has this client_id.")
	}
	redirect := q.Get("redirect_uri")
	var registered []string
	if cl != nil {
		registered = cl.RedirectURIs
	}
	fail := func(target, code, description, anchor string) reply {
		params := url.Values{"error": {code}, "error_description": {description}, "error_uri": {docsAuthErr + "/#" + anchor}}
		if s := q.Get("state"); s != "" {
			params.Set("state", s)
		}
		return reply{status: http.StatusFound, location: withQuery(target, params)}
	}
	if redirect == "" {
		if len(registered) == 0 || strings.HasPrefix(registered[0], "/") {
			return page(400, "doppel's fake GitHub needs a redirect_uri, or a client in fakes.github.clients with an absolute callback URL.")
		}
		redirect = registered[0]
	} else if !redirectAllowed(registered, redirect) {
		if strings.HasPrefix(registered[0], "/") {
			return page(400, "The redirect_uri is not associated with this application.")
		}
		return fail(registered[0], "redirect_uri_mismatch", "The redirect_uri MUST match the registered callback URL for this application.", "redirect-uri-mismatch")
	}
	challenge, method := q.Get("code_challenge"), q.Get("code_challenge_method")
	if challenge != "" && method != "S256" {
		return fail(redirect, "invalid_request", fmt.Sprintf("doppel's fake GitHub supports code_challenge_method=S256 only, as GitHub does (got %q).", method), "invalid-request")
	}
	if n := f.data.Next; n != nil && n.Error != "" {
		f.data.Next = nil
		return fail(redirect, n.Error, "The user has denied your application access.", "access-denied")
	}
	u := &f.cfg.Users[0]
	if login := q.Get("login"); login != "" {
		if u = f.user(login); u == nil {
			return page(400, fmt.Sprintf("doppel's fake GitHub has no user with login %q (fakes.github.users).", login))
		}
	} else if n := f.data.Next; n != nil && n.User != "" {
		u = f.user(n.User)
	}
	f.data.Next = nil
	code := fmt.Sprintf("doppel%014d", f.newID("code"))
	f.data.Codes[code] = &grant{ClientID: clientID, Login: u.Login, Scopes: scopes(q.Get("scope")), RedirectURI: q.Get("redirect_uri"), Challenge: challenge}
	params := url.Values{"code": {code}}
	if s := q.Get("state"); s != "" {
		params.Set("state", s)
	}
	return reply{status: http.StatusFound, location: withQuery(redirect, params)}
}

func tokenParams(r *http.Request, raw []byte) url.Values {
	p := r.URL.Query()
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media == "application/json" {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			for k, v := range m {
				p.Set(k, fmt.Sprint(v))
			}
		}
	} else if body, err := url.ParseQuery(string(raw)); err == nil {
		for k, v := range body {
			p[k] = v
		}
	}
	if id, secret, ok := r.BasicAuth(); ok && p.Get("client_id") == "" {
		p.Set("client_id", id)
		p.Set("client_secret", secret)
	}
	return p
}

func tokenReply(r *http.Request, fields [][2]string) reply {
	accept := r.Header.Get("Accept")
	switch {
	case strings.Contains(accept, "application/json"):
		m := map[string]string{}
		for _, kv := range fields {
			m[kv[0]] = kv[1]
		}
		return jsonReply(200, m)
	case strings.Contains(accept, "application/xml"):
		var b bytes.Buffer
		b.WriteString("<OAuth>")
		for _, kv := range fields {
			b.WriteString("<" + kv[0] + ">")
			xml.EscapeText(&b, []byte(kv[1]))
			b.WriteString("</" + kv[0] + ">")
		}
		b.WriteString("</OAuth>")
		return reply{status: 200, contentType: "application/xml; charset=utf-8", body: b.Bytes()}
	}
	v := url.Values{}
	for _, kv := range fields {
		v.Set(kv[0], kv[1])
	}
	return reply{status: 200, contentType: "application/x-www-form-urlencoded; charset=utf-8", body: []byte(v.Encode())}
}

func tokenError(r *http.Request, code, description, anchor string) reply {
	return tokenReply(r, [][2]string{{"error", code}, {"error_description", description}, {"error_uri", docsTokenErr + "/#" + anchor}})
}

func (f *Fake) accessToken(r *http.Request, raw []byte) reply {
	if r.Method != http.MethodPost {
		return page(404, fmt.Sprintf("doppel's fake GitHub answers POST %s only", r.URL.Path))
	}
	p := tokenParams(r, raw)
	if p.Get("client_id") == "" && p.Get("code") == "" {
		rep := page(404, "Not Found")
		rep.stray = true
		return rep
	}
	if gt := p.Get("grant_type"); gt != "" && gt != "authorization_code" {
		return tokenError(r, "unsupported_grant_type", fmt.Sprintf("doppel's fake GitHub issues non-expiring OAuth app tokens through the web flow only and does not support grant_type=%s.", gt), "unsupported-grant-type")
	}
	cl, ok := f.client(p.Get("client_id"))
	if p.Get("client_id") == "" || !ok || (cl != nil && cl.ClientSecret != p.Get("client_secret")) || (cl == nil && p.Get("client_secret") == "") {
		return tokenError(r, "incorrect_client_credentials", "The client_id and/or client_secret passed are incorrect.", "incorrect-client-credentials")
	}
	g := f.data.Codes[p.Get("code")]
	if g == nil || g.Used || g.ClientID != p.Get("client_id") {
		return tokenError(r, "bad_verification_code", "The code passed is incorrect or expired.", "bad-verification-code")
	}
	if ru := p.Get("redirect_uri"); ru != "" && g.RedirectURI != "" && ru != g.RedirectURI {
		return tokenError(r, "redirect_uri_mismatch", "The redirect_uri MUST match the registered callback URL for this application.", "redirect-uri-mismatch")
	}
	if g.Challenge != "" {
		sum := sha256.Sum256([]byte(p.Get("code_verifier")))
		if p.Get("code_verifier") == "" || base64.RawURLEncoding.EncodeToString(sum[:]) != g.Challenge {
			return tokenError(r, "bad_verification_code", "The code_verifier does not match the code_challenge.", "bad-verification-code")
		}
	}
	g.Used = true
	token := fmt.Sprintf("gho_doppel%030d", f.newID("token"))
	f.data.Tokens[token] = &grant{ClientID: g.ClientID, Login: g.Login, Scopes: g.Scopes}
	return tokenReply(r, [][2]string{{"access_token", token}, {"scope", strings.Join(g.Scopes, ",")}, {"token_type", "bearer"}})
}

func (f *Fake) control(r *http.Request, raw []byte) reply {
	if r.Method != http.MethodPost {
		return apiError(405, fmt.Sprintf("doppel's fake GitHub answers POST %s only", ControlPath), docsREST)
	}
	var n next
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&n); err != nil {
		return apiError(400, `Problems parsing JSON: send {"user": "<login>"} or {"error": "access_denied"}`, docsREST)
	}
	if (n.User == "") == (n.Error == "") {
		return apiError(400, `Send one of user or error.`, docsREST)
	}
	if n.User != "" && f.user(n.User) == nil {
		return apiError(422, fmt.Sprintf("doppel's fake GitHub has no user with login %q (fakes.github.users).", n.User), docsREST)
	}
	if n.Error != "" && n.Error != "access_denied" {
		return apiError(422, fmt.Sprintf("doppel's fake GitHub can make a sign-in fail with access_denied only (got %q).", n.Error), docsREST)
	}
	f.data.Next = &n
	return jsonReply(200, map[string]any{"next": n})
}

var (
	emailScopes = []string{"user", "user:email"}
	orgScopes   = []string{"admin:org", "read:org", "user", "write:org"}
	teamScopes  = []string{"admin:org", "read:org", "repo", "user", "write:org"}
)

func hasAny(have, want []string) bool {
	for _, w := range want {
		if slices.Contains(have, w) {
			return true
		}
	}
	return false
}

func (f *Fake) api(r *http.Request) reply {
	path, prefix := r.URL.Path, ""
	if path == "/api/v3" || strings.HasPrefix(path, "/api/v3/") {
		path, prefix = strings.TrimPrefix(path, "/api/v3"), "/api/v3"
	}
	known := path == "/user" || path == "/user/emails" || path == "/user/orgs" || path == "/user/teams"
	auth := r.Header.Get("Authorization")
	token := ""
	if s, ok := strings.CutPrefix(auth, "token "); ok {
		token = s
	} else if s, ok := strings.CutPrefix(auth, "Bearer "); ok {
		token = s
	} else if _, pw, ok := r.BasicAuth(); ok {
		token = pw
	}
	if token == "" {
		rep := apiError(401, "Requires authentication", docsREST+"/users/users#get-the-authenticated-user")
		if !known {
			rep = apiError(404, "Not Found", docsREST)
		}
		rep.stray = true
		return rep
	}
	if !known || r.Method != http.MethodGet {
		return apiError(404, fmt.Sprintf("doppel's fake GitHub does not support %s %s", r.Method, r.URL.Path), docsREST)
	}
	g := f.data.Tokens[strings.TrimSpace(token)]
	var u *User
	if g != nil {
		u = f.user(g.Login)
	}
	if u == nil {
		return apiError(401, "Bad credentials", docsREST)
	}
	api := f.baseURL() + prefix
	var accepted []string
	var rep reply
	switch path {
	case "/user":
		rep = jsonReply(200, f.userObject(u, api, slices.Contains(g.Scopes, "user")))
	case "/user/emails":
		accepted = emailScopes
		if !hasAny(g.Scopes, emailScopes) {
			rep = apiError(404, "Not Found", docsREST+"/users/emails#list-email-addresses-for-the-authenticated-user")
			break
		}
		var list []any
		for _, e := range u.Emails {
			var vis any
			if e.Visibility != "" {
				vis = e.Visibility
			}
			list = append(list, map[string]any{"email": e.Email, "primary": e.Primary, "verified": e.Verified, "visibility": vis})
		}
		rep = f.paged(r, api+path, list)
	case "/user/orgs":
		accepted = orgScopes
		private := hasAny(g.Scopes, orgScopes)
		var list []any
		for _, o := range u.Orgs {
			if o.Private && !private {
				continue
			}
			list = append(list, f.orgObject(o, api, false))
		}
		rep = f.paged(r, api+path, list)
	case "/user/teams":
		accepted = teamScopes
		if !hasAny(g.Scopes, teamScopes) {
			rep = apiError(404, "Not Found", docsREST+"/teams/teams#list-teams-for-the-authenticated-user")
			break
		}
		var list []any
		for _, t := range u.Teams {
			list = append(list, f.teamObject(u, t, api))
		}
		rep = f.paged(r, api+path, list)
	}
	if rep.header == nil {
		rep.header = http.Header{}
	}
	h := rep.header
	h.Set("X-GitHub-Media-Type", "github.v3; format=json")
	if v := r.Header.Get("X-GitHub-Api-Version"); v != "" {
		h.Set("X-GitHub-Api-Version-Selected", v)
	}
	h.Set("X-OAuth-Scopes", strings.Join(g.Scopes, ", "))
	h.Set("X-Accepted-OAuth-Scopes", strings.Join(accepted, ", "))
	h.Set("X-OAuth-Client-Id", g.ClientID)
	h.Set("X-RateLimit-Limit", "5000")
	h.Set("X-RateLimit-Remaining", "4999")
	h.Set("X-RateLimit-Reset", strconv.FormatInt(f.clock().Add(time.Hour).Unix(), 10))
	h.Set("X-RateLimit-Used", "1")
	h.Set("X-RateLimit-Resource", "core")
	h.Set("X-GitHub-Request-Id", "0000:DOPPEL")
	return rep
}

func (f *Fake) paged(r *http.Request, self string, list []any) reply {
	q := r.URL.Query()
	per, err := strconv.Atoi(q.Get("per_page"))
	if err != nil || per < 1 {
		per = 30
	}
	per = min(per, 100)
	pg, err := strconv.Atoi(q.Get("page"))
	if err != nil || pg < 1 {
		pg = 1
	}
	last := max(1, (len(list)+per-1)/per)
	from, to := min((pg-1)*per, len(list)), min(pg*per, len(list))
	items := list[from:to]
	if items == nil {
		items = []any{}
	}
	rep := jsonReply(200, items)
	link := func(n int, rel string) string {
		v := url.Values{}
		for k, x := range q {
			v[k] = x
		}
		v.Set("page", strconv.Itoa(n))
		v.Set("per_page", strconv.Itoa(per))
		return fmt.Sprintf(`<%s?%s>; rel="%s"`, self, v.Encode(), rel)
	}
	var links []string
	if pg > 1 {
		links = append(links, link(pg-1, "prev"))
	}
	if pg < last {
		links = append(links, link(pg+1, "next"), link(last, "last"))
	}
	if pg > 1 {
		links = append(links, link(1, "first"))
	}
	if len(links) > 0 {
		rep.header = http.Header{"Link": {strings.Join(links, ", ")}}
	}
	return rep
}

func nodeID(typ string, id int64) string {
	return base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "0%d:%s%d", len(typ), typ, id))
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (f *Fake) stamp() string { return f.clock().UTC().Format(time.RFC3339) }

func (f *Fake) userObject(u *User, api string, private bool) map[string]any {
	l := api + "/users/" + u.Login
	o := map[string]any{
		"login": u.Login, "id": u.ID, "node_id": nodeID("User", u.ID),
		"avatar_url":  fmt.Sprintf("https://avatars.githubusercontent.com/u/%d?v=4", u.ID),
		"gravatar_id": "", "url": l, "html_url": f.baseURL() + "/" + u.Login,
		"followers_url": l + "/followers", "following_url": l + "/following{/other_user}",
		"gists_url": l + "/gists{/gist_id}", "starred_url": l + "/starred{/owner}{/repo}",
		"subscriptions_url": l + "/subscriptions", "organizations_url": l + "/orgs",
		"repos_url": l + "/repos", "events_url": l + "/events{/privacy}",
		"received_events_url": l + "/received_events", "type": "User", "user_view_type": "public",
		"site_admin": false, "name": nullable(u.Name), "company": nil, "blog": "", "location": nil,
		"email": nullable(u.Email), "hireable": nil, "bio": nil, "twitter_username": nil,
		"notification_email": nullable(u.Email),
		"public_repos":       0, "public_gists": 0, "followers": 0, "following": 0,
		"created_at": f.stamp(), "updated_at": f.stamp(),
	}
	if private {
		o["user_view_type"] = "private"
		o["private_gists"], o["total_private_repos"], o["owned_private_repos"] = 0, 0, 0
		o["disk_usage"], o["collaborators"], o["two_factor_authentication"] = 0, 0, false
		o["plan"] = map[string]any{"name": "free", "space": 976562499, "collaborators": 0, "private_repos": 10000}
	}
	for k, v := range u.Fields {
		o[k] = v
	}
	return o
}

func (f *Fake) orgObject(o Org, api string, full bool) map[string]any {
	l := api + "/orgs/" + o.Login
	obj := map[string]any{
		"login": o.Login, "id": o.ID, "node_id": nodeID("Organization", o.ID), "url": l,
		"repos_url": l + "/repos", "events_url": l + "/events", "hooks_url": l + "/hooks",
		"issues_url": l + "/issues", "members_url": l + "/members{/member}",
		"public_members_url": l + "/public_members{/member}",
		"avatar_url":         fmt.Sprintf("https://avatars.githubusercontent.com/u/%d?v=4", o.ID),
		"description":        nullable(o.Description),
	}
	if full {
		obj["name"], obj["company"], obj["blog"], obj["location"], obj["email"] = nil, nil, "", nil, nil
		obj["twitter_username"], obj["is_verified"] = nil, false
		obj["has_organization_projects"], obj["has_repository_projects"] = true, true
		obj["public_repos"], obj["public_gists"], obj["followers"], obj["following"] = 0, 0, 0, 0
		obj["html_url"] = f.baseURL() + "/" + o.Login
		obj["created_at"], obj["updated_at"], obj["archived_at"] = f.stamp(), f.stamp(), nil
		obj["type"] = "Organization"
	}
	return obj
}

func (f *Fake) teamObject(u *User, t Team, api string) map[string]any {
	var org Org
	for _, o := range u.Orgs {
		if o.Login == t.Org {
			org = o
		}
	}
	l := fmt.Sprintf("%s/organizations/%d/team/%d", api, org.ID, t.ID)
	return map[string]any{
		"id": t.ID, "node_id": nodeID("Team", t.ID), "url": l,
		"html_url": f.baseURL() + "/orgs/" + t.Org + "/teams/" + t.Slug,
		"name":     t.Name, "slug": t.Slug, "description": nullable(t.Description), "privacy": t.Privacy,
		"notification_setting": "notifications_enabled", "permission": t.Permission,
		"members_url": l + "/members{/member}", "repositories_url": l + "/repos", "parent": nil,
		"members_count": 1, "repos_count": 0, "created_at": f.stamp(), "updated_at": f.stamp(),
		"organization": f.orgObject(org, api, true),
	}
}
