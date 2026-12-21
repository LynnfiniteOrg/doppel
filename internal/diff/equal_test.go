package diff

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/files"
	"github.com/LynnfiniteOrg/doppel/internal/record"
	"github.com/LynnfiniteOrg/doppel/internal/state"
)

func TestSidesEqualTable(t *testing.T) {
	sharedBase := &files.Tree{Files: map[string]files.File{
		"a.txt": {Size: 5, SHA256: "aaa", Text: true},
		"b.txt": {Size: 6, SHA256: "bbb", Text: true},
	}}
	otherBase := &files.Tree{Files: map[string]files.File{
		"a.txt": {Size: 9, SHA256: "zzz", Text: true},
		"b.txt": {Size: 6, SHA256: "bbb", Text: true},
	}}

	cases := []struct {
		name string
		a, b *Side
		want bool
	}{
		{
			name: "empty sides",
			a:    &Side{Name: "a"},
			b:    &Side{Name: "b"},
			want: true,
		},
		{
			name: "setup nil vs empty column slices equal",
			a:    &Side{Name: "a", Setup: map[string]SetupSummary{"users": {Inserted: 2, ColumnsAdded: nil}}},
			b:    &Side{Name: "b", Setup: map[string]SetupSummary{"users": {Inserted: 2, ColumnsAdded: []string{}}}},
			want: true,
		},
		{
			name: "setup differs",
			a:    &Side{Name: "a", Setup: map[string]SetupSummary{"users": {Inserted: 2}}},
			b:    &Side{Name: "b", Setup: map[string]SetupSummary{"users": {Inserted: 3}}},
			want: false,
		},
		{
			name: "setup extra table on one side",
			a:    &Side{Name: "a", Setup: map[string]SetupSummary{"users": {TableAdded: true}}},
			b:    &Side{Name: "b", Setup: map[string]SetupSummary{}},
			want: false,
		},
		{
			name: "database empty table on one side equals missing table",
			a:    &Side{Name: "a", Changes: Changes{"empty": {Key: []string{"id"}, Changes: map[string]Change{}}}},
			b:    &Side{Name: "b", Changes: Changes{}},
			want: true,
		},
		{
			name: "database nil table entry equals empty table",
			a:    &Side{Name: "a", Changes: Changes{"empty": nil}},
			b:    &Side{Name: "b", Changes: Changes{"empty": {Changes: map[string]Change{}}}},
			want: true,
		},
		{
			name: "database different map keys but identical canonical change values",
			a: &Side{Name: "a", Changes: Changes{
				"items": {Key: []string{"id"}, Changes: map[string]Change{
					"k1": {Kind: "insert", After: state.Row{"id": "1", "n": json.Number("10")}},
				}},
			}},
			b: &Side{Name: "b", Changes: Changes{
				"items": {Key: []string{"other"}, Changes: map[string]Change{
					"k2": {Kind: "insert", After: state.Row{"id": "1", "n": 10}},
				}},
			}},
			want: true,
		},
		{
			name: "database empty Before map vs nil Before differs",
			a: &Side{Name: "a", Changes: Changes{
				"items": {Key: []string{"id"}, Changes: map[string]Change{
					"k1": {Kind: "insert", Before: state.Row{}, After: state.Row{"id": "1"}},
				}},
			}},
			b: &Side{Name: "b", Changes: Changes{
				"items": {Key: []string{"id"}, Changes: map[string]Change{
					"k1": {Kind: "insert", Before: nil, After: state.Row{"id": "1"}},
				}},
			}},
			want: false,
		},
		{
			name: "database different row values",
			a: &Side{Name: "a", Changes: Changes{
				"items": {Key: []string{"id"}, Changes: map[string]Change{
					"k1": {Kind: "update", Before: state.Row{"id": "1", "v": 1}, After: state.Row{"id": "1", "v": 2}},
				}},
			}},
			b: &Side{Name: "b", Changes: Changes{
				"items": {Key: []string{"id"}, Changes: map[string]Change{
					"k1": {Kind: "update", Before: state.Row{"id": "1", "v": 1}, After: state.Row{"id": "1", "v": 3}},
				}},
			}},
			want: false,
		},
		{
			name: "database duplicate canonical values multiset mismatch",
			a: &Side{Name: "a", Changes: Changes{
				"items": {Changes: map[string]Change{
					"k1": {Kind: "insert", After: state.Row{"v": 1}},
					"k2": {Kind: "insert", After: state.Row{"v": 1}},
					"k3": {Kind: "insert", After: state.Row{"v": 2}},
				}},
			}},
			b: &Side{Name: "b", Changes: Changes{
				"items": {Changes: map[string]Change{
					"k1": {Kind: "insert", After: state.Row{"v": 1}},
					"k2": {Kind: "insert", After: state.Row{"v": 2}},
					"k3": {Kind: "insert", After: state.Row{"v": 2}},
				}},
			}},
			want: false,
		},
		{
			name: "files shared base identical fork trees",
			a: &Side{
				Name:      "a",
				BaseFiles: sharedBase,
				Files: &files.Tree{Files: map[string]files.File{
					"a.txt": {Size: 5, SHA256: "aaa", Text: true},
					"c.txt": {Size: 3, SHA256: "ccc", Metadata: nil},
				}},
			},
			b: &Side{
				Name:      "b",
				BaseFiles: sharedBase,
				Files: &files.Tree{Files: map[string]files.File{
					"a.txt": {Size: 5, SHA256: "aaa", Text: true},
					"c.txt": {Size: 3, SHA256: "ccc", Metadata: map[string]string{}},
				}},
			},
			want: true,
		},
		{
			name: "files shared base different fork file",
			a: &Side{
				Name:      "a",
				BaseFiles: sharedBase,
				Files: &files.Tree{Files: map[string]files.File{
					"a.txt": {Size: 5, SHA256: "aaa"},
					"c.txt": {Size: 3, SHA256: "ccc"},
				}},
			},
			b: &Side{
				Name:      "b",
				BaseFiles: sharedBase,
				Files: &files.Tree{Files: map[string]files.File{
					"a.txt": {Size: 5, SHA256: "aaa"},
					"c.txt": {Size: 3, SHA256: "ddd"},
				}},
			},
			want: false,
		},
		{
			name: "files different bases with identical change relative to each base",
			a: &Side{
				Name:      "a",
				BaseFiles: sharedBase,
				Files: &files.Tree{Files: map[string]files.File{
					"a.txt": {Size: 5, SHA256: "aaa", Text: true},
					"b.txt": {Size: 7, SHA256: "new", Text: true},
				}},
			},
			b: &Side{
				Name:      "b",
				BaseFiles: otherBase,
				Files: &files.Tree{Files: map[string]files.File{
					"a.txt": {Size: 9, SHA256: "zzz", Text: true},
					"b.txt": {Size: 7, SHA256: "new", Text: true},
				}},
			},
			want: true,
		},
		{
			name: "calls differing only in Seq are equal",
			a: &Side{Name: "a", Calls: []record.Call{
				{Seq: 1, Service: "app", Method: "POST", Path: "/users", Status: 201, Response: map[string]any{"id": json.Number("1")}},
			}},
			b: &Side{Name: "b", Calls: []record.Call{
				{Seq: 2, Service: "app", Method: "POST", Path: "/users", Status: 201, Response: map[string]any{"id": 1}},
			}},
			want: true,
		},
		{
			name: "calls reordered differ",
			a: &Side{Name: "a", Calls: []record.Call{
				{Seq: 1, Service: "stripe", Method: "POST", Path: "/a", Status: 200},
				{Seq: 2, Service: "stripe", Method: "POST", Path: "/b", Status: 200},
			}},
			b: &Side{Name: "b", Calls: []record.Call{
				{Seq: 1, Service: "stripe", Method: "POST", Path: "/b", Status: 200},
				{Seq: 2, Service: "stripe", Method: "POST", Path: "/a", Status: 200},
			}},
			want: false,
		},
		{
			name: "blocked call differs",
			a: &Side{Name: "a", Calls: []record.Call{
				{Seq: 1, Service: "blocked", Host: "example.com", Method: "GET", Status: 0},
			}},
			b: &Side{Name: "b", Calls: []record.Call{
				{Seq: 1, Service: "blocked", Host: "other.com", Method: "GET", Status: 0},
			}},
			want: false,
		},
		{
			name: "email call differs",
			a: &Side{Name: "a", Calls: []record.Call{
				{Seq: 1, Service: "mail", Method: "POST", Path: "/emails", Status: 200, Request: map[string]any{"to": "a@b.c", "subject": "Hi", "text": "one"}},
			}},
			b: &Side{Name: "b", Calls: []record.Call{
				{Seq: 1, Service: "mail", Method: "POST", Path: "/emails", Status: 200, Request: map[string]any{"to": "a@b.c", "subject": "Hi", "text": "two"}},
			}},
			want: false,
		},
		{
			name: "extra fake section webhooks equal despite different Seq",
			a: &Side{Name: "a", Calls: []record.Call{
				{Seq: 1, Service: "webhooks", Kind: record.Request, Method: "POST", Status: 200, Request: map[string]any{"url": "https://hook.test/a", "event": "paid", "body": map[string]any{"n": json.Number("1")}}},
			}},
			b: &Side{Name: "b", Calls: []record.Call{
				{Seq: 9, Service: "webhooks", Kind: record.Request, Method: "POST", Status: 200, Request: map[string]any{"url": "https://hook.test/a", "event": "paid", "body": map[string]any{"n": 1}}},
			}},
			want: true,
		},
		{
			name: "extra fake section webhooks differs",
			a: &Side{Name: "a", Calls: []record.Call{
				{Seq: 1, Service: "webhooks", Kind: record.Request, Method: "POST", Status: 200, Request: map[string]any{"url": "https://hook.test/a", "event": "paid"}},
			}},
			b: &Side{Name: "b", Calls: []record.Call{
				{Seq: 1, Service: "webhooks", Kind: record.Request, Method: "POST", Status: 200, Request: map[string]any{"url": "https://hook.test/a", "event": "refunded"}},
			}},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SidesEqual(tc.a, tc.b)
			want := Compare(tc.a, tc.b, nil).Equal
			if want != tc.want {
				t.Fatalf("test expectation mismatch: Compare.Equal=%v, want=%v", want, tc.want)
			}
			if got != want {
				t.Fatalf("SidesEqual=%v, Compare.Equal=%v", got, want)
			}
		})
	}
}

