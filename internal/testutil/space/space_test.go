package space

import "testing"

func TestAdditional(t *testing.T) {
	source := merge([]extent{{100, 200}, {150, 250}, {300, 400}})
	for _, tc := range []struct {
		name string
		fork []extent
		want int64
	}{
		{"shared", []extent{{100, 250}, {300, 400}}, 0},
		{"copy", []extent{{1000, 1250}}, 250},
		{"partial rewrite", []extent{{100, 175}, {200, 250}, {300, 400}, {1000, 1025}}, 25},
		{"overlap boundaries", []extent{{50, 125}, {225, 325}, {375, 450}}, 150},
		{"deduplicate", []extent{{1000, 1100}, {1050, 1150}}, 150},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Additional(Allocation{extents: source}, Allocation{extents: merge(tc.fork)}); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestInlineChargeIsNeverSubtracted(t *testing.T) {
	source := Allocation{extents: []extent{{100, 200}}, private: 4096}
	fork := Allocation{extents: []extent{{100, 200}}, private: 8192}
	if got := Additional(source, fork); got != 8192 {
		t.Fatalf("got %d, want 8192", got)
	}
}
