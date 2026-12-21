package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func eioCall(method, eio, sid, tok string, extra map[string]any, status int, req, resp any) record.Call {
	q := map[string]any{"EIO": eio, "transport": "polling"}
	if tok != "" {
		q["t"] = tok
	}
	if sid != "" {
		q["sid"] = sid
	}
	for k, v := range extra {
		q[k] = v
	}
	return record.Call{
		Service:  "app",
		Kind:     record.Response,
		Method:   method,
		Path:     "/socket.io/",
		Query:    q,
		Request:  req,
		Status:   status,
		Response: resp,
	}
}

func eio3Frame(packets ...string) string {
	var b strings.Builder
	for _, p := range packets {
		units := len(utf16.Encode([]rune(p)))
		fmt.Fprintf(&b, "%d:%s", units, p)
	}
	return b.String()
}

func sseCall(path string, status int, body string, withHeader bool) record.Call {
	c := record.Call{
		Service:  "app",
		Kind:     record.Response,
		Method:   "GET",
		Path:     path,
		Status:   status,
		Response: body,
	}
	if withHeader {
		c.Traffic = &record.Traffic{
			Path:            path,
			ResponseHeaders: http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}},
			ResponseBody:    []byte(body),
		}
	}
	return c
}

func assetCall(method, path string, status int, body any) record.Call {
	return record.Call{
		Service:  "app",
		Kind:     record.Response,
		Method:   method,
		Path:     path,
		Status:   status,
		Response: body,
	}
}

