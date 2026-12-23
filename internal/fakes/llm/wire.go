package llm

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"unicode"
)

const (
	maxEmbedded   = 2048 * 3072    // numbers in one answer: OpenAI's most inputs, each of its longest vector
	maxEmbedSteps = 300_000 * 3072 // words times dimensions: OpenAI's most tokens for one request
	leastPerInput = 64             // what an input costs beside its numbers
)

// CheckEmbeddings refuses a request for more vectors than doppel makes at once.
func CheckEmbeddings(texts []string, dims int) error {
	if dims > maxEmbedded || len(texts) > maxEmbedded/max(dims, leastPerInput) {
		return fmt.Errorf("%d inputs with %d dimensions: that is more than the %d numbers doppel makes for one request", len(texts), dims, maxEmbedded)
	}
	words := 0
	for _, t := range texts {
		in := false
		for _, r := range t {
			letter := inWord(r)
			if letter && !in {
				words++
			}
			in = letter
		}
	}
	if words > maxEmbedSteps/dims {
		return fmt.Errorf("%d words with %d dimensions: that is more than doppel embeds in one request (%d words at this size)", words, dims, maxEmbedSteps/dims)
	}
	return nil
}

func inWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func Embedding(model, text string, dims int) []float32 {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !inWord(r) })
	if len(words) == 0 {
		words = []string{text}
	}
	acc := make([]float64, dims)
	for _, w := range words {
		seed := sha256.Sum256([]byte(model + "\x00" + w))
		x := binary.LittleEndian.Uint64(seed[:8])
		for i := range acc {
			x += 0x9e3779b97f4a7c15
			z := x
			z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
			z = (z ^ (z >> 27)) * 0x94d049bb133111eb
			z ^= z >> 31
			t := float64(float64(z>>11) * (1.0 / (1 << 53)))
			acc[i] += float64(t*2) - 1
		}
	}
	var ss float64
	for _, a := range acc {
		ss += float64(a * a)
	}
	norm := math.Sqrt(ss)
	out := make([]float32, dims)
	for i, a := range acc {
		out[i] = float32(a / norm)
	}
	return out
}

func Base64Floats(v []float32) string {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return base64.StdEncoding.EncodeToString(b)
}

func VectorDigest(v []float32) map[string]any {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	sum := sha256.Sum256(b)
	return map[string]any{"dimensions": len(v), "sha256": hex.EncodeToString(sum[:])}
}

type SSE struct {
	w http.ResponseWriter
	f http.Flusher
}

func StartSSE(w http.ResponseWriter, headers map[string]string) *SSE {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	for k, v := range headers {
		h.Set(k, v)
	}
	w.WriteHeader(200)
	f, _ := w.(http.Flusher)
	return &SSE{w: w, f: f}
}

func (s *SSE) Event(name string, v any) {
	b, _ := json.Marshal(v)
	s.Raw(name, string(b))
}

func (s *SSE) Raw(name, data string) {
	var buf bytes.Buffer
	if name != "" {
		fmt.Fprintf(&buf, "event: %s\n", name)
	}
	fmt.Fprintf(&buf, "data: %s\n\n", data)
	s.w.Write(buf.Bytes())
	if s.f != nil {
		s.f.Flush()
	}
}

func Pieces(text string) []string {
	var out []string
	start := 0
	for i, r := range text {
		if r == ' ' || r == '\n' {
			out = append(out, text[start:i+1])
			start = i + 1
		}
	}
	if start < len(text) || len(out) == 0 {
		out = append(out, text[start:])
	}
	return out
}

func JSONPieces(text string) []string {
	r := []rune(text)
	var out []string
	for len(r) > 16 {
		out = append(out, string(r[:16]))
		r = r[16:]
	}
	return append(out, string(r))
}

func ID(prefix string, n int) string { return fmt.Sprintf("%sdoppel%014d", prefix, n) }

func Decode(raw []byte) (map[string]any, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("trailing data after the JSON body")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the body must be a JSON object")
	}
	return m, nil
}

// CheckNumbers refuses a number that no program can read back, such as 1e400.
func CheckNumbers(v any) error {
	switch x := v.(type) {
	case json.Number:
		if _, err := x.Float64(); err != nil {
			return fmt.Errorf("the number %s is out of range", Clip(string(x), 40))
		}
	case []any:
		for _, c := range x {
			if err := CheckNumbers(c); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if err := CheckNumbers(x[k]); err != nil {
				return err
			}
		}
	}
	return nil
}

func LoadState(file string, v any) error {
	b, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return decodeJSON(b, v)
}

func SaveState(file string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, b, 0o644)
}
