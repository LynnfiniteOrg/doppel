package engine

import (
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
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

func sameOutcome(a, b *RunResult) bool { return a.OK == b.OK && a.ExitCode == b.ExitCode }

func (s *ScenarioCheckResult) controlUnusable() bool {
	return s.Control != nil && !sameOutcome(s.Base, s.Control)
}

func ScenarioWarning(name string, err error) string {
	return fmt.Sprintf("scenario %q: %s", name, err)
}

func bothFailed(name string, base, branch *RunResult) error {
	advice := fmt.Sprintf("Fix the scenario and rerun. If it is meant to exit non-zero, set scenarios.%s.exit_code.", name)
	switch {
	case base.AppExited || branch.AppExited:
		advice = "Rerun with --keep to read the app's log in the kept forks."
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
	if s.Base.refused != "" && s.Branch.refused != "" && !s.Branch.replayed {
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

var endsLogin = regexp.MustCompile(`(?i)(log|sign)[-_]?(out|off)|revoke|^(POST|PUT|PATCH|DELETE) .*(invalidate|disable|deactivate|suspend|session|password|token)`)

type login struct {
	successes      int
	worked, proven map[string]bool
	pending        []string
	denied         []string
	suspect        string
	suspectKind    string
}

func (l *login) succeeded(kind string) {
	if len(l.denied) == 0 {
		for _, k := range l.pending {
			l.proven[k] = true
		}
	}
	if l.suspectKind == "" || l.suspectKind == kind {
		l.suspect, l.suspectKind = "", ""
	}
	l.pending, l.denied = nil, nil
	l.successes++
	l.worked[kind] = true
}

func (l *login) refused(kind string) {
	l.denied = append(l.denied, kind)
	if l.suspect != "" || l.successes < 2 || slices.ContainsFunc(l.pending, func(k string) bool { return !l.proven[k] || endsLogin.MatchString(k) }) {
		return
	}
	if l.worked[kind] {
		l.suspect, l.suspectKind = kind, kind
	} else if slices.ContainsFunc(l.denied, func(k string) bool { return k != kind }) {
		l.suspect = kind
	}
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
	logins := map[string]*login{}
	var order []*login
	for _, c := range app {
		label := c.Method + " " + normalizeCoverageCallPath(c, seenIDs)
		kind := fmt.Sprint(label, " ", c.Status)
		credential := credentialOf(c, rotating)
		own := logins[credential]
		if own == nil && credential != "" && c.Status < http.StatusBadRequest {
			own = &login{worked: map[string]bool{}, proven: map[string]bool{}}
			logins[credential], order = own, append(order, own)
		}
		if own != nil && c.Status < http.StatusBadRequest {
			own.succeeded(label)
		}
		if own != nil && c.Status == http.StatusUnauthorized {
			own.refused(label)
			continue
		}
		reads := c.Method == http.MethodGet || c.Method == http.MethodHead || c.Method == http.MethodOptions
		if reads && !endsLogin.MatchString(label) {
			continue
		}
		for _, l := range order {
			l.pending = append(l.pending, kind)
		}
	}
	for _, l := range order {
		if l.suspect != "" {
			return l.suspect
		}
	}
	return ""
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
		out[name] = n > 2 && 2*len(values[name]) > n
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
	parts := slices.Clone(c.Traffic.Headers.Values("Authorization"))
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
