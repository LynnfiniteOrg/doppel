package upstash

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/webhook"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const (
	service         = "upstash"
	stateName       = "state.json"
	defaultDatabase = "default"
	bodyLimit       = 64 << 20
	recordLimit     = 4096
)

const (
	RedisToken              = "doppel-upstash-redis-token"
	QStashToken             = "doppel-upstash-qstash-token"
	QStashCurrentSigningKey = "sig_doppelCurrentSigningKey00000000000001"
	QStashNextSigningKey    = "sig_doppelNextSigningKey000000000000000002"
	controlPrefix           = "/_doppel/"
	controlExpirePath       = "/_doppel/redis/expire"
	controlSchedulePrefix   = "/_doppel/qstash/schedules/"
)

type Fake struct {
	mu    sync.Mutex
	dir   string
	clock func() time.Time
	rec   *record.Recorder
	act   *record.Activity
	hooks *webhook.Queue
	dbs   map[string]*database
	q     *qstashData

	appMu   sync.Mutex
	appBase string
	client  *http.Client
}

type state struct {
	dbs map[string]*database
	q   *qstashData
}

type savedState struct {
	Databases map[string]savedDB `json:"databases"`
	QStash    *qstashData        `json:"qstash"`
}

type savedDB struct {
	Keys    []savedKey `json:"keys"`
	Scripts []string   `json:"scripts,omitempty"`
}

func loadState(file string) (state, error) {
	st := state{dbs: map[string]*database{}, q: newQStashData()}
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	var saved savedState
	if err := json.Unmarshal(b, &saved); err != nil {
		return st, fmt.Errorf("upstash fake state: %w", err)
	}
	for name, sdb := range saved.Databases {
		db, err := loadDatabase(sdb.Keys)
		if err != nil {
			return st, err
		}
		for _, sha := range sdb.Scripts {
			db.scripts[sha] = true
		}
		st.dbs[name] = db
	}
	if saved.QStash != nil {
		st.q = saved.QStash
		st.q.init()
	}
	return st, nil
}

func New(dir string, clock func() time.Time, rec *record.Recorder, act *record.Activity, hooks *webhook.Queue) (*Fake, error) {
	st, err := loadState(filepath.Join(dir, stateName))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Fake{dir: dir, clock: clock, rec: rec, act: act, hooks: hooks, dbs: st.dbs, q: st.q,
		client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (f *Fake) now() int64 { return f.clock().UnixMilli() }

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	saved := savedState{Databases: map[string]savedDB{}, QStash: f.q}
	for name, db := range f.dbs {
		keys := saveDatabase(db, f.now())
		var shas []string
		for sha := range db.scripts {
			shas = append(shas, sha)
		}
		slices.Sort(shas)
		if len(keys) == 0 && len(shas) == 0 {
			continue
		}
		saved.Databases[name] = savedDB{Keys: keys, Scripts: shas}
	}
	b, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(f.dir, stateName), append(b, '\n'), 0o644); err != nil {
		return err
	}
	live := map[string]*database{}
	for name, db := range f.dbs {
		d := newDatabase()
		for _, k := range db.sortedKeys(f.now()) {
			d.keys[k] = db.keys[k]
		}
		live[name] = d
	}
	return writeBlobs(f.dir, live)
}

func (f *Fake) SetApp(base string, transport http.RoundTripper) {
	f.appMu.Lock()
	f.appBase = strings.TrimSuffix(base, "/")
	f.client.Transport = transport
	f.appMu.Unlock()
}

type reply struct {
	status      int
	body        []byte
	contentType string
	header      http.Header
	path        string
	query       any
	request     any
	response    any
	headers     map[string]any
	stray       bool
}

