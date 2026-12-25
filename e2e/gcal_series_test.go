package e2e

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGcalSeriesComesBeforeItsCancelledMeetings(t *testing.T) {
	t.Parallel()
	does := func(old, new string) string { return fixtureApp(t, "gcalseries", "series/server.mjs", old, new) }
	const (
		cancelTwelve = `for (let d = 10; d < 22; d++) await api("DELETE", meeting(id, d));`
		calendar     = "gcal://firebase-adminsdk-doppel@booking-demo.iam.gserviceaccount.com/"
		seeded       = "doppel0000000000000002"
	)
	e := &env{t: t, b: backend{"sqlite", "doppel.gcalseries.json"}, app: does(`await api("DELETE", meeting(id, "09"));`, cancelTwelve), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	for _, tc := range []struct {
		name, line, first string
		cancelled         int
	}{
		{"created", `const { id } = await api("POST", "", hours("Clinic")); ` + cancelTwelve, "added file: " + calendar + "doppel", 12},
		{"renamed", `await api("PATCH", "/" + series, { summary: "z" });`, "changed file: " + calendar + seeded, 12},
		{"moved", `await api("PATCH", "/" + series, { start: at("2026-01-05T11:00:00"), end: at("2026-01-05T12:00:00") });`, "changed file: " + calendar + seeded, 0},
		{"deleted", `await api("DELETE", "/" + series);`, "removed file: " + calendar + seeded, 12},
	} {
		out, code := e.checkText("--base", e.app, "--code", does("// holiday\n", tc.line+"\n"), "--control=off")
		_, after, _ := strings.Cut(out, "\n  1. ")
		first, _, _ := strings.Cut(after, "\n")
		if code != 1 || !strings.Contains(first, tc.first) || strings.Contains(first, "/cancelled/") || (strings.Count(out, "/cancelled/2026") >= 12) != (tc.cancelled == 12) || (tc.cancelled == 0 && strings.Contains(out, "/cancelled/")) {
			t.Errorf("%s: exit %d, first %q\n%s", tc.name, code, first, out)
		}
	}
}

func TestGcalCancelledMeetings(t *testing.T) {
	t.Parallel()
	does := func(line string) string {
		return fixtureApp(t, "gcalseries", "series/server.mjs", "// holiday\n", line+"\n")
	}
	const (
		calendar      = "gcal://firebase-adminsdk-doppel@booking-demo.iam.gserviceaccount.com/"
		series        = "doppel0000000000000002"
		nothing       = "// nothing"
		deleteTuesday = `await api("DELETE", meeting(series, "06"));`
		cancelTuesday = `await api("PATCH", meeting(series, "06"), { status: "cancelled" });`
		rename        = `await api("PATCH", "/" + series, { summary: "Office hours" + " (new)" });`
		shift         = `await api("PATCH", "/" + series, { start: at("2026-01-05T11:00:00"), end: at("2026-01-05T12:00:00") });`
		back          = `await api("PATCH", "/" + series, { start: at("2026-01-05T10:00:00"), end: at("2026-01-05T11:00:00") });`
		shorten       = `await api("PATCH", "/" + series, { recurrence: ["RRULE:FREQ=DAILY;COUNT=1"] });`
		remove        = `await api("DELETE", "/" + series);`
		tuesday       = calendar + series + "/cancelled/20260106T100000Z"
		wednesday     = calendar + series + "/cancelled/20260107T100000Z"
		friday        = calendar + series + "/cancelled/20260109T100000Z"
		liveFriday    = calendar + series + "_20260109T100000Z"
	)
	e := &env{t: t, b: backend{"sqlite", "doppel.gcalseries.json"}, app: does(nothing), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	apps := map[string]string{nothing: e.app}
	for _, tc := range []struct {
		name, base, branch string
		files              []string
	}{
		{"unchanged", nothing, nothing, nil},
		{"unchanged, cancelling", cancelTuesday, cancelTuesday, nil},
		{"DELETE", nothing, deleteTuesday, []string{"added " + tuesday}},
		{"PATCH", nothing, cancelTuesday, []string{"added " + tuesday}},
		{"no longer cancelled", deleteTuesday, nothing, []string{"added " + tuesday}},
		{"DELETE or PATCH", deleteTuesday, cancelTuesday, nil},
		{"renaming the series before or after", rename + deleteTuesday, deleteTuesday + rename, nil},
		{"PUT without a title", deleteTuesday, `await api("PUT", meeting(series, "06"), { status: "cancelled", start: at("2026-01-06T10:00:00"), end: at("2026-01-06T11:00:00") });`, nil},
		{"another day", deleteTuesday, `await api("DELETE", meeting(series, "07"));`, []string{"added " + tuesday, "added " + wednesday}},
		{"brought back", nothing, `await api("PATCH", meeting(series, "09"), { status: "confirmed" });`, []string{"removed " + friday, "added " + liveFriday}},
		{"DELETE, then moving the series", deleteTuesday + shift, shift, []string{"added " + tuesday}},
		{"PATCH, then moving the series", cancelTuesday + shift, shift, []string{"added " + tuesday}},
		{"moving the series and back", deleteTuesday + shift + back, shift + back, []string{"added " + tuesday}},
		{"shortening the series", cancelTuesday + shorten, shorten, []string{"added " + tuesday}},
		{"deleting the series", deleteTuesday + remove, remove, nil},
		{"unchanged, moving the series", deleteTuesday + shift, cancelTuesday + shift, nil},
		{"made and deleted", nothing, `const { id } = await api("POST", "", { summary: "x", start: at("2026-01-06T15:00:00"), end: at("2026-01-06T16:00:00") }); await api("DELETE", "/" + id);`, nil},
	} {
		for _, code := range []string{tc.base, tc.branch} {
			if apps[code] == "" {
				apps[code] = does(code)
			}
		}
		want := 0
		if tc.files != nil {
			want = 1
		}
		for _, control := range []string{"off", "always"} {
			out := e.check(want, "--base", apps[tc.base], "--code", apps[tc.branch], "--control="+control)
			var got []string
			for _, f := range out.Diff.Files {
				view := f.A
				if view == nil {
					view = f.B
				}
				got = append(got, view.Change+" "+f.Path)
				if strings.Contains(f.Path, "/cancelled/") && (view.Metadata["summary"] != "Office hours" || view.Metadata["status"] != "cancelled" ||
					!strings.HasPrefix(view.Metadata["original_start"], "2026-01-0")) {
					t.Errorf("%s: the report doesn't say what was cancelled: %+v", tc.name, view)
				}
			}
			if !slices.Equal(got, tc.files) || len(out.Diff.Noise) != 0 || len(out.Diff.Calls)+len(out.Diff.Responses)+len(out.Diff.Database) != 0 {
				t.Errorf("%s, control %s:\n got %q\nwant %q\nnoise %q, calls %v, responses %v", tc.name, control, got, tc.files, out.Diff.Noise, out.Diff.Calls, out.Diff.Responses)
			}
		}
	}
}

func TestGcalImportUpdatesTheSeries(t *testing.T) {
	t.Parallel()
	does := func(line string) string {
		return fixtureApp(t, "gcalseries", "series/server.mjs", "// holiday\n", line+"\n")
	}
	const (
		again   = `const { iCalUID } = await api("GET", "/" + series); await api("POST", "/import", { ...hours("Clinic"), iCalUID });`
		nothing = "// nothing"
	)
	e := &env{t: t, b: backend{"sqlite", "doppel.gcalseries.json"}, app: fixtureApp(t, "gcalseries", "series/server.mjs", `await api("DELETE", meeting(id, "09"));`,
		`for (let d = 10; d < 20; d++) await api("PATCH", meeting(id, d), { summary: "Day " + d });`), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	quiet, imports := does(nothing), does(again)
	for range 2 {
		e.check(0, "--base", imports, "--code", imports, "--control=off")
		out := e.check(1, "--base", quiet, "--code", imports, "--control=off")
		if len(out.Diff.Files) != 1 || !strings.HasSuffix(out.Diff.Files[0].Path, "/doppel0000000000000002") {
			t.Errorf("an import changes the series and none of its meetings: %+v", out.Diff.Files)
		}
	}
}

func TestGcalOffsetIgnoresTheComputersTimeZone(t *testing.T) {
	t.Parallel()
	app := fixtureApp(t, "gcalseries", "series/server.mjs", "// holiday\n", `const { id } = await api("POST", "", { summary: "Clinic", start: { dateTime: "2026-03-22T10:00:00+01:00" }, end: { dateTime: "2026-03-22T11:00:00+01:00" }, recurrence: ["RRULE:FREQ=WEEKLY;COUNT=3"] });
  await api("DELETE", "/" + id + "_20260405T090000Z");`+"\n")
	for _, zone := range []string{"UTC", "Europe/Paris"} {
		e := &env{t: t, b: backend{"sqlite", "doppel.gcalseries.json"}, app: app, store: filepath.Join(t.TempDir(), "store"), extras: []string{"TZ=" + zone}}
		e.snapshot("base")
		e.check(0, "--code", app, "--control=off")
	}
}
