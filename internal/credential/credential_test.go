package credential

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

const (
	tokenA = "k3J9sQpX7bLm2RtV"
	tokenB = "p8QzW4nHc6TyD1fG"
	uuid   = "9fa2c4e1-7b30-4d58-a6f1-20c9be83d417"
)

func printed(v any) string {
	var out strings.Builder
	Render(&out, v, nil, func(w io.Writer, v any) {
		if s, ok := v.(string); ok {
			io.WriteString(w, s)
			return
		}
		var line strings.Builder
		enc := json.NewEncoder(&line)
		enc.SetEscapeHTML(false)
		enc.Encode(v)
		io.WriteString(w, strings.TrimSuffix(line.String(), "\n"))
	})
	return out.String()
}

func decode(t *testing.T, s string) any {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return v
}

func TestText(t *testing.T) {
	basicAuth := base64.StdEncoding.EncodeToString([]byte("ana:pa55"))
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJhbmEifQ.c2lnbmF0dXJl"
	for _, tc := range []struct{ in, want string }{
		{"Authorization: Bearer " + tokenA, "Authorization: Bearer [token 1]"},
		{"Authorization: Bearer abc", "Authorization: Bearer [token 1]"},
		{"authorization: Basic " + basicAuth, "authorization: Basic [token 1]"},
		{"Proxy-Authorization: " + tokenA, "Proxy-Authorization: [token 1]"},
		{"curl -H 'Authorization: Bearer " + tokenA + "' http://app/", "curl -H 'Authorization: Bearer [token 1]' http://app/"},
		{"got Bearer " + tokenA + ".", "got Bearer [token 1]."},
		{"sent Basic " + basicAuth, "sent Basic [token 1]"},
		{"key " + jwt + " expired", "key [token 1] expired"},
		{"Cookie: theme=dark; sid=" + tokenA + "; lang=en", "Cookie: theme=dark; sid=[session 1]; lang=en"},
		{"Set-Cookie: _shop_session=" + tokenA + "; Path=/; Expires=Wed, 21 Oct 2026 07:28:00 GMT; HttpOnly", "Set-Cookie: _shop_session=[session 1]; Path=/; Expires=Wed, 21 Oct 2026 07:28:00 GMT; HttpOnly"},
		{"set-cookie: a=" + tokenA + "; Path=/, sid=" + tokenB + "; Secure", "set-cookie: a=[token 1]; Path=/, sid=[session 1]; Secure"},
		{"cart=" + tokenA + "; HttpOnly", "cart=[token 1]; HttpOnly"},
		{"POST /login email=ana@example.com&password=hunter2&next=/", "POST /login email=ana@example.com&password=[password 1]&next=/"},
		{"user[password]=hunter2&user%5Bpassword_confirmation%5D=hunter2", "user[password]=[password 1]&user%5Bpassword_confirmation%5D=[password 1]"},
		{"https://app/reset?token=" + tokenA + "&lang=en", "https://app/reset?token=[token 1]&lang=en"},
		{"/go?to=https%3A%2F%2Fapp%2Freset%3Ftoken%3D" + tokenA + "%26lang%3Den", "/go?to=https%3A%2F%2Fapp%2Freset%3Ftoken%3D[token 1]%26lang%3Den"},
		{"https://app/reset-password/" + tokenA, "https://app/reset-password/[password 1]"},
		{"DELETE /sessions/" + uuid, "DELETE /sessions/[session 1]"},
		{"postgres://ana:hunter2@db/shop", "postgres://ana:[password 1]@db/shop"},
		{`{"accessToken":"` + tokenA + `","expires_in":60}`, `{"accessToken":"[token 1]","expires_in":60}`},
		{`{\"token\":\"` + tokenA + `\",\"n\":1}`, `{\"token\":\"[token 1]\",\"n\":1}`},
		{`{"body":"{\"password\":\"a\\\"b\"}"}`, `{"body":"{\"password\":\"[password 1]\"}"}`},
		{`<input type="hidden" name="authenticity_token" value="` + tokenA + `">`, `<input type="hidden" name="authenticity_token" value="[token 1]">`},
		{`<meta name="csrf-token" content="` + tokenA + `">`, `<meta name="csrf-token" content="[token 1]">`},
		{`DEBUG {'password': 'hunter2', 'id': 7}`, `DEBUG {'password': '[password 1]', 'id': 7}`},
		{"client_secret=pi_1_secret_2&x=1", "client_secret=[secret 1]&x=1"},
		{"clientsecret=abc1 sessiontoken=abc2", "clientsecret=[secret 1] sessiontoken=[token 1]"},
		{"API_KEY=abc1 X-Api-Key: abc2", "API_KEY=[secret 1] X-Api-Key: [secret 2]"},
		{`{"apiKey":"k1","secretKey":"k2","aws_secret_access_key":"k3"}`, `{"apiKey":"[secret 1]","secretKey":"[secret 2]","aws_secret_access_key":"[secret 3]"}`},
		{"password: required", "password: [password 1]"},
		{"-" + "token=" + tokenA + "\n+token=" + tokenB + "\n", "-token=[token 1]\n+token=[token 2]\n"},
	} {
		if got := printed(tc.in); got != tc.want {
			t.Errorf("%s\n got %s\nwant %s", tc.in, got, tc.want)
		}
	}
}