func TestRealtimeEIOv4PollingUnchangedAndRegressions(t *testing.T) {

	sideA := func() *Side {
		sid := "eio_sid_alpha"
		return &Side{
			Name: "a",
			Calls: []record.Call{
				eioCall("GET", "4", "", "tA0", nil, 200, nil, `0{"sid":"`+sid+`","upgrades":["websocket"],"pingInterval":25000,"pingTimeout":20000}`),
				eioCall("POST", "4", sid, "tA1", nil, 200, "40", "ok"),
				eioCall("GET", "4", sid, "tA2", nil, 200, nil, "40{\"sid\":\"sio_a\"}\x1e42[\"monitorList\",[{\"id\":1,\"name\":\"API\"}]]\x1e2"),
				eioCall("POST", "4", sid, "tA3", nil, 200, "3\x1e42[\"subscribe\",{\"room\":\"main\"}]", "ok"),
				eioCall("GET", "4", sid, "tA4", nil, 200, nil, "42[\"heartbeat\",{\"id\":1,\"status\":1,\"ping\":12.5,\"time\":\"2026-05-01T01:00:01Z\"}]\x1e6"),
			},
		}
	}

	sideC := func() *Side {
		sid := "eio_sid_control"
		return &Side{
			Name: "c",
			Calls: []record.Call{
				eioCall("GET", "4", "", "tC0", nil, 200, nil, `0{"sid":"`+sid+`","upgrades":["websocket"],"pingInterval":25000,"pingTimeout":20000}`),
				eioCall("POST", "4", sid, "tC1", nil, 200, "40", "ok"),
				eioCall("GET", "4", sid, "tC2", nil, 200, nil, `40{"sid":"sio_c"}`),
				eioCall("GET", "4", sid, "tC3", nil, 200, nil, "2"),
				eioCall("POST", "4", sid, "tC4", nil, 200, "3", "ok"),
				eioCall("GET", "4", sid, "tC5", nil, 200, nil, `42["monitorList",[{"id":1,"name":"API"}]]`),
				eioCall("POST", "4", sid, "tC6", nil, 200, `42["subscribe",{"room":"main"}]`, "ok"),
				eioCall("GET", "4", sid, "tC7", nil, 200, nil, "6"),
				eioCall("GET", "4", sid, "tC8", nil, 200, nil, `42["heartbeat",{"id":1,"status":1,"ping":38.2,"time":"2026-05-01T02:15:09Z"}]`),
				eioCall("GET", "4", sid, "tC9", nil, 200, nil, "5"),
			},
		}
	}

	sideB := func() *Side {
		sid := "eio_sid_branch"
		return &Side{
			Name: "b",
			Calls: []record.Call{
				eioCall("GET", "4", "", "tB0", nil, 200, nil, `0{"sid":"`+sid+`","upgrades":["websocket"],"pingInterval":25000,"pingTimeout":20000}`),
				eioCall("POST", "4", sid, "tB1", nil, 200, "40", "ok"),
				eioCall("POST", "4", sid, "tB2", nil, 200, `42["subscribe",{"room":"main"}]`, "ok"),
				eioCall("GET", "4", sid, "tB3", nil, 200, nil, "40{\"sid\":\"sio_b\"}\x1e2\x1e42[\"monitorList\",[{\"id\":1,\"name\":\"API\"}]]\x1e42[\"heartbeat\",{\"id\":1,\"status\":1,\"ping\":24.9,\"time\":\"2026-05-01T03:44:55Z\"}]"),
				eioCall("POST", "4", sid, "tB4", nil, 200, "3", "ok"),
				eioCall("GET", "4", sid, "tB5", nil, 200, nil, "6"),
			},
		}
	}

	if r := Compare(sideA(), sideB(), nil); r.Equal || len(r.Responses) == 0 {
		t.Fatalf("without control, noisy EIO polling must differ: %+v", r)
	}

	r := Compare(sideA(), sideB(), sideC())
	if !r.Equal || len(r.Responses) != 0 || len(r.Warnings) != 0 {
		t.Fatalf("unchanged noisy EIO v4 polling must be equal: equal=%v responses=%+v warnings=%v", r.Equal, r.Responses, r.Warnings)
	}
	noiseJoined := strings.Join(r.Noise, "\n")
	for _, want := range []string{
		"responses: /socket.io/ realtime.polling",
		"responses: /socket.io/ query.sid",
		"responses: /socket.io/ query.t",
		"responses: /socket.io/ realtime.sid",
		"responses: /socket.io/ realtime.keepalive",
		"responses: GET /socket.io/ payload.ping",
		"responses: GET /socket.io/ payload.time",
	} {
		if !strings.Contains(noiseJoined, want) {
			t.Fatalf("expected noise %q in %v", want, r.Noise)
		}
	}

	t.Run("ChangedPayloadField", func(t *testing.T) {
		b := sideB()
		b.Calls[3].Response = strings.Replace(b.Calls[3].Response.(string), `"status":1`, `"status":0`, 1)
		res := Compare(sideA(), b, sideC())
		if res.Equal || len(res.Responses) != 1 || res.Responses[0].Change != "changed" {
			t.Fatalf("want 1 changed response for status 1->0, got: %+v", res.Responses)
		}
		if len(res.Responses[0].Fields) != 1 || res.Responses[0].Fields[0].Path != "payload.status" {
			t.Fatalf("want field payload.status, got: %+v", res.Responses[0].Fields)
		}
	})

	t.Run("MissingSocketIOEvent", func(t *testing.T) {
		b := sideB()
		b.Calls[3].Response = "40{\"sid\":\"sio_b\"}\x1e42[\"monitorList\",[{\"id\":1,\"name\":\"API\"}]]"
		res := Compare(sideA(), b, sideC())
		if res.Equal || len(res.Responses) != 1 || res.Responses[0].Change != "only_in_a" {
			t.Fatalf("want only_in_a for missing heartbeat, got: %+v", res.Responses)
		}
	})

	t.Run("ExtraSocketIOEvent", func(t *testing.T) {
		b := sideB()
		b.Calls[3].Response = b.Calls[3].Response.(string) + "\x1e42[\"alert\",{\"level\":\"warn\"}]"
		res := Compare(sideA(), b, sideC())
		if res.Equal || len(res.Responses) != 1 || res.Responses[0].Change != "only_in_b" {
			t.Fatalf("want only_in_b for extra alert event, got: %+v", res.Responses)
		}
	})

	t.Run("ChangedSocketIOEventName", func(t *testing.T) {
		b := sideB()
		b.Calls[3].Response = strings.Replace(b.Calls[3].Response.(string), `"heartbeat"`, `"heartbeat_v2"`, 1)
		res := Compare(sideA(), b, sideC())
		if res.Equal || len(res.Responses) == 0 {
			t.Fatalf("changed event name must be caught: %+v", res)
		}
	})

	t.Run("HTTP500OnSocketIO", func(t *testing.T) {
		b := sideB()
		b.Calls = append(b.Calls, eioCall("GET", "4", "eio_sid_branch", "tB6", nil, 500, nil, map[string]any{"error": "boom"}))
		res := Compare(sideA(), b, sideC())
		if res.Equal || len(res.Responses) != 1 || res.Responses[0].Change != "only_in_b" {
			t.Fatalf("HTTP 500 on /socket.io/ must be kept verbatim: %+v", res.Responses)
		}
		got, _ := res.Responses[0].B.(map[string]any)
		if got["status"] != 500 {
			t.Fatalf("want verbatim status 500, got: %+v", got)
		}
	})

	t.Run("MalformedPacketFallsBackToRaw", func(t *testing.T) {
		b := sideB()
		b.Calls = append(b.Calls, eioCall("GET", "4", "eio_sid_branch", "tB6", nil, 200, nil, "42[not-json"))
		res := Compare(sideA(), b, sideC())
		if res.Equal || len(res.Responses) != 1 {
			t.Fatalf("malformed EIO packet must fall back to raw diff: %+v", res.Responses)
		}
	})

	t.Run("NonEIOQueryParamFallsBackToStrict", func(t *testing.T) {
		b := sideB()
		b.Calls = append(b.Calls, eioCall("GET", "99", "eio_sid_branch", "tB6", nil, 200, nil, "6"))
		res := Compare(sideA(), b, sideC())
		if res.Equal || len(res.Responses) != 1 {
			t.Fatalf("non-EIO query param must not be stripped: %+v", res.Responses)
		}
	})

	t.Run("ExtraQueryParamChangeIsCaught", func(t *testing.T) {
		a := sideA()
		c := sideC()
		b := sideB()
		a.Calls[0].Query.(map[string]any)["room"] = "prod"
		c.Calls[0].Query.(map[string]any)["room"] = "prod"
		b.Calls[0].Query.(map[string]any)["room"] = "staging"
		res := Compare(a, b, c)
		if res.Equal || len(res.Responses) == 0 {
			t.Fatalf("changed non-volatile query param must be caught: %+v", res)
		}
	})

	t.Run("UnexpectedPOSTResponseIsCaught", func(t *testing.T) {
		b := sideB()
		b.Calls[4].Response = "error"
		res := Compare(sideA(), b, sideC())
		if res.Equal || len(res.Responses) == 0 {
			t.Fatalf("non-'ok' POST response must be caught: %+v", res)
		}
	})

	t.Run("ReorderedMutatingSocketIOPOSTIsCaught", func(t *testing.T) {
		b := sideB()

		b.Calls[1], b.Calls[2] = b.Calls[2], b.Calls[1]
		res := Compare(sideA(), b, sideC())
		if res.Equal || len(res.Responses) == 0 {
			t.Fatalf("reordered POST Socket.IO uploads must be caught: %+v", res)
		}
	})

	t.Run("DeterministicEIOStaysStrict", func(t *testing.T) {

		a1, a2 := sideA(), sideA()
		a2.Name = "c"
		b := sideA()
		b.Name = "b"
		b.Calls = append(b.Calls, eioCall("GET", "4", "eio_sid_alpha", "tA5", nil, 200, nil, "6"))
		res := Compare(a1, b, a2)
		if res.Equal || len(res.Responses) != 1 {
			t.Fatalf("deterministic EIO polling must not strip extra keepalives: %+v", res)
		}
	})
}