func jsonReply(status int, v any) reply {
	b, _ := json.Marshal(v)
	return reply{status: status, body: b, contentType: "application/json"}
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	control := strings.HasPrefix(r.URL.Path, controlPrefix) && !isRealHost(fake.RequestHost(r))
	if control {
		defer fake.Direct(f.act, f.hooks)()
	}
	f.act.Begin()
	defer f.act.End()
	recorded := make(chan struct{})
	defer close(recorded)
	raw, _ := io.ReadAll(io.LimitReader(r.Body, bodyLimit))
	host := fake.RequestHost(r)
	var rep reply
	f.mu.Lock()
	switch {
	case control:
		rep = f.control(r, raw, recorded)
	case isQStashHost(host) || (!isRealHost(host) && strings.HasPrefix(r.URL.Path, "/v2/")):
		rep = f.qstash(r, raw, recorded)
	default:
		rep = f.redis(r, raw, host)
	}
	f.mu.Unlock()
	for k, v := range rep.header {
		w.Header()[k] = v
	}
	if rep.contentType != "" {
		w.Header().Set("Content-Type", rep.contentType)
	}
	w.WriteHeader(rep.status)
	if r.Method != http.MethodHead {
		w.Write(rep.body)
	}
	call := record.Call{Service: service, Kind: record.Request, Method: r.Method, Path: r.URL.Path, Query: rep.query, Status: rep.status,
		Request: rep.request, Response: rep.response, Headers: rep.headers}
	if rep.path != "" {
		call.Path = rep.path
	}
	if call.Response == nil && len(rep.body) > 0 {
		call.Response = record.Body(rep.contentType, rep.body)
	}
	if rep.stray {
		f.rec.AddStray(call)
	} else {
		f.rec.Add(call)
	}
}

func isRealHost(host string) bool { return strings.HasSuffix(host, ".upstash.io") }

func isQStashHost(host string) bool { return isRealHost(host) && strings.HasPrefix(host, "qstash") }

func bearer(r *http.Request) string {
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && strings.TrimSpace(t) != "" {
		return strings.TrimSpace(t)
	}
	return r.URL.Query().Get("_token")
}

func (f *Fake) database(name string) *database {
	db := f.dbs[name]
	if db == nil {
		db = newDatabase()
		f.dbs[name] = db
	}
	return db
}

func (f *Fake) redis(r *http.Request, raw []byte, host string) reply {
	if bearer(r) == "" {
		rep := jsonReply(401, map[string]string{"error": "Unauthorized"})
		rep.stray = true
		return rep
	}
	switch r.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodHead:
	default:
		return jsonReply(405, map[string]string{"error": "Method not allowed"})
	}
	if format := r.Header.Get("Upstash-Response-Format"); format != "" && !strings.EqualFold(format, "json") {
		return jsonReply(400, map[string]string{"error": "ERR doppel's fake Upstash answers only Upstash-Response-Format: json, not " + format})
	}
	b64 := strings.EqualFold(r.Header.Get("Upstash-Encoding"), "base64")
	name := defaultDatabase
	if isRealHost(host) {
		name = host
	}
	c := &cmdCtx{f: f, db: f.database(name), now: f.now()}
	switch r.URL.Path {
	case "/pipeline", "/multi-exec":
		var cmds [][]any
		if err := decodeJSON(raw, &cmds); err != nil || len(cmds) == 0 {
			return jsonReply(400, map[string]string{"error": "ERR " + r.URL.Path[1:] + " takes a JSON array of commands, each an array"})
		}
		all := make([][]string, len(cmds))
		recordedReq := make([]any, len(cmds))
		for i, cmd := range cmds {
			args, err := argStrings(cmd)
			if err != nil {
				return jsonReply(400, map[string]string{"error": err.msg})
			}
			all[i] = args
			for j, arg := range args {
				if _, ok := cmd[j].(string); !ok || len(arg) > recordLimit {
					cmd[j] = recordString(arg)
				}
			}
			recordedReq[i] = cmd
		}
		if r.URL.Path == "/multi-exec" {
			for _, args := range all {
				if err := check(args); err != nil {
					msg := "EXECABORT Transaction discarded because of previous errors."
					rep := jsonReply(400, map[string]string{"error": msg})
					rep.request, rep.response = recordedReq, map[string]any{"error": msg}
					return rep
				}
			}
		}
		out := make([]any, len(all))
		recordedResp := make([]any, len(all))
		for i, args := range all {
			out[i], recordedResp[i] = result(c.exec(args), b64)
		}
		rep := jsonReply(200, out)
		rep.request, rep.response = recordedReq, recordedResp
		return rep
	}
	var args []string
	if r.URL.Path == "/" || r.URL.Path == "" {
		var cmd []any
		if len(raw) == 0 || decodeJSON(raw, &cmd) != nil {
			return jsonReply(400, map[string]string{"error": "ERR a command is a JSON array POSTed to /, or a path such as /get/key"})
		}
		var err *redisError
		if args, err = argStrings(cmd); err != nil {
			return jsonReply(400, map[string]string{"error": err.msg})
		}
	} else {
		var err error
		if args, err = pathArgs(r, raw); err != nil {
			return jsonReply(400, map[string]string{"error": "ERR " + err.Error()})
		}
	}
	body, recordedResp := result(c.exec(args), b64)
	status := 200
	if _, failed := recordedResp["error"]; failed {
		status = 400
	}
	rep := jsonReply(status, body)
	rep.path, rep.request, rep.response = "/", recordArgs(args), recordedResp
	return rep
}

