package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/inputs"
)

func ExtraSections() []fake.Section { return fakes.Sections() }

func sectionByName(name string) (fake.Section, bool) {
	for _, s := range fakes.Sections() {
		if s.Name == name {
			return s, true
		}
	}
	return fake.Section{}, false
}

func sectionKey(s fake.Section, item map[string]any) string {
	parts := make([]string, len(s.Key))
	for i, k := range s.Key {
		parts[i] = k + "=" + canonical(item[k])
	}
	return s.Name + " " + strings.Join(parts, " ")
}

func (r *Report) compareSection(s fake.Section, a, b, c []map[string]any, haveControl bool) []ItemDiff {
	entries := func(items []map[string]any) []*entry {
		out := make([]*entry, len(items))
		for i, item := range items {
			key := sectionKey(s, item)
			path, _ := item["path"].(string)
			out[i] = newEntry(key+" "+path, key, item)
			out[i].shape = fmt.Sprint(item["status"])
			out[i].where = key
		}
		markIds(out)
		return out
	}
	return r.compareEntries(s.Name, entries, a, b, c, haveControl, func(item map[string]any) string { return sectionKey(s, item) }, nil, nil)
}

func (r *Report) extraCount() int {
	n := 0
	for _, items := range r.Extra {
		n += len(items)
	}
	return n
}

type reportJSON Report

func (r Report) MarshalJSON() ([]byte, error) {
	if r.extraCount() == 0 {
		return marshal((*reportJSON)(&r))
	}
	head, tail, err := r.halves()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.Write(head[:len(head)-1])
	for _, s := range ExtraSections() {
		items := r.Extra[s.Name]
		if len(items) == 0 {
			continue
		}
		b, err := marshal(items)
		if err != nil {
			return nil, err
		}
		name, _ := json.Marshal(s.Name)
		buf.WriteByte(',')
		buf.Write(name)
		buf.WriteByte(':')
		buf.Write(b)
	}
	buf.WriteByte(',')
	buf.Write(tail[1:])
	return buf.Bytes(), nil
}

func (r *Report) halves() (head, tail []byte, err error) {
	h := reportHead{r.Stale, r.StaleInputs, r.A, r.B, r.Control, r.Equal, r.Setup, r.Database, r.Files, r.Calls, r.Emails, r.SMS}
	if head, err = marshal(h); err != nil {
		return nil, nil, err
	}
	tail, err = marshal(reportTail{r.Responses, r.Blocked, r.Noise, r.Warnings, r.Notes, r.Expectations, r.Cost, r.Summary})
	return head, tail, err
}

type reportHead struct {
	Stale       inputs.Staleness `json:"stale"`
	StaleInputs []inputs.Change  `json:"stale_inputs,omitempty"`
	A           string           `json:"a"`
	B           string           `json:"b"`
	Control     string           `json:"control,omitempty"`
	Equal       bool             `json:"equal"`
	Setup       []SetupDiff      `json:"setup"`
	Database    []RowDiff        `json:"database"`
	Files       []FileDiff       `json:"files"`
	Calls       []ItemDiff       `json:"calls"`
	Emails      []ItemDiff       `json:"emails"`
	SMS         []ItemDiff       `json:"sms"`
}

type reportTail struct {
	Responses    []ItemDiff         `json:"responses"`
	Blocked      []ItemDiff         `json:"blocked"`
	Noise        []string           `json:"noise"`
	Warnings     []string           `json:"warnings"`
	Notes        []string           `json:"notes,omitempty"`
	Expectations *ExpectationResult `json:"expectations,omitempty"`
	Cost         *ReportCost        `json:"cost,omitempty"`
	Summary      *Summary           `json:"summary,omitempty"`
}

func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func (r *Report) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	decodeNumbers := func(data []byte, out any) error {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		return dec.Decode(out)
	}
	extra, err := takeExtra(raw, decodeNumbers)
	if err != nil {
		return err
	}
	rest, _ := json.Marshal(raw)
	if err := decodeNumbers(rest, (*reportJSON)(r)); err != nil {
		return err
	}
	r.Extra = extra
	return nil
}

func takeExtra(raw map[string]json.RawMessage, decode func([]byte, any) error) (map[string][]ItemDiff, error) {
	var out map[string][]ItemDiff
	for _, s := range ExtraSections() {
		v, ok := raw[s.Name]
		if !ok {
			continue
		}
		delete(raw, s.Name)
		var items []ItemDiff
		if err := decode(v, &items); err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		if len(items) > 0 {
			if out == nil {
				out = map[string][]ItemDiff{}
			}
			out[s.Name] = items
		}
	}
	return out, nil
}
