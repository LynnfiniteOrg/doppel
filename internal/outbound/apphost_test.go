package outbound

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestAppHost(t *testing.T) {
	p, rec, path := start(t)
	app := echo(t, "app")
	if !maps.Equal(p.AppEnv(), p.Env()) {
		t.Fatal("without AppHost, AppEnv must be Env")
	}
	if err := p.AppHost("App.Doppel.Test"); err != nil {
		t.Fatal(err)
	}
	p.ReachApp(func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(app.URL, "http://"))
	})
	env, appEnv := p.Env(), p.AppEnv()
	if env[AppHostVar] != "app.doppel.test" || appEnv[AppHostVar] != "app.doppel.test" {
		t.Fatalf("%s: %q, %q", AppHostVar, env[AppHostVar], appEnv[AppHostVar])
	}
	for _, k := range []string{"DOPPEL_OUTBOUND_PROXY", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		if appEnv[k] == env[k] || !strings.HasPrefix(appEnv[k], "http://127.0.0.1:") {
			t.Fatalf("%s: app %q, others %q", k, appEnv[k], env[k])
		}
	}

	if status, got := get(t, envClient(appEnv), "POST", "http://app.doppel.test/api?x=1", "hi"); status != 200 || got != "app POST app.doppel.test /api?x=1 hi" {
		t.Fatalf("app to itself: %d %q", status, got)
	}
	conn, err := net.Dial("tcp", strings.TrimPrefix(appEnv["HTTP_PROXY"], "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprint(conn, "CONNECT app.doppel.test:80 HTTP/1.1\r\nHost: app.doppel.test:80\r\n\r\n")
	br := bufio.NewReader(conn)
	if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %+v", err, resp)
	}
	fmt.Fprint(conn, "GET /tunnel HTTP/1.1\r\nHost: app.doppel.test\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if string(b) != "app GET app.doppel.test /tunnel " {
		t.Fatalf("tunnelled: %q", b)
	}
	if len(p.Hosts()) != 0 {
		t.Fatalf("the app's own calls were blocked: %v", p.Hosts())
	}
	if status, _ := get(t, envClient(appEnv), "GET", "http://app.doppel.test:8080/", ""); status != http.StatusForbidden {
		t.Fatalf("other port: %d", status)
	}

	status, got := get(t, envClient(env), "GET", "http://app.doppel.test/health", "")
	if status != http.StatusForbidden || !strings.Contains(got, "DOPPEL_APP_URL") {
		t.Fatalf("scenario to the stable host: %d %q", status, got)
	}
	if got := strings.Join(p.Hosts(), " "); got != "app.doppel.test:80 app.doppel.test:8080" {
		t.Fatalf("blocked hosts %q", got)
	}
	rec.Close()
	calls, err := record.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[1].Host != "app.doppel.test:80" || calls[1].Path != "/health" || calls[1].Status != 403 {
		t.Fatalf("calls %+v", calls)
	}
}
