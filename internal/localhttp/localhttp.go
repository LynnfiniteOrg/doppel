package localhttp

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const cspHeader = "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'"

func Loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func NormalizeListen(addr, fallback, label string) (string, error) {
	if addr == "" {
		addr = fallback
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	if !Loopback(host) {
		return "", fmt.Errorf("%s listen address must be a literal loopback IP or localhost", label)
	}
	if host == "localhost" {
		return net.JoinHostPort("127.0.0.1", port), nil
	}
	return addr, nil
}

func JSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func Error(w http.ResponseWriter, code int, message string) {
	JSON(w, code, map[string]any{"error": map[string]string{"code": http.StatusText(code), "message": message}})
}

func Guard(hostDesc, address string, next http.Handler) http.Handler {
	_, actualPort, _ := net.SplitHostPort(address)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", cspHeader)
		host, port, err := net.SplitHostPort(r.Host)
		if err != nil || !Loopback(host) || port != actualPort {
			Error(w, http.StatusForbidden, "Host must name this "+hostDesc)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Scheme != "http" || u.Host != r.Host || u.Path != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				Error(w, http.StatusForbidden, "cross-origin access denied")
				return
			}
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			Error(w, http.StatusForbidden, "cross-origin access denied")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func ServeAsset(w http.ResponseWriter, fsys embed.FS, name string, types map[string]string) {
	ct, ok := types[name]
	if !ok {
		Error(w, http.StatusNotFound, "unknown resource")
		return
	}
	b, err := fsys.ReadFile("web/" + name)
	if err != nil {
		Error(w, http.StatusNotFound, "asset unavailable")
		return
	}
	w.Header().Set("Content-Type", ct)
	_, _ = w.Write(b)
}

type ServerOpts struct {
	ReadHeaderTimeout time.Duration
	IdleTimeout       time.Duration
	WriteTimeout      time.Duration
	MaxHeaderBytes    int
	TrackNewConns     bool
	OnStop            func()
}

func Serve(ctx context.Context, listen string, build func(address string) http.Handler, opts ServerOpts, ready func(address string) error) error {
	l, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer l.Close()
	address := l.Addr().String()
	srvCtx, cancelSrvCtx := context.WithCancel(context.Background())
	defer cancelSrvCtx()
	rht := opts.ReadHeaderTimeout
	if rht <= 0 {
		rht = 5 * time.Second
	}
	srv := &http.Server{
		Handler:           build(address),
		BaseContext:       func(net.Listener) context.Context { return srvCtx },
		ReadHeaderTimeout: rht,
		IdleTimeout:       opts.IdleTimeout,
		WriteTimeout:      opts.WriteTimeout,
		MaxHeaderBytes:    opts.MaxHeaderBytes,
	}
	if opts.TrackNewConns {
		var mu sync.Mutex
		conns := map[net.Conn]struct{}{}
		srv.ConnState = func(c net.Conn, st http.ConnState) {
			mu.Lock()
			if st == http.StateNew {
				conns[c] = struct{}{}
			} else {
				delete(conns, c)
			}
			mu.Unlock()
		}
		srv.RegisterOnShutdown(func() {
			mu.Lock()
			for c := range conns {
				_ = c.Close()
			}
			clear(conns)
			mu.Unlock()
		})
	}
	if ready != nil {
		if err := ready(address); err != nil {
			return err
		}
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	select {
	case err := <-done:
		if opts.OnStop != nil {
			opts.OnStop()
		}
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	case <-ctx.Done():
		if opts.OnStop != nil {
			opts.OnStop()
		}
		cancelSrvCtx()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdown)
		if err != nil {
			srv.Close()
		}
		<-done
		return err
	}
}

type SSEHub struct {
	mu        sync.Mutex
	subs      map[chan []byte]struct{}
	buf       int
	dropClose bool
	closed    chan struct{}
	once      sync.Once
}

func NewSSEHub(buf int, dropClose bool) *SSEHub {
	return &SSEHub{subs: map[chan []byte]struct{}{}, buf: buf, dropClose: dropClose, closed: make(chan struct{})}
}

func SSEFrame(event string, payload any) ([]byte, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return append(append([]byte("event: "+event+"\ndata: "), b...), '\n', '\n'), nil
}

func (h *SSEHub) Broadcast(event string, payload any) {
	frame, err := SSEFrame(event, payload)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- frame:
		default:
			if h.dropClose {
				close(ch)
				delete(h.subs, ch)
			}
		}
	}
}

func (h *SSEHub) Close() {
	h.once.Do(func() { close(h.closed) })
}

func (h *SSEHub) Serve(w http.ResponseWriter, r *http.Request, initial func() []byte, keepAlive bool, onUnsupported func(http.ResponseWriter)) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		onUnsupported(w)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	if keepAlive {
		w.Header().Set("Connection", "keep-alive")
	}
	ch := make(chan []byte, h.buf)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}()
	if initial != nil {
		if frame := initial(); len(frame) > 0 {
			_, _ = w.Write(frame)
			flusher.Flush()
		}
	}
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-h.closed:
			return
		case <-r.Context().Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			_, _ = w.Write(msg)
			flusher.Flush()
		case <-ping.C:
			_, _ = w.Write([]byte(": ping\n\n"))
			flusher.Flush()
		}
	}
}

func SameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && strings.EqualFold(u.Host, r.Host)
}
