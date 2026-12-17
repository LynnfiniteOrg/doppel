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
