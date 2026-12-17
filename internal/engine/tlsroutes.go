package engine

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/certs"
	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

const CAFile = "doppel-ca.pem"

func (p *Project) serveFakesTLS(c *config.Config, out *outbound.Proxy, fk *fakes.Set, rec *record.Recorder, dir string) error {
	if c.ClockStep.Duration > 0 {
		fk.SteppingClock()
	}
	pem, err := fk.ServeTLS(func() (*certs.Authority, error) { return certs.Load(filepath.Join(p.Store, "tls")) }, time.Now())
	if err != nil || pem == nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file := filepath.Join(dir, CAFile)
	if err := os.WriteFile(file, pem, 0o644); err != nil {
		return err
	}
	out.Trust(file)
	warnTrustOverrides(c, rec)
	return nil
}

func warnTrustOverrides(c *config.Config, rec *record.Recorder) {
	layers := map[string]map[string]string{"env": c.Env, "app.env": c.App.Env}
	for name, s := range c.Scenarios {
		layers["scenarios."+name+".env"] = s.Env
	}
	keys := make([]string, 0, len(layers))
	for k := range layers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, where := range keys {
		for _, k := range outbound.TrustVars {
			v, ok := layers[where][k]
			if !ok || slices.Contains([]string{"${" + k + "}", "$" + k}, strings.TrimSpace(v)) {
				continue
			}
			rec.Warn(where+"."+k, "the config sets "+k+", so the processes that read it don't trust doppel's certificate authority, and their calls to fakes over HTTPS (a provider's real host, or https://doppel-fake-<name>) fail; leave it unset, or set it to ${"+k+"}")
		}
	}
}
