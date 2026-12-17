package scenario

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func call(method, path, body, response string) *record.Call {
	return &record.Call{Service: "app", Kind: record.Response, Method: method, Status: 200, Traffic: &record.Traffic{Path: path, Headers: http.Header{"Content-Type": []string{"application/json"}}, Body: []byte(body), ResponseBody: []byte(response)}}
}
func TestExportAndReplayLiveReferences(t *testing.T) {
	user := call("POST", "/users", `{"name":"Ada"}`, `{"id":"original-user","access_token":"original-token"}`)
	user.Traffic.ResponseHeaders = http.Header{"Set-Cookie": []string{"session=original-session; Path=/"}}
	slots := call("GET", "/slots", "", `{"slots":[{"id":"original-slot"}]}`)
	booking := call("POST", "/bookings", `{"user_id":"original-user","slot_id":"original-slot"}`, `{"id":"original-booking"}`)
	booking.Traffic.Headers.Set("Authorization", "Bearer original-token")
	booking.Traffic.Headers.Set("Cookie", "session=original-session")
	cancel := call("POST", "/bookings/original-booking/cancel", `{"booking_id":"original-booking"}`, `{}`)
	cancel.Traffic.Query = "booking_id=original-booking"
	f, result, err := Export([]record.Call{*user, *slots, *booking, *cancel})
	if err != nil || result.Bindings != 6 {
		t.Fatalf("export: %+v %v", result, err)
	}
	before, _ := json.Marshal(f)
	run := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/private")
		switch path {
		case "/users":
			run++
			http.SetCookie(w, &http.Cookie{Name: "session", Value: fmt.Sprint(run), Path: "/"})
			fmt.Fprintf(w, `{"id":"user-%d","access_token":"token-%d"}`, run, run)
		case "/slots":
			fmt.Fprintf(w, `{"slots":[{"id":"slot-%d"}]}`, run)
		case "/bookings":
			data, _ := io.ReadAll(r.Body)
			var body map[string]string
			json.Unmarshal(data, &body)
			cookie, err := r.Cookie("session")
			if body["user_id"] != fmt.Sprintf("user-%d", run) || body["slot_id"] != fmt.Sprintf("slot-%d", run) || r.Header.Get("Authorization") != fmt.Sprintf("Bearer token-%d", run) || err != nil || cookie.Value != fmt.Sprint(run) {
				t.Errorf("stale reference: %s %v %v", data, r.Header, err)
			}
			fmt.Fprintf(w, `{"id":"booking-%d"}`, run)
		default:
			if path != fmt.Sprintf("/bookings/booking-%d/cancel", run) || r.URL.Query().Get("booking_id") != fmt.Sprintf("booking-%d", run) {
				t.Errorf("stale path/query: %s", r.URL.String())
			}
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["booking_id"] != fmt.Sprintf("booking-%d", run) {
				t.Errorf("stale JSON: %v", body)
			}
			io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()
	for i := 0; i < 2; i++ {
		if err := f.Replay(context.Background(), srv.URL+"/private", io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := json.Marshal(f)
	if string(before) != string(after) {
		t.Fatal("replay mutated source scenario")
	}
}

func TestNumericReferencesAndAmbiguity(t *testing.T) {
	a := call("GET", "/one", "", `{"id":1}`)
	b := call("POST", "/objects/1", `{"object_id":1,"amount":1}`, `{}`)
	independent := call("GET", "/other", "", `{"id":1}`)
	c := call("POST", "/objects/1", `{"object_id":1}`, `{}`)
	f, result, err := Export([]record.Call{*a, *b, *independent, *c})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Steps[1].Bindings) != 2 || len(f.Steps[3].Bindings) != 0 || len(result.Warnings) == 0 {
		t.Fatalf("numeric inference should preserve literals and flag ambiguity: %+v %+v", f, result)
	}
}

func TestExportMixedIDTypes(t *testing.T) {
	source := call("GET", "/items", "", `[{"id":7},{"id":"7"},{"id":"7"},{"id":7.0},{"id":8},{"id":8},{"id":"8"},{"id":9},{"id":"9"},{"id":"10"}]`)
	use := call("POST", "/items/9", `{"a_id":7,"b_id":"7","c_id":7.0,"d_id":8,"e_id":"8","f_id":7.00,"g_id":10}`, `{}`)
	f, result, err := Export([]record.Call{*source, *use})
	if err != nil {
		t.Fatal(err)
	}
	want := []Binding{
		{Target: "json", Pointer: "/a_id", Ref: Reference{0, "/0/id"}},
		{Target: "json", Pointer: "/c_id", Ref: Reference{0, "/3/id"}},
		{Target: "json", Pointer: "/e_id", Ref: Reference{0, "/6/id"}},
	}
	if !slices.Equal(f.Steps[1].Bindings, want) || result.Bindings != len(want) {
		t.Fatalf("bindings = %+v, want %+v", f.Steps[1].Bindings, want)
	}
	if len(result.Warnings) != 3 || !strings.Contains(result.Warnings[0], "path") ||
		!strings.Contains(result.Warnings[1], "json /b_id") || !strings.Contains(result.Warnings[2], "json /d_id") {
		t.Fatalf("unexpected ambiguity warnings: %v", result.Warnings)
	}
}

func TestExportRepeatedResponseIDs(t *testing.T) {
	const ids = `{"id":"customer-A","user_id":42}`
	first := call("GET", "/customer", "", ids)
	update := call("POST", "/customer", ids, ids)
	f, result, err := Export([]record.Call{*first, *update, *update, *update})
	if err != nil {
		t.Fatal(err)
	}
	want := []Binding{{Target: "json", Pointer: "/id", Ref: Reference{0, "/id"}}}
	if result.Bindings != 4 || len(result.Warnings) != 2 || !slices.Equal(f.Steps[3].Bindings, want) {
		t.Fatalf("repeated IDs: %+v, final bindings = %+v", result, f.Steps[3].Bindings)
	}
}

func BenchmarkExportRepeatedIDs(b *testing.B) {
	for _, n := range []int{32, 256, 1024} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			calls := make([]record.Call, n)
			for i := range calls {
				response := fmt.Sprintf(`{"id":%d,"user_id":42}`, 1000+i)
				calls[i] = *call("POST", "/events", `{"user_id":42,"event":"open"}`, response)
			}
			b.ReportAllocs()
			for b.Loop() {
				_, result, err := Export(calls)
				if err != nil || result.Bindings != 1 || len(result.Warnings) != n-2 {
					b.Fatalf("export: %+v, %v", result, err)
				}
			}
		})
	}
}

