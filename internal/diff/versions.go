package diff

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

func (r *Report) warnMixedVersions(a, b *Side) {
	seen := map[string]bool{}
	for _, side := range []*Side{a, b} {
		versions := map[string]map[string]bool{}
		for _, c := range side.Calls {
			if c.APIVersion == "" {
				continue
			}
			if versions[c.Service] == nil {
				versions[c.Service] = map[string]bool{}
			}
			versions[c.Service][c.APIVersion] = true
		}
		for _, service := range slices.Sorted(maps.Keys(versions)) {
			if len(versions[service]) < 2 {
				continue
			}
			warning := fmt.Sprintf("%s: one run used API versions %s. Each webhook has the version of the request that caused it, but a real account sends them all with one version",
				service, strings.Join(slices.Sorted(maps.Keys(versions[service])), " and "))
			if !seen[warning] {
				seen[warning] = true
				r.Warnings = append(r.Warnings, warning)
			}
		}
	}
}