func TestRealtimeEIOv3LengthPrefixedFraming(t *testing.T) {

	mkSide := func(name, sid, tokPrefix string, split bool, pingVal string, extraPing bool) *Side {
		open := `0{"sid":"` + sid + `","upgrades":["websocket"],"pingInterval":25000,"pingTimeout":5000}`
		ev1 := `42["status",{"msg":"ok 🚀","ping":` + pingVal + `}]`
		ev2 := `42/admin,["notice",{"active":true}]`
		var calls []record.Call
		if !split {
			calls = append(calls,
				eioCall("GET", "3", "", tokPrefix+"0", nil, 200, nil, eio3Frame(open, "40", "2")),
				eioCall("POST", "3", sid, tokPrefix+"1", nil, 200, eio3Frame("3"), "ok"),
				eioCall("GET", "3", sid, tokPrefix+"2", nil, 200, nil, eio3Frame(ev1, ev2, "6")),
			)
		} else {
			calls = append(calls,
				eioCall("GET", "3", "", tokPrefix+"0", nil, 200, nil, eio3Frame(open)),
				eioCall("GET", "3", sid, tokPrefix+"1", nil, 200, nil, eio3Frame("40")),
				eioCall("GET", "3", sid, tokPrefix+"2", nil, 200, nil, eio3Frame(ev1)),
				eioCall("GET", "3", sid, tokPrefix+"3", nil, 200, nil, eio3Frame("6")),
				eioCall("GET", "3", sid, tokPrefix+"4", nil, 200, nil, eio3Frame(ev2)),
			)
		}
		if extraPing {
			calls = append(calls,
				eioCall("GET", "3", sid, tokPrefix+"9", nil, 200, nil, eio3Frame("2")),
				eioCall("POST", "3", sid, tokPrefix+"10", nil, 200, eio3Frame("3"), "ok"),
			)
		}
		return &Side{Name: name, Calls: calls}
	}

	a := mkSide("a", "v3_sid_a", "tA", false, "11", false)
	c := mkSide("c", "v3_sid_c", "tC", true, "29", true)
	bSame := mkSide("b", "v3_sid_b", "tB", true, "17", false)

	if r := Compare(a, bSame, nil); r.Equal {
		t.Fatal("without control, noisy EIO v3 must differ")
	}
	r := Compare(a, bSame, c)
	if !r.Equal || len(r.Responses) != 0 {
		t.Fatalf("unchanged noisy EIO v3 must be equal: %+v", r.Responses)
	}

	bBad := mkSide("b", "v3_sid_b", "tB", false, "17", false)
	bBad.Calls[2].Response = eio3Frame(`42["status",{"msg":"ok 🚀","ping":17}]`, `42/admin,["notice",{"active":false}]`)
	if res := Compare(a, bBad, c); res.Equal || len(res.Responses) != 1 || res.Responses[0].Fields[0].Path != "payload.active" {
		t.Fatalf("EIO v3 payload regression must be caught: %+v", res.Responses)
	}

	bMalformed := mkSide("b", "v3_sid_b", "tB", true, "17", false)
	bMalformed.Calls = append(bMalformed.Calls, eioCall("GET", "3", "v3_sid_b", "tBx", nil, 200, nil, "999:40"))
	if res := Compare(a, bMalformed, c); res.Equal || len(res.Responses) != 1 {
		t.Fatalf("malformed EIO v3 length prefix must be caught: %+v", res.Responses)
	}
}

