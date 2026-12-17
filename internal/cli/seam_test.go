package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type pagerConfig struct {
	Channel string `json:"channel"`
}

func (c *pagerConfig) Check([]string) error {
	if c.Channel == "" {
		c.Channel = "ops"
	}
	if c.Channel != "ops" {
		return fmt.Errorf("fakes.pager.channel %q is not supported (ops)", c.Channel)
	}
	return nil
}

var pagesSection = fake.Section{Name: "pages", Title: "Pages", Key: []string{"to"}, Label: []string{"to", "text"}, Required: []string{"to"}}

var pager = fake.Kind{
	Name:   "pager",
	Config: func() fake.Config { return &pagerConfig{} },
	Vars:   func(fake.Config) []string { return []string{"DOPPEL_FAKE_PAGER_URL"} },
	Start: func(_ fake.Config, h *fake.Host) (fake.Instance, error) {
		url, err := h.Serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.Activity.Begin()
			defer h.Activity.End()
			body, _ := io.ReadAll(r.Body)
			var page map[string]any
			if r.Method != "POST" || r.URL.Path != "/pages" || json.Unmarshal(body, &page) != nil {
				w.WriteHeader(404)
				h.Recorder.Add(record.Call{Service: "pager", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Status: 404})
				return
			}
			w.WriteHeader(202)
			h.Recorder.Add(record.Call{Service: "pager", Kind: record.Request, Method: r.Method, Path: r.URL.Path, Request: page, Status: 202})
		}))
		if err != nil {
			return nil, err
		}
		return pagerInstance{"DOPPEL_FAKE_PAGER_URL": url}, nil
	},
	Entries: func(c record.Call) (string, []map[string]any, bool) {
		page, ok := c.Request.(map[string]any)
		if c.Service != "pager" || c.Status >= 300 || !ok {
			return "", nil, false
		}
		return "pages", []map[string]any{page}, true
	},
	Sections: []fake.Section{pagesSection},
}

type pagerInstance map[string]string

func (p pagerInstance) Env() map[string]string { return p }
func (pagerInstance) Close() error             { return nil }

