package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func realtimeApp(t *testing.T, file, old, replacement string) string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("e2e: node is not installed; skipping")
	}
	dir := filepath.Join(t.TempDir(), "realtime")
	src := filepath.Join(repoRoot, "e2e", "testdata", "realtime")
	if err := copyTree(src, dir); err != nil {
		t.Fatal(err)
	}
	if file != "" {
		target := filepath.Join(dir, filepath.FromSlash(file))
		data, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data, []byte(old)) {
			t.Fatalf("%s no longer contains %q", file, old)
		}
		if err := os.WriteFile(target, bytes.Replace(data, []byte(old), []byte(replacement), 1), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRealtimeControlUnchangedAndDiff(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.realtime.json"}
	e := &env{t: t, b: b, app: realtimeApp(t, "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	same := realtimeApp(t, "", "", "")

	plain := e.check(1, "--code", same)
	if !plain.Changed || plain.Diff.Equal || plain.Control != nil || len(plain.Diff.Responses) == 0 {
		t.Fatalf("without --control, noisy realtime app must exit 1 with response diffs: %+v", plain)
	}

	for _, tc := range []struct {
		mode string
		args []string
	}{
		{"auto", []string{"--control=auto"}},
		{"always", []string{"--control=always", "--keep"}},
	} {
		c := e.check(0, append([]string{"--code", same}, tc.args...)...)
		if c.Changed || !c.Diff.Equal || c.ControlMode != tc.mode || !c.ControlChangedOutcome || c.Control == nil || !c.Control.OK {
			t.Fatalf("%v: unchanged noisy realtime app must exit 0: %+v", tc.args, c)
		}
		noise := strings.Join(c.Diff.Noise, "\n")
		for _, want := range []string{
			"responses: /socket.io/ realtime.polling",
			"responses: /socket.io/ query.sid",
			"responses: /socket.io/ query.t",
			"responses: /socket.io/ realtime.sid",
			"responses: /socket.io/ realtime.keepalive",
			"responses: /events sse.stream",
			"responses: /events sse.comments",
			"responses: /events sse.id",
			"responses: GET /assets/* (order)",
		} {
			if !strings.Contains(noise, want) {
				t.Fatalf("%v: expected noise %q in %v", tc.args, want, c.Diff.Noise)
			}
		}

		if tc.mode == "always" {
			var d diffOut
			e.ok(&d, "diff", c.Forks[0], c.Forks[1], "--control", c.Forks[2])
			if !d.Equal || len(d.Responses) != 0 || len(d.Noise) == 0 {
				t.Fatalf("doppel diff --control must report equal with noise: %+v", d)
			}
			e.ok(nil, append([]string{"rm"}, c.Forks...)...)
		}
	}
}

func TestRealtimeControlCatchesRegressions(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.realtime.json"}
	base := realtimeApp(t, "", "", "")

	cases := []struct {
		name        string
		file        string
		old         string
		replacement string
		verify      func(t *testing.T, c checkOut)
	}{
		{
			name:        "ChangedSocketIOPayloadField",
			file:        "realtime/server.mjs",
			old:         "const HEARTBEAT_STATUS = 1;",
			replacement: "const HEARTBEAT_STATUS = 0;",
			verify: func(t *testing.T, c checkOut) {
				if len(c.Diff.Responses) != 1 || c.Diff.Responses[0]["change"] != "changed" {
					t.Fatalf("want 1 changed response for heartbeat status 1->0, got: %+v", c.Diff.Responses)
				}
				raw, _ := json.Marshal(c.Diff.Responses[0]["fields"])
				if !strings.Contains(string(raw), "payload.status") {
					t.Fatalf("want payload.status diff field, got: %s", raw)
				}
			},
		},
		{
			name:        "MissingSocketIOEvent",
			file:        "realtime/server.mjs",
			old:         "const INCLUDE_UPTIME_EVENT = true;",
			replacement: "const INCLUDE_UPTIME_EVENT = false;",
			verify: func(t *testing.T, c checkOut) {
				if len(c.Diff.Responses) != 1 || c.Diff.Responses[0]["change"] != "only_in_a" {
					t.Fatalf("want 1 only_in_a response for missing uptime event, got: %+v", c.Diff.Responses)
				}
			},
		},
		{
			name:        "ExtraSocketIOEvent",
			file:        "realtime/server.mjs",
			old:         "const EXTRA_SOCKET_EVENT = false;",
			replacement: "const EXTRA_SOCKET_EVENT = true;",
			verify: func(t *testing.T, c checkOut) {
				if len(c.Diff.Responses) != 1 || c.Diff.Responses[0]["change"] != "only_in_b" {
					t.Fatalf("want 1 only_in_b response for extra alert event, got: %+v", c.Diff.Responses)
				}
			},
		},
		{
			name:        "ChangedSocketIOEventName",
			file:        "realtime/server.mjs",
			old:         `const HEARTBEAT_EVENT_NAME = "heartbeat";`,
			replacement: `const HEARTBEAT_EVENT_NAME = "heartbeat_v2";`,
			verify: func(t *testing.T, c checkOut) {
				if len(c.Diff.Responses) == 0 {
					t.Fatalf("changed event name must produce response diffs: %+v", c.Diff)
				}
				raw, _ := json.Marshal(c.Diff.Responses)
				if !strings.Contains(string(raw), "heartbeat_v2") {
					t.Fatalf("want heartbeat_v2 in response diffs, got: %s", raw)
				}
			},
		},
		{
			name:        "SocketIOHTTP500Error",
			file:        "realtime/server.mjs",
			old:         "const SOCKET_ERROR_ON_POLL = false;",
			replacement: "const SOCKET_ERROR_ON_POLL = true;",
			verify: func(t *testing.T, c checkOut) {
				raw, _ := json.Marshal(c.Diff.Responses)
				if !strings.Contains(string(raw), `"status":500`) {
					t.Fatalf("HTTP 500 on /socket.io/ must be reported verbatim: %s", raw)
				}
			},
		},
		{
			name:        "ChangedSSEDataPayload",
			file:        "realtime/server.mjs",
			old:         `const SSE_STATUS_VALUE = "up";`,
			replacement: `const SSE_STATUS_VALUE = "down";`,
			verify: func(t *testing.T, c checkOut) {
				if len(c.Diff.Responses) != 1 || c.Diff.Responses[0]["change"] != "changed" {
					t.Fatalf("want 1 changed SSE response, got: %+v", c.Diff.Responses)
				}
				raw, _ := json.Marshal(c.Diff.Responses[0]["fields"])
				if !strings.Contains(string(raw), "data.status") {
					t.Fatalf("want data.status diff field, got: %s", raw)
				}
			},
		},
		{
			name:        "MissingSSEReconnect",
			file:        "realtime/server.mjs",
			old:         "const sseSplit = true;",
			replacement: "const sseSplit = false;",
			verify: func(t *testing.T, c checkOut) {
				raw, _ := json.Marshal(c.Diff.Responses)
				if !strings.Contains(string(raw), `"path":"connection"`) {
					t.Fatalf("missing SSE reconnect should be visible: %s", raw)
				}
			},
		},
		{
			name:        "ChangedStaticAssetBodyWhenReordered",
			file:        "realtime/server.mjs",
			old:         `const APP_JS_BODY = 'export const appVersion = "1.0.0";\nconsole.log("realtime app ready");\n';`,
			replacement: `const APP_JS_BODY = 'export const appVersion = "2.0.0";\nconsole.log("realtime app broken");\n';`,
			verify: func(t *testing.T, c checkOut) {
				if len(c.Diff.Responses) != 1 || c.Diff.Responses[0]["change"] != "changed" {
					t.Fatalf("want 1 changed response for modified /assets/app.js, got: %+v", c.Diff.Responses)
				}
				aSide, _ := c.Diff.Responses[0]["a"].(map[string]any)
				if aSide["path"] != "/assets/app.js" {
					t.Fatalf("want /assets/app.js diff, got: %+v", c.Diff.Responses[0])
				}
			},
		},
		{
			name:        "ReorderedMutatingPOSTRequests",
			file:        "realtime/scenario.mjs",
			old:         "const SWAP_MUTATING_POSTS = false;",
			replacement: "const SWAP_MUTATING_POSTS = true;",
			verify: func(t *testing.T, c checkOut) {
				if len(c.Diff.Responses) == 0 {
					t.Fatalf("reordered mutating POSTs must produce response diffs: %+v", c.Diff)
				}
				raw, _ := json.Marshal(c.Diff.Responses)
				if !strings.Contains(string(raw), "/api/actions/") {
					t.Fatalf("want /api/actions/ response diff, got: %s", raw)
				}
			},
		},
		{
			name:        "MalformedNonEIOQueryParam",
			file:        "realtime/scenario.mjs",
			old:         "const EXTRA_MALFORMED_EIO = false;",
			replacement: "const EXTRA_MALFORMED_EIO = true;",
			verify: func(t *testing.T, c checkOut) {
				if len(c.Diff.Responses) != 1 || c.Diff.Responses[0]["change"] != "only_in_b" {
					t.Fatalf("want 1 only_in_b for non-EIO query param call, got: %+v", c.Diff.Responses)
				}
				raw, _ := json.Marshal(c.Diff.Responses[0])
				if !strings.Contains(string(raw), `"EIO":"99"`) {
					t.Fatalf("want verbatim EIO=99 call in diff, got: %s", raw)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			branch := realtimeApp(t, tc.file, tc.old, tc.replacement)
			sub := &env{t: t, b: b, app: base, store: filepath.Join(t.TempDir(), "store")}
			c := sub.check(1, "--code", branch, "--control=auto")
			if !c.Changed || c.Diff.Equal || c.Control == nil {
				t.Fatalf("%s: regression must exit 1 with diff even with --control=auto: %+v", tc.name, c)
			}
			tc.verify(t, c)
		})
	}
}