func TestRealtimeSSEUnchangedAndRegressions(t *testing.T) {
	for _, withHeader := range []bool{true, false} {
		name := "with_header"
		if !withHeader {
			name = "syntax_only"
		}
		t.Run(name, func(t *testing.T) {
			a := &Side{
				Name: "a",
				Calls: []record.Call{
					sseCall("/events", 200,
						": keepalive 1\n\n"+
							"id: 101\n"+
							"event: status\n"+
							"data: {\"id\":1,\"status\":\"up\",\"ping\":12}\n\n"+
							"id: 102\n"+
							"data: {\"summary\":\"ok\"}\n\n",
						withHeader),
				},
			}
			c := &Side{
				Name: "c",
				Calls: []record.Call{
					sseCall("/events", 200,
						": keepalive a\n\n"+
							": keepalive b\n\n"+
							"id: 501\n"+
							"event: status\n"+
							"data: {\n"+
							"data:   \"id\": 1,\n"+
							"data:   \"status\": \"up\",\n"+
							"data:   \"ping\": 44\n"+
							"data: }\n\n",
						withHeader),
					sseCall("/events", 200,
						"id: 502\n"+
							"data: {\"summary\":\"ok\"}\n\n"+
							": keepalive end\n\n",
						withHeader),
				},
			}
			bSame := &Side{
				Name: "b",
				Calls: []record.Call{
					sseCall("/events", 200,
						"id: 901\n"+
							"event: status\n"+
							"data: {\"id\":1,\"status\":\"up\",\"ping\":27}\n\n"+
							": mid comment\n\n"+
							"id: 902\n"+
							"data: {\"summary\":\"ok\"}\n\n",
						withHeader),
				},
			}

			if r := Compare(a, bSame, nil); r.Equal {
				t.Fatal("without control, noisy SSE must differ")
			}
			r := Compare(a, bSame, c)
			if !r.Equal || len(r.Responses) != 0 {
				t.Fatalf("unchanged noisy SSE must be equal: %+v", r.Responses)
			}
			noise := strings.Join(r.Noise, "\n")
			for _, want := range []string{"responses: /events sse.stream", "responses: /events sse.comments", "responses: /events sse.id", "responses: GET /events data.ping"} {
				if !strings.Contains(noise, want) {
					t.Fatalf("want noise %q in %v", want, r.Noise)
				}
			}

			bChanged := &Side{
				Name: "b",
				Calls: []record.Call{
					sseCall("/events", 200,
						"id: 901\n"+
							"event: status\n"+
							"data: {\"id\":1,\"status\":\"down\",\"ping\":27}\n\n"+
							"id: 902\n"+
							"data: {\"summary\":\"ok\"}\n\n",
						withHeader),
				},
			}
			res := Compare(a, bChanged, c)
			if res.Equal || len(res.Responses) != 1 || res.Responses[0].Change != "changed" || res.Responses[0].Fields[0].Path != "data.status" {
				t.Fatalf("changed SSE data payload must be caught: %+v", res.Responses)
			}

			bMissing := &Side{
				Name: "b",
				Calls: []record.Call{
					sseCall("/events", 200,
						"id: 901\n"+
							"event: status\n"+
							"data: {\"id\":1,\"status\":\"up\",\"ping\":27}\n\n",
						withHeader),
				},
			}
			if res := Compare(a, bMissing, c); res.Equal || len(res.Responses) != 1 || res.Responses[0].Change != "only_in_a" {
				t.Fatalf("missing SSE event must be caught: %+v", res.Responses)
			}

			bErr := &Side{
				Name:  "b",
				Calls: []record.Call{sseCall("/events", 500, "internal error", false)},
			}
			if res := Compare(a, bErr, c); res.Equal || len(res.Responses) == 0 {
				t.Fatalf("HTTP 500 on SSE endpoint must be caught: %+v", res.Responses)
			}
		})
	}

	t.Run("ConstantSSEIDAndRetryEnforced", func(t *testing.T) {
		a := &Side{Name: "a", Calls: []record.Call{sseCall("/events", 200, ": ka1\n\nretry: 3000\nid: 1\ndata: hello\n\n", true)}}
		c := &Side{Name: "c", Calls: []record.Call{sseCall("/events", 200, ": ka2\n\n: ka3\n\nretry: 3000\nid: 1\ndata: hello\n\n", true)}}
		bSame := &Side{Name: "b", Calls: []record.Call{sseCall("/events", 200, "retry: 3000\nid: 1\ndata: hello\n\n", true)}}
		if r := Compare(a, bSame, c); !r.Equal {
			t.Fatalf("same constant id/retry with different comments must pass: %+v", r.Responses)
		}
		bBadID := &Side{Name: "b", Calls: []record.Call{sseCall("/events", 200, "retry: 3000\nid: 2\ndata: hello\n\n", true)}}
		if r := Compare(a, bBadID, c); r.Equal {
			t.Fatal("changed constant SSE id must be caught")
		}
		bBadRetry := &Side{Name: "b", Calls: []record.Call{sseCall("/events", 200, "retry: 5000\nid: 1\ndata: hello\n\n", true)}}
		if r := Compare(a, bBadRetry, c); r.Equal {
			t.Fatal("changed constant SSE retry must be caught")
		}
	})
}