func TestStaysVisible(t *testing.T) {
	for _, s := range []string{
		"order 1042 for " + uuid, "sha256 5f9d8df64be22cd830f8a12f1d63e2062e2e5b7bbe7e96919366d8cb0d0c289f",
		`{"max_tokens":"100","total_tokens":"5","token_type":"bearer"}`, "nextPageToken=" + tokenA, "syncToken: " + tokenA,
		"Cookie: theme=dark; tz=Europe/Berlin", "Set-Cookie: theme=dark; Path=/", "Set-Cookie: theme=dark; Path=/shop-1234567890-area; Domain=shop-1234567890.example.com", "token: expired", "invalid token, sign in again",
		"password: must be at least 8 characters", "password=", "token=null", `{"token":null,"password":""}`, "Basic plan", "Bearer realm=\"api\"",
		"session_id=cs_test_a1B2c3D4e5F6g7H8", "checkout_session_id=" + uuid, `{"sid":"SM0123456789abcdef0123456789abcdef"}`,
		"GET /checkout/sessions/cs_test_a1B2c3D4e5F6g7H8", "app/password/2026_reset_mail_v2.html", "publishable_key=" + tokenA, "api_key=pk_test_" + tokenA, "public_api_key=" + tokenA, "api_key_id=" + tokenA, "private_key_id: " + tokenA, "secret = ask()", "the secret: must be longer", "const ok = token == other",
	} {
		if got := printed(s); got != s {
			t.Errorf("%s\n got %s", s, got)
		}
	}
	for _, s := range []string{
		`{"password":["This field is required."]}`, `{"errors":{"password":"is too short","token":"expired"}}`,
		`{"password":null,"session":{"count":2},"token":""}`, `{"name":"theme","value":"dark"}`,
		`{"cookies":{"theme":"dark"}}`, `{"password_reset":true,"tokens":["120"]}`, `{"token":"<noise>"}`,
		`{"key":{"id":"` + uuid + `"},"table":"checkout_sessions"}`,
	} {
		if got := printed(decode(t, s)); got != s {
			t.Errorf("%s\n got %s", s, got)
		}
	}
}

func TestValues(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`{"token":"k","password":"correct horse battery"}`, `{"password":"[password 1]","token":"[token 1]"}`},
		{`{"password_digest":"$2b$10$abc","password_hash":"x9"}`, `{"password_digest":"[password 1]","password_hash":"[password 2]"}`},
		{`{"authorization":"Bearer x","cookie":"theme=dark; sid=` + tokenA + `"}`, `{"authorization":"Bearer [token 1]","cookie":"theme=dark; sid=[session 1]"}`},
		{`{"cookies":{"connect.sid":"` + tokenA + `","theme":"dark"}}`, `{"cookies":{"connect.sid":"[session 1]","theme":"dark"}}`},
		{`{"name":"sid","value":"` + tokenA + `"}`, `{"name":"sid","value":"[session 1]"}`},
		{`{"table":"sessions","key":{"id":"` + uuid + `"},"b":{"kind":"insert","row":{"id":"` + uuid + `"}}}`, `{"b":{"kind":"insert","row":{"id":"[session 1]"}},"key":{"id":"[session 1]"},"table":"sessions"}`},
		{`{"table":"users","column":"password","a":{"from":"x1","to":"x2"},"b":null}`, `{"a":{"from":"[password 1]","to":"[password 2]"},"b":null,"column":"password","table":"users"}`},
		{`{"path":"response.user.token","a":"x1","b":"x2"}`, `{"a":"[token 1]","b":"[token 2]","path":"response.user.token"}`},
	} {
		if got := printed(decode(t, tc.in)); got != tc.want {
			t.Errorf("%s\n got %s\nwant %s", tc.in, got, tc.want)
		}
	}
}

func TestSameValueElsewhere(t *testing.T) {
	got := printed(map[string]any{
		"a_first":       "see /reset/" + tokenA + "/now and x" + tokenA + " and " + tokenA + "-2 and " + tokenA + ".9 and " + tokenA + ".",
		"b_diff":        "-" + tokenA + "\n+" + tokenB + "\n",
		"c_short":       "test the hunter2",
		"key " + tokenA: "in a name",
		"login":         map[string]any{"password": "hunter2", "token": tokenA},
	})
	want := `{"a_first":"see /reset/[token 1]/now and x` + tokenA + ` and ` + tokenA + `-2 and ` + tokenA + `.9 and [token 1].","b_diff":"-[token 1]\n+` + tokenB + `\n","c_short":"test the hunter2","key [token 1]":"in a name","login":{"password":"[password 1]","token":"[token 1]"}}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestSpecialCharacters(t *testing.T) {
	secret := `aB3+/x&"y<z>%41 ü=Q`
	link := "https://app/reset?token=" + "aB3%2B%2Fx%26%22y%3Cz%3E%2541%20%C3%BC%3DQ" + "&l=1"
	got := printed([]any{map[string]any{"password": secret}, link, `<a title="aB3+/x&amp;&#34;y&lt;z&gt;%41 ü=Q">`, "said " + secret, "password=" + secret})
	want := `[{"password":"[password 1]"},"https://app/reset?token=[password 1, spelling 2]&l=1","<a title=\"[password 1, spelling 3]\">","said [password 1]","password=[password 1]"]`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := printed([]any{map[string]any{"password": "p&q"}, "password=p&q&x=1"}); got != `[{"password":"[password 1]"},"password=[password 1]&x=1"]` {
		t.Error(got)
	}
}