func argStrings(cmd []any) ([]string, *redisError) {
	if len(cmd) == 0 {
		return nil, rerr("ERR empty command")
	}
	args := make([]string, len(cmd))
	for i, v := range cmd {
		switch v := v.(type) {
		case string:
			args[i] = v
		case json.Number:
			args[i] = v.String()
		case bool:
			args[i] = fmt.Sprint(v)
		default:
			return nil, rerr(fmt.Sprintf("ERR argument %d of the command is not a string or a number", i))
		}
	}
	return args, nil
}

func decodeJSON(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

func pathArgs(r *http.Request, raw []byte) ([]string, error) {
	var args []string
	for _, seg := range strings.Split(strings.Trim(r.URL.EscapedPath(), "/"), "/") {
		s, err := url.PathUnescape(seg)
		if err != nil {
			return nil, err
		}
		args = append(args, s)
	}
	if len(raw) > 0 {
		args = append(args, string(raw))
	}
	for _, pair := range strings.Split(r.URL.RawQuery, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		k, err1 := url.QueryUnescape(k)
		v, err2 := url.QueryUnescape(v)
		if err1 != nil || err2 != nil {
			return nil, errors.New("bad query parameter " + pair)
		}
		if k == "_token" {
			continue
		}
		args = append(args, k)
		if v != "" {
			args = append(args, v)
		}
	}
	return args, nil
}

type redisResult struct {
	Value any `json:"result"`
}

func result(v any, b64 bool) (any, map[string]any) {
	if err, isErr := v.(*redisError); isErr {
		return map[string]any{"error": err.msg}, map[string]any{"error": err.msg}
	}
	return redisResult{encode(v, b64)}, map[string]any{"result": recordValue(v)}
}

func encode(v any, b64 bool) any {
	switch v := v.(type) {
	case string:
		if b64 {
			return b64enc(v)
		}
		return v
	case status:
		if b64 && v != "OK" {
			return b64enc(string(v))
		}
		return string(v)
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = encode(x, b64)
		}
		return out
	}
	return v
}

func recordValue(v any) any {
	switch v := v.(type) {
	case string:
		return recordString(v)
	case status:
		return string(v)
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = recordValue(x)
		}
		return out
	}
	return v
}

func recordString(s string) string {
	if len(s) <= recordLimit && utf8.ValidString(s) {
		return s
	}
	return fmt.Sprintf("<%d bytes, sha256 %s>", len(s), digest([]byte(s)))
}

func recordArgs(args []string) []any {
	out := make([]any, len(args))
	for i, a := range args {
		out[i] = recordString(a)
	}
	return out
}

func entries(c record.Call) (string, []map[string]any, bool) {
	if c.Service != service || c.Kind != record.Request || c.Status != 200 {
		return "", nil, false
	}
	switch c.Path {
	case "/":
		args, _ := c.Request.([]any)
		return "", nil, pureWrite(args)
	case "/pipeline", "/multi-exec":
		cmds, _ := c.Request.([]any)
		results, _ := c.Response.([]any)
		if len(cmds) == 0 || len(results) != len(cmds) {
			return "", nil, false
		}
		for i, cmd := range cmds {
			args, _ := cmd.([]any)
			res, _ := results[i].(map[string]any)
			if _, failed := res["error"]; failed || !pureWrite(args) {
				return "", nil, false
			}
		}
		return "", nil, true
	}
	return "", nil, false
}

func pureWrite(args []any) bool {
	if len(args) == 0 {
		return false
	}
	name, _ := args[0].(string)
	cmd, ok := commands[strings.ToUpper(name)]
	if !ok || !cmd.write {
		return false
	}
	if strings.EqualFold(name, "SET") {
		for _, a := range args[3:] {
			if s, _ := a.(string); strings.EqualFold(s, "GET") {
				return false
			}
		}
	}
	return true
}
