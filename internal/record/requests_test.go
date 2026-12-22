package record

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestRequestNumbers(t *testing.T) {
	r := NewRequests()
	var got []string
	got = append(got, r.Delivery())
	for i := 0; i < 2; i++ {
		got = append(got, strconv.Itoa(r.Next()))
		got = append(got, r.Delivery(), r.Delivery())
	}
	got = append(got, strconv.Itoa(r.Next()), strconv.Itoa(r.Next()), r.Delivery())
	want := "0.w1 1 1.w1 1.w2 2 2.w1 2.w2 3 4 4.w1"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, " "), want)
	}
}

func TestPollsKeepTheNumbersOfOtherRequests(t *testing.T) {
	r := NewRequests()
	var got []string
	got = append(got, r.Poll(), strconv.Itoa(r.Next()), r.Poll(), r.Poll(), r.Current(), r.Delivery(), r.Poll())
	got = append(got, strconv.Itoa(r.Next()), r.Current(), r.Poll())
	if want := "0.p1 1 1.p1 1.p2 1.p2 1.w1 1.p3 2 2 2.p1"; strings.Join(got, " ") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, " "), want)
	}
}

func TestFixedClockNumbersPollsLikeOtherRequests(t *testing.T) {
	poll := httptest.NewRequest("GET", "/socket.io/?EIO=4&transport=polling&sid=a", nil)
	fixed, stepping := NewRequests(), NewRequests()
	stepping.KeepPollsApart()
	if a, b := fixed.Number(poll, nil), stepping.Number(poll, nil); a != "1" || b != "0.p1" {
		t.Fatalf("fixed %q, stepping %q", a, b)
	}
}

func TestFirstConnectionToAnEventStreamMovesTheClock(t *testing.T) {
	r := NewRequests()
	r.KeepPollsApart()
	var got []string
	for _, c := range []struct{ method, url, accept, last string }{
		{"GET", "/chat?q=a", "text/event-stream", ""},
		{"GET", "/chat?q=b", "text/event-stream", ""},
		{"GET", "/chat?q=b", "text/event-stream", ""},
		{"GET", "/chat?q=c", "text/event-stream", "7"},
		{"GET", "/jobs", "application/json, text/event-stream;q=0", ""},
		{"GET", "/jobs", "application/json, text/event-stream;q=0", ""},
		{"POST", "/mcp", "text/event-stream", ""},
		{"POST", "/mcp", "text/event-stream", ""},
	} {
		req := httptest.NewRequest(c.method, c.url, nil)
		req.Header.Set("Accept", c.accept)
		if c.last != "" {
			req.Header.Set("Last-Event-ID", c.last)
		}
		got = append(got, r.Number(req, nil))
	}
	if want := "1 2 2.p1 2.p2 3 4 5 6"; strings.Join(got, " ") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, " "), want)
	}
}

func TestIsEnginePoll(t *testing.T) {
	const poll = "/socket.io/?EIO=4&transport=polling&sid=a"
	for _, tc := range []struct {
		name, method, url, accept, body string
		want                            bool
	}{
		{"long poll", "GET", poll, "*/*", "", true},
		{"Engine.IO 3 long poll", "GET", "/socket.io/?EIO=3&transport=polling&sid=a", "", "", true},
		{"new session", "GET", "/socket.io/?EIO=4&transport=polling&t=x", "", "", false},
		{"pong", "POST", poll, "", "3", true},
		{"Engine.IO 3 ping", "POST", "/socket.io/?EIO=3&transport=polling", "", "1:2", true},
		{"message", "POST", poll, "", `42["save",{"id":1}]`, false},
		{"pong and message", "POST", poll, "", "3\x1e" + `42["save",{"id":1}]`, false},
		{"namespace connect", "POST", poll, "", "40", false},
		{"empty post", "POST", poll, "", "", false},
		{"other transport", "GET", "/socket.io/?EIO=4&transport=websocket", "", "", false},
		{"unknown version", "GET", "/socket.io/?EIO=99&transport=polling", "", "", false},
		{"plain read", "GET", "/jobs", "application/json", "", false},
	} {
		req := httptest.NewRequest(tc.method, tc.url, nil)
		req.Header.Set("Accept", tc.accept)
		if got := isEnginePoll(req, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDeliveriesNumbersWithoutChangingTheRequest(t *testing.T) {
	var seen []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seen = append(seen, req.Header.Get(RequestHeader))
	}))
	defer app.Close()
	r := NewRequests()
	client := &http.Client{Transport: r.Deliveries(nil)}
	req, _ := http.NewRequest("POST", app.URL, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if req.Header.Get(RequestHeader) != "" {
		t.Errorf("the caller's request gained %q", req.Header.Get(RequestHeader))
	}
	r.Next()
	req, _ = http.NewRequest("POST", app.URL, nil)
	if resp, err = client.Do(req); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if strings.Join(seen, " ") != "0.w1 1.w1" {
		t.Fatalf("the app saw %q", seen)
	}
}

func TestCurrentRequest(t *testing.T) {
	r := NewRequests()
	var got []string
	got = append(got, r.Current())
	r.Delivery()
	got = append(got, r.Current())
	r.Next()
	got = append(got, r.Current())
	r.Delivery()
	r.Delivery()
	got = append(got, r.Current())
	r.Next()
	got = append(got, r.Current())
	if want := "|0.w1|1|1.w2|2"; strings.Join(got, "|") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, "|"), want)
	}
}

func TestScenarioDeliveriesCountAsRequests(t *testing.T) {
	for _, stepping := range []bool{false, true} {
		r := NewRequests()
		if stepping {
			r.KeepPollsApart()
		}
		var got []string
		rt := r.Deliveries(roundTrip(func(req *http.Request) (*http.Response, error) {
			got = append(got, req.Header.Get(RequestHeader))
			return &http.Response{Body: http.NoBody}, nil
		}))
		req := httptest.NewRequest("POST", "http://app/inbound", nil)
		inbound := req.WithContext(FromScenario(req.Context()))
		for _, q := range []*http.Request{inbound, inbound, req} {
			if _, err := rt.RoundTrip(q); err != nil {
				t.Fatal(err)
			}
		}
		want := "0.w1 0.w2 0.w3"
		if stepping {
			want = "1 2 2.w1"
		}
		if strings.Join(got, " ") != want {
			t.Errorf("stepping %v: %q, want %q", stepping, got, want)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