func TestLabelsInTheData(t *testing.T) {
	got := printed([]any{map[string]any{"token": "[token 1]"}, map[string]any{"token": tokenA}, "[token 2]", `\[token 3\]`})
	if want := `[{"token":"[token 1]"},{"token":"[token 4]"},"[token 2]","\\[token 3\\]"]`; got != want {
		t.Error(got)
	}
}

func TestDifferentStaysDifferent(t *testing.T) {
	values := []any{nil, "", "null", "x", "y", tokenA, tokenB, tokenA + " ", "[token 1]", "a+b/c1234567", "a%2Bb%2Fc1234567", "a%2bb%2fc1234567", "Bearer x", "Bearer y", "Basic x", json.Number("1"), "1", true, false}
	for _, name := range []string{"token", "secret", "private_key", "password", "session", "authorization", "cookie", "other"} {
		for i, a := range values {
			for j, b := range values {
				pair := func(v any) string {
					return fmt.Sprintf("%s=%v; url /x?%s=%v \"%s\": \"%v\"", name, v, name, v, name, v)
				}
				var got []any
				Render(io.Discard, any([]any{map[string]any{name: a}, map[string]any{name: b}, pair(a), pair(b)}), nil, func(_ io.Writer, v any) { got = v.([]any) })
				if same := reflect.DeepEqual(got[0], got[1]); same != (i == j) {
					t.Errorf("%s: %v and %v give %v and %v", name, a, b, got[0], got[1])
				}
				lines := strings.Split(printed(pair(a)+"\n"+pair(b)), "\n")
				if same := lines[0] == lines[1]; same != (pair(a) == pair(b)) {
					t.Errorf("%s: %v and %v print %v", name, a, b, lines)
				}
				if same := got[2] == got[3]; same != (pair(a) == pair(b)) {
					t.Errorf("%s: %v and %v give %v and %v", name, a, b, got[2], got[3])
				}
			}
		}
	}
}

func TestSwapped(t *testing.T) {
	got := printed(decode(t, `[{"ana":{"token":"`+tokenA+`"},"ben":{"token":"`+tokenB+`"}},{"ana":{"token":"`+tokenB+`"},"ben":{"token":"`+tokenA+`"}}]`))
	if want := `[{"ana":{"token":"[token 1]"},"ben":{"token":"[token 2]"}},{"ana":{"token":"[token 2]"},"ben":{"token":"[token 1]"}}]`; got != want {
		t.Error(got)
	}
}

func TestInputUnchanged(t *testing.T) {
	type inner struct{ Token string }
	type report struct {
		Rows   map[string]any
		Shared []*inner
		none   int
	}
	p := &inner{tokenA}
	in := &report{map[string]any{"password": "x", "list": []any{"token=" + tokenA}}, []*inner{p, p}, 3}
	before, _ := json.Marshal(in)
	Render(io.Discard, in, nil, func(_ io.Writer, out *report) {
		if out == in || out.Shared[0] == p || out.Shared[0] != out.Shared[1] || out.none != 3 || out.Shared[0].Token == tokenA {
			t.Errorf("%+v", out)
		}
	})
	if after, _ := json.Marshal(in); string(after) != string(before) || p.Token != tokenA {
		t.Errorf("%s", after)
	}
	plain := &report{Rows: map[string]any{"id": "1"}}
	Render(io.Discard, plain, func(*report) { t.Error("prepared") }, func(_ io.Writer, out *report) {
		if out != plain {
			t.Error("a report without credentials was copied")
		}
	})
}

func TestCut(t *testing.T) {
	m := "\uE000token 1\uE001"
	for _, tc := range []struct {
		in    string
		limit int
		chars bool
		want  string
	}{
		{"abcdefgh", 8, false, "abcdefgh"},
		{"abcdefghi", 8, false, "abcde..."},
		{"üüüüüüüüü", 8, true, "üüüüü..."},
		{m + "abcdefgh", 8, false, m + "abcdefgh"},
		{"abcde" + m + "fghi", 8, false, "abcde" + m + "..."},
	} {
		if got := Cut(tc.in, tc.limit, tc.chars); got != tc.want {
			t.Errorf("Cut(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
