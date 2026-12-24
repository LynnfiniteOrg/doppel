package diff

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type programCall struct {
	path, name, end, version string
	hook                     bool
}

type traffic struct {
	random, counted bool
	r               *rand.Rand
}

func (w traffic) side(calls []programCall) *Side {
	s := &Side{Name: "s"}
	for i, c := range calls {
		id := "obj_" + c.name
		if w.counted {
			id = fmt.Sprintf("obj_%014d", i+1)
		}
		newest := map[string]any{"object": "thing", "name": c.name, "id": id}
		wire := map[string]any{"object": "thing", "full_name": c.name, "end": c.end, "id": id}
		if c.version == "3.0" {
			wire = newest
		}
		request := map[string]any{"name": c.name}
		if w.random {
			request["token"] = fmt.Sprintf("%x", w.r.Int63())
		}
		if c.hook {
			event := func(o map[string]any, v string) map[string]any {
				return map[string]any{"type": "paid", "api_version": v, "data": map[string]any{"object": o}}
			}
			s.Calls = append(s.Calls, versionedHook(i+1, c.version, "app", 200, event(wire, c.version), event(newest, "3.0")))
			continue
		}
		call := versionedCall(i+1, c.version, wire, newest)
		call.Path, call.Method, call.Request = c.path, "POST", request
		s.Calls = append(s.Calls, call)
	}
	return s
}

func eachTraffic(t *testing.T, test func(t *testing.T, w traffic)) {
	for _, random := range []bool{false, true} {
		for _, counted := range []bool{false, true} {
			t.Run(fmt.Sprintf("random data %v, counted ids %v", random, counted), func(t *testing.T) {
				test(t, traffic{random, counted, rand.New(rand.NewSource(1))})
			})
		}
	}
}

func program(r *rand.Rand, who, version string) []programCall {
	var out []programCall
	for i := range 1 + r.Intn(3) {
		out = append(out, programCall{path: []string{"/x", "/y"}[r.Intn(2)], name: fmt.Sprint([]string{who, "same"}[r.Intn(2)], i), end: "5", version: version, hook: r.Intn(3) == 0})
	}
	return out
}

func upgraded(calls []programCall, from, to string) []programCall {
	out := slices.Clone(calls)
	for i := range out {
		if out[i].version == from {
			out[i].version = to
		}
	}
	return out
}

func TestRandomProgramsAreComparedByTheirOwnVersions(t *testing.T) {
	versionedFake(t)
	eachTraffic(t, func(t *testing.T, w traffic) {
		for range 400 {
			p, q := program(w.r, "p", "1.0"), program(w.r, "q", "2.0")
			base := append(slices.Clone(p), q...)
			if w.r.Intn(2) == 0 {
				base = append(slices.Clone(q), p...)
			}
			for _, to := range []string{"2.0", "3.0", "1.0"} {
				branch := upgraded(base, "2.0", to)
				if r := Compare(w.side(base), w.side(branch), w.side(base)); !r.Equal {
					t.Fatalf("q from 2.0 to %s is a change: %+v\nbase %v", to, r.Calls, base)
				} else if to == "2.0" && len(r.Notes) != 0 {
					t.Fatalf("nothing changed, but: %q\nbase %v", r.Notes, base)
				}
				var kept []int
				for i, c := range base {
					if c.version == "1.0" {
						kept = append(kept, i)
					}
				}
				broken := slices.Clone(branch)
				broken[kept[w.r.Intn(len(kept))]].end = "6"
				if r := Compare(w.side(base), w.side(broken), w.side(base)); r.Equal {
					t.Fatalf("q from 2.0 to %s hid a change in p, which stayed on 1.0\nbase %v\nbranch %v", to, base, broken)
				}
			}
		}
	})
}

func TestRacingProgramsGetNoVersionNote(t *testing.T) {
	versionedFake(t)
	eachTraffic(t, func(t *testing.T, w traffic) {
		race := func(p, q []programCall) []programCall {
			var out []programCall
			for len(p)+len(q) > 0 {
				if len(q) == 0 || len(p) > 0 && w.r.Intn(2) == 0 {
					out, p = append(out, p[0]), p[1:]
				} else {
					out, q = append(out, q[0]), q[1:]
				}
			}
			return out
		}
		for range 400 {
			p, q := program(w.r, "p", "1.0"), program(w.r, "q", "2.0")
			a, b := race(p, q), race(p, q)
			if r := Compare(w.side(a), w.side(b), nil); len(r.Notes) != 0 {
				t.Fatalf("the same programs in another order: %q\n%v\n%v", r.Notes, a, b)
			}
		}
	})
}

func TestInvoicePrefixesFollowTheOrderOfCustomers(t *testing.T) {
	versionedFake(t)
	side := func(versions ...string) *Side {
		s := &Side{Name: "s"}
		for i, version := range versions {
			customer := map[string]any{"object": "customer", "name": "ada", "invoice_prefix": fmt.Sprintf("%08X", i+1)}
			call := versionedCall(i+1, version, customer, customer)
			call.Path, call.Method, call.Request = "/x", "POST", map[string]any{"name": "ada"}
			s.Calls = append(s.Calls, call)
		}
		return s
	}
	if r := Compare(side("1.0", "2.0"), side("2.0", "1.0"), nil); !r.Equal || len(r.Notes) != 0 {
		t.Fatalf("two programs created the same customer in another order: %v %q", r.Equal, r.Notes)
	}
}

