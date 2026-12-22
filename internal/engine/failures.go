package engine

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func outcomeText(r *RunResult) string {
	switch {
	case r.AppExited:
		return "app exited"
	case r.ExpectedExitCode != 0:
		return fmt.Sprintf("exit %d, not the expected %d", r.ExitCode, r.ExpectedExitCode)
	}
	return fmt.Sprintf("exit %d", r.ExitCode)
}

func sameOutcome(a, b *RunResult) bool { return a.OK == b.OK && a.ExitCode == b.ExitCode }

func bothFailed(name string, base, branch *RunResult) error {
	return errorf(ErrScenarioFailed, "the scenario failed in both checkouts (base: %s, branch: %s), so there is no working run to compare. Read base.output and branch.output in --json, fix the scenario and rerun. If it is meant to exit non-zero, set scenarios.%s.exit_code.", outcomeText(base), outcomeText(branch), name)
}

func unreliableControl(base, control *RunResult) error {
	return errorf(ErrControlFailed, "the scenario ended differently in two runs of the base code (base: %s, control: %s), so doppel can't tell your changes from ones that happen anyway. Read control.output in --json, make the scenario give the same result every time and rerun.", outcomeText(base), outcomeText(control))
}

func outcomeWarnings(s *ScenarioCheckResult) []string {
	var out []string
	switch {
	case s.Base == nil || s.Branch == nil:
		return nil
	case !s.Base.OK && s.Branch.OK:
		out = append(out, fmt.Sprintf("scenario %q failed in base (%s) and passed in branch, so some differences may only show where base stopped. That is normal when the branch fixes what the scenario tests.", s.Name, outcomeText(s.Base)))
	case s.Control != nil && !sameOutcome(s.Base, s.Control):
		out = append(out, fmt.Sprintf("scenario %q ended differently in two runs of the base code (base: %s, control: %s). Base and branch still matched, but the scenario is unreliable.", s.Name, outcomeText(s.Base), outcomeText(s.Control)))
	}
	if s.Base.refused != "" && s.Branch.refused != "" {
		out = append(out, fmt.Sprintf("scenario %q got no successful response from the app in either checkout (%s). If it isn't meant to test errors, fix the scenario, because little of the app ran.", s.Name, s.Branch.refused))
	}
	if s.Base.expired != "" && s.Branch.expired != "" {
		out = append(out, fmt.Sprintf("scenario %q may have outlived its login: %s worked, then returned 401 with the same credentials in both checkouts, so later requests may not have been compared. See \"Long scenarios can outlive a login\" in docs/config.md.", s.Name, s.Branch.expired))
	}
	return out
}

func refusedRequests(calls []record.Call) string {
	var first string
	more := 0
	for _, c := range calls {
		if c.Service != "app" || c.Kind != record.Response {
			continue
		}
		if c.Status < http.StatusBadRequest {
			return ""
		}
		if first == "" {
			first = fmt.Sprintf("%s %s returned %d", c.Method, c.Path, c.Status)
		} else {
			more++
		}
	}
	if more > 0 {
		return fmt.Sprintf("%s, and %d more", first, more)
	}
	return first
}

func credentialOf(c record.Call) string {
	if c.Traffic == nil {
		return ""
	}
	return strings.Join(slices.Concat(c.Traffic.Headers.Values("Authorization"), c.Traffic.Headers.Values("Cookie")), "\n")
}

type requestKind struct{ method, path string }

type kindStatus struct {
	requestKind
	status int
}

type credentialKind struct {
	credential string
	requestKind
}

func expiredLogin(calls []record.Call) string {
	seenIDs := map[string]bool{}
	var app []record.Call
	denied := false
	for _, c := range calls {
		if c.Service != "app" || c.Kind != record.Response {
			continue
		}
		app = append(app, c)
		collectSeenIDs(c.Response, seenIDs)
		denied = denied || c.Status == http.StatusUnauthorized && credentialOf(c) != ""
	}
	if !denied {
		return ""
	}

	kinds := make([]requestKind, len(app))
	firstSeen := map[kindStatus]int{}
	lastSuccess := map[string]int{}
	worked := map[credentialKind]bool{}
	suspects := map[credentialKind]int{}
	for i, c := range app {
		kinds[i] = requestKind{c.Method, c.Path}
		if c.Method == http.MethodGet || c.Method == http.MethodHead {
			kinds[i].path = normalizeCoverageCallPath(c, seenIDs)
		}
		if ks := (kindStatus{kinds[i], c.Status}); !hasKey(firstSeen, ks) {
			firstSeen[ks] = i
		}
		credential := credentialOf(c)
		if credential == "" {
			continue
		}
		ck := credentialKind{credential, kinds[i]}
		switch {
		case c.Status < http.StatusBadRequest:
			lastSuccess[credential], worked[ck] = i, true
			delete(suspects, ck)
		case c.Status == http.StatusUnauthorized && worked[ck] && !hasKey(suspects, ck):
			last := lastSuccess[credential]
			harmless := true
			for j := last; j < i && harmless; j++ {
				harmless = app[j].Status == http.StatusUnauthorized && credentialOf(app[j]) == credential ||
					firstSeen[kindStatus{kinds[j], app[j].Status}] < last
			}
			if harmless {
				suspects[ck] = i
			}
		}
	}
	first := len(app)
	for _, i := range suspects {
		first = min(first, i)
	}
	if first == len(app) {
		return ""
	}
	return app[first].Method + " " + kinds[first].path
}

func hasKey[K comparable, V any](m map[K]V, k K) bool {
	_, ok := m[k]
	return ok
}

func (p *Project) failedRunWarnings(forks ...string) []string {
	var out []string
	for _, name := range forks {
		if name == "" {
			continue
		}
		done, _, _, err := p.completedRuns(name)
		if err != nil {
			continue
		}
		failed := 0
		for _, dir := range done {
			var r RunResult
			if readJSON(filepath.Join(dir, "run.json"), &r) == nil && !r.OK && !r.AppExited {
				failed++
			}
		}
		if failed > 0 {
			out = append(out, fmt.Sprintf("fork %s: the scenario failed in %d of its %d runs, so matching results may only mean both sides stopped early", name, failed, len(done)))
		}
	}
	return out
}
