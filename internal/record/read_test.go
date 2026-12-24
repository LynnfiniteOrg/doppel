package record

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

const testLineLimit = 1 << 20

func readOneByOne(data []byte, entries map[int]largeLine) ([]Call, error) {
	var calls []Call
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 32<<10), testLineLimit)
	for sc.Scan() {
		c, err := decodeLine(sc.Bytes(), len(calls)+1, entries)
		if err != nil {
			return nil, err
		}
		calls = append(calls, c)
	}
	return calls, sc.Err()
}

func callLog(t testing.TB, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	for i := range n {
		c := Call{Seq: i + 1, Service: "queue", Kind: Request, Method: "POST", Path: fmt.Sprintf("/lmove/%d", i), Status: 200,
			Query:    map[string]any{"n": json.Number(fmt.Sprintf("%d.50", i))},
			Request:  []any{"LMOVE", "ready", "busy", fmt.Sprintf("job-%d", i), strings.Repeat("x", i%700)},
			Response: map[string]any{"result": fmt.Sprintf("job-%d", i), "big": 1 << 60},
			Headers:  map[string]any{"idempotency-key": fmt.Sprintf("key-%d", i)}}
		line, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return buf.Bytes()
}

func readWith(data []byte, entries map[int]largeLine, workers int) ([]Call, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 32<<10), testLineLimit)
	return decodeLines(sc, entries, workers)
}

func TestBatchedReadMatchesReadingLineByLine(t *testing.T) {
	log := callLog(t, 5000)
	if n := bytes.Count(log, []byte("\n")); n < 4*readBatchLines {
		t.Fatalf("the log has %d lines, too few to span several batches", n)
	}
	lines := bytes.SplitAfter(log, []byte("\n"))
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	cases := map[string][]byte{
		"empty":                  nil,
		"one call":               lines[0],
		"one batch":              join(lines[:readBatchLines-1]...),
		"exactly one batch":      join(lines[:readBatchLines]...),
		"many batches":           log,
		"no final newline":       bytes.TrimSuffix(log, []byte("\n")),
		"blank line":             join(join(lines[:1200]...), []byte("\n"), join(lines[1200:]...)),
		"bad line early":         join(join(lines[:3]...), []byte("{\"seq\": nope}\n"), join(lines[3:]...)),
		"bad line late":          join(join(lines[:4100]...), []byte("{\"seq\": nope}\n"), join(lines[4100:]...)),
		"two bad lines":          join(join(lines[:700]...), []byte("[1]\n"), join(lines[700:3000]...), []byte("{\"seq\": nope}\n"), join(lines[3000:]...)),
		"truncated last line":    log[:len(log)-40],
		"bad line then too long": join(join(lines[:900]...), []byte("[1]\n"), bytes.Repeat([]byte("x"), testLineLimit+1)),
	}
	for name, data := range cases {
		want, wantErr := readOneByOne(data, nil)
		for _, workers := range []int{1, 2, readWorkers} {
			got, err := readWith(data, nil, workers)
			if fmt.Sprint(err) != fmt.Sprint(wantErr) {
				t.Errorf("%s with %d workers: error %v, want %v", name, workers, err, wantErr)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s with %d workers: calls differ from reading line by line (%d and %d calls)", name, workers, len(got), len(want))
			}
			if (got == nil) != (want == nil) {
				t.Errorf("%s with %d workers: nil calls %v, want %v", name, workers, got == nil, want == nil)
			}
		}
	}
}

func TestBatchedReadKeepsCallsBeforeALineThatIsTooLong(t *testing.T) {
	log := callLog(t, 2000)
	data := append(bytes.Clone(log), bytes.Repeat([]byte("x"), testLineLimit+1)...)
	want, wantErr := readOneByOne(data, nil)
	if wantErr == nil || len(want) != 2000 {
		t.Fatalf("reference read: %d calls, error %v", len(want), wantErr)
	}
	for _, workers := range []int{1, readWorkers} {
		got, err := readWith(data, nil, workers)
		if fmt.Sprint(err) != fmt.Sprint(wantErr) || !reflect.DeepEqual(got, want) {
			t.Errorf("%d workers: %d calls and error %v, want %d calls and %v", workers, len(got), err, len(want), wantErr)
		}
	}
}

func TestBatchedReadReusesIndexedLargeResponses(t *testing.T) {
	dir := t.TempDir()
	r, err := CreateRun(dir + "/calls.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("asset\n"), 40000)
	big := Call{Service: "app", Kind: Response, Method: "GET", Status: 200, Path: "/app.js", Response: string(body),
		Traffic: &Traffic{Path: "/app.js", ResponseBody: body}}
	for i := range 3 * readBatchLines {
		if i%400 == 7 {
			r.Add(big)
		} else {
			r.Add(Call{Service: "queue", Kind: Request, Method: "POST", Path: fmt.Sprintf("/job/%d", i), Status: 200, Request: []any{"job", i}})
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if len(r.index.entries) != 2 {
		t.Fatalf("indexed %d large responses, want 2", len(r.index.entries))
	}
	got, err := r.Load()
	if err != nil {
		t.Fatal(err)
	}
	want, err := Load(dir + "/calls.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3*readBatchLines || !reflect.DeepEqual(got, want) {
		t.Fatalf("indexed read of %d calls differs from a plain read of %d", len(got), len(want))
	}
}

func BenchmarkReadCallLog(b *testing.B) {
	log := callLog(b, 75000)
	b.SetBytes(int64(len(log)))
	for _, workers := range []int{1, readWorkers} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			for b.Loop() {
				if calls, err := readWith(log, nil, workers); err != nil || len(calls) != 75000 {
					b.Fatal(len(calls), err)
				}
			}
		})
	}
}

type endlessLine struct{}

func (endlessLine) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

func TestReadLimitsTheLengthOfALine(t *testing.T) {
	call := Call{Seq: 1, Service: "queue", Kind: Request, Request: strings.Repeat("x", 5<<20)}
	line, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	line = append(line, '\n')
	if calls, err := Read(bytes.NewReader(line)); err != nil || len(calls) != 1 || !reflect.DeepEqual(calls[0].Request, call.Request) {
		t.Fatalf("a 5 MiB line, as one pipelined Redis call can write: %d calls, %v", len(calls), err)
	}
	const twiceTheLimit = 128 << 20
	calls, err := Read(io.MultiReader(bytes.NewReader(line), io.LimitReader(endlessLine{}, twiceTheLimit)))
	if !errors.Is(err, bufio.ErrTooLong) || len(calls) != 1 {
		t.Fatalf("a line over 64 MiB: %d calls, %v, want the call before it and %v", len(calls), err, bufio.ErrTooLong)
	}
}