func TestEachPassPairsTheRightCalls(t *testing.T) {
	type call struct{ version, path, asked, answered string }
	const old, now = "1.0", "2.0"
	side := func(calls []call) []record.Call {
		var out []record.Call
		for i, c := range calls {
			answer := func(extra string) map[string]any {
				m := map[string]any{"shape": extra}
				for k, v := range strings.Split(c.answered, "") {
					m[fmt.Sprint("r", k)] = v
				}
				return m
			}
			asked := map[string]any{}
			for k, v := range strings.Split(c.asked, " ") {
				asked[fmt.Sprint("q", k)] = v
			}
			out = append(out, record.Call{Seq: i + 1, Service: "versioned", Kind: record.Request, Method: "POST", Path: c.path, Status: 200,
				Request: asked, Response: answer(c.version), APIVersion: c.version, Newest: answer("newest")})
		}
		return out
	}
	flags := func(newest []bool) string {
		var out []string
		for _, n := range newest {
			out = append(out, map[bool]string{true: "newest", false: "sent"}[n])
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		name         string
		a, b         []call
		wantA, wantB string
	}{
		{"content: the same object", []call{{old, "/x", "a", "u"}, {old, "/x/obj_0001", "a", "u"}, {old, "/x/obj_0002", "a", "u"}},
			[]call{{old, "/x", "a", "u"}, {old, "/x/obj_0002", "a", "u"}, {now, "/x/obj_0001", "a", "u"}}, "sent newest sent", "sent sent newest"},
		{"likeness: random data", []call{{old, "/x", "ada r1", "u"}, {old, "/x", "bo r2", "u"}},
			[]call{{old, "/x", "bo r3", "u"}, {now, "/x", "ada r4", "u"}}, "newest sent", "sent newest"},
		{"likeness: another ID in the path", []call{{old, "/x/obj_0001", "ada r1", "u"}, {old, "/x/obj_0002", "bo r2", "u"}},
			[]call{{old, "/x/obj_0003", "bo r3", "u"}, {now, "/x/obj_0004", "ada r4", "u"}}, "newest sent", "sent newest"},
		{"asked: another answer", []call{{old, "/x", "ada", "ab"}, {old, "/x", "bo", "cd"}},
			[]call{{now, "/x", "ada", "ad"}, {old, "/x", "bo", "cb"}}, "newest sent", "newest sent"},
		{"path: the same version first", []call{{old, "/x", "a b", "u"}, {now, "/x", "c d", "u"}},
			[]call{{now, "/x", "a d", "u"}, {old, "/x", "c b", "u"}}, "sent sent", "sent sent"},
		{"path: only what crosses", []call{{old, "/x", "a b", "u"}, {old, "/x", "c d", "u"}},
			[]call{{old, "/x", "a d", "u"}, {now, "/x", "c b", "u"}}, "sent newest", "sent newest"},
		{"likeness: the same question, two answers", []call{{old, "/x", "a", "ab1"}, {old, "/x", "a", "cd2"}},
			[]call{{old, "/x", "a", "cd3"}, {now, "/x", "a", "ab4"}}, "newest sent", "sent newest"},
		{"path before kind", []call{{old, "/x", "a b", "u"}, {old, "/x", "c d", "u"}, {old, "/y", "a b", "u"}, {old, "/y", "c d", "u"}},
			[]call{{old, "/y", "a d", "u"}, {old, "/y", "c b", "u"}, {now, "/x", "a d", "u"}, {now, "/x", "c b", "u"}}, "newest newest sent sent", "sent sent newest newest"},
		{"path: one call too many", []call{{old, "/x", "a b", "u"}},
			[]call{{now, "/x", "a r1", "u"}, {now, "/x", "r2 b", "u"}, {now, "/x", "b a", "u"}}, "newest", "newest newest newest"},
		{"kind: the same version first", []call{{old, "/x", "a", "u"}, {now, "/y", "b", "u"}},
			[]call{{now, "/z", "a", "u"}, {old, "/w", "b", "u"}}, "sent sent", "sent sent"},
		{"kind: what crosses", []call{{old, "/x", "a", "u"}}, []call{{now, "/z", "a", "u"}}, "newest", "newest"},
		{"a call without a counterpart", []call{{old, "/x", "a", "u"}}, []call{{old, "/x", "a", "u"}, {now, "/x", "b", "u"}}, "sent", "sent sent"},
	} {
		p := pairCalls(side(c.a), side(c.b), map[string]bool{"versioned": true})
		if gotA, gotB := flags(p.newestA), flags(p.newestB); gotA != c.wantA || gotB != c.wantB {
			t.Errorf("%s: base %q, branch %q, want %q and %q", c.name, gotA, gotB, c.wantA, c.wantB)
		}
	}
}
