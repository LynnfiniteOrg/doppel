package fakes

import (
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

func sharing(name, key string, shared []string, hosts ...string) fake.Kind {
	k := hostKind(name, append(append([]string{}, shared...), hosts...)...)
	if key != "" {
		k.SharedHosts = map[string]string{}
		for _, h := range shared {
			k.SharedHosts[h] = key
		}
	}
	return k
}

func TestSharedHostsRouteToTheFirst(t *testing.T) {
	register(t,
		sharing("sharea", "probe-sign-in", []string{"signin.real.test"}, "api-a.real.test"),
		sharing("shareb", "probe-sign-in", []string{"signin.real.test"}, "api-b.real.test"))
	r := startTLS(t, Configs{"shareb": &hostConfig{}, "sharea": &hostConfig{}})
	var routes []string
	for _, route := range r.set.Routes() {
		routes = append(routes, route[0])
	}
	if got := strings.Join(routes, " "); got != "signin.real.test:443 api-a.real.test:443 api-b.real.test:443" {
		t.Fatalf("routes %s", got)
	}
	for _, u := range []string{"https://signin.real.test/token", "https://api-a.real.test/a", "https://api-b.real.test/b"} {
		if _, err := get(t, r.client(t, false), u); err != nil {
			t.Fatal(err)
		}
	}
	r.rec.Close()
	var a, b []string
	for _, c := range serviceCalls(t, r.calls, "sharea") {
		a = append(a, c.Path)
	}
	for _, c := range serviceCalls(t, r.calls, "shareb") {
		b = append(b, c.Path)
	}
	if strings.Join(a, " ") != "/token /a" || strings.Join(b, " ") != "/b" {
		t.Fatalf("sharea served %v, shareb %v", a, b)
	}
}

func TestSharedHostAlone(t *testing.T) {
	register(t,
		sharing("sharea", "probe-sign-in", []string{"signin.real.test"}),
		sharing("shareb", "probe-sign-in", []string{"signin.real.test"}))
	r := startTLS(t, Configs{"shareb": &hostConfig{}})
	if _, err := get(t, r.client(t, false), "https://signin.real.test/token"); err != nil {
		t.Fatal(err)
	}
	r.rec.Close()
	if len(serviceCalls(t, r.calls, "shareb")) != 1 {
		t.Fatal("shareb didn't serve its shared host")
	}
}

func TestSharedHostsConflict(t *testing.T) {
	register(t,
		sharing("sharea", "probe-sign-in", []string{"signin.real.test"}, "api.real.test"),
		sharing("shareb", "other-key", []string{"signin.real.test"}),
		sharing("sharec", "", nil, "signin.real.test"),
		sharing("shared", "", nil, "*.real.test"),
		sharing("sharee", "probe-sign-in", []string{"signin.real.test"}, "api.real.test"),
		sharing("sharef", "probe-sign-in", []string{"*.wild.test"}))
	for _, names := range [][]string{{"sharea", "shareb"}, {"sharea", "sharec"}, {"sharec", "sharea"}, {"sharea", "shared"}, {"sharea", "sharee"}} {
		c := Configs{}
		for _, n := range names {
			c[n] = &hostConfig{}
		}
		err := c.Check()
		if err == nil || !strings.Contains(err.Error(), "both stand for") {
			t.Errorf("%v: Check = %v", names, err)
		}
	}
	if err := (Configs{"sharef": &hostConfig{}}).Check(); err == nil || !strings.Contains(err.Error(), "must be a literal name") {
		t.Errorf("a shared pattern: %v", err)
	}
	off := false
	if err := (Configs{"sharea": &hostConfig{}, "sharec": &hostConfig{fake.Routing{RealHosts: &off}}}).Check(); err != nil {
		t.Errorf("with one off: %v", err)
	}
}
