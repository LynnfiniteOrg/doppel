package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/sms"
)

func TestDoppelVariableReferences(t *testing.T) {
	const src = `{
		"state":{"type":"sqlite"},
		"env":{"DB_NAME":"${DOPPEL_SQLITE_PATH}", "DOPPEL_LOCAL":"test"},
		"app":{"command":["python","$DOPPEL_LOCAL"],"env":{"PORT":"$DOPPEL_PORT"}},
		"snapshot":{"setup":[["setup","$DOPPEL_STATE_DIR"]],"seed":[["seed","$DOPPEL_APP_URL"]]},
		"run":{"setup":[["setup","$DOPPEL_FILES_DIR"]]},
		"scenarios":{"default":{"command":["$DOPPEL_SCRIPT","$UNSET"],"env":{"DOPPEL_SCRIPT":"$DOPPEL_EXTERNAL"}}}
	}`
	t.Setenv("DOPPEL_EXTERNAL", "script")
	dir := t.TempDir()
	if _, err := Parse([]byte(src), dir, "example"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"DOPPEL_SQLITE_PATH", "DOPPEL_LOCAL", "DOPPEL_PORT", "DOPPEL_STATE_DIR", "DOPPEL_APP_URL", "DOPPEL_FILES_DIR", "DOPPEL_SCRIPT", "DOPPEL_EXTERNAL"} {
		bad := strings.Replace(src, "$"+key, "$DOPPEL_MISSPELLED", 1)
		bad = strings.Replace(bad, "${"+key+"}", "${DOPPEL_MISSPELLED}", 1)
		if _, err := Parse([]byte(bad), dir, "example"); err == nil || !strings.Contains(err.Error(), "DOPPEL_MISSPELLED") {
			t.Errorf("misspelled %s: %v", key, err)
		}
	}
}

func TestReadinessModes(t *testing.T) {
	for _, tc := range []struct {
		ready string
		valid bool
	}{
		{`{}`, true}, {`{"tcp":true}`, true}, {`{"log":"APP_READY"}`, true},
		{`{"path":"/health","tcp":true}`, false},
		{`{"log":"APP_READY","tcp":true}`, false},
		{`{"log":"APP_READY","path":"/health"}`, false},
		{`{"log":"   "}`, false}, {`{"timeout":"-1s"}`, false},
	} {
		t.Run(tc.ready, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "doppel.json")
			body := `{"state":{"type":"sqlite"},"app":{"command":["app"],"ready":` + tc.ready + `},"scenarios":{"default":{"command":["scenario"]}}}`
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := Load(path)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
			if err == nil && (c.App.Ready.TCP || c.App.Ready.Log != "") && c.App.Ready.Path != "" {
				t.Fatal("non-HTTP readiness acquired a default HTTP path")
			}
		})
	}
}

func TestIdleConfiguration(t *testing.T) {
	for _, tc := range []struct {
		idle    string
		waits   bool
		timeout time.Duration
		valid   bool
	}{
		{``, true, 2 * time.Second, true},
		{`,"idle":{}`, true, 2 * time.Second, true},
		{`,"idle":{"wait":false}`, false, 2 * time.Second, true},
		{`,"idle":{"wait":true,"timeout":"5s"}`, true, 5 * time.Second, true},
		{`,"idle":{"timeout":"-1s"}`, false, 0, false},
		{`,"idle":{"quiet":"50ms"}`, false, 0, false},
	} {
		t.Run(tc.idle, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "doppel.json")
			body := `{"state":{"type":"sqlite"},"app":{"command":["app"]` + tc.idle + `},"scenarios":{"default":{"command":["scenario"]}}}`
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := Load(path)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
			if err == nil && (c.App.Idle.Waits() != tc.waits || c.App.Idle.Timeout.Duration != tc.timeout) {
				t.Fatalf("waits %v, timeout %s", c.App.Idle.Waits(), c.App.Idle.Timeout.Duration)
			}
		})
	}
}

func TestHTTPFakeConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, url string
		valid     bool
	}{
		{"quotes", "https://api.example.test", true}, {"quotes_2", "http://127.0.0.1:1234", true},
		{"../escape", "http://localhost", false}, {"mail", "http://localhost", false}, {"sms", "http://localhost", false}, {"UPPER", "http://localhost", false},
		{"quotes", "https://user:pass@example.test", false}, {"quotes", "file:///etc/passwd", false},
		{"quotes", "https://example.test/base", false}, {"quotes", "https://example.test?secret=x", false},
	} {
		t.Run(tc.name+tc.url, func(t *testing.T) {
			cfg := `{"state":{"type":"sqlite"},"app":{"command":["app"]},"scenarios":{"default":{"command":["scenario"]}},"fakes":{"http":{"` + tc.name + `":{"url":"` + tc.url + `"}}}}`
			path := filepath.Join(t.TempDir(), "doppel.json")
			if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if (err == nil) != tc.valid {
				t.Fatalf("valid %v, err %v", tc.valid, err)
			}
		})
	}
}