func TestControlProvenOrderInstability(t *testing.T) {
	js := assetCall("GET", "/assets/app.js", 200, "console.log('v1');")
	css := assetCall("GET", "/assets/app.css", 200, "body{margin:0}")
	svg := assetCall("GET", "/assets/logo.svg", 200, "<svg/>")
	vendor := assetCall("GET", "/assets/vendor.js", 200, "export const v=1;")
	headAsset := assetCall("HEAD", "/assets/app.js", 200, nil)

	a := &Side{Name: "a", Calls: []record.Call{js, css, svg, vendor, headAsset}}
	c := &Side{Name: "c", Calls: []record.Call{svg, js, vendor, css, headAsset}}
	bReordered := &Side{Name: "b", Calls: []record.Call{vendor, css, js, svg, headAsset}}

	if r := Compare(a, bReordered, nil); r.Equal {
		t.Fatal("without control, reordered assets must differ")
	}

	r := Compare(a, bReordered, c)
	if !r.Equal || len(r.Responses) != 0 {
		t.Fatalf("control-proven reordered static assets must pass: %+v", r.Responses)
	}
	if !strings.Contains(strings.Join(r.Noise, "\n"), "responses: GET /assets/* (order)") {
		t.Fatalf("expected asset order noise, got: %v", r.Noise)
	}

	jsChanged := assetCall("GET", "/assets/app.js", 200, "console.log('v2');")
	bChanged := &Side{Name: "b", Calls: []record.Call{vendor, jsChanged, css, svg, headAsset}}
	res := Compare(a, bChanged, c)
	if res.Equal || len(res.Responses) != 1 || res.Responses[0].Change != "changed" {
		t.Fatalf("changed asset body when reordered must fail with changed diff: %+v", res.Responses)
	}
	if len(res.Responses[0].Fields) != 1 || res.Responses[0].Fields[0].Path != "response" {
		t.Fatalf("want response field diff, got: %+v", res.Responses[0].Fields)
	}

	cSameOrder := &Side{Name: "c", Calls: []record.Call{js, css, svg, vendor, headAsset}}
	if res := Compare(a, bReordered, cSameOrder); res.Equal {
		t.Fatal("assets not reordered in control must fail when reordered on branch")
	}

	other1 := assetCall("GET", "/other/one.js", 200, "1")
	other2 := assetCall("GET", "/other/two.js", 200, "2")
	aMixed := &Side{Name: "a", Calls: []record.Call{js, css, other1, other2}}
	cMixed := &Side{Name: "c", Calls: []record.Call{css, js, other1, other2}}
	bMixed := &Side{Name: "b", Calls: []record.Call{css, js, other2, other1}}
	if res := Compare(aMixed, bMixed, cMixed); res.Equal {
		t.Fatal("unrelated /other/* assets whose order did not differ in control must fail when reordered on branch")
	}

	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		t.Run("NeverReorder_"+method, func(t *testing.T) {
			m1 := call("app", record.Response, method, "/assets/step1.js", map[string]any{"s": "1"}, map[string]any{"ok": true})
			m2 := call("app", record.Response, method, "/assets/step2.js", map[string]any{"s": "2"}, map[string]any{"ok": true})
			sa := &Side{Name: "a", Calls: []record.Call{m1, m2}}
			sc := &Side{Name: "c", Calls: []record.Call{m2, m1}}
			sb := &Side{Name: "b", Calls: []record.Call{m2, m1}}
			if res := Compare(sa, sb, sc); res.Equal {
				t.Fatalf("mutating %s requests must NEVER be reordered", method)
			}
		})
	}
}

