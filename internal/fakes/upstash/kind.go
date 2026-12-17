package upstash

import (
	"net/http"
	"path/filepath"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/files"
)

type Config struct {
	fake.Routing
}

func (c *Config) Check([]string) error { return nil }

const (
	VarURL               = "DOPPEL_FAKE_UPSTASH_URL"
	VarRedisToken        = "DOPPEL_FAKE_UPSTASH_REDIS_TOKEN"
	VarQStashToken       = "DOPPEL_FAKE_UPSTASH_QSTASH_TOKEN"
	VarCurrentSigningKey = "DOPPEL_FAKE_UPSTASH_QSTASH_CURRENT_SIGNING_KEY"
	VarNextSigningKey    = "DOPPEL_FAKE_UPSTASH_QSTASH_NEXT_SIGNING_KEY"
)

var Kind = fake.Kind{
	Name:   "upstash",
	Hosts:  func(fake.Config) []string { return []string{"*.upstash.io"} },
	Config: func() fake.Config { return &Config{} },
	Vars: func(fake.Config) []string {
		return []string{VarURL, VarRedisToken, VarQStashToken, VarCurrentSigningKey, VarNextSigningKey}
	},
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(filepath.Join(h.Dir, "upstash"), func() time.Time { return h.Clock().UTC() }, h.Recorder, h.Activity, h.Webhooks)
		if err != nil {
			return nil, err
		}
		url, err := h.Serve(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return &instance{Fake: f, env: map[string]string{
			VarURL: url, VarRedisToken: RedisToken, VarQStashToken: QStashToken,
			VarCurrentSigningKey: QStashCurrentSigningKey, VarNextSigningKey: QStashNextSigningKey,
		}}, nil
	},
	Entries: entries,
	Files: func(fakesDir string) (map[string]files.File, error) {
		return Keyspace(filepath.Join(fakesDir, "upstash"))
	},
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

func (i *instance) SetApp(url string, transport http.RoundTripper) { i.Fake.SetApp(url, transport) }