func TestSMSFakeConfiguration(t *testing.T) {
	for _, tc := range []struct {
		fake, provider string
		valid          bool
	}{
		{`{"sms":{}}`, "twilio", true}, {`{"sms":{"provider":"twilio"}}`, "twilio", true}, {`{"sms":{"provider":"vonage"}}`, "", false},
	} {
		path := filepath.Join(t.TempDir(), "doppel.json")
		data := `{"state":{"type":"sqlite"},"app":{"command":["app"]},"scenarios":{"default":{"command":["scenario"]}},"fakes":` + tc.fake + `}`
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(path)
		if (err == nil) != tc.valid || (err == nil && c.Fakes["sms"].(*sms.Config).Provider != tc.provider) {
			t.Fatalf("%s: provider %v, err %v", tc.fake, c, err)
		}
	}
}

func TestScenarioExecutionModes(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		valid    bool
	}{
		{`{"replay":"session.json"}`, true}, {`{"command":["node","scenario.js"]}`, true},
		{`{}`, false}, {`{"command":["node"],"replay":"session.json"}`, false},
		{`{"replay":"session.json","timeout":"-1s"}`, false},
	} {
		path := filepath.Join(t.TempDir(), "doppel.json")
		data := `{"state":{"type":"sqlite"},"app":{"command":["app"]},"scenarios":{"default":` + tc.scenario + `}}`
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if (err == nil) != tc.valid {
			t.Fatalf("%s: valid=%v err=%v", tc.scenario, tc.valid, err)
		}
	}
}

func TestSnapshotInputPatterns(t *testing.T) {
	for _, pattern := range []string{"", " ", "/absolute", "../outside", "a/../outside", "bad[", "bad\x00path", `dir\file`} {
		if err := checkInput(pattern); err == nil {
			t.Errorf("accepted %q", pattern)
		}
	}
	for _, pattern := range []string{"seed.py", "src/**/*.py", "fixtures/[ab]?.json", ".env", "."} {
		if err := checkInput(pattern); err != nil {
			t.Errorf("rejected %q: %v", pattern, err)
		}
	}
}

func TestFilesDirs(t *testing.T) {
	for _, tc := range []struct {
		dirs  string
		valid bool
	}{
		{`[]`, true}, {`["uploads"]`, true}, {`["exports/csv", "receipts"]`, true}, {`["a/../b"]`, true},
		{`[""]`, false}, {`["/abs"]`, false}, {`["../escape"]`, false}, {`["a/../../b"]`, false},
	} {
		t.Run(tc.dirs, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "doppel.json")
			body := `{"state":{"type":"sqlite"},"app":{"command":["app"]},"scenarios":{"default":{"command":["scenario"]}},"files":{"dirs":` + tc.dirs + `}}`
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
		})
	}
}

func TestAppHost(t *testing.T) {
	for host, valid := range map[string]bool{
		"app.doppel.test": true, "doppel-app": true, "ghost.test": true, "a1.b-2.test": true,
		"App.Test": false, "http://app.test": false, "app.test:80": false, "app.test/x": false,
		"127.0.0.1": false, "localhost": false, "app.localhost": false, "doppel-fake-stripe": false,
		"-app.test": false, "app..test": false, "app_1.test": false,
	} {
		t.Run(host, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "doppel.json")
			body := `{"state":{"type":"sqlite"},"app":{"command":["app"],"host":"` + host + `"},"scenarios":{"default":{"command":["scenario"]}}}`
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); (err == nil) != valid {
				t.Fatalf("valid=%v, error=%v", valid, err)
			}
		})
	}
}

func TestStreams(t *testing.T) {
	for value, want := range map[string]string{`""`: "file", `"file"`: "file", `"request"`: "request", `"process"`: "process", `"thread"`: "", `"Request"`: ""} {
		t.Run(value, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "doppel.json")
			body := `{"state":{"type":"sqlite"},"app":{"command":["app"]},"scenarios":{"default":{"command":["scenario"]}},"streams":` + value + `}`
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := Load(path)
			if want == "" {
				if err == nil {
					t.Fatalf("streams %s was accepted", value)
				}
				return
			}
			if err != nil || c.Streams != want {
				t.Fatalf("streams %s: %v, %v", value, c, err)
			}
		})
	}
}

