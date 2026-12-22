package record

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const RequestHeader = "Doppel-Request"

type Requests struct {
	mu   sync.Mutex
	n    int
	k    int
	p    int
	last string

	pollsApart bool
	streams    map[string]bool
}

func NewRequests() *Requests { return &Requests{} }

func (r *Requests) KeepPollsApart() { r.pollsApart = true }

func (r *Requests) Number(req *http.Request, body []byte) string {
	if r.pollsApart && (isEnginePoll(req, body) || isEventStream(req) && r.reconnects(req)) {
		return r.Poll()
	}
	return strconv.Itoa(r.Next())
}

func (r *Requests) Next() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n++
	r.k, r.p = 0, 0
	r.last = strconv.Itoa(r.n)
	return r.n
}

func (r *Requests) Delivery() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.k++
	r.last = strconv.Itoa(r.n) + ".w" + strconv.Itoa(r.k)
	return r.last
}

func (r *Requests) Poll() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.p++
	r.last = strconv.Itoa(r.n) + ".p" + strconv.Itoa(r.p)
	return r.last
}

func (r *Requests) reconnects(req *http.Request) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	url := req.URL.RequestURI()
	seen := r.streams[url]
	if r.streams == nil {
		r.streams = map[string]bool{}
	}
	r.streams[url] = true
	return seen || req.Header.Get("Last-Event-ID") != ""
}

func isEventStream(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.EqualFold(strings.TrimSpace(r.Header.Get("Accept")), "text/event-stream")
}

func isEnginePoll(r *http.Request, body []byte) bool {
	q := r.URL.Query()
	if v := q.Get("EIO"); v != "3" && v != "4" || q.Get("transport") != "polling" {
		return false
	}
	return r.Method == http.MethodGet && q.Get("sid") != "" || r.Method == http.MethodPost && onlyKeepalives(string(body))
}

func onlyKeepalives(body string) bool {
	for _, packet := range strings.Split(body, "\x1e") {
		switch strings.TrimPrefix(packet, "1:") {
		case "2", "3", "6":
		default:
			return false
		}
	}
	return true
}

func (r *Requests) Deliveries(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}
	return deliveries{r, rt}
}

type fromScenario struct{}

func FromScenario(ctx context.Context) context.Context {
	return context.WithValue(ctx, fromScenario{}, true)
}

type deliveries struct {
	r  *Requests
	rt http.RoundTripper
}

func (d deliveries) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if d.r.pollsApart && req.Context().Value(fromScenario{}) != nil {
		req.Header.Set(RequestHeader, strconv.Itoa(d.r.Next()))
	} else {
		req.Header.Set(RequestHeader, d.r.Delivery())
	}
	return d.rt.RoundTrip(req)
}

func (r *Requests) Current() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}
