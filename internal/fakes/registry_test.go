package fakes

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/httpfake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestRegistryOrderAndFirstFive(t *testing.T) {
	names := Names()
	wantFirst := []string{"http", "stripe", "mail", "sms", "s3"}
	if len(names) < len(wantFirst) || !slices.Equal(names[:len(wantFirst)], wantFirst) {
		t.Fatalf("first five fakes = %v, want %v", names, wantFirst)
	}
	if !slices.IsSorted(names[len(wantFirst):]) {
		t.Fatalf("fakes after first five are not sorted: %v", names[len(wantFirst):])
	}
}

func TestEntriesFilterOtherService(t *testing.T) {
	probe := record.Call{
		Service: "__other__",
		Kind:    record.Request,
		Method:  "POST",
		Path:    "/messages",
		Status:  200,
		Request: map[string]any{"to": "a@example.test", "subject": "hi"},
	}
	for _, k := range all() {
		if k.Entries == nil {
			continue
		}
		if sec, _, ok := k.Entries(probe); ok {
			t.Errorf("%s.Entries matched unrelated service (section=%q)", k.Name, sec)
		}
	}
}

func defaultStartConfig(t *testing.T, k fake.Kind) fake.Config {
	t.Helper()
	if k.Name == "http" {
		cfg := httpfake.Config{"demo": {URL: "http://127.0.0.1:1"}}
		if err := cfg.Check(Names()); err != nil {
			t.Fatal(err)
		}
		return &cfg
	}
	cfg := k.Config()
	if dc, ok := cfg.(fake.DirConfig); ok {
		dc.SetDir(t.TempDir())
	}
	if err := cfg.Check(Names()); err != nil {
		t.Fatalf("%s.Check(): %v", k.Name, err)
	}
	return cfg
}

