package webpush

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhooks"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const StableURL = "http://doppel-fake-webpush"

const (
	SubscribePath = "/_doppel/subscriptions"
	ExpirePath    = "/_doppel/subscriptions/expire"
	ThrottlePath  = "/_doppel/throttle"
	PushPrefix    = "/push/"
	MessagePrefix = "/m/"
)

const MaxBody = 4096

type Fake struct {
	mu    sync.Mutex
	file  string
	data  data
	clock func() time.Time
	rec   *record.Recorder
	act   *record.Activity
	base  string
}

type data struct {
	Subscriptions int                      `json:"subscriptions"`
	Messages      int                      `json:"messages"`
	Subs          map[string]*subscription `json:"subs"`
	Throttle      *throttle                `json:"throttle,omitempty"`
}

type subscription struct {
	N                    int    `json:"n"`
	State                string `json:"state"`
	ApplicationServerKey string `json:"application_server_key,omitempty"`
}

type throttle struct {
	Count      int `json:"count"`
	RetryAfter int `json:"retry_after"`
}

func New(file string, clock func() time.Time, rec *record.Recorder, act *record.Activity) (*Fake, error) {
	f := &Fake{file: file, clock: clock, rec: rec, act: act, base: StableURL, data: data{Subs: map[string]*subscription{}}}
	if b, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(b, &f.data); err != nil {
			return nil, fmt.Errorf("webpush fake state: %w", err)
		}
		if f.data.Subs == nil {
			f.data.Subs = map[string]*subscription{}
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
	status int
	header http.Header
	body   []byte
	stray  bool
	push   map[string]any
}

func pushError(status, errno int, message string) reply {
	b, _ := json.Marshal(map[string]any{
		"code": status, "errno": errno, "error": http.StatusText(status),
		"message": message + " (doppel's fake Web Push service)",
	})
	return reply{status: status, body: b}
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/_doppel/") {
		defer fake.Direct(f.act, nil)()
	}
	f.act.Begin()
	defer f.act.End()
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	f.mu.Lock()
	rep := f.route(r, raw)
	f.mu.Unlock()

	for k, v := range rep.header {
		w.Header()[k] = v
	}
	if len(rep.body) > 0 {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(rep.status)
	w.Write(rep.body)

	call := record.Call{Service: "webpush", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Status: rep.status,
		Response: record.Body("application/json", rep.body)}
	if r.URL.RawQuery != "" {
		call.Query = record.Form(r.URL.Query())
	}
	if rep.push != nil {
		call.Request = rep.push
	} else if len(raw) > 0 {
		call.Request = webhooks.RecordBody(r.Header.Get("Content-Type"), raw)
	}
	for _, h := range []string{"Location", "Retry-After", "Ttl"} {
		if v := rep.header.Get(h); v != "" {
			if call.Headers == nil {
				call.Headers = map[string]any{}
			}
			call.Headers[strings.ToLower(h)] = v
		}
	}
	if rep.stray {
		f.rec.AddStray(call)
	} else {
		f.rec.Add(call)
	}
}

func (f *Fake) route(r *http.Request, raw []byte) reply {
	path := r.URL.Path
	switch {
	case path == SubscribePath:
		if r.Method != http.MethodPost {
			return methodNotAllowed()
		}
		return f.subscribe(raw)
	case path == ExpirePath:
		if r.Method != http.MethodPost {
			return methodNotAllowed()
		}
		return f.expire(raw)
	case path == ThrottlePath:
		if r.Method != http.MethodPost {
			return methodNotAllowed()
		}
		return f.setThrottle(raw)
	case strings.HasPrefix(path, PushPrefix):
		id := strings.TrimPrefix(path, PushPrefix)
		rep := f.push(r, raw, id)
		if rep.push == nil {
			rep.push = f.refused(r, id, raw)
		}
		return rep
	case strings.HasPrefix(path, MessagePrefix):
		rep := pushError(http.StatusNotImplemented, 999, fmt.Sprintf("%s %s: push message receipts and deletion are not implemented", r.Method, path))
		return rep
	}
	rep := pushError(http.StatusNotFound, 102, fmt.Sprintf("%s %s is not a push endpoint", r.Method, path))
	rep.stray = true
	return rep
}

func methodNotAllowed() reply {
	rep := pushError(http.StatusMethodNotAllowed, 999, "use POST")
	rep.header = http.Header{"Allow": {"POST"}}
	return rep
}

func jsonReply(status int, v any) reply {
	b, _ := json.Marshal(v)
	return reply{status: status, body: b}
}

func decodeStrict(raw []byte, v any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func (f *Fake) subID(n int) string { return fmt.Sprintf("sub_doppel%014d", n) }

func (f *Fake) endpoint(id string) string { return f.base + PushPrefix + id }

func (f *Fake) subscriptionJSON(id string, s *subscription) map[string]any {
	priv, auth := subscriptionKeys(s.N)
	return map[string]any{
		"endpoint":       f.endpoint(id),
		"expirationTime": nil,
		"keys": map[string]string{
			"p256dh": b64.EncodeToString(priv.PublicKey().Bytes()),
			"auth":   b64.EncodeToString(auth),
		},
	}
}

func (f *Fake) subscribe(raw []byte) reply {
	var req struct {
		ApplicationServerKey string `json:"applicationServerKey"`
	}
	if err := decodeStrict(raw, &req); err != nil {
		return pushError(http.StatusBadRequest, 999, fmt.Sprintf(`send {} or {"applicationServerKey": "<VAPID public key, base64url>"}: %v`, err))
	}
	if req.ApplicationServerKey != "" {
		k, err := decodeB64(req.ApplicationServerKey)
		if err == nil {
			_, err = parseP256(k)
		}
		if err != nil {
			return pushError(http.StatusBadRequest, 999, "applicationServerKey is not a base64url uncompressed P-256 public key (InvalidAccessError in a browser)")
		}
		req.ApplicationServerKey = b64.EncodeToString(k)
	}
	f.data.Subscriptions++
	id := f.subID(f.data.Subscriptions)
	s := &subscription{N: f.data.Subscriptions, State: "active", ApplicationServerKey: req.ApplicationServerKey}
	f.data.Subs[id] = s
	return jsonReply(http.StatusCreated, f.subscriptionJSON(id, s))
}

func (f *Fake) lookup(endpoint string) (string, *subscription) {
	id := endpoint
	if i := strings.LastIndex(endpoint, PushPrefix); i >= 0 {
		id = endpoint[i+len(PushPrefix):]
	}
	return id, f.data.Subs[id]
}

func (f *Fake) expire(raw []byte) reply {
	var req struct {
		Endpoint string `json:"endpoint"`
		Reason   string `json:"reason"`
	}
	if err := decodeStrict(raw, &req); err != nil || req.Endpoint == "" {
		return pushError(http.StatusBadRequest, 999, `send {"endpoint": "<the subscription's endpoint>", "reason": "expired" or "unsubscribed"}`)
	}
	if req.Reason == "" {
		req.Reason = "expired"
	}
	if req.Reason != "expired" && req.Reason != "unsubscribed" {
		return pushError(http.StatusBadRequest, 999, fmt.Sprintf("reason %q is not expired or unsubscribed", req.Reason))
	}
	id, s := f.lookup(req.Endpoint)
	if s == nil {
		return pushError(http.StatusNotFound, 102, fmt.Sprintf("no subscription has endpoint %q", req.Endpoint))
	}
	s.State = req.Reason
	return jsonReply(http.StatusOK, map[string]any{"endpoint": f.endpoint(id), "state": s.State})
}

func (f *Fake) setThrottle(raw []byte) reply {
	req := struct {
		Count      int  `json:"count"`
		RetryAfter *int `json:"retry_after"`
	}{Count: 1}
	if err := decodeStrict(raw, &req); err != nil || req.Count < 0 || (req.RetryAfter != nil && *req.RetryAfter < 0) {
		return pushError(http.StatusBadRequest, 999, `send {"count": <pushes to refuse, 1 by default, 0 to stop>, "retry_after": <seconds, 60 by default>}`)
	}
	retry := 60
	if req.RetryAfter != nil {
		retry = *req.RetryAfter
	}
	f.data.Throttle = nil
	if req.Count > 0 {
		f.data.Throttle = &throttle{Count: req.Count, RetryAfter: retry}
	}
	return jsonReply(http.StatusOK, map[string]any{"count": req.Count, "retry_after": retry})
}

var urgencies = map[string]bool{"very-low": true, "low": true, "normal": true, "high": true}

var topicPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func (f *Fake) push(r *http.Request, raw []byte, id string) reply {
	s := f.data.Subs[id]
	if s == nil {
		return pushError(http.StatusNotFound, 102, fmt.Sprintf("no subscription has endpoint %s", f.endpoint(id)))
	}
	if r.Method != http.MethodPost {
		return methodNotAllowed()
	}
	if t := f.data.Throttle; t != nil {
		t.Count--
		if t.Count <= 0 {
			f.data.Throttle = nil
		}
		rep := pushError(http.StatusTooManyRequests, 201, "too many messages; retry after the Retry-After interval")
		rep.header = http.Header{"Retry-After": {strconv.Itoa(t.RetryAfter)}}
		return rep
	}
	switch s.State {
	case "expired":
		return pushError(http.StatusGone, 103, "the subscription has expired; delete it")
	case "unsubscribed":
		return pushError(http.StatusGone, 106, "the user unsubscribed; delete the subscription")
	}

	vapid, rep, ok := f.checkVAPID(r, s)
	if !ok {
		return rep
	}

	ttlHeader := r.Header.Get("TTL")
	if ttlHeader == "" {
		return pushError(http.StatusBadRequest, 111, "the TTL header is required")
	}
	ttl, err := strconv.ParseInt(strings.TrimSpace(ttlHeader), 10, 64)
	if err != nil || ttl < 0 {
		return pushError(http.StatusBadRequest, 112, fmt.Sprintf("TTL %q is not a non-negative number of seconds", ttlHeader))
	}
	if len(r.Header.Values("Urgency")) > 1 {
		return pushError(http.StatusBadRequest, 999, "send one Urgency value (RFC 8030 section 5.3)")
	}
	urgency := r.Header.Get("Urgency")
	if urgency != "" && !urgencies[urgency] {
		return pushError(http.StatusBadRequest, 999, fmt.Sprintf("Urgency %q is not very-low, low, normal or high", urgency))
	}
	topic := r.Header.Get("Topic")
	if topic != "" && !topicPattern.MatchString(topic) {
		return pushError(http.StatusBadRequest, 113, fmt.Sprintf("Topic %q must be at most 32 characters of the base64url alphabet", topic))
	}
	if len(raw) > MaxBody {
		return pushError(http.StatusRequestEntityTooLarge, 104, fmt.Sprintf("the body is %d octets; the limit is %d", len(raw), MaxBody))
	}

	msg := map[string]any{"to": f.endpoint(id), "ttl": ttl}
	if urgency != "" {
		msg["urgency"] = urgency
	} else {
		msg["urgency"] = "normal"
	}
	if topic != "" {
		msg["topic"] = topic
	}
	if vapid != nil {
		msg["vapid"] = vapid
	}
	if len(raw) > 0 && vapid != nil {
		enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
		if dh := senderKey(enc, r.Header.Values("Crypto-Key"), raw); dh != nil && b64.EncodeToString(dh) == vapid["key"] {
			return pushError(http.StatusBadRequest, 110, "the VAPID key k is also the message's key-exchange key; use a fresh ECDH key per message")
		}
	}
	if len(raw) > 0 {
		plain, encoding, rep, ok := decrypt(r, s, raw)
		if !ok {
			return rep
		}
		msg["encoding"] = encoding
		if plain == nil {
			msg["error"] = fmt.Sprint(rep.push["error"])
		} else if v := payload(plain); v != nil {
			msg["payload"] = v
		}
	}

	f.data.Messages++
	loc := fmt.Sprintf("%s%smsg_doppel%014d", f.base, MessagePrefix, f.data.Messages)
	return reply{status: http.StatusCreated, header: http.Header{"Location": {loc}, "Ttl": {strconv.FormatInt(ttl, 10)}}, push: msg}
}

func (f *Fake) refused(r *http.Request, id string, raw []byte) map[string]any {
	out := map[string]any{"to": f.endpoint(id)}
	if len(raw) > 0 {
		out["size"] = len(raw)
		if s := f.data.Subs[id]; s != nil {
			if plain, _, _, ok := decrypt(r, s, raw); ok && plain != nil {
				delete(out, "size")
				if v := payload(plain); v != nil {
					out["payload"] = v
				}
			}
		}
	}
	for _, h := range []string{"TTL", "Urgency", "Topic", "Content-Encoding"} {
		if v := r.Header.Values(h); len(v) > 0 {
			out[strings.ToLower(h)] = strings.Join(v, ", ")
		}
	}
	if ttl, err := strconv.ParseInt(r.Header.Get("TTL"), 10, 64); err == nil && ttl >= 0 && len(r.Header.Values("TTL")) == 1 {
		out["ttl"] = ttl
	}
	return out
}

func (f *Fake) checkVAPID(r *http.Request, s *subscription) (map[string]any, reply, bool) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if auth == "" {
		if s.ApplicationServerKey != "" {
			return nil, pushError(http.StatusUnauthorized, 109, "the subscription is restricted to an applicationServerKey; send VAPID authentication"), false
		}
		return nil, reply{}, true
	}
	scheme, rest, _ := strings.Cut(auth, " ")
	var token, key string
	switch strings.ToLower(scheme) {
	case "vapid":
		params := authParams(rest)
		token, key = params["t"], params["k"]
		if token == "" || key == "" {
			return nil, pushError(http.StatusUnauthorized, 109, "Authorization: vapid needs t=<JWT> and k=<public key>"), false
		}
	case "webpush":
		token = strings.TrimSpace(rest)
		key = cryptoKeyParam(r.Header.Values("Crypto-Key"), "p256ecdsa")
		if key == "" {
			return nil, pushError(http.StatusUnauthorized, 109, "Authorization: WebPush needs Crypto-Key: p256ecdsa=<public key>"), false
		}
	case "key", "bearer":
		return nil, pushError(http.StatusUnauthorized, 109, fmt.Sprintf("Authorization: %s is not Web Push authentication; use VAPID (vapid t=..., k=...)", scheme)), false
	default:
		return nil, pushError(http.StatusUnauthorized, 109, fmt.Sprintf("the Authorization scheme %q is not vapid or WebPush", scheme)), false
	}
	k, err := decodeB64(key)
	if err != nil {
		return nil, pushError(http.StatusUnauthorized, 109, "the VAPID public key is not base64url"), false
	}
	claims, err := verifyVAPID(token, k, f.base, f.clock())
	if err != nil && r.TLS != nil {
		if c, e := verifyVAPID(token, k, "https://"+strings.TrimPrefix(f.base, "http://"), f.clock()); e == nil {
			claims, err = c, nil
		}
	}
	if err != nil {
		return nil, pushError(http.StatusForbidden, 109, err.Error()), false
	}
	kb := b64.EncodeToString(k)
	if s.ApplicationServerKey != "" && s.ApplicationServerKey != kb {
		return nil, pushError(http.StatusForbidden, 109, "the VAPID key is not the applicationServerKey the subscription was created with"), false
	}
	v := map[string]any{"key": kb}
	if claims.Sub != "" {
		v["subject"] = claims.Sub
	}
	return v, reply{}, true
}

func authParams(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		k, v, ok := strings.Cut(part, "=")
		if ok {
			out[strings.ToLower(strings.TrimSpace(k))] = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return out
}

func cryptoKeyParam(values []string, name string) string {
	for _, v := range values {
		for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ';' || r == ',' }) {
			k, val, ok := strings.Cut(strings.TrimSpace(part), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), name) {
				return strings.Trim(strings.TrimSpace(val), `"`)
			}
		}
	}
	return ""
}

