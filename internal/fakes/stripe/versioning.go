package stripe

import (
	"fmt"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

type change struct {
	since, object string
	down          func(f *Fake, out, stored object)
}

var changes []change

type versioning struct {
	set      apiVersion
	saved    string
	restored bool
	request  apiVersion
	seen     []string
	notes    []string
	created  []string
	at       string
}

type views map[string]object

func (f *Fake) loadVersions() {
	f.versions.restored = len(f.data.Objects) > 0
	if v, err := parseVersion(f.data.APIVersion, ""); err == nil {
		f.versions.saved = v.asked
	} else {
		f.data.APIVersion = ""
	}
}

func (f *Fake) SetAPIVersion(text string) error {
	if text == "" {
		return nil
	}
	v, err := parseVersion(text, "")
	if err != nil {
		return fmt.Errorf("%s", err.body["error"].(object)["message"])
	}
	f.mu.Lock()
	f.versions.set = v
	f.mu.Unlock()
	return nil
}

func (f *Fake) knownVersion() (apiVersion, string) {
	if f.versions.set.shape != "" {
		return f.versions.set, "setting"
	}
	if f.versions.saved != "" {
		v, _ := parseVersion(f.versions.saved, "")
		return v, "snapshot"
	}
	return apiVersion{}, ""
}

func (f *Fake) guessedVersion() apiVersion {
	if f.versions.restored {
		return exactVersion(unknownStateVersion)
	}
	return latestVersion()
}

func (f *Fake) requestVersion(header string) (v apiVersion, warnings []string, err *apiError) {
	if strings.TrimSpace(header) == "" {
		if v, from := f.knownVersion(); from != "" {
			warnings = v.warnings()
			if from == "snapshot" && len(f.data.APIVersions) > 1 {
				warnings = append(warnings, f.severalVersions())
			}
			return v, warnings, nil
		}
		v = f.guessedVersion()
		return v, []string{fmt.Sprintf("the app called Stripe without a Stripe-Version, so the fake Stripe answered as %s; real Stripe uses your account's default version. Set fakes.stripe.api_version in doppel.json to that version", v.asked)}, nil
	}
	v, err = parseVersion(header, "")
	if err != nil {
		return v, nil, err
	}
	return v, append(v.warnings(), f.noteVersion(v.asked)...), nil
}

func (v apiVersion) warnings() []string {
	if v.warning == "" {
		return nil
	}
	return []string{v.warning}
}

func (f *Fake) noteVersion(version string) []string {
	if !slices.Contains(f.versions.seen, version) {
		f.versions.seen = append(f.versions.seen, version)
	}
	if f.versions.saved == "" {
		f.data.APIVersion = max(f.data.APIVersion, version)
		f.data.APIVersions = slices.Sorted(slices.Values(f.versions.seen))
	}
	if f.versions.set.shape != "" || len(f.data.APIVersions) < 2 && len(f.versions.seen) < 2 {
		return nil
	}
	return []string{f.severalVersions()}
}

func (f *Fake) severalVersions() string {
	versions := slices.Clone(f.versions.seen)
	if len(f.data.APIVersions) > 1 {
		versions = append(versions, f.data.APIVersions...)
	}
	slices.Sort(versions)
	versions = slices.Compact(versions)
	last := len(versions) - 1
	took := "each webhook got the version of the call that caused it"
	if f.versions.saved != "" {
		took = "the fake Stripe took " + f.versions.saved + ", the newest one it saw while the snapshot was made, for webhooks and calls without a version"
	}
	return fmt.Sprintf("the app calls Stripe with versions %s and %s, and nothing says which one your Stripe account uses; %s. Set fakes.stripe.api_version in doppel.json to your account's default version",
		strings.Join(versions[:last], ", "), versions[last], took)
}

func (f *Fake) eventVersion(endpoint string, obj object) (apiVersion, string) {
	if endpoint != "" {
		if v, err := parseVersion(endpoint, ""); err == nil {
			return v, "endpoint"
		}
	}
	if v, from := f.knownVersion(); from != "" {
		return v, from
	}
	if f.versions.request.shape != "" {
		return f.versions.request, "app"
	}
	if v, ok := createdWith(obj); ok {
		return v, "app"
	}
	return f.guessedVersion(), "app"
}

const createdVersion = hidden + "api_version"

func createdWith(obj object) (apiVersion, bool) {
	v, err := parseVersion(str(obj, createdVersion), "")
	return v, err == nil
}

func (f *Fake) beginRequest(v apiVersion, sent bool) func() {
	f.versions.request, f.versions.created = v, nil
	return func() {
		for _, id := range f.versions.created {
			if obj := f.data.Objects[id]; obj != nil && sent {
				obj[createdVersion] = v.asked
			} else if obj != nil {
				delete(obj, createdVersion)
			}
		}
		f.versions.request, f.versions.created = apiVersion{}, nil
	}
}

func (f *Fake) beginPage(id string) func() {
	if v, ok := createdWith(f.data.Objects[id]); ok {
		return f.beginRequest(v, true)
	}
	v, from := f.knownVersion()
	if from == "" {
		v = f.guessedVersion()
	}
	return f.beginRequest(v, false)
}

func (f *Fake) shape() string {
	switch {
	case f.versions.at != "":
		return f.versions.at
	case f.versions.request.shape != "":
		return f.versions.request.shape
	}
	return latestVersion().shape
}

func (f *Fake) as(shape string) func() {
	was := f.versions.at
	f.versions.at = shape
	return func() { f.versions.at = was }
}

func (f *Fake) renderAs(obj object, shape string) object {
	defer f.as(shape)()
	return f.render(obj)
}

func (f *Fake) views(obj object) views {
	out := views{}
	shapes := []string{latestVersion().shape}
	for _, e := range f.allOfKind("we", "webhook_endpoint") {
		v, _ := f.eventVersion(str(e, "api_version"), obj)
		shapes = append(shapes, v.shape)
	}
	v, _ := f.eventVersion("", obj)
	for _, shape := range append(shapes, v.shape) {
		if out[shape] == nil {
			out[shape] = f.renderAs(obj, shape)
		}
	}
	return out
}

func (f *Fake) changedSince(before views, obj object) bool {
	latest := latestVersion().shape
	return len(changed(before[latest], f.renderAs(obj, latest))) > 0
}

func (f *Fake) eventPayload(event, obj object, before views, shape string) []byte {
	now := f.renderAs(obj, shape)
	data := object{"object": now}
	if before != nil {
		data["previous_attributes"] = changed(before[shape], now)
	}
	event["data"] = data
	return mustJSON(event)
}

func (f *Fake) noteOnCall(call *record.Call, version apiVersion, warnings []string, newest []byte) {
	call.APIVersion, call.APIVersionWarnings = version.asked, warnings
	if newest != nil {
		call.Newest = record.Body("application/json", newest)
	}
	for _, w := range warnings {
		f.rec.Warn("fake Stripe", w)
	}
}

func (f *Fake) reshape(out, stored object) {
	kind, shape := str(out, "object"), f.shape()
	if upgrade := newestShapes[kind]; upgrade != nil && out["deleted"] != true {
		upgrade(f, out, stored)
	}
	for i := len(changes) - 1; i >= 0; i-- {
		if c := changes[i]; c.object == kind && shape < c.since && out["deleted"] != true {
			c.down(f, out, stored)
		}
	}
}

func (f *Fake) newest(obj object, p map[string]any) object {
	defer f.as(latestVersion().shape)()
	defer f.onlyReading()()
	out := f.render(obj)
	for _, path := range strings_(p["expand"]) {
		f.expand(out, strings.Split(path, "."), path)
	}
	return out
}

func (f *Fake) renderError(e *apiError) *apiError {
	detail, ok := e.body["error"].(object)
	if !ok {
		return e
	}
	shown := object{}
	for k, v := range detail {
		if obj, ok := v.(object); ok && obj["object"] != nil {
			v = f.render(obj)
		}
		shown[k] = v
	}
	return &apiError{status: e.status, body: object{"error": shown}}
}