func TestRegistryVarsEnvConstantSecretsAndStrays(t *testing.T) {
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	mailLegacyVars := map[string]bool{
		"DOPPEL_FAKE_SMTP_HOST": true,
		"DOPPEL_FAKE_SMTP_PORT": true,
	}
	type strayProbe struct {
		path  string
		ctype string
		body  string
	}
	realStrayPostPath := map[string]strayProbe{
		"http":      {"/doppel-stray-probe", "application/json", "{not-json"},
		"stripe":    {"/v1/payment_intents", "application/json", "{not-json"},
		"mail":      {"/emails", "application/json", "{not-json"},
		"sms":       {"/2010-04-01/Accounts/AC1/Messages.json", "application/json", "{not-json"},
		"s3":        {"/bucket/key", "application/json", "{not-json"},
		"anthropic": {"/v1/messages", "application/json", "{not-json"},
		"captcha":   {"/siteverify", "application/json", "{not-json"},
		"fcm":       {"/v1/projects/doppel/messages:send", "application/json", "{not-json"},
		"gcal":      {"/calendar/v3/calendars/primary/events", "application/json", "{not-json"},
		"github":    {"/repos/o/r/issues", "application/json", "{not-json"},
		"mailgun":   {"/v3/example.test/messages", "application/json", "{not-json"},
		"oidc":      {"/userinfo", "application/json", "{not-json"},
		"openai":    {"/v1/chat/completions", "application/json", "{not-json"},
		"paddle":    {"/customers", "application/json", "{not-json"},
		"paypal":    {"/v2/checkout/orders", "application/json", "{not-json"},
		"postmark":  {"/email", "application/json", "{not-json"},
		"sendgrid":  {"/v3/mail/send", "application/json", "{not-json"},
		"ses":       {"/v2/email/outbound-emails", "application/json", "{not-json"},
		"slack":     {"/api/chat.postMessage", "application/json", "{}"},
		"upstash":   {"/", "application/json", "{not-json"},
		"webhooks":  {"/doppel-stray-probe", "application/json", "{not-json"},
		"webpush":   {"/doppel-stray-probe", "application/json", "{not-json"},
	}
	for _, k := range all() {
		probe, hasPostPath := realStrayPostPath[k.Name]
		t.Run(k.Name, func(t *testing.T) {
			if !hasPostPath {
				t.Fatalf("%s missing from realStrayPostPath test table", k.Name)
			}
			nilVars := k.Vars(nil)
			prefix := "DOPPEL_FAKE_" + strings.ToUpper(k.Name) + "_"
			for _, v := range nilVars {
				if !strings.HasPrefix(v, prefix) && !(k.Name == "mail" && mailLegacyVars[v]) {
					t.Errorf("%s.Vars(nil) returned %q outside prefix %s", k.Name, v, prefix)
				}
			}

			var firstEnv map[string]string
			beforeAuthProbeTotal := 0
			for run := range 2 {
				cfg := defaultStartConfig(t, k)
				wantVars := k.Vars(cfg)
				dir := t.TempDir()
				rec, err := record.Create(filepath.Join(dir, "calls.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				set, err := Start(Configs{k.Name: cfg}, filepath.Join(dir, "fakes"), time.Now, rec, record.NewActivity(), record.NewGate(), false)
				if err != nil {
					rec.Close()
					t.Fatalf("run %d Start(%s): %v", run, k.Name, err)
				}
				env := set.Env()
				for key, val := range env {
					if !slices.Contains(wantVars, key) {
						t.Errorf("%s.Env() emitted undeclared var %q (declared: %v)", k.Name, key, wantVars)
					}
					if val == "" {
						t.Errorf("%s.Env()[%q] is empty", k.Name, key)
					}
				}
				hasStableRoute := slices.ContainsFunc(set.Routes(), func(r [2]string) bool {
					return r[0] == fake.StableHost(k.Name)+":80"
				})
				if hasStableRoute {
					for key, val := range env {
						if strings.Contains(val, "http://127.0.0.1:") {
							t.Errorf("%s uses ServeStable but leaked port URL in %s=%q", k.Name, key, val)
						}
					}
				}
				if run == 0 {
					firstEnv = env
					addrs := set.Addresses()
					if len(addrs) == 0 {
						t.Fatalf("%s registered zero addresses", k.Name)
					}
					targetHost := addrs[0][0]
					if u, err := url.Parse("http://" + targetHost); err == nil && u.Host != "" {
						targetHost = u.Host
					}
					resp, err := client.Get("http://" + targetHost + "/doppel-stray-probe")
					if err != nil {
						t.Fatalf("%s stray probe: %v", k.Name, err)
					}
					resp.Body.Close()
					postResp, err := client.Post("http://"+targetHost+probe.path, probe.ctype, strings.NewReader(probe.body))
					if err != nil {
						t.Fatalf("%s malformed stray probe: %v", k.Name, err)
					}
					postResp.Body.Close()
					for deadline := time.Now().Add(time.Second); rec.Strays() < 2 && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
					}
					if rec.Strays() < 2 {
						t.Errorf("%s unauthenticated POST to %s did not record stray (strays=%d)", k.Name, probe.path, rec.Strays())
					}
					if rec.Counts()[k.Name] != 0 {
						t.Errorf("%s unauthenticated stray probes incremented Counts()=%d, want 0", k.Name, rec.Counts()[k.Name])
					}
					beforeAuthProbeTotal = rec.Strays() + totalRecordedCounts(rec)
					authReq, err := http.NewRequest("POST", "http://"+targetHost+probe.path, strings.NewReader("{}"))
					if err != nil {
						t.Fatal(err)
					}
					authReq.Header.Set("Content-Type", "application/json")
					authReq.Header.Set("Authorization", "Bearer doppel-auth-sentinel-9f8e7d6c")
					authReq.Header.Set("X-Api-Key", "doppel-apikey-sentinel-4a3b2c1d")
					authResp, err := client.Do(authReq)
					if err != nil {
						t.Fatalf("%s secret-header probe: %v", k.Name, err)
					}
					authResp.Body.Close()
				} else {
					for key, val := range env {
						if !strings.Contains(val, "127.0.0.1:") && firstEnv[key] != val {
							t.Errorf("%s var %s changed across starts: %q vs %q", k.Name, key, firstEnv[key], val)
						}
					}
				}
				if err := set.Close(); err != nil {
					rec.Close()
					t.Fatal(err)
				}
				if run == 0 {
					if rec.Strays() < 2 {
						t.Errorf("%s did not record unauthenticated probes as stray", k.Name)
					}
					afterAuthProbeTotal := rec.Strays() + totalRecordedCounts(rec)
					if afterAuthProbeTotal <= beforeAuthProbeTotal {
						t.Errorf("%s credentialed probe was not recorded (before=%d after=%d)", k.Name, beforeAuthProbeTotal, afterAuthProbeTotal)
					}
				}
				rec.Close()
				if run == 0 {
					nonEmptyLogs := 0
					for _, logName := range []string{"calls.jsonl", "stray.jsonl"} {
						data, rerr := os.ReadFile(filepath.Join(dir, logName))
						if rerr != nil {
							if os.IsNotExist(rerr) {
								continue
							}
							t.Fatalf("%s read %s: %v", k.Name, logName, rerr)
						}
						if len(bytes.TrimSpace(data)) > 0 {
							nonEmptyLogs++
						}
						for _, secret := range []string{"doppel-auth-sentinel-9f8e7d6c", "doppel-apikey-sentinel-4a3b2c1d"} {
							if bytes.Contains(data, []byte(secret)) {
								t.Errorf("%s leaked %q into %s", k.Name, secret, logName)
							}
						}
					}
					if nonEmptyLogs == 0 {
						t.Errorf("%s produced neither non-empty calls.jsonl nor stray.jsonl", k.Name)
					}
				}
			}
		})
	}

	var smtpCfg fake.Config
	for _, k := range all() {
		if k.Name == "mail" {
			smtpCfg = k.Config()
			break
		}
	}
	if smtpCfg != nil {
		dir := t.TempDir()
		rec, err := record.Create(filepath.Join(dir, "calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer rec.Close()
		var c Configs
		if err := c.UnmarshalJSON([]byte(`{"mail":{"provider":"smtp"}}`)); err != nil {
			t.Fatal(err)
		}
		if err := c.Check(); err != nil {
			t.Fatal(err)
		}
		set, err := Start(c, filepath.Join(dir, "fakes"), time.Now, rec, record.NewActivity(), record.NewGate(), false)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(set.Env()["DOPPEL_FAKE_SMTP_HOST"], set.Env()["DOPPEL_FAKE_SMTP_PORT"]), 2*time.Second)
		if err != nil {
			set.Close()
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		br := bufio.NewReader(conn)
		_, _ = br.ReadString('\n')
		_, _ = conn.Write([]byte("BOGUS\r\n"))
		_, _ = br.ReadString('\n')
		conn.Close()
		set.Close()
		if rec.Strays() < 1 {
			t.Errorf("smtp did not record bogus command as stray")
		}
	}
}

func totalRecordedCounts(rec *record.Recorder) int {
	total := 0
	for _, n := range rec.Counts() {
		total += n
	}
	return total
}

func entriesSecretProbes(sentinel string) map[string]record.Call {
	baseReq := map[string]any{
		"routing_key":   sentinel,
		"api_key":       sentinel,
		"secret":        sentinel,
		"secret_key":    sentinel,
		"auth_token":    sentinel,
		"access_token":  sentinel,
		"private_key":   sentinel,
		"client_secret": sentinel,
		"password":      sentinel,
		"authorization": sentinel,
	}
	hdrs := map[string]any{
		"authorization": sentinel,
		"x-api-key":     sentinel,
	}
	cloneReq := func(extra map[string]any) map[string]any {
		m := make(map[string]any, len(baseReq)+len(extra))
		for k, v := range baseReq {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	return map[string]record.Call{
		"mail": {
			Service: "mail", Kind: record.Request, Method: "POST", Path: "/emails", Status: 200,
			Headers: hdrs, Request: cloneReq(map[string]any{"from": "a@example.test", "to": "b@example.test", "subject": "hi"}),
		},
		"sms": {
			Service: "sms", Kind: record.Request, Method: "POST", Path: "/2010-04-01/Accounts/AC1/Messages.json", Status: 201,
			Headers: hdrs, Request: cloneReq(map[string]any{"To": "+12025550142", "From": "+15005550006", "Body": "hi"}),
		},
		"s3": {
			Service: "s3", Kind: record.Request, Method: "PUT", Path: "/bucket/object.txt", Status: 200,
			Headers: hdrs, Request: baseReq,
		},
		"fcm": {
			Service: "fcm", Kind: record.Request, Method: "POST", Path: "/v1/projects/doppel/messages:send", Status: 200,
			Headers: hdrs, Request: cloneReq(map[string]any{"message": map[string]any{"token": "tok1", "notification": map[string]any{"title": "hi"}}}),
		},
		"gcal": {
			Service: "gcal", Kind: record.Request, Method: "POST", Path: "/calendar/v3/calendars/primary/events", Status: 200,
			Headers: hdrs, Request: baseReq,
		},
		"mailgun": {
			Service: "mailgun", Kind: record.Request, Method: "POST", Path: "/v3/example.test/messages", Status: 200,
			Headers: hdrs, Request: cloneReq(map[string]any{"from": "a@example.test", "to": "b@example.test", "subject": "hi"}),
		},
		"postmark": {
			Service: "postmark", Kind: record.Request, Method: "POST", Path: "/email", Status: 200,
			Headers: hdrs, Request: cloneReq(map[string]any{"From": "a@example.test", "To": "b@example.test", "Subject": "hi"}),
			Response: map[string]any{"ErrorCode": 0, "MessageID": "msg-1"},
		},
		"sendgrid": {
			Service: "sendgrid", Kind: record.Request, Method: "POST", Path: "/v3/mail/send", Status: 202,
			Headers: hdrs, Request: cloneReq(map[string]any{"from": map[string]any{"email": "a@example.test"}, "personalizations": []any{map[string]any{"to": []any{map[string]any{"email": "b@example.test"}}}}, "subject": "hi"}),
		},
		"ses": {
			Service: "ses", Kind: record.Request, Method: "POST", Path: "/v2/email/outbound-emails", Status: 200,
			Headers: hdrs, Request: cloneReq(map[string]any{"FromEmailAddress": "a@example.test", "Destination": map[string]any{"ToAddresses": []any{"b@example.test"}}}),
		},
		"slack": {
			Service: "slack", Kind: record.Request, Method: "POST", Path: "/api/chat.postMessage", Status: 200,
			Headers:  map[string]any{"authorization": sentinel, "x-api-key": sentinel, "doppel-slack-channel": "general"},
			Request:  cloneReq(map[string]any{"channel": "general", "text": "hi"}),
			Response: map[string]any{"ok": true},
		},
		"upstash": {
			Service: "upstash", Kind: record.Request, Method: "POST", Path: "/", Status: 200,
			Headers: hdrs, Request: []any{"SET", "k", sentinel},
		},
		"webhooks": {
			Service: "webhooks", Kind: record.Request, Method: "POST", Path: "/hook", Status: 200,
			Headers: hdrs, Request: cloneReq(map[string]any{"url": "https://example.test/hook", "event": "ev"}),
		},
		"webpush": {
			Service: "webpush", Kind: record.Request, Method: "POST", Path: "/push/sub1", Status: 201,
			Headers: hdrs, Request: cloneReq(map[string]any{"to": "sub1", "payload": map[string]any{"title": "hi"}}),
		},
	}
}

func TestRegistryEntriesNeverEmitSecrets(t *testing.T) {
	const sentinel = "doppel-secret-sentinel-abc123"
	probes := entriesSecretProbes(sentinel)
	exercised := 0
	for _, k := range all() {
		if k.Entries == nil {
			continue
		}
		call, okProbe := probes[k.Name]
		if !okProbe {
			t.Fatalf("%s has Kind.Entries but no entry in entriesSecretProbes", k.Name)
		}
		_, items, ok := k.Entries(call)
		if !ok {
			t.Errorf("%s.Entries returned ok=false for probe call", k.Name)
			continue
		}
		if k.Name != "upstash" && k.Name != "s3" && k.Name != "gcal" && len(items) == 0 {
			t.Errorf("%s.Entries returned 0 items for probe call", k.Name)
		}
		b, err := json.Marshal(items)
		if err != nil {
			t.Fatalf("%s.Entries marshal: %v", k.Name, err)
		}
		if bytes.Contains(b, []byte(sentinel)) {
			t.Errorf("%s.Entries leaked secret sentinel in %s", k.Name, b)
		}
		exercised++
	}
	if exercised != len(probes) {
		t.Fatalf("exercised %d fakes with Entries, want %d", exercised, len(probes))
	}
}
