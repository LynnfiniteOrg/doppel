package engine

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/httpfake"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/mail"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/sms"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/stripe"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state/adapters"
	"github.com/LynnfiniteOrg/doppel/internal/state/postgres"
	"github.com/LynnfiniteOrg/doppel/internal/testutil/pgslot"
)

func TestGeneratedVariablesStaySymbolic(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	c := &config.Config{Fakes: config.Fakes{
		"stripe": &stripe.Config{WebhookPath: "/webhooks/stripe"},
		"mail":   &mail.Config{Provider: "resend"},
		"sms":    &sms.Config{Provider: "twilio"},
		"http":   &httpfake.Config{"quotes": {URL: "https://quotes.example.test"}},
	}}
	rec, err := record.Create(filepath.Join(dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	out, err := outbound.Start(rec)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	fk, err := fakes.Start(c.Fakes, filepath.Join(dir, "fakes"), time.Now, rec, record.NewActivity(), record.NewGate(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer fk.Close()

	names := map[string]bool{"DOPPEL_SNAPSHOT": true, "DOPPEL_FORK": true, "DOPPEL_RUN": true, "DOPPEL_CLOCK": true,
		"DOPPEL_SEED": true, "DOPPEL_PORT": true, "DOPPEL_APP_URL": true, "DOPPEL_APP_SOCKET": true, "DOPPEL_FILES_DIR": true}
	for _, env := range []map[string]string{out.Env(), fk.Env()} {
		for k := range env {
			names[k] = true
		}
	}
	states := []config.State{{Type: "sqlite", Databases: []string{"app.db"}}}
	if _, err := postgres.BinDir(); err == nil {
		pgslot.Acquire(t)
		states = append(states, config.State{Type: "postgres", Database: "app"})
	}
	for i, s := range states {
		st, err := adapters.New(s, nil)
		if err != nil {
			t.Fatal(err)
		}
		stateDir := filepath.Join(dir, fmt.Sprint("state", i))
		if err := st.Init(ctx, stateDir, io.Discard); err != nil {
			t.Fatal(err)
		}
		running, err := st.Start(ctx, stateDir, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		for k := range running.Env() {
			names[k] = true
		}
		if err := running.Stop(); err != nil {
			t.Fatal(err)
		}
	}
	for k := range names {
		if !inputs.Generated(c, k) {
			t.Errorf("doppel sets %s, but fingerprints resolve it from the environment", k)
		}
	}
}
