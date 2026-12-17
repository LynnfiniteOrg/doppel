package s3

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type Config struct {
	fake.Routing
	Buckets []string `json:"buckets"`
}

func (c *Config) Check([]string) error {
	for _, b := range c.Buckets {
		if !ValidBucket(b) {
			return fmt.Errorf("fakes.s3.buckets entry %q is not a valid S3 bucket name", b)
		}
	}
	return nil
}

var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func ValidBucket(name string) bool {
	return bucketName.MatchString(name) && !strings.Contains(name, "..")
}

var Kind = fake.Kind{
	Name: "s3",
	Hosts: func(fake.Config) []string {
		return []string{"s3.amazonaws.com", "*.s3.amazonaws.com", "s3.*.amazonaws.com", "*.s3.*.amazonaws.com"}
	},
	Config: func() fake.Config { return &Config{} },
	Vars:   func(fake.Config) []string { return []string{"DOPPEL_FAKE_S3_URL"} },
	Start: func(cfg fake.Config, h *fake.Host) (fake.Instance, error) {
		f, err := New(filepath.Join(h.Dir, "s3"), cfg.(*Config).Buckets, h.Clock, h.Recorder, h.Activity)
		if err != nil {
			return nil, err
		}
		url, err := h.Serve(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return &instance{Fake: f, env: map[string]string{"DOPPEL_FAKE_S3_URL": url}}, nil
	},
	Entries: func(c record.Call) (string, []map[string]any, bool) {
		return "", nil, isObjectWrite(c)
	},
	Files: func(fakesDir string) (map[string]files.File, error) {
		return Objects(filepath.Join(fakesDir, "s3"))
	},
}

type instance struct {
	*Fake
	env map[string]string
}

func (i *instance) Env() map[string]string { return i.env }

func isObjectWrite(c record.Call) bool {
	if c.Service != "s3" || c.Kind != record.Request || c.Status >= 300 {
		return false
	}
	_, key, _ := strings.Cut(strings.TrimPrefix(c.Path, "/"), "/")
	if key == "" {
		return false
	}
	q, _ := c.Query.(map[string]any)
	switch c.Method {
	case "PUT":
		return true
	case "DELETE":
		_, hasUploadID := q["uploadId"]
		return !hasUploadID
	case "POST":
		_, hasUploads := q["uploads"]
		_, hasUploadID := q["uploadId"]
		return hasUploads || hasUploadID
	}
	return false
}
