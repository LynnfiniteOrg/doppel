package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/engine"
	"github.com/LynnfiniteOrg/doppel/internal/outbound"
)

const (
	maxBlockedHosts = 5
	blockedCalls    = "blocked calls to hosts doppel doesn't fake"
	blockedMeaning  = "doppel can miss a change in what a blocked call sends. The caller got an error instead of a reply, so what follows a successful call wasn't tested. To test it, record the host with %[1]sfakes.http%[1]s (see %[1]sdocs/fakes/http.md%[1]s)."
)

func blockedHostsText(v checkView, name func(string) string) string {
	listed := v.blockedInDiff()
	var hosts []string
	for _, run := range []*engine.RunResult{v.base, v.branch} {
		if run == nil {
			continue
		}
		for _, host := range run.BlockedHosts {
			if !listed[host] {
				hosts = append(hosts, host)
			}
		}
	}
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	more := ""
	if n := len(hosts) - maxBlockedHosts; n > 0 {
		hosts = hosts[:maxBlockedHosts]
		more = fmt.Sprintf(", and %d more (blocked_hosts in the JSON output has them all)", n)
	}
	for i, host := range hosts {
		hosts[i] = name(host) + blockedCounts(v, host)
	}
	return strings.Join(hosts, ", ") + more
}

func (v checkView) blockedInDiff() map[string]bool {
	listed := map[string]bool{}
	if !v.showDiff() {
		return listed
	}
	add := func(calls ...any) {
		for _, call := range calls {
			m, _ := call.(map[string]any)
			if host, ok := m["host"].(string); ok {
				listed[host] = true
			}
		}
	}
	if e := v.diff.Expectations; e != nil {
		for _, f := range e.Unexpected {
			if f.Section == outbound.Service {
				add(f.Difference["a"], f.Difference["b"])
			}
		}
		for _, f := range e.Expected {
			if f.Section == outbound.Service {
				add(f.Difference["a"], f.Difference["b"])
			}
		}
		return listed
	}
	for _, d := range v.diff.Blocked {
		add(d.A, d.B)
	}
	return listed
}

func blockedCounts(v checkView, host string) string {
	base, baseKnown := blockedCount(v.base, host)
	branch, branchKnown := blockedCount(v.branch, host)
	switch {
	case v.branch == nil && baseKnown:
		return fmt.Sprintf(" (base %s)", plural(base, "call"))
	case v.base == nil && branchKnown:
		return fmt.Sprintf(" (branch %s)", plural(branch, "call"))
	case !baseKnown || !branchKnown:
		return ""
	case base == branch:
		return " (" + plural(base, "call") + ")"
	}
	return fmt.Sprintf(" (base %s, branch %d)", plural(base, "call"), branch)
}

func blockedCount(run *engine.RunResult, host string) (n int, known bool) {
	switch {
	case run == nil || !slices.Contains(run.BlockedHosts, host):
		return 0, true
	case run.BlockedCalls != nil:
		return run.BlockedCalls[host], true
	case len(run.BlockedHosts) == 1:
		return run.Calls[outbound.Service], true
	}
	return 0, false
}

func anyBlockedHosts(r *engine.CheckResult) bool {
	return slices.ContainsFunc(r.Scenarios, func(s engine.ScenarioCheckResult) bool {
		return blockedHostsText(scenarioView(r, s), terminalName) != ""
	})
}

func renderBlockedHosts(w io.Writer, v checkView, explain bool) {
	hosts := blockedHostsText(v, terminalName)
	if hosts == "" {
		return
	}
	fmt.Fprintf(w, "  %s: %s\n", blockedCalls, hosts)
	if explain {
		fmt.Fprintf(w, "    "+blockedMeaning+"\n", "")
	}
}

func markdownBlockedHosts(w io.Writer, v checkView, explain bool) {
	hosts := blockedHostsText(v, markdownCodeSpan)
	if hosts == "" {
		return
	}
	fmt.Fprintf(w, "\n**B%s:** %s.\n", blockedCalls[1:], hosts)
	if explain {
		fmt.Fprintf(w, "\n"+blockedMeaning+"\n", "`")
	}
}

func markdownCodeSpan(s string) string {
	s = terminalName(s)
	longest, run := 0, 0
	for _, c := range s {
		run++
		if c != '`' {
			run = 0
		}
		longest = max(longest, run)
	}
	fence := strings.Repeat("`", longest+1)
	if longest > 0 {
		s = " " + s + " "
	}
	return fence + s + fence
}
