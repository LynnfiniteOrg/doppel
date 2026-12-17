package fakes

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
)

func googleCall(t *testing.T, c *http.Client, method, u, contentType, body, token string) (int, map[string]any, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, u, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	json.Unmarshal(raw, &out)
	return resp.StatusCode, out, resp.Header
}

func TestGoogleFakesShareSignIn(t *testing.T) {
	var c Configs
	cfg := `{"fcm": {"project_id": "booking-demo"}, "gcal": {"project_id": "booking-demo", "users": [{"email": "ada@example.com", "name": "Ada"}]}}`
	if err := json.Unmarshal([]byte(cfg), &c); err != nil {
		t.Fatal(err)
	}
	r := startTLS(t, c)
	client := r.client(t, false)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	const form = "application/x-www-form-urlencoded"
	scopes := "https://www.googleapis.com/auth/firebase.messaging https://www.googleapis.com/auth/calendar"

	b64 := base64.RawURLEncoding
	clock := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{"iss": googleauth.ClientEmail("booking-demo"), "scope": scopes,
		"aud": "https://oauth2.googleapis.com/token", "iat": clock.Unix(), "exp": clock.Unix() + 3600})
	input := b64.EncodeToString(h) + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(input))
	sig, _ := rsa.SignPKCS1v15(nil, googleauth.PrivateKey, crypto.SHA256, sum[:])
	status, out, _ := googleCall(t, client, "POST", "https://oauth2.googleapis.com/token", form,
		url.Values{"grant_type": {googleauth.GrantJWTBearer}, "assertion": {input + "." + b64.EncodeToString(sig)}}.Encode(), "")
	if status != 200 {
		t.Fatalf("service account token: %d %v", status, out)
	}
	serviceAccount := out["access_token"].(string)

	q := url.Values{"client_id": {"web-client"}, "redirect_uri": {"https://app.example.com/oauth/google"}, "response_type": {"code"},
		"scope": {scopes}, "access_type": {"offline"}}
	status, out, header := googleCall(t, client, "GET", "https://accounts.google.com/o/oauth2/v2/auth?"+q.Encode(), "", "", "")
	loc, _ := url.Parse(header.Get("Location"))
	if status != 302 || loc.Query().Get("code") == "" {
		t.Fatalf("authorize: %d %v %v", status, out, header)
	}
	status, out, _ = googleCall(t, client, "POST", "https://oauth2.googleapis.com/token", form, url.Values{"grant_type": {"authorization_code"},
		"code": {loc.Query().Get("code")}, "redirect_uri": {"https://app.example.com/oauth/google"}, "client_id": {"web-client"}, "client_secret": {"s"}}.Encode(), "")
	if status != 200 || out["refresh_token"] == nil {
		t.Fatalf("code: %d %v", status, out)
	}
	status, out, _ = googleCall(t, client, "POST", "https://oauth2.googleapis.com/token", form, url.Values{"grant_type": {"refresh_token"},
		"refresh_token": {out["refresh_token"].(string)}, "client_id": {"web-client"}}.Encode(), "")
	if status != 200 {
		t.Fatalf("refresh: %d %v", status, out)
	}
	user := out["access_token"].(string)

	for name, tok := range map[string]string{"service account": serviceAccount, "user": user} {
		status, out, _ := googleCall(t, client, "POST", "https://fcm.googleapis.com/v1/projects/booking-demo/messages:send", "application/json",
			`{"message":{"token":"device-1","notification":{"title":"Booked"}}}`, tok)
		if status != 200 {
			t.Errorf("%s sending with FCM: %d %v", name, status, out)
		}
		status, out, _ = googleCall(t, client, "POST", "https://www.googleapis.com/calendar/v3/calendars/primary/events", "application/json",
			`{"summary":"Booked","start":{"dateTime":"2026-01-06T10:00:00Z"},"end":{"dateTime":"2026-01-06T11:00:00Z"}}`, tok)
		if status != 200 {
			t.Errorf("%s writing to Calendar: %d %v", name, status, out)
		}
	}
	r.set.Close()
	r.rec.Close()
	var fcm, gcal []string
	for _, c := range serviceCalls(t, r.calls, "fcm") {
		fcm = append(fcm, c.Method+" "+c.Path)
	}
	for _, c := range serviceCalls(t, r.calls, "gcal") {
		gcal = append(gcal, c.Method+" "+c.Path)
	}
	if strings.Join(fcm, ",") != "POST /token,POST /token,POST /token,POST /v1/projects/booking-demo/messages:send,POST /v1/projects/booking-demo/messages:send" {
		t.Errorf("fcm served %v", fcm)
	}
	if !strings.HasPrefix(strings.Join(gcal, ","), "GET /o/oauth2/v2/auth,") || strings.Count(strings.Join(gcal, ","), "/calendar/v3/") != 2 {
		t.Errorf("gcal served %v", gcal)
	}
	for _, c := range serviceCalls(t, r.calls, "fcm") {
		if b, _ := json.Marshal(c); strings.Contains(string(b), "ya29.") || strings.Contains(string(b), "1//0") || strings.Contains(string(b), "4/0") {
			t.Errorf("a credential was recorded: %s", b)
		}
	}
}
