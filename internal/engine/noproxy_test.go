package engine

import (
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestConfigCannotSetNoProxy(t *testing.T) {
	t.Setenv("NO_PROXY", "host.vendor.test")
	rec, err := record.Create(t.TempDir() + "/calls.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	out, err := outbound.Start(rec)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()

	for name, vars := range map[string]map[string]string{
		"nothing":    nil,
		"upper case": {"NO_PROXY": "*"},
		"lower case": {"no_proxy": ".vendor.test"},
		"both":       {"NO_PROXY": "*", "no_proxy": "api.vendor.test"},
		"mixed case": {"No_Proxy": "*"},
		"extended":   {"NO_PROXY": "${NO_PROXY},.vendor.test"},
	} {
		for _, layer := range []string{"env", "app.env", "scenario env"} {
			t.Run(layer+"/"+name, func(t *testing.T) {
				p := testProject(t)
				var own map[string]string
				role := "run/1/app"
				switch layer {
				case "env":
					p.Config.Env = vars
				case "app.env":
					own = vars
				case "scenario env":
					p.Config.Env, own, role = map[string]string{"NO_PROXY": "other.vendor.test"}, vars, "run/1/scenario"
				}
				argv, env, err := p.command(p.Config, []string{"${NO_PROXY}"}, role, out.Env(), own)
				if err != nil {
					t.Fatal(err)
				}
				if argv[0] != outbound.NoProxy {
					t.Errorf("a command sees %q", argv[0])
				}
				got := map[string]string{}
				for _, kv := range env {
					if k, v, _ := strings.Cut(kv, "="); strings.EqualFold(k, "NO_PROXY") {
						got[k] = v
					}
				}
				if len(got) != 2 || got["NO_PROXY"] != outbound.NoProxy || got["no_proxy"] != outbound.NoProxy {
					t.Errorf("the app gets %v", got)
				}
			})
		}
	}
}
