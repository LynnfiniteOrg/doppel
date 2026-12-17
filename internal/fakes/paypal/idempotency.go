package paypal

import (
	"encoding/json"
	"net/http"
	"sort"
)

type idempotent struct {
	fingerprint string
	status      int
	body        []byte
}

func (f *Fake) idempotently(r *http.Request, raw []byte, do func() reply) reply {
	key := r.Header.Get("PayPal-Request-Id")
	if key == "" || r.Method != "POST" {
		return do()
	}
	fingerprint := r.Method + " " + r.URL.Path + " " + r.Header.Get("Prefer") + " " + string(raw)
	if prior, ok := f.requests[key]; ok {
		if prior.fingerprint != fingerprint {
			return unprocessable("PAYPAL_REQUEST_ID_PREVIOUSLY_USED", "The PayPal-Request-Id has already been used for another request.").reply()
		}
		rep := reply{status: prior.status}
		if prior.body != nil {
			rep.raw, rep.contentType = prior.body, "application/json"
		}
		return rep
	}
	rep := do()
	if rep.status < 400 || rep.status == 422 {
		if f.requests == nil {
			f.requests = map[string]*idempotent{}
		}
		saved := &idempotent{fingerprint: fingerprint, status: rep.status}
		if rep.body != nil {
			saved.body, _ = json.Marshal(rep.body)
		}
		f.requests[key] = saved
	}
	return rep
}

func sorted(s []string) []string {
	sort.Strings(s)
	return s
}