func TestRealtimeEventIntraStreamReordering(t *testing.T) {
	evA := `42["heartbeat",{"id":1,"status":1,"ping":10}]`
	evB := `42["heartbeat",{"id":2,"status":1,"ping":20}]`

	a := &Side{Name: "a", Calls: []record.Call{
		eioCall("GET", "4", "sidA", "t1", nil, 200, nil, evA+"\x1e"+evB),
	}}
	c := &Side{Name: "c", Calls: []record.Call{
		eioCall("GET", "4", "sidC", "t2", nil, 200, nil, evB+"\x1e"+evA),
	}}
	bOK := &Side{Name: "b", Calls: []record.Call{
		eioCall("GET", "4", "sidB", "t3", nil, 200, nil, `42["heartbeat",{"id":2,"status":1,"ping":20}]`+"\x1e"+`42["heartbeat",{"id":1,"status":1,"ping":10}]`),
	}}
	r := Compare(a, bOK, c)
	if !r.Equal {
		t.Fatalf("control-proven reordered Socket.IO events must pass: %+v", r.Responses)
	}
	if !strings.Contains(strings.Join(r.Noise, "\n"), "responses: GET /socket.io/ (order)") {
		t.Fatalf("expected intra-stream order noise, got: %v", r.Noise)
	}

	bBug := &Side{Name: "b", Calls: []record.Call{
		eioCall("GET", "4", "sidB", "t3", nil, 200, nil, `42["heartbeat",{"id":2,"status":0,"ping":20}]`+"\x1e"+`42["heartbeat",{"id":1,"status":1,"ping":10}]`),
	}}
	if res := Compare(a, bBug, c); res.Equal {
		t.Fatal("payload regression on reordered Socket.IO event must still fail")
	}

	cOrdered := &Side{Name: "c", Calls: []record.Call{
		eioCall("GET", "4", "sidC", "t2", nil, 200, nil, evA),
		eioCall("GET", "4", "sidC", "t3", nil, 200, nil, evB),
	}}
	if res := Compare(a, bOK, cOrdered); res.Equal {
		t.Fatal("Socket.IO events whose intra-stream order did NOT differ in control must fail when swapped on branch")
	}
}

