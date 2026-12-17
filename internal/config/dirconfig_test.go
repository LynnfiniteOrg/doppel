package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

type notesConfig struct {
	Text string `json:"text,omitempty"`
	File string `json:"file,omitempty"`
	dir  string
}

func (c *notesConfig) SetDir(dir string) { c.dir = dir }

func (c *notesConfig) Check([]string) error {
	if c.File == "" {
		return nil
	}
	if c.dir == "" {
		return fmt.Errorf("fakes.notes.file: Check ran before SetDir")
	}
	b, err := os.ReadFile(filepath.Join(c.dir, c.File))
	if err != nil {
		return fmt.Errorf("fakes.notes.file %q: %w", c.File, err)
	}
	c.Text, c.File = string(b), ""
	return nil
}

func loadWith(t *testing.T, dir, fakesSection string) (*Config, error) {
	t.Helper()
	path := filepath.Join(dir, "doppel.json")
	body := `{"state":{"type":"sqlite"},"app":{"command":["app"]},"scenarios":{"default":{"command":["scenario"]}},"fakes":` + fakesSection + `}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestFakeDirConfig(t *testing.T) {
	remove, err := fakes.Register(fake.Kind{
		Name:   "notes",
		Config: func() fake.Config { return &notesConfig{} },
		Vars:   func(fake.Config) []string { return nil },
		Start:  func(fake.Config, *fake.Host) (fake.Instance, error) { return nil, fmt.Errorf("not started") },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer remove()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "long.txt"), []byte("a long answer"), 0o600); err != nil {
		t.Fatal(err)
	}
	fromFile, err := loadWith(t, dir, `{"notes":{"file":"long.txt"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := fromFile.Fakes["notes"].(*notesConfig); got.dir != dir || got.Text != "a long answer" {
		t.Fatalf("notes config %+v, want dir %s", got, dir)
	}
	inline, err := loadWith(t, t.TempDir(), `{"notes":{"text":"a long answer"}}`)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(fromFile.Fakes)
	b, _ := json.Marshal(inline.Fakes)
	if string(a) != string(b) || string(a) != `{"notes":{"text":"a long answer"}}` {
		t.Fatalf("file and inline sections marshal differently: %s and %s", a, b)
	}
	if _, err := loadWith(t, dir, `{"notes":{"file":"missing.txt"}}`); err == nil {
		t.Fatal("a missing file must be a config error")
	}

	plain, err := loadWith(t, dir, `{"stripe":{"webhook_path":"/webhooks/stripe"},"sms":{}}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.Fakes["stripe"].(fake.DirConfig); ok {
		t.Fatal("stripe's config should not implement DirConfig")
	}
	if got, _ := json.Marshal(plain.Fakes); string(got) != `{"stripe":{"webhook_path":"/webhooks/stripe"},"sms":{"provider":"twilio"}}` {
		t.Fatalf("fakes section marshals as %s", got)
	}
}