func TestSidesEqualMatchesCompareRandomized(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 99))
	extraSections := fakes.Sections()

	randValue := func() any {
		switch rng.IntN(6) {
		case 0:
			return nil
		case 1:
			return rng.IntN(2) == 0
		case 2:
			return fmt.Sprintf("v-%d", rng.IntN(4))
		case 3:
			return rng.IntN(4)
		case 4:
			return json.Number(fmt.Sprintf("%d", rng.IntN(4)))
		default:
			return map[string]any{"k": fmt.Sprintf("x%d", rng.IntN(3))}
		}
	}
	randRow := func() state.Row {
		if rng.IntN(8) == 0 {
			return nil
		}
		r := state.Row{}
		for i := range rng.IntN(3) {
			r[fmt.Sprintf("c%d", i)] = randValue()
		}
		return r
	}
	randFiles := func() *files.Tree {
		if rng.IntN(6) == 0 {
			return nil
		}
		m := map[string]files.File{}
		for range rng.IntN(4) {
			name := fmt.Sprintf("f%d.txt", rng.IntN(4))
			f := files.File{
				Size:        int64(rng.IntN(3)),
				SHA256:      fmt.Sprintf("h%d", rng.IntN(3)),
				ContentType: []string{"", "text/plain", "application/json"}[rng.IntN(3)],
			}
			if rng.IntN(5) == 0 {
				f.Symlink = fmt.Sprintf("target%d", rng.IntN(2))
			}
			if rng.IntN(3) == 0 {
				f.Metadata = map[string]string{"m": fmt.Sprintf("%d", rng.IntN(2))}
			}
			m[name] = f
		}
		return &files.Tree{Files: m}
	}
	randSide := func(name string, base *files.Tree) *Side {
		s := &Side{Name: name, BaseFiles: base, Files: randFiles()}
		if rng.IntN(3) == 0 {
			s.Setup = map[string]SetupSummary{}
			for i := range rng.IntN(2) {
				tbl := fmt.Sprintf("t%d", i)
				sum := SetupSummary{
					TableAdded: rng.IntN(3) == 0,
					Inserted:   rng.IntN(3),
					Updated:    rng.IntN(2),
				}
				if rng.IntN(2) == 0 {
					sum.ColumnsAdded = []string{"a"}
				} else if rng.IntN(2) == 0 {
					sum.ColumnsAdded = []string{}
				}
				s.Setup[tbl] = sum
			}
		}
		if rng.IntN(2) == 0 {
			s.Changes = Changes{}
			for i := range rng.IntN(3) {
				tbl := fmt.Sprintf("t%d", i)
				if rng.IntN(5) == 0 {
					s.Changes[tbl] = nil
					continue
				}
				tc := &TableChanges{Changes: map[string]Change{}}
				if rng.IntN(2) == 0 {
					tc.Key = []string{"c0"}
				}
				for j := range rng.IntN(3) {
					kind := []string{"insert", "update", "delete"}[rng.IntN(3)]
					ch := Change{Kind: kind}
					if kind != "insert" {
						ch.Before = randRow()
					}
					if kind != "delete" {
						ch.After = randRow()
					}
					tc.Changes[fmt.Sprintf("k%d", j)] = ch
				}
				s.Changes[tbl] = tc
			}
		}
		if rng.IntN(2) == 0 {
			n := rng.IntN(4)
			for i := range n {
				c := record.Call{
					Seq:    i + 1 + rng.IntN(2),
					Method: []string{"GET", "POST"}[rng.IntN(2)],
					Path:   fmt.Sprintf("/p%d", rng.IntN(3)),
					Status: []int{200, 201, 404}[rng.IntN(3)],
				}
				switch rng.IntN(5) {
				case 0:
					c.Service = "app"
					c.Response = map[string]any{"v": randValue()}
				case 1:
					c.Service = "blocked"
					c.Host = fmt.Sprintf("h%d.example", rng.IntN(2))
				case 2:
					c.Service = "mail"
					c.Path = "/emails"
					c.Request = map[string]any{"to": "u@example.com", "subject": "s", "text": fmt.Sprintf("body-%d", rng.IntN(2))}
				case 3:
					c.Service = "sms"
					c.Path = "/2010-04-01/Accounts/AC1/Messages.json"
					c.Request = map[string]any{"To": "+15550001", "Body": fmt.Sprintf("hi-%d", rng.IntN(2))}
				default:
					c.Service = "stripe"
					c.Request = map[string]any{"amt": randValue()}
				}
				s.Calls = append(s.Calls, c)
			}
		}
		_ = extraSections
		return s
	}

	cloneSide := func(src *Side, name string) *Side {
		dst := &Side{Name: name, BaseFiles: src.BaseFiles}
		if src.Setup != nil {
			dst.Setup = map[string]SetupSummary{}
			for k, v := range src.Setup {
				dst.Setup[k] = v
			}
		}
		if src.Changes != nil {
			dst.Changes = Changes{}
			for k, v := range src.Changes {
				if v == nil {
					dst.Changes[k] = nil
					continue
				}
				tc := &TableChanges{Key: append([]string(nil), v.Key...), Changes: map[string]Change{}}
				for ck, cv := range v.Changes {
					tc.Changes[ck] = cv
				}
				dst.Changes[k] = tc
			}
		}
		if src.Files != nil {
			m := map[string]files.File{}
			for k, v := range src.Files.Files {
				m[k] = v
			}
			dst.Files = &files.Tree{Files: m}
		}
		dst.Calls = append([]record.Call(nil), src.Calls...)
		return dst
	}

	for iter := range 400 {
		baseA := randFiles()
		baseB := baseA
		if rng.IntN(3) == 0 {
			baseB = randFiles()
		}
		a := randSide("a", baseA)
		var b *Side
		if rng.IntN(2) == 0 {
			b = cloneSide(a, "b")
			b.BaseFiles = baseB
			switch rng.IntN(6) {
			case 0:
				if len(b.Calls) > 0 {
					b.Calls[0].Seq += 10
				}
			case 1:
				if b.Setup == nil {
					b.Setup = map[string]SetupSummary{}
				}
				b.Setup["extra"] = SetupSummary{Deleted: 1}
			case 2:
				if b.Changes == nil {
					b.Changes = Changes{}
				}
				b.Changes["mut"] = &TableChanges{Changes: map[string]Change{"k": {Kind: "insert", After: state.Row{"id": 1}}}}
			case 3:
				if b.Files == nil {
					b.Files = &files.Tree{Files: map[string]files.File{}}
				}
				b.Files.Files["mut.txt"] = files.File{Size: 1, SHA256: "mut"}
			case 4:
				b.Calls = append(b.Calls, record.Call{Seq: 99, Service: "stripe", Method: "POST", Path: "/mut", Status: 200})
			case 5:
				for _, tc := range b.Changes {
					if tc != nil && len(tc.Changes) > 0 {
						for k, v := range tc.Changes {
							delete(tc.Changes, k)
							tc.Changes["renamed-"+k] = v
							break
						}
					}
				}
			}
		} else {
			b = randSide("b", baseB)
		}
		got := SidesEqual(a, b)
		want := Compare(a, b, nil).Equal
		if got != want {
			t.Fatalf("iter %d: SidesEqual=%v, Compare.Equal=%v\na=%+v\nb=%+v", iter, got, want, a, b)
		}
	}
}

func TestMixedNumericRowTypes(t *testing.T) {
	side := func(n any) *Side {
		return &Side{Changes: Changes{"items": {Key: []string{"id"}, Changes: map[string]Change{
			"[1]": {Kind: "insert", After: state.Row{"id": 1, "n": n}},
		}}}}
	}
	for _, pair := range [][2]any{{int32(5), int64(5)}, {uint8(5), 5}, {float32(1.5), 1.5}} {
		a, b := side(pair[0]), side(pair[1])
		if !SidesEqual(a, b) || !Compare(a, b, nil).Equal {
			t.Errorf("different results for equivalent %T and %T values", pair[0], pair[1])
		}
	}
}
