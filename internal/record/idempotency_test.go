package record

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoteIdempotencyKey(t *testing.T) {
	const secret = "order-1-secret-key"
	for _, c := range []struct {
		service, kind, method, path, key, want string
	}{
		{"stripe", Request, "POST", "/v1/payment_intents", secret, KeySent},
		{"stripe", Request, "POST", "/v1/payment_intents", "", KeyNotSent},
		{"stripe", Request, "POST", "/v2/core/accounts", secret, KeySent},
		{"stripe", Request, "DELETE", "/v2/core/event_destinations/ed_1", secret, KeySent},
		{"stripe", Request, "DELETE", "/v2/core/event_destinations/ed_1", "", KeyNotSent},
		{"stripe", Request, "DELETE", "/v1/subscriptions/sub_1", secret, ""},
		{"stripe", Request, "GET", "/v1/customers", secret, ""},
		{"stripe", Request, "GET", "/v2/core/events", secret, ""},
		{"stripe", Request, "POST", "/oauth/token", secret, ""},
		{"stripe", Request, "POST", "/v1", secret, ""},
		{"stripe", Request, "POST", "/v1/", secret, ""},
		{"stripe", Request, "POST", "/", secret, ""},
		{"stripe", Webhook, "POST", "/v1/hook", secret, ""},
		{"app", Response, "POST", "/v1/payment_intents", secret, ""},
	} {
		call := Call{Service: c.service, Kind: c.kind, Method: c.method, Path: c.path}
		h := http.Header{}
		if c.key != "" {
			h.Set("Idempotency-Key", c.key)
		}
		call.NoteIdempotencyKey(h)
		line, _ := json.Marshal(call)
		if call.IdempotencyKey != c.want || strings.Contains(string(line), secret) || strings.Contains(string(line), "idempotency_key") != (c.want != "") {
			t.Errorf("%s %s %s: %s", c.service, c.method, c.path, line)
		}
	}
}

func TestIdempotencyKeyIsReadBack(t *testing.T) {
	r, err := Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, said := range []string{KeySent, KeyNotSent, ""} {
		r.Add(Call{Service: "stripe", Kind: Request, Method: "POST", Path: "/v1/refunds", IdempotencyKey: said})
	}
	calls, err := r.Load()
	if err != nil || len(calls) != 3 || calls[0].IdempotencyKey != KeySent || calls[1].IdempotencyKey != KeyNotSent || calls[2].IdempotencyKey != "" {
		t.Fatalf("%v %+v", err, calls)
	}
}

func TestHideIdempotencyKey(t *testing.T) {
	answer := func(kind, message string) map[string]any {
		return map[string]any{"error": map[string]any{"type": kind, "message": message}}
	}
	reused := "Keys for idempotent requests can only be used with the same parameters they were first used with. Try using a key other than 'a'\n$1 b' if you meant to execute a different request."
	from := answer("idempotency_error", reused)
	got := HideIdempotencyKey(from).(map[string]any)["error"].(map[string]any)["message"]
	if want := strings.Replace(reused, "a'\n$1 b", "[key]", 1); got != want {
		t.Fatalf("%q", got)
	}
	odd := strings.Replace(reused, "a'\n$1 b", "secret Try using a key other than 'x", 1)
	if got := mustLine(t, HideIdempotencyKey(answer("idempotency_error", odd))); strings.Contains(got, "secret") {
		t.Fatal(got)
	}
	if from["error"].(map[string]any)["message"] != reused {
		t.Fatal("changed the answer it was given")
	}
	for _, other := range []any{nil, "text", map[string]any{}, answer("card_error", reused), answer("idempotency_error", "something else")} {
		if before, after := mustLine(t, other), mustLine(t, HideIdempotencyKey(other)); before != after {
			t.Errorf("%s became %s", before, after)
		}
	}
}

func mustLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
