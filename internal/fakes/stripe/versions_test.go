package stripe

import (
	"slices"
	"strings"
	"testing"
)

func TestParseVersion(t *testing.T) {
	latest := latestVersion().shape
	if len(supportedVersions) != 35 || !slices.IsSorted(supportedVersions) || !slices.IsSorted(unsupportedVersions) {
		t.Fatalf("version lists: %d supported", len(supportedVersions))
	}
	for _, v := range supportedVersions {
		if got, err := parseVersion(v, ""); err != nil || got != exactVersion(v) {
			t.Errorf("%s: %v %v", v, got, err)
		}
	}
	for _, c := range []struct{ text, shape, warning, refused string }{
		{"2027-01-27.endive", latest, "newer than this doppel knows", ""},
		{"2020-08-27;link_beta=v1", "2020-08-27", "ignored the beta part", ""},
		{"2027-01-27.endive; x_beta=v1", latest, "newer than this doppel knows", ""},
		{" 2024-06-20 ", "2024-06-20", "", ""},
		{"2027-03-31.fern", "", "", "does not support Stripe API version 2027-03-31.fern"},
		{"2026-12-16.preview", "", "", "does not support"},
		{"2019-12-03", "", "", "does not support"},
		{"2025-03-01.dashboard", "", "", "does not support"},
		{"2019-2-19", "", "", "Invalid Stripe API version: 2019-2-19"},
		{"2024-06-21", "", "", "Invalid"},
		{"2026-12-01.endive", "", "", "Invalid"},
		{"2025-04-28.acacia", "", "", "Invalid"},
		{"2027-02-31.endive", "", "", "Invalid"},
		{"2027-01-01", "", "", "Invalid"},
		{"latest", "", "", "Invalid"},
		{"", "", "", "Invalid"},
	} {
		v, err := parseVersion(c.text, "")
		if c.refused != "" {
			if err == nil || err.status != 400 || !strings.Contains(err.body["error"].(object)["message"].(string), c.refused) {
				t.Errorf("%q: got %v %v, want a refusal with %q", c.text, v, err, c.refused)
			}
			continue
		}
		if err != nil || v.shape != c.shape || !strings.Contains(v.warning, c.warning) || (c.warning == "") != (v.warning == "") {
			t.Errorf("%q: %+v %v", c.text, v, err)
		}
	}
}

func TestSameVersionLine(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"2025-03-31.basil", "2025-08-27.basil", true},
		{"2025-08-27.basil", "2025-09-30.clover", false},
		{"2024-06-20", "2024-06-20", true},
		{"2024-04-10", "2024-06-20", false},
		{"2024-06-20", "2024-09-30.acacia", false},
	} {
		if got := sameVersionLine(c.a, c.b); got != c.want {
			t.Errorf("%s and %s: %v", c.a, c.b, got)
		}
	}
}