func runPager(t *testing.T, c config.Fakes, pages ...string) []record.Call {
	t.Helper()
	dir := t.TempDir()
	rec, err := record.Create(filepath.Join(dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	set, err := fakes.Start(c, filepath.Join(dir, "fakes"), func() time.Time { return time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC) }, rec, record.NewActivity(), record.NewGate(), false)
	if err != nil {
		t.Fatal(err)
	}
	url := set.Env()["DOPPEL_FAKE_PAGER_URL"]
	named := false
	for _, a := range set.Addresses() {
		named = named || (a[0] == strings.TrimPrefix(url, "http://") && a[1] == "doppel-fake-pager")
	}
	if !named {
		t.Errorf("the fake's address isn't named doppel-fake-pager: %v", set.Addresses())
	}
	for _, p := range pages {
		to, text, _ := strings.Cut(p, ":")
		body, _ := json.Marshal(map[string]string{"to": to, "text": text})
		resp, err := http.Post(url+"/pages", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if err := set.Close(); err != nil {
		t.Fatal(err)
	}
	rec.Close()
	calls, err := record.Load(filepath.Join(dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return calls
}

func TestAFakeIsOneRegistration(t *testing.T) {
	remove, err := fakes.Register(pager)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()

	path := filepath.Join(t.TempDir(), "doppel.json")
	cfg := `{"state":{"type":"sqlite"},"app":{"command":["app"]},"scenarios":{"default":{"command":["s"]}},"fakes":{"pager":{}}}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Fakes["pager"].(*pagerConfig).Channel; got != "ops" {
		t.Fatalf("default channel %q", got)
	}
	if !inputs.Generated(c, "DOPPEL_FAKE_PAGER_URL") {
		t.Error("the fake's variable must stay symbolic in fingerprints")
	}
	bad := strings.Replace(cfg, `"pager":{}`, `"pager":{"channel":"x"}`, 1)
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), `fakes.pager.channel "x" is not supported`) {
		t.Fatalf("a bad section is a config error: %v", err)
	}

	a := &diff.Side{Name: "base", Calls: runPager(t, c.Fakes, "alice:deploy failed", "bob:disk full")}
	b := &diff.Side{Name: "branch", Calls: runPager(t, c.Fakes, "alice:deploy failed!")}

	same := diff.Compare(a, a, nil)
	sameJSON, _ := json.Marshal(same)
	var text, md bytes.Buffer
	renderDiff(&text, same)
	renderMarkdown(&md, same)
	if !same.Equal || strings.Contains(string(sameJSON), `"pages"`) || strings.Contains(text.String(), "pages") || strings.Contains(md.String(), "Pages") {
		t.Fatalf("an empty declared section must be left out:\n%s\n%s\n%s", sameJSON, text.String(), md.String())
	}

	r := diff.Compare(a, b, nil)
	pages := r.Extra["pages"]
	if r.Equal || len(pages) != 2 || pages[0].Change != "changed" || pages[0].Fields[0].Path != "text" || pages[1].Change != "only_in_a" {
		t.Fatalf("pages: %+v", pages)
	}
	if len(r.Calls) != 0 {
		t.Fatalf("pages are not calls: %+v", r.Calls)
	}
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if i, j, k := strings.Index(s, `"sms":`), strings.Index(s, `"pages":`), strings.Index(s, `"responses":`); i < 0 || !(i < j && j < k) {
		t.Fatalf("pages must come after sms and before responses: %s", s)
	}
	var back diff.Report
	if err := json.Unmarshal(out, &back); err != nil || len(back.Extra["pages"]) != 2 {
		t.Fatalf("round trip: %v %+v", err, back.Extra)
	}
	text.Reset()
	md.Reset()
	renderDiff(&text, r)
	renderMarkdown(&md, r)
	for _, want := range []string{"\npages\n", `changed: "alice": "deploy failed"`, `only in base: "bob": "disk full"`, "differ in 2 places"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text report lacks %q:\n%s", want, text.String())
		}
	}
	for _, want := range []string{"## Pages\n\n0 added, 1 missing, 1 changed.", "Missing from branch: &#34;bob&#34;: &#34;disk full&#34;"} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("Markdown report lacks %q:\n%s", want, md.String())
		}
	}

	saved, err := diff.ParseExpectations(out)
	if err != nil {
		t.Fatal(err)
	}
	if res := saved.Match(r, nil); !res.AsExpected || len(res.Expected) != 2 {
		t.Fatalf("saved approval: %+v", res)
	}
	rules := `{"expect":[
		{"section":"pages","match":{"change":"only_in_a","a":{"to":"bob"},"b":null}},
		{"section":"pages","match":{"change":"changed","a":{"to":"alice"},"b":{"to":"alice"},"fields":[{"path":"text","a":"deploy failed","b":"deploy failed!"}]}}
	]}`
	hand, err := diff.ParseExpectations([]byte(rules))
	if err != nil {
		t.Fatal(err)
	}
	if res := hand.Match(r, nil); !res.AsExpected {
		t.Fatalf("hand-written approval: %+v", res)
	}
	if _, err := diff.ParseExpectations([]byte(`{"expect":[{"section":"pages","match":{"change":"only_in_a","a":{"text":"disk full"},"b":null}}]}`)); err == nil || !strings.Contains(err.Error(), "pages match needs to") {
		t.Fatalf("a rule must name the required keys: %v", err)
	}
}

func TestSharedSectionsMustAgree(t *testing.T) {
	remove, err := fakes.Register(pager)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	twin := pager
	twin.Name = "pager_two"
	removeTwin, err := fakes.Register(twin)
	if err != nil {
		t.Fatalf("an identical declaration must be accepted: %v", err)
	}
	removeTwin()
	other := twin
	other.Sections = []fake.Section{{Name: "pages", Title: "Pages", Key: []string{"recipient"}, Label: []string{"text"}, Required: []string{"recipient"}}}
	if _, err := fakes.Register(other); err == nil || !strings.Contains(err.Error(), "declared differently") {
		t.Fatalf("a different declaration must be refused: %v", err)
	}
}
