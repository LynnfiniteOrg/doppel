package record

import (
	"net/http"
	"strconv"
	"sync"
)

const RequestHeader = "Doppel-Request"

type Requests struct {
	mu sync.Mutex
	n  int
	k  int
}

func NewRequests() *Requests { return &Requests{} }

func (r *Requests) Next() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n++
	r.k = 0
	return r.n
}

func (r *Requests) Delivery() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.k++
	return strconv.Itoa(r.n) + ".w" + strconv.Itoa(r.k)
}

func (r *Requests) Deliveries(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}
	return deliveries{r, rt}
}

type deliveries struct {
	r  *Requests
	rt http.RoundTripper
}

func (d deliveries) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set(RequestHeader, d.r.Delivery())
	return d.rt.RoundTrip(req)
}

func (r *Requests) Current() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.k > 0:
		return strconv.Itoa(r.n) + ".w" + strconv.Itoa(r.k)
	case r.n > 0:
		return strconv.Itoa(r.n)
	}
	return ""
}
