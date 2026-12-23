package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
)

const DefaultFile = "doppel.json"

type Config struct {
	Runtime *Runtime `json:"runtime,omitempty"`

	Name      string              `json:"name"`
	State     State               `json:"state"`
	App       App                 `json:"app"`
	Snapshot  Snapshot            `json:"snapshot"`
	Run       RunSteps            `json:"run"`
	Scenarios map[string]Scenario `json:"scenarios"`
	Fakes     Fakes               `json:"fakes"`

	Files Files `json:"files"`

	Clock     string   `json:"clock"`
	ClockStep Duration `json:"clock_step"`

	ClockStepSet bool              `json:"-"`
	Seed         string            `json:"seed"`
	Streams      string            `json:"streams,omitempty"`
	Env          map[string]string `json:"env"`
	Limits       Limits            `json:"limits,omitzero"`
	Pool         Pool              `json:"pool,omitzero"`

	Dir string `json:"-"`
}

const (
	MaxConcurrentRunsLimit = 256
	MaxPoolSize            = 64
)

type Limits struct {
	MaxConcurrentRuns int `json:"max_concurrent_runs,omitempty"`
}

type Pool struct {
	Size int `json:"size,omitempty"`
}

type Runtime struct {
	Image string   `json:"image"`
	Env   []string `json:"env,omitempty"`
}

type State struct {
	Type string `json:"type"`

	Databases []string `json:"databases,omitempty"`

	Database string `json:"database,omitempty"`
}

type App struct {
	StartWithState bool              `json:"start_with_state,omitempty"`
	Command        []string          `json:"command"`
	Env            map[string]string `json:"env"`
	Ready          Ready             `json:"ready"`
	Host           string            `json:"host,omitempty"`
	Idle           Idle              `json:"idle,omitzero"`
}

type Idle struct {
	Wait    *bool    `json:"wait,omitempty"`
	Timeout Duration `json:"timeout,omitzero"`
}

func (i Idle) Waits() bool { return i.Wait == nil || *i.Wait }

var appHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

func checkAppHost(h string) error {
	switch {
	case !appHost.MatchString(h) || len(h) > 253:
		return fmt.Errorf("app.host %q must be a host name alone (lowercase letters, digits, hyphens and dots; no scheme, port or path), such as app.doppel.test", h)
	case net.ParseIP(h) != nil:
		return fmt.Errorf("app.host %q must be a name, not an IP address", h)
	case h == "localhost" || strings.HasSuffix(h, ".localhost"):
		return fmt.Errorf("app.host %q names this machine; choose a name such as app.doppel.test", h)
	case strings.HasPrefix(h, "doppel-fake-"):
		return fmt.Errorf("app.host %q is reserved for fakes' stable addresses", h)
	}
	return nil
}

type Ready struct {
	Path    string   `json:"path"`
	TCP     bool     `json:"tcp,omitempty"`
	Log     string   `json:"log,omitempty"`
	Timeout Duration `json:"timeout"`
}

type Snapshot struct {
	Setup []Command `json:"setup"`

	Seed []Command `json:"seed"`

	Inputs []string `json:"inputs,omitempty"`
}

type RunSteps struct {
	Setup         []Command `json:"setup"`
	SetupIsolated bool      `json:"setup_isolated,omitempty"`
}

func (r RunSteps) NeedsCheckoutLock() bool {
	return len(r.Setup) > 0 && !r.SetupIsolated
}

type Command []string

type Files struct {
	Dirs []string `json:"dirs,omitempty"`
}

type Scenario struct {
	StartEarly bool              `json:"start_early,omitempty"`
	Replay     string            `json:"replay,omitempty"`
	Command    Command           `json:"command"`
	Env        map[string]string `json:"env"`
	Timeout    Duration          `json:"timeout"`
	ExitCode   int               `json:"exit_code,omitempty"`
}

type Fakes = fakes.Configs

type Duration struct{ time.Duration }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string such as \"30s\"")
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	return Parse(data, filepath.Dir(abs), path)
}

