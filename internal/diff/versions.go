package diff

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes"
	"github.com/LynnfiniteOrg/doppel/internal/fakes/fake"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func versionsOf(s *Side, service, kind string) map[string]string {
	out := map[string]string{}
	for _, c := range s.Calls {
		if c.Service == service && c.APIVersion != "" && (kind == "" || c.Kind == kind) {
			out[c.APIVersion] = c.APIVersionFrom
		}
	}
	return out
}

func versionedServices(sides ...*Side) []string {
	found := map[string]bool{}
	for _, s := range sides {
		if s == nil {
			continue
		}
		for _, c := range s.Calls {
			if c.APIVersion != "" {
				found[c.Service] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(found))
}

func mixedVersions(sides ...*Side) map[string]bool {
	var mixed map[string]bool
	for _, service := range versionedServices(sides...) {
		all := map[string]string{}
		for _, s := range sides {
			if s != nil {
				maps.Copy(all, versionsOf(s, service, ""))
			}
		}
		if len(all) > 1 {
			if mixed == nil {
				mixed = map[string]bool{}
			}
			mixed[service] = true
		}
	}
	return mixed
}

func newestShape(c record.Call) record.Call {
	if c.Newest == nil {
		return c
	}
	if c.Kind == record.Webhook {
		c.Request = c.Newest
	} else {
		c.Response = c.Newest
	}
	return c
}

func versionList(m map[string]string) string {
	return strings.Join(slices.Sorted(maps.Keys(m)), " and ")
}

func (r *Report) noteVersions(a, b *Side) {
	seen := map[string]bool{}
	for _, s := range []*Side{a, b} {
		for _, c := range s.Calls {
			for _, w := range c.APIVersionWarnings {
				seen[c.Service+": "+w] = true
			}
		}
	}
	r.Warnings = append(r.Warnings, slices.Sorted(maps.Keys(seen))...)
	for _, service := range versionedServices(a, b) {
		k := fakes.VersionedKind(service)
		if k == nil {
			continue
		}
		before, after := versionsOf(a, service, record.Request), versionsOf(b, service, record.Request)
		if len(before) > 0 && len(after) > 0 && !maps.EqualFunc(before, after, func(string, string) bool { return true }) {
			r.Notes = append(r.Notes, fmt.Sprintf("%s API version: %s before, %s after. Answers are compared by what they say, not by how each version arranges them.",
				k.Title, versionList(before), versionList(after)))
		}
		r.noteWebhookVersions(k, before, after, versionsOf(a, service, record.Webhook), versionsOf(b, service, record.Webhook))
	}
}

func (r *Report) noteWebhookVersions(k *fake.Versioned, before, after, hooksBefore, hooksAfter map[string]string) {
	for _, v := range slices.Sorted(maps.Keys(hooksAfter)) {
		if hooksAfter[v] == "app" {
			if _, same := hooksBefore[v]; !same && len(hooksBefore) > 0 {
				r.Warnings = append(r.Warnings, fmt.Sprintf("%s webhooks followed the app from version %s to %s, because nothing says which version your webhook endpoint uses. Real %s keeps sending the old version until you change the endpoint. To test that, set %s in doppel.json to the endpoint's version.",
					k.Title, versionList(hooksBefore), v, k.Title, k.Setting))
			}
			continue
		}
		if r.Equal || len(after) == 0 || anyInLine(k, v, after) || !anyInLine(k, v, before) {
			continue
		}
		fix := fmt.Sprintf("If you will upgrade the endpoint too, set %s to %q in the branch's doppel.json.", k.Setting, slices.Max(slices.Collect(maps.Keys(after))))
		if hooksAfter[v] == "endpoint" {
			fix = "The endpoint was created with that api_version. If you will upgrade it too, let the branch create it with the new one."
		}
		r.Notes = append(r.Notes, fmt.Sprintf("The app now calls %s with version %s, but its webhook endpoint still gets %s, as on real %s until you change the endpoint. That can be why webhooks are handled differently. %s",
			k.Title, versionList(after), v, k.Title, fix))
	}
}

func anyInLine(k *fake.Versioned, v string, versions map[string]string) bool {
	for other := range versions {
		if k.SameLine(v, other) {
			return true
		}
	}
	return false
}
