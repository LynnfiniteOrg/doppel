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
	poll := httptest.NewRequest("GET", "/socket.io/?EIO=4&transport=polling", nil)
	fixed, stepping := NewRequests(), NewRequests()
	stepping.KeepPollsApart()
	if a, b := fixed.Number(poll, nil), stepping.Number(poll, nil); a != "1" || b != "0.p1" {
		t.Fatalf("fixed %q, stepping %q", a, b)
	}
}

func TestIsRealtimePoll(t *testing.T) {
	const poll = "/socket.io/?EIO=4&transport=polling&sid=a"
	for _, tc := range []struct {
		name, method, url, accept, body string
		want                            bool
	}{
		{"long poll", "GET", poll, "*/*", "", true},
		{"Engine.IO 3 long poll", "GET", "/socket.io/?EIO=3&transport=polling", "", "", true},
		{"pong", "POST", poll, "", "3", true},
		{"Engine.IO 3 ping", "POST", "/socket.io/?EIO=3&transport=polling", "", "1:2", true},
		{"event stream", "GET", "/events", "text/event-stream", "", true},
		{"JSON read that refuses event streams", "GET", "/pings", "application/json, text/event-stream;q=0", "", false},
		{"message", "POST", poll, "", `42["save",{"id":1}]`, false},
		{"pong and message", "POST", poll, "", "3\x1e" + `42["save",{"id":1}]`, false},
		{"namespace connect", "POST", poll, "", "40", false},
		{"empty post", "POST", poll, "", "", false},
		{"other transport", "GET", "/socket.io/?EIO=4&transport=websocket", "", "", false},
		{"unknown version", "GET", "/socket.io/?EIO=99&transport=polling", "", "", false},
		{"plain read", "GET", "/jobs", "application/json", "", false},
		{"streamed answer to a post", "POST", "/mcp", "application/json, text/event-stream", "{}", false},
	} {
		req := httptest.NewRequest(tc.method, tc.url, nil)
		req.Header.Set("Accept", tc.accept)
		if got := IsRealtimePoll(req, []byte(tc.body)); got != tc.want {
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
