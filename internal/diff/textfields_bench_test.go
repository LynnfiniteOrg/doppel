package diff

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

func textShapes() map[string][2]string {
	const size = fieldTextLimit - 1024
	rng := rand.New(rand.NewSource(1))
	fill := func(line func(i int) string) string {
		var b strings.Builder
		for i := 0; b.Len() < size; i++ {
			b.WriteString(line(i))
		}
		return b.String()
	}
	out := map[string][2]string{}
	out["unique lines, 1% changed"] = [2]string{
		fill(func(i int) string { return fmt.Sprintf("line %010d\n", i) }),
		fill(func(i int) string {
			if i%100 == 7 {
				return fmt.Sprintf("LINE %010d\n", i)
			}
			return fmt.Sprintf("line %010d\n", i)
		}),
	}
	out["unrelated unique lines"] = [2]string{
		fill(func(i int) string { return fmt.Sprintf("a %013d\n", i) }),
		fill(func(i int) string { return fmt.Sprintf("b %013d\n", i) }),
	}
	letters := "abcdefgh"
	var xs, ys strings.Builder
	for xs.Len() < size {
		c := letters[rng.Intn(len(letters))]
		xs.WriteString(string(c) + "\n")
		if rng.Intn(10) == 0 {
			ys.WriteString(string(letters[rng.Intn(len(letters))]) + "\n")
		} else {
			ys.WriteString(string(c) + "\n")
		}
	}
	out["short repeated lines, 10% changed"] = [2]string{xs.String(), ys.String()}
	var as, bs strings.Builder
	for i := 0; as.Len() < size; i++ {
		if i%1000 == 0 {
			fmt.Fprintf(&as, "anchor %d\n", i)
			fmt.Fprintf(&bs, "anchor %d\n", i)
			continue
		}
		as.WriteString(string(letters[rng.Intn(4)]) + "\n")
		bs.WriteString(string(letters[4+rng.Intn(4)]) + "\n")
	}
	out["anchors every 1000 lines, all else differs"] = [2]string{as.String(), bs.String()}
	return out
}

func BenchmarkUnifiedLargeText(b *testing.B) {
	for name, pair := range textShapes() {
		b.Run(strings.ReplaceAll(name, " ", "_"), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				unified("a", "b", pair[0], pair[1])
			}
		})
	}
}