func Parse(data []byte, dir, label string) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	c := Config{ClockStep: Duration{DefaultClockStep}}
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	c.Dir = dir
	var given struct {
		ClockStep *json.RawMessage `json:"clock_step"`
	}
	_ = json.Unmarshal(data, &given)
	c.ClockStepSet = given.ClockStep != nil
	if err := c.defaults(); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	return &c, nil
}

func (c *Config) defaults() error {
	if c.Name == "" {
		c.Name = filepath.Base(c.Dir)
	}
	switch c.State.Type {
	case "sqlite":
		if len(c.State.Databases) == 0 {
			c.State.Databases = []string{"app.db"}
		}
	case "postgres":
		if c.State.Database == "" {
			c.State.Database = "app"
		}
	case "":
		return fmt.Errorf("state.type is required (sqlite or postgres)")
	default:
		return fmt.Errorf("state.type %q is not supported (sqlite or postgres)", c.State.Type)
	}
	if len(c.App.Command) == 0 {
		return fmt.Errorf("app.command is required")
	}
	if c.Runtime != nil {
		if strings.TrimSpace(c.Runtime.Image) == "" || strings.HasPrefix(c.Runtime.Image, "-") {
			return fmt.Errorf("runtime.image must name a locally built container image")
		}
		for _, name := range c.Runtime.Env {
			if name == "" || strings.ContainsAny(name, "=\x00") || strings.HasPrefix(name, "DOPPEL_INTERNAL_") {
				return fmt.Errorf("runtime.env contains invalid or reserved name %q", name)
			}
		}
	}
	modes := 0
	if c.App.Ready.TCP {
		modes++
	}
	if c.App.Ready.Path != "" {
		modes++
	}
	if c.App.Ready.Log != "" {
		modes++
	}
	if modes > 1 {
		return fmt.Errorf("app.ready: set only one of path, tcp or log")
	}
	if modes == 0 {
		c.App.Ready.Path = "/"
	}
	if c.App.Ready.Path != "" && !strings.HasPrefix(c.App.Ready.Path, "/") {
		return fmt.Errorf("app.ready.path must start with /")
	}
	if c.App.Ready.Log != "" && strings.TrimSpace(c.App.Ready.Log) == "" {
		return fmt.Errorf("app.ready.log must contain a non-whitespace ready marker")
	}
	if c.App.Ready.Timeout.Duration == 0 {
		c.App.Ready.Timeout.Duration = 60 * time.Second
	}
	if c.App.Ready.Timeout.Duration < 0 {
		return fmt.Errorf("app.ready.timeout must be positive")
	}
	if c.App.Idle.Timeout.Duration == 0 {
		c.App.Idle.Timeout.Duration = 2 * time.Second
	}
	if c.App.Idle.Timeout.Duration < 0 {
		return fmt.Errorf("app.idle.timeout must be positive")
	}
	if c.App.Host != "" {
		if err := checkAppHost(c.App.Host); err != nil {
			return err
		}
	}
	if c.App.StartWithState && (c.State.Type != "postgres" || len(c.Run.Setup) != 0) {
		return fmt.Errorf("app.start_with_state requires postgres and no run.setup")
	}
	if len(c.Scenarios) == 0 {
		return fmt.Errorf("at least one scenario is required")
	}
	for name, s := range c.Scenarios {
		if (len(s.Command) == 0) == (s.Replay == "") {
			return fmt.Errorf("scenarios.%s needs exactly one of command or replay", name)
		}
		if s.StartEarly && len(s.Command) == 0 {
			return fmt.Errorf("scenarios.%s.start_early requires a command", name)
		}
		if s.ExitCode != 0 && len(s.Command) == 0 {
			return fmt.Errorf("scenarios.%s.exit_code requires a command; a replay lists the status it expects for each step", name)
		}
		if s.ExitCode < 0 {
			return fmt.Errorf("scenarios.%s.exit_code must not be negative", name)
		}
		if s.Timeout.Duration == 0 {
			s.Timeout.Duration = 5 * time.Minute
			c.Scenarios[name] = s
		}
		if s.Timeout.Duration < 0 {
			return fmt.Errorf("scenarios.%s.timeout must be positive", name)
		}
	}
	for _, cmd := range append(append([]Command{}, c.Snapshot.Setup...), c.Snapshot.Seed...) {
		if len(cmd) == 0 {
			return fmt.Errorf("snapshot commands must not be empty")
		}
	}
	for _, cmd := range c.Run.Setup {
		if len(cmd) == 0 {
			return fmt.Errorf("run.setup commands must not be empty")
		}
	}
	for _, pattern := range c.Snapshot.Inputs {
		if err := checkInput(pattern); err != nil {
			return fmt.Errorf("snapshot.inputs %q: %w", pattern, err)
		}
	}
	for _, dir := range c.Files.Dirs {
		if !filepath.IsLocal(filepath.FromSlash(dir)) {
			return fmt.Errorf("files.dirs entry %q must be a relative path inside DOPPEL_FILES_DIR", dir)
		}
	}
	for _, f := range c.Fakes {
		if d, ok := f.(fake.DirConfig); ok {
			d.SetDir(c.Dir)
		}
	}
	if err := c.Fakes.Check(); err != nil {
		return err
	}
	if c.Clock == "" {
		c.Clock = "2026-01-05T09:00:00Z"
	}
	if _, err := time.Parse(time.RFC3339, c.Clock); err != nil {
		return fmt.Errorf("clock: %w", err)
	}
	if err := checkClockStep(c.ClockStep.Duration); err != nil {
		return err
	}
	if c.Seed == "" {
		c.Seed = "doppel"
	}
	switch c.Streams {
	case "":
		c.Streams = "file"
	case "file", "request", "process":
	default:
		return fmt.Errorf(`streams: %q is not "file", "request" or "process"`, c.Streams)
	}
	if c.Limits.MaxConcurrentRuns < 0 || c.Limits.MaxConcurrentRuns > MaxConcurrentRunsLimit {
		return fmt.Errorf("limits.max_concurrent_runs must be between 0 and %d", MaxConcurrentRunsLimit)
	}
	if c.Pool.Size < 0 || c.Pool.Size > MaxPoolSize {
		return fmt.Errorf("pool.size must be between 0 and %d", MaxPoolSize)
	}
	return c.checkVariables()
}

