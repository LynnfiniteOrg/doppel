package diff

import (
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func versionedFake(t *testing.T) {
	t.Helper()
	remove, err := fakes.Register(fake.Kind{Name: "versioned", Config: func() fake.Config { return nil }, Vars: func(fake.Config) []string { return nil },
		Start:     func(fake.Config, *fake.Host) (fake.Instance, error) { return nil, nil },
		Versioned: &fake.Versioned{Title: "Shop", Setting: "fakes.versioned.api_version", SameLine: func(a, b string) bool { return a[:1] == b[:1] }}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(remove)
}

func versionedCall(seq int, version string, wire, newest any) record.Call {
	return record.Call{Seq: seq, Service: "versioned", Kind: record.Request, Method: "GET", Path: "/x", Status: 200, Response: wire, APIVersion: version, Newest: newest}
}

func versionedHook(seq int, version, from string, status int, wire, newest any) record.Call {
	return record.Call{Seq: seq, Service: "versioned", Kind: record.Webhook, Method: "POST", Path: "/hook", Status: status, Request: wire, APIVersion: version, APIVersionFrom: from, Newest: newest}
}

func TestVersionUpgradeIsSame(t *testing.T) {
	versionedFake(t)
	old, now := map[string]any{"end": "5"}, map[string]any{"items": map[string]any{"end": "5"}}
	a := &Side{Name: "a", Calls: []record.Call{versionedCall(1, "1.0", old, now), versionedHook(2, "1.0", "app", 200, old, now)}}
	b := &Side{Name: "b", Calls: []record.Call{versionedCall(1, "2.0", now, nil), versionedHook(2, "2.0", "endpoint", 200, now, nil)}}
	r := Compare(a, b, nil)
	if !r.Equal || !SidesEqual(a, b) || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "Shop API version: 1.0 before, 2.0 after") {
		t.Fatalf("equal %v, notes %q, calls %v", r.Equal, r.Notes, r.Calls)
	}
	c := &Side{Name: "c", Calls: a.Calls}
	if r := Compare(a, b, c); !r.Equal || len(r.Notes) != 1 {
		t.Fatalf("with a control: equal %v, notes %q", r.Equal, r.Notes)
	}
}

func TestVersionUpgradeStillShowsChanges(t *testing.T) {
	versionedFake(t)
	a := &Side{Name: "a", Calls: []record.Call{versionedCall(1, "1.0", map[string]any{"end": "5"}, map[string]any{"items": "5"})}}
	b := &Side{Name: "b", Calls: []record.Call{versionedCall(1, "2.0", map[string]any{"items": "6"}, nil)}}
	if r := Compare(a, b, nil); r.Equal || SidesEqual(a, b) || r.Calls[0].Fields[0].Path != "response.items" {
		t.Fatalf("%+v", r.Calls)
	}
	b.Calls[0].Status = 400
	b.Calls[0].Response = map[string]any{"items": "5"}
	if r := Compare(a, b, nil); r.Equal {
		t.Fatal("a refused call was the same")
	}
	b.Calls[0] = versionedCall(1, "2.0", map[string]any{"items": "5"}, nil)
	b.Calls[0].Request = map[string]any{"mode": "new"}
	if r := Compare(a, b, nil); r.Equal {
		t.Fatal("the app's own request wasn't compared")
	}
}

func TestSameVersionComparesTheRealAnswer(t *testing.T) {
	versionedFake(t)
	a := &Side{Name: "a", Calls: []record.Call{versionedCall(1, "1.0", map[string]any{"end": "5"}, map[string]any{})}}
	b := &Side{Name: "b", Calls: []record.Call{versionedCall(1, "1.0", map[string]any{"end": "6"}, map[string]any{})}}
	if r := Compare(a, b, nil); r.Equal || SidesEqual(a, b) || len(r.Notes) != 0 {
		t.Fatalf("equal %v, notes %q", r.Equal, r.Notes)
	}
}

func TestWebhookVersionNotes(t *testing.T) {
	versionedFake(t)
	body := map[string]any{"type": "paid"}
	side := func(app, hook, from string, status int) *Side {
		return &Side{Name: "s", Calls: []record.Call{versionedCall(1, app, "ok", nil), versionedHook(2, hook, from, status, body, nil)}}
	}
	for _, c := range []struct {
		name                string
		a, b                *Side
		notes, warnings     int
		wantNote, wantWarns string
	}{
		{"refused", side("1.0", "1.0", "snapshot", 200), side("2.0", "1.0", "snapshot", 400), 2, 0, `set fakes.versioned.api_version to "2.0" in the branch's doppel.json`, ""},
		{"refused, own version", side("1.0", "1.0", "endpoint", 200), side("2.0", "1.0", "endpoint", 400), 2, 0, "created with that api_version", ""},
		{"handled the same", side("1.0", "1.0", "snapshot", 200), side("2.0", "1.0", "snapshot", 200), 1, 0, "", ""},
		{"same line", side("1.0", "1.0", "snapshot", 200), side("1.1", "1.0", "snapshot", 400), 1, 0, "", ""},
		{"mismatched before too", side("2.0", "1.0", "snapshot", 200), side("2.0", "1.0", "snapshot", 400), 0, 0, "", ""},
		{"endpoint upgraded too", side("1.0", "1.0", "setting", 200), side("2.0", "2.0", "setting", 200), 1, 0, "", ""},
		{"followed the app", side("1.0", "1.0", "app", 200), side("2.0", "2.0", "app", 200), 1, 1, "", "set fakes.versioned.api_version in doppel.json"},
		{"followed the app, no change", side("1.0", "1.0", "app", 200), side("1.0", "1.0", "app", 200), 0, 0, "", ""},
	} {
		r := Compare(c.a, c.b, nil)
		notes, warnings := strings.Join(r.Notes, "\n"), strings.Join(r.Warnings, "\n")
		if len(r.Notes) != c.notes || len(r.Warnings) != c.warnings || !strings.Contains(notes, c.wantNote) || !strings.Contains(warnings, c.wantWarns) {
			t.Errorf("%s: notes %q, warnings %q", c.name, r.Notes, r.Warnings)
		}
	}
}

func TestVersionWarningsReachTheReport(t *testing.T) {
	versionedFake(t)
	side := func() *Side {
		first, second := versionedCall(1, "1.0", "ok", nil), versionedCall(2, "1.0", "ok", nil)
		first.APIVersionWarnings, second.APIVersionWarnings = []string{"no version set"}, []string{"no version set"}
		return &Side{Name: "s", Calls: []record.Call{first, second}}
	}
	if r := Compare(side(), side(), nil); !r.Equal || len(r.Warnings) != 1 || r.Warnings[0] != "versioned: no version set" {
		t.Fatalf("equal %v, warnings %q", r.Equal, r.Warnings)
	}
}

func TestPinnedEndpointHidesNothing(t *testing.T) {
	versionedFake(t)
	side := func(call, hook string) *Side {
		return &Side{Name: "s", Calls: []record.Call{
			versionedCall(1, "1.0", map[string]any{"end": call}, map[string]any{}),
			versionedHook(2, "2.0", "endpoint", 200, map[string]any{"type": "paid", "end": hook}, map[string]any{"type": "paid"}),
		}}
	}
	for _, c := range []struct{ call, hook string }{{"6", "5"}, {"5", "6"}} {
		a, b := side("5", "5"), side(c.call, c.hook)
		if r := Compare(a, b, nil); r.Equal || SidesEqual(a, b) || len(r.Calls) != 1 || len(r.Notes) != 0 {
			t.Errorf("%+v: equal %v, calls %+v, notes %q", c, r.Equal, r.Calls, r.Notes)
		}
		if r := Compare(a, b, side("5", "5")); r.Equal {
			t.Errorf("%+v: equal with a control", c)
		}
	}
	if r := Compare(side("5", "5"), side("5", "5"), nil); !r.Equal || len(r.Notes) != 0 {
		t.Errorf("the same twice: %v %q", r.Equal, r.Notes)
	}
}

func TestOnlyCallsThatChangedVersionUseTheNewestShape(t *testing.T) {
	versionedFake(t)
	side := func(upgraded, kept string) *Side {
		first := versionedCall(1, upgraded, map[string]any{"end": upgraded}, map[string]any{"name": "Ada"})
		second := versionedCall(2, "1.0", map[string]any{"end": kept}, map[string]any{"name": "Bo"})
		first.Request, second.Request = map[string]any{"name": "Ada"}, map[string]any{"name": "Bo"}
		return &Side{Name: "s", Calls: []record.Call{first, second}}
	}
	if a, b := side("1.0", "5"), side("2.0", "5"); !Compare(a, b, nil).Equal || !SidesEqual(a, b) || !Compare(a, b, side("1.0", "5")).Equal {
		t.Error("an upgrade of one program wasn't the same")
	}
	if a, b := side("1.0", "5"), side("2.0", "6"); Compare(a, b, nil).Equal || SidesEqual(a, b) {
		t.Error("the upgrade hid a change in the program that kept its version")
	}
}

func TestWebhookVersionChangeIsNamed(t *testing.T) {
	versionedFake(t)
	side := func(hook, from string, status int) *Side {
		return &Side{Name: "s", Calls: []record.Call{versionedCall(1, "1.0", "ok", nil),
			versionedHook(2, hook, from, status, map[string]any{"type": "paid", "api_version": hook}, map[string]any{"type": "paid", "api_version": "3.0"})}}
	}
	for _, status := range []int{200, 400} {
		a, b := side("1.0", "snapshot", 200), side("2.0", "setting", status)
		r := Compare(a, b, nil)
		if r.Equal != (status == 200) || SidesEqual(a, b) != r.Equal || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "Shop webhook version: 1.0 before, 2.0 after") {
			t.Errorf("status %d: equal %v, notes %q, calls %+v", status, r.Equal, r.Notes, r.Calls)
		}
	}
}

func TestTradedVersionsAreNamed(t *testing.T) {
	versionedFake(t)
	side := func(ada, bo string, swap bool) *Side {
		var calls []record.Call
		for _, p := range [][2]string{{"Ada", ada}, {"Bo", bo}} {
			c := versionedCall(0, p[1], map[string]any{"shape": p[1]}, map[string]any{})
			c.Request = map[string]any{"name": p[0]}
			event := func(v string) map[string]any {
				return map[string]any{"type": "paid", "api_version": v, "data": map[string]any{"object": map[string]any{"id": p[0]}}}
			}
			calls = append(calls, c, versionedHook(0, p[1], "app", 200, event(p[1]), event("3.0")))
		}
		if swap {
			calls = append(calls[2:], calls[:2]...)
		}
		return &Side{Name: "s", Calls: calls}
	}
	a, b := side("1.0", "2.0", false), side("2.0", "1.0", false)
	r := Compare(a, b, nil)
	notes := strings.Join(r.Notes, "\n")
	if !r.Equal || !SidesEqual(a, b) || !strings.Contains(notes, "Some Shop calls changed version: 1.0 to 2.0, 2.0 to 1.0") || !strings.Contains(notes, "Some Shop webhooks changed version") {
		t.Fatalf("equal %v, notes %q", r.Equal, r.Notes)
	}
	if r := Compare(a, side("1.0", "2.0", true), nil); len(r.Notes) != 0 {
		t.Fatalf("the same programs in another order: %q", r.Notes)
	}
}

func TestSameRequestFromTwoVersionsInAnyOrder(t *testing.T) {
	versionedFake(t)
	side := func(versions ...string) *Side {
		s := &Side{Name: "s"}
		for i, v := range versions {
			s.Calls = append(s.Calls, versionedCall(i+1, v, map[string]any{"shape": v}, map[string]any{}))
		}
		return s
	}
	a, b := side("1.0", "2.0", "1.0"), side("2.0", "1.0", "1.0")
	if r := Compare(a, b, nil); !r.Equal || !SidesEqual(a, b) || len(r.Notes) != 0 {
		t.Fatalf("equal %v, notes %q, calls %+v", r.Equal, r.Notes, r.Calls)
	}
}

func TestNoiseIsLearnedInTheComparedShape(t *testing.T) {
	versionedFake(t)
	side := func(version, at, end string) *Side {
		newest := map[string]any{"items": map[string]any{"at": at, "end": end}}
		wire := newest
		if version == "1.0" {
			wire = map[string]any{"at": at, "end": end}
		}
		return &Side{Name: "s", Calls: []record.Call{versionedCall(1, version, wire, newest)}}
	}
	if r := Compare(side("1.0", "t1", "5"), side("2.0", "t3", "5"), side("1.0", "t2", "5")); !r.Equal {
		t.Fatalf("a noisy upgrade: %+v", r.Calls)
	}
	if r := Compare(side("1.0", "t1", "5"), side("2.0", "t3", "6"), side("1.0", "t2", "5")); r.Equal {
		t.Fatal("a noisy upgrade hid a change")
	}
}
