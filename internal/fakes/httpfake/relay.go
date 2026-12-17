package httpfake

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func StartRelay(socket string, origins []string) (func(), error) {
	allowed := map[string]bool{}
	for _, origin := range origins {
		u, err := url.Parse(origin)
		if err != nil {
			return nil, err
		}
		allowed[strings.ToLower(u.Scheme+"://"+u.Host)] = true
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0600); err != nil {
		l.Close()
		return nil, err
	}
	transport := &http.Transport{Proxy: nil, ResponseHeaderTimeout: 30 * time.Second}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target, err := url.Parse(r.Header.Get("Doppel-Capture-Target"))
		if err != nil || target.User != nil || target.Fragment != "" || !allowed[strings.ToLower(target.Scheme+"://"+target.Host)] {
			deny(w, 403, "doppel: capture origin is not configured")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), http.MaxBytesReader(w, r.Body, bodyLimit))
		if err != nil {
			deny(w, 400, err.Error())
			return
		}
		req.Header = headers(r.Header)
		req.Header.Del("Doppel-Capture-Target")
		resp, err := transport.RoundTrip(req)
		if err != nil {
			deny(w, 502, fmt.Sprint(err))
			return
		}
		defer resp.Body.Close()
		body, err := readBody(resp.Body)
		if err != nil {
			deny(w, 502, err.Error())
			return
		}
		for name, values := range responseHeaders(resp.Header, r.Method, resp.StatusCode) {
			w.Header()[name] = values
		}
		w.WriteHeader(resp.StatusCode)
		w.Write(body)
	})}
	go srv.Serve(l)
	return func() { srv.Close(); transport.CloseIdleConnections(); os.Remove(socket) }, nil
}

func deny(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Doppel-Capture-Error", "1")
	http.Error(w, msg, code)
}