func checkInput(pattern string) error {
	if strings.TrimSpace(pattern) == "" {
		return fmt.Errorf("must not be empty")
	}
	if path.IsAbs(pattern) || filepath.IsAbs(pattern) || filepath.VolumeName(pattern) != "" {
		return fmt.Errorf("must be relative to the config's directory")
	}
	if strings.ContainsRune(pattern, '\x00') {
		return fmt.Errorf("must not contain NUL bytes")
	}
	if strings.Contains(pattern, `\`) {
		return fmt.Errorf("use slash-separated paths")
	}
	for _, segment := range strings.Split(pattern, "/") {
		if segment == ".." {
			return fmt.Errorf("must stay within the config's directory")
		}
		if _, err := path.Match(segment, ""); err != nil {
			return fmt.Errorf("bad glob %q", segment)
		}
	}
	return nil
}

const (
	DefaultClockStep = time.Second
	MaxClockStep     = 24 * time.Hour
)

func checkClockStep(d time.Duration) error {
	switch {
	case d == 0:
		return nil
	case d < 0:
		return fmt.Errorf("clock_step must be positive, such as \"1s\", or \"0s\" for a fixed clock")
	case d%time.Millisecond != 0:
		return fmt.Errorf("clock_step %s must be a whole number of milliseconds", d)
	case d > MaxClockStep:
		return fmt.Errorf("clock_step %s is more than %s", d, MaxClockStep)
	}
	return nil
}
func (c *Config) ClockTime() time.Time {
	t, _ := time.Parse(time.RFC3339, c.Clock)
	return t
}

func (c *Config) DefaultScenario() (string, error) {
	if _, ok := c.Scenarios["default"]; ok {
		return "default", nil
	}
	if len(c.Scenarios) == 1 {
		for name := range c.Scenarios {
			return name, nil
		}
	}
	return "", fmt.Errorf("several scenarios and none is named \"default\"; pass --scenario")
}