func TestRealtimeDeterminism(t *testing.T) {
	makeSides := func() (*Side, *Side, *Side) {
		a := &Side{
			Name: "a",
			Calls: []record.Call{
				assetCall("GET", "/assets/app.js", 200, "a"),
				eioCall("GET", "4", "", "tA0", nil, 200, nil, `0{"sid":"sA","upgrades":["websocket"]}`),
				assetCall("GET", "/assets/app.css", 200, "c"),
				sseCall("/events", 200, ": ka\n\nid: 1\nevent: status\ndata: {\"ok\":true,\"ping\":11}\n\n", true),
				eioCall("GET", "4", "sA", "tA1", nil, 200, nil, `42["heartbeat",{"id":1,"status":1,"ping":12}]`+"\x1e2"),
			},
		}
		c := &Side{
			Name: "c",
			Calls: []record.Call{
				assetCall("GET", "/assets/app.css", 200, "c"),
				sseCall("/events", 200, ": ka1\n\n: ka2\n\nid: 9\nevent: status\ndata: {\"ok\":true,\"ping\":22}\n\n", true),
				eioCall("GET", "4", "", "tC0", nil, 200, nil, `0{"sid":"sC","upgrades":["websocket"]}`),
				assetCall("GET", "/assets/app.js", 200, "a"),
				eioCall("GET", "4", "sC", "tC1", nil, 200, nil, `42["heartbeat",{"id":1,"status":1,"ping":34}]`),
			},
		}
		b := &Side{
			Name: "b",
			Calls: []record.Call{
				assetCall("GET", "/assets/app.css", 200, "c"),
				assetCall("GET", "/assets/app.js", 200, "changed"),
				eioCall("GET", "4", "", "tB0", nil, 200, nil, `0{"sid":"sB","upgrades":["websocket"]}`),
				eioCall("GET", "4", "sB", "tB1", nil, 200, nil, `42["heartbeat",{"id":1,"status":0,"ping":19}]`),
				sseCall("/events", 200, "id: 4\nevent: status\ndata: {\"ok\":false,\"ping\":15}\n\n", true),
			},
		}
		return a, b, c
	}

	var first []byte
	for run := range 100 {
		a, b, c := makeSides()
		got, err := json.Marshal(Compare(a, b, c))
		if err != nil {
			t.Fatal(err)
		}
		if run == 0 {
			first = got
		} else if !bytes.Equal(got, first) {
			t.Fatalf("run %d differed:\nfirst: %s\nnow:   %s", run+1, first, got)
		}
	}
}

func TestControlRetainsHTTPMutationBoundaries(t *testing.T) {
	add := assetCall("POST", "/cart/add", 200, "ok")
	js := assetCall("GET", "/assets/app.js", 200, "v1")
	empty := assetCall("GET", "/cart", 200, "empty")
	empty.Traffic = &record.Traffic{ResponseHeaders: http.Header{"Content-Type": {"text/html"}}}
	full := empty
	full.Response = "full"
	a := &Side{Calls: []record.Call{empty, add, full, js}}
	c := &Side{Calls: []record.Call{empty, add, js, full}}
	b := &Side{Calls: []record.Call{full, add, empty, js}}
	if Compare(a, b, c).Equal {
		t.Fatal("cart states reversed across POST")
	}
	side := func(sid string, early bool) *Side {
		push := eioCall("GET", "4", sid, "t", nil, 200, nil, `42["order",{"state":"paid"}]`)
		calls := []record.Call{add, push}
		if early {
			calls[0], calls[1] = calls[1], calls[0]
		}
		return &Side{Calls: calls}
	}
	if Compare(side("a", false), side("b", true), side("c", false)).Equal {
		t.Fatal("socket push moved before POST")
	}
}

