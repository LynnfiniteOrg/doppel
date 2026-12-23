package engine

import (
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func outcomeText(r *RunResult) string {
	switch {
	case r.AppExited:
		return "the app exited"
	case r.ExitCode != r.ExpectedExitCode && r.ExpectedExitCode != 0:
		return fmt.Sprintf("exit %d, not the expected %d", r.ExitCode, r.ExpectedExitCode)
	}
	return fmt.Sprintf("exit %d", r.ExitCode)
}

func sameOutcome(a, b *RunResult) bool {
	return a.OK == b.OK && a.ExitCode == b.ExitCode && a.AppExited == b.AppExited
}

func (s *ScenarioCheckResult) controlUnusable() bool {
	return s.Control != nil && !sameOutcome(s.Base, s.Control)
}

func ScenarioWarning(name string, err error) string {
	return fmt.Sprintf("scenario %q: %s", name, err)
}

func (r *RunResult) unreached() bool { return r.Stray > 0 && r.Calls["app"] == 0 }

func bothFailed(name string, base, branch *RunResult) error {
	advice := fmt.Sprintf("Fix the scenario and rerun. If it is meant to exit non-zero, set scenarios.%s.exit_code.", name)
	switch {
	case base.AppExited || branch.AppExited:
		advice = "The app's log says why. It is in the forks, which --keep saves."
	case base.replayed || branch.replayed:
		advice = "The output names the step that failed. Fix the replay file and rerun."
	}
	return errorf(ErrScenarioFailed, "the scenario failed in both checkouts (base: %s, branch: %s), so there is no working run to compare. %s", outcomeText(base), outcomeText(branch), advice)
}

func unreliableControl(base, control *RunResult) error {
	return errorf(ErrControlFailed, "the scenario ended differently in two runs of the base code (base: %s, control: %s), so doppel can't tell your changes from ones that happen anyway. Make the scenario give the same result every time and rerun.", outcomeText(base), outcomeText(control))
}

func outcomeWarnings(s *ScenarioCheckResult) []string {
	var out []string
	switch {
	case !s.Base.OK && s.Branch.OK:
		out = append(out, fmt.Sprintf("scenario %q failed in base (%s) and passed in branch, so some differences may only show where base stopped. That is normal when the branch fixes what the scenario tests.", s.Name, outcomeText(s.Base)))
	case s.controlUnusable():
		out = append(out, fmt.Sprintf("scenario %q ended differently in two runs of the base code (base: %s, control: %s). Base and branch still matched, but the scenario is unreliable.", s.Name, outcomeText(s.Base), outcomeText(s.Control)))
	}
	for _, side := range []struct {
		name string
		run  *RunResult
	}{{"base", s.Base}, {"branch", s.Branch}, {"control", s.Control}} {
		if side.run != nil {
			for _, w := range outsideLinkWarnings(side.run.Run, side.run.OutsideLinks) {
				out = append(out, side.name+": "+w)
			}
		}
	}
	if !s.Base.OK && s.Branch.OK || s.Base.OK && !s.Branch.OK || s.Branch.replayed {
		return out
	}
	if s.Base.unreached() && s.Branch.unreached() {
		out = append(out, fmt.Sprintf("scenario %q sent requests that never reached the app in either checkout, because their URLs left out the path in DOPPEL_APP_URL. Add each path to the end of DOPPEL_APP_URL instead of replacing its path.", s.Name))
	}
	if s.Base.refused != "" && s.Branch.refused != "" {
		out = append(out, fmt.Sprintf("scenario %q got no successful response from the app in either checkout (%s). If it isn't meant to test errors, fix the scenario, because little of the app ran.", s.Name, s.Branch.refused))
	}
	if s.Base.expired != "" && s.Branch.expired != "" {
		out = append(out, fmt.Sprintf("scenario %q may have outlived its login: in both checkouts, %s returned 401 for a login that had worked. Later requests may not have been compared. See \"Long scenarios can outlive a login\" in docs/config.md.", s.Name, s.Branch.expired))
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

var endsLogin = regexp.MustCompile(`(?i)(log|sign)[-_]?(out|off)|revoke`)

type loginRequest struct {
	method, path, label, credential string
	status                          int
}

func (r loginRequest) mayEndLogin() bool {
	reads := r.method == http.MethodGet || r.method == http.MethodHead || r.method == http.MethodOptions
	return !reads || endsLogin.MatchString(r.path)
}

func (r loginRequest) kind(credential string) string {
	label, sender := r.label, "own"
	if r.credential != credential {
		sender = "other"
	}
	if sender == "other" || r.method == http.MethodDelete {
		label = r.method + " " + r.path
	}
	return fmt.Sprint(sender, " ", label, " ", r.status)
}

func expiredLogin(calls []record.Call) string {
	var app []record.Call
	denied := false
	for _, c := range calls {
		if c.Service == "app" && c.Kind == record.Response {
			app = append(app, c)
			denied = denied || c.Status == http.StatusUnauthorized
		}
	}
	if !denied {
		return ""
	}
	seenIDs := map[string]bool{}
	for _, c := range app {
		collectSeenIDs(c.Response, seenIDs)
	}
	rotating := rotatingCookies(app)
	requests := make([]loginRequest, len(app))
	refused := map[string]map[string]bool{}
	var credentials []string
	for i, c := range app {
		r := loginRequest{c.Method, c.Path, c.Method + " " + normalizeCoverageCallPath(c, seenIDs), credentialOf(c, rotating), c.Status}
		requests[i] = r
		if r.credential == "" || r.status != http.StatusUnauthorized {
			continue
		}
		if refused[r.credential] == nil {
			refused[r.credential] = map[string]bool{}
			credentials = append(credentials, r.credential)
		}
		refused[r.credential][r.label] = true
	}
	for _, credential := range credentials {
		if label := loginEndedByItself(requests, credential, refused[credential]); label != "" {
			return label
		}
	}
	return ""
}

func loginEndedByItself(requests []loginRequest, credential string, guarded map[string]bool) string {
	successes, suspect := 0, ""
	worked, denied, survived, since := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, r := range requests {
		own := r.credential == credential
		if own && r.status < http.StatusBadRequest {
			successes++
		}
		if own && r.status < http.StatusBadRequest && guarded[r.label] {
			if len(denied) == 0 {
				maps.Copy(survived, since)
			}
			worked[r.label], suspect = true, ""
			clear(since)
			clear(denied)
		}
		if own && r.status == http.StatusUnauthorized {
			denied[r.label] = true
			untouched := true
			for kind := range since {
				untouched = untouched && survived[kind] && !endsLogin.MatchString(kind)
			}
			if suspect == "" && untouched && successes >= 2 && (worked[r.label] || len(denied) >= 2) {
				suspect = r.label
			}
			continue
		}
		if successes > 0 && r.mayEndLogin() {
			since[r.kind(credential)] = true
		}
	}
	return suspect
}

func rotatingCookies(calls []record.Call) map[string]bool {
	values, uses := map[string]map[string]bool{}, map[string]int{}
	for _, c := range calls {
		for _, cookie := range cookiesOf(c) {
			if values[cookie.Name] == nil {
				values[cookie.Name] = map[string]bool{}
			}
			values[cookie.Name][cookie.Value] = true
			uses[cookie.Name]++
		}
	}
	out := map[string]bool{}
	for name, n := range uses {
		out[name] = n > 2 && len(values[name]) == n
	}
	return out
}

func cookiesOf(c record.Call) []*http.Cookie {
	if c.Traffic == nil {
		return nil
	}
	return (&http.Request{Header: http.Header{"Cookie": c.Traffic.Headers.Values("Cookie")}}).Cookies()
}

func credentialOf(c record.Call, rotating map[string]bool) string {
	if c.Traffic == nil {
		return ""
	}
	if token := c.Traffic.Headers.Get("Authorization"); token != "" {
		return token
	}
	var parts []string
	for _, cookie := range cookiesOf(c) {
		if !rotating[cookie.Name] {
			parts = append(parts, cookie.Name+"="+cookie.Value)
		}
	}
	return strings.Join(parts, "\n")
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
			if readJSON(filepath.Join(dir, "run.json"), &r) != nil {
				continue
			}
			if !r.OK && !r.AppExited {
				failed++
			}
			for _, w := range outsideLinkWarnings(r.Run, r.OutsideLinks) {
				out = append(out, fmt.Sprintf("fork %s: %s", name, w))
			}
		}
		if failed > 0 {
			out = append(out, fmt.Sprintf("fork %s: the scenario failed in %d of its %d runs, so matching results may only mean both sides stopped early", name, failed, len(done)))
		}
	}
	return out
}