func TestClockStep(t *testing.T) {
	for _, tc := range []struct {
		step  string
		want  time.Duration
		valid bool
	}{
		{``, DefaultClockStep, true}, {`,"clock":"2026-03-01T00:00:00Z"`, DefaultClockStep, true}, {`,"clock_step":"1s"`, time.Second, true}, {`,"clock_step":"500ms"`, 500 * time.Millisecond, true},
		{`,"clock_step":"1ms"`, time.Millisecond, true}, {`,"clock_step":"24h"`, 24 * time.Hour, true},
		{`,"clock_step":"0s"`, 0, true},
		{`,"clock_step":"-1s"`, 0, false}, {`,"clock_step":"1500us"`, 0, false}, {`,"clock_step":"25h"`, 0, false},
		{`,"clock_step":"soon"`, 0, false}, {`,"clock_step":1000`, 0, false},
	} {
		t.Run(tc.step, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "doppel.json")
			body := `{"state":{"type":"sqlite"},"app":{"command":["app"]},"scenarios":{"default":{"command":["scenario"]}}` + tc.step + `}`
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := Load(path)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
			if err == nil && c.ClockStep.Duration != tc.want {
				t.Fatalf("clock_step = %s, want %s", c.ClockStep.Duration, tc.want)
			}
		})
	}
}

func TestLimitsAndPoolConfiguration(t *testing.T) {
	for _, tc := range []struct {
		extra     string
		wantLimit int
		wantPool  int
		valid     bool
	}{
		{``, 0, 0, true},
		{`,"limits":{"max_concurrent_runs":4},"pool":{"size":2}`, 4, 2, true},
		{`,"limits":{"max_concurrent_runs":256},"pool":{"size":64}`, 256, 64, true},
		{`,"limits":{"max_concurrent_runs":-1}`, 0, 0, false},
		{`,"limits":{"max_concurrent_runs":257}`, 0, 0, false},
		{`,"pool":{"size":-1}`, 0, 0, false},
		{`,"pool":{"size":65}`, 0, 0, false},
		{`,"limits":{"unknown":1}`, 0, 0, false},
		{`,"pool":{"unknown":1}`, 0, 0, false},
	} {
		t.Run(tc.extra, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "doppel.json")
			body := `{"state":{"type":"sqlite"},"app":{"command":["app"]},"scenarios":{"default":{"command":["scenario"]}}` + tc.extra + `}`
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := Load(path)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
			if err == nil && (c.Limits.MaxConcurrentRuns != tc.wantLimit || c.Pool.Size != tc.wantPool) {
				t.Fatalf("limits=%+v pool=%+v", c.Limits, c.Pool)
			}
		})
	}
}

func TestAppStartWithState(t *testing.T) {
	valid := `{"state":{"type":"postgres","database":"test"},"app":{"command":["app"],"start_with_state":true},"scenarios":{"read":{"command":["probe"]}}}`
	c, err := Parse([]byte(valid), t.TempDir(), "example")
	if err != nil || !c.App.StartWithState {
		t.Fatalf("invalid start_with_state: %v", err)
	}
	for _, invalid := range []string{
		strings.Replace(valid, `"type":"postgres","database":"test"`, `"type":"sqlite"`, 1),
		strings.Replace(valid, `"app":`, `"run":{"setup":[["migrate"]]},"app":`, 1),
	} {
		if _, err := Parse([]byte(invalid), t.TempDir(), "example"); err == nil || !strings.Contains(err.Error(), "start_with_state") {
			t.Fatalf("accepted %s or wrong error: %v", invalid, err)
		}
	}
}

func TestSetupIsolationAndEarlyCommands(t *testing.T) {
	valid := `{"state":{"type":"sqlite"},"app":{"command":["app"]},"run":{"setup":[["migrate"]],"setup_isolated":true},"scenarios":{"read":{"command":["probe"],"start_early":true}}}`
	c, err := Parse([]byte(valid), t.TempDir(), "example")
	if err != nil {
		t.Fatal(err)
	}
	if c.Run.NeedsCheckoutLock() || !c.Scenarios["read"].StartEarly {
		t.Fatal("opt-in settings ignored")
	}
	c.Run.SetupIsolated = false
	if !c.Run.NeedsCheckoutLock() {
		t.Fatal("unisolated setup needs a lock")
	}
	c.Run.Setup = nil
	if c.Run.NeedsCheckoutLock() {
		t.Fatal("a run without setup should not block")
	}
	replay := strings.Replace(valid, `"command":["probe"]`, `"replay":"events.json"`, 1)
	if _, err := Parse([]byte(replay), t.TempDir(), "example"); err == nil || !strings.Contains(err.Error(), "start_early") {
		t.Fatalf("early replay: %v", err)
	}
}