func TestControlOnlyAcceptsObservedStreamOrders(t *testing.T) {
	side := func(sid, events string) *Side {
		return &Side{Calls: []record.Call{eioCall("GET", "4", sid, "t", nil, 200, nil, events)}}
	}
	p1, p2 := `42["presence",1]`+"\x1e", `42["presence",2]`+"\x1e"
	created, cancelled := `42["order","created"]`, `42["order","cancelled"]`
	a := side("a", p1+p2+created+"\x1e"+cancelled)
	c := side("c", p2+p1+created+"\x1e"+cancelled)
	if Compare(a, side("b", p1+p2+cancelled+"\x1e"+created), c).Equal {
		t.Fatal("presence reorder hid an unrelated order transition")
	}
	if Compare(a, side("b", p1+p2+created+"\x1e"+cancelled+"\x1e2"), c).Equal {
		t.Fatal("new keepalive without control evidence")
	}
}

func TestControlRetainsSSEStructure(t *testing.T) {
	side := func(ids ...string) *Side {
		body := ""
		for i, id := range ids {
			body += fmt.Sprintf("id: %s\ndata: %d\n\n", id, i)
		}
		return &Side{Calls: []record.Call{sseCall("/events", 200, body, true)}}
	}
	a, c := side("101", "102"), side("201", "202")
	if Compare(a, side("x", "x"), c).Equal {
		t.Fatal("distinct SSE ids collapsed")
	}
	b := &Side{Calls: []record.Call{sseCall("/events", 200, "id: 301\ndata: 0\n\n", true), sseCall("/events", 200, "id: 302\ndata: 1\n\n", true)}}
	if Compare(a, b, c).Equal {
		t.Fatal("extra SSE connection without control evidence")
	}
}

func TestControlKeepsDocumentAndStreamOrder(t *testing.T) {
	side := func(calls ...record.Call) *Side { return &Side{Calls: calls} }
	js := assetCall("GET", "/assets/a.js", 200, "a")
	css := assetCall("GET", "/assets/b.css", 200, "b")
	doc := assetCall("GET", "/assets/report.pdf", 200, "report")
	if Compare(side(js, css, doc), side(doc, js, css), side(css, js, doc)).Equal {
		t.Fatal("asset reordering hid a document moving ahead of the assets")
	}
	other := assetCall("GET", "/api/state", 200, "ok")
	if Compare(side(js, css, other), side(css, js, other), side(js, other, css)).Equal {
		t.Fatal("an unrelated response inversion allowed asset reordering")
	}
	push := func(sid string) record.Call {
		return eioCall("GET", "4", sid, "t", nil, 200, nil, `42["order","paid"]`)
	}
	if Compare(side(other, push("a")), side(push("b"), other), side(other, push("c"))).Equal {
		t.Fatal("stream moved before a stable HTTP response")
	}
}

func TestControlKeepsSSEIDTemplate(t *testing.T) {
	side := func(id string) *Side {
		return &Side{Calls: []record.Call{sseCall("/events", 200, "id: "+id+"\ndata: status\n\n", true)}}
	}
	a, c := side("evt-1700000001"), side("evt-1700000101")
	if Compare(a, side("x"), c).Equal {
		t.Fatal("lost stable SSE id prefix")
	}
	if !Compare(a, side("evt-1700000201"), c).Equal {
		t.Fatal("volatile SSE id rejected")
	}
}

func TestControlRejectsDuplicatePacketKeys(t *testing.T) {
	side := func(sid, body string) *Side {
		return &Side{Calls: []record.Call{eioCall("GET", "4", sid, "t", nil, 200, nil, body)}}
	}
	body := `42["order",{"data":{"id":7}}]`
	bad := `42["order",{"data":{"id":9,"\u0069d":7}}]`
	if Compare(side("a", body), side("b", bad), side("c", body)).Equal {
		t.Fatal("duplicate JSON keys were silently merged")
	}
}
