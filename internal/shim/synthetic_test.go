package shim

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestNodeShimSyntheticAddressesStayCanonical(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	opts, err := NodeOptions(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fnv := func(s string) uint32 {
		h := uint32(0x811c9dc5)
		for i := 0; i < len(s); i++ {
			h = (h ^ uint32(s[i])) * 16777619
		}
		return h
	}
	var hosts []string
	var zeroLow, zeroHigh bool
	for i := 0; (!zeroLow || !zeroHigh) && i < 5_000_000; i++ {
		name := fmt.Sprintf("host-%d.example.test", i)
		v := fnv("v6:" + name)
		switch {
		case v&0xffff == 0 && !zeroLow:
			zeroLow = true
			hosts = append(hosts, name)
		case v>>16 == 0 && v&0xffff != 0 && !zeroHigh:
			zeroHigh = true
			hosts = append(hosts, name)
		}
	}
	if !zeroLow || !zeroHigh {
		t.Fatal("found no name whose address has a zero group")
	}
	for i := 0; i < 40; i++ {
		hosts = append(hosts, fmt.Sprintf("api-%d.example.test", i))
	}
	slices.Sort(hosts)

	want := map[string][2]string{}
	used4, used6 := map[string]bool{}, map[string]bool{}
	for _, host := range hosts {
		h := fnv(host)
		var v4 string
		for _, prefix := range []string{"198.51.100.", "203.0.113.", "192.0.2."} {
			start := h%254 + 1
			for i := uint32(0); i < 254 && v4 == ""; i++ {
				if cand := fmt.Sprintf("%s%d", prefix, (start-1+i)%254+1); !used4[cand] {
					v4 = cand
				}
			}
			if v4 != "" {
				break
			}
		}
		used4[v4] = true
		var v6 string
		for v := fnv("v6:" + host); ; v++ {
			cand := netip.MustParseAddr(fmt.Sprintf("2001:db8:d099:%x:%x::1", v>>16, v&0xffff)).String()
			if !used6[cand] {
				v6 = cand
				break
			}
		}
		used6[v6] = true
		want[host] = [2]string{v4, v6}
	}

	routes := make([]string, len(hosts))
	for i, host := range hosts {
		routes[i] = host + ":443=127.0.0.1:1"
	}
	const script = `
const dns = require("node:dns").promises;
(async () => {
  const out = {};
  for (const host of process.env.HOSTS.split(",")) {
    out[host] = [(await dns.lookup(host, 4)).address, (await dns.lookup(host, 6)).address];
  }
  console.log(JSON.stringify(out));
})();
`
	cmd := exec.Command("node", "-e", script)
	cmd.Env = append(os.Environ(), "NODE_OPTIONS="+opts,
		"DOPPEL_OUTBOUND_PROXY=http://127.0.0.1:1",
		"DOPPEL_OUTBOUND_ROUTES="+strings.Join(routes, ","),
		"HOSTS="+strings.Join(hosts, ","))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got map[string][2]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("bad output: %s", out)
	}
	if len(got) != len(hosts) {
		t.Fatalf("got %d hosts, want %d", len(got), len(hosts))
	}
	for _, host := range hosts {
		if got[host] != want[host] {
			t.Errorf("%s resolved to %v, want %v", host, got[host], want[host])
		}
	}
}
