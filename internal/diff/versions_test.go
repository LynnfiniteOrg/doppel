package diff

import (
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestSeveralVersionsInOneRunAreNamed(t *testing.T) {
	side := func(name string, versions ...string) *Side {
		s := &Side{Name: name}
		for i, v := range versions {
			s.Calls = append(s.Calls, record.Call{Seq: i + 1, Service: "stripe", Kind: record.Request, Method: "GET", Path: "/v1/customers", Status: 200, APIVersion: v})
		}
		return s
	}
	r := Compare(side("a", "2025-03-31.basil", "2024-06-20", ""), side("b", "2024-06-20", "2025-03-31.basil", ""), nil)
	if !r.Equal || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "stripe: one run used API versions 2024-06-20 and 2025-03-31.basil") {
		t.Fatalf("equal %v, warnings %q", r.Equal, r.Warnings)
	}
	if r := Compare(side("a", "2024-06-20"), side("b", "2025-03-31.basil"), nil); len(r.Warnings) != 0 {
		t.Fatalf("an upgrade isn't a mix: %q", r.Warnings)
	}
}