func decrypt(r *http.Request, s *subscription, raw []byte) ([]byte, string, reply, bool) {
	priv, auth := subscriptionKeys(s.N)
	encoding := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	var plain []byte
	var err error
	switch encoding {
	case "aes128gcm":
		plain, err = decryptAES128GCM(priv, auth, raw)
	case "aesgcm":
		salt := cryptoKeyParam(r.Header.Values("Encryption"), "salt")
		dh := cryptoKeyParam(r.Header.Values("Crypto-Key"), "dh")
		if salt == "" || dh == "" {
			return nil, "", pushError(http.StatusBadRequest, 101, "Content-Encoding: aesgcm needs Encryption: salt=... and Crypto-Key: dh=..."), false
		}
		rs := 4096
		if v := cryptoKeyParam(r.Header.Values("Encryption"), "rs"); v != "" {
			if rs, err = strconv.Atoi(v); err != nil {
				return nil, "", pushError(http.StatusBadRequest, 110, fmt.Sprintf("Encryption rs %q is not a number", v)), false
			}
		}
		var saltB, dhB []byte
		if saltB, err = decodeB64(salt); err != nil {
			return nil, "", pushError(http.StatusBadRequest, 110, "Encryption salt is not base64url"), false
		}
		if dhB, err = decodeB64(dh); err != nil {
			return nil, "", pushError(http.StatusBadRequest, 110, "Crypto-Key dh is not base64url"), false
		}
		plain, err = decryptAESGCM(priv, auth, saltB, dhB, rs, raw)
	case "":
		return nil, "", pushError(http.StatusBadRequest, 111, "a message with a body needs Content-Encoding: aes128gcm (RFC 8291)"), false
	default:
		return nil, "", pushError(http.StatusBadRequest, 110, fmt.Sprintf("Content-Encoding %q is not aes128gcm or aesgcm", encoding)), false
	}
	if err != nil {
		return nil, encoding, reply{push: map[string]any{"error": err.Error()}}, true
	}
	return plain, encoding, reply{}, true
}

func payload(plain []byte) any {
	if len(plain) == 0 {
		return nil
	}
	if t := bytes.TrimSpace(plain); len(t) > 0 && json.Valid(t) {
		if v := record.Body("application/json", t); v != nil {
			return v
		}
	}
	if utf8.Valid(plain) {
		return string(plain)
	}
	sum := sha256.Sum256(plain)
	return map[string]any{"size": len(plain), "sha256": hex.EncodeToString(sum[:])}
}
