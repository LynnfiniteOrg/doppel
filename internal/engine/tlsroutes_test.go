package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func tlsSetup(t *testing.T, section string, appEnv map[string]string) (env map[string]string, routes string, warnings []string, p *Project) {
	t.Helper()
	p = testProject(t)
	if err := json.Unmarshal([]byte(section), &p.Config.Fakes); err != nil {
		t.Fatal(err)
	}
	if err := p.Config.Fakes.Check(); err != nil {
		t.Fatal(err)
	}
	p.Config.App.Env = appEnv
	rec, err := record.Create(filepath.Join(t.TempDir(), "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	out, err := outbound.Start(rec)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	fk, err := fakes.Start(p.Config.Fakes, t.TempDir(), func() time.Time { return p.Config.ClockTime() }, rec, record.NewActivity(), record.NewGate(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer fk.Close()
	runDir := t.TempDir()
	if err := p.serveFakesTLS(p.Config, out, fk, rec, runDir); err != nil {
		t.Fatal(err)
	}
	routeFakes(out, fk)
	vars := out.Env()
	e, _, err := p.env(p.Config, "run/1/app", vars, p.Config.App.Env)
	if err != nil {
		t.Fatal(err)
	}
	return envMap(e), vars[outbound.RoutesVar], rec.Warnings(), p
}

func TestServeFakesTLS(t *testing.T) {
	env, routes, warnings, p := tlsSetup(t, `{"stripe": {}}`, nil)
	if !strings.HasPrefix(routes, "api.stripe.com:443=127.0.0.1:") {
		t.Fatalf("routes %q", routes)
	}
	file := env["NODE_EXTRA_CA_CERTS"]
	if filepath.Base(file) != CAFile {
		t.Fatalf("NODE_EXTRA_CA_CERTS = %q", file)
	}
	for _, k := range outbound.TrustVars {
		if env[k] != file {
			t.Errorf("%s = %q, want %q", k, env[k], file)
		}
	}
	if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), "BEGIN CERTIFICATE") {
		t.Fatalf("the root: %v %q", err, b)
	}
	if _, err := os.Stat(filepath.Join(p.Store, "tls", "ca-key.pem")); err != nil {
		t.Fatalf("the store's key: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings %v", warnings)
	}
}

func TestServeFakesTLSWithoutHosts(t *testing.T) {
	for _, section := range []string{`{}`, `{"mail": {"provider": "smtp"}}`, `{"stripe": {"real_hosts": false}}`} {
		env, routes, _, p := tlsSetup(t, section, nil)
		if routes != "" {
			t.Errorf("%s: routes %q", section, routes)
		}
		for _, k := range outbound.TrustVars {
			if v, ok := env[k]; ok && v != os.Getenv(k) {
				t.Errorf("%s: %s = %q", section, k, v)
			}
		}
		if _, err := os.Stat(filepath.Join(p.Store, "tls")); !os.IsNotExist(err) {
			t.Errorf("%s: the authority was made", section)
		}
	}
}

func TestTrustOverrideWarns(t *testing.T) {
	env, _, warnings, _ := tlsSetup(t, `{"stripe": {}}`, map[string]string{"NODE_EXTRA_CA_CERTS": "/etc/corp-ca.pem", "SSL_CERT_FILE": "${SSL_CERT_FILE}"})
	if env["NODE_EXTRA_CA_CERTS"] != "/etc/corp-ca.pem" {
		t.Fatalf("NODE_EXTRA_CA_CERTS = %q, want the config's", env["NODE_EXTRA_CA_CERTS"])
	}
	if filepath.Base(env["SSL_CERT_FILE"]) != CAFile {
		t.Fatalf("SSL_CERT_FILE = %q, want doppel's passed on", env["SSL_CERT_FILE"])
	}
	if len(warnings) != 1 || !strings.HasPrefix(warnings[0], "app.env.NODE_EXTRA_CA_CERTS: the config sets NODE_EXTRA_CA_CERTS") {
		t.Fatalf("warnings %q", warnings)
	}
}