func TestReplayRejectsExternalPathsAndBadReferences(t *testing.T) {
	for _, path := range []string{"https://example.test", "//example.test/x", "/ok?x=1", "/ok#x"} {
		f := File{Version: 1, Steps: []Step{{Method: "GET", Path: path, Status: 200}}}
		if f.Validate() == nil {
			t.Fatal(path)
		}
	}
	f := File{Version: 1, Steps: []Step{{Method: "GET", Path: "/", Status: 200, Bindings: []Binding{{Target: "path", Ref: Reference{0, "/id"}}}}}}
	if f.Validate() == nil {
		t.Fatal("forward reference accepted")
	}
}
func TestReplayDoesNotFollowExternalRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://unlisted.invalid")
		w.WriteHeader(302)
	}))
	defer srv.Close()
	f := File{Version: 1, Steps: []Step{{Method: "GET", Path: "/", Status: 302}}}
	if err := f.Replay(context.Background(), srv.URL, io.Discard); err != nil {
		t.Fatal(err)
	}
	f.Steps[0].Status = 200
	if f.Replay(context.Background(), srv.URL, io.Discard) == nil {
		t.Fatal("wrong response status accepted")
	}
}
func TestFormBinding(t *testing.T) {
	a := call("GET", "/one", "", `{"id":"original-id"}`)
	b := call("POST", "/form", "object_id=original-id&literal=a%26b", `{}`)
	b.Traffic.Headers.Set("Content-Type", "application/x-www-form-urlencoded")
	f, _, err := Export([]record.Call{*a, *b})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/one" {
			io.WriteString(w, `{"id":"live/id"}`)
			return
		}
		data, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(data))
		if form.Get("object_id") != "live/id" || form.Get("literal") != "a&b" {
			t.Errorf("bad form: %s", data)
		}
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	if err := f.Replay(context.Background(), srv.URL, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestReplayCookieScopesUseAppPaths(t *testing.T) {
	login := call("GET", "/login", "", `{}`)
	login.Traffic.ResponseHeaders = http.Header{"Set-Cookie": []string{"session=old; Path=/api"}}
	api := call("GET", "/api/me", "", `{}`)
	api.Traffic.Headers.Set("Cookie", "static=keep; session=old")
	f, _, err := Export([]record.Call{*login, *api})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/secret/login" {
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "live", Path: "/api"})
		} else {
			session, err := r.Cookie("session")
			if err != nil || session.Value != "live" {
				t.Errorf("scoped cookie missing: %s", r.Header.Get("Cookie"))
			}
			static, err := r.Cookie("static")
			if err != nil || static.Value != "keep" {
				t.Error("static cookie discarded")
			}
		}
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	if err := f.Replay(context.Background(), srv.URL+"/secret", io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestRecordedOriginAndRefererRebind(t *testing.T) {
	recorded := call("POST", "/bookings", `{}`, `{}`)
	recorded.Traffic.ProxyURL = "http://127.0.0.1:11111/old-prefix"
	recorded.Traffic.Headers.Set("Origin", "http://127.0.0.1:11111")
	recorded.Traffic.Headers.Set("Referer", "http://127.0.0.1:11111/old-prefix/login")
	f, _, err := Export([]record.Call{*recorded})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "http://"+r.Host || r.Header.Get("Referer") != "http://"+r.Host+"/new-prefix/login" {
			t.Errorf("stale CSRF headers: %v", r.Header)
			w.WriteHeader(403)
			return
		}
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	if err := f.Replay(context.Background(), srv.URL+"/new-prefix", io.Discard); err != nil {
		t.Fatal(err)
	}
}
func TestIndependentStringIDsAreAmbiguous(t *testing.T) {
	a := call("GET", "/user", "", `{"id":"100000"}`)
	b := call("GET", "/slot", "", `{"id":"100000"}`)
	c := call("POST", "/bookings", `{"slot_id":"100000"}`, `{}`)
	f, result, err := Export([]record.Call{*a, *b, *c})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Steps[2].Bindings) != 0 || len(result.Warnings) == 0 {
		t.Fatalf("independent IDs silently merged: %+v %+v", f.Steps[2], result)
	}
}
